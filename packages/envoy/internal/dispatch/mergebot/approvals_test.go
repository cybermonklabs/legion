package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

var approvedByCheck = mergewindow.ApprovalCheck{Name: "acceptance", AppID: 77}

type approvalsRig struct {
	*botWindow
	run    *stagingRig
	g      *landingGitHub
	heads  map[int]string
	asked  [][]int
	answer func(map[int]mergebot.MemberReviews) error
}

type approvalsCase struct{ stacked, byCheck bool }

func newApprovalsRig(t *testing.T, mode string, c approvalsCase) *approvalsRig {
	t.Helper()
	var options []mergewindowtest.Option
	if c.byCheck {
		options = append(options, mergewindowtest.WithApprovalCheck(approvedByCheck))
	}
	r := &approvalsRig{botWindow: newBotWindowWith(t, mode, options)}
	h, main := r.h, r.h.Origin.SHA("main")
	parent, base := main, "main"
	var stacks [][]int
	if c.stacked {
		parent, base, stacks = r.head, "b1", [][]int{{1, 2}}
		r.bot.Stacks = mergebot.Stacks{mergewindowtest.Repo: true}
	}
	r.heads = map[int]string{1: r.head, 2: h.Commit(parent, "q edits q", map[string]string{"q.txt": "q\n"})}
	h.Issue("ACME-2", "ACME", 2, "N")
	h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ('ACME-2', now(), true, true)`)
	h.OpenLinked(2, "ACME-2", r.heads[2], "b2", base)
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
	if c.stacked {
		h.Stack(1, 7, "main")
		h.Stack(2, 7, "main")
	}
	h.Approve(2, r.heads[2])
	h.Settle(2, r.heads[2])
	if c.byCheck {
		h.RequireChecks("ci-ok", approvedByCheck.Name)
		for n, head := range r.heads {
			h.CI.Add(head, cievidence.CheckRun{ID: int64(9000 + n), Name: approvedByCheck.Name, AppID: approvedByCheck.AppID, CheckSuiteID: 2,
				Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
			h.SettleAsRecorded(n, head)
		}
		r.store = r.store.WithApprovalCheck(approvedByCheck)
		r.bot.Store = r.store
	}
	h.Reconcile()

	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	r.run = &stagingRig{b: r.bot, s: r.store, p: h.Store.Pool, builder: builder, tokens: &stagingTokens{}, d: builder.runs,
		g: &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{}, failures: map[int64]mergebot.RunFailures{}, pull: map[int]mergebot.PullRequestState{}}}
	r.run.group.Members = []mergebot.Member{{Number: 1, Head: r.heads[1]}, {Number: 2, Head: r.heads[2]}}
	if c.stacked {
		r.run.group.Members[1].Lower = 1
	}
	r.run.g.everyRun(greenStagingJobs())
	r.g = wireLandingGitHub(r.run, stacks...)
	r.g.main, r.g.commits[main] = main, mergebot.Commit{Tree: "base-tree"}
	if c.stacked {
		r.g.pulls[2].base = base
	}
	r.bot.Stagings, r.bot.Builder, r.bot.Tokens, r.bot.Teller = r.store, builder, r.run.tokens, stagingTeller{h.Store.Pool}
	r.bot.Intervals.Staging = time.Nanosecond
	judged := h.Evaluator.OnEvaluation
	h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		s.Rules = mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{checknames.MergeBotCheck: {mergewindow.MergeBotApp}}}
		judged(ctx, repo, s, e)
	}
	r.bot.Log = slog.New(slog.NewTextHandler(&r.run.logs, nil))
	return r
}

func (r *approvalsRig) asks() {
	read := mergebotgithub.New(r.h.GitHubClient()).MemberReviews
	r.bot.Approvals = func(ctx context.Context, repo string, numbers []int) (map[int]mergebot.MemberReviews, error) {
		r.asked = append(r.asked, slices.Clone(numbers))
		now, err := read(ctx, repo, numbers)
		if err == nil && r.answer != nil {
			err = r.answer(now)
		}
		return now, err
	}
}

func (r *approvalsRig) holdRuns() {
	r.run.g.everyRun([]mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}})
}

func (r *approvalsRig) loseWriteAccess(n int) {
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) {
		p.Approvals = slices.Clone(p.Approvals)
		for i := range p.Approvals {
			if p.Approvals[i].Reviewer == "alice" {
				p.Approvals[i].WriteAccess = false
			}
		}
	})
}

func (r *approvalsRig) addReview(n int, review mergewindowtest.Review) {
	review.Commit, review.WriteAccess, review.SubmittedAt = r.heads[n], true, time.Now().UTC().Add(time.Hour)
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) {
		others := slices.DeleteFunc(slices.Clone(p.Approvals), func(held mergewindowtest.Review) bool { return held.Reviewer == review.Reviewer })
		p.Approvals = append(others, review)
	})
}

func (r *approvalsRig) judgeAndStep(t *testing.T) {
	t.Helper()
	r.h.Pass()
	r.bot.Step(t.Context())
}

func (r *approvalsRig) requireStagings(t *testing.T, when string, want ...[]int) {
	t.Helper()
	var now time.Time
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	all, err := r.store.DayStagings(t.Context(), mergewindowtest.Repo, now)
	if err != nil {
		t.Fatal(err)
	}
	started := make([][]int, len(all))
	for i, s := range all {
		for _, m := range s.Members {
			started[i] = append(started[i], m.Number)
		}
	}
	if fmt.Sprint(started) != fmt.Sprint(want) {
		var leftOut []string
		for _, group := range r.groups(t) {
			for _, out := range group.LeftOut {
				leftOut = append(leftOut, fmt.Sprintf("#%d: %s %s %s", out.Number, out.Reason, out.Fact, out.Check))
			}
		}
		t.Fatalf("%s: the stagings that started hold %v, want %v; left out: %q; logs:\n%s", when, started, want, leftOut, r.run.logs.String())
	}
}

func (r *approvalsRig) requireAsked(t *testing.T, when string, want ...[]int) {
	t.Helper()
	if fmt.Sprint(r.asked) != fmt.Sprint(want) {
		t.Fatalf("%s: the bot asked GitHub about %v, want %v; logs:\n%s", when, r.asked, want, r.run.logs.String())
	}
}

func (r *approvalsRig) unconfirmed(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where not write_access`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAGroupStartsOnlyOnApprovalsThatStillCount: right before a start the bot asks GitHub for the
// approvals that the window judged the members by, and starts nothing unless all of them still count.
func TestAGroupStartsOnlyOnApprovalsThatStillCount(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	judged := func(t *testing.T, c approvalsCase) *approvalsRig {
		t.Helper()
		r := newApprovalsRig(t, mergebot.ModeStage, c)
		r.asks()
		r.holdRuns()
		return r
	}
	t.Run("as judged", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.h.Pass()
		sent := len(r.h.GitHub.GraphQLQueries())
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step after the judgement", []int{1, 2})
		r.requireAsked(t, "the start", []int{1, 2})
		if queries := r.h.GitHub.GraphQLQueries()[sent:]; len(queries) != 1 || !strings.Contains(queries[0], "latestOpinionatedReviews(first:20,writersOnly:true)") {
			t.Errorf("the start sent %q, want one query for the writers' reviews", queries)
		}
		r.bot.Step(t.Context())
		r.requireAsked(t, "a step while the staging runs", []int{1, 2})
	})
	t.Run("a reviewer lost write access", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.h.Pass()
		r.loseWriteAccess(1)
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step that asked")
		if logs := r.run.logs.String(); strings.Count(logs, "GitHub no longer counts an approval") != 1 || !strings.Contains(logs, "number=1 ") {
			t.Errorf("the log does not name #1 once:\n%s", logs)
		}
		r.bot.Step(t.Context())
		r.requireStagings(t, "a step before the window has read #1")
		r.requireAsked(t, "a step before the window has read #1", []int{1, 2})
		r.h.Refresh()
		r.judgeAndStep(t)
		r.requireStagings(t, "the step after the read", []int{2})
		if approved := r.approvals(t, 1); approved != 0 {
			t.Errorf("#1 has %d approvals after the read, want none", approved)
		}
	})
	t.Run("a second approval suffices", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.h.ApproveAs(1, "bob", r.heads[1])
		r.h.Pass()
		r.loseWriteAccess(1)
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step that asked")
		r.h.Refresh()
		r.judgeAndStep(t)
		r.requireStagings(t, "the step after the read", []int{1, 2})
	})
	t.Run("a request for changes that no event brought", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.h.Pass()
		r.addReview(1, mergewindowtest.Review{Reviewer: "carol", State: "CHANGES_REQUESTED", ID: 900})
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step that asked")
		r.h.Refresh()
		r.judgeAndStep(t)
		r.requireStagings(t, "the step after the read", []int{2})
	})
	for name, answer := range map[string]func(map[int]mergebot.MemberReviews) error{
		"the query fails":      func(map[int]mergebot.MemberReviews) error { return errors.New("GitHub answered 502") },
		"a member is left out": func(now map[int]mergebot.MemberReviews) error { delete(now, 2); return nil },
		"a member has another head": func(now map[int]mergebot.MemberReviews) error {
			now[2] = mergebot.MemberReviews{Head: "other"}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := judged(t, approvalsCase{})
			r.answer = answer
			r.judgeAndStep(t)
			r.requireStagings(t, "the step that got no usable answer")
			if n := r.unconfirmed(t); n != 0 {
				t.Errorf("%d reviews are in doubt, although GitHub said nothing against them", n)
			}
			r.answer = nil
			r.bot.Step(t.Context())
			r.requireStagings(t, "the next step", []int{1, 2})
			r.requireAsked(t, "the next step", []int{1, 2}, []int{1, 2})
		})
	}
	t.Run("new approvals that are not stored", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.h.Pass()
		r.addReview(1, mergewindowtest.Review{Reviewer: "bob", State: "APPROVED", ID: 900})
		r.addReview(2, mergewindowtest.Review{Reviewer: "alice", State: "APPROVED", ID: 901})
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step after the judgement", []int{1, 2})
	})
	t.Run("a half of a split", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{})
		r.run.g.everyRun(redStagingJobs())
		r.judgeAndStep(t)
		r.requireStagings(t, "the red staging", []int{1, 2})
		r.holdRuns()
		r.loseWriteAccess(1)
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step that asked about the first half", []int{1, 2})
		r.requireAsked(t, "the step that asked about the first half", []int{1, 2}, []int{1})
		r.h.Refresh()
		r.judgeAndStep(t)
		r.requireStagings(t, "the step after the read", []int{1, 2}, []int{2})
	})
	t.Run("the lower layer of a stack", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{stacked: true})
		r.h.Pass()
		r.loseWriteAccess(1)
		r.bot.Step(t.Context())
		r.requireAsked(t, "the step after the judgement", []int{1, 2})
		r.requireStagings(t, "the step that asked")
		r.h.Refresh()
		r.judgeAndStep(t)
		r.requireStagings(t, "the step after the read")
	})
	t.Run("an approval check", func(t *testing.T) {
		t.Parallel()
		r := judged(t, approvalsCase{byCheck: true})
		r.h.Pass()
		r.loseWriteAccess(1)
		r.bot.Step(t.Context())
		r.requireStagings(t, "the step after the judgement", []int{1, 2})
		r.requireAsked(t, "a start that no review approves")
	})
}

