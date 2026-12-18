package diag_test

import (
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
)

// fn is a Shared function finding of Panel.useEffect in a.ts from line from to line to, with the
// call's other arguments detail.
func fn(from, to int, detail string) diag.Finding {
	return diag.Finding{Tool: "biome", Rule: "complexity/noExcessiveLinesPerFunction", Path: "a.ts", Line: from, End: to,
		Message: "This function has too many lines (70). Maximum allowed is 60.", Anchor: "Panel.useEffect", Measured: true,
		Shared: true, Detail: detail}
}

// shifted is a line map that moves every base line at or after from by by, and keeps the rest.
func shifted(from, by int) diag.LineMap {
	return func(_ string, line int) (int, bool) {
		if line >= from {
			return line + by, true
		}
		return line, true
	}
}

// swapped is the line map of a change that shrinks the first callback, lines 3-80, to lines 3-5,
// its opener and closer kept and its body rewritten, and rewrites the one-line second at 81 as a
// long one at lines 6-83.
func swapped(_ string, line int) (int, bool) {
	switch {
	case line == 80:
		return 5, true
	case line > 3 && line <= 81:
		return 0, false
	case line > 81:
		return line + 2, true
	}
	return line, true
}

func TestCompareLinesFollowsSharedFindingsThroughTheChange(t *testing.T) {
	rewritten := func(_ string, line int) (int, bool) { return 0, false }
	for _, c := range []struct {
		name       string
		base, head []diag.Finding
		lines      diag.LineMap
		want       [3]int
	}{
		// A sibling of the same name inserted above moves the long one down: its lines follow it.
		{"a sibling above", []diag.Finding{fn(3, 80, "…")}, []diag.Finding{fn(6, 83, "…")}, shifted(3, 3), [3]int{0, 0, 1}},
		// A second long sibling below is new; the first keeps its lines.
		{"a second long one", []diag.Finding{fn(3, 80, "…")}, []diag.Finding{fn(3, 80, "…"), fn(81, 158, "…")}, shifted(81, 78), [3]int{1, 0, 1}},
		// The first fixed and the second made long, of one detail: the first's kept lines land in a
		// function with no finding, so it is fixed, and the second is new.
		{"one fixed, another broken", []diag.Finding{fn(3, 80, "…")}, []diag.Finding{fn(6, 83, "…")}, swapped, [3]int{1, 1, 0}},
		// The same with two details: the parts never meet.
		{"two details", []diag.Finding{fn(3, 80, "…, [first]")}, []diag.Finding{fn(82, 159, "…, [second]")}, nil, [3]int{1, 1, 0}},
		// A function the change rewrote whole has no place: it is matched by count with a head
		// finding no kept line reaches, so such a rewrite fails nothing.
		{"rewritten whole", []diag.Finding{fn(3, 80, "…")}, []diag.Finding{fn(3, 75, "…")}, rewritten, [3]int{0, 0, 1}},
	} {
		if got := counts(diag.CompareLines(c.base, c.head, nil, c.lines)); got != c.want {
			t.Errorf("%s: new, fixed, unchanged = %v, want %v", c.name, got, c.want)
		}
	}
}

// The control: the same findings, none of them Shared, are counted as a multiset, under which the
// change that fixes one function and breaks another of the same name reads as unchanged; one Shared
// finding on either side makes the key followed by line.
func TestCompareLinesCountsFindingsNoneOfWhichIsShared(t *testing.T) {
	plain := func(f diag.Finding) diag.Finding { f.Shared = false; return f }
	base, head := []diag.Finding{plain(fn(3, 80, "…"))}, []diag.Finding{plain(fn(6, 83, "…"))}
	if got := counts(diag.CompareLines(base, head, nil, swapped)); got != [3]int{0, 0, 1} {
		t.Fatalf("new, fixed, unchanged = %v, want [0 0 1]", got)
	}
	head[0].Shared = true
	if got := counts(diag.CompareLines(base, head, nil, swapped)); got != [3]int{1, 1, 0} {
		t.Fatalf("with the head finding Shared: new, fixed, unchanged = %v, want [1 1 0]", got)
	}
}
