package replay

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// judgeRecord is a record with no git behind it: #1 (KK-1, P1) and #2 (KK-2, P2) on main, each
// approved at its head and each conflicting with the other at the base where answered, and #3
// (no Dispatch issue) based on another branch.
func judgeRecord(answered bool) *Record {
	p1, p2 := 1, 2
	pull := func(n int, head, base, issue string) Pull {
		opened := at(-time.Hour)
		return Pull{Number: n, HeadRef: fmt.Sprintf("b%d", n), Opened: opened,
			States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: head}}, Bases: []BaseAt{{At: opened, Ref: base}},
			Reviews:     []Review{{ID: int64(n), Author: "alice", State: "APPROVED", Commit: head, SubmittedAt: opened, WriteAccess: true}},
			Attribution: []AttributionAt{{At: opened, Issue: issue}}}
	}
	rec := &Record{Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
		Main: []MainAt{{At: at(-2 * time.Hour), SHA: recSHA('a')}},
		Issues: []Issue{
			{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
			{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
		},
		Pulls:   []Pull{pull(1, recSHA('b'), "main", "KK-1"), pull(2, recSHA('c'), "main", "KK-2"), pull(3, recSHA('d'), "other", "")},
		Commits: []string{recSHA('a'), recSHA('b'), recSHA('c'), recSHA('d')},
	}
	if answered {
		conflict := conflicts.VerdictConflict
		rec.Answers = []BaseAnswers{{Base: 0, Added: [][3]int{{0, 1, 2}, {0, 2, 1}},
			Other: []Answer{{Question: [3]int{0, 1, 2}, Verdict: conflict}, {Question: [3]int{0, 2, 1}, Verdict: conflict}}}}
		rec.AnswerSets = []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: []int{0}}}
	}
	return rec
}

// The judge decides each rule from the record alone, whatever the posts say: #1, the top ready
// pull request, posted held by #2, which ranks below it, breaks (a) and (c); #2 posted free while
// it conflicts with #1 breaks (b). A line of a pull request based on another branch, and a post
// that matched no structured verdict, are unchecked; and an answer the record lacks leaves (b)
// unchecked where (a) still breaks on the holder's rank.
func TestJudgeDecidesEachRuleFromTheRecordAlone(t *testing.T) {
	post := func(head byte, conclusion string, lines ...mergewindow.PullRequestVerdict) Post {
		p := Post{At: at(time.Minute), Head: recSHA(head), Method: http.MethodPost, Conclusion: conclusion}
		if lines != nil {
			p.Verdict = &mergewindow.HeadVerdict{Head: recSHA(head), Conclusion: conclusion, PullRequests: lines}
		}
		return p
	}
	res := &Result{Posts: []Post{
		post('b', "failure", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 2, Layer: 1}}}),
		post('c', "success", mergewindow.PullRequestVerdict{Number: 2, Kind: mergewindow.Free}),
		post('d', "success", mergewindow.PullRequestVerdict{Number: 3, Kind: mergewindow.Free}),
		post('c', "success"),
	}}
	found := func(j Judgement) (breaks, unchecked []string) {
		for _, b := range j.Breaks {
			breaks = append(breaks, fmt.Sprintf("(%s) #%d post %d", b.Rule, b.Pull, b.Post))
		}
		for _, u := range j.Unchecked {
			unchecked = append(unchecked, fmt.Sprintf("(%s) #%d post %d", u.Rule, u.Pull, u.Post))
		}
		return breaks, unchecked
	}
	for _, row := range []struct {
		name              string
		answered          bool
		breaks, unchecked []string
	}{
		{"with the answers", true, []string{"(a) #1 post 0", "(c) #1 post 0", "(b) #2 post 1"}, []string{"() #3 post 2", "() #0 post 3"}},
		{"without them", false, []string{"(a) #1 post 0", "(c) #1 post 0"}, []string{"(b) #2 post 1", "() #3 post 2", "() #0 post 3"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rec := judgeRecord(row.answered)
			if err := rec.Validate(); err != nil {
				t.Fatalf("the record: %v", err)
			}
			j := Judge(rec, res)
			report := NewReport(rec, res, j, Merges(rec, res))
			breaks, unchecked := found(j)
			if !slices.Equal(breaks, row.breaks) || !slices.Equal(unchecked, row.unchecked) {
				t.Errorf("the judge found breaks %v and unchecked %v, want %v and %v:\n%s", breaks, unchecked, row.breaks, row.unchecked, report)
			}
			if report.Ok() || ExitCode(report) != 1 {
				t.Errorf("the report is Ok (exit code %d):\n%s", ExitCode(report), report)
			}
			wantAnswersLine := fmt.Sprintf("answers: %s method %d shard all at 1 bases", recSHA('f'), conflicts.MethodVersion)
			if gotLine := strings.Contains(report.String(), wantAnswersLine); gotLine != row.answered {
				t.Errorf("report contains %q = %v, want %v:\n%s", wantAnswersLine, gotLine, row.answered, report)
			}
		})
	}
}

// Where a holder's native stack is read on the default branch and every open layer above it has
// its stack, readiness and rank read, B3 computes the holder's exact effective rank: #2 (P2,
// stack 7 on main) with #3 (no stack, no Dispatch issue) based on #2's head branch holds only at
// its own P2 rank, so #1 (P1) held by #2 breaks (a). Where #2's stack is unread and a ready upper
// layer outranks #1, or an upper layer's readiness is unread, (a) stays open naming the record's
// Unread.
func TestJudgeDecidesAReadStackHoldersRankAndLeavesAnUnreadOneOpen(t *testing.T) {
	t.Parallel()
	seven := 7
	head := strings.Repeat("b", 40)
	res := &Result{Posts: []Post{{At: at(time.Minute), Head: head, Method: http.MethodPost, Conclusion: "failure",
		Verdict: &mergewindow.HeadVerdict{Head: head, Conclusion: "failure", PullRequests: []mergewindow.PullRequestVerdict{
			{Number: 1, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 2, Layer: 1}}}}}}}}

	t.Run("read stack with upper layer outside stack breaks (a)", func(t *testing.T) {
		t.Parallel()
		rec := judgeRecord(true)
		rec.Pulls[1].Stacks = []StackAt{{At: rec.Pulls[1].Opened, Number: &seven, Trunk: "main"}}
		rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[1].HeadRef}}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		j := Judge(rec, res)
		if !slices.ContainsFunc(j.Breaks, func(b Break) bool { return b.Rule == RuleHeld && b.Pull == 1 }) {
			t.Errorf("the judge found breaks %+v, want an (a) break on #1", j.Breaks)
		}
		if len(j.Unchecked) != 0 {
			t.Errorf("the judge left %+v unchecked, want none", j.Unchecked)
		}
	})
	t.Run("read stack with upper layer of unread readiness leaves (a) open", func(t *testing.T) {
		t.Parallel()
		rec := judgeRecord(true)
		rec.Pulls[1].Stacks = []StackAt{{At: rec.Pulls[1].Opened, Number: &seven, Trunk: "main"}}
		rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[1].HeadRef}}
		rec.Pulls[2].Stacks = []StackAt{{At: rec.Pulls[2].Opened, Number: &seven, Trunk: "main"}}
		rec.Unread = []Unread{{Fact: "the reviews of #3", Pull: 3, Kind: UnreadReviews, From: at(0), To: at(time.Hour)}}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		j := Judge(rec, res)
		if slices.ContainsFunc(j.Breaks, func(b Break) bool { return b.Rule == RuleHeld }) {
			t.Errorf("the judge broke (a): %+v", j.Breaks)
		}
		var held []Unchecked
		for _, u := range j.Unchecked {
			if u.Rule == RuleHeld {
				held = append(held, u)
			}
		}
		if len(held) != 1 || held[0].Pull != 1 || held[0].Unread != &rec.Unread[0] {
			t.Fatalf("the judge left (a) unchecked as %+v, want one on #1 naming %+v", held, rec.Unread[0])
		}
	})
	t.Run("unread stack with ready higher-rank upper layer leaves (a) open", func(t *testing.T) {
		t.Parallel()
		rec := judgeRecord(true)
		p0 := 0
		rec.Issues = append(rec.Issues, Issue{Key: "KK-10", Project: "KK", Number: 10, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p0, Rank: "0"}}})
		rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[1].HeadRef}}
		rec.Pulls[2].Attribution = []AttributionAt{{At: rec.Pulls[2].Opened, Issue: "KK-10"}}
		rec.Unread = []Unread{{Fact: "the stack of #2", Pull: 2, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		j := Judge(rec, res)
		if slices.ContainsFunc(j.Breaks, func(b Break) bool { return b.Rule == RuleHeld }) {
			t.Errorf("the judge broke (a): %+v", j.Breaks)
		}
		var held []Unchecked
		for _, u := range j.Unchecked {
			if u.Rule == RuleHeld {
				held = append(held, u)
			}
		}
		if len(held) != 1 || held[0].Pull != 1 || held[0].Unread != &rec.Unread[0] {
			t.Fatalf("the judge left (a) unchecked as %+v, want one on #1 naming %+v", held, rec.Unread[0])
		}
	})
}

