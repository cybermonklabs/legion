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
func (s *stoppingStagingStore) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (map[string]int, bool, error) {
	if err := s.stop.check("before_observe_cancels"); err != nil {
		return nil, false, err
	}
	counts, ok, err := s.StagingStore.ObserveCancels(ctx, repo, id, n, run, works, named, reason)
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
		return &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: wrapped, StagingGitHub: r.g, Builder: builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log, Rules: r.b.Rules}
	}
	b := fresh()
	r.evaluate(t, b)
	mergebot.StagingStepForTest(t.Context(), b, stagingRepo)
	r.group.Members = nil
	r.recordGroup(t)
	for range 16 {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where sent_at is not null`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '7 hours' where ended_at is not null`); err != nil {
			t.Fatal(err)
		}
		b := fresh()
		r.evaluate(t, b)
		mergebot.StagingStepForTest(t.Context(), b, stagingRepo)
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
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where told_at is not null`).Scan(&out.Comments); err != nil {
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

// A recovery that stopped after it stored its lost work, and before its next push, is finished at
// the next step from that stored work, with no read of GitHub: here the run listing then omits the
// run, which a read would record as the work "start". A lost run's next push is an outside
// cancel's; failed tests that the judge sent to run again keep that reason.
func TestMergeBotStagingResumesARecoveryFromItsStoredWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason, work string
		seed               func(r *stagingRig)
	}{
		{"lost_run", mergebot.PushOutsideCancel, "workflow (startup_failure)", func(r *stagingRig) {
			r.d.ended = map[int64]string{100: "startup_failure"}
			r.g.jobs[100] = []mergebot.RunJob{}
		}},
		{"runs_again", mergebot.PushRunsAgain, "stopped sibling", func(r *stagingRig) {
			r.d.ended = map[int64]string{100: "failure"}
			r.g.jobs[100] = append(pushRedJobs(), mergebot.RunJob{Name: "stopped sibling", HeadSHA: "sha", Status: "completed", Conclusion: "cancelled"})
			file := []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[".github/workflows"],"packages":["","unrelated"],"targets":[{"label":"//unrelated:y_test","status":"FAILED","inputs":["unrelated/BUILD.bazel","unrelated/y.go"]}]}`)
			r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(file), Cancelled: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			tc.seed(r)
			stop := &stagingStop{at: "after_observe_cancels"}
			r.b.Stagings = &stoppingStagingStore{StagingStore: r.s, stop: stop}
			for range 3 {
				if r.step(t); stop.hit {
					break
				}
			}
			if s := r.first(t); !stop.hit || len(s.Pushes) != 1 || s.Cancels[tc.work] != 1 || len(s.Cancels) != 1 {
				t.Fatalf("the recovery did not stop after it stored its work: hit=%t %+v", stop.hit, s)
			}
			r.g.noRuns = true
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes'`); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if s := r.first(t); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != tc.reason || s.Cancels[tc.work] != 1 || len(s.Cancels) != 1 {
				t.Fatalf("the next step did not finish the stored recovery: %+v", s)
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
			b := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Rules: r.b.Rules}
			r.evaluate(t, b)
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
		b := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Rules: r.b.Rules}
		r.evaluate(t, b)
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
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where told_at is not null`).Scan(&tells); err != nil {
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
