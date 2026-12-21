package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Drain begins nothing: a window pass with eligible members records no group, and a recorded group
// starts no staging. The controls are print, which records the group, and land, which stages it.
func TestMergeBotDrainStartsNoGroupOrStaging(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]int{mergebot.ModePrint: 1, mergebot.ModeDrain: 0} {
		w := newBotWindow(t, mode)
		w.h.Pass()
		w.bot.Step(t.Context())
		if groups := w.groups(t); len(groups) != want {
			t.Errorf("%s recorded %d groups, want %d: %+v", mode, len(groups), want, groups)
		}
	}
	for mode, want := range map[string]int{mergebot.ModeLand: 1, mergebot.ModeDrain: 0} {
		r := newStagingRig(t)
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if got := len(r.all(t)); got != want {
			t.Errorf("%s started %d stagings from a recorded group, want %d", mode, got, want)
		}
	}
}

// A landing land finished stays landed through drain and off.
func TestMergeBotLandThenDrainThenOffLosesNoLanding(t *testing.T) {
	r, g := newLandingRig(t)
	r.landSteps(t, g, 4)
	if !landed(t, r) {
		t.Fatalf("control: land did not land the group: merges=%v staging=%+v", g.merges(), r.first(t))
	}
	finished := r.first(t)
	for _, mode := range []string{mergebot.ModeDrain, mergebot.ModeOff} {
		r.b.Modes[stagingRepo] = mode
		r.step(t)
		if after := r.first(t); after.EndedAt != finished.EndedAt || after.Verdict != mergebot.StagingPassed {
			t.Fatalf("%s changed a finished landing: %+v, was %+v", mode, after, finished)
		}
	}
}

// drainingStaging is a staging started under start whose run has not passed, in a repository the
// bot then drains.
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
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	return r, g, func() { delete(r.g.jobs, 100) }
}

// Drain merges nothing new (spec "The handover"): a staging that passes in drain ends with its
// passing verdict and lands nothing, recorded as ended in drain, whether it started under stage, under
// land, or under a mode no row recorded.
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

// Land stands only on a result of a staging it started and ended in land: one land started that
// passed in drain landed nothing, so back in land the same members at the same base stage again
// rather than wait for main or a member to move.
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

// Drain merges nothing and starts no staging (spec "The handover"). It reads a pending stack call
// until GitHub resolves it, posts failure on each head where a success of the bot's stands and did
// not merge, and writes the journal's drained row, which the cutover's rollback waits for, only in
// a step whose read of each such head shows no success standing.
func TestMergeBotDrainClearsEveryStandingSuccess(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 4
	r.landSteps(t, g, 2)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge-async #3 head-3"}) {
		t.Fatalf("setup merges = %v", got)
	}
	// A success of the bot's stands on a closed pull request though its journal row records the
	// failure posted: only a read of that head's check run shows it.
	g.mu.Lock()
	g.pulls[9] = &landingPull{head: "head-9", base: botBranch, closed: true}
	g.checks["head-9"] = "success"
	g.mu.Unlock()
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_merges(repo,staging,action,main_before,posted_at,layers)
		values ($1,$2,'failure_posted','base',now(),'[{"number":9,"head":"head-9","commit":""}]')`, stagingRepo, r.first(t).ID); err != nil {
		t.Fatal(err)
	}
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	drained := func() bool {
		t.Helper()
		var drained bool
		if err := r.p.QueryRow(t.Context(), `select exists (select 1 from merge_bot_merges where repo=$1 and action='drained' and staging is null and layers='[]')`,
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

// A drained row says the drain that wrote it read every head of the rows before it clear, and the
// bot posted no success since, so a later drain reads only the heads of rows written after the
// latest drained row. Here a success stands on head-8, whose row is older than the drained row,
// and on head-9, whose row is newer: drain reads head-9 alone, posts failure there, and writes its
// drained row once a read of head-9 shows it.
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
	if err := r.s.JournalDrained(t.Context(), stagingRepo); err != nil {
		t.Fatal(err)
	}
	failed(9, "head-9")
	r.b.Modes[stagingRepo] = mergebot.ModeDrain
	for range 4 {
		r.step(t)
		if drained, err := r.s.Drained(t.Context(), stagingRepo); err != nil {
			t.Fatal(err)
		} else if drained {
			break
		}
	}
	g.mu.Lock()
	reads := slices.Clone(g.checkReads)
	g.mu.Unlock()
	if drained, err := r.s.Drained(t.Context(), stagingRepo); err != nil || !drained || g.check("head-9") != "failure" || !slices.Contains(reads, "head-9 failure") {
		t.Fatalf("drain wrote no drained row (%v, %v), or left head-9 at %q, after the check reads %v; calls=%v", drained, err, g.check("head-9"), reads, g.calls)
	}
	if slices.ContainsFunc(reads, func(read string) bool { return strings.HasPrefix(read, "head-8 ") }) || g.check("head-8") != "success" {
		t.Fatalf("drain read head-8, whose row the latest drained row follows: reads %v, head-8 at %q", reads, g.check("head-8"))
	}
}
