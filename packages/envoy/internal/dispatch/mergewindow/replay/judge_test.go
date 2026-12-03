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
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	p1, p2 := 1, 2
	pull := func(n int, head, base, issue string) Pull {
		opened := at(-time.Hour)
		return Pull{Number: n, HeadRef: fmt.Sprintf("b%d", n), Opened: opened,
			States: []StateAt{{At: opened, State: "open"}}, Heads: []HeadAt{{At: opened, SHA: head}}, Bases: []BaseAt{{At: opened, Ref: base}},
			Reviews:     []Review{{ID: int64(n), Author: "alice", State: "APPROVED", Commit: head, SubmittedAt: opened, WriteAccess: true}},
			Attribution: []AttributionAt{{At: opened, Issue: issue}}}
	}
	rec := &Record{Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
		Main: []MainAt{{At: at(-2 * time.Hour), SHA: sha('a')}},
		Issues: []Issue{
			{Key: "KK-1", Project: "KK", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a"}}},
			{Key: "KK-2", Project: "KK", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b"}}},
		},
		Pulls:   []Pull{pull(1, sha('b'), "main", "KK-1"), pull(2, sha('c'), "main", "KK-2"), pull(3, sha('d'), "other", "")},
		Commits: []string{sha('a'), sha('b'), sha('c'), sha('d')},
	}
	if answered {
		conflict := string(conflicts.VerdictConflict)
		rec.Answers = []BaseAnswers{{Base: 0, Added: [][3]int{{0, 1, 2}, {0, 2, 1}},
			Other: []Answer{{Question: [3]int{0, 1, 2}, Verdict: conflict}, {Question: [3]int{0, 2, 1}, Verdict: conflict}}}}
		rec.AnswerSets = []AnswerSet{{Commit: sha('f'), Method: conflicts.MethodVersion, Bases: []int{0}}}
	}
	return rec
}

// The judge decides each rule from the record alone, whatever the posts say: #1, the top ready
// pull request, posted held by #2, which ranks below it, breaks (a) and (c); #2 posted free while
// it conflicts with #1 breaks (b). A line of a pull request based on another branch, and a post
// that matched no structured verdict, are unchecked; and an answer the record lacks leaves (b)
// unchecked where (a) still breaks on the holder's rank.
func TestJudgeDecidesEachRuleFromTheRecordAlone(t *testing.T) {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	post := func(head byte, conclusion string, lines ...mergewindow.PullRequestVerdict) Post {
		p := Post{At: at(time.Minute), Head: sha(head), Method: http.MethodPost, Conclusion: conclusion}
		if lines != nil {
			p.Verdict = &mergewindow.HeadVerdict{Head: sha(head), Conclusion: conclusion, PullRequests: lines}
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
			wantAnswersLine := fmt.Sprintf("answers: %s method %d shard all at 1 bases", sha('f'), conflicts.MethodVersion)
			if gotLine := strings.Contains(report.String(), wantAnswersLine); gotLine != row.answered {
				t.Errorf("report contains %q = %v, want %v:\n%s", wantAnswersLine, gotLine, row.answered, report)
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
// not Ok and the command's exit decision non-zero.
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
		if m.Merged != 6 || m.Broken != 5 || !m.Queued || m.Unchecked != "" || !held {
			t.Errorf("R4 lists %+v, want #6's merge breaking #5, with #6 held by #5 when it entered the queue:\n%s", m, report)
		}
	})
	for _, fault := range Faults() {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			_, judgement, _, report := judged(t, rec, Options{Plant: fault.Plant})
			if !slices.ContainsFunc(judgement.Breaks, func(b Break) bool { return b.Rule == fault.Breaks }) {
				t.Errorf("the judge names no break of (%s) %s:\n%s", fault.Breaks, fault.Breaks.Text(), report)
			}
			if report.Ok() || ExitCode(report) == 0 {
				t.Errorf("the report is Ok with the fault planted (exit code %d):\n%s", ExitCode(report), report)
			}
		})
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
