package mergebot_test

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type stagingStop struct {
	mu  sync.Mutex
	at  string
	hit bool
}

func (s *stagingStop) check(at string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at == at && !s.hit {
		s.hit = true
		return errStagingStop
	}
	return nil
}

type stoppingStagingStore struct {
	mergebot.StagingStore
	stop *stagingStop
}

func (s *stoppingStagingStore) StartStaging(ctx context.Context, st mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
	ok, err := s.StagingStore.StartStaging(ctx, st, drops)
	if err == nil && ok {
		err = s.stop.check("after_start")
	}
	return ok, err
}
func (s *stoppingStagingStore) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	if err := s.stop.check("after_build_answer"); err != nil {
		return false, err
	}
	ok, err := s.StagingStore.RecordStagingBuild(ctx, repo, id, sha, tree, commits)
	if err == nil && ok {
		err = s.stop.check("after_record_build")
	}
	return ok, err
}
func (s *stoppingStagingStore) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, run int64, push mergebot.StagingPush) (bool, error) {
	ok, err := s.StagingStore.IntendPush(ctx, repo, id, after, run, push)
	if err == nil && ok {
		err = s.stop.check(fmt.Sprintf("after_intent_%d", push.N))
	}
	return ok, err
}
func (s *stoppingStagingStore) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	if err := s.stop.check("after_send"); err != nil {
		return false, err
	}
	ok, err := s.StagingStore.MarkPushSent(ctx, repo, id, n)
	if err == nil && ok {
		err = s.stop.check("after_mark_sent")
	}
	return ok, err
}
func (s *stoppingStagingStore) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	counts, ok, err := s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works)
	if err == nil && ok {
		err = s.stop.check("after_observe_cancels")
	}
	return counts, ok, err
}
func (s *stoppingStagingStore) EndStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int, mode string) (bool, error) {
	if err := s.stop.check("after_verdict"); err != nil {
		return false, err
	}
	ok, err := s.StagingStore.EndStaging(ctx, repo, id, n, run, verdict, left, halves, mode)
	if err == nil && ok {
		err = s.stop.check("after_end")
	}
	return ok, err
}

type stoppingStagingBuilder struct {
	mergebot.StagingBuilder
	stop *stagingStop
}

func (b stoppingStagingBuilder) DeleteStagingRefs(ctx context.Context, req conflicts.DeleteRefsRequest) error {
	if err := b.StagingBuilder.DeleteStagingRefs(ctx, req); err != nil {
		return err
	}
	return b.stop.check("after_ref_delete")
}

type stagingResumeSnapshot struct {
	SHA            string
	Pushes         []string
	Cancels        map[string]int
	Verdict        mergebot.StagingVerdict
	Left, Comments int
	RefsDeleted    bool
}

func stagingResumeRun(t *testing.T, boundary string) stagingResumeSnapshot {
	t.Helper()
	r := newStagingRig(t)
	r.g.noRuns = true
	gate := &stagingStop{at: boundary}
	wrapped := &stoppingStagingStore{StagingStore: r.s, stop: gate}
	builder := stoppingStagingBuilder{StagingBuilder: r.builder, stop: gate}
	fresh := func() *mergebot.Bot {
		return &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: wrapped, StagingConfig: legionStagingConfig, StagingGitHub: r.g, Builder: builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
	}
	mergebot.StagingStepForTest(t.Context(), fresh(), stagingRepo)
	r.group.Members = nil
	r.recordGroup(t)
	for range 16 {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where sent_at is not null`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '7 hours' where ended_at is not null`); err != nil {
			t.Fatal(err)
		}
		mergebot.StagingStepForTest(t.Context(), fresh(), stagingRepo)
	}
	if boundary != "" && !gate.hit {
		t.Fatalf("stop boundary %s was not exercised", boundary)
	}
	s := r.first(t)
	out := stagingResumeSnapshot{SHA: s.SHA, Cancels: s.Cancels, Verdict: s.Verdict, RefsDeleted: !s.RefsDeletedAt.IsZero()}
	for _, push := range s.Pushes {
		if push.Ref != fmt.Sprintf("automation/merge-bot/%s/%d", s.ID, push.N) || push.SentAt.IsZero() {
			t.Fatalf("wrong or unsent ref %+v", push)
		}
		out.Pushes = append(out.Pushes, fmt.Sprintf("%d/%s/%d", push.N, push.Reason, push.Run))
	}
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left`).Scan(&out.Left); err != nil {
		t.Fatal(err)
	}
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells`).Scan(&out.Comments); err != nil {
		t.Fatal(err)
	}
	if out.SHA != "sha" || out.Verdict != mergebot.StagingCancelledThrice || out.Left != 4 || out.Comments != 4 || !out.RefsDeleted || out.Cancels["start"] != 3 {
		t.Fatalf("resume incomplete: %+v; %s", out, r.logs.String())
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	for _, sent := range r.builder.sent {
		if sent.ExpectSHA != "sha" {
			t.Fatalf("pushed another SHA %+v", sent)
		}
	}
	return out
}
func TestMergeBotStagingResumesAfterAStopAt(t *testing.T) {
	t.Parallel()
	reference := stagingResumeRun(t, "")
	for _, boundary := range []string{"after_start", "after_build_answer", "after_record_build", "after_intent_1", "after_send", "after_mark_sent", "after_observe_cancels", "after_intent_2", "after_verdict", "after_end", "after_ref_delete"} {
		t.Run(boundary, func(t *testing.T) {
			got := stagingResumeRun(t, boundary)
			if !reflect.DeepEqual(got, reference) {
				t.Fatalf("resumed rows differ\ngot  %+v\nwant %+v", got, reference)
			}
		})
	}
}