// Where a rule's facts at a post's moment hold a fact that the record holds as unread, the judge
// leaves that rule unchecked for the post and names that Unread of the record, as data: the queue
// stays of a queued pull request leave (d) unchecked at its head's posts that are no success, as
// #4601's did in legion's week to 2026-11-29, and a holder's reviews, or Dispatch's issue of it,
// leave (a) and (c) unchecked. None of them is a break or a reason to fail: the report is Ok and
// exits 0, and it prints each item's unread fact with its kind and span. An unchecked item that
// no Unread of the record explains (a line of a pull request at a head the record does not hold it
// at) names none and fails the report; so does one on a post that is a new success, whatever fact
// it names, and (e) is still checked on that post.
func TestJudgeNamesTheUnreadFactOfAnUncheckedItem(t *testing.T) {
	t.Parallel()
	post := func(d time.Duration, head byte, conclusion string, line mergewindow.PullRequestVerdict) Post {
		return Post{At: at(d), Head: recSHA(head), Method: http.MethodPost, Conclusion: conclusion,
			Verdict: &mergewindow.HeadVerdict{Head: recSHA(head), Conclusion: conclusion, PullRequests: []mergewindow.PullRequestVerdict{line}}}
	}
	unreadOfOne := func(fact, kind string) []Unread {
		return []Unread{{Fact: fact, Pull: 1, Kind: kind, From: at(0), To: at(time.Hour)}}
	}
	queued := mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Queued}
	heldByOne := mergewindow.PullRequestVerdict{Number: 2, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 1, Layer: 1}}}
	for _, row := range []struct {
		name   string
		unread []Unread
		// queued puts #1 in the merge queue from before the window.
		queued            bool
		posts             []Post
		breaks, unchecked []string
		// named is whether each unchecked item names the record's one Unread.
		named   bool
		reasons []string
	}{
		{
			name:   "the queue stays of a queued pull request leave (d) unchecked",
			unread: unreadOfOne("the merge queue stays of #1", UnreadQueue), queued: true,
			posts:     []Post{post(time.Minute, 'b', "failure", queued), post(2*time.Minute, 'b', "failure", queued)},
			unchecked: []string{"(d) #1 post 0", "(d) #1 post 1"}, named: true,
		},
		{
			name:      "a holder's reviews leave (a) and (c) unchecked",
			unread:    unreadOfOne("the reviews of #1", UnreadReviews),
			posts:     []Post{post(time.Minute, 'c', "failure", heldByOne)},
			unchecked: []string{"(a) #2 post 0", "(c) #2 post 0"}, named: true,
		},
		{
			name:      "Dispatch's issue of a holder leaves (a) and (c) unchecked",
			unread:    unreadOfOne("the Dispatch issue of #1", UnreadAttribution),
			posts:     []Post{post(time.Minute, 'c', "failure", heldByOne)},
			unchecked: []string{"(a) #2 post 0", "(c) #2 post 0"}, named: true,
		},
		{
			name:      "a line at a head the record does not hold its pull request at names no unread fact",
			posts:     []Post{post(time.Minute, 'e', "failure", heldByOne)},
			unchecked: []string{"() #2 post 0"},
			reasons:   []string{"1 unchecked items that name no unread fact of the record"},
		},
		{
			name:   "an unchecked item on a new success fails the report, and (e) is still checked there",
			unread: unreadOfOne("the Dispatch issue of #1", UnreadAttribution),
			posts:  []Post{post(time.Minute, 'b', "success", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free})},
			breaks: []string{"(e) #1 post 0"}, unchecked: []string{"(b) #1 post 0"}, named: true,
			reasons: []string{"1 rule breaks", "1 unchecked items whose verdict posts a new success"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rec := judgeRecord(true)
			rec.Unread = row.unread
			if row.queued {
				rec.Pulls[0].Queue = []QueueStay{{Entered: at(-30 * time.Minute)}}
			}
			if err := rec.Validate(); err != nil {
				t.Fatalf("the record: %v", err)
			}
			res := &Result{Posts: row.posts}
			j := Judge(rec, res)
			report := NewReport(rec, res, j, Merges(rec, res))
			var breaks, unchecked []string
			for _, b := range j.Breaks {
				breaks = append(breaks, fmt.Sprintf("(%s) #%d post %d", b.Rule, b.Pull, b.Post))
			}
			for _, u := range j.Unchecked {
				unchecked = append(unchecked, fmt.Sprintf("(%s) #%d post %d", u.Rule, u.Pull, u.Post))
				if named := u.Unread != nil; named != row.named || named && u.Unread != &rec.Unread[0] {
					t.Errorf("the unchecked (%s) on #%d at post %d names the Unread %v, want the record's own %v (named %v): %s", u.Rule, u.Pull, u.Post, u.Unread, rec.Unread, row.named, u.Reason)
				}
			}
			if !slices.Equal(breaks, row.breaks) || !slices.Equal(unchecked, row.unchecked) {
				t.Errorf("the judge found breaks %v and unchecked %v, want %v and %v:\n%s", breaks, unchecked, row.breaks, row.unchecked, report)
			}
			code := 0
			if len(row.reasons) > 0 {
				code = 1
			}
			if !slices.Equal(report.Reasons(), row.reasons) || report.Ok() != (code == 0) || ExitCode(report) != code {
				t.Errorf("the report gives the reasons %q and exit code %d, want %q and %d:\n%s", report.Reasons(), ExitCode(report), row.reasons, code, report)
			}
			says := "    names no unread fact of the record\n"
			if row.named {
				u := rec.Unread[0]
				says = fmt.Sprintf("    unread fact: %s (%s, from %s to %s)\n", u.Fact, u.Kind, stamp(u.From), stamp(u.To))
			}
			if !strings.Contains(report.String(), says) {
				t.Errorf("the report does not say %q of its unchecked items:\n%s", says, report)
			}
		})
	}
}

// judged replays rec with opt and answers the judge's judgement, R4's merges and the report.
func judged(t *testing.T, rec *Record, opt Options) (*Result, Judgement, []BrokenMerge, Report) {
	t.Helper()
	res := replayedWith(t, rec, opt)
	judgement := Judge(rec, res)
	merges := Merges(rec, res)
	report := NewReport(rec, res, judgement, merges)
	rules := map[Rule]int{}
	for _, b := range judgement.Breaks {
		rules[b.Rule]++
	}
	t.Logf("%d posts; %d rule checks decided; %d breaks %v; %d unchecked items; exit code %d",
		len(res.Posts), judgement.Checked, len(judgement.Breaks), rules, report.Unchecked(), ExitCode(report))
	return res, judgement, merges, report
}

