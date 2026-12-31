package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciHeldCause is the cause a held head's unread checks carry in these tests: after CI messages
// were lost without a trace, the merge window reads the checks of each open head as unread until
// Dispatch has proved that head's commit (INFRA-7179's c-ci-held (7)).
const ciHeldCause = "CI messages were lost until 08:00Z. Dispatch is reading this commit again from GitHub. No push is needed."

// checksUnreadBound is the decided bound of the bot's wait for checks the window has not read at a
// member's head, counted from the end of the staging's run, at its conclusion and at its landing.
const checksUnreadBound = 30 * time.Minute

// holdEveryHeadsChecks makes the rig's window read the checks of every open head as unread, as the
// merge window does after a loss of CI messages without a trace (holdChecksOf).
func holdEveryHeadsChecks(r *stagingRig) (lift func()) {
	return holdChecksOf(r)
}

// holdChecksOf makes the rig's window read the checks of each pull request that numbers names, or
// of every open head where numbers names none, as unread, as the merge window does after a loss
// of CI messages without a trace: each such pull request's checks are unread at its head, the
// window admits none of them, and each such head's verdict is Not judged on those checks. The
// window reads every other pull request as before. lift ends the hold: the window reads those
// checks again, as before it.
func holdChecksOf(r *stagingRig, numbers ...int) (lift func()) {
	before := r.readiness
	held := r.readiness
	held.Snapshot.PullRequests = slices.Clone(before.Snapshot.PullRequests)
	held.Evaluation.Admissions = slices.Clone(before.Evaluation.Admissions)
	held.Evaluation.Heads = slices.Clone(before.Evaluation.Heads)
	for i, pr := range held.Snapshot.PullRequests {
		if len(numbers) > 0 && !slices.Contains(numbers, pr.Number) {
			continue
		}
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadChecks)
		pr.UnreadCauses = maps.Clone(pr.UnreadCauses)
		if pr.UnreadCauses == nil {
			pr.UnreadCauses = map[string]string{}
		}
		pr.UnreadCauses[mergewindow.UnreadChecks] = ciHeldCause
		held.Snapshot.PullRequests[i] = pr
		held.Evaluation.Admissions = slices.DeleteFunc(held.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == pr.Number })
		fact := fmt.Sprintf("the checks of #%d at %s", pr.Number, pr.Head[:min(7, len(pr.Head))])
		held.Evaluation.Heads = append(held.Evaluation.Heads, mergewindow.HeadVerdict{Head: pr.Head, PullRequests: []mergewindow.PullRequestVerdict{{
			Number: pr.Number, Kind: mergewindow.NotJudged, Unread: []string{fact}, Causes: map[string]string{fact: ciHeldCause},
		}}})
	}
	r.readiness = held
	return func() { r.readiness = before }
}

// requireStagingWaits fails t unless the staging started is still the one in flight, with the same
// members at the same heads, no verdict, no split, no departure, one push and no cancel: the bot
// neither ended, split nor retested the group, and sent no member back.
func requireStagingWaits(t *testing.T, step string, pool *store.Pool, got, started mergebot.Staging, all []mergebot.Staging) {
	t.Helper()
	if got.ID != started.ID || got.Verdict != "" || !got.EndedAt.IsZero() || len(got.Halves) != 0 || len(got.Pushes) != 1 ||
		len(got.Cancels) != 0 || !sameMembers(got.Members, started.Members) {
		t.Fatalf("%s: the staging is %+v; want staging %s in flight with no verdict, no halves, one push, no cancel and members %+v",
			step, got, started.ID, started.Members)
	}
	if left := stagingDepartures(t, pool, got.Repo, got.ID); len(left) != 0 {
		t.Fatalf("%s: the bot sent %v back from staging %s; want no member sent back", step, left, got.ID)
	}
	if len(all) != 1 {
		t.Fatalf("%s: the bot holds %d stagings, %+v; want only staging %s", step, len(all), all, started.ID)
	}
}

// stagingDepartures is the number of each pull request that left staging id, by its recorded
// departure.
func stagingDepartures(t *testing.T, pool *store.Pool, repo string, id uuid.UUID) []int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select number from merge_bot_staging_left where repo=$1 and staging=$2 order by number`, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var numbers []int
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			t.Fatal(err)
		}
		numbers = append(numbers, number)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return numbers
}

// ageStagingCompletion moves the completion of staging id's pushes past the staging stall bound
// (mergebot.StagingStallAfter), as a run that ended longer ago than that bound.
func ageStagingCompletion(t *testing.T, pool *store.Pool, id uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=completed_at-$2::bigint*interval '1 microsecond' where staging=$1`,
		id, (mergebot.StagingStallAfter + mergebot.StagingStallAfter/30).Microseconds()); err != nil {
		t.Fatal(err)
	}
}

