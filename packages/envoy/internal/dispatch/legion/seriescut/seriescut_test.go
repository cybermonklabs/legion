package seriescut

import "testing"

func TestStoredSeriesNamesRoundTripThroughTheirCuts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stored, base string
		cut          Scope
	}{
		{"hours", "hours", ScopeAll},
		{"hours:roots", "hours", ScopeRoots},
		{"hours:children", "hours", ScopeChildren},
		{"filed:later:children", "filed:later", ScopeChildren},
		{"hours:roots:other", "hours:roots:other", ScopeAll},
		{"hours:all", "hours:all", ScopeAll},
	} {
		if base, cut := SplitCutSeries(tc.stored); base != tc.base || cut != tc.cut {
			t.Errorf("SplitCutSeries(%q) = (%q, %q), want (%q, %q)", tc.stored, base, cut, tc.base, tc.cut)
		}
		if stored := CutSeries(tc.base, tc.cut); stored != tc.stored {
			t.Errorf("CutSeries(%q, %q) = %q, want %q", tc.base, tc.cut, stored, tc.stored)
		}
	}
}

func TestInCutCountsTheAllRootsAndChildrenCuts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cut             Scope
		roots, children bool
	}{
		{ScopeAll, true, true},
		{ScopeRoots, true, false},
		{ScopeChildren, false, true},
		{Scope("other"), true, true},
	} {
		if root, child := InCut(tc.cut, true), InCut(tc.cut, false); root != tc.roots || child != tc.children {
			t.Errorf("InCut for %q: root = %t, child = %t, want %t and %t", tc.cut, root, child, tc.roots, tc.children)
		}
	}
}