// With the true evaluator the fixture's replay breaks no rule and leaves no check undecided, and
// R4 lists the one merge that broke ready work of higher rank, with the window's verdict at its
// entry. Each planted fault makes the judge name a break of the rule the fault breaks, the report
// not Ok and the command's exit decision non-zero. The control QueueRanksFirst makes the window
// hold #10 (P1) behind #9 (P3), an entry already in the merge queue whose head would receive a
// conflict from #10's, and the judge decides that hold and finds no break in the replay (R25).
//
// The true evaluator holds a pull request behind an entry already in the merge queue at any rank
// (R25, dispatch://INFRA-7805): it holds #10 behind the queued #9 and breaks no rule.
func TestReplayFindsAVerdictThatBreaksARule(t *testing.T) {
	requireDatabaseInCI(t)
	rec := fixture(t)
	t.Run("the true evaluator", func(t *testing.T) {
		t.Parallel()
		_, judgement, merges, report := judged(t, rec, Options{})
		if judgement.Checked == 0 || len(judgement.Breaks) > 0 || len(judgement.Unchecked) > 0 || !report.Ok() || ExitCode(report) != 0 {
			t.Errorf("the true evaluator's replay is not proved:\n%s", report)
		}
		if len(merges) != 1 {
			t.Fatalf("R4 lists %d merges, want #6's merge, which broke #5:\n%s", len(merges), report)
		}
		m := merges[0]
		held := m.Verdict != nil && m.Verdict.Kind == mergewindow.Held &&
			slices.ContainsFunc(m.Verdict.Holders, func(h mergewindow.Holder) bool { return h.Number == 5 })
		if m.Merged != 6 || m.Broken != 5 || !m.Queued || m.Unchecked != "" || !held || m.BaseFrom != BaseFromMergeCommit {
			t.Errorf("R4 lists %+v, want #6's merge breaking #5 with BaseFrom %q, held by #5 when it entered the queue:\n%s", m, BaseFromMergeCommit, report)
		}
		if want := "(base from " + BaseFromMergeCommit + ")"; !strings.Contains(report.String(), want) {
			t.Errorf("report does not name %q:\n%s", want, report)
		}
	})
	for _, fault := range Faults() {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			_, judgement, _, report := judged(t, rec, Options{Plant: fault.Plant})
			if !slices.ContainsFunc(judgement.Breaks, func(b Break) bool { return b.Rule == fault.Breaks }) {
				t.Errorf("the judge names no break of (%s) %s:\n%s", fault.Breaks, fault.Breaks.Text(), report)
			}
			if fault.Name == "StackLeftOut" && !slices.ContainsFunc(judgement.Breaks, func(b Break) bool {
				return b.Rule == RuleFree && b.Pull == 16 && strings.Contains(strings.Join(b.Facts, "; "), "lent P1")
			}) {
				t.Errorf("StackLeftOut did not break (b) on #16 against #14's lent rank:\n%s", report)
			}
			if report.Ok() || ExitCode(report) == 0 {
				t.Errorf("the report is Ok with the fault planted (exit code %d):\n%s", ExitCode(report), report)
			}
		})
	}
	t.Run("a hold by an entry already in the queue", func(t *testing.T) {
		t.Parallel()
		res, judgement, _, report := judged(t, rec, Options{Plant: QueueRanksFirst})
		if len(judgement.Breaks) > 0 {
			t.Errorf("the judge breaks a rule where the window holds behind entries already in the merge queue:\n%s", report)
		}
		held := 0
		for k, post := range res.Posts {
			if post.Verdict == nil {
				continue
			}
			for _, v := range post.Verdict.PullRequests {
				if v.Number != 10 || v.Kind != mergewindow.Held || !slices.ContainsFunc(v.Holders, func(h mergewindow.Holder) bool { return h.Number == 9 }) {
					continue
				}
				held++
				for _, u := range judgement.Unchecked {
					if u.Post == k && u.Pull == 10 {
						t.Errorf("the judge leaves (%s) of #10's line held by #9 at %s unchecked: %s", u.Rule, stamp(post.At), u.Reason)
					}
				}
				// The line alone is decided by (a) for each holder and (c), each counted in Checked.
				verdict := *post.Verdict
				verdict.PullRequests = []mergewindow.PullRequestVerdict{v}
				alone := post
				alone.Verdict = &verdict
				one := Judge(rec, &Result{Posts: []Post{alone}})
				if want := len(v.Holders) + 1; one.Checked != want || len(one.Breaks) > 0 || len(one.Unchecked) > 0 {
					t.Errorf("the judge decides #10's line held by %v at %s with %d checks, breaks %+v and unchecked %+v, want %d checks and none",
						v.Holders, stamp(post.At), one.Checked, one.Breaks, one.Unchecked, want)
				}
			}
		}
		if held == 0 {
			t.Errorf("no post holds #10 behind the queued #9:\n%s", strings.Join(postLines(res), "\n"))
		}
		// B3 on the fixture's read stack (#14 P3 + #15 P1 in stack 1; #16 P2 conflicts with #14):
		// the evaluator lends #14 #15's P1 rank, holds #16 behind #14, and frees #14 and #15;
		// the judge decides every verdict with no break and no unchecked item.
		stackHeld, fourteenFree, fifteenFree := 0, 0, 0
		for _, post := range res.Posts {
			if post.Verdict == nil {
				continue
			}
			for _, v := range post.Verdict.PullRequests {
				switch {
				case v.Number == 16 && v.Kind == mergewindow.Held && slices.ContainsFunc(v.Holders, func(h mergewindow.Holder) bool { return h.Number == 14 }):
					stackHeld++
				case v.Number == 14 && v.Kind == mergewindow.Free:
					fourteenFree++
				case v.Number == 15 && v.Kind == mergewindow.Free:
					fifteenFree++
				}
			}
		}
		if stackHeld == 0 || fourteenFree == 0 || fifteenFree == 0 {
			t.Errorf("stack verdicts: #16 held by #14 = %d, #14 free = %d, #15 free = %d; want > 0 each:\n%s",
				stackHeld, fourteenFree, fifteenFree, strings.Join(postLines(res), "\n"))
		}
		if len(judgement.Unchecked) != 0 || !report.Ok() || ExitCode(report) != 0 {
			t.Errorf("the read stack replay left unchecked items or is not Ok:\n%s", report)
		}
	})
	t.Run("a stack the bound decides", func(t *testing.T) {
		t.Parallel()
		// Clone the fixture with #14's stack unread and #15 unapproved (not ready):
		// B1 decides #14's Free verdict at 11m (before #16 is approved), and B2 decides #16's Free
		// verdicts from 12m on (#14 is P3 < #16 P2 and its only upper layer #15 is not ready).
		clone := cloneRecord(rec)
		clone.Pulls[14].Reviews = nil
		clone.Unread = append(clone.Unread, Unread{Fact: "the stack of #14", Pull: 14, Kind: UnreadStack, From: at(0), To: at(time.Hour)})
		if err := clone.Validate(); err != nil {
			t.Fatalf("the cloned record: %v", err)
		}
		res, judgement, _, report := judged(t, clone, Options{Plant: QueueRanksFirst})
		if len(judgement.Breaks) > 0 || report.UncheckedOnNewSuccess() != 0 || !report.Ok() || ExitCode(report) != 0 {
			t.Errorf("the bound stack replay is not proved:\n%s", report)
		}
		fourteenFree, sixteenFree := 0, 0
		for k, post := range res.Posts {
			if post.Verdict == nil {
				continue
			}
			for _, v := range post.Verdict.PullRequests {
				if v.Number == 14 && v.Kind == mergewindow.Free {
					fourteenFree++
					for _, u := range judgement.Unchecked {
						if u.Post == k && u.Pull == 14 {
							t.Errorf("B1 left #14's Free line at %s unchecked: %s", stamp(post.At), u.Reason)
						}
					}
				}
				if v.Number == 16 && v.Kind == mergewindow.Free {
					sixteenFree++
					for _, u := range judgement.Unchecked {
						if u.Post == k && u.Pull == 16 {
							t.Errorf("B2 left #16's Free line at %s unchecked: %s", stamp(post.At), u.Reason)
						}
					}
				}
			}
		}
		if fourteenFree == 0 || sixteenFree == 0 {
			t.Errorf("bound verdicts: #14 free = %d, #16 free = %d; want > 0 each:\n%s", fourteenFree, sixteenFree, strings.Join(postLines(res), "\n"))
		}
	})
	t.Run("a stack left unchecked", func(t *testing.T) {
		t.Parallel()
		// Clone the fixture with #14's stack unread from 12m to 20m while #15 (P1) is ready:
		// #16 is held by #14 at 12m, and neither B2 nor B3 can decide (a) on #16 because #14's
		// stack is unread and its ready upper layer #15 outranks #16; the unchecked item names
		// the record's Unread of #14's stack.
		clone := cloneRecord(rec)
		stackUnread := Unread{Fact: "the stack of #14", Pull: 14, Kind: UnreadStack, From: at(12 * time.Minute), To: at(20 * time.Minute)}
		clone.Unread = append(clone.Unread, stackUnread)
		wantUnread := &clone.Unread[len(clone.Unread)-1]
		if err := clone.Validate(); err != nil {
			t.Fatalf("the cloned record: %v", err)
		}
		_, judgement, _, report := judged(t, clone, Options{Plant: QueueRanksFirst})
		if len(judgement.Breaks) > 0 || report.UncheckedOnNewSuccess() != 0 || !report.Ok() || ExitCode(report) != 0 {
			t.Errorf("the unread-stack replay is not Ok:\n%s", report)
		}
		found := false
		for _, u := range judgement.Unchecked {
			if u.Rule == RuleHeld && u.Pull == 16 && u.Unread == wantUnread {
				found = true
			}
		}
		if !found {
			t.Errorf("no unchecked (a) on #16 naming %+v:\n%s", stackUnread, report)
		}
		if !strings.Contains(report.String(), "the stack of #14") {
			t.Errorf("the report does not name %q:\n%s", "the stack of #14", report)
		}
	})
}

