package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ProcessHealth reads the unauthenticated process route GET /health.
// It is deliberately separate from the authenticated /api/health: a process can
// be alive while the control plane or its data layer is unhealthy.
func (c *Client) ProcessHealth(ctx context.Context) (map[string]json.RawMessage, error) {
	u := *c.baseURL
	u.Path = "/health"
	u.RawQuery = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &Error{Kind: KindRequest, Code: "REQUEST_BUILD", Message: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctxError(ctx.Err())
		}
		return nil, &Error{Kind: KindTransport, Code: "PROCESS_UNREACHABLE", Message: sanitizeTransportError(err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, &Error{Kind: KindTransport, Code: "PROCESS_UNREACHABLE", Message: "reading process health failed"}
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Status: resp.StatusCode, Code: "PROCESS_HEALTH_SHAPE",
			Message: fmt.Sprintf("GET /health did not return a JSON object (HTTP %d)", resp.StatusCode)}
	}
	if resp.StatusCode >= 400 {
		return out, &Error{Kind: KindHTTP, Status: resp.StatusCode, Code: "PROCESS_UNHEALTHY",
			Message: fmt.Sprintf("GET /health returned HTTP %d", resp.StatusCode)}
	}
	return out, nil
}

// RoundTripTimeout exposes the configured per-request timeout.
func (c *Client) Timeout() time.Duration { return c.http.Timeout }
