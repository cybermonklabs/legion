package mergewindow

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// A Not judged title starts with the pull request its check covers and then names the fact it
// waits for: the first fact whose writer kept that pull request's number with it
// (PullRequestVerdict.pulls), else its first fact, whatever order the facts sort in and whatever
// numbers their words hold.
func TestANotJudgedTitleNamesThePullRequestItCovers(t *testing.T) {
	t.Parallel()
	const (
		checks = "the checks of #6887 at 534ef73"
		owners = "the code owners of #15268"
	)
	for _, row := range []struct {
		name   string
		unread []string
		pulls  map[string]int
		want   string
	}{
		{"its first fact of its own", []string{checks, "the checks of #15268 at abcdef0", "the reviews of #15268"},
			map[string]int{checks: 6887, "the checks of #15268 at abcdef0": 15268, "the reviews of #15268": 15268},
			"Not judged: #15268 waits for its checks at abcdef0"},
		{"a fact of its own whose words hold no number", []string{checks, "the delivery rank: board not read"},
			map[string]int{checks: 6887, "the delivery rank: board not read": 15268},
			"Not judged: #15268 waits for the delivery rank: board not read"},
		{"a fact of another pull request whose words end in its number", []string{"the conflict of #6887 with #15268", owners},
			map[string]int{"the conflict of #6887 with #15268": 6887, owners: 15268},
			"Not judged: #15268 waits for its code owners"},
		{"no fact of its own", []string{checks, "the reviews of #1"}, map[string]int{checks: 6887, "the reviews of #1": 1},
			"Not judged: #15268 waits for the checks of #6887 at 534ef73"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			verdicts := []PullRequestVerdict{{Number: 15268, Kind: NotJudged, Unread: row.unread, pulls: row.pulls}}
			if got := headTitle(verdicts, "main", nil); got != row.want {
				t.Fatalf("the title = %q, want %q", got, row.want)
			}
		})
	}
}

