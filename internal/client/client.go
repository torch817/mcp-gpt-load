// Package client implements the typed HTTP client for the GPT Load control API.
//
// It understands the rc.67 response envelope, the strict query allowlists, the
// documented Idempotency-Key routes, auth lockout semantics and bounded read
// retries. It never logs or returns the AUTH_KEY.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/compat"
)

// FilePart is one file part of a multipart body.
type FilePart struct {
	Field string
	Name  string
	Bytes []byte
}

// Multipart is a bounded multipart/form-data body for the credential-stage
// import routes, which do not accept JSON.
type Multipart struct {
	Fields map[string]string
	Files  []FilePart
}

// Call is one typed upstream request.
type Call struct {
	Op             compat.Operation
	Params         map[string]string
	Query          url.Values
	Body           any
	Multipart      *Multipart
	IdempotencyKey string
	// NoRetry disables the bounded read retry (used for external probes).
	NoRetry bool
}

// Response is a decoded success envelope.
type Response struct {
	Status      int
	Message     string
	Data        json.RawMessage
	ObservedAt  time.Time
	Idempotency string
	Attempts    int
}

type Client struct {
	baseURL          *url.URL
	authKey          string
	http             *http.Client
	maxResponseBytes int64
	maxRetries       int
}

type Options struct {
	BaseURL          string
	AuthKey          string
	Timeout          time.Duration
	MaxResponseBytes int64
	MaxRetries       int
	// Transport is injected by tests.
	Transport http.RoundTripper
}

func New(opts Options) (*Client, error) {
	u, err := url.Parse(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("base_url must be http(s)")
	}
	if opts.AuthKey == "" {
		return nil, errors.New("empty auth key")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	maxBytes := opts.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	maxRetries := opts.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	if maxRetries == 0 {
		maxRetries = 2
	}
	transport := opts.Transport
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return &Client{
		baseURL:          u,
		authKey:          opts.AuthKey,
		maxResponseBytes: maxBytes,
		maxRetries:       maxRetries,
		http: &http.Client{
			Timeout:   timeout,
			Transport: transport,
			// A Bearer token must never follow a redirect to another origin.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) == 0 {
					return nil
				}
				origin := via[0].URL
				if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
					return fmt.Errorf("refusing cross-origin redirect to %s", req.URL.Host)
				}
				if len(via) >= 3 {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
	}, nil
}

// AuthKeyRef is the non-secret description of the credential in use.
func (c *Client) AuthKeyFingerprint() string {
	sum := sha256Hex([]byte(c.authKey))
	return sum[:12]
}

// Do executes the call and decodes the envelope.
func (c *Client) Do(ctx context.Context, call Call) (*Response, error) {
	path, err := call.Op.PublicPath(call.Params)
	if err != nil {
		return nil, &Error{Kind: KindRequest, Code: "PATH_TEMPLATE", Message: err.Error()}
	}
	if call.Op.Retired {
		return nil, &Error{Kind: KindRequest, Code: "RETIRED_ROUTE", Message: call.Op.ID + " is retired upstream"}
	}
	key := call.IdempotencyKey
	if call.Op.IdemKey {
		if key == "" {
			return nil, &Error{Kind: KindRequest, Code: "IDEMPOTENCY_KEY_REQUIRED",
				Message: call.Op.ID + " requires an Idempotency-Key (canonical UUID v4)"}
		}
		if !IsCanonicalUUIDv4(key) {
			return nil, &Error{Kind: KindRequest, Code: "INVALID_IDEMPOTENCY_KEY",
				Message: "Idempotency-Key must be a canonical lowercase UUID v4"}
		}
	} else {
		// Sending the header where upstream does not document it would suggest a
		// guarantee that does not exist; drop it instead.
		key = ""
	}

	u := *c.baseURL
	u.Path = strings.TrimRight(u.Path, "/") + path
	if call.Query != nil {
		u.RawQuery = call.Query.Encode()
	}

	var bodyBytes []byte
	contentType := ""
	if call.Multipart != nil {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for k, v := range call.Multipart.Fields {
			if err := w.WriteField(k, v); err != nil {
				return nil, &Error{Kind: KindRequest, Code: "BODY_ENCODE", Message: err.Error()}
			}
		}
		for _, f := range call.Multipart.Files {
			field := f.Field
			if field == "" {
				field = "file"
			}
			name := f.Name
			if name == "" {
				name = "credentials.txt"
			}
			part, err := w.CreateFormFile(field, name)
			if err != nil {
				return nil, &Error{Kind: KindRequest, Code: "BODY_ENCODE", Message: err.Error()}
			}
			if _, err := part.Write(f.Bytes); err != nil {
				return nil, &Error{Kind: KindRequest, Code: "BODY_ENCODE", Message: err.Error()}
			}
		}
		if err := w.Close(); err != nil {
			return nil, &Error{Kind: KindRequest, Code: "BODY_ENCODE", Message: err.Error()}
		}
		bodyBytes = buf.Bytes()
		contentType = w.FormDataContentType()
	} else if call.Body != nil {
		bodyBytes, err = json.Marshal(call.Body)
		if err != nil {
			return nil, &Error{Kind: KindRequest, Code: "BODY_ENCODE", Message: err.Error()}
		}
		contentType = "application/json"
	}

	retryable := call.Op.Effect == compat.EffectRead && !call.NoRetry
	var lastErr error
	attempts := 0
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			if !retryable || !retryableError(lastErr) {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctxError(ctx.Err())
			case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
			}
		}
		attempts++
		allowRawSecret := call.Op.Secret() && (strings.HasSuffix(call.Op.Path, "/download") || strings.HasSuffix(call.Op.Path, "/download-all"))
		resp, err := c.once(ctx, u.String(), call.Op.Method, bodyBytes, contentType, key, allowRawSecret)
		if err == nil {
			resp.Idempotency = key
			resp.Attempts = attempts
			return resp, nil
		}
		lastErr = err
		if !retryable || !retryableError(err) {
			break
		}
	}
	return nil, lastErr
}

