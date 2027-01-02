//go:build testhooks

package mergebot_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestStagingBuildChangedMayRestartAtTheSameContents(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.builder.changed = true
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingBuildChanged {
		t.Fatal(r.first(t))
	}
	r.builder.changed = false
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("build change permanently suppressed the ready group: %+v", all)
	}
}
func TestStagingSingletonDraftThenReadyMayRestartAtTheSameHeadAndBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:1]
	r.recordGroup(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = nil
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutDraft}}
	r.recordGroup(t)
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatal(r.first(t))
	}
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}}
	r.group.LeftOut = nil
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("ready-again head was suppressed by not_ready: %+v", all)
	}
}
func TestStagingDedupLooksPastNonAuthoritativeEndings(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.step(t)
	other := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: []mergebot.Member{{Number: 9, Head: "head-9"}}}
	if ok, err := r.s.StartStaging(t.Context(), other, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, other.ID, 0, 0, mergebot.StagingNotReady, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 2 {
		t.Fatalf("a later not_ready row hid the previous tested contents: %+v", all)
	}
}

func TestStagingCancelCooldownDoesNotResetWithAnotherGroupOrBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for range 3 {
		r.step(t)
	}
	if s := r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 {
		t.Fatal(s)
	}
	for range 4 {
		r.step(t)
	}
	if len(r.all(t)) != 1 {
		t.Fatal("the same group started another cancellation sequence at the same base")
	}
	original := r.group.Members
	r.group.Members = []mergebot.Member{{Number: 9, Head: "head-9"}}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("cancelled group blocked different ready work: %+v", all)
	}
	r.group.Members = original
	r.recordGroup(t)
	r.step(t)
	if len(r.all(t)) != 2 {
		t.Fatal("another group reset the held group's cancellation bound")
	}
	r.group.BaseSHA = "new-main"
	r.recordGroup(t)
	r.step(t)
	if stagingCount(t, r) != 2 {
		t.Fatal("a main move bypassed the cancellation cooldown")
	}
	ageStagingEndings(t, r, 31*time.Minute)
	r.step(t)
	if stagingCount(t, r) != 3 || stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("expired cancellation cooldown did not permit ready work")
	}
}
func TestStagingConsecutiveCancelledGroupsUseCooldownWithoutNewHeads(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun([]mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}})
	for n, delay := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour} {
		for range 3 {
			r.step(t)
		}
		if stagingForTimeout(t, r).Verdict != mergebot.StagingCancelledThrice {
			t.Fatal("cancel control did not end")
		}
		ageStagingEndings(t, r, delay-time.Minute)
		r.step(t)
		if stagingCount(t, r) != n+1 {
			t.Fatal("consecutive cancel cooldown did not double")
		}
		ageStagingEndings(t, r, 2*time.Minute)
		r.step(t)
		if stagingCount(t, r) != n+2 {
			t.Fatal("consecutive cancel cooldown did not expire")
		}
	}
	r.g.everyRun(greenStagingJobs())
	r.step(t)
	if stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("healthy work remained held after repeated cancels")
	}
}
func TestStagingMultiUnitCancelHoldsItsMembersInsideALargerCandidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		added []mergebot.Member
		alone []int
	}{
		{"other_units_stage_without_them", []mergebot.Member{{Number: 3, Head: "head-3"}}, []int{3}},
		{"a_layer_on_a_waiting_member_waits_too", []mergebot.Member{{Number: 3, Head: "head-3", Lower: 2}, {Number: 4, Head: "head-4"}}, []int{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:2]
			r.recordGroup(t)
			for _, run := range []int64{100, 200, 300} {
				r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
			}
			for range 3 {
				r.step(t)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Members) != 2 {
				t.Fatalf("control: the two-unit group did not end after its third cancel: %+v", s)
			}
			r.group.Members = append(r.group.Members, tc.added...)
			r.recordGroup(t)
			ageStagingEndings(t, r, 29*time.Minute)
			r.step(t)
			if all := r.all(t); len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), tc.alone) || all[1].Verdict != mergebot.StagingPassed {
				t.Fatalf("29 minutes after the third cancel the larger group staged %+v; want %v alone while #1 and #2 wait", all, tc.alone)
			}
			ageStagingEndings(t, r, 2*time.Minute)
			r.step(t)
			if all := r.all(t); len(all) != 3 || !slices.Contains(stagedNumbers(all[2]), 1) || !slices.Contains(stagedNumbers(all[2]), 2) || all[2].Verdict != mergebot.StagingPassed {
				t.Fatalf("31 minutes after the third cancel #1 and #2 did not stage again: %+v", all)
			}
		})
	}
}
func TestStagingALayerThatWaitsLongerThanItsLowerLayerGivesItsOwnDeadline(t *testing.T) {
	t.Parallel()
	soon, later := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	lower, upper := mergebot.Member{Number: 2, Head: "head-2"}, mergebot.Member{Number: 3, Head: "head-3", Lower: 2}
	group := mergebot.Group{Repo: stagingRepo, BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, lower, upper}}
	holds := []mergebot.StagingMemberHold{
		{Members: []mergebot.Member{lower}, Cooldown: mergebot.StagingCooldown{Until: soon, Active: true}, OneMember: true},
		{Members: []mergebot.Member{upper}, Cooldown: mergebot.StagingCooldown{Until: later, Active: true}, OneMember: true},
	}
	selected := mergebot.SelectStagingCandidates(group.Members, group, nil, holds)
	causes := map[int]string{}
	for _, d := range selected.Drops {
		causes[d.Member.Number] = d.Cause
	}
	want := map[int]string{2: "held: cooling down until " + soon.Format(time.RFC3339), 3: "held: cooling down until " + later.Format(time.RFC3339)}
	if !slices.Equal(stagingNumbers(selected.Members), []int{1}) || !maps.Equal(causes, want) {
		t.Fatalf("selection kept %v and dropped %v; want #1 alone, and each waiting layer with its own deadline %v", stagingNumbers(selected.Members), causes, want)
	}
}
func TestStagingALayerOnALowerLayerThatWaitsLongerGivesTheLaterDeadline(t *testing.T) {
	t.Parallel()
	soon, later := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	lower, upper := mergebot.Member{Number: 2, Head: "head-2"}, mergebot.Member{Number: 3, Head: "head-3", Lower: 2}
	group := mergebot.Group{Repo: stagingRepo, BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, lower, upper}}
	holds := []mergebot.StagingMemberHold{
		{Members: []mergebot.Member{lower}, Cooldown: mergebot.StagingCooldown{Until: later, Active: true}, OneMember: true},
		{Members: []mergebot.Member{upper}, Cooldown: mergebot.StagingCooldown{Until: soon, Active: true}, OneMember: true},
	}
	selected := mergebot.SelectStagingCandidates(group.Members, group, nil, holds)
	causes := map[int]string{}
	for _, d := range selected.Drops {
		causes[d.Member.Number] = d.Cause
	}
	held := "held: cooling down until " + later.Format(time.RFC3339)
	if want := map[int]string{2: held, 3: held}; !slices.Equal(stagingNumbers(selected.Members), []int{1}) || !maps.Equal(causes, want) {
		t.Fatalf("selection kept %v and dropped %v; want #1 alone, and #3 with its lower layer's later deadline %v", stagingNumbers(selected.Members), causes, want)
	}
}