// A Not judged title says a fact of its own pull request with "its" where "the" or "'s" goes with
// the pull request and with "it" elsewhere, keeps the facts of other pull requests and of the
// repository as their lines say them, and escapes a rune that is not printable; one row for each
// rule. A gives-way title names its first fact. A title over GitHub's 255 bytes is cut and shows
// "…".
func TestATitleSaysTheFactsOfItsPullRequestAsIts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		unread []string
		want   string
	}{
		{[]string{"the checks of #3 at abcdef0"}, "#3 waits for its checks at abcdef0"},
		{[]string{"the reviews of #3"}, "#3 waits for its reviews"},
		{[]string{"the stack of #3, not up to date"}, "#3 waits for its stack, not up to date"},
		{[]string{"the review rules of #3's base"}, "#3 waits for the review rules of its base"},
		{[]string{"whether the approval of #3 carries to its head"}, "#3 waits for whether its approval carries to its head"},
		{[]string{"the delivery rank (see the Dispatch issue of #3)"}, "#3 waits for the delivery rank (see its Dispatch issue)"},
		{[]string{"GitHub's mergeable answer of #3"}, "#3 waits for GitHub's mergeable answer of it"},
		{[]string{"whether the merge bot takes #3"}, "#3 waits for whether the merge bot takes it"},
		{[]string{"the conflict of #30 with #3"}, "#3 waits for the conflict of #30 with it"},
		{[]string{"GitHub not read yet"}, "#3 waits for a complete read of GitHub"},
		{[]string{"the merge queue of acme/widgets"}, "#3 waits for the merge queue of acme/widgets"},
		{[]string{"the delivery rank of the Dispatch issue of #3 (board\u2028read)"}, `#3 waits for the delivery rank of its Dispatch issue (board\u2028read)`},
		{[]string{"the notes of x#3x"}, "#3 waits for the notes of x#3x"},
		{[]string{"the note of #3'something"}, "#3 waits for the note of #3'something"},
	} {
		t.Run(row.unread[0], func(t *testing.T) {
			t.Parallel()
			verdicts := []PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: row.unread}}
			if got, want := headTitle(verdicts, "main", nil), notJudgedPrefix+row.want; got != want {
				t.Fatalf("the title = %q, want %q", got, want)
			}
		})
	}
	t.Run("a gives-way title names the repository's read", func(t *testing.T) {
		t.Parallel()
		verdicts := []PullRequestVerdict{{Number: 3, Kind: GivesWay, Unread: []string{"GitHub not read since 2026-12-30T01:42:21Z", "the stack of #3"}}}
		if got, want := headTitle(verdicts, "main", nil), gaveWayPrefix+"GitHub not read since 2026-12-30T01:42:21Z"; got != want {
			t.Fatalf("the title = %q, want %q", got, want)
		}
	})
	t.Run("a title takes every byte up to GitHub's 255", func(t *testing.T) {
		t.Parallel()
		title := func(fact string) string {
			return headTitle([]PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{fact}}}, "main", nil)
		}
		const githubMax = 255 // GitHub's limit on a check run's title, independent of maxTitleBytes
		lead := notJudgedPrefix + "#3 waits for the merge queue of "
		fits := strings.Repeat("a", githubMax-len(lead))
		if got, want := title("the merge queue of "+fits), lead+fits; got != want || len(got) != githubMax {
			t.Errorf("a title of 255 bytes = %q (%d bytes), want it whole", got, len(got))
		}
		if got := title("the merge queue of " + fits + "b"); len(got) != githubMax || !strings.HasSuffix(got, "a…") {
			t.Errorf("a title of 256 bytes = %q (%d bytes), want 255 bytes ending %q", got, len(got), "a…")
		}
		if got, want := title("the delivery rank of the Dispatch issue of #3 ("+strings.Repeat("a", 185)+"\u2028more)"), notJudgedPrefix+"#3 waits for the delivery rank of its Dispatch issue ("+strings.Repeat("a", 185)+"…"; got != want {
			t.Errorf("a cut before an escape that does not fit = %q, want %q", got, want)
		}
		for _, pad := range []string{"", "a"} {
			if got := title("the checks of " + pad + strings.Repeat("é", 120) + " at abcdef0"); len(got) > 255 || !utf8.ValidString(got) || !strings.HasSuffix(got, "é…") {
				t.Errorf("a long title = %q (%d bytes), want whole runes within 255 bytes, ending \"é…\"", got, len(got))
			}
		}
	})
	t.Run("the first pull request not judged takes a shared head's title", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name     string
			verdicts []PullRequestVerdict
			want     string
		}{
			{"before one with a fact of its own", []PullRequestVerdict{
				{Number: 3, Kind: NotJudged, Unread: []string{"the checks of #1 at abcdef0"}},
				{Number: 4, Kind: NotJudged, Unread: []string{"the reviews of #4"}},
			}, "#3 waits for the checks of #1 at abcdef0"},
			{"after a free one", []PullRequestVerdict{{Number: 3, Kind: Free}, {Number: 4, Kind: NotJudged, Unread: []string{"the reviews of #4"}}},
				"#4 waits for its reviews"},
			{"after one with no fact", []PullRequestVerdict{{Number: 3, Kind: NotJudged}, {Number: 4, Kind: NotJudged, Unread: []string{"the reviews of #4"}}},
				"#4 waits for its reviews"},
		} {
			if got, want := headTitle(row.verdicts, "main", nil), notJudgedPrefix+row.want; got != want {
				t.Errorf("%s: the title = %q, want %q", row.name, got, want)
			}
		}
	})
}

// A Not judged title names the pull request whose hold its fact decides where a judgement recorded
// one (PullRequestVerdict.Asked), after "waits for ": "it" where the titled pull request's own
// judgement recorded it, and the pull request whose judgement did where another pull request at
// the head brought the fact. A fact no judgement recorded names no holder.
func TestATitleNamesThePullRequestWhoseHoldItsFactDecides(t *testing.T) {
	t.Parallel()
	const checks = "the checks of #1 at abcdef0"
	for _, row := range []struct {
		name     string
		verdicts []PullRequestVerdict
		want     string
	}{
		{"its own judgement recorded the fact", []PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{checks}, Asked: map[string]int{checks: 1}}},
			"#3 waits for whether #1 holds it; the checks of #1 at abcdef0"},
		{"another pull request at the head recorded the fact", []PullRequestVerdict{
			{Number: 3, Kind: NotJudged, Unread: []string{checks}},
			{Number: 4, Kind: NotJudged, Unread: []string{checks}, Asked: map[string]int{checks: 1}},
		}, "#3 waits for whether #1 holds #4; the checks of #1 at abcdef0"},
		{"its own record before another's", []PullRequestVerdict{
			{Number: 3, Kind: NotJudged, Unread: []string{checks}, Asked: map[string]int{checks: 2}},
			{Number: 4, Kind: NotJudged, Unread: []string{checks}, Asked: map[string]int{checks: 1}},
		}, "#3 waits for whether #2 holds it; the checks of #1 at abcdef0"},
		{"a fact no judgement recorded", []PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{checks}, Asked: map[string]int{"the reviews of #1": 1}}},
			"#3 waits for the checks of #1 at abcdef0"},
	} {
		if got, want := headTitle(row.verdicts, "main", nil), notJudgedPrefix+row.want; got != want {
			t.Errorf("%s: the title = %q, want %q", row.name, got, want)
		}
	}
}

