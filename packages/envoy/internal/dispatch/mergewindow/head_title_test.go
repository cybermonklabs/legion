package mergewindow

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
// the pull request and with "it" elsewhere, quotes the path of an owners fact, keeps the facts of
// other pull requests and of the repository as their lines say them, and escapes a rune that is not
// printable; one row for each rule. A gives-way title names its first fact. A title over GitHub's
// 255 bytes is cut and shows "…".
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
		{[]string{"the owners of docs/ in #3"}, `#3 waits for the owners of "docs/" in it`},
		{[]string{"the owners of docs/notes in #30/guide.md in #3"}, `#3 waits for the owners of "docs/notes in #30/guide.md" in it`},
		{[]string{"the owners of docs/of #3 notes/x in #30"}, `#3 waits for the owners of "docs/of #3 notes/x" in #30`},
		{[]string{"the owners of docs/line#3/\n修正\t\r\u0085.go in #30"}, `#3 waits for the owners of "docs/line#3/\n修正\t\r\u0085.go" in #30`},
		{[]string{`the owners of docs/a\nb.go in #30`}, `#3 waits for the owners of "docs/a\\nb.go" in #30`},
		{[]string{"the owners of docs/\xff.go in #30"}, `#3 waits for the owners of "docs/\xff.go" in #30`},
		{[]string{`the owners of docs/say "hi" in #3.md in #30`}, `#3 waits for the owners of "docs/say \"hi\" in #3.md" in #30`},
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
	t.Run("a long fact is cut to the title's bound", func(t *testing.T) {
		t.Parallel()
		verdicts := []PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{"the owners of " + strings.Repeat("a/", 200) + " in #3"}}}
		got := headTitle(verdicts, "main", nil)
		if len(got) > maxTitleBytes || !strings.HasPrefix(got, notJudgedPrefix+`#3 waits for the owners of "a/a/`) || !strings.HasSuffix(got, `"… in it`) {
			t.Fatalf("the title = %q (%d bytes), want the start of the path and %q within %d bytes", got, len(got), `"… in it`, maxTitleBytes)
		}
	})
	t.Run("a title takes every byte up to GitHub's 255", func(t *testing.T) {
		t.Parallel()
		title := func(fact string) string {
			return headTitle([]PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{fact}}}, "main", nil)
		}
		fits := strings.Repeat("a", 207)
		if got, want := title("the owners of "+fits+" in #30"), notJudgedPrefix+`#3 waits for the owners of "`+fits+`" in #30`; got != want || len(got) != 255 {
			t.Errorf("a title of 255 bytes = %q (%d bytes), want it whole", got, len(got))
		}
		if got := title("the owners of " + strings.Repeat("a", 300) + " in #30"); len(got) != 255 || !strings.HasSuffix(got, `a"… in #30`) {
			t.Errorf("a long title = %q (%d bytes), want 255 bytes ending %q", got, len(got), `a"… in #30`)
		}
		if got := title("the owners of " + strings.Repeat("a", 300) + " in #1234567890123"); len(got) != 255 || !strings.HasSuffix(got, `a"… in #1234567890123`) {
			t.Errorf("a long title = %q (%d bytes), want 255 bytes ending %q", got, len(got), `a"… in #1234567890123`)
		}
		if got, want := title("the owners of docs/"+strings.Repeat("a", 202)+"\t in #3"), notJudgedPrefix+`#3 waits for the owners of "docs/`+strings.Repeat("a", 200)+`"… in it`; got != want {
			t.Errorf("a title over 255 bytes only once escaped = %q (%d bytes), want %q", got, len(got), want)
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
	t.Run("a cut keeps the pull request a fact names whole", func(t *testing.T) {
		t.Parallel()
		prefix := notJudgedPrefix + `#3 waits for the owners of "`
		end := `"… in #30`
		check := func(fact string) {
			got := headTitle([]PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{fact}}}, "main", nil)
			path := strings.TrimSuffix(strings.TrimPrefix(got, prefix), end)
			if len(got) > maxTitleBytes || !utf8.ValidString(got) || !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, end) || strings.Contains(path, "#") {
				t.Errorf("the title = %q (%d bytes), want it within %d bytes, valid UTF-8, ending %q, with no # in the part of the path it keeps", got, len(got), maxTitleBytes, end)
			}
		}
		for _, after := range []string{"/", " notes/", ", "} {
			mid, cutAt := " in #32"+after, maxTitleBytes-len(end)-len(prefix)
			for n := cutAt - len(mid) - 2; n <= cutAt+1; n++ {
				check("the owners of " + strings.Repeat("a", n) + mid + "guide.md in #30")
			}
		}
		for _, pad := range []string{"", "a"} {
			check("the owners of " + pad + strings.Repeat("é", 200) + " in #30")
		}
	})
	t.Run("a cut path keeps its start up to its first # and whole escapes", func(t *testing.T) {
		t.Parallel()
		long := strings.Repeat("a", 220)
		for _, row := range []struct {
			number int
			fact   string
			want   string
		}{
			{3, "the owners of docs/ticket#32-" + long + ".md in #30", `#3 waits for the owners of "docs/ticket"… in #30`},
			{3, "the owners of docs/ticket… in #30", `#3 waits for the owners of "docs/ticket…" in #30`},
			{30, "the owners of docs/ticket#32-" + long + ".md in #30", `#30 waits for the owners of "docs/ticket"… in it`},
			{3, "the owners of " + strings.Repeat("\n", 12) + long + " in #30", `#3 waits for the owners of "` + strings.Repeat(`\n`, 12) + strings.Repeat("a", 180) + `"… in #30`},
			{3, "the owners of " + strings.Repeat("a", 203) + "\n" + long + " in #30", `#3 waits for the owners of "` + strings.Repeat("a", 203) + `"… in #30`},
			{3, "the owners of " + strings.Repeat("a", 203) + `"` + long + " in #30", `#3 waits for the owners of "` + strings.Repeat("a", 203) + `"… in #30`},
		} {
			got := headTitle([]PullRequestVerdict{{Number: row.number, Kind: NotJudged, Unread: []string{row.fact}}}, "main", nil)
			if want := notJudgedPrefix + row.want; got != want || len(got) > maxTitleBytes {
				t.Errorf("the title = %q (%d bytes), want %q", got, len(got), want)
			}
		}
	})
}

