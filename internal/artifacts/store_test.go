package artifacts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := New(Options{Root: root, TTL: time.Hour, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func TestPutGetRoundTrip(t *testing.T) {
	s, root := newStore(t)
	meta, err := s.Put(KindSecret, []byte("sk-secret"), Meta{Operation: "test", Instance: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Secret() {
		t.Fatal("secret kind must be marked secret")
	}
	got, payload, err := s.Get(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != "sk-secret" || got.SHA256 != meta.SHA256 {
		t.Fatalf("round trip mismatch: %+v %q", got, payload)
	}
	info, err := os.Stat(filepath.Join(root, meta.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact file mode must be 0600, got %o", info.Mode().Perm())
	}
}

func TestInvalidIDAndTraversal(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"../etc/passwd", "secret-../../x", "", "secret-ZZZZZZZZZZZZZZZZZZZZZZZZ"} {
		if _, err := s.Meta(id); err == nil {
			t.Fatalf("id %q must be rejected", id)
		}
	}
}

func TestSymlinkIsRejected(t *testing.T) {
	s, root := newStore(t)
	meta, err := s.Put(KindReport, []byte("hello"), Meta{Operation: "test"})
	if err != nil {
		t.Fatal(err)
	}
	// Replace the artifact with a symlink to a sensitive file.
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, meta.ID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip("symlink creation unavailable")
	}
	if _, _, err := s.Get(meta.ID); err == nil {
		t.Fatal("symlinked artifact must be refused")
	}
}

func TestSizeAndTTLLimits(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Put(KindReport, make([]byte, 2048), Meta{}); err == nil {
		t.Fatal("oversized payload must be refused")
	}
	short, err := New(Options{Root: t.TempDir(), TTL: time.Millisecond, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := short.Put(KindReport, []byte("x"), Meta{})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := short.Meta(meta.ID); err == nil {
		t.Fatal("expired artifact must not be readable")
	}
}

func TestChecksumMismatchDetected(t *testing.T) {
	s, root := newStore(t)
	meta, err := s.Put(KindReport, []byte("payload"), Meta{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, meta.ID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), "cGF5bG9hZA==", "dGFtcGVyZWQ=", 1)
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(meta.ID); err == nil {
		t.Fatal("checksum mismatch must be detected")
	}
}

func TestListAndDelete(t *testing.T) {
	s, _ := newStore(t)
	a, _ := s.Put(KindReport, []byte("a"), Meta{})
	b, _ := s.Put(KindConfig, []byte("b"), Meta{})

	items, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(items))
	}
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Meta(a.ID); err == nil {
		t.Fatal("deleted artifact must be gone")
	}
	if err := s.Delete(a.ID); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if _, err := s.Meta(b.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRootPermissions(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	s, err := New(Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.Root())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("artifact root must not be group/world accessible: %o", info.Mode().Perm())
	}
}