func (r *approvalsRig) approvals(t *testing.T, number int) int {
	t.Helper()
	var n int
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where number = $1 and state = 'APPROVED' and write_access`, number).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAStartWithoutTheLatestSnapshotComparesTheStoredApprovals: a process that has no snapshot of the
// latest judgement compares what the window has stored, and starts nothing where that can be newer than
// the group.
func TestAStartWithoutTheLatestSnapshotComparesTheStoredApprovals(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, older := range []bool{false, true} {
		name := "no snapshot"
		if older {
			name = "the snapshot of an older judgement"
		}
		start := func(t *testing.T) (r *approvalsRig, other *mergebot.Bot) {
			t.Helper()
			r = newApprovalsRig(t, mergebot.ModeStage, approvalsCase{})
			r.asks()
			r.holdRuns()
			first := r.bot
			other = &mergebot.Bot{Modes: first.Modes, GroupSizes: first.GroupSizes, Store: first.Store, GitHub: first.GitHub, Results: first.Results,
				Stagings: first.Stagings, StagingGitHub: first.StagingGitHub, Builder: first.Builder, Tokens: first.Tokens, Teller: first.Teller,
				Approvals: first.Approvals, Intervals: first.Intervals, Log: first.Log, Now: first.Now}
			first.Builder = nil
			if older {
				judged := r.h.Evaluator.OnEvaluation
				r.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
					judged(ctx, repo, s, e)
					other.OnEvaluation(ctx, repo, s, e)
				}
				r.h.Pass()
				r.h.Evaluator.OnEvaluation, r.h.Evaluator.Build = judged, "another release"
			} else {
				other.OnPass(t.Context(), mergewindowtest.Repo)
			}
			r.judgeAndStep(t)
			r.requireHooked(t, "the judgements", map[bool]int32{false: 1, true: 2}[older])
			return r, other
		}
		t.Run(name+", nothing stored since", func(t *testing.T) {
			t.Parallel()
			r, other := start(t)
			other.Step(t.Context())
			r.requireAsked(t, "the other process", []int{1, 2})
			r.requireStagings(t, "the other process", []int{1, 2})
		})
		t.Run(name+", an approval lost", func(t *testing.T) {
			t.Parallel()
			r, other := start(t)
			r.loseWriteAccess(1)
			other.Step(t.Context())
			r.requireAsked(t, "the other process", []int{1, 2})
			r.requireStagings(t, "the other process")
		})
		t.Run(name+", an approval stored since", func(t *testing.T) {
			t.Parallel()
			r, other := start(t)
			r.h.ApproveAs(1, "bob", r.heads[1])
			other.Step(t.Context())
			r.requireAsked(t, "the other process")
			r.requireStagings(t, "the other process")
			if logs := r.run.logs.String(); !strings.Contains(logs, string(mergebot.RefusedApprovalUnjudged)) {
				t.Errorf("the log does not say why nothing started:\n%s", logs)
			}
			r.bot.Builder = other.Builder
			r.judgeAndStep(t)
			r.requireStagings(t, "the process that judged", []int{1, 2})
		})
	}
}

// TestARefusedMergeIsReadBeforeTheBotTakesItAgain: when GitHub refuses a merge, the stored approvals of
// its pull requests are in doubt until the window has read them again, and nothing that holds one starts.
func TestARefusedMergeIsReadBeforeTheBotTakesItAgain(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for name, c := range map[string]approvalsCase{
		"by reviews": {}, "by reviews, a stack": {stacked: true}, "by the check": {byCheck: true}, "by the check, a stack": {byCheck: true, stacked: true},
	} {
		refused := func(t *testing.T) *approvalsRig {
			t.Helper()
			r := newApprovalsRig(t, mergebot.ModeLand, c)
			const reason = "At least 1 approving review is required by reviewers with write access."
			r.g.refuse[1], r.g.refuseStack = reason, reason
			r.h.Pass()
			return r
		}
		landRefused := func(t *testing.T, r *approvalsRig) error {
			want, numbers := map[bool]string{false: "[1]", true: "[1 2]"}[c.stacked], []int32{}
			for range 5 {
				r.bot.Step(t.Context())
				if err := r.h.Store.Pool.QueryRow(t.Context(), `
					select coalesce(array_agg((l->>'number')::int order by l->>'number'), '{}') from merge_bot_merges m, jsonb_array_elements(m.layers) l
					where m.refused_kind in ($1, $2)`, mergebot.RefusedByGitHub, mergebot.RefusedStackMergeFailed).Scan(&numbers); err != nil {
					return err
				}
				if fmt.Sprint(numbers) == want {
					return nil
				}
			}
			return fmt.Errorf("control: GitHub refused the merge of %v, want %s; logs:\n%s", numbers, want, r.run.logs.String())
		}
		stopApproving := func(r *approvalsRig) {
			if c.byCheck {
				r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.CheckConclusion = "FAILURE" })
				return
			}
			r.loseWriteAccess(1)
		}
		holdsFirst := func(t *testing.T, r *approvalsRig) (n int) {
			t.Helper()
			if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_stagings s where exists (
				select from jsonb_array_elements(s.members) m where (m->>'number')::int = 1)`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		requireFirst := func(t *testing.T, r *approvalsRig, when string, want int) {
			t.Helper()
			if got := holdsFirst(t, r); got != want {
				t.Fatalf("%s: %d stagings hold #1, want %d; logs:\n%s", when, got, want, r.run.logs.String())
			}
		}
		t.Run(name+", the approval is gone", func(t *testing.T) {
			t.Parallel()
			r := refused(t)
			stopApproving(r)
			if err := landRefused(t, r); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				r.bot.Step(t.Context())
			}
			requireFirst(t, r, "steps from the group of before the refusal", 1)
			if logs := r.run.logs.String(); !strings.Contains(logs, string(mergebot.RefusedApprovalUnread)) {
				t.Errorf("the log does not say why nothing started:\n%s", logs)
			}
			r.judgeAndStep(t)
			requireFirst(t, r, "a judgement before the read", 1)
			r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.MoreReviewPages = true })
			if !c.byCheck {
				r.h.Refresh()
				r.judgeAndStep(t)
				requireFirst(t, r, "a read that failed", 1)
			}
			r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.MoreReviewPages = false })
			r.h.Refresh()
			r.judgeAndStep(t)
			requireFirst(t, r, "the read", 1)
		})
		t.Run(name+", the approval still counts", func(t *testing.T) {
			t.Parallel()
			r := refused(t)
			if err := landRefused(t, r); err != nil {
				t.Fatal(err)
			}
			delete(r.g.refuse, 1)
			r.g.refuseStack = ""
			r.judgeAndStep(t)
			requireFirst(t, r, "a judgement before the read", 1)
			r.h.Refresh()
			r.judgeAndStep(t)
			requireFirst(t, r, "the read", 2)
		})
		t.Run(name+", a read is on its way", func(t *testing.T) {
			t.Parallel()
			r := refused(t)
			var once bool
			var landErr error
			r.h.GitHub.BeforeAnswer(func(query string) {
				if !once && strings.Contains(query, "pullRequests(states:OPEN") {
					once = true
					landErr = landRefused(t, r)
				}
			})
			r.h.Reconcile()
			if !once || landErr != nil {
				t.Fatalf("control: the window read a list: %t; %v", once, landErr)
			}
			stopApproving(r)
			r.judgeAndStep(t)
			requireFirst(t, r, "the read that began before the refusal", 1)
			r.h.Refresh()
			r.judgeAndStep(t)
			requireFirst(t, r, "the next read", 1)
		})
	}
}
