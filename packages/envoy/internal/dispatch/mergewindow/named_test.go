package mergewindow_test

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var numberInLine = regexp.MustCompile(`#([0-9]+)`)

// requireNamed fails the test where v's line names a pull request that v.Named leaves out, or where v.Named is nil
// though the line holds no fact that was not read.
func requireNamed(t *testing.T, v mergewindow.PullRequestVerdict) {
	t.Helper()
	if v.Named == nil {
		if v.Kind != mergewindow.NotJudged && v.Kind != mergewindow.GivesWay && !strings.Contains(v.Line, " not read") {
			t.Errorf("#%d's line %q has no known names", v.Number, v.Line)
		}
		return
	}
	for _, match := range numberInLine.FindAllStringSubmatch(v.Line, -1) {
		if n, err := strconv.Atoi(match[1]); err != nil || n != v.Number && !slices.Contains(v.Named, n) {
			t.Errorf("#%d's line %q names #%s, and the verdict names %v", v.Number, v.Line, match[1], v.Named)
		}
	}
}

func TestAVerdictHoldsThePullRequestsThatItsLineNames(t *testing.T) {
	t.Parallel()
	held := window(pull(1, issueAt("ACME", 35)), pull(2, issueAt("ACME", 29)))
	for _, tc := range []struct {
		name       string
		evaluation mergewindow.Evaluation
		number     int
		kind       mergewindow.VerdictKind
		want       []int
	}{
		{"a conflict with a pull request of higher rank", evaluate(held, conflictEdges(headOf(1), headOf(2))...), 1, mergewindow.Held, []int{2}},
		{"no conflict", evaluate(held), 1, mergewindow.Free, []int{}},
		{"a queue place that another takes first", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 45)))...)),
			6, mergewindow.WaitsForCap, []int{5}},
		{"a layer below it", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2),
			pull(30, issueAt("ACME", 35), layerOf(7, "main"), changesRequested), pull(31, issueAt("ACME", 15), layerOf(7, "b30")))...)),
			31, mergewindow.WaitsForLayer, []int{30}},
		{"a conflict that was not read", mergewindow.Evaluate(held, nil), 1, mergewindow.NotJudged, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, v := verdictOf(t, tc.evaluation.Heads, tc.number)
			if v.Kind != tc.kind || !slices.Equal(v.Named, tc.want) || (v.Named == nil) != (tc.want == nil) {
				t.Errorf("#%d is of kind %v and names %#v, want kind %v and %#v: %s", tc.number, v.Kind, v.Named, tc.kind, tc.want, v.Line)
			}
		})
	}
}