// ageStagingRunEnd sets the end of staging id's run to ago before the database's clock: the
// completion of each of its pushes' runs that has one, and the pass of a staging that passed
// (tested_at), the end of a Build Service run, whose push records no completion. The bot's
// recorded waits for the window stay as they are: the bound for unread checks counts from the end
// of the run alone.
func ageStagingRunEnd(t *testing.T, pool *store.Pool, id uuid.UUID, ago time.Duration) {
	t.Helper()
	for _, q := range []string{
		`update merge_bot_staging_pushes set completed_at=now()-$2::bigint*interval '1 microsecond' where staging=$1 and completed_at is not null`,
		`update merge_bot_stagings set tested_at=now()-$2::bigint*interval '1 microsecond' where id=$1 and tested_at is not null`,
	} {
		if _, err := pool.Exec(t.Context(), q, id, ago.Microseconds()); err != nil {
			t.Fatal(err)
		}
	}
}

// ageStagingWait moves both the completion of staging id's pushes and the bot's latest recorded
// wait for the merge window past the staging stall bound, as 30 minutes of failed reads after that
// wait do.
func ageStagingWait(t *testing.T, pool *store.Pool, id uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=completed_at-$2::bigint*interval '1 microsecond',
		waited_at=waited_at-$2::bigint*interval '1 microsecond' where staging=$1`,
		id, (mergebot.StagingStallAfter + mergebot.StagingStallAfter/30).Microseconds()); err != nil {
		t.Fatal(err)
	}
}

// startNewWindowPass records the input of a window pass that has not yet published its
// evaluation, as the window does at the start of each pass: until the bot reads that evaluation,
// its latest one no longer matches the window's input, so it can judge no readiness. end puts back
// the input the bot's evaluation matches.
func startNewWindowPass(t *testing.T, pool *store.Pool, repo string) (end func()) {
	t.Helper()
	set := func(pending string) {
		tag, err := pool.Exec(t.Context(), `update merge_window_passes set pending=$2 where repo=$1`, repo, pending)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the window's pending input of %s to %q: %v rows, %v", repo, pending, tag.RowsAffected(), err)
		}
	}
	set("a window pass that has not published its evaluation")
	return func() { set("") }
}

// When the merge window reads the checks of every open head as unread, the bot waits: it keeps the
// group's completed run and its landing, splits nothing, sends no member back, and counts no part
// of the wait against a member. Once the window reads the checks again, the same staging goes on.
// The wait has a bound (TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound): these cases
// stay within it, or the bot cannot judge readiness at their steps.
func TestTheMergeBotWaitsWhileTheWindowReadsEveryHeadsChecksAsUnread(t *testing.T) {
	t.Parallel()
	t.Run("conclusion", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
		r.step(t)
		started := r.first(t)
		if len(started.Members) != 4 || len(started.Pushes) != 1 || started.Verdict != "" {
			t.Fatalf("the ready group did not start one staging of its four members: %+v", started)
		}
		lift := holdEveryHeadsChecks(r)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		requireStagingWaits(t, "the run passed while every head's checks are unread", r.p, r.first(t), started, r.all(t))
		if r.first(t).Pushes[0].CompletedAt.IsZero() {
			t.Fatal("the bot did not record the completion of the staging's run")
		}
		ageStagingRunEnd(t, r.p, started.ID, checksUnreadBound-time.Minute)
		r.step(t)
		requireStagingWaits(t, "a minute before the bound for unread checks", r.p, r.first(t), started, r.all(t))
		// Past the staging stall bound from the run's end, a step that cannot judge readiness keeps
		// waiting: the verdict budget counts from the bot's latest recorded wait.
		ageStagingCompletion(t, r.p, started.ID)
		endPass := startNewWindowPass(t, r.p, stagingRepo)
		r.step(t)
		requireStagingWaits(t, "a new window pass has not published its evaluation past the stall bound from the run's end", r.p, r.first(t), started, r.all(t))
		endPass()
		r.g.jobsErr = errors.New("GitHub did not answer the read of the run's jobs")
		r.step(t)
		requireStagingWaits(t, "a read of the run's jobs fails past the stall bound from the run's end", r.p, r.first(t), started, r.all(t))

		lift()
		r.step(t)
		requireStagingWaits(t, "the window read the checks again, and the next read of the run's jobs fails", r.p, r.first(t), started, r.all(t))
		r.g.jobsErr = nil
		r.step(t)
		got := r.first(t)
		if got.ID != started.ID || got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 ||
			!sameMembers(got.Members, started.Members) || len(got.Halves) != 0 {
			t.Fatalf("after the window read the checks again, the staging is %+v; want staging %s passed on run 100 with its four members; logs %s",
				got, started.ID, r.logs.String())
		}
		if left := stagingDepartures(t, r.p, stagingRepo, got.ID); len(left) != 0 {
			t.Fatalf("the bot sent %v back after the hold; want none", left)
		}
	})
	t.Run("read_errors", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
		r.step(t)
		started := r.first(t)
		holdEveryHeadsChecks(r)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		ageStagingRunEnd(t, r.p, started.ID, checksUnreadBound-time.Minute)
		r.step(t)
		requireStagingWaits(t, "a minute before the bound for unread checks", r.p, r.first(t), started, r.all(t))
		r.g.jobsErr = errors.New("GitHub does not answer the reads of the run's jobs")
		r.step(t)
		requireStagingWaits(t, "a read of the run's jobs fails after the bot recorded its wait", r.p, r.first(t), started, r.all(t))

		ageStagingWait(t, r.p, started.ID)
		r.step(t)
		if got := r.first(t); got.ID != started.ID || got.Verdict != mergebot.StagingStalled || got.EndedAt.IsZero() {
			t.Fatalf("after 30 minutes of failed reads of the run's jobs since the bot's last recorded wait, the staging is %+v; want staging %s ended stalled: the wait does not hold the staging past the budget of its failed reads; logs %s",
				got, started.ID, r.logs.String())
		}
	})
	// The window can go on without publishing an evaluation of its current input for longer than the
	// stall bound, as while GitHub refuses its Checks-write token with a retry an hour later. The bot
	// then cannot judge readiness. A staging that waits for the window keeps waiting and records the
	// wait, from the first step of the wait on, so the window's own fault counts against no member.
	t.Run("window_unpublished", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
		r.step(t)
		started := r.first(t)
		lift := holdEveryHeadsChecks(r)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		requireStagingWaits(t, "the run passed while every head's checks are unread", r.p, r.first(t), started, r.all(t))
		if p := r.first(t).Pushes[0]; p.CompletedAt.IsZero() || p.WaitedAt.IsZero() {
			t.Fatalf("at the first step of the wait, the push is %+v; want its completion and its first wait for the window recorded", p)
		}
		endPass := startNewWindowPass(t, r.p, stagingRepo)
		ageStagingWait(t, r.p, started.ID)
		aged := r.first(t).Pushes[0].WaitedAt
		r.step(t)
		requireStagingWaits(t, "the window has not published an evaluation for longer than the stall bound since the bot's last recorded wait", r.p, r.first(t), started, r.all(t))
		if p := r.first(t).Pushes[0]; !p.WaitedAt.After(aged) {
			t.Fatalf("while the window has not published an evaluation, the push is %+v; want the wait recorded again after %v", p, aged)
		}
		endPass()
		lift()
		r.step(t)
		got := r.first(t)
		if got.ID != started.ID || got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 || !sameMembers(got.Members, started.Members) {
			t.Fatalf("after the window published and read the checks again, the staging is %+v; want staging %s passed on run 100 with its four members; logs %s",
				got, started.ID, r.logs.String())
		}
		if left := stagingDepartures(t, r.p, stagingRepo, got.ID); len(left) != 0 {
			t.Fatalf("the bot sent %v back after the window published again; want none", left)
		}
	})
	t.Run("landing", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		passed := r.first(t)
		lift := holdEveryHeadsChecks(r)
		// The window can also hold no read of #2's checks at all, or one at an older head.
		r.readiness.Snapshot.PullRequests[1].ChecksHead = ""
		for step := range 2 {
			r.step(t)
			got := r.first(t)
			if got.ID != passed.ID || got.Verdict != mergebot.StagingPassed || !got.EndedAt.IsZero() || !sameMembers(got.Members, passed.Members) {
				t.Fatalf("step %d of the hold: the staging is %+v; want staging %s passed and in flight to land its four members; logs %s",
					step+1, got, passed.ID, r.logs.String())
			}
			if failure := landingFailure(t, r); failure != "" {
				t.Fatalf("step %d of the hold: the landing failed: %s", step+1, failure)
			}
			if merges := g.merges(); len(merges) != 0 {
				t.Fatalf("step %d of the hold: the bot merged %v while the window had not read the checks", step+1, merges)
			}
			for _, m := range passed.Members {
				if posted := g.check(m.Head); posted != "" {
					t.Fatalf("step %d of the hold: the bot posted merge-bot %s on #%d", step+1, posted, m.Number)
				}
			}
			if left := stagingDepartures(t, r.p, stagingRepo, passed.ID); len(left) != 0 {
				t.Fatalf("step %d of the hold: the bot sent %v back from the landing; want none", step+1, left)
			}
		}

		lift()
		r.step(t)
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("after the window read the checks again, the merges are %v and the staging is %+v; want %v and the landing done; logs %s",
				got, r.first(t), want, r.logs.String())
		}
		if left := stagingDepartures(t, r.p, stagingRepo, passed.ID); len(left) != 0 {
			t.Fatalf("the bot sent %v back after the hold; want none", left)
		}
	})
	// The wait is for checks the window has not read. A check that the window did read, and found
	// failed or missing, still sends its member back at the end of the run, as before the hold.
	for _, read := range []struct {
		name   string
		change func(*mergewindow.PullRequest)
	}{
		{"read_failed", func(p *mergewindow.PullRequest) {
			p.FailedChecks = append(slices.Clone(p.FailedChecks), "pr-title")
			p.PassedChecks = slices.DeleteFunc(slices.Clone(p.PassedChecks), func(n string) bool { return n == "pr-title" })
			p.SuccessfulChecks = slices.DeleteFunc(slices.Clone(p.SuccessfulChecks), func(n string) bool { return n == "pr-title" })
			p.CheckRuns = slices.Clone(p.CheckRuns)
			for i := range p.CheckRuns {
				if p.CheckRuns[i].Name == "pr-title" {
					p.CheckRuns[i].Conclusion, p.CheckRuns[i].Failed = "failure", true
				}
			}
		}},
		{"read_missing", func(p *mergewindow.PullRequest) {
			p.PassedChecks = slices.DeleteFunc(slices.Clone(p.PassedChecks), func(n string) bool { return n == "pr-title" })
			p.SuccessfulChecks = slices.DeleteFunc(slices.Clone(p.SuccessfulChecks), func(n string) bool { return n == "pr-title" })
			p.CheckRuns = slices.DeleteFunc(slices.Clone(p.CheckRuns), func(c mergewindow.CheckRun) bool { return c.Name == "pr-title" })
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			lift := holdEveryHeadsChecks(r)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			requireStagingWaits(t, "the run passed while every head's checks are unread", r.p, r.first(t), started, r.all(t))

			lift()
			prs := slices.Clone(r.readiness.Snapshot.PullRequests)
			read.change(&prs[slices.IndexFunc(prs, func(p mergewindow.PullRequest) bool { return p.Number == 2 })])
			r.readiness.Snapshot.PullRequests = prs
			r.step(t)
			got := r.first(t)
			left := departures(t, r, got.ID)
			if got.ID != started.ID || got.Verdict != mergebot.StagingNotReady || len(left) != 1 || left[2].reason != mergebot.LeftNotReady ||
				!strings.Contains(left[2].test, "pr-title") {
				t.Fatalf("after the window read #2's pr-title as %s, the staging is %+v and its departures %+v; want staging %s not ready with #2 alone sent back for pr-title; logs %s",
					read.name, got, left, started.ID, r.logs.String())
			}
		})
	}
}

// A pending half waits whole while the window has not read the checks of one of its members.
// After a loss of CI messages, Dispatch proves the heads one at a time, so the window can read one
// member of the half as ready while it still reads another member's checks as unread. The half
// then does not match the group: the bot starts no part of it, sends no member back and does not
// consume it, as for a half the group does not hold. Once the window reads the checks, the half
// selects both members.
func TestStagingHalfWaitsForAMemberWhoseChecksTheWindowHasNotRead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	in := omitTwo(r, mergewindow.NotJudged, notJudgedLine("the checks of #2 at head-2"))
	in.Snapshot.PullRequests = slices.Clone(in.Snapshot.PullRequests)
	pr := &in.Snapshot.PullRequests[slices.IndexFunc(in.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
	pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadChecks)
	pr.UnreadCauses = map[string]string{mergewindow.UnreadChecks: ciHeldCause}
	if !recordBuiltGroup(t, r, in) {
		t.Fatal("the group without #2 was not recorded")
	}
	half := mergebot.StagingHalfMembers(split.Members, []int{1, 2})
	if got := mergebot.SelectStagingCandidates(half, r.group, nil, nil); got.Matched || len(got.Members) != 0 || len(got.Drops) != 0 {
		t.Fatalf("while the window has not read #2's checks, the half [1 2] selects %+v; want no match, no member and no drop", got)
	}
	for step := range 2 {
		r.step(t)
		for _, s := range r.all(t) {
			if s.ID == split.ID {
				continue
			}
			if s.HalfOf == split.ID && slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 1 }) ||
				slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
				t.Fatalf("step %d: the bot started %v (half of %s: %s) while the window had not read #2's checks; %s",
					step+1, stagingNumbers(s.Members), split.ID, s.HalfOf, r.logs.String())
			}
		}
		if d := readHalfDeparture(t, r, split.ID, 2); d.found {
			t.Fatalf("step %d: split %s recorded %+v for #2 while the window had not read its checks; want no departure", step+1, split.ID, d)
		}
	}

	lifted := r.readiness
	lifted.Repo, lifted.ID, lifted.Mode, lifted.Size, lifted.EvidenceFor = stagingRepo, uuid.Must(uuid.NewV7()), mergebot.ModeStage, 4, []int{1, 2, 3, 4}
	lifted.Results = map[int]mergebot.IssueResults{}
	for _, a := range lifted.Evaluation.Admissions {
		lifted.Results[a.Number] = mergebot.IssueResults{Read: true}
	}
	if got := mergebot.SelectStagingCandidates(half, mergebot.Build(lifted), nil, nil); !got.Matched || !slices.Equal(stagingNumbers(got.Members), []int{1, 2}) || len(got.Drops) != 0 {
		t.Fatalf("after the window read #2's checks, the half [1 2] selects %+v; want both members and no drop", got)
	}
}

// The same, end to end through the merge window: two ready pull requests start one staging, the
// CI record of every open head cannot be read, so the window reads each head's checks as unread,
// and the staging's run passes. The bot keeps the run until the window reads the checks again.
func TestTheMergeBotKeepsAPassedRunWhileTheMergeWindowReadsNoHeadsChecks(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeStage)
	const repo = mergewindowtest.Repo
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
	w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store}
	second := w.h.Commit(w.h.Origin.SHA("main"), "q edits q", map[string]string{"q.txt": "q\n"})
	w.h.Issue("ACME-2", "ACME", 2, "N")
	w.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ('ACME-2', now(), true, true)`)
	w.h.OpenLinked(2, "ACME-2", second, "b2", "main")
	w.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	w.h.Approve(2, second)
	w.h.Settle(2, second)
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	started, _, active, err := w.store.InFlightStaging(t.Context(), repo)
	want := []mergebot.Member{{Number: 1, Head: w.head}, {Number: 2, Head: second}}
	if err != nil || !active || len(started.Pushes) != 1 || !sameMembers(started.Members, want) {
		t.Fatalf("the two ready pull requests did not start one staging: %+v, active=%t err=%v", started, active, err)
	}
	staging := func(t *testing.T) (mergebot.Staging, []mergebot.Staging) {
		t.Helper()
		got, found, err := w.store.Staging(t.Context(), repo, started.ID)
		if err != nil || !found {
			t.Fatalf("read staging %s: found=%t err=%v", started.ID, found, err)
		}
		all, err := w.store.DayStagings(t.Context(), repo, got.StartedAt)
		if err != nil {
			t.Fatal(err)
		}
		return got, all
	}

	var unread []int
	forward := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		unread = unread[:0]
		for _, p := range s.PullRequests {
			if slices.Contains(p.Unread, mergewindow.UnreadChecks) {
				unread = append(unread, p.Number)
			}
		}
		forward(ctx, repo, s, e)
	}
	for _, m := range want {
		w.h.CI.Refuse(m.Head)
	}
	w.h.Reconcile()
	w.h.Pass()
	if !slices.Equal(unread, []int{1, 2}) {
		t.Fatalf("the window read the checks of %v as unread; want those of every open head, #1 and #2", unread)
	}
	reads.jobs[100] = greenStagingJobs()
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, repo)
	got, all := staging(t)
	requireStagingWaits(t, "the run passed while the window reads no head's checks", w.h.Store.Pool, got, started, all)
	if got.Pushes[0].Run != 100 || got.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("the bot did not record the completion of run 100: %+v", got.Pushes)
	}
	ageStagingRunEnd(t, w.h.Store.Pool, started.ID, checksUnreadBound-time.Minute)
	w.h.Pass()
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, repo)
	got, all = staging(t)
	requireStagingWaits(t, "a minute before the bound for unread checks", w.h.Store.Pool, got, started, all)

	w.h.Settle(1, w.head, "pr-title", "private-names")
	w.h.Settle(2, second)
	w.h.Reconcile()
	w.h.Pass()
	if len(unread) != 0 {
		t.Fatalf("the window still reads the checks of %v as unread after their records came back", unread)
	}
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, repo)
	got, _ = staging(t)
	if got.Verdict != mergebot.StagingPassed || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 || !sameMembers(got.Members, want) || len(got.Halves) != 0 {
		t.Fatalf("after the window read the checks again, the staging is %+v; want staging %s passed on run 100 with #1 and #2", got, started.ID)
	}
	if left := stagingDepartures(t, w.h.Store.Pool, repo, started.ID); len(left) != 0 {
		t.Fatalf("the bot sent %v back after the hold; want none", left)
	}
}

