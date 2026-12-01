package journal

import (
	"bytes"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// credentialKeys are field names that carry a credential by convention in the
// GPT Load surface (proxy objects, group params, global settings). The check is
// deliberately narrow: it refuses a value rather than stripping a key, and it
// is not a general secret classifier.
var credentialKeys = map[string]bool{
	"password":       true,
	"passwd":         true,
	"passphrase":     true,
	"secret":         true,
	"client_secret":  true,
	"api_key":        true,
	"apikey":         true,
	"auth_key":       true,
	"access_token":   true,
	"refresh_token":  true,
	"bearer_token":   true,
	"authorization":  true,
	"private_key":    true,
	"proxy_password": true,
}

// CredentialShape returns the class of the first credential-bearing shape in a
// JSON value, e.g. "url userinfo" or "key password". It returns "" when none is
// found and never returns the value itself, so it is safe to put in an error.
func CredentialShape(v any) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys) // deterministic class for a stable error message
		for _, k := range keys {
			if s, ok := x[k].(string); ok && s != "" {
				if credentialKeys[strings.ToLower(strings.TrimSpace(k))] {
					return "key " + strings.ToLower(strings.TrimSpace(k))
				}
				if isCredentialURL(s) {
					return "url userinfo"
				}
			}
			if shape := CredentialShape(x[k]); shape != "" {
				return shape
			}
		}
	case []any:
		for _, child := range x {
			if shape := CredentialShape(child); shape != "" {
				return shape
			}
		}
	case string:
		if isCredentialURL(x) {
			return "url userinfo"
		}
	}
	return ""
}

// CredentialShapeJSON decodes raw JSON and reports its first credential shape.
func CredentialShapeJSON(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	return CredentialShape(v), nil
}

// isCredentialURL reports whether s is an absolute URL that carries userinfo.
// A bare host or an email-like string is not one: url.Parse puts those in Path.
func isCredentialURL(s string) bool {
	if !strings.Contains(s, "://") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	if u.Scheme == "" || u.User == nil {
		return false
	}
	return u.User.Username() != ""
}