// cloneRecord returns a shallow copy of rec's exported fields with fresh Pulls and Unread slices
// and fresh internal index caches (avoiding copying sync.Once).
func cloneRecord(rec *Record) *Record {
	return &Record{
		Version:        rec.Version,
		Repo:           rec.Repo,
		From:           rec.From,
		To:             rec.To,
		ReadAt:         rec.ReadAt,
		DefaultBranch:  rec.DefaultBranch,
		RequiredChecks: rec.RequiredChecks,
		Main:           rec.Main,
		Pulls:          slices.Clone(rec.Pulls),
		Issues:         rec.Issues,
		Projects:       rec.Projects,
		Commits:        rec.Commits,
		Paths:          rec.Paths,
		Answers:        rec.Answers,
		ForwardMerges:  rec.ForwardMerges,
		AnswerSets:     rec.AnswerSets,
		Unread:         slices.Clone(rec.Unread),
		Notes:          rec.Notes,
	}
}

// A record holds unread facts: Dispatch's attribution of a pull request over a span, the reviews
// of one over a span, and the checks at one head. Within each span the window posts Not judged at
// that pull request's head naming the fact, and no success there, and the report lists every
// unread fact of the record by name, with the posts that named it.
func TestReplayNamesAnUnreadFact(t *testing.T) {
	requireDatabaseInCI(t)
	rec := fixture(t)
	kinds := map[string]bool{}
	for _, u := range rec.Unread {
		kinds[u.Kind] = true
	}
	for _, kind := range []string{UnreadAttribution, UnreadReviews, UnreadChecks} {
		if !kinds[kind] {
			t.Fatalf("the fixture holds no unread fact of kind %s", kind)
		}
	}
	res, judgement, _, report := judged(t, rec, Options{})
	text := report.String()
	for _, u := range rec.Unread {
		named := 0
		for _, post := range res.Posts {
			s, ok := rec.PullAt(u.Pull, post.At)
			if !ok || post.Head != s.Head || post.At.Before(u.From) || !post.At.Before(u.To) {
				continue
			}
			if post.Conclusion == "success" {
				t.Errorf("the window posted a success at #%d's head at %s, while %s is unread", u.Pull, stamp(post.At), u.Fact)
			}
			if post.Verdict != nil && slices.ContainsFunc(post.Verdict.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
				return v.Number == u.Pull && v.Kind == mergewindow.NotJudged && slices.Contains(v.Unread, u.Fact)
			}) {
				named++
			}
		}
		if named == 0 {
			t.Errorf("no post at #%d's head from %s to %s is Not judged naming %q:\n%s", u.Pull, stamp(u.From), stamp(u.To), u.Fact, strings.Join(postLines(res), "\n"))
		}
		if !slices.ContainsFunc(report.Unread, func(n UnreadNamed) bool { return n.Fact == u.Fact && n.Posts >= named }) || !strings.Contains(text, u.Fact) {
			t.Errorf("the report does not list %q with the %d posts that named it:\n%s", u.Fact, named, text)
		}
	}
	if len(judgement.Breaks) > 0 {
		t.Errorf("the true evaluator breaks a rule:\n%s", text)
	}
}

// R4 judges each merge at the default branch's head just before the push that carried it, not
// just before GitHub's later MergedEvent (when the default branch already holds the merge commit
// and landing the merged head there adds no conflict). Where the default branch holds no merge
// commit by mergeCommitSlack after the merged event (a merge group whose head is a later commit,
// or a merge commit pushed later than that), R4 falls back to the head before the newest
// default-branch push at or before the merged event and marks BaseFrom accordingly.
func TestMergesJudgesAtTheBaseBeforeThePush(t *testing.T) {
	t.Parallel()
	base0, base1 := recSHA('a'), recSHA('b')
	head1, head2 := recSHA('1'), recSHA('2')
	mergeCommit, groupHead := recSHA('c'), recSHA('d')
	p1, p2 := 1, 2
	mergedAt := at(30 * time.Minute)
	pushAt := at(29*time.Minute + 55*time.Second)
	enteredAt := at(20 * time.Minute)
	postAt := at(15 * time.Minute)

	makeRecord := func(t *testing.T, main []MainAt, conflictBaseIdx, cleanBaseIdx int, answered bool) *Record {
		t.Helper()
		rec := &Record{
			Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
			Main: main,
			Issues: []Issue{
				{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
				{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
			},
			Pulls: []Pull{
				{
					Number: 1, HeadRef: "b1", Opened: at(-time.Hour),
					States:      []StateAt{{At: at(-time.Hour), State: "open"}},
					Heads:       []HeadAt{{At: at(-time.Hour), SHA: head1}},
					Bases:       []BaseAt{{At: at(-time.Hour), Ref: "main"}},
					Reviews:     []Review{{ID: 1, Author: "alice", State: "APPROVED", Commit: head1, SubmittedAt: at(5 * time.Minute), WriteAccess: true}},
					Attribution: []AttributionAt{{At: at(-time.Hour), Issue: "KK-1"}},
				},
				{
					Number: 2, HeadRef: "b2", Opened: at(-time.Hour),
					States:      []StateAt{{At: at(-time.Hour), State: "open"}, {At: mergedAt, State: "merged"}},
					Heads:       []HeadAt{{At: at(-time.Hour), SHA: head2}},
					Bases:       []BaseAt{{At: at(-time.Hour), Ref: "main"}},
					Reviews:     []Review{{ID: 2, Author: "alice", State: "APPROVED", Commit: head2, SubmittedAt: at(6 * time.Minute), WriteAccess: true}},
					Queue:       []QueueStay{{Entered: enteredAt, Left: &mergedAt, Reason: "merged"}},
					Attribution: []AttributionAt{{At: at(-time.Hour), Issue: "KK-2"}},
					MergeCommit: mergeCommit,
				},
			},
		}
		if answered {
			rec.Commits = []string{base0, base1, head1, head2, mergeCommit, groupHead}
			rec.Paths = []string{"a.txt"}
			bases := []int{conflictBaseIdx, cleanBaseIdx}
			slices.Sort(bases)
			rec.Answers = []BaseAnswers{
				{
					Base:  conflictBaseIdx,
					Added: [][3]int{{0, 3, 2}},
					Other: []Answer{{Question: [3]int{0, 3, 2}, Verdict: conflicts.VerdictConflict, Files: []int{0}, FileCount: 1}},
				},
				{Base: cleanBaseIdx},
			}
			rec.AnswerSets = []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: bases}}
		}
		if err := rec.Validate(); err != nil {
			t.Fatalf("record validate: %v", err)
		}
		return rec
	}

	res := &Result{Posts: []Post{{
		At: postAt, Head: head2, Method: http.MethodPost, Conclusion: "failure",
		Verdict: &mergewindow.HeadVerdict{
			Head: head2, Conclusion: "failure",
			PullRequests: []mergewindow.PullRequestVerdict{{Number: 2, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 1, Layer: 1}}}},
		},
	}}}

	for _, tc := range []struct {
		name         string
		main         []MainAt
		conflictIdx  int
		cleanIdx     int
		wantAt       time.Time
		wantBase     string
		wantBaseFrom string
	}{
		{
			name:         "merge commit pushed before merged event",
			main:         []MainAt{{At: at(-2 * time.Hour), SHA: base0}, {At: pushAt, SHA: mergeCommit}},
			conflictIdx:  0,
			cleanIdx:     4,
			wantAt:       pushAt,
			wantBase:     base0,
			wantBaseFrom: BaseFromMergeCommit,
		},
		{
			name:         "merge group falls back to default branch push",
			main:         []MainAt{{At: at(-2 * time.Hour), SHA: base0}, {At: at(10 * time.Minute), SHA: base1}, {At: pushAt, SHA: groupHead}},
			conflictIdx:  1,
			cleanIdx:     5,
			wantAt:       pushAt,
			wantBase:     base1,
			wantBaseFrom: BaseFromDefaultBranchPush,
		},
		{
			name:         "merge commit pushed within slack after merged event",
			main:         []MainAt{{At: at(-2 * time.Hour), SHA: base0}, {At: mergedAt.Add(3 * time.Second), SHA: mergeCommit}},
			conflictIdx:  0,
			cleanIdx:     4,
			wantAt:       mergedAt,
			wantBase:     base0,
			wantBaseFrom: BaseFromMergeCommit,
		},
		{
			name:         "merge commit after slack falls back to default branch push",
			main:         []MainAt{{At: at(-2 * time.Hour), SHA: base0}, {At: at(10 * time.Minute), SHA: base1}, {At: pushAt, SHA: groupHead}, {At: mergedAt.Add(11 * time.Minute), SHA: mergeCommit}},
			conflictIdx:  1,
			cleanIdx:     5,
			wantAt:       pushAt,
			wantBase:     base1,
			wantBaseFrom: BaseFromDefaultBranchPush,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := makeRecord(t, tc.main, tc.conflictIdx, tc.cleanIdx, true)
			got := Merges(rec, res)
			if len(got) != 1 {
				t.Fatalf("Merges returned %d pairs (%+v), want 1 (#2 breaking #1 at base %s)", len(got), got, short(tc.wantBase))
			}
			m := got[0]
			if m.Merged != 2 || m.Broken != 1 || !m.At.Equal(tc.wantAt) || m.Base != tc.wantBase || m.BaseFrom != tc.wantBaseFrom ||
				!m.Queued || !m.Entered.Equal(enteredAt) || m.Unchecked != "" || !slices.Equal(m.Files, []string{"a.txt"}) ||
				m.Verdict == nil || m.Verdict.Kind != mergewindow.Held {
				t.Fatalf("Merges returned %+v, want #2 breaking #1 at %s onto %s (%s)", m, stamp(tc.wantAt), short(tc.wantBase), tc.wantBaseFrom)
			}
			report := NewReport(rec, res, Judgement{}, got).String()
			wantFragment := fmt.Sprintf("onto %s (base from %s)", short(tc.wantBase), tc.wantBaseFrom)
			if !strings.Contains(report, wantFragment) {
				t.Errorf("report does not contain %q:\n%s", wantFragment, report)
			}

			// Confirm Collect's neededBuilder receives the R4 conflict question at the base before the push.
			unanswered := makeRecord(t, tc.main, tc.conflictIdx, tc.cleanIdx, false)
			nb := newNeededBuilder()
			merges(unanswered, res, nb)
			needed := nb.build(unanswered.Repo)
			wantQ := conflicts.Question{Head: head2, Protected: head1}
			if !slices.ContainsFunc(needed.Bases, func(b NeededBase) bool {
				return b.Base == tc.wantBase && slices.Contains(b.Questions, wantQ)
			}) {
				t.Errorf("Collect's merges did not ask %+v at base %s; got bases %+v", wantQ, short(tc.wantBase), needed.Bases)
			}
		})
	}
}

