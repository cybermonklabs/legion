package mergewindow_test

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

var numberInLine = regexp.MustCompile(`#([0-9]+)`)

func requireNamed(t *testing.T, v mergewindow.PullRequestVerdict) {
	t.Helper()
	if v.Named == nil {
		return
	}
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
	unreadRank := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #11517"}
	const numbered = "Compatibility with PR #42"
	requiring := func(approval mergewindow.ApprovalCheck, change func(*mergewindow.PullRequest)) mergewindow.Evaluation {
		s := window(pull(1, issueAt("ACME", 35), change))
		s.RequiredChecks, s.ApprovalCheck = append(s.RequiredChecks, numbered), approval
		return evaluate(s)
	}
	numberedPath := answer(held, conflict...)
	for key, a := range numberedPath {
		if len(a.Files) > 0 {
			a.Files = []string{"docs/pr-#42.md"}
			numberedPath[key] = a
		}
	}
	onBase := answer(held)
	for key, a := range onBase {
		if key.Head == headOf(1) {
			a.Verdict = conflicts.VerdictChangeConflictsBase
			onBase[key] = a
		}
	}
	unapproved := window(pull(1, issueAt("ACME", 35), noApproval))
	unapproved.Bot = &mergewindow.BotFacts{}
	strict := window(pull(1, issueAt("ACME", 35), func(p *mergewindow.PullRequest) {
		p.PassedChecks, p.SuccessfulChecks = append(p.PassedChecks, numbered), []string{"ci-ok"}
	}))
	strict.RequiredChecks, strict.BotHeadChecks = append(strict.RequiredChecks, numbered), true
	for _, tc := range []struct {
		name       string
		evaluation mergewindow.Evaluation
		number     int
		kind       mergewindow.VerdictKind
		want       []int
		says       string
	}{
		{"a conflict with a pull request of higher rank", evaluate(held, conflict...), 1, mergewindow.Held, nil, "#2 merges first"},
		{"a conflict in a path that holds a number", mergewindow.Evaluate(held, numberedPath), 1, mergewindow.Held, nil, "in `docs/pr-#42.md`. #2 merges first"},
		{"a conflict with the default branch", mergewindow.Evaluate(held, onBase), 1, mergewindow.ConflictsWithBase, nil, "conflicts with main: GitHub holds it"},
		{"a failed required check whose name holds a number", requiring(mergewindow.ApprovalCheck{}, func(p *mergewindow.PullRequest) { p.FailedChecks = []string{numbered} }),
			1, mergewindow.Free, nil, "not ready: the required check " + numbered + " failed at h1)"},
		{"a required check with no success whose name holds a number", evaluate(strict),
			1, mergewindow.Free, nil, "not ready: the required check " + numbered + " has no successful run at h1)"},
		{"an approval check whose name holds a number", requiring(mergewindow.ApprovalCheck{Name: numbered, AppID: 7}, func(p *mergewindow.PullRequest) {
			p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success"}
		}), 1, mergewindow.Free, nil, "; approval check " + numbered + " passed at h1)"},
		{"a base branch whose name holds a number", evaluate(window(
			pull(30, issueAt("ACME", 35), layerOf(7, "main"), func(p *mergewindow.PullRequest) { p.HeadRef = "fix-#42" }),
			pull(31, issueAt("ACME", 40), layerOf(7, "fix-#42"), func(p *mergewindow.PullRequest) { p.Mergeable = mergewindow.MergeableConflicting }))),
			31, mergewindow.Free, nil, "not ready: GitHub answers that #31 at h31 conflicts with fix-#42)"},
		{"an owned path that holds a number", evaluate(window(pull(1, issueAt("ACME", 35), func(p *mergewindow.PullRequest) {
			p.CodeOwners = []mergewindow.CodeOwnerSet{{Path: "docs/pr-#42.md", Owners: []string{"@bob"}, Members: []string{"bob"}}}
		}))), 1, mergewindow.Free, nil, "not ready: no approval by an owner of docs/pr-#42.md (@bob) stands at h1)"},
		{"an owner by address of a path that holds a number, at the head of another that waits for the queue cap", evaluate(capped(1, nil,
			pull(1, issueAt("ACME", 30), func(p *mergewindow.PullRequest) {
				p.CodeOwners = []mergewindow.CodeOwnerSet{{Path: "docs/pr-#42.md", Owners: []string{"docs@example.com"}}}
			}), pull(2, issueAt("ACME", 20), atHead(headOf(1))), pull(3, issueAt("ACME", 1)))),
			1, mergewindow.WaitsForCap, nil, "; the owners of docs/pr-#42.md in #1 not read) waits for the queue cap"},
		{"a request for changes", evaluate(window(pull(1, issueAt("ACME", 35), changesRequested))), 1, mergewindow.Free, []int{}, "not ready: changes requested by bob stand at h1)"},
		{"no approval, where the merge bot reads the window", evaluate(unapproved), 1, mergewindow.Free, []int{}, "#1 (ACME-35 at board rank 0035; not ready): no ready pull request"},
		{"no conflict", evaluate(held), 1, mergewindow.Free, []int{}, "no ready pull request of higher delivery rank conflicts with it."},
		{"a queue place given to another", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 45)))...)),
			6, mergewindow.WaitsForCap, []int{1, 2, 5}, "#6 (ACME-45 at board rank 0045; approved at h6) waits for the queue cap: the queue holds 2 entries and its cap is 3, " +
				"with 0 places taken first and 1 place given to heads above it in this pass. Its head needs 1 place, and no pull request waits above it."},
		{"another that waits above it", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2), pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 45)), pull(7, issueAt("ACME", 50)))...)),
			7, mergewindow.WaitsForCap, []int{1, 2, 5, 6}, "1 pull request waits above it"},
		{"a layer above it that waits for another layer", evaluate(capped(3, inQueue(1, 2, 3), append(queuedPulls(1, 2, 3),
			pull(30, issueAt("ACME", 15), layerOf(7, "main")), pull(31, issueAt("ACME", 20), layerOf(7, "b30")), pull(40, issueAt("ACME", 45)))...)),
			40, mergewindow.WaitsForCap, []int{1, 2, 3, 30, 31}, "2 pull requests wait above it"},
		{"a queue entry that GitHub gives no pull request", evaluate(capped(3, append(inQueue(1, 2), mergewindow.QueueEntry{Head: "h99"}), append(queuedPulls(1, 2), pull(10, issueAt("ACME", 10)))...)),
			10, mergewindow.WaitsForCap, nil, "the queue holds 3 entries"},
		{"a layer below it", evaluate(capped(3, inQueue(1, 2), append(queuedPulls(1, 2),
			pull(30, issueAt("ACME", 35), layerOf(7, "main"), noApproval), pull(31, issueAt("ACME", 15), layerOf(7, "b30")))...)),
			31, mergewindow.WaitsForLayer, []int{30}, "waits for #30, a layer below it"},
		{"a queued one whose rank was not read", evaluate(window(pull(1, unreadRank, queued))),
			1, mergewindow.Queued, nil, "the Dispatch issue of #11517 not read; queued) is in the merge queue and lands."},
		{"a conflict with a queued one whose rank was not read", evaluate(window(pull(1, issueAt("ACME", 35)), pull(2, unreadRank, queued)), conflict...),
			1, mergewindow.Held, nil, "#2 (the Dispatch issue of #11517 not read; queued)"},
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
