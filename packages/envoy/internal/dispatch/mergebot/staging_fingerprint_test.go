package mergebot_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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
				observedCheck(&r.readiness.Snapshot.PullRequests[0], mergebot.CIOKCheck).Conclusion = "FAILURE"
			}
			r.step(t)
			if st := r.first(t); st.Verdict != want || len(st.Pushes) != 1 || len(departures(t, r, st.ID)) != map[bool]int{true: 0, false: 1}[ready] {
				t.Fatalf("new input did not decide from its own facts: %+v, want %s with #1 gone unless it is ready", st, want)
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
					observedCheck(&snapshot.PullRequests[i], mergebot.CIOKCheck).Conclusion = "FAILURE"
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

// A replica whose bot holds a judgment of the window's input starts the group after another
// replica judged the same input again and left. The store starts a group only for a bot that holds
// the current judgment (TestMergeBotStartsAReusedGroupOnlyUnderTheCurrentJudgement), so the
// replica's window judges the unchanged input again once the recorded judgment is not the one it
// gave its bot; its bot then holds the current judgment and starts the staging. The replica judges
// it once: its next pass of the same input finds its own judgment recorded. The other replica's
// evaluator is the owner's configuration, each exported field of it (replicaOf), its reader of the
// rules among them, so the two judge the same input.
//
// Fails where a replica judges again only an input that changed: its bot then holds a judgment the
// store no longer answers to, and starts nothing for as long as the input stays the same.
func TestAReplicaStartsItsStagingAfterAnotherReplicaJudgedTheSameInputAndLeft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newBotWindow(t, mergebot.ModeStage)
	builder := &stagingBuilder{runs: &stagingPushRuns{}}
	reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
	// The bot records the group of its judgment and, with no builder yet, starts no staging.
	w.bot.Stagings, w.bot.StagingGitHub, w.bot.Tokens = w.store, reads, &stagingTokens{}
	owner := w.h.Evaluator
	w.h.Pass()
	w.bot.Step(ctx)
	w.requireHooked(t, "owner judgement", 1)
	held, err := w.store.LatestJudgement(ctx, mergewindowtest.Repo)
	if err != nil || held <= 0 {
		t.Fatalf("setup: the owner's bot recorded the judgement %d, %v", held, err)
	}
	if _, _, active, err := w.store.InFlightStaging(ctx, mergewindowtest.Repo); err != nil || active {
		t.Fatalf("setup: with no builder the owner's bot started a staging (%t, %v)", active, err)
	}
	// Another replica, new to the repository, judges the same input, records the same group under
	// its later judgment, and leaves.
	peerBot := &mergebot.Bot{Modes: w.bot.Modes, GroupSizes: w.bot.GroupSizes, Store: w.store, GitHub: w.gh, Now: w.h.Clock.Now,
		Results: w.bot.Results, Stagings: w.store, StagingGitHub: reads, Tokens: &stagingTokens{}}
	peer := replicaOf(t, owner)
	peer.WantsJudgement, peer.OnEvaluation, peer.OnPass = peerBot.WantsJudgement, peerBot.OnEvaluation, peerBot.OnPass
	w.h.Evaluator = peer
	w.h.Pass()
	peerBot.Step(ctx)
	current, err := w.store.LatestJudgement(ctx, mergewindowtest.Repo)
	if err != nil || current <= held {
		t.Fatalf("setup: after the peer's judgement the store's latest judgement is %d, %v; want one after the owner's %d", current, err, held)
	}
	if groups := w.groups(t); len(groups) != 1 || groups[0].Judgement != held {
		t.Fatalf("setup: the peer's judgement of the same input recorded the groups %+v; want the owner's one group, kept", groups)
	}
	w.h.Evaluator = owner
	w.bot.Builder = builder
	w.h.Clock.Advance(time.Second)
	w.h.Pass()
	w.bot.Step(ctx)
	mergebot.StagingStepForTest(ctx, w.bot, mergewindowtest.Repo)
	if _, _, active, err := w.store.InFlightStaging(ctx, mergewindowtest.Repo); err != nil || !active {
		t.Fatalf("after another replica judged the same input and left, the owner's bot started no staging (%t, %v): its window judged %d times",
			active, err, w.hooked.Load())
	}
	w.h.Clock.Advance(time.Second)
	w.h.Pass()
	w.requireHooked(t, "the owner's pass of an input it judged last", 2)
}

