package tools

// Requirement-level regression tests for the journal/secret-persistence repair.
// They compile and run against both the pre-repair tree and the fixed tree on
// purpose, so the same file proves the defect before and the fix after. They use
// only the tool API and the filesystem; new-only primitives (caps, compaction,
// claims) live in journal_repair_test.go.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

// newSyntheticSecret builds the credential at runtime so no credential-shaped
// literal ever lands in the repository (the secret scanner would flag it, and a
// checked-in fixture would be indistinguishable from a real leak).
func newSyntheticSecret(t *testing.T) string {
	t.Helper()
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return "synth-" + hex.EncodeToString(b[:])
}

func secretURL(user, secret string) string {
	return "http://" + user + ":" + secret + "@127.0.0.1:3128"
}

func planID(t *testing.T) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

// Every supported change-step body is checked for credential-bearing values,
// not only a top-level proxy URL. A refused step leaves no plan file behind.
func TestPreviewRefusesCredentialShapesInEveryStepBody(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	secret := newSyntheticSecret(t)
	cases := []struct {
		name string
		step ChangeStep
	}{
		{"proxy_update url", ChangeStep{Op: "proxy_update", ProxyID: 30, ConfirmName: "egress", URL: secretURL("user", secret)}},
		{"group proxy object", ChangeStep{Op: "group_settings_update", GroupID: 1,
			Proxy: map[string]any{"mode": "custom", "url": secretURL("user", secret)}}},
		{"group proxy password key", ChangeStep{Op: "group_settings_update", GroupID: 1,
			Proxy: map[string]any{"mode": "custom", "url": "http://127.0.0.1:3128", "password": secret}}},
		{"group params base_url", ChangeStep{Op: "group_settings_update", GroupID: 1,
			Params: map[string]any{"base_url": secretURL("user", secret)}}},
		{"group_create params base_url", ChangeStep{Op: "group_create", ConfirmName: "new-group", ChannelID: "openai",
			ConnectionType: "openai", Models: []any{}, Params: map[string]any{"base_url": secretURL("user", secret)}}},
		{"settings proxy_config", ChangeStep{Op: "settings_update",
			Settings: map[string]any{"proxy_config": map[string]any{"mode": "custom", "url": secretURL("user", secret)}}}},
		{"settings header authorization", ChangeStep{Op: "settings_update",
			Settings: map[string]any{"header_rules": []any{map[string]any{"key": "X", "value": "v", "authorization": "Bearer abc"}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "secret probe", Steps: []ChangeStep{tc.step}})
			mustCode(t, err, "INVALID_STEP")
			if strings.Contains(AsToolError(err).Message, secret) {
				t.Fatalf("the refusal echoes the credential: %s", AsToolError(err).Message)
			}
		})
	}
	assertNoSecretOnDisk(t, h.stateDir, secret)

	// Control: the same shapes without a credential are accepted and stored.
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "rotate proxy endpoint",
		Steps:   []ChangeStep{{Op: "proxy_update", ProxyID: 30, ConfirmName: "egress", URL: "http://127.0.0.1:3128"}},
	})
	if err != nil {
		t.Fatalf("control preview: %v", err)
	}
	if plan.PlanID == "" {
		t.Fatal("control preview returned no plan id")
	}
	assertNoSecretOnDisk(t, h.stateDir, secret)
}

