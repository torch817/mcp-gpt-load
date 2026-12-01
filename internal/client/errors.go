package client

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
)

func newSHA256() hash.Hash { return sha256.New() }

// ErrorKind separates transport, HTTP and decoding failures.
type ErrorKind string

const (
	KindRequest   ErrorKind = "request"
	KindTransport ErrorKind = "transport"
	KindHTTP      ErrorKind = "http"
	KindDecode    ErrorKind = "decode"
)

// Error is a stable, secret-free description of a failed upstream call.
type Error struct {
	Kind              ErrorKind
	Status            int
	Code              string
	Message           string
	Data              json.RawMessage
	RetryAfterSeconds int
}

func (e *Error) Error() string {
	if e.Status > 0 {
		if e.RetryAfterSeconds > 0 {
			return fmt.Sprintf("%s (HTTP %d, retry after %ds): %s", e.Code, e.Status, e.RetryAfterSeconds, e.Message)
		}
		if e.Message != "" {
			return fmt.Sprintf("%s (HTTP %d): %s", e.Code, e.Status, e.Message)
		}
		return fmt.Sprintf("%s (HTTP %d)", e.Code, e.Status)
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// IsAuth reports an authentication or authorization failure.
func (e *Error) IsAuth() bool {
	return e.Status == 401 || e.Status == 403 || e.Code == "UPSTREAM_AUTH_FAILED"
}
