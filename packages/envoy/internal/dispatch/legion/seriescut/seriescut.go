// Package seriescut names the subsets of issues that Legion eval series count.
package seriescut

import "strings"

// Scope is which issues a series counts: every issue, the roots of their trees, or the rest.
type Scope string

const (
	ScopeAll      Scope = "all"
	ScopeRoots    Scope = "roots"
	ScopeChildren Scope = "children"
)

// Cuts are the three cuts every Legion series is stored in, the all cut first.
var Cuts = []Scope{ScopeAll, ScopeRoots, ScopeChildren}

// CutSeries is series as cut stores it: series itself for the all cut, `<series>:roots` and
// `<series>:children` for the other two.
func CutSeries(series string, cut Scope) string {
	if cut == ScopeAll {
		return series
	}
	return series + ":" + string(cut)
}

// SplitCutSeries separates a stored Legion series name from its cut. Without a recognized
// suffix, the entire name belongs to the all cut.
func SplitCutSeries(name string) (string, Scope) {
	for _, cut := range [...]Scope{ScopeRoots, ScopeChildren} {
		if base, found := strings.CutSuffix(name, ":"+string(cut)); found {
			return base, cut
		}
	}
	return name, ScopeAll
}

// InCut reports whether the cut counts an item: every item in the all cut, a root in the roots
// cut, and any other item in the children cut.
func InCut(cut Scope, root bool) bool {
	switch cut {
	case ScopeRoots:
		return root
	case ScopeChildren:
		return !root
	}
	return true
}