// replicaOf is the evaluator of another replica of owner's window: a new Evaluator that holds each
// exported field of owner, its configuration, and none of its state. The caller wires the hooks of
// the replica's own bot (OnEvaluation, OnPass, WantsJudgement). It fails the test where owner reads
// no rules, as a replica that judges under other rules judges another input.
func replicaOf(t *testing.T, owner *mergewindow.Evaluator) *mergewindow.Evaluator {
	t.Helper()
	if owner.Rules == nil {
		t.Fatal("setup: the owner's evaluator reads no rules of the default branch")
	}
	peer := &mergewindow.Evaluator{}
	from, to := reflect.ValueOf(owner).Elem(), reflect.ValueOf(peer).Elem()
	for i := range from.NumField() {
		if from.Type().Field(i).IsExported() {
			to.Field(i).Set(from.Field(i))
		}
	}
	if peer.Rules != owner.Rules {
		t.Fatal("setup: the replica's evaluator holds another reader of the rules than the owner's")
	}
	return peer
}

func TestACompletedStagingKeepsItsRunWhileConflictAnswersArePending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer conflicts.Verdict
		want   mergebot.StagingVerdict
	}{
		{"pending_then_clean", "", mergebot.StagingPassed},
		{"real_hold", conflicts.VerdictConflict, mergebot.StagingPassed},
		{"base_conflict", conflicts.VerdictChangeConflictsBase, mergebot.StagingPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:2]
			r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[:2]
			r.recordGroup(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			if len(started.Pushes) != 1 || started.Pushes[0].Run != 100 || !started.EndedAt.IsZero() {
				t.Fatalf("staging did not start one run: %+v", started)
			}

			s := &r.readiness.Snapshot
			for i := range s.PullRequests {
				s.PullRequests[i].Rank = mergewindow.DeliveryRank{Known: true}
				s.PullRequests[i].StackKnown = true
			}
			s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}}
			settle := func(verdict conflicts.Verdict) {
				answers := mergewindow.Answers{}
				for _, q := range mergewindow.Needed(*s) {
					v := conflicts.VerdictClean
					if q.Head == "head-1" {
						v = verdict
					}
					if v != "" {
						answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] =
							conflicts.Answer{Question: q, Method: conflicts.MethodVersion, Verdict: v}
					}
				}
				old := r.readiness.Evaluation
				r.readiness.Evaluation = mergewindow.Evaluate(*s, answers)
				r.readiness.Evaluation.InputFingerprint = old.InputFingerprint
				r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = old.Judgement, old.PassAt
			}
			settle(tc.answer)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			if tc.answer == "" {
				st := r.first(t)
				if st.Verdict != "" || !st.EndedAt.IsZero() || len(departures(t, r, st.ID)) != 0 || len(r.all(t)) != 1 {
					t.Fatalf("unanswered conflict ended or replaced the tested staging: %+v", st)
				}
				settle(conflicts.VerdictClean)
				r.step(t)
			}
			got := r.first(t)
			if got.ID != started.ID || got.Verdict != tc.want || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
				t.Fatalf("original staging = %+v, want verdict %s at original run 100", got, tc.want)
			}
			if left := departures(t, r, got.ID); tc.answer == "" && len(left) != 0 || tc.answer != "" && (len(left) != 1 || left[1].reason != mergebot.LeftNotReady) {
				t.Fatalf("departures %+v; want #1 alone gone not_ready on a known conflict, and none when clean", left)
			}
		})
	}
}
