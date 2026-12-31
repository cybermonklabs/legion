package mergewindow

import (
	"strings"
	"testing"
	"unicode/utf8"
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
		{"its own fact sorted after another pull request's", []string{checks, owners}, map[string]int{checks: 6887, owners: 15268},
			"Not judged: #15268 waits for its code owners"},
		{"another pull request's fact alone", []string{checks}, map[string]int{checks: 6887},
			"Not judged: #15268 waits for the checks of #6887 at 534ef73"},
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
		{"facts of the repository", []string{"the merge queue of acme/widgets", checks}, map[string]int{checks: 6887},
			"Not judged: #15268 waits for the merge queue of acme/widgets"},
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

// A Not judged title says each fact that a pull request's readiness, rank, stack, bot take, carry
// and conflict questions name for it with "its" or "it", the facts of other pull requests and of
// the repository as their lines say them, and a gives-way title names its first fact. A title over
// GitHub's 255 bytes is cut and shows "…".
func TestATitleSaysTheFactsOfItsPullRequestAsIts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		unread []string
		want   string
	}{
		{[]string{"the checks of #3 at abcdef0"}, "#3 waits for its checks at abcdef0"},
		{[]string{"the state of #3 at abcdef0"}, "#3 waits for its state at abcdef0"},
		{[]string{"the approval check of #3 at abcdef0"}, "#3 waits for its approval check at abcdef0"},
		{[]string{"the code owners of #3"}, "#3 waits for its code owners"},
		{[]string{"the reviews of #3"}, "#3 waits for its reviews"},
		{[]string{"the queue of #3"}, "#3 waits for its queue"},
		{[]string{"the stack of #3, not up to date"}, "#3 waits for its stack, not up to date"},
		{[]string{"the review rules of #3's base"}, "#3 waits for the review rules of its base"},
		{[]string{"the rule required_signatures of #3's base"}, "#3 waits for the rule required_signatures of its base"},
		{[]string{"the Dispatch results of #3's issue"}, "#3 waits for the Dispatch results of its issue"},
		{[]string{"the Dispatch issue of #3"}, "#3 waits for its Dispatch issue"},
		{[]string{"the delivery rank of the Dispatch issue of #3 (board not read)"}, "#3 waits for the delivery rank of its Dispatch issue (board not read)"},
		{[]string{"the Dispatch results of the issue of #3"}, "#3 waits for the Dispatch results of its issue"},
		{[]string{"whether the approval of #3 carries to its head"}, "#3 waits for whether its approval carries to its head"},
		{[]string{"the conflict of #3 with #1"}, "#3 waits for its conflict with #1"},
		{[]string{"GitHub's review decision of #3 at abcdef0"}, "#3 waits for GitHub's review decision of it at abcdef0"},
		{[]string{"GitHub's mergeable answer of #3"}, "#3 waits for GitHub's mergeable answer of it"},
		{[]string{"the owners of docs/ in #3"}, `#3 waits for the owners of "docs/" in it`},
		{[]string{"whether the merge bot takes #3"}, "#3 waits for whether the merge bot takes it"},
		{[]string{"the delivery rank of #3"}, "#3 waits for its delivery rank"},
		{[]string{"the state of #3"}, "#3 waits for its state"},
		{[]string{"the stack of #3"}, "#3 waits for its stack"},
		{[]string{"the own_ci of #3"}, "#3 waits for its own_ci"},
		{[]string{"the owners of docs/notes in #30/guide.md in #3"}, `#3 waits for the owners of "docs/notes in #30/guide.md" in it`},
		{[]string{"the conflict of #30 with #3"}, "#3 waits for the conflict of #30 with it"},
		{[]string{"the delivery rank (see the Dispatch issue of #3)"}, "#3 waits for the delivery rank (see its Dispatch issue)"},
		{[]string{"the checks of #30 at abcdef0"}, "#3 waits for the checks of #30 at abcdef0"},
		{[]string{"GitHub not read yet"}, "#3 waits for a complete read of GitHub"},
		{[]string{"the merge queue of acme/widgets"}, "#3 waits for the merge queue of acme/widgets"},
		{[]string{"the merge bot's groups, exclusions and issue results of acme/widgets"}, "#3 waits for the merge bot's groups, exclusions and issue results of acme/widgets"},
		{[]string{"the owners of docs/ticket#3/guide.md in #30"}, `#3 waits for the owners of "docs/ticket#3/guide.md" in #30`},
		{[]string{"the owners of docs/using the owners of #3/guide.md in #30"}, `#3 waits for the owners of "docs/using the owners of #3/guide.md" in #30`},
		{[]string{"the owners of docs/line#3/\n修正\t\r\u0085.go in #30"}, `#3 waits for the owners of "docs/line#3/\n修正\t\r\u0085.go" in #30`},
		{[]string{"the owners of docs/line\u2028break\u2029end\u202e03#.go in #30"}, `#3 waits for the owners of "docs/line\u2028break\u2029end\u202e03#.go" in #30`},
		{[]string{"the owners of docs/\xff.go in #30"}, `#3 waits for the owners of "docs/\xff.go" in #30`},
		{[]string{`the owners of docs/a\nb.go in #30`}, `#3 waits for the owners of "docs/a\\nb.go" in #30`},
		{[]string{`the owners of docs/say "hi" in #3.md in #30`}, `#3 waits for the owners of "docs/say \"hi\" in #3.md" in #30`},
		{[]string{"the owners of docs/notes in #32 guide.md in #3"}, `#3 waits for the owners of "docs/notes in #32 guide.md" in it`},
		{[]string{"the delivery rank of the Dispatch issue of #3 (board\u2028read)"}, `#3 waits for the delivery rank of its Dispatch issue (board\u2028read)`},
		{[]string{"the notes of x#3x"}, "#3 waits for the notes of x#3x"},
		{[]string{"the notes of ##3"}, "#3 waits for the notes of ##3"},
		{[]string{"a note of #3'something"}, "#3 waits for a note of #3'something"},
		{[]string{"", "the reviews of #1"}, "#3 waits for the reviews of #1"},
		{[]string{"the owners of docs/of #3 notes/x in #30"}, `#3 waits for the owners of "docs/of #3 notes/x" in #30`},
		{[]string{"the note of #3'something"}, "#3 waits for the note of #3'something"},
		{[]string{"", ""}, "#3 waits for an unread fact"},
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
		if got, want := title("the checks of "+strings.Repeat("a", 211)+"#30 at abcdef0"), notJudgedPrefix+"#3 waits for the checks of…"; got != want {
			t.Errorf("a cut through a number = %q, want %q", got, want)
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

// A fact keeps the number of the pull request that its first writer gave, also through a merge of
// facts (combineHead), and a fact of the repository keeps none.
func TestAFactKeepsTheNumberItsFirstWriterGave(t *testing.T) {
	t.Parallel()
	var f facts
	f.add("the reviews of #3", "", 3)
	f.add("the reviews of #3", "", 4)
	f.add("the merge queue of acme/widgets", "", 0)
	var merged facts
	merged.merge(f)
	for _, g := range []facts{f, merged} {
		if len(g.pulls) != 1 || g.pulls["the reviews of #3"] != 3 {
			t.Fatalf("the numbers = %v, want 3 for the reviews of #3 alone", g.pulls)
		}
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