// A Not judged title names the pull request whose hold its fact decides where a judgement recorded
// one (PullRequestVerdict.Asked), after "waits for ": "it" where the titled pull request's own
// judgement recorded it, and the pull request whose judgement did where another pull request at
// the head brought the fact. A path keeps its quotes after those words, and a fact no judgement
// recorded names no holder.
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
		{"a path", []PullRequestVerdict{{Number: 3, Kind: NotJudged, Unread: []string{"the owners of src/#9.txt in #2"}, Asked: map[string]int{"the owners of src/#9.txt in #2": 2}}},
			`#3 waits for whether #2 holds it; the owners of "src/#9.txt" in #2`},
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
			GitConflict: &GitConflict{Head: head, Verdict: conflicts.VerdictClean},
		}
	}
	lower, upper := pull(1, "lower", "one", "main", "50"), pull(2, "upper", "two", "one", "50")
	lower.Stack, upper.Stack = &StackPlace{Number: 7, Trunk: "main"}, &StackPlace{Number: 7, Trunk: "main"}
	w := newWindow(Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base",
		PullRequests: []PullRequest{lower, upper, pull(3, "peer", "three", "main", "10")}})
	inputs, _ := w.relevantFacts(w.completionIndex(), []int{1}, Answers{}, false, true)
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

// TestABaseConflictTitleKeepsToTheLimit: a pull request that conflicts with the default branch gets
// a title within GitHub's 255 bytes whatever the branch's name, here a valid name of 120 bytes. A
// short name stays in the title.
func TestABaseConflictTitleKeepsToTheLimit(t *testing.T) {
	t.Parallel()
	verdicts := []PullRequestVerdict{{Number: 1, Kind: ConflictsWithBase}}
	if got, want := headTitle(verdicts, "main", nil), "#1 conflicts with main: GitHub holds it until main is merged in"; got != want {
		t.Fatalf("the title = %q; want %q", got, want)
	}
	if got := headTitle(verdicts, strings.Repeat("b", 120), nil); len(got) > maxTitleBytes || !strings.HasPrefix(got, "#1 conflicts with ") {
		t.Fatalf("the title = %q (%d bytes); want the conflict of #1 within %d bytes", got, len(got), maxTitleBytes)
	}
}