func (c *Client) once(ctx context.Context, target, method string, body []byte, contentType, idemKey string, allowRawSecret bool) (*Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, &Error{Kind: KindRequest, Code: "REQUEST_BUILD", Message: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.authKey)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctxError(ctx.Err())
		}
		return nil, &Error{Kind: KindTransport, Code: "UPSTREAM_UNAVAILABLE", Message: sanitizeTransportError(err)}
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, c.maxResponseBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, &Error{Kind: KindTransport, Code: "UPSTREAM_UNAVAILABLE", Message: "reading response failed"}
	}
	if int64(len(raw)) > c.maxResponseBytes {
		return nil, &Error{Kind: KindTransport, Code: "RESPONSE_TOO_LARGE",
			Message: fmt.Sprintf("response exceeded %d bytes", c.maxResponseBytes)}
	}

	var envelope struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		if resp.StatusCode >= 400 {
			return nil, &Error{Kind: KindHTTP, Code: httpCode(resp.StatusCode), Status: resp.StatusCode,
				Message: "upstream returned a non-JSON error response"}
		}
		// Secret download routes return the export document itself rather than
		// the JSON control envelope. Accept that only for a secret operation on
		// an HTTP 200; every other non-JSON success stays a hard decode error.
		if allowRawSecret {
			return &Response{Status: resp.StatusCode, Data: json.RawMessage(raw), ObservedAt: time.Now().UTC()}, nil
		}
		return nil, &Error{Kind: KindDecode, Code: "RESPONSE_DECODE", Message: "response is not the documented envelope"}
	}

	if resp.StatusCode >= 400 {
		code := decodeString(envelope.Code)
		if code == "" {
			code = httpCode(resp.StatusCode)
		}
		e := &Error{Kind: KindHTTP, Status: resp.StatusCode, Code: code, Message: envelope.Message, Data: envelope.Data}
		e.RetryAfterSeconds = decodeRetryAfter(envelope.Data)
		return nil, e
	}
	// The success envelope carries an integer code. A string code with HTTP 200
	// would mean an error payload masquerading as success: reject it.
	if len(envelope.Code) > 0 && decodeString(envelope.Code) != "" {
		return nil, &Error{Kind: KindDecode, Code: "ENVELOPE_MISMATCH", Status: resp.StatusCode,
			Message: "success response carried a string error code"}
	}
	data := envelope.Data
	if len(bytes.TrimSpace(data)) == 0 {
		data = json.RawMessage("{}")
	}
	return &Response{Status: resp.StatusCode, Message: envelope.Message, Data: data, ObservedAt: time.Now().UTC()}, nil
}

func httpCode(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "UPSTREAM_AUTH_FAILED"
	case http.StatusNotFound:
		return "UPSTREAM_NOT_FOUND"
	case http.StatusConflict:
		return "UPSTREAM_CONFLICT"
	case http.StatusTooManyRequests:
		return "UPSTREAM_RATE_LIMITED"
	case http.StatusUnprocessableEntity, http.StatusBadRequest:
		return "UPSTREAM_VALIDATION"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "UPSTREAM_TIMEOUT"
	}
	if status >= 500 {
		return "UPSTREAM_ERROR"
	}
	return "UPSTREAM_ERROR"
}

func decodeString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func decodeRetryAfter(data json.RawMessage) int {
	if len(data) == 0 {
		return 0
	}
	var payload struct {
		RetryAfterSeconds int `json:"retry_after_seconds"`
	}
	if err := json.Unmarshal(data, &payload); err == nil {
		return payload.RetryAfterSeconds
	}
	return 0
}

func retryableError(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	if e.Kind == KindTransport {
		return e.Code == "UPSTREAM_UNAVAILABLE"
	}
	if e.Kind == KindHTTP {
		return e.Status == http.StatusBadGateway || e.Status == http.StatusServiceUnavailable ||
			e.Status == http.StatusGatewayTimeout || e.Status == http.StatusInternalServerError
	}
	return false
}

func sanitizeTransportError(err error) string {
	// net/http errors include the URL, which may contain no secrets but is
	// noisy; keep host-level detail only.
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "upstream request timed out"
		}
		return "upstream connection failed: " + ue.Err.Error()
	}
	return "upstream connection failed"
}

func ctxError(err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: KindTransport, Code: "UPSTREAM_TIMEOUT", Message: "request deadline exceeded"}
	}
	return &Error{Kind: KindTransport, Code: "CANCELLED", Message: "request cancelled"}
}

func sha256Hex(b []byte) string {
	h := newSHA256()
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// NewIdempotencyKey returns a canonical lowercase UUID v4.
func NewIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// IsCanonicalUUIDv4 validates the exact form upstream accepts.
func IsCanonicalUUIDv4(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	if s[14] != '4' {
		return false
	}
	switch s[19] {
	case '8', '9', 'a', 'b':
	default:
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
