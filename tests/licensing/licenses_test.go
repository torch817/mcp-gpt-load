// Package licensing keeps THIRD_PARTY_NOTICES.md and LICENSES/ in sync with
// the modules the binary ships. It parses go.mod and the notices table and
// checks that every module has a row whose SHA-256 matches a verbatim license
// file in LICENSES/.
package licensing

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	moduleLine = regexp.MustCompile(`^\s*(?:require\s+)?([A-Za-z0-9._/-]+)\s+(v[^\s]+)\s*$`)
	noticeRow  = regexp.MustCompile("^\\| `([^`]+)` \\| `([^`]+)` \\| ([^|]+) \\| ([^|]+) \\| `([0-9a-f]{64})` \\|$")
)

func repoPath(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{"..", ".."}, parts...)...)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("missing %s: %v", path, err)
	}
	return path
}

func goModModules(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(repoPath(t, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") || line == ")" || strings.HasPrefix(line, "module ") || strings.HasPrefix(line, "go ") || strings.HasPrefix(line, "require (") {
			continue
		}
		if match := moduleLine.FindStringSubmatch(line); match != nil {
			modules[match[1]] = match[2]
		}
	}
	if len(modules) == 0 {
		t.Fatal("go.mod parse found no modules")
	}
	return modules
}

func noticeRows(t *testing.T) map[string]struct{ version, sha string } {
	t.Helper()
	raw, err := os.ReadFile(repoPath(t, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]struct{ version, sha string }{}
	for _, line := range strings.Split(string(raw), "\n") {
		if match := noticeRow.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			rows[match[1]] = struct{ version, sha string }{match[2], match[5]}
		}
	}
	return rows
}

func TestEveryShippedModuleHasNotice(t *testing.T) {
	modules := goModModules(t)
	rows := noticeRows(t)
	if len(rows) != len(modules) {
		t.Fatalf("notices list %d modules, go.mod has %d", len(rows), len(modules))
	}
	for path, version := range modules {
		row, ok := rows[path]
		if !ok {
			t.Errorf("module %s %s has no THIRD_PARTY_NOTICES row", path, version)
			continue
		}
		if row.version != version {
			t.Errorf("module %s: notices say %s, go.mod says %s", path, row.version, version)
		}
	}
}

func TestNoticeHashesMatchVerbatimLicenseFiles(t *testing.T) {
	rows := noticeRows(t)
	files, err := filepath.Glob(filepath.Join("..", "..", "LICENSES", "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("LICENSES/ contains no license files")
	}
	available := map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		available[hex.EncodeToString(sum[:])] = true
	}
	for path, row := range rows {
		if !available[row.sha] {
			t.Errorf("module %s: no LICENSES/*.txt file has the recorded sha256 %s", path, row.sha)
		}
	}
}