// A pull request based on the default branch with no open pull request based on its head branch
// is judged as its own run whatever its stack read (read, unread, or none), unless a stack read
// names another trunk. With an open pull request based on its head branch and an unread stack, B1
// decides a Free line that passes at its own rank, while a Free line that fails at its own rank
// (a conflicting higher-rank holder) or a Held line stays unchecked naming the record's Unread of
// its stack.
func TestJudgeDecidesDefaultBranchStackLayers(t *testing.T) {
	t.Parallel()
	seven := 7
	post := func(n int, head byte, conclusion string, line mergewindow.PullRequestVerdict) *Result {
		h := recSHA(head)
		return &Result{Posts: []Post{{
			At: at(time.Minute), Head: h, Method: http.MethodPost, Conclusion: conclusion,
			Verdict: &mergewindow.HeadVerdict{
				Head: h, Conclusion: conclusion,
				PullRequests: []mergewindow.PullRequestVerdict{line},
			},
		}}}
	}
	free1 := post(1, 'b', "success", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free})
	free2 := post(2, 'c', "success", mergewindow.PullRequestVerdict{Number: 2, Kind: mergewindow.Free})
	held1 := post(1, 'b', "failure", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 2, Layer: 1}}})

	for _, tc := range []struct {
		name          string
		setup         func(*Record)
		res           *Result
		pull          int
		wantChecked   int
		wantUnchecked string
		// wantUnread is whether the unchecked line names the record's Unread of the stack.
		wantUnread bool
	}{
		{
			name: "unread stack, no layer above",
			setup: func(rec *Record) {
				rec.Unread = []Unread{{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
			},
			res: free1, pull: 1, wantChecked: 2,
		},
		{
			name: "unread stack, open layer above, Free passes at own rank (B1)",
			setup: func(rec *Record) {
				rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[0].HeadRef}}
				rec.Unread = []Unread{{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
			},
			res: free1, pull: 1, wantChecked: 2,
		},
		{
			name: "unread stack, open layer above, Free fails at own rank",
			setup: func(rec *Record) {
				rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[1].HeadRef}}
				rec.Unread = []Unread{{Fact: "the stack of #2", Pull: 2, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
			},
			res: free2, pull: 2,
			wantUnchecked: "the stack of #2 not read: the judge follows no stack",
			wantUnread:    true,
		},
		{
			name: "unread stack, open layer above, Held stays unchecked",
			setup: func(rec *Record) {
				rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[0].HeadRef}}
				rec.Unread = []Unread{{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
			},
			res: held1, pull: 1,
			wantUnchecked: "the stack of #1 not read: the judge follows no stack",
			wantUnread:    true,
		},
		{
			name: "unread stack, closed layer above",
			setup: func(rec *Record) {
				rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[0].HeadRef}}
				rec.Pulls[2].States = []StateAt{{At: rec.Pulls[2].Opened, State: "open"}, {At: at(0), State: "closed"}}
				rec.Unread = []Unread{{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
			},
			res: free1, pull: 1, wantChecked: 2,
		},
		{
			name: "read stack on main, no layer above",
			setup: func(rec *Record) {
				rec.Pulls[0].Stacks = []StackAt{{At: rec.Pulls[0].Opened, Number: &seven, Trunk: "main"}}
			},
			res: free1, pull: 1, wantChecked: 2,
		},
		{
			name: "read stack on another trunk, no layer above",
			setup: func(rec *Record) {
				rec.Pulls[0].Stacks = []StackAt{{At: rec.Pulls[0].Opened, Number: &seven, Trunk: "release"}}
			},
			res: free1, pull: 1,
			wantUnchecked: "#1 is a layer of GitHub stack 7 on release: the judge follows no stack",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := judgeRecord(true)
			tc.setup(rec)
			if err := rec.Validate(); err != nil {
				t.Fatalf("the record: %v", err)
			}
			j := Judge(rec, tc.res)
			if len(j.Breaks) > 0 {
				t.Errorf("the judge found breaks %+v, want none", j.Breaks)
			}
			if tc.wantUnchecked == "" {
				if j.Checked < tc.wantChecked || len(j.Unchecked) > 0 {
					t.Errorf("the judge checked %d and left %+v unchecked, want >= %d checked and none unchecked",
						j.Checked, j.Unchecked, tc.wantChecked)
				}
				return
			}
			if len(j.Unchecked) != 1 || j.Unchecked[0].Rule != "" || j.Unchecked[0].Pull != tc.pull || j.Unchecked[0].Reason != tc.wantUnchecked {
				t.Fatalf("the judge left %+v unchecked, want one unchecked on #%d with reason %q", j.Unchecked, tc.pull, tc.wantUnchecked)
			}
			if u := j.Unchecked[0].Unread; (u != nil) != tc.wantUnread || tc.wantUnread && u != &rec.Unread[0] {
				t.Errorf("the unchecked line of #%d names the Unread %v, want the record's Unread of its stack: %v", tc.pull, u, tc.wantUnread)
			}
		})
	}
}

