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

// requireNamed fails the test where v's line names or counts a pull request that v.Named leaves out, or where v.Named is
// nil though the line holds no fact that was not read.
func requireNamed(t *testing.T, v mergewindow.PullRequestVerdict) {
	t.Helper()
	if v.Named == nil {
		if v.Kind != mergewindow.NotJudged && v.Kind != mergewindow.GivesWay && !strings.Contains(v.Line, " not read") {
			t.Errorf("#%d's line %q has no known names", v.Number, v.Line)
		}
		return
	}
	// v is one of the places that its head needs, and it can be in the queue as well.
	if counted := v.Wait.Length + len(v.Wait.Taken) + v.Wait.Given + v.Wait.Needed + v.Wait.Above - 2; len(v.Named) < counted {
		t.Errorf("#%d's line %q counts at least %d other pull requests, and the verdict names %v", v.Number, v.Line, counted, v.Named)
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
	noApproval := func(p *mergewindow.PullRequest) { p.Approvals = nil }
	conflict := conflictEdges(headOf(1), headOf(2))
	for _, tc := range []struct {
		name       string
		evaluation mergewindow.Evaluation
		number     int
		kind       mergewindow.VerdictKind
		want       []int
		says       string
	}{
		{"a conflict with a pull request of higher rank", evaluate(held, conflict...), 1, mergewindow.Held, []int{2}, "#2 merges first"},
		{"no conflict", evaluate(held), 1, mergewindow.Free, []int{}, "no ready pull request of higher delivery rank conflicts with it."},
		{"a queue place given to another", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 45)))...)),
			6, mergewindow.WaitsForCap, []int{1, 2, 5}, "#6 (ACME-45 at board rank 0045; approved at h6) waits for the queue cap: the queue holds 2 entries and its cap is 3, " +
				"with 0 places taken first and 1 place given to heads above it in this pass. Its head needs 1 place, and no pull request waits above it."},
		{"another that waits above it", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 45)), pull(7, issueAt("ACME", 50)))...)),
			7, mergewindow.WaitsForCap, []int{1, 2, 5, 6}, "1 pull request waits above it"},
		{"a layer below it", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2),
			pull(30, issueAt("ACME", 35), layerOf(7, "main"), noApproval), pull(31, issueAt("ACME", 15), layerOf(7, "b30")))...)),
			31, mergewindow.WaitsForLayer, []int{30}, "waits for #30, a layer below it"},
		{"a conflict that was not read", mergewindow.Evaluate(held, nil), 1, mergewindow.NotJudged, nil, "is not judged"},
		{"another of the same rank at its head, which the line leaves out", evaluate(window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", 20), atHead(headOf(1))))),
			1, mergewindow.Free, []int{}, "no ready pull request of higher delivery rank conflicts with it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, v := verdictOf(t, tc.evaluation.Heads, tc.number)
			if v.Kind != tc.kind || !slices.Equal(v.Named, tc.want) || (v.Named == nil) != (tc.want == nil) || !strings.Contains(v.Line, tc.says) {
				t.Errorf("#%d is of kind %v and names %#v, want kind %v and %#v, and a line that says %q: %s", tc.number, v.Kind, v.Named, tc.kind, tc.want, tc.says, v.Line)
			}
		})
	}
}

func TestALineNamesNoLenderThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	line := func(r mergewindow.DeliveryRank) string {
		_, v := verdictOf(t, evaluate(window(pull(1, issueAt("ACME", 35)), pull(2, r)), conflictEdges(headOf(1), headOf(2))...).Heads, 1)
		return v.Line
	}
	fromAnother := line(inherits(issueAt("ACME", 29), issueAt("OTHER", 5)))
	const want = "#1 (ACME-35 at board rank 0035; approved at h1): #1 would add a conflict to #2 (ACME-29 at board rank 0029, inheriting the rank of OTHER-5 " +
		"at board rank 0005, which waits on it through blocked_by; approved at h2) in `s.txt`. " +
		"#2 merges first: wait for it to merge, then merge main into this branch and resolve the conflict there."
	if fromAnother != want {
		t.Fatalf("the line of a pull request held by one with a rank of OTHER-5 is\n%q\nwant\n%q", fromAnother, want)
	}
	ofAPrivateProject := issueAt("OTHER", 5)
	ofAPrivateProject.Ranked.Effective.Private = true
	unnamed := line(inherits(issueAt("ACME", 29), ofAPrivateProject))
	fromItsOwn := line(inherits(issueAt("ACME", 29), issueAt("ACME", 5)))
	path := strings.Replace(fromAnother, "`s.txt`", "`x, inheriting the rank of ACME-1 at board rank 0`", 1)
	for _, tc := range []struct{ name, line, sees, want string }{
		{"a reader of both projects", fromAnother, "ACME OTHER", fromAnother},
		{"a reader of the pull requests' project", fromAnother, "ACME", unnamed},
		{"a lender of their own project", fromItsOwn, "ACME", fromItsOwn},
		{"a path that begins with the same words", path, "ACME", strings.Replace(path, "the rank of OTHER-5 at board rank 0005, which", "a higher rank from an unfinished issue that", 1)},
	} {
		got := mergewindow.WithoutHiddenLenders(tc.line, func(project string) bool { return slices.Contains(strings.Fields(tc.sees), project) })
		if got != tc.want {
			t.Errorf("%s reads\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}
