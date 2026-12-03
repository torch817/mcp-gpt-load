package tools

// Synthetic-HTTP proof of the version gate at the tool boundary: the newest
// audited release must reach the control write path, and an unlisted release
// (including a near miss on the newest entry) must be refused locally before
// any request is sent. The upstream here is the in-process fake API; no real
// instance, credential or provider endpoint is contacted.

import (
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func TestNewestAuditedReleaseReachesProxyWrite(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.Version = "2.0.0-rc.69"

	// Reads stay available (they always did).
	mustOK(t)(h.api.groupsList(h.ctx(), GroupsListIn{}))

	// An https proxy URL is the release's one additive input; the local
	// destination policy already admits it, so only the version gate stood in
	// the way. The fixture proxy (id 30) exercises PUT /api/proxies/:id.
	mustOK(t)(h.api.proxySave(h.ctx(), ProxySaveIn{
		ProxyID: 30, Name: "egress", URL: "https://proxy.example.test:8443",
	}))
	req, ok := h.fake.LastRequest("PUT", "/api/proxies/30")
	if !ok {
		t.Fatal("the newest audited release did not reach the proxy update route")
	}
	if !strings.Contains(string(req.Body), "https://proxy.example.test:8443") {
		t.Fatalf("the https proxy URL was not forwarded verbatim: %s", req.Body)
	}
}

func TestUnlistedReleaseStillBlocksProxyWrite(t *testing.T) {
	for _, version := range []string{"2.0.0-rc.70", "2.0.0-rc.69x", "2.0.0-rc.69.1"} {
		h := newHarness(t, config.RoleOperator, false)
		h.fake.Version = version
		_, err := h.api.proxySave(h.ctx(), ProxySaveIn{
			ProxyID: 30, Name: "egress", URL: "https://proxy.example.test:8443",
		})
		mustCode(t, err, "UPSTREAM_VERSION_UNVERIFIED")
		if n := h.fake.RequestCount("PUT", "/api/proxies/30"); n != 0 {
			t.Fatalf("%s: a refused write still reached upstream %d times", version, n)
		}
	}
}