func TestMergeBotStagingTwoOverlappingPodsStartOneGroup(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			b := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingConfig: legionStagingConfig, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller}
			mergebot.StagingStepForTest(t.Context(), b, stagingRepo)
		})
	}
	wg.Wait()
	if all := r.all(t); len(all) != 1 || len(all[0].Pushes) != 1 {
		t.Fatalf("overlapping starts = %+v", all)
	}
}

func TestMergeBotStagingHalfKeepsOnlyCurrentReadyHeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head string
		reason     mergebot.LeftOutReason
		readErr    bool
		want       bool
	}{{"same_head", "head-2", mergebot.LeftOutBeyondSize, false, true}, {"moved_head", "new-head", mergebot.LeftOutBeyondSize, false, false}, {"not_ready", "head-2", mergebot.LeftOutNotApproved, false, false}, {"unreadable", "head-2", mergebot.LeftOutBeyondSize, true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			split := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: "older", Members: r.group.Members}
			if ok, err := r.s.StartStaging(t.Context(), split, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if ok, err := r.s.EndStaging(t.Context(), stagingRepo, split.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{1, 2}, {3, 4}}, mergebot.ModeLand); err != nil || !ok {
				t.Fatal(ok, err)
			}
			r.group.Members = []mergebot.Member{r.group.Members[0]}
			r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Reason: tc.reason}}
			r.recordGroup(t)
			r.g.pull[2] = mergebot.PullRequestState{Head: tc.head}
			if tc.readErr {
				r.g.pullErr = errStagingStop
			}
			r.g.noRuns = true
			r.step(t)
			all := r.all(t)
			if len(all) != 2 {
				t.Fatalf("half not staged %+v; %s", all, r.logs.String())
			}
			found := false
			for _, m := range all[1].Members {
				if m.Number == 2 {
					found = true
				}
			}
			if found != tc.want {
				t.Fatalf("half members %+v; want member 2 = %v", all[1].Members, tc.want)
			}
		})
	}
}

func TestMergeBotStagingTwoOverlappingPodsEndOnce(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	entered, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	r.g.onJobs = func(run int64) {
		held := false
		first.Do(func() { held = true; close(entered) })
		if held {
			<-release
		}
	}
	newPod := func() *mergebot.Bot {
		b := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingConfig: legionStagingConfig, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller}
		mergebot.StagingEvaluationForTest(b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
		return b
	}
	finished := make(chan struct{})
	go func() { defer close(finished); mergebot.StagingStepForTest(t.Context(), newPod(), stagingRepo) }()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("pod A never reached RunJobs")
	}
	mergebot.StagingStepForTest(t.Context(), newPod(), stagingRepo)
	close(release)
	select {
	case <-finished:
	case <-t.Context().Done():
		t.Fatal("pod A did not resume")
	}
	all := r.all(t)
	if len(all) != 1 || all[0].Verdict != mergebot.StagingLeaves {
		t.Fatalf("overlapping end = %+v", all)
	}
	var left, tells int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells`).Scan(&tells); err != nil {
		t.Fatal(err)
	}
	if left != 1 || tells != 1 {
		t.Fatalf("duplicate departures or comments: %d %d", left, tells)
	}
}

func seedStagingSplit(t *testing.T, r *stagingRig, halves [][]int) mergebot.Staging {
	t.Helper()
	s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: "old-base", Members: r.group.Members}
	if ok, err := r.s.StartStaging(t.Context(), s, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := r.s.EndStaging(t.Context(), s.Repo, s.ID, 0, 0, mergebot.StagingSplits, nil, halves, mergebot.ModeLand); !ok || err != nil {
		t.Fatal(ok, err)
	}
	return s
}

func TestMergeBotStagingPassesOverAPermanentlyEmptyHalf(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
	r.group.Members = r.group.Members[2:]
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || all[1].HalfOf != split.ID || !reflect.DeepEqual([]int{all[1].Members[0].Number, all[1].Members[1].Number}, []int{3, 4}) {
		t.Fatalf("empty half starved the next half: %+v; %s", all, r.logs.String())
	}
}

func TestMergeBotStagingAFailedHalfReadFallsBackWithoutConsumingTheHalf(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	split := seedStagingSplit(t, r, [][]int{{2}, {3, 4}})
	r.group.Members = r.group.Members[:1]
	r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.pullErr = errStagingStop
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || all[1].HalfOf != uuid.Nil || len(all[1].Members) != 1 || all[1].Members[0].Number != 1 {
		t.Fatalf("failed half read did not stage the latest group: %+v; %s", all, r.logs.String())
	}
	r.g.pullErr = nil
	r.g.pull[2] = mergebot.PullRequestState{Head: "head-2"}
	r.step(t)
	all = r.all(t)
	if len(all) != 3 || all[2].HalfOf != split.ID || len(all[2].Members) != 1 || all[2].Members[0].Number != 2 {
		t.Fatalf("failed read consumed the pending half: %+v; %s", all, r.logs.String())
	}
}