// requireNoFailureNorCooldown fails t unless member number of staging ended left it with nothing
// on its record that keeps it out of a later group: no exclusion of its head, as a failure of its
// own gives, and no cooldown, for the staging's members or for the member alone.
func requireNoFailureNorCooldown(t *testing.T, r *stagingRig, ended mergebot.Staging, number int) {
	t.Helper()
	i := slices.IndexFunc(ended.Members, func(m mergebot.Member) bool { return m.Number == number })
	if i < 0 {
		t.Fatalf("#%d is no member of staging %+v", number, ended)
	}
	member := ended.Members[i]
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, []mergebot.Member{member})
	if err != nil || slices.Contains(excluded[number], member.Head) {
		t.Fatalf("#%d's record excludes its head %s from later groups (%v, %v); want no failure on its record", number, member.Head, excluded, err)
	}
	for _, members := range [][]mergebot.Member{ended.Members, {member}} {
		whole, err := r.s.StagingCooldown(t.Context(), stagingRepo, members)
		if err != nil || whole.Active {
			t.Fatalf("staging %s's members %v have a cooldown %+v (%v); want none", ended.ID, stagingNumbers(members), whole, err)
		}
		unit, err := r.s.StagingUnitCooldown(t.Context(), stagingRepo, members)
		if err != nil || unit.Active {
			t.Fatalf("staging %s's members %v have a unit cooldown %+v (%v); want none", ended.ID, stagingNumbers(members), unit, err)
		}
	}
}

