package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestMergeBotDrainStartsNoGroupOrStaging(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]int{mergebot.ModePrint: 1, mergebot.Drain("rollback-1"): 0} {
		w := newBotWindow(t, mode)
		w.h.Pass()
		w.bot.Step(t.Context())
		if groups := w.groups(t); len(groups) != want {
			t.Errorf("%s recorded %d groups, want %d: %+v", mode, len(groups), want, groups)
		}
	}
	for mode, want := range map[string]int{mergebot.ModeLand: 1, mergebot.Drain("rollback-1"): 0} {
		r := newStagingRig(t)
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if got := len(r.all(t)); got != want {
			t.Errorf("%s started %d stagings from a recorded group, want %d", mode, got, want)
		}
	}
}

func TestMergeBotLandThenDrainThenOffLosesNoLanding(t *testing.T) {
	r, g := newLandingRig(t)
	r.landSteps(t, g, 4)
	if !landed(t, r) {
		t.Fatalf("control: land did not land the group: merges=%v staging=%+v", g.merges(), r.first(t))
	}
	finished := r.first(t)
	for _, mode := range []string{mergebot.Drain("rollback-1"), mergebot.ModeOff} {
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if after := r.first(t); after.EndedAt != finished.EndedAt || after.Verdict != mergebot.StagingPassed {
			t.Fatalf("%s changed a finished landing: %+v, was %+v", mode, after, finished)
		}
	}
}

func drainingStaging(t *testing.T, start string) (r *stagingRig, g *landingGitHub, release func()) {
	t.Helper()
	r = newStagingRig(t)
	g = wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = start
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	if s := r.first(t); s.Verdict != "" || !s.EndedAt.IsZero() {
		t.Fatalf("control: the staging started under %s ended before the move to drain: %+v", start, s)
	}
	r.b.Modes[stagingRepo] = mergebot.Drain("rollback-1")
	return r, g, func() { delete(r.g.jobs, 100) }
}