// TestASummaryKeepsEveryLineThatFits: where the lines of a head's pull requests fit in the summary,
// the summary holds each of them, also a last line shorter than the note that counts lines left
// out. Information then follows a line as far as the room left holds it: in full, else in brief,
// else not at all.
func TestASummaryKeepsEveryLineThatFits(t *testing.T) {
	t.Parallel()
	const short = "#2: short."
	for fill := MaxSummaryBytes - len(settlementNotice) - 400; fill <= MaxSummaryBytes-len(settlementNotice); fill += 7 {
		long := "#1 " + strings.Repeat("x", fill-len("#1 ")-len("\n\n")-len(short))
		got := summary([]PullRequestVerdict{{Number: 1, Line: long}, {Number: 2, Line: short}})
		if want := settlementNotice + long + "\n\n" + short; got != want {
			t.Fatalf("lines of %d bytes in all: the summary of %d bytes ends %q; want both lines whole, %d bytes", fill, len(got), got[max(0, len(got)-200):], len(want))
		}
	}
	info := PullRequestVerdict{Number: 3, Line: "#3: its line.", information: "As information only: " + strings.Repeat("i", 1000) + ".", informationBrief: "As information only: brief."}
	for _, row := range []struct {
		name string
		room int
		want string
	}{
		{"room for all of it", len(" ") + len(info.information), info.information},
		{"room for the brief form only", len(info.information), info.informationBrief},
		{"no room", len(info.informationBrief), ""},
	} {
		filler := "#4 " + strings.Repeat("x", MaxSummaryBytes-len(settlementNotice)-len(info.Line)-len("\n\n")-row.room-len("#4 "))
		want := settlementNotice + info.Line
		if row.want != "" {
			want += " " + row.want
		}
		want += "\n\n" + filler
		if got := summary([]PullRequestVerdict{info, {Number: 4, Line: filler}}); got != want {
			t.Fatalf("%s: the summary of %d bytes starts %.200q; want %d bytes, starting %.200q", row.name, len(got), got[len(settlementNotice):], len(want), want[len(settlementNotice):])
		}
	}
}

// TestAQueueStayKeepsEveryLineThatFits: a run kept while a queue place is not read again gives its
// reason first, and then the lines of its pull requests within the room left, so information gives
// way before a line does.
func TestAQueueStayKeepsEveryLineThatFits(t *testing.T) {
	t.Parallel()
	info := PullRequestVerdict{Number: 1, Line: "#1: its line.", information: "As information only: " + strings.Repeat("i", 1000) + ".", informationBrief: "As information only: brief."}
	filler := "#2 " + strings.Repeat("x", MaxSummaryBytes-len(settlementNotice)-len(info.Line)-len(" ")-len(info.information)-len("\n\n")-100-len("#2 "))
	v := HeadVerdict{PullRequests: []PullRequestVerdict{info, {Number: 2, Line: filler}}}
	v.Summary = summary(v.PullRequests)
	if !strings.Contains(v.Summary, info.information) {
		t.Fatal("control: the summary of the head holds #1's information in full")
	}
	if got := queueStaySummary(v, []int{1}); len(got) > MaxSummaryBytes || !strings.Contains(got, info.Line) || !strings.HasSuffix(got, filler) {
		t.Fatalf("the queue stay's summary of %d bytes ends %q; want both lines whole within %d bytes", len(got), got[max(0, len(got)-120):], MaxSummaryBytes)
	}
}

// TestAConflictCountsTheFilesItDoesNotName: where git names fewer files than conflict, the line
// counts the others, also where it names none.
func TestAConflictCountsTheFilesItDoesNotName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		files []string
		count int
		want  string
	}{
		{nil, 0, "files git does not name"},
		{nil, 1, "1 file that git does not name here"},
		{nil, 4, "4 files that git does not name here"},
		{[]string{"a.txt"}, 3, "`a.txt` and 2 more files"},
		{[]string{"a.txt"}, 2, "`a.txt` and 1 more file"},
	} {
		if got := filesText(row.files, row.count); got != row.want {
			t.Fatalf("filesText(%q, %d) = %q; want %q", row.files, row.count, got, row.want)
		}
	}
}