// latestStaging is the staging of the rig's day that started last.
func latestStaging(t *testing.T, r *stagingRig) mergebot.Staging {
	t.Helper()
	all := r.all(t)
	return all[len(all)-1]
}

// The wait for checks the window has not read has a bound of 30 minutes from the end of the
// staging's run. The wait saves a finished run; after 30 minutes it has cost the other members as
// much as a new run without the member whose checks are unread. Before the bound the bot keeps the
// staging, its run and every member. Past it that member alone leaves, with no failure and no
// cooldown, and the others go on; the member comes back by itself once the window reads its checks.
func TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound(t *testing.T) {
	t.Parallel()
	t.Run("conclusion", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		four := slices.Clone(r.group.Members)
		r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
		r.step(t)
		started := r.first(t)
		if len(started.Members) != 4 || len(started.Pushes) != 1 || started.Verdict != "" {
			t.Fatalf("the ready group did not start one staging of its four members: %+v", started)
		}
		lift := holdChecksOf(r, 2)
		// The window's group leaves out #2 while it has not read #2's checks.
		r.group.Members = slices.DeleteFunc(slices.Clone(four), func(m mergebot.Member) bool { return m.Number == 2 })
		r.recordGroup(t)
		r.g.jobs[100] = greenStagingJobs()
		r.step(t)
		requireStagingWaits(t, "the run passed while the window has not read #2's checks", r.p, r.first(t), started, r.all(t))
		ageStagingRunEnd(t, r.p, started.ID, checksUnreadBound-time.Minute)
		r.step(t)
		requireStagingWaits(t, "a minute before the bound for unread checks", r.p, r.first(t), started, r.all(t))

		ageStagingRunEnd(t, r.p, started.ID, checksUnreadBound+time.Minute)
		r.step(t)
		ended, found, err := r.s.Staging(t.Context(), stagingRepo, started.ID)
		left := departures(t, r, started.ID)
		two, gone := left[2]
		if err != nil || !found || ended.Verdict != mergebot.StagingNotReady || ended.EndedAt.IsZero() || len(ended.Halves) != 0 || len(left) != 1 || !gone ||
			two.test != "fact_not_read: checks" || two.run != 100 {
			t.Fatalf("a minute past the bound for unread checks, staging %s is %+v (found %t, %v) and its departures %+v; want it ended not_ready on run 100 with #2 alone sent back on its unread checks; logs %s",
				started.ID, ended, found, err, left, r.logs.String())
		}
		if two.reason != mergebot.LeftNotReady {
			t.Fatalf("#2 left staging %s as %q; want it sent back as not ready (%q), with no failure on its record", started.ID, two.reason, mergebot.LeftNotReady)
		}
		requireNoFailureNorCooldown(t, r, ended, 2)

		for range 3 {
			r.step(t)
		}
		next := latestStaging(t, r)
		if next.ID == started.ID || !sameMembers(next.Members, r.group.Members) || next.Verdict != mergebot.StagingPassed {
			t.Fatalf("after #2 left, the latest staging is %+v; want a new staging of #1, #3 and #4 that passed; logs %s", next, r.logs.String())
		}

		lift()
		r.group.Members = four
		r.recordGroup(t)
		r.step(t)
		back := latestStaging(t, r)
		if back.ID == next.ID || !slices.ContainsFunc(back.Members, func(m mergebot.Member) bool { return m.Number == 2 && m.Head == "head-2" }) {
			t.Fatalf("after the window read #2's checks, the latest staging is %+v; want a new staging that holds #2 at head-2; logs %s", back, r.logs.String())
		}
	})
	t.Run("landing", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		passed := r.first(t)
		four := slices.Clone(r.group.Members)
		holdChecksOf(r, 2)
		r.group.Members = slices.DeleteFunc(slices.Clone(four), func(m mergebot.Member) bool { return m.Number == 2 })
		r.recordGroup(t)
		requireLandingWaits := func(step string) {
			t.Helper()
			got := r.first(t)
			if got.ID != passed.ID || got.Verdict != mergebot.StagingPassed || !got.EndedAt.IsZero() || !sameMembers(got.Members, passed.Members) || len(r.all(t)) != 1 {
				t.Fatalf("%s: the stagings are %+v; want only staging %s, passed and in flight to land its four members; logs %s",
					step, r.all(t), passed.ID, r.logs.String())
			}
			if failure := landingFailure(t, r); failure != "" {
				t.Fatalf("%s: the landing failed: %s", step, failure)
			}
			if merges := g.merges(); len(merges) != 0 {
				t.Fatalf("%s: the bot merged %v while the window had not read #2's checks", step, merges)
			}
			if left := stagingDepartures(t, r.p, stagingRepo, passed.ID); len(left) != 0 {
				t.Fatalf("%s: the bot sent %v back from the landing; want none", step, left)
			}
		}
		r.step(t)
		requireLandingWaits("the first step while the window has not read #2's checks")
		ageStagingRunEnd(t, r.p, passed.ID, checksUnreadBound-time.Minute)
		r.step(t)
		requireLandingWaits("a minute before the bound for unread checks")

		ageStagingRunEnd(t, r.p, passed.ID, checksUnreadBound+time.Minute)
		r.step(t)
		ended, found, err := r.s.Staging(t.Context(), stagingRepo, passed.ID)
		left := departures(t, r, passed.ID)
		if err != nil || !found || ended.Verdict != mergebot.StagingNotReady || ended.EndedAt.IsZero() || len(left) != 1 || left[2].reason != mergebot.LeftNotReady ||
			!strings.Contains(left[2].test, "fact_not_read: checks") || len(g.merges()) != 0 {
			t.Fatalf("a minute past the bound for unread checks, staging %s is %+v (found %t, %v), its departures %+v and the merges %v; want the landing ended with no merge and #2 alone sent back as not ready on its unread checks; logs %s",
				passed.ID, ended, found, err, left, g.merges(), r.logs.String())
		}
		requireNoFailureNorCooldown(t, r, ended, 2)

		g.members = len(r.group.Members)
		r.step(t)
		next := latestStaging(t, r)
		if next.ID == passed.ID || !sameMembers(next.Members, r.group.Members) {
			t.Fatalf("after #2 left, the latest staging is %+v; want a new staging of #1, #3 and #4; logs %s", next, r.logs.String())
		}
		r.finish(next, nil)
		r.step(t)
		r.step(t)
		want := []string{"merge #1 head-1", "merge #3 head-3", "merge #4 head-4"}
		got, _, err := r.s.Staging(t.Context(), stagingRepo, next.ID)
		if merges := g.merges(); err != nil || !slices.Equal(merges, want) || got.Verdict != mergebot.StagingPassed || got.EndedAt.IsZero() {
			t.Fatalf("after #2 left, the merges are %v and staging %s is %+v (%v); want %v and that staging landed; logs %s",
				merges, next.ID, got, err, want, r.logs.String())
		}
	})
}