func TestMergeBotDrainMergesNoStagingThatPassesInDrain(t *testing.T) {
	for _, start := range []string{mergebot.ModeStage, mergebot.ModeLand, "unrecorded"} {
		t.Run(start, func(t *testing.T) {
			mode := start
			if start == "unrecorded" {
				mode = mergebot.ModeLand
			}
			r, g, release := drainingStaging(t, mode)
			if start == "unrecorded" {
				if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_mode=null where repo=$1`, stagingRepo); err != nil {
					t.Fatal(err)
				}
			}
			release()
			r.step(t)
			r.step(t)
			s := r.first(t)
			if s.Verdict != mergebot.StagingPassed || len(g.calls) != 0 {
				t.Fatalf("the staging did not pass in drain, or reached GitHub: %+v calls=%v logs: %s", s, g.calls, r.logs.String())
			}
			var ended string
			if err := r.p.QueryRow(t.Context(), `select coalesce(ended_mode,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&ended); err != nil || s.EndedAt.IsZero() || ended != mergebot.ModeDrain {
				t.Fatalf("a staging started under %s that passed in drain: ended at %v in mode %q (%v); want ended, in drain", start, s.EndedAt, ended, err)
			}
		})
	}
}

func TestMergeBotLandStagesAgainWhatPassedInDrain(t *testing.T) {
	r, _, release := drainingStaging(t, mergebot.ModeLand)
	release()
	r.step(t)
	r.step(t)
	drained := r.first(t)
	var ended string
	if err := r.p.QueryRow(t.Context(), `select coalesce(ended_mode,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, drained.ID).Scan(&ended); err != nil ||
		drained.Verdict != mergebot.StagingPassed || drained.EndedAt.IsZero() || ended != mergebot.ModeDrain {
		t.Fatalf("control: the land staging did not pass and end in drain: %+v, ended in %q (%v); logs %s", drained, ended, err, r.logs.String())
	}
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || all[1].StartedMode != mergebot.ModeLand || all[1].BaseSHA != drained.BaseSHA || !sameMembers(all[1].Members, drained.Members) {
		t.Fatalf("back in land, the members that passed in drain did not stage again: %+v; logs %s", all, r.logs.String())
	}
}

func TestMergeBotDrainClearsEveryStandingSuccess(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 4
	r.landSteps(t, g, 2)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("setup merges = %v", got)
	}
	g.mu.Lock()
	g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
	g.checks["head-9"] = "success"
	g.mu.Unlock()
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
		values ($1,$2,'failure_posted','base',now(),'[{"number":9,"head":"head-9","commit":""}]')`, stagingRepo, r.first(t).ID); err != nil {
		t.Fatal(err)
	}
	r.b.Modes[stagingRepo] = mergebot.Drain("rollback-1")
	drained := func() bool {
		t.Helper()
		var drained bool
		if err := r.p.QueryRow(t.Context(), `select exists (select 1 from merge_bot_merges where repo=$1 and action='drained' and drain_id='rollback-1' and staging is null and layers='[]')`,
			stagingRepo).Scan(&drained); err != nil {
			t.Fatal(err)
		}
		return drained
	}
	for range 8 {
		g.mu.Lock()
		from := len(g.checkReads)
		g.mu.Unlock()
		r.step(t)
		if !drained() {
			continue
		}
		g.mu.Lock()
		reads := slices.Clone(g.checkReads[from:])
		var pending []string
		for id, req := range g.requests {
			if req.status == mergebot.StackMergePending {
				pending = append(pending, id)
			}
		}
		var standing []string
		for _, n := range []int{2, 3, 4, 9} {
			if p := g.pulls[n]; !p.merged && g.checks[p.head] == "success" {
				standing = append(standing, p.head)
			}
		}
		g.mu.Unlock()
		if len(pending) != 0 || len(standing) != 0 || !slices.Contains(reads, "head-9 failure") {
			t.Fatalf("the drained row came with stack calls pending %v, successes standing on unmerged heads %v, and this step's check reads %v (want head-9's failure read); calls=%v",
				pending, standing, reads, g.calls)
		}
		break
	}
	if !drained() || g.check("head-9") != "failure" {
		t.Fatalf("drain wrote no drained row, or left head-9 at %q: calls=%v logs=%s", g.check("head-9"), g.calls, r.logs.String())
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || len(r.all(t)) != 1 {
		t.Fatalf("drain merged %v or started a staging (%d stagings)", got, len(r.all(t)))
	}
	g.mu.Lock()
	resolved := g.pulls[2].merged && g.pulls[3].merged
	g.mu.Unlock()
	if !resolved {
		t.Fatalf("the stack call was not read to its end: calls=%v", g.calls)
	}
}

func TestMergeBotDrainReadsOnlyTheHeadsOfRowsAfterTheLatestDrainedRow(t *testing.T) {
	r, g := newLandingRig(t)
	g.mu.Lock()
	g.pulls[8] = &landingPull{head: "head-8", base: botBranch, closed: true}
	g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
	g.checks["head-8"], g.checks["head-9"] = "success", "success"
	g.mu.Unlock()
	failed := func(number int, head string) {
		t.Helper()
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
			values ($1,$2,'failure_posted','base',now(),jsonb_build_array(jsonb_build_object('number',$3::integer,'head',$4::text,'commit','')))`,
			stagingRepo, r.first(t).ID, number, head); err != nil {
			t.Fatal(err)
		}
	}
	failed(8, "head-8")
	if err := r.s.JournalDrained(t.Context(), stagingRepo, "earlier"); err != nil {
		t.Fatal(err)
	}
	failed(9, "head-9")
	r.b.Modes[stagingRepo] = mergebot.Drain("rollback-1")
	for range 4 {
		r.step(t)
		if drained, err := r.s.Drained(t.Context(), stagingRepo, "rollback-1"); err != nil {
			t.Fatal(err)
		} else if drained {
			break
		}
	}
	g.mu.Lock()
	reads := slices.Clone(g.checkReads)
	g.mu.Unlock()
	if drained, err := r.s.Drained(t.Context(), stagingRepo, "rollback-1"); err != nil || !drained || g.check("head-9") != "failure" || !slices.Contains(reads, "head-9 failure") {
		t.Fatalf("drain wrote no drained row (%v, %v), or left head-9 at %q, after the check reads %v; calls=%v", drained, err, g.check("head-9"), reads, g.calls)
	}
	if slices.ContainsFunc(reads, func(read string) bool { return strings.HasPrefix(read, "head-8 ") }) || g.check("head-8") != "success" {
		t.Fatalf("drain read head-8, whose row the latest drained row follows: reads %v, head-8 at %q", reads, g.check("head-8"))
	}
}

// c-drain (INFRA-7964's verification): in drain mode the bot merges nothing more. It reads each
// pending merge call until the call settles, then posts merge-bot failure on each head whose
// standing success did not merge, keeps the success of each head that merged, and writes the
// drained row with the id of this drain only after the last call has settled. The rollback's
// ruleset write waits for the drained row of its own drain id (Store.Drained), and the row of an
// earlier drain does not count. Each drain here has a drain id of its own; drains run after a
// cutover that stopped before its ruleset write, where the bot never left stage, and after one
// that finished, where land merged.
func TestMergeBotDrain(t *testing.T) {
	t.Run("no_pending_clears_at_once", func(t *testing.T) {
		t.Run("cutover_stopped_before_its_write", func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.step(t)
			if all := r.all(t); len(all) != 1 || all[0].StartedMode != mergebot.ModeStage {
				t.Fatalf("control: stage mode started no staging: %+v", all)
			}
			r.b.Modes[stagingRepo] = mergebot.Drain("cutover-stopped")
			r.step(t)
			if !drainedBy(t, r, "cutover-stopped") || len(g.posts()) != 0 || len(g.merges()) != 0 {
				t.Fatalf("a drain with no merge call and no success of the bot's wrote no drained row at its first step, or wrote to GitHub: drained ids %v, calls %v, logs %s",
					drainedIDs(t, r), g.calls, r.logs.String())
			}
		})
		t.Run("cutover_finished", func(t *testing.T) {
			r, g := newLandingRig(t)
			r.landSteps(t, g, 4)
			if !landed(t, r) {
				t.Fatalf("control: land did not land the group: merges=%v staging=%+v", g.merges(), r.first(t))
			}
			g.mu.Lock()
			g.pulls[9] = &landingPull{head: "head-9", base: botBranch}
			g.checks["head-9"] = "success"
			g.mu.Unlock()
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
				values ($1,$2,'failure_posted','base',now(),'[{"number":9,"head":"head-9","commit":""}]')`, stagingRepo, r.first(t).ID); err != nil {
				t.Fatal(err)
			}
			r.b.Modes[stagingRepo] = mergebot.Drain("cutover-finished")
			r.step(t)
			if g.check("head-9") != "failure" {
				t.Fatalf("with no merge call pending, the drain's first step left the success standing on head-9, which did not merge: calls %v", g.calls)
			}
			stepUntilDrained(t, r, "cutover-finished")
			if failed := failurePosts(g, "head-1", "head-2", "head-3", "head-4"); len(failed) != 0 {
				t.Fatalf("the drain cleared the success of a head that merged: %v", failed)
			}
			if got := g.merges(); len(got) != 4 {
				t.Fatalf("the drain merged: %v", got)
			}
		})
	})
	t.Run("pending_call_settles_merged", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.check("head-1") != "success" || unsettledMerges(t, r) != 1 {
			t.Fatalf("control: #1's merge call left no unsettled merge with its success standing: merges %v, head-1 at %q, unsettled %d", got, g.check("head-1"), unsettledMerges(t, r))
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-merged")
		stepUntilDrained(t, r, "rollback-merged")
		if failed := failurePosts(g, "head-1"); len(failed) != 0 || g.check("head-1") != "success" {
			t.Fatalf("the drain cleared the success of #1, whose merge call settled as merged: %v, head-1 at %q", failed, g.check("head-1"))
		}
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
			t.Fatalf("the drain merged: %v", got)
		}
	})
	t.Run("pending_call_settles_refused", func(t *testing.T) {
		r, g := pendingStack(t)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-refused")
		for range 3 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || drainedBy(t, r, "rollback-refused") {
				t.Fatalf("while the stack's merge call was pending, the drain posted %v or wrote its drained row (%v)", failed, drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, "merge conflict between base and head"
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback-refused")
		if g.check("head-2") != "failure" || g.check("head-3") != "failure" {
			t.Fatalf("the drain left a success standing on a head whose merge call GitHub refused: head-2 at %q, head-3 at %q", g.check("head-2"), g.check("head-3"))
		}
		if failed := failurePosts(g, "head-1"); len(failed) != 0 || g.check("head-1") != "success" {
			t.Fatalf("the drain cleared the success of #1, which merged: %v", failed)
		}
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
			t.Fatalf("the drain merged: %v", got)
		}
	})
	t.Run("drain_replay_keeps_a_head_merged_after_the_failed_post", func(t *testing.T) {
		r, g := pendingStack(t)
		g.mu.Lock()
		g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, "merge conflict between base and head"
		g.failPostFor["failure"] = true
		g.mu.Unlock()

		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-replay-after-merge")
		r.step(t)
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 2 || rows[1].FailurePlan.AttemptedAt == nil ||
			!slices.Equal(rows[1].FailurePlan.Heads, []string{"head-2", "head-3"}) ||
			g.check("head-2") != "success" || drainedBy(t, r, "rollback-replay-after-merge") {
			t.Fatalf("control: the failed post left no pending plan with the success standing: rows %+v, calls %v, err %v", rows, g.calls, err)
		}

		g.mergeOutside(2)
		mergebot.RestartForTest(r.b)
		g.failPostFor["failure"] = false
		r.b.Now = func() time.Time { return time.Now().Add(mergewindow.CheckCreateSettledAfter) }
		stepUntilDrained(t, r, "rollback-replay-after-merge")
		if failed := failurePosts(g, "head-2"); len(failed) != 0 || g.check("head-2") != "success" || g.check("head-3") != "failure" {
			t.Fatalf("replay should keep the head that merged after the failed post and fail the unmerged head: head-2 %q, head-3 %q, posts %v",
				g.check("head-2"), g.check("head-3"), g.posts())
		}
		rows, err = r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 2 || len(rows[1].Layers) != 2 || !rows[1].Layers[0].ObservedMerged || rows[1].FailurePlan.Posted != 2 ||
			rows[1].FailurePlan.RunIDs[0] != 0 || rows[1].FailurePlan.RunIDs[1] <= 0 {
			t.Fatalf("the journal should keep the observed merge and an ID only for the failure that posted: rows %+v, err %v", rows, err)
		}
	})
	t.Run("pending_stack_call_settles", func(t *testing.T) {
		r, g := pendingStack(t)
		g.mu.Lock()
		g.pending = 3
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-stack")
		for range 8 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 {
				t.Fatalf("the drain posted failure on a layer of the stack, whose merge call settled as merged: %v", failed)
			}
			if drainedBy(t, r, "rollback-stack") {
				if unsettled := unsettledMerges(t, r); unsettled != 0 {
					t.Fatalf("the drain wrote its drained row with %d merge calls unsettled", unsettled)
				}
				break
			}
		}
		g.mu.Lock()
		request := *g.requests["request-1"]
		g.mu.Unlock()
		if !drainedBy(t, r, "rollback-stack") || request.status != mergebot.StackMergeMerged || request.reads != 3 {
			t.Fatalf("the drain did not read the stack's merge call until it settled: drained ids %v, request %+v", drainedIDs(t, r), request)
		}
		if g.check("head-2") != "success" || g.check("head-3") != "success" {
			t.Fatalf("the drain cleared the success of a layer that merged: head-2 at %q, head-3 at %q", g.check("head-2"), g.check("head-3"))
		}
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
			t.Fatalf("the drain merged: %v", got)
		}
	})
	t.Run("drained_after_last_settle", func(t *testing.T) {
		r, g := pendingStack(t)
		earlier := uuid.Must(uuid.NewV7())
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,sha,tree,commits,verdict,ended_at)
			values ($1,$2,$3,'base','[{"number":8,"head":"head-8"},{"number":9,"head":"head-9"}]','earlier-sha','earlier-tree','[]','passed',now())`,
			stagingRepo, earlier, uuid.Must(uuid.NewV7())); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,stack_request,layers)
			values ($1,$2,'success_posted','base',now(),'request-9','[{"number":8,"head":"head-8","commit":""},{"number":9,"head":"head-9","commit":""}]')`,
			stagingRepo, earlier); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		g.pulls[8], g.pulls[9] = &landingPull{head: "head-8", base: botBranch}, &landingPull{head: "head-9", base: "branch-8"}
		g.checks["head-8"], g.checks["head-9"] = "success", "success"
		g.stacks[9] = []int{8, 9}
		g.requests["request-9"] = &stackRequest{top: 9, status: mergebot.StackMergePending}
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-two")
		for range 2 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3", "head-8", "head-9"); len(failed) != 0 || drainedBy(t, r, "rollback-two") {
				t.Fatalf("with two merge calls pending, the drain posted %v or wrote its drained row (%v)", failed, drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		g.requests["request-9"].status, g.requests["request-9"].reason = mergebot.StackMergeFailed, "merge conflict between base and head"
		g.mu.Unlock()
		for range 4 {
			r.step(t)
			if drainedBy(t, r, "rollback-two") {
				t.Fatalf("the drain wrote its drained row once the first of two merge calls settled, while the stack call of #3 was pending: calls %v", g.calls)
			}
		}
		if g.check("head-8") != "failure" || g.check("head-9") != "failure" {
			t.Fatalf("control: the settled refused call left head-8 at %q and head-9 at %q", g.check("head-8"), g.check("head-9"))
		}
		g.mu.Lock()
		g.pending = 0
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback-two")
		if requestStatus(g, "request-1") != mergebot.StackMergeMerged || g.check("head-2") != "success" || g.check("head-3") != "success" {
			t.Fatalf("the last merge call did not settle as merged before the drained row, or its layers lost their success: request-1 %s, head-2 at %q, head-3 at %q",
				requestStatus(g, "request-1"), g.check("head-2"), g.check("head-3"))
		}
	})
	t.Run("earlier_drained_row_not_used", func(t *testing.T) {
		r := newStagingRig(t)
		stopped := wireLandingGitHub(r)
		r.b.Modes[stagingRepo] = mergebot.Drain("cutover-stopped")
		r.step(t)
		if !drainedBy(t, r, "cutover-stopped") || len(stopped.posts()) != 0 {
			t.Fatalf("control: the drain after a cutover that stopped before its write wrote no drained row (%v), or posted %v", drainedIDs(t, r), stopped.posts())
		}
		r, g := landingRigOn(t, r, 2, 3)
		g.pending = 1 << 20
		r.landSteps(t, g, 2)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || requestStatus(g, "request-1") != mergebot.StackMergePending {
			t.Fatalf("control: the finished cutover's landing left no stack merge call pending: merges %v", got)
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback")
		for range 3 {
			r.step(t)
			if drainedBy(t, r, "rollback") {
				t.Fatalf("the rollback's ruleset write would go ahead while this drain's stack merge call is pending: drained ids %v", drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		g.pending = 0
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback")
		if requestStatus(g, "request-1") != mergebot.StackMergeMerged {
			t.Fatalf("the drained row of rollback came before its stack merge call settled: %s", requestStatus(g, "request-1"))
		}
		if got := drainedIDs(t, r); !slices.Equal(got, []string{"cutover-stopped", "rollback"}) {
			t.Fatalf("the journal's drained rows carry the drain ids %v, want one row for each drain: [cutover-stopped rollback]", got)
		}
	})
	t.Run("restart_while_github_holds_a_stack_merge", func(t *testing.T) {
		r, g := lostStackRequest(t)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-restart")
		for range 4 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || drainedBy(t, r, "rollback-restart") {
				t.Fatalf("while GitHub still held the stack merge whose request the journal lost, the drain posted %v or wrote its drained row (%v)", failed, drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		g.requests["request-1"].status = mergebot.StackMergeMerged
		for _, layer := range g.stacks[3] {
			g.apply(layer)
		}
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback-restart")
		if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || g.check("head-2") != "success" || g.check("head-3") != "success" {
			t.Fatalf("the drain cleared the success of a layer that GitHub's stack merge merged: %v, head-2 at %q, head-3 at %q", failed, g.check("head-2"), g.check("head-3"))
		}
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
			t.Fatalf("the drain merged: %v", got)
		}
	})
	t.Run("restart_keeps_the_pending_stack_check_when_another_pull_shares_its_head", func(t *testing.T) {
		r, g := lostStackRequest(t)
		g.mu.Lock()
		g.pulls[40] = &landingPull{head: "head-2", base: "maintenance"}
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-shared-head")
		r.step(t)
		if requestStatus(g, "request-1") != mergebot.StackMergePending || drainedBy(t, r, "rollback-shared-head") {
			t.Fatalf("control: the stack should still be pending and the drain incomplete: calls %v", g.calls)
		}
		if failed := failurePosts(g, "head-2"); len(failed) != 0 || g.check("head-2") != "success" {
			t.Fatalf("the startup sweep cleared a shared check while the stack was pending: calls %v, head-2 %q", g.calls, g.check("head-2"))
		}

		g.mu.Lock()
		g.requests["request-1"].status = mergebot.StackMergeMerged
		for _, layer := range g.stacks[3] {
			g.apply(layer)
		}
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback-shared-head")
		if got := g.check("head-2"); got != "success" {
			t.Fatalf("the completed drain cleared the shared check on the merged head: got %q, calls %v", got, g.calls)
		}
	})
	t.Run("closed_layers_leave_a_stack_merge_in_doubt", func(t *testing.T) {
		r, g := lostStackRequest(t)
		g.mu.Lock()
		g.pulls[2].closed, g.pulls[3].closed = true, true
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-closed")
		for range 4 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || drainedBy(t, r, "rollback-closed") {
				t.Fatalf("with both layers closed and GitHub's stack merge still pending, the drain posted %v or wrote its drained row (%v)", failed, drainedIDs(t, r))
			}
		}
		if requestStatus(g, "request-1") != mergebot.StackMergePending {
			t.Fatalf("control: GitHub's stack merge is no longer pending: %s", requestStatus(g, "request-1"))
		}
	})
	t.Run("restart_after_github_failed_the_stack_merge", func(t *testing.T) {
		r, g := lostStackRequest(t)
		g.mu.Lock()
		g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, "merge conflict between base and head"
		g.mu.Unlock()
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-failed")
		for range 4 {
			r.step(t)
			if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || drainedBy(t, r, "rollback-failed") {
				t.Fatalf("with the stack's heads open and its merge's outcome unknown to the bot, the drain posted %v or wrote its drained row (%v)", failed, drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		moveStackTop(t, r, g)
		g.mu.Unlock()
		stepUntilDrained(t, r, "rollback-failed")
		if g.check("head-2") != "failure" || g.check("head-3") != "failure" {
			t.Fatalf("once the top layer's head moved, which ends GitHub's pending merge, the drain left a success standing: head-2 at %q, head-3 at %q", g.check("head-2"), g.check("head-3"))
		}
	})
	t.Run("cancelled_merge_reads_the_layers_again", func(t *testing.T) {
		r, g := lostStackRequest(t)
		reads := 0
		g.onPullRead = func(number int) {
			if number != 3 {
				return
			}
			reads++
			if reads != 2 {
				return
			}
			g.apply(2)
			moveStackTop(t, r, g)
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-cancelled")
		stepUntilDrained(t, r, "rollback-cancelled")
		if g.check("head-2") != "success" {
			t.Fatalf("the drain cleared the success of #2, which merged at its tested head before the read that showed the top layer's head moved: head-2 at %q, posts %v",
				g.check("head-2"), g.posts())
		}
		if g.check("head-3") != "failure" {
			t.Fatalf("the drain left a success standing on #3, which did not merge and whose head moved: head-3 at %q", g.check("head-3"))
		}
	})
	t.Run("cancelled_merge_keeps_a_layer_already_seen_merged", func(t *testing.T) {
		r, g := lostStackRequest(t)
		open, err := g.PullRequest(t.Context(), stagingRepo, 2)
		if err != nil || open.Merged || open.Head != "head-2" {
			t.Fatalf("control: lower layer before the merge = %+v, err=%v", open, err)
		}
		commit := g.apply(2)
		topReads := 0
		g.onPullRead = func(number int) {
			if number == 3 {
				topReads++
				if topReads == 2 {
					moveStackTop(t, r, g)
				}
			}
		}
		sawMerge := false
		failureAttempted, rereadMerged := false, false
		g.onPost = func(post githubapp.CheckRunPost) {
			failureAttempted = failureAttempted || post.Conclusion == "failure"
		}
		r.b.StagingGitHub = landingPullResponses{g, func(number int, pull mergebot.PullRequestState) mergebot.PullRequestState {
			if number != 2 {
				return pull
			}
			if topReads >= 2 {
				rereadMerged = rereadMerged || !failureAttempted
				return open
			}
			sawMerge = sawMerge || (pull.Merged && pull.Head == "head-2" && pull.MergeCommit == commit)
			return pull
		}}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-stale-layer")
		stepUntilDrained(t, r, "rollback-stale-layer")
		if !sawMerge || topReads < 2 {
			t.Fatalf("control: drain saw lower merge=%t and read top layer %d times", sawMerge, topReads)
		}
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "failure" {
			t.Fatalf("want success on the observed merge and failure on the cancelled top layer, got head-2 %q and head-3 %q, posts %v", lower, top, g.posts())
		}
		if rereadMerged {
			t.Fatal("the cancellation read included a layer already observed merged at its tested head")
		}
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 2 || len(rows[1].Layers) != 2 || rows[1].Layers[0].Commit != commit {
			t.Fatalf("the stack journal lost merge commit %s: rows=%+v, err=%v", commit, rows, err)
		}
	})
	t.Run("drain_replays_a_journaled_failure_after_restart", func(t *testing.T) {
		r, g := lostStackRequest(t)
		lower, err := g.PullRequest(t.Context(), stagingRepo, 2)
		if err != nil || lower.Merged || lower.Head != "head-2" {
			t.Fatalf("control: lower layer before the merge = %+v, err=%v", lower, err)
		}
		top, err := g.PullRequest(t.Context(), stagingRepo, 3)
		if err != nil || top.Merged || top.Head != "head-3" {
			t.Fatalf("control: top layer before it moved = %+v, err=%v", top, err)
		}
		staging := r.first(t).ID
		commit := g.apply(2)
		moveStackTop(t, r, g)
		g.failPostFor["failure"] = true
		attempted := false
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA != "head-3" || post.Conclusion != "failure" {
				return
			}
			attempted = true
			rows, err := r.s.Merges(t.Context(), stagingRepo, staging)
			if err != nil || len(rows) != 2 || len(rows[1].Layers) != 2 || rows[1].Layers[0].Commit != commit {
				t.Errorf("the journal did not hold the lower merge before the first failure post: rows=%+v, err=%v", rows, err)
			}
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-replay")
		r.step(t)
		if !attempted || drainedBy(t, r, "rollback-replay") || g.check("head-3") != "success" {
			t.Fatalf("control: the top failure post should be attempted without taking effect or finishing the drain: calls %v", g.calls)
		}

		mergebot.RestartForTest(r.b)
		g.failPostFor["failure"], g.onPost = false, nil
		r.b.StagingGitHub = landingPullResponses{g, func(number int, pull mergebot.PullRequestState) mergebot.PullRequestState {
			switch number {
			case 2:
				return lower
			case 3:
				return top
			default:
				return pull
			}
		}}
		r.b.Now = func() time.Time { return time.Now().Add(mergewindow.CheckCreateSettledAfter) }
		stepUntilDrained(t, r, "rollback-replay")
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "failure" {
			t.Fatalf("journal replay should preserve the merged head and fail the cancelled one, got head-2 %q and head-3 %q, posts %v", lower, top, g.posts())
		}
	})
	t.Run("drain_replays_only_unacknowledged_failure_posts", func(t *testing.T) {
		r, g := lostStackRequest(t)
		moveStackTop(t, r, g)
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA == "head-3" && post.Conclusion == "failure" {
				g.failPostFor["failure"] = true
			}
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-partial-post")
		r.step(t)
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "failure" || top != "success" || drainedBy(t, r, "rollback-partial-post") {
			t.Fatalf("control: only the first post took effect before restart, got head-2 %q and head-3 %q", lower, top)
		}

		mergebot.RestartForTest(r.b)
		g.failPostFor["failure"], g.onPost = false, nil
		r.b.Now = func() time.Time { return time.Now().Add(mergewindow.CheckCreateSettledAfter) }
		stepUntilDrained(t, r, "rollback-partial-post")
		if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 2 || g.check("head-3") != "failure" {
			t.Fatalf("the replay should post once to each head in total: %v", failed)
		}
	})
	t.Run("startup_keeps_a_recorded_merge_without_a_commit_sha", func(t *testing.T) {
		r, g := lostStackRequest(t)
		open := *g.pulls[2]
		g.apply(2)
		g.pulls[2].mergeCommit = ""
		moveStackTop(t, r, g)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-merged-without-sha")
		stepUntilDrained(t, r, "rollback-merged-without-sha")
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "failure" {
			t.Fatalf("control: before restart, head-2 = %q and head-3 = %q", lower, top)
		}

		mergebot.RestartForTest(r.b)
		g.pulls[2] = &open
		r.step(t)
		if lower := g.check("head-2"); lower != "success" {
			t.Fatalf("the startup sweep cleared a success on a recorded merge after GitHub returned old state: head-2 at %q, posts %v", lower, g.posts())
		}
	})
	t.Run("stale_top_head_cannot_cancel_a_pending_stack", func(t *testing.T) {
		r, g := lostStackRequest(t)
		recordFormerStackHead(t, r, "head-before-the-stack-request", -time.Minute)
		topReads := 0
		r.b.StagingGitHub = landingPullResponses{g, func(number int, state mergebot.PullRequestState) mergebot.PullRequestState {
			if number == 3 {
				topReads++
				if topReads == 2 {
					state.Head = "head-before-the-stack-request"
				}
			}
			return state
		}}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-stale-top")
		for range 3 {
			r.step(t)
		}
		if requestStatus(g, "request-1") != mergebot.StackMergePending {
			t.Fatal("control: the pending request must remain live")
		}
		if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 0 || drainedBy(t, r, "rollback-stale-top") {
			t.Fatalf("a stale top head caused failure posts %v or a drained row %v while the request remained pending", failed, drainedIDs(t, r))
		}
	})
	t.Run("later_top_push_settles_a_cancellation_inside_the_send_window", func(t *testing.T) {
		r, g := lostStackRequest(t)
		g.pulls[3].head = "first-push"
		g.requests["request-1"].status = mergebot.StackMergeFailed
		recordStackTopPush(t, r, "head-3", "first-push", 5*time.Second)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-later-push")
		r.step(t)
		if drainedBy(t, r, "rollback-later-push") || len(failurePosts(g, "head-2", "head-3")) != 0 {
			t.Fatal("a push within the possible send window must leave the call in doubt")
		}

		recordStackTopPush(t, r, "first-push", "second-push", 5*time.Minute)
		r.step(t)
		if drainedBy(t, r, "rollback-later-push") || len(failurePosts(g, "head-2", "head-3")) != 0 {
			t.Fatal("a stale GitHub read must not settle on a recorded push to a different head")
		}
		g.pulls[3].head = "second-push"
		stepUntilDrained(t, r, "rollback-later-push")
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "failure" || top != "failure" {
			t.Fatalf("the later recorded push settles the call and clears both successes, got %q and %q", lower, top)
		}
	})
	t.Run("immediate_recovery_keeps_a_merge_seen_before_a_read_error", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		g.pending = 1 << 20
		open, err := g.PullRequest(t.Context(), stagingRepo, 2)
		if err != nil || open.Merged || open.Head != "head-2" {
			t.Fatalf("control: lower layer before merge = %+v, err=%v", open, err)
		}
		w := &landingLostStackAfterLowerMerge{landingGitHub: g}
		sawMerge, failedTop := false, false
		r.b.Writes = w
		r.b.StagingGitHub = landingReadFailure{g, func(number int, pull mergebot.PullRequestState) (mergebot.PullRequestState, error) {
			if w.commit == "" {
				return pull, nil
			}
			if number == 2 {
				if sawMerge {
					return open, nil
				}
				sawMerge = pull.Merged && pull.MergeCommit == w.commit
			}
			if number == 3 && sawMerge && !failedTop {
				failedTop = true
				return mergebot.PullRequestState{}, errors.New("top read failed during immediate stack recovery")
			}
			return pull, nil
		}}
		r.landSteps(t, g, 2)
		if !sawMerge || !failedTop || requestStatus(g, "request-1") != mergebot.StackMergePending {
			t.Fatalf("control: immediate recovery saw merge=%t and failed top read=%t, calls %v", sawMerge, failedTop, g.calls)
		}
		rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
		if err != nil || len(rows) != 2 || len(rows[1].Layers) != 2 || rows[1].Layers[0].Commit != w.commit {
			t.Errorf("immediate recovery lost the lower merge %s from its partial scan: rows=%+v, err=%v", w.commit, rows, err)
		}
		mergebot.RestartForTest(r.b)
		moveStackTop(t, r, g)
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-immediate-read-error")
		stepUntilDrained(t, r, "rollback-immediate-read-error")
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "failure" {
			t.Fatalf("immediate recovery lost a merged head's success: head-2 %q, head-3 %q", lower, top)
		}
	})
	t.Run("failed_layer_read_keeps_the_merge_already_seen", func(t *testing.T) {
		r, g := lostStackRequest(t)
		open, err := g.PullRequest(t.Context(), stagingRepo, 2)
		if err != nil || open.Merged || open.Head != "head-2" {
			t.Fatalf("control: lower layer before merge = %+v, err=%v", open, err)
		}
		staging := r.first(t).ID
		commit := g.apply(2)
		sawMerge, failedTop := false, false
		r.b.StagingGitHub = landingReadFailure{g, func(number int, state mergebot.PullRequestState) (mergebot.PullRequestState, error) {
			if number == 2 && state.Merged && state.MergeCommit == commit {
				sawMerge = true
			}
			if number == 3 && sawMerge {
				failedTop = true
				return mergebot.PullRequestState{}, errors.New("top layer read failed after the lower merge was seen")
			}
			return state, nil
		}}
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-failed-layer-read")
		r.step(t)
		if !sawMerge || !failedTop {
			t.Fatalf("control: saw lower merge=%t, failed resolving top layer=%t", sawMerge, failedTop)
		}
		rows, err := r.s.Merges(t.Context(), stagingRepo, staging)
		if err != nil || len(rows) != 2 || len(rows[1].Layers) != 2 || rows[1].Layers[0].Commit != commit {
			t.Errorf("the interrupted scan lost the lower layer's merge %s: rows=%+v, err=%v", commit, rows, err)
		}

		mergebot.RestartForTest(r.b)
		moveStackTop(t, r, g)
		r.b.StagingGitHub = landingPullResponses{g, func(number int, state mergebot.PullRequestState) mergebot.PullRequestState {
			if number == 2 {
				return open
			}
			return state
		}}
		stepUntilDrained(t, r, "rollback-failed-layer-read")
		if lower, top := g.check("head-2"), g.check("head-3"); lower != "success" || top != "failure" {
			t.Fatalf("want success on the recorded merge and failure on the cancelled top layer, got head-2 %q and head-3 %q", lower, top)
		}
	})
	t.Run("drain_recovers_an_accepted_failure_post_with_no_reply", func(t *testing.T) {
		r, g := lostStackRequest(t)
		moveStackTop(t, r, g)
		w := &landingLostCheckReply{landingGitHub: g, accepted: map[githubapp.CheckRunPost]int64{}}
		r.b.StagingGitHub, r.b.Writes = w, w
		r.b.Modes[stagingRepo] = mergebot.Drain("rollback-lost-post-reply")
		attemptedAt := time.Now().UTC().Truncate(time.Second)
		r.b.Now = func() time.Time { return attemptedAt }
		r.step(t)
		if w.lostID == 0 || g.check("head-2") != "failure" || g.check("head-3") != "success" || drainedBy(t, r, "rollback-lost-post-reply") {
			t.Fatalf("control: only the lower failure must take effect with its reply lost, posts %v", g.posts())
		}
		staging := r.first(t).ID
		rows, err := r.s.Merges(t.Context(), stagingRepo, staging)
		if err != nil || len(rows) != 2 || rows[1].FailurePlan.Posted != 0 ||
			!slices.Equal(rows[1].FailurePlan.Heads, []string{"head-2", "head-3"}) {
			t.Fatalf("control: the journal must hold both heads and no acknowledgement: rows=%+v, err=%v", rows, err)
		}

		mergebot.RestartForTest(r.b)
		w.hideAccepted = true
		logStart := r.logs.Len()
		r.step(t)
		if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 1 || drainedBy(t, r, "rollback-lost-post-reply") {
			t.Fatalf("a temporarily empty check listing must leave the attempt unresolved: %v", failed)
		}
		wantRetry := attemptedAt.Add(2 * time.Minute)
		if !slices.ContainsFunc(strings.Split(r.logs.String()[logStart:], "\n"), func(line string) bool {
			_, fields, _ := strings.Cut(line, " retry_at=")
			value, _, _ := strings.Cut(fields, " ")
			retryAt, err := time.Parse(time.RFC3339Nano, value)
			return err == nil && retryAt.Equal(wantRetry) && strings.Contains(line, " head=head-2 ")
		}) {
			t.Fatalf("an unresolved failure post must explain the hold on its head: %s", r.logs.String())
		}
		w.hideAccepted = false
		stepUntilDrained(t, r, "rollback-lost-post-reply")
		if failed := failurePosts(g, "head-2", "head-3"); len(failed) != 2 || g.check("head-3") != "failure" {
			t.Fatalf("the replay must recover the accepted check rather than posting its failure again: %v", failed)
		}
		var acknowledged int64
		err = r.p.QueryRow(t.Context(), `select (failure_plan->'run_ids'->>'0')::bigint from merge_bot_merges where id=$1`, rows[1].ID).Scan(&acknowledged)
		if err != nil || acknowledged != w.lostID {
			t.Fatalf("replayed head recorded check run %d, want the accepted run %d, err=%v", acknowledged, w.lostID, err)
		}
	})
	t.Run("reused_drain_id", func(t *testing.T) {
		r := newStagingRig(t)
		wireLandingGitHub(r)
		r.b.Modes[stagingRepo] = mergebot.Drain("reused")
		r.step(t)
		r.step(t)
		if got := drainedIDs(t, r); !slices.Equal(got, []string{"reused"}) || !drainedBy(t, r, "reused") {
			t.Fatalf("control: continuing a completed drain must keep one row for its id, got %v", got)
		}
		r, g := landingRigOn(t, r, 2, 3)
		g.pending = 1 << 20
		r.landSteps(t, g, 2)
		if requestStatus(g, "request-1") != mergebot.StackMergePending {
			t.Fatalf("control: the landing after the first drain left no stack merge call pending: merges %v", g.merges())
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("reused")
		for range 3 {
			r.step(t)
			if drainedBy(t, r, "reused") {
				t.Fatalf("a second drain under the id reused counts as drained on the first drain's row while its own stack merge call is pending: drained ids %v", drainedIDs(t, r))
			}
		}
		g.mu.Lock()
		g.pending = 0
		g.mu.Unlock()
		for range 3 {
			r.step(t)
		}
		if got := drainedIDs(t, r); !slices.Equal(got, []string{"reused"}) || drainedBy(t, r, "reused") {
			t.Fatalf("a reused id authorized rollback after later landing work: drained ids %v", got)
		}
		r.b.Modes[stagingRepo] = mergebot.Drain("fresh")
		stepUntilDrained(t, r, "fresh")
		if got := drainedIDs(t, r); !slices.Equal(got, []string{"reused", "fresh"}) ||
			requestStatus(g, "request-1") != mergebot.StackMergeMerged {
			t.Fatalf("the fresh drain must record its own proof after the stack merged: ids %v, stack %s",
				got, requestStatus(g, "request-1"))
		}
	})
}

type landingPullResponses struct {
	*landingGitHub
	answer func(int, mergebot.PullRequestState) mergebot.PullRequestState
}

func (g landingPullResponses) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	pull, err := g.landingGitHub.PullRequest(ctx, repo, number)
	if err != nil {
		return pull, err
	}
	return g.answer(number, pull), nil
}

type landingReadFailure struct {
	*landingGitHub
	answer func(int, mergebot.PullRequestState) (mergebot.PullRequestState, error)
}

func (g landingReadFailure) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	pull, err := g.landingGitHub.PullRequest(ctx, repo, number)
	if err != nil {
		return pull, err
	}
	return g.answer(number, pull)
}

type landingLostCheckReply struct {
	*landingGitHub
	accepted     map[githubapp.CheckRunPost]int64
	lostID       int64
	hideAccepted bool
}

func (g *landingLostCheckReply) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	id, err := g.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
	if err != nil {
		return id, err
	}
	g.accepted[post] = id
	if post.Conclusion == "failure" && post.HeadSHA == "head-2" && g.lostID == 0 {
		g.lostID = id
		return 0, errors.New("GitHub accepted the check and lost the reply")
	}
	return id, nil
}

func (g *landingLostCheckReply) CheckRunForPost(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
	if g.hideAccepted {
		return 0, nil
	}
	return g.accepted[post], nil
}

func moveStackTop(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	const moved = "pushed-after-the-call"
	g.pulls[3].head = moved
	g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, "the pull request was updated"
	recordFormerStackHead(t, r, moved, time.Minute)
}

func recordFormerStackHead(t *testing.T, r *stagingRig, newHead string, fromPost time.Duration) {
	t.Helper()
	recordStackTopPush(t, r, "head-3", newHead, fromPost)
}

func recordStackTopPush(t *testing.T, r *stagingRig, former, newHead string, fromPost time.Duration) {
	t.Helper()
	tag, err := r.p.Exec(t.Context(), `with pull as (
		insert into pull_request_heads(repo,number,head_sha,state) values($1,3,$3,'open')
		on conflict(repo,number) do update set head_sha=excluded.head_sha returning repo,number
	)
	insert into pull_request_former_heads(repo,number,head_sha,event_at)
	select p.repo,p.number,$5,m.posted_at+make_interval(secs=>$4::double precision)
	from pull p join merge_bot_merges m on m.repo=p.repo
	where m.staging=$2 and m.stack_call and m.posted_at is not null`,
		stagingRepo, r.first(t).ID, newHead, fromPost.Seconds(), former)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record top layer's former head: %d rows, err=%v", tag.RowsAffected(), err)
	}
	for i := range r.readiness.Snapshot.PullRequests {
		if p := &r.readiness.Snapshot.PullRequests[i]; p.Number == 3 {
			p.Head = newHead
		}
	}
}

func pendingStack(t *testing.T) (*stagingRig, *landingGitHub) {
	t.Helper()
	r, g := newLandingRig(t, 2, 3)
	g.pending = 1 << 20
	r.landSteps(t, g, 2)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) || requestStatus(g, "request-1") != mergebot.StackMergePending ||
		g.check("head-2") != "success" || g.check("head-3") != "success" {
		t.Fatalf("control: no stack merge call is pending with its successes standing: merges %v, calls %v", got, g.calls)
	}
	return r, g
}

func lostStackRequest(t *testing.T) (*stagingRig, *landingGitHub) {
	t.Helper()
	r, g := pendingStack(t)
	if tag, err := r.p.Exec(t.Context(), `update merge_bot_merges set stack_request='' where repo=$1 and stack_request='request-1'`, stagingRepo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("control: clear the stack merge's request: %v, %d rows", err, tag.RowsAffected())
	}
	mergebot.RestartForTest(r.b)
	return r, g
}

func stepUntilDrained(t *testing.T, r *stagingRig, drainID string) {
	t.Helper()
	for range 8 {
		if drainedBy(t, r, drainID) {
			return
		}
		r.step(t)
	}
	if !drainedBy(t, r, drainID) {
		t.Fatalf("the drain %s wrote no drained row in 8 steps: drained ids %v, unsettled merges %d, logs %s", drainID, drainedIDs(t, r), unsettledMerges(t, r), r.logs.String())
	}
}

func drainedBy(t *testing.T, r *stagingRig, drainID string) bool {
	t.Helper()
	drained, err := r.s.Drained(t.Context(), stagingRepo, drainID)
	if err != nil {
		t.Fatal(err)
	}
	return drained
}

func drainedIDs(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select drain_id from merge_bot_merges where repo=$1 and action='drained' order by id`, stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func unsettledMerges(t *testing.T, r *stagingRig) int {
	t.Helper()
	merges, err := r.s.UnsettledMerges(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	return len(merges)
}

func failurePosts(g *landingGitHub, heads ...string) []string {
	var failed []string
	for _, post := range g.posts() {
		for _, head := range heads {
			if strings.HasSuffix(post, " "+head+" failure") {
				failed = append(failed, post)
			}
		}
	}
	return failed
}

func requestStatus(g *landingGitHub, id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if request, found := g.requests[id]; found {
		return request.status
	}
	return ""
}

type landingLostStackAfterLowerMerge struct {
	*landingGitHub
	commit string
}

func (g *landingLostStackAfterLowerMerge) MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error) {
	id, err := g.landingGitHub.MergeStack(ctx, repo, top, head, message, workflows)
	if err != nil {
		return id, err
	}
	g.commit = g.apply(2)
	return "", errors.New("GitHub accepted the stack request and lost its reply")
}
