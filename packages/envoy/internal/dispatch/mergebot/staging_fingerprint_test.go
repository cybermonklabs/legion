package mergebot_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestStagingStartRejectsAnAdmissionSupersededDuringSelection(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	var changed bool
	r.tokens.onAccess = func() {
		if changed {
			return
		}
		changed = true
		if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='new-peer-gap', completed='' where repo=$1`, stagingRepo); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `insert into merge_window_decisions (repo,number,head,verdict,peer_read_until)
			values ($1,1,'head-1','unread',now()+interval '15 minutes')`, stagingRepo); err != nil {
			t.Fatal(err)
		}
	}
	r.step(t)
	if !changed {
		t.Fatal("control did not supersede the selected window input during the credential read")
	}
	if got := r.all(t); len(got) != 0 {
		t.Fatalf("a stale Free group started after the peer-gap judgement: %+v", got)
	}
}

func TestStagingNewerJudgementAtTheSameInputKeepsItsVerdict(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	newer := r.group
	if err := r.p.QueryRow(t.Context(), `select nextval('merge_window_judgements'),clock_timestamp()`).Scan(&newer.Judgement, &newer.PassAt); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.RecordGroup(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	if latest, err := r.s.LatestJudgement(t.Context(), stagingRepo); err != nil || latest != newer.Judgement {
		t.Fatalf("control did not accept the newer ordering marker: %d %d %v", latest, newer.Judgement, err)
	}
	r.g.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 {
		t.Fatalf("a numeric ordering marker discarded unchanged ready facts: %+v", st)
	}
}

func TestStagingWaitsForItsChangedInputThenUsesTheNewFacts(t *testing.T) {
	t.Parallel()
	for _, ready := range []bool{true, false} {
		name := "ready"
		if !ready {
			name = "failed_fact"
		}
		t.Run(name, func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='new-window-input',completed='' where repo=$1`, stagingRepo); err != nil {
				t.Fatal(err)
			}
			r.g.jobs[100] = greenStagingJobs()
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || len(st.Pushes) != 1 || len(st.Cancels) != 0 {
				t.Fatalf("stale local input transitioned the concluded run: %+v", st)
			}
			r.readiness.Evaluation.InputFingerprint = "new-window-input"
			want := mergebot.StagingPassed
			if !ready {
				r.readiness.Snapshot.PullRequests[0].SuccessfulChecks = nil
				want = mergebot.StagingNotReady
			}
			r.step(t)
			if st := r.first(t); st.Verdict != want || len(st.Pushes) != 1 {
				t.Fatalf("new input did not decide from its own facts: %+v, want %s", st, want)
			}
		})
	}
}

func TestReplicaCatchesUpItsStagingAfterAnotherReplicaJudgesChangedInput(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeStage)
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
	w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
	owner := w.h.Evaluator
	load := owner.Load
	failed := false
	owner.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		snapshot, err := load(ctx, repo, now)
		if failed {
			for i := range snapshot.PullRequests {
				if snapshot.PullRequests[i].Number == 1 {
					snapshot.PullRequests[i].SuccessfulChecks = nil
					snapshot.PullRequests[i].PassedChecks = nil
					snapshot.PullRequests[i].FailedChecks = []string{mergebot.CIOKCheck}
				}
			}
		}
		return snapshot, err
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	staged, _, active, err := w.store.InFlightStaging(t.Context(), mergewindowtest.Repo)
	if err != nil || !active || len(staged.Pushes) != 1 {
		t.Fatalf("control did not start the ready staging: %+v %t %v", staged, active, err)
	}
	peerCalls := 0
	peer := &mergewindow.Evaluator{Pool: owner.Pool, Load: owner.Load, GitHub: owner.GitHub, Worker: owner.Worker, Repos: owner.Repos, QueueCaps: owner.QueueCaps, Clock: owner.Clock, Log: owner.Log, Build: owner.Build,
		WantsJudgement: owner.WantsJudgement, OnEvaluation: func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) { peerCalls++ }}
	w.h.Evaluator = peer
	w.h.Pass()
	failed = true
	w.h.Clock.Advance(time.Second)
	w.h.Pass()
	if peerCalls != 2 {
		t.Fatalf("peer did not judge its boot and changed input: %d", peerCalls)
	}
	reads.jobs[100] = greenStagingJobs()
	mergebot.StagingStepForTest(t.Context(), w.bot, mergewindowtest.Repo)
	if _, _, active, err := w.store.InFlightStaging(t.Context(), mergewindowtest.Repo); err != nil || !active {
		t.Fatalf("the old replica discarded the run before refreshing its input: %t %v", active, err)
	}
	w.h.Evaluator = owner
	w.h.Clock.Advance(time.Second)
	w.h.Pass()
	w.requireHooked(t, "owner refresh", 2)
	w.h.Pass()
	w.requireHooked(t, "unchanged owner input", 2)
	w.bot.Step(t.Context())
	mergebot.StagingStepForTest(t.Context(), w.bot, mergewindowtest.Repo)
	ended, found, err := w.store.Staging(t.Context(), mergewindowtest.Repo, staged.ID)
	if err != nil || !found || ended.ID != staged.ID || ended.Verdict != mergebot.StagingNotReady {
		t.Fatalf("refreshed facts did not end the original staging normally: %+v %t %v", ended, found, err)
	}
}