// A pull request with no writer's approval submitted by the moment, no queue place, and its
// reviews and queue read is not ready whatever its push time or state: R4 decides a merge pair
// against it as not listed rather than leaving it unchecked. Unread reviews, an unread queue, or
// a standing writer's approval keep leaving readiness unchecked while its push time is unread:
// the pair names the record's Unread of the push time, so it is no reason to fail the report.
func TestMergesDecidesUnapprovedPullWithUnreadPushTimeNotReady(t *testing.T) {
	t.Parallel()
	base0, head1, head2, mergeCommit := recSHA('a'), recSHA('1'), recSHA('2'), recSHA('c')
	p1, p2 := 1, 2
	mergedAt := at(30 * time.Minute)
	pushAt := at(29*time.Minute + 55*time.Second)
	enteredAt := at(20 * time.Minute)

	makeRecord := func(t *testing.T, reviews []Review, unread []Unread) *Record {
		t.Helper()
		rec := &Record{
			Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
			Main: []MainAt{{At: at(-2 * time.Hour), SHA: base0}, {At: pushAt, SHA: mergeCommit}},
			Issues: []Issue{
				{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
				{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
			},
			Pulls: []Pull{
				{
					Number: 1, HeadRef: "b1", Opened: at(-time.Hour),
					States:      []StateAt{{At: at(-time.Hour), State: "open"}},
					Heads:       []HeadAt{{At: at(-time.Hour), SHA: head1}},
					Bases:       []BaseAt{{At: at(-time.Hour), Ref: "main"}},
					Reviews:     reviews,
					Attribution: []AttributionAt{{At: at(-time.Hour), Issue: "KK-1"}},
				},
				{
					Number: 2, HeadRef: "b2", Opened: at(-time.Hour),
					States:      []StateAt{{At: at(-time.Hour), State: "open"}, {At: mergedAt, State: "merged"}},
					Heads:       []HeadAt{{At: at(-time.Hour), SHA: head2}},
					Bases:       []BaseAt{{At: at(-time.Hour), Ref: "main"}},
					Reviews:     []Review{{ID: 2, Author: "alice", State: "APPROVED", Commit: head2, SubmittedAt: at(6 * time.Minute), WriteAccess: true}},
					Queue:       []QueueStay{{Entered: enteredAt, Left: &mergedAt, Reason: "merged"}},
					Attribution: []AttributionAt{{At: at(-time.Hour), Issue: "KK-2"}},
					MergeCommit: mergeCommit,
				},
			},
			Commits: []string{base0, head1, head2, mergeCommit},
			Paths:   []string{"a.txt"},
			Answers: []BaseAnswers{
				{
					Base:  0,
					Added: [][3]int{{0, 2, 1}},
					Other: []Answer{{Question: [3]int{0, 2, 1}, Verdict: conflicts.VerdictConflict, Files: []int{0}, FileCount: 1}},
				},
			},
			AnswerSets: []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: []int{0}}},
			Unread:     unread,
		}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		return rec
	}

	pushUnread := Unread{Fact: "the push time of #1", Pull: 1, Kind: UnreadState, From: at(0), To: at(time.Hour)}
	for _, tc := range []struct {
		name          string
		reviews       []Review
		unread        []Unread
		wantUnchecked bool
	}{
		{
			name:          "no review, unread push time",
			unread:        []Unread{pushUnread},
			wantUnchecked: false,
		},
		{
			name:          "non-writer approval, unread push time",
			reviews:       []Review{{ID: 1, Author: "bob", State: "APPROVED", Commit: head1, SubmittedAt: at(5 * time.Minute), WriteAccess: false}},
			unread:        []Unread{pushUnread},
			wantUnchecked: false,
		},
		{
			name:          "no review, unread reviews",
			unread:        []Unread{pushUnread, {Fact: "the reviews of #1", Pull: 1, Kind: UnreadReviews, From: at(0), To: at(time.Hour)}},
			wantUnchecked: true,
		},
		{
			name:          "no review, unread queue",
			unread:        []Unread{pushUnread, {Fact: "the queue of #1", Pull: 1, Kind: UnreadQueue, From: at(0), To: at(time.Hour)}},
			wantUnchecked: true,
		},
		{
			name:          "writer approval, unread push time",
			reviews:       []Review{{ID: 1, Author: "alice", State: "APPROVED", Commit: head1, SubmittedAt: at(5 * time.Minute), WriteAccess: true}},
			unread:        []Unread{pushUnread},
			wantUnchecked: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := makeRecord(t, tc.reviews, tc.unread)
			got := Merges(rec, &Result{})
			if !tc.wantUnchecked {
				if len(got) != 0 {
					t.Errorf("Merges returned %+v, want none (not ready)", got)
				}
				return
			}
			if len(got) != 1 || got[0].Merged != 2 || got[0].Broken != 1 || !strings.Contains(got[0].Unchecked, pushUnread.Fact) {
				t.Fatalf("Merges returned %+v, want one unchecked pair (#2 against #1) naming %q", got, pushUnread.Fact)
			}
			if got[0].Unread != &rec.Unread[0] {
				t.Errorf("the unchecked pair names the Unread %v, want the record's own %+v", got[0].Unread, rec.Unread[0])
			}
			report := NewReport(rec, &Result{}, Judgement{}, got)
			if !report.Ok() || ExitCode(report) != 0 {
				t.Errorf("the report is not Ok (exit code %d, reasons %q):\n%s", ExitCode(report), report.Reasons(), report)
			}
		})
	}
}

// Where pull request #1 has higher rank than #2, #2's head conflicts with #1's, and #1's reviews
// are unread over a span with no approval in the recorded reviews, the fake GitHub's search still
// includes #1 with its unread reviews page. The window then posts no new success for #2 in that
// span (its verdict is Not judged naming #1), and the judge finds no unchecked item on a new
// success.
func TestJudgeReplaySearchIncludesUnreadReviews(t *testing.T) {
	requireDatabaseInCI(t)
	t.Parallel()
	p1, p2 := 1, 2
	base, head1, head2 := recSHA('a'), recSHA('1'), recSHA('2')
	opened := at(-time.Hour)
	spanFrom, spanTo := at(0), at(20*time.Minute)
	rec := &Record{
		Version: RecordVersion, Repo: "o/r", From: at(0), To: at(30 * time.Minute), DefaultBranch: "main", RequiredChecks: []string{"ci"},
		Main:     []MainAt{{At: at(-2 * time.Hour), SHA: base}},
		Projects: []Project{{Key: "KK"}},
		Issues: []Issue{
			{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a", Status: "in_progress"}}},
			{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b", Status: "in_progress"}}},
		},
		Pulls: []Pull{
			{
				Number: 1, HeadRef: "b1", HeadRepo: "o/r", URL: "https://github.com/o/r/pull/1", Opened: opened,
				States: []StateAt{{At: opened, State: "open"}},
				Heads:  []HeadAt{{At: opened, SHA: head1}},
				Bases:  []BaseAt{{At: opened, Ref: "main"}},
				Drafts: []DraftAt{{At: opened}},
				Titles: []TextAt{{At: opened, Text: "feat: one"}},
				Bodies: []TextAt{{At: opened, Text: "A."}},
				Checks: []CheckRun{{Head: head1, Name: "ci", ID: 101, Status: "completed", Conclusion: "success",
					StartedAt: at(-30 * time.Minute), CompletedAt: atPtr(-25 * time.Minute)}},
				Attribution: []AttributionAt{{At: opened, Issue: "KK-1"}},
			},
			{
				Number: 2, HeadRef: "b2", HeadRepo: "o/r", URL: "https://github.com/o/r/pull/2", Opened: opened,
				States:  []StateAt{{At: opened, State: "open"}},
				Heads:   []HeadAt{{At: opened, SHA: head2}},
				Bases:   []BaseAt{{At: opened, Ref: "main"}},
				Drafts:  []DraftAt{{At: opened}},
				Titles:  []TextAt{{At: opened, Text: "feat: two"}},
				Bodies:  []TextAt{{At: opened, Text: "B."}},
				Reviews: []Review{{ID: 201, Author: "alice", State: "APPROVED", Commit: head2, SubmittedAt: at(5 * time.Minute), WriteAccess: true}},
				Checks: []CheckRun{{Head: head2, Name: "ci", ID: 102, Status: "completed", Conclusion: "success",
					StartedAt: at(-30 * time.Minute), CompletedAt: atPtr(-25 * time.Minute)}},
				Attribution: []AttributionAt{{At: opened, Issue: "KK-2"}},
			},
		},
		Commits: []string{base, head1, head2},
		Paths:   []string{"a.txt"},
		Answers: []BaseAnswers{{
			Base:  0,
			Added: [][3]int{{0, 1, 2}, {0, 2, 1}},
			Other: []Answer{
				{Question: [3]int{0, 1, 2}, Verdict: conflicts.VerdictConflict, Files: []int{0}, FileCount: 1},
				{Question: [3]int{0, 2, 1}, Verdict: conflicts.VerdictConflict, Files: []int{0}, FileCount: 1},
			},
		}},
		AnswerSets: []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: []int{0}}},
		Unread:     []Unread{{Fact: "the reviews of #1", Pull: 1, Kind: UnreadReviews, From: spanFrom, To: spanTo}},
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("the record: %v", err)
	}
	res, judgement, _, report := judged(t, rec, Options{})
	notJudgedInSpan := 0
	for _, post := range res.Posts {
		if post.Head != head2 || post.At.Before(spanFrom) || !post.At.Before(spanTo) {
			continue
		}
		if post.Conclusion == "success" {
			t.Errorf("the window posted a success for #2 at %s while #1's reviews are unread:\n%s", stamp(post.At), strings.Join(postLines(res), "\n"))
		}
		if post.Verdict != nil && slices.ContainsFunc(post.Verdict.PullRequests, func(v mergewindow.PullRequestVerdict) bool {
			return v.Number == 2 && v.Kind == mergewindow.NotJudged &&
				slices.ContainsFunc(v.Unread, func(u string) bool { return strings.Contains(u, "#1") })
		}) {
			notJudgedInSpan++
		}
	}
	if notJudgedInSpan == 0 {
		t.Errorf("no Not judged post for #2 naming #1 in the unread reviews span:\n%s", strings.Join(postLines(res), "\n"))
	}
	if report.UncheckedOnNewSuccess() != 0 {
		t.Errorf("the judge left %d unchecked items on a new success, want 0:\n%s", report.UncheckedOnNewSuccess(), report)
	}
	if len(judgement.Breaks) > 0 || !report.Ok() || ExitCode(report) != 0 {
		t.Errorf("the replay is not proved:\n%s", report)
	}
}

