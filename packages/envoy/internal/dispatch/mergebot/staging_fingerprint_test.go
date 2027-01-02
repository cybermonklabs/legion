package mergebot_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

// A finished run is not judged with an evaluation that admitted a member whom a later pass of the
// window no longer admits while the member's verdict stays free. The bot's replica judges after the
// run's end and admits #1; a reviewer then requests changes on #1, and the other replica's pass
// judges the repository again: #1 keeps its head, its free verdict and GitHub's conflict result in
// the window's decision journal, and loses its admission. The bot holds the admission that the
// window took away, so the run waits for an evaluation that decides as the journal does, and the
// 30-minute stall bounds the wait. Before, the journal held no admission and the bot passed the run.
// The control: a later pass that judges a new input and keeps #1's admission (another pull request
// opens) lets the run pass.
func TestStagingFinishedRunWaitsWhereALaterPassTookAMembersAdmission(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		changes bool
		want    mergebot.StagingVerdict
	}{
		{"control_another_pull_request_opens", false, mergebot.StagingPassed},
		{"a_reviewer_requests_changes_on_1", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			w := newBotWindow(t, mergebot.ModeStage)
			builder := &stagingBuilder{runs: &stagingPushRuns{}}
			reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
			w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
			w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
			owner := w.h.Evaluator
			w.h.Pass()
			w.bot.Step(ctx)
			staged, _, active, err := w.store.InFlightStaging(ctx, mergewindowtest.Repo)
			if err != nil || !active || len(staged.Pushes) != 1 {
				t.Fatalf("setup: the ready staging did not start: %+v %t %v", staged, active, err)
			}
			mergebot.StagingEvaluationForTest(w.bot, mergewindowtest.Repo, mergewindow.Snapshot{}, mergewindow.Evaluation{})
			reads.jobs[100] = greenStagingJobs()
			mergebot.StagingStepForTest(ctx, w.bot, mergewindowtest.Repo)
			finished, _, err := w.store.Staging(ctx, mergewindowtest.Repo, staged.ID)
			if err != nil || finished.Verdict != "" || len(finished.Pushes) != 1 || finished.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("setup: the finished run did not wait for a judgement: %+v %v", finished, err)
			}
			peer := replicaOf(t, owner)
			peer.OnPass, peer.OnEvaluation = nil, func(context.Context, string, mergewindow.Snapshot, mergewindow.Evaluation) {}
			w.h.Evaluator = peer
			w.h.Pass()
			var heldSnapshot mergewindow.Snapshot
			var held mergewindow.Evaluation
			owner.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				heldSnapshot, held = s, e
			}
			w.h.Evaluator = owner
			w.h.Clock.Advance(time.Second)
			w.h.Pass()
			if held.Judgement == 0 || held.InputReadAt.Before(finished.Pushes[0].CompletedAt) {
				t.Fatalf("setup: the bot's replica did not judge again after the run's end: read at %v, the run ended at %v", held.InputReadAt, finished.Pushes[0].CompletedAt)
			}
			if row.changes {
				w.h.RequestChanges(1, "alice", w.head)
			} else {
				w.h.Issue("ACME-2", "ACME", 3, "Z")
				w.h.Open(2, "ACME-2", w.h.Commit(w.h.Origin.SHA("main"), "q edits q", map[string]string{"q.txt": "q\n"}), "b2", "main")
			}
			w.h.Evaluator = peer
			w.h.Clock.Advance(time.Second)
			w.h.Pass()
			if input, err := w.store.StagingWindowInput(ctx, mergewindowtest.Repo); err != nil || input == held.InputFingerprint {
				t.Fatalf("setup: the other replica's later pass judged no new input: %q %v", input, err)
			}
			judged := mergewindow.JournalDecisions(heldSnapshot, held)[1]
			var head, verdict, mergeable string
			if err := w.h.Store.Pool.QueryRow(ctx, `select head, verdict, mergeable from merge_window_decisions where repo=$1 and number=1`,
				mergewindowtest.Repo).Scan(&head, &verdict, &mergeable); err != nil {
				t.Fatal(err)
			}
			if head != judged.Head || verdict != judged.Verdict || mergeable != judged.Mergeable || verdict != "free" {
				t.Fatalf("setup: the later pass journals #1 at %s %s %q; want the free verdict at %s %q that the bot's evaluation decided", head, verdict, mergeable, judged.Head, judged.Mergeable)
			}
			mergebot.StagingEvaluationForTest(w.bot, mergewindowtest.Repo, heldSnapshot, held)
			mergebot.StagingStepForTest(ctx, w.bot, mergewindowtest.Repo)
			got, _, err := w.store.Staging(ctx, mergewindowtest.Repo, staged.ID)
			if err != nil || got.Verdict != row.want {
				t.Fatalf("after the other replica's later pass the finished run is %q, want %q: %+v %v", got.Verdict, row.want, got, err)
			}
			if row.want != "" {
				return
			}
			if _, err := w.h.Store.Pool.Exec(ctx, `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes' where staging=$1`, staged.ID); err != nil {
				t.Fatal(err)
			}
			mergebot.StagingStepForTest(ctx, w.bot, mergewindowtest.Repo)
			if got, _, err := w.store.Staging(ctx, mergewindowtest.Repo, staged.ID); err != nil || got.Verdict != mergebot.StagingStalled {
				t.Fatalf("at 30 minutes the finished run that the lost admission holds is %q, want %q: %v", got.Verdict, mergebot.StagingStalled, err)
			}
		})
	}
}
