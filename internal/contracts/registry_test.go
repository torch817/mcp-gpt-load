package contracts

import (
	"sort"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/compat"
)

func TestEveryRouteIsCovered(t *testing.T) {
	if problems := Validate(); len(problems) > 0 {
		for _, p := range problems {
			t.Error(p)
		}
	}
	if got := len(All()); got != 93 {
		t.Fatalf("expected 93 control route bindings, got %d", got)
	}
}

func TestBindingsReferenceRealRoutes(t *testing.T) {
	for _, b := range All() {
		if _, ok := compat.Lookup(b.Operation); !ok {
			t.Errorf("binding for unknown route %s", b.Operation)
		}
	}
}

func TestToolNamesAreStableAndUnique(t *testing.T) {
	names := Tools()
	if len(names) == 0 {
		t.Fatal("no tool names")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Errorf("duplicate tool name %s", n)
		}
		seen[n] = true
		if len(n) < 8 || n[:8] != "gptload_" {
			t.Errorf("tool %q must use the gptload_ prefix", n)
		}
	}
	if !sort.StringsAreSorted(names) {
		t.Error("tool names must be sorted")
	}
}

func TestInternalOnlyRoutesCarryAReason(t *testing.T) {
	found := 0
	for _, b := range All() {
		if len(b.Tools) == 0 {
			found++
			if b.Internal == "" {
				t.Errorf("%s has no tool and no reason", b.Operation)
			}
		}
	}
	if found == 0 {
		t.Fatal("expected some internal-only routes (retired route, modern projections)")
	}
	if found > 10 {
		t.Fatalf("too many internal-only routes: %d", found)
	}
}
