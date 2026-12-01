package policy

// R4: literal alternate spellings of an address that a resolver may accept
// without a DNS query must be decoded locally before the hostname allow path.
// This is not DNS pinning: a public name that resolves to a private address
// remains the documented upstream residual.

import (
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func TestLiteralAlternateIPForms(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{
		Role:                config.RoleOperator,
		AllowedProbeTargets: []string{"127.0.0.1", "10.1.2.0/24"},
	})
	cases := []struct {
		url  string
		code string // "" means allowed
	}{
		// Alternate spellings of the metadata address.
		{"http://169.254.169.254/", "TARGET_METADATA"},
		{"http://169.254.169.254./", "TARGET_METADATA"},
		{"http://2852039166/", "TARGET_METADATA"},
		{"http://0xA9FEA9FE/", "TARGET_METADATA"},
		{"http://0xa9.0xfe.0xa9.0xfe/", "TARGET_METADATA"},
		{"http://0251.0376.0251.0376/", "TARGET_METADATA"},
		{"http://169.254.43518/", "TARGET_METADATA"},
		{"http://[::ffff:169.254.169.254]/", "TARGET_METADATA"},
		{"http://169.254.169.254:80/", "TARGET_METADATA"},
		// Metadata host names in alternate spellings.
		{"http://metadata.google.internal/", "TARGET_METADATA"},
		{"http://METADATA.GOOGLE.INTERNAL/", "TARGET_METADATA"},
		{"http://metadata.google.internal./", "TARGET_METADATA"},
		{"http://metadata./", "TARGET_METADATA"},
		// Loopback / private / link-local in alternate spellings.
		{"http://127.2/", "TARGET_PRIVATE"},
		{"http://0x7f.0.0.2/", "TARGET_PRIVATE"},
		{"http://0177.0.0.2/", "TARGET_PRIVATE"},
		{"http://10.1.2.5./", ""},
		{"http://[fe80::1%25eth0]/", "TARGET_LINKLOCAL"},
		// Controls: genuine names and allowed literals are untouched.
		{"https://api.example.com/v1", ""},
		{"https://1.2.3.4.example.com/", ""},
		{"https://example.169.254.169.254.example.com/", ""},
		{"http://10.1.2.5:3128", ""},
		{"http://127.0.0.1:3128", ""},
		// A legacy loopback spelling is decoded and then matches the explicit
		// allow rule, proving the parse feeds the same policy path.
		{"http://127.1/", ""},
	}
	for _, tc := range cases {
		err := p.CheckTarget(tc.url)
		if tc.code == "" {
			if err != nil {
				t.Errorf("CheckTarget(%q) = %v, want allowed", tc.url, err)
			}
			continue
		}
		d, ok := err.(*Denial)
		if !ok || d.Code != tc.code {
			t.Errorf("CheckTarget(%q) = %v, want %s", tc.url, err, tc.code)
		}
	}
}