// A member whose checks the window has not read, and whose issue the bot reads as failed, leaves
// at the run's conclusion at once: the bot waits for the checks, and no read of them can make the
// member ready.
func TestAMemberWithUnreadChecksAndAFailedIssueFactLeavesAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fact string
		fail       func(*testing.T, *stagingRig)
	}{
		{"failed_verification", string(mergebot.LeftOutIssueResultsNotPassed), func(t *testing.T, r *stagingRig) {
			publishOpenGate(t, r, "TEST-2")
			pr := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-2"
			r.b.Results = func(_ context.Context, issue, _, _, _ string, number int) (mergebot.IssueResults, error) {
				if issue != "TEST-2" || number != 2 {
					t.Errorf("the bot read %s for #%d, want TEST-2 for #2", issue, number)
				}
				return mergebot.IssueResults{Read: true, Failing: []string{"before_merge"}}, nil
			}
		}},
		{"design_gate_not_open", string(mergebot.LeftOutDesignGateNotOpen), func(t *testing.T, r *stagingRig) {
			linkGate(t, r, gateCase{"closed", true, true, new(false)}, 2)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			if len(started.Members) != 4 || len(started.Pushes) != 1 || started.Verdict != "" {
				t.Fatalf("the ready group did not start one staging of its four members: %+v", started)
			}
			tc.fail(t, r)
			holdChecksOf(r, 2)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			got, found, err := r.s.Staging(t.Context(), stagingRepo, started.ID)
			left := departures(t, r, started.ID)
			if err != nil || !found || got.Verdict != mergebot.StagingNotReady || got.EndedAt.IsZero() || len(left) != 1 ||
				left[2].reason != mergebot.LeftNotReady || left[2].test != tc.fact || left[2].run != 100 {
				t.Fatalf("at the end of the run, with #2's checks unread and its %s, staging %s is %+v (found %t, %v) and its departures %+v; want it ended not_ready on run 100 at once, with #2 alone sent back for %s; logs %s",
					tc.name, started.ID, got, found, err, left, tc.fact, r.logs.String())
			}
		})
	}
}