// B1: a pull request based on the default branch with an open upper layer and an unread stack,
// posted Free, is decided by (b) where it passes at its own rank (no ready higher-rank conflicting
// pull request). Where (b) at its own rank fails, it stays unchecked naming the stack; Held lines
// keep staying unchecked.
func TestJudgeFreeLineWithUnreadStack(t *testing.T) {
	t.Parallel()
	freePost := func(n int, head byte) *Result {
		h := recSHA(head)
		return &Result{Posts: []Post{{
			At: at(time.Minute), Head: h, Method: http.MethodPost, Conclusion: "success",
			Verdict: &mergewindow.HeadVerdict{
				Head: h, Conclusion: "success",
				PullRequests: []mergewindow.PullRequestVerdict{{Number: n, Kind: mergewindow.Free}},
			},
		}}}
	}
	t.Run("passes at own rank", func(t *testing.T) {
		t.Parallel()
		rec := judgeRecord(true)
		rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[0].HeadRef}}
		rec.Unread = []Unread{{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		j := Judge(rec, freePost(1, 'b'))
		if len(j.Breaks) > 0 || len(j.Unchecked) > 0 || j.Checked < 2 {
			t.Errorf("Judge = checked %d, breaks %+v, unchecked %+v; want >= 2 checked and none broken or unchecked", j.Checked, j.Breaks, j.Unchecked)
		}
	})
	t.Run("fails at own rank stays unchecked naming stack", func(t *testing.T) {
		t.Parallel()
		rec := judgeRecord(true)
		rec.Pulls[2].Bases = []BaseAt{{At: rec.Pulls[2].Opened, Ref: rec.Pulls[1].HeadRef}}
		rec.Unread = []Unread{{Fact: "the stack of #2", Pull: 2, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		j := Judge(rec, freePost(2, 'c'))
		if len(j.Breaks) > 0 {
			t.Errorf("Judge found breaks %+v, want none", j.Breaks)
		}
		if len(j.Unchecked) != 1 || j.Unchecked[0].Pull != 2 || j.Unchecked[0].Unread != &rec.Unread[0] {
			t.Fatalf("Judge left %+v unchecked, want one on #2 naming %+v", j.Unchecked, rec.Unread[0])
		}
	})
}

// B2: a holder candidate q with an unread stack has its effective rank bounded by the highest of
// q's own rank and the ranks of its ready upper layers. Where none of those ranks above r, and q
// is not in the queue, (b) for r's Free line is decided; where a ready upper layer ranks above r,
// or an upper layer's readiness is unread, (b) stays open naming q's stack.
func TestJudgeHolderWithUnreadStackBound(t *testing.T) {
	t.Parallel()
	p1, p2, p3 := 1, 2, 3
	opened := at(-time.Hour)
	makeRec := func(t *testing.T, upperReady bool, upperUnread []Unread) *Record {
		t.Helper()
		var upperReviews []Review
		if upperReady {
			upperReviews = []Review{{ID: 3, Author: "alice", State: "APPROVED", Commit: recSHA('d'), SubmittedAt: opened, WriteAccess: true}}
		}
		rec := &Record{
			Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
			Main: []MainAt{{At: at(-2 * time.Hour), SHA: recSHA('a')}},
			Issues: []Issue{
				{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
				{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
				{Key: "KK-3", Project: "KK", Number: 3, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p3, Rank: "c"}}},
			},
			Pulls: []Pull{
				{
					Number: 1, HeadRef: "b1", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: recSHA('b')}}, Bases: []BaseAt{{At: opened, Ref: "main"}},
					Reviews:     []Review{{ID: 1, Author: "alice", State: "APPROVED", Commit: recSHA('b'), SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-2"}},
				},
				{
					Number: 2, HeadRef: "b2", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: recSHA('c')}}, Bases: []BaseAt{{At: opened, Ref: "main"}},
					Reviews:     []Review{{ID: 2, Author: "alice", State: "APPROVED", Commit: recSHA('c'), SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-3"}},
				},
				{
					Number: 3, HeadRef: "b3", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: recSHA('d')}}, Bases: []BaseAt{{At: opened, Ref: "b2"}},
					Reviews:     upperReviews,
					Attribution: []AttributionAt{{At: opened, Issue: "KK-1"}},
				},
			},
			Commits: []string{recSHA('a'), recSHA('b'), recSHA('c'), recSHA('d')},
			Answers: []BaseAnswers{{
				Base:  0,
				Added: [][3]int{{0, 1, 2}, {0, 2, 1}},
				Other: []Answer{
					{Question: [3]int{0, 1, 2}, Verdict: conflicts.VerdictConflict},
					{Question: [3]int{0, 2, 1}, Verdict: conflicts.VerdictConflict},
				},
			}},
			AnswerSets: []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: []int{0}}},
			Unread:     append([]Unread{{Fact: "the stack of #2", Pull: 2, Kind: UnreadStack, From: at(0), To: at(time.Hour)}}, upperUnread...),
		}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		return rec
	}
	post := &Result{Posts: []Post{{
		At: at(time.Minute), Head: recSHA('b'), Method: http.MethodPost, Conclusion: "success",
		Verdict: &mergewindow.HeadVerdict{
			Head: recSHA('b'), Conclusion: "success",
			PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Free}},
		},
	}}}
	t.Run("upper layer not ready decides (b)", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, false, nil)
		j := Judge(rec, post)
		if len(j.Breaks) > 0 || len(j.Unchecked) > 0 || j.Checked < 2 {
			t.Errorf("Judge = checked %d, breaks %+v, unchecked %+v; want >= 2 checked and none broken or unchecked", j.Checked, j.Breaks, j.Unchecked)
		}
	})
	t.Run("upper layer ready and higher rank keeps (b) open", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, nil)
		j := Judge(rec, post)
		if len(j.Breaks) > 0 {
			t.Errorf("Judge found breaks %+v, want none", j.Breaks)
		}
		if len(j.Unchecked) != 1 || j.Unchecked[0].Rule != RuleFree || j.Unchecked[0].Pull != 1 || j.Unchecked[0].Unread != &rec.Unread[0] {
			t.Fatalf("Judge left %+v unchecked, want one (b) on #1 naming %+v", j.Unchecked, rec.Unread[0])
		}
	})
	t.Run("upper layer with unread readiness keeps (b) open", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, false, []Unread{{Fact: "the reviews of #3", Pull: 3, Kind: UnreadReviews, From: at(0), To: at(time.Hour)}})
		j := Judge(rec, post)
		if len(j.Breaks) > 0 {
			t.Errorf("Judge found breaks %+v, want none", j.Breaks)
		}
		if len(j.Unchecked) != 1 || j.Unchecked[0].Rule != RuleFree || j.Unchecked[0].Pull != 1 || j.Unchecked[0].Unread != &rec.Unread[0] {
			t.Fatalf("Judge left %+v unchecked, want one (b) on #1 naming %+v", j.Unchecked, rec.Unread[0])
		}
	})
}