// A green land staging in flight across a restart concludes and lands on the window's views of
// its members that the process before the restart stored: the new process serves each stored view
// as stored, so each member's checks are read at its head, the staging passes with every member
// ready, and, with each check the rules require passed at the staging commit, the landing merges
// each member at its tested head. Mutant: a stored view the new process does not serve until a
// later pass takes it again (a view with no projection read unread): every member's checks read
// unread, the staging ends not_ready and nothing lands.
func TestAGreenStagingInFlightAcrossARestartLandsOnTheStoredWindowViews(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 {
		t.Fatalf("the staging before the restart = %+v, want one in flight", st)
	}

	ctx := t.Context()
	cieventstest.ServeForTest(t, r.p)
	for _, m := range r.group.Members {
		if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{Repo: stagingRepo, Number: m.Number, HeadSHA: m.Head,
			HeadRef: fmt.Sprintf("branch-%d", m.Number), BaseRef: botBranch, State: "open"}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(ctx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
			values ($1, $2, 'alice', $4, 'APPROVED', $3, now(), true)`, stagingRepo, m.Number, m.Head, int64(m.Number)); err != nil {
			t.Fatalf("store alice's approval of #%d at %s: %v", m.Number, m.Head, err)
		}
		payload, err := json.Marshal(map[string]any{"kind": "pr", "action": "synchronize", "repo": stagingRepo, "number": fmt.Sprint(m.Number),
			"head_sha": m.Head, "base_ref": botBranch, "draft": "false"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := delivery.RecordWindowEnvelope(ctx, r.p, []string{stagingRepo}, string(payload)); err != nil {
			t.Fatalf("record %s: %v", payload, err)
		}
		view := cievents.WindowChecks{Passed: map[string]string{}, Failed: map[string]string{}, Running: map[string]string{}, NotPassed: map[string]string{},
			Statuses: []cievents.WindowStatus{}, Generation: 1, Source: cievents.WindowSourceLane}
		for index, name := range []string{mergebot.CIOKCheck, "legion-verdict", "pr-title", "private-names"} {
			run := cievents.RunRef{ID: int64(m.Number*10 + index), Name: name, Status: "completed", Conclusion: "success"}
			view.Passed[name] = "success"
			view.Runs = append(view.Runs, run)
			run.AppID = actionsApp
			view.AppRuns = append(view.AppRuns, run)
		}
		stored, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(ctx, `
			insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
			select $1, $2, $3, jsonb_set($4::jsonb, '{evidence}', to_jsonb(stamp)), '{}'
			from ci_window_evidence_stamp($1, $3) stamp`, stagingRepo, m.Number, m.Head, stored); err != nil {
			t.Fatalf("store the window's view of #%d at %s: %v", m.Number, m.Head, err)
		}
	}

	before := r.b
	r.b = &mergebot.Bot{Modes: before.Modes, GroupSizes: before.GroupSizes, Stacks: before.Stacks, Store: before.Store, GitHub: before.GitHub,
		Stagings: before.Stagings, StagingGitHub: before.StagingGitHub, Results: before.Results, OwnCI: before.OwnCI, GroupTargets: before.GroupTargets,
		Log: before.Log, Now: before.Now, Builder: before.Builder, Tokens: before.Tokens, Teller: before.Teller, Writes: before.Writes,
		WindowLease: before.WindowLease, TimeoutClock: before.TimeoutClock, Intervals: before.Intervals, BuildTester: before.BuildTester,
		NewStagingTester: before.NewStagingTester, Rules: before.Rules}
	read, err := delivery.ReadWindow(ctx, r.p, stagingRepo)
	if err != nil {
		t.Fatalf("ReadWindow after the restart: %v", err)
	}
	for index := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[index]
		at := slices.IndexFunc(read.PullRequests, func(p delivery.WindowPullRequest) bool { return p.Head.Number == pr.Number })
		if at < 0 || read.PullRequests[at].Facts == nil {
			t.Fatalf("ReadWindow after the restart answered no facts of #%d: %+v", pr.Number, read.PullRequests)
		}
		f := read.PullRequests[at].Facts
		pr.ChecksHead, pr.Unread, pr.CheckRuns = f.ChecksHead, f.Unread, f.CheckRuns
		pr.FailedChecks, pr.PassedChecks, pr.RunningChecks, pr.SuccessfulChecks = f.FailedChecks, f.PassedChecks, f.RunningChecks, f.SuccessfulChecks
	}

	runs, statuses := passedStagingCommit()
	g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
	g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	st := r.first(t)
	if st.Verdict != mergebot.StagingPassed || len(departures(t, r, st.ID)) != 0 {
		t.Fatalf("the staging concluded after the restart = %+v, departures %+v; want passed with every member; facts %+v; %s",
			st, departures(t, r, st.ID), r.readiness.Snapshot.PullRequests, r.logs.String())
	}
	r.landSteps(t, g, 4)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("merges after the restart = %v, landed %t, failure %q; want %v; %s", got, landed(t, r), landingFailure(t, r), want, r.logs.String())
	}
}