// A fact keeps the number and the cause that its first writer to give each gave, also through a
// merge of facts (combineHead), and a fact of the repository keeps no number.
func TestAFactKeepsTheNumberItsFirstWriterGave(t *testing.T) {
	t.Parallel()
	const reviews, queue = "the reviews of #3", "the merge queue of acme/widgets"
	var f facts
	f.add(reviews, "", 3)
	f.add(reviews, "GitHub answered 502", 4)
	f.add(reviews, "GitHub answered 404", 5)
	f.add(queue, "", 0)
	var merged facts
	merged.merge(f)
	for _, g := range []facts{f, merged} {
		if pulls := g.pulls(); len(pulls) != 1 || pulls[reviews] != 3 {
			t.Fatalf("the numbers = %v, want 3 for %s alone", pulls, reviews)
		}
		if causes := g.causes(); len(causes) != 1 || causes[reviews] != "GitHub answered 502" {
			t.Fatalf("the causes = %v, want GitHub answered 502 for %s alone", causes, reviews)
		}
	}
}

// A conflict fact of the replay keeps the number of the layer whose conflict it asks about, the
// first pull request its words name, and that layer is its one member, also where the layer is the
// lower layer of the subject's stack: #2 is the upper layer of #1, and #3 ranks above both.
func TestAReplayConflictFactKeepsTheNumberOfItsLayer(t *testing.T) {
	t.Parallel()
	pull := func(number int, head, branch, base, rank string) PullRequest {
		place := deliveryrank.Base{Board: rank}
		baseHead := "base"
		if base == "one" {
			baseHead = "lower"
		}
		return PullRequest{
			Number: number, Head: head, HeadRef: branch, BaseRef: base, FactsHead: head, ChecksHead: head,
			Rank:       DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}},
			StackKnown: true,
			GitHubReadiness: &GitHubReadiness{
				Head: head, BaseRef: base, Base: baseHead, Review: "APPROVED", Conflict: MergeableYes,
				Rules: &GitHubReadinessRules{Ref: "main", Checks: BranchRules{Read: true}},
			},
		}
	}
	lower, upper := pull(1, "lower", "one", "main", "50"), pull(2, "upper", "two", "one", "50")
	lower.Stack, upper.Stack = &StackPlace{Number: 7, Trunk: "main"}, &StackPlace{Number: 7, Trunk: "main"}
	w := newWindow(Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base",
		PullRequests: []PullRequest{lower, upper, pull(3, "peer", "three", "main", "10")}})
	inputs, _ := w.relevantFacts(w.completionIndex(), []int{1}, Answers{}, false)
	layers := map[int]bool{}
	for _, f := range inputs {
		if f.key.kind != replayConflict {
			continue
		}
		var layer, other int
		if _, err := fmt.Sscanf(f.key.name, "the conflict of #%d with #%d", &layer, &other); err != nil {
			t.Fatalf("the conflict fact %q: %v", f.key.name, err)
		}
		if f.pull != layer || len(f.members) != 1 || w.prs[f.members[0]].Number != layer {
			t.Fatalf("%q has the number %d and the members %v, want %d and #%d alone", f.key.name, f.pull, f.members, layer, layer)
		}
		layers[layer] = true
	}
	if !layers[1] || !layers[2] {
		t.Fatalf("#2's replay has conflict facts of the layers %v, want #1 and #2", layers)
	}
}

// A confirmed run posted with another title and the same conclusion is patched to the new title,
// not created again: the conclusion stands, and only a new run's CI settlement wakes a merger.
func TestTheNewWordsOfANotJudgedTitlePatchThePostedRun(t *testing.T) {
	t.Parallel()
	v := HeadVerdict{Head: "h", Conclusion: "action_required", Summary: "the lines of h",
		PullRequests: []PullRequestVerdict{{Number: 15268, Kind: NotJudged, Unread: []string{"the checks of #6887 at 534ef73"}}}}
	v.Title = headTitle(v.PullRequests, "main", nil)
	rows := map[string]verdictRow{"h": {id: 7, conclusion: "action_required", title: "Not judged: the checks of #6887 at 534ef73", summary: summarySHA(v.Summary), confirmed: true}}
	creates, patches, _, _, _ := planPosts([]HeadVerdict{v}, rows, nil, nil)
	if len(creates) != 0 || len(patches) != 1 || patches[0].row.id != 7 || patches[0].verdict.Title != "Not judged: #15268 waits for the checks of #6887 at 534ef73" {
		t.Fatalf("the plan creates %+v and patches %+v, want one patch of run 7 to the new title and no create", creates, patches)
	}
}