// B3: where a pull request's native stack is read on the default branch, the judge computes its
// effective rank from its ready upper layers in the same stack and uses it for holderOf (b),
// held (a), the lower layer's Free line, and an upper layer's Free line along its intact landing
// run (asking each upper layer's conflict questions with Below set to the head of the layer below
// and telling any missing question to neededBuilder).
func TestJudgeDecidesReadStackEffectiveRanks(t *testing.T) {
	t.Parallel()
	p0, p1, p2, p3 := 0, 1, 2, 3
	seven := 7
	opened := at(-time.Hour)
	base, headP, headQ, headU, headTop := recSHA('a'), recSHA('b'), recSHA('c'), recSHA('d'), recSHA('e')
	makeRec := func(t *testing.T, withUpperAnswers bool, upperConflictsTop bool) *Record {
		t.Helper()
		added := [][3]int{{0, 1, 2}, {0, 2, 1}, {0, 1, 4}, {0, 4, 1}, {0, 2, 4}, {0, 4, 2}}
		other := []Answer{
			{Question: [3]int{0, 1, 2}, Verdict: conflicts.VerdictConflict},
			{Question: [3]int{0, 2, 1}, Verdict: conflicts.VerdictConflict},
		}
		if withUpperAnswers {
			// Below = headQ (commit index 2 -> below+1 = 3), Head = headU (3), Protected = headTop (4) / headP (1)
			added = append(added, [3]int{3, 3, 1}, [3]int{3, 3, 4})
			if upperConflictsTop {
				other = append(other, Answer{Question: [3]int{3, 3, 4}, Verdict: conflicts.VerdictConflict})
			}
		}
		rec := &Record{
			Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
			Main: []MainAt{{At: at(-2 * time.Hour), SHA: base}},
			Issues: []Issue{
				{Key: "KK-10", Project: "KK", Number: 10, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p0, Rank: "0"}}},
				{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
				{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
				{Key: "KK-3", Project: "KK", Number: 3, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p3, Rank: "c"}}},
			},
			Pulls: []Pull{
				{
					Number: 1, HeadRef: "p", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: headP}}, Bases: []BaseAt{{At: opened, Ref: "main"}},
					Reviews:     []Review{{ID: 1, Author: "alice", State: "APPROVED", Commit: headP, SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-2"}},
				},
				{
					Number: 2, HeadRef: "q", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: headQ}}, Bases: []BaseAt{{At: opened, Ref: "main"}},
					Stacks:      []StackAt{{At: opened, Number: &seven, Trunk: "main"}},
					Reviews:     []Review{{ID: 2, Author: "alice", State: "APPROVED", Commit: headQ, SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-3"}},
				},
				{
					Number: 3, HeadRef: "u", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: headU}}, Bases: []BaseAt{{At: opened, Ref: "q"}},
					Stacks:      []StackAt{{At: opened, Number: &seven, Trunk: "main"}},
					Reviews:     []Review{{ID: 3, Author: "alice", State: "APPROVED", Commit: headU, SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-1"}},
				},
				{
					Number: 4, HeadRef: "top", Opened: opened,
					States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: headTop}}, Bases: []BaseAt{{At: opened, Ref: "main"}},
					Reviews:     []Review{{ID: 4, Author: "alice", State: "APPROVED", Commit: headTop, SubmittedAt: opened, WriteAccess: true}},
					Attribution: []AttributionAt{{At: opened, Issue: "KK-10"}},
				},
			},
			Commits:    []string{base, headP, headQ, headU, headTop},
			Answers:    []BaseAnswers{{Base: 0, Added: added, Other: other}},
			AnswerSets: []AnswerSet{{Commit: recSHA('f'), Method: conflicts.MethodVersion, Bases: []int{0}}},
		}
		if err := rec.Validate(); err != nil {
			t.Fatalf("the record: %v", err)
		}
		return rec
	}
	post := func(head, conclusion string, line mergewindow.PullRequestVerdict) *Result {
		return &Result{Posts: []Post{{
			At: at(time.Minute), Head: head, Method: http.MethodPost, Conclusion: conclusion,
			Verdict: &mergewindow.HeadVerdict{Head: head, Conclusion: conclusion, PullRequests: []mergewindow.PullRequestVerdict{line}},
		}}}
	}
	t.Run("p Free breaks (b) against q's lent rank", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, false)
		j := Judge(rec, post(headP, "success", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Free}))
		if len(j.Unchecked) != 0 || len(j.Breaks) != 1 || j.Breaks[0].Rule != RuleFree || j.Breaks[0].Pull != 1 {
			t.Fatalf("Judge = breaks %+v, unchecked %+v; want one (b) break on #1", j.Breaks, j.Unchecked)
		}
		if !strings.Contains(strings.Join(j.Breaks[0].Facts, "; "), "lent P1") || !strings.Contains(strings.Join(j.Breaks[0].Facts, "; "), "#3") {
			t.Errorf("break facts %q do not name #3's lent rank", j.Breaks[0].Facts)
		}
	})
	t.Run("p Held by q passes (a) and (c)", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, false)
		j := Judge(rec, post(headP, "failure", mergewindow.PullRequestVerdict{Number: 1, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 2, Layer: 1}}}))
		if len(j.Breaks) != 0 || len(j.Unchecked) != 0 || j.Checked < 2 {
			t.Fatalf("Judge = checked %d, breaks %+v, unchecked %+v; want >= 2 checked and none broken or unchecked", j.Checked, j.Breaks, j.Unchecked)
		}
	})
	t.Run("q Free passes (b) at lent rank", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, false)
		j := Judge(rec, post(headQ, "success", mergewindow.PullRequestVerdict{Number: 2, Kind: mergewindow.Free}))
		if len(j.Breaks) != 0 || len(j.Unchecked) != 0 || j.Checked < 2 {
			t.Fatalf("Judge = checked %d, breaks %+v, unchecked %+v; want >= 2 checked and none broken or unchecked", j.Checked, j.Breaks, j.Unchecked)
		}
	})
	t.Run("U Free passes (b) along landing run [q, U]", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, false)
		j := Judge(rec, post(headU, "success", mergewindow.PullRequestVerdict{Number: 3, Kind: mergewindow.Free}))
		if len(j.Breaks) != 0 || len(j.Unchecked) != 0 || j.Checked < 2 {
			t.Fatalf("Judge = checked %d, breaks %+v, unchecked %+v; want >= 2 checked and none broken or unchecked", j.Checked, j.Breaks, j.Unchecked)
		}
	})
	t.Run("U Free breaks (b) when U on top of q conflicts with higher-rank PR", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, true, true)
		j := Judge(rec, post(headU, "success", mergewindow.PullRequestVerdict{Number: 3, Kind: mergewindow.Free}))
		if len(j.Unchecked) != 0 || len(j.Breaks) != 1 || j.Breaks[0].Rule != RuleFree || j.Breaks[0].Pull != 3 {
			t.Fatalf("Judge = breaks %+v, unchecked %+v; want one (b) break on #3", j.Breaks, j.Unchecked)
		}
	})
	t.Run("U Free with missing Below answer stays open and tells neededBuilder", func(t *testing.T) {
		t.Parallel()
		rec := makeRec(t, false, false)
		nb := newNeededBuilder()
		j := judge(rec, post(headU, "success", mergewindow.PullRequestVerdict{Number: 3, Kind: mergewindow.Free}), nb)
		if len(j.Breaks) != 0 || len(j.Unchecked) != 1 || j.Unchecked[0].Rule != RuleFree || j.Unchecked[0].Pull != 3 {
			t.Fatalf("judge = breaks %+v, unchecked %+v; want one (b) unchecked on #3", j.Breaks, j.Unchecked)
		}
		needed := nb.build(rec.Repo)
		wantQ := conflicts.Question{Below: headQ, Head: headU, Protected: headTop}
		if len(needed.Bases) != 1 || !slices.Contains(needed.Bases[0].Questions, wantQ) {
			t.Errorf("needed = %+v, want question %+v", needed, wantQ)
		}
	})
}