// While the window has not read a member's checks, an issue fact that was not read and failed does
// not send the member back: a before_merge check that rests on CI can read as failed or unread for
// the same lost CI messages as the checks, and an issue the bot could not read is no failure. The
// member waits with its checks, and goes on once the window reads them.
func TestAMemberWithUnreadChecksWaitsForIssueFactsThatAreNotReadAndFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		results mergebot.IssueResults
		err     error
	}{
		{"failing_check_rests_on_ci", mergebot.IssueResults{Read: true, DependsOnCI: true, Failing: []string{"before_merge"}}, nil},
		{"results_unread", mergebot.IssueResults{Failing: []string{"before_merge"}}, nil},
		{"read_fails", mergebot.IssueResults{}, errors.New("the gate could not read the CI record that before_merge rests on")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			publishOpenGate(t, r, "TEST-2")
			pr := &r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-2"
			results, readErr := tc.results, tc.err
			r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
				return results, readErr
			}
			lift := holdChecksOf(r, 2)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			requireStagingWaits(t, "the run passed while the window has not read #2's checks", r.p, r.first(t), started, r.all(t))

			lift()
			results, readErr = mergebot.IssueResults{Read: true, DependsOnCI: true}, nil
			r.step(t)
			got := r.first(t)
			if got.ID != started.ID || got.Verdict != mergebot.StagingPassed || !sameMembers(got.Members, started.Members) {
				t.Fatalf("after the window read #2's checks and its issue passed, the staging is %+v; want staging %s passed with its four members; logs %s",
					got, started.ID, r.logs.String())
			}
		})
	}
}