// A legacy plan file (written by the pre-repair version) is refused with a code
// that does not echo the payload, and is retired only when expired and settled.
func TestLegacySecretPlanThroughTools(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plans := filepath.Join(h.stateDir, "plans")
	if err := os.MkdirAll(plans, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := newSyntheticSecret(t)
	writeLegacy := func(id string, expires time.Time) {
		raw := []byte(fmt.Sprintf(`{"id":%q,"instance":"test","created_at":"2025-01-01T00:00:00Z","expires_at":%q,"summary":"legacy proxy","reversible":true,"risk":"medium","steps":[{"index":0,"op":"proxy_update","operation":"control.proxies.update","target":"proxy:30","body":{"op":"proxy_update","proxy_id":30,"url":%q}}]}`,
			id, expires.Format(time.RFC3339), secretURL("legacy", secret)))
		if err := os.WriteFile(filepath.Join(plans, id+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expired, live := planID(t), planID(t)
	writeLegacy(expired, time.Now().UTC().Add(-30*24*time.Hour))
	writeLegacy(live, time.Now().UTC().Add(time.Hour))

	_, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: expired})
	mustCode(t, err, "PLAN_INSECURE")
	if strings.Contains(AsToolError(err).Message, secret) {
		t.Fatalf("apply error echoes the stored payload: %s", AsToolError(err).Message)
	}
	_, err = h.api.changeStatus(h.ctx(), PlanStatusIn{PlanID: live})
	mustCode(t, err, "PLAN_INSECURE")
	_, err = h.api.changeCancel(h.ctx(), ChangeCancelIn{PlanID: live})
	mustCode(t, err, "PLAN_INSECURE")

	// The expired legacy file is retired by the normal admission path; the
	// unexpired one stays for the operator and is still refused, not executed.
	if _, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "benign",
		Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(7)}}}); err != nil {
		t.Fatalf("benign preview after legacy state: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(plans, expired+".json")); !os.IsNotExist(err) {
		t.Fatalf("expired legacy plan was not retired: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(plans, live+".json")); err != nil {
		t.Fatalf("unexpired legacy plan must be preserved: %v", err)
	}
}

// Two concurrent applies of one plan: exactly one is admitted. The second gets
// PLAN_ALREADY_STARTED and the journal records one execution. Repeated rounds
// make the check-then-act window of the pre-repair tree show up instead of
// depending on one lucky interleaving.
func TestConcurrentApplyAdmittedOnce(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	const rounds = 20
	for r := 0; r < rounds; r++ {
		plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
			Summary: "bump priority",
			Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(int32(r + 1))}},
		})
		if err != nil {
			t.Fatalf("round %d preview: %v", r, err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		outs := make([]ChangeApplyOut, 2)
		errs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				outs[i], errs[i] = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
			}(i)
		}
		close(start)
		wg.Wait()

		applied, rejected := 0, 0
		for i, err := range errs {
			switch {
			case err == nil:
				applied++
				if outs[i].Status != "applied" {
					t.Fatalf("round %d admitted apply status: %s", r, outs[i].Status)
				}
			case AsToolError(err).Code == "PLAN_ALREADY_STARTED":
				rejected++
			default:
				t.Fatalf("round %d unexpected apply error: %v", r, err)
			}
		}
		if applied != 1 || rejected != 1 {
			t.Fatalf("round %d: expected one admitted and one rejected apply, got applied=%d rejected=%d (%v)", r, applied, rejected, errs)
		}
	}
}

// An unreadable journal blocks apply before any upstream write.
func TestApplyRefusesOnCorruptJournal(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "bump priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(7)}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	before := h.fake.Groups[1].Priority
	if err := os.WriteFile(filepath.Join(h.stateDir, "journal.jsonl"), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	mustCode(t, err, "JOURNAL_READ_FAILED")
	if got := h.fake.Groups[1].Priority; got != before {
		t.Fatalf("apply touched upstream despite a corrupt journal: %d -> %d", before, got)
	}
}

// Cancel is terminal through the tool path too.
func TestCancelThenApplyThroughTools(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "bump priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(7)}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := h.api.changeCancel(h.ctx(), ChangeCancelIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	_, err = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	mustCode(t, err, "PLAN_CANCELLED")
}

func assertNoSecretOnDisk(t *testing.T, root, secret string) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		if strings.Contains(string(raw), secret) {
			return fmt.Errorf("credential found on disk in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func int32Ptr(v int32) *int32 { return &v }
