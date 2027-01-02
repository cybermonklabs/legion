package mergebot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type readWriteStagingStore struct {
	*stallStore
	lossAttempts int
}

func (s *readWriteStagingStore) ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *UnendedBuild) (bool, error) {
	s.lossAttempts++
	return s.stallStore.ObserveUnendedTest(ctx, repo, id, n, run, work, reason, build)
}

// TestStartedBuildLimitDistinguishesReadAndWriteFailures: at the limit of a started test, a pass
// whose reads of the manager fail loses the test and runs the push again, and a pass whose write of
// a Job's loss fails keeps the push waiting with the write's error. A Job past its deadline and its
// end grace is lost at the first pass even where each delete of it fails, before the started test's
// limit: the loss stands, no stalled end takes its place, and the push runs again once the end grace
// after the loss has passed.
func TestStartedBuildLimitDistinguishesReadAndWriteFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		managerFails bool
		deletesFail  bool
	}{
		{name: "journal_write_fails"},
		{name: "manager_read_fails", managerFails: true},
		{name: "each_delete_fails_past_the_deadline", deletesFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := &readWriteStagingStore{stallStore: r.sentStall()}
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			if len(r.jr.kinds(BuildJobAdmitted)) != 1 {
				t.Fatal("the rig did not record the plan's admission")
			}
			if tc.deletesFail {
				deleteErr := errors.New("the manager refused the delete")
				FailBuildManagerDeletesForTest(t, r.tester, deleteErr)
				r.now = r.push.SentAt.Add(r.tester.Settings.Deadline + r.tester.Settings.EndGrace + time.Minute)
				bot := r.replica(store.stallStore, r.otherProcess(nil))
				bot.Stagings = store
				if limit, ok := bot.testLimit(r.s); !ok || !r.now.Before(limit) {
					t.Fatalf("the started test's limit is %v (%t), want one after %v", limit, ok, r.now)
				}
				_, err := bot.advanceStaging(t.Context(), r.s, r.now, &causeCache{})
				if len(r.jr.kinds(BuildJobLost)) != 1 || len(store.pushes) != 0 || len(store.stalled) != 0 || store.lossAttempts != 0 {
					t.Fatalf("the first pass past the deadline returned %v, journaled %d losses, intended %+v, stalled %+v and tried %d test losses; want the Job's loss alone",
						err, len(r.jr.kinds(BuildJobLost)), store.pushes, store.stalled, store.lossAttempts)
				}
				r.now = r.now.Add(r.tester.Settings.EndGrace)
				moved, err := bot.advanceStaging(t.Context(), r.s, r.now, &causeCache{})
				if err != nil || !moved || len(store.pushes) != 1 || store.pushes[0].Reason != PushRunsAgain || len(store.stalled) != 0 {
					t.Fatalf("the pass after the end grace moved %v, returned %v, intended %+v and stalled %+v; want the push to run again",
						moved, err, store.pushes, store.stalled)
				}
				if deletes := len(r.mgr.deletes); deletes < 2 {
					t.Fatalf("the manager answered %d deletes, want the failed delete of each cleanup pass", deletes)
				}
				return
			}
			r.now = r.push.SentAt.Add(10 * time.Hour)
			writeErr := errors.New("the journal rejected the Job's loss record")
			failedWrites := 0
			tester := r.otherProcess(func(tester *BuildTester) {
				if tc.managerFails {
					tester.Manager = unansweringManager{r.mgr}
					return
				}
				r.mgr.remove(r.jobName(plan))
				r.jr.refuseAppend = func(e BuildEvent) error {
					if e.Kind == BuildJobLost {
						failedWrites++
						return writeErr
					}
					return nil
				}
			})
			bot := r.replica(store.stallStore, tester)
			bot.Stagings = store
			moved, err := bot.advanceStaging(t.Context(), r.s, r.now, &causeCache{})
			if tc.managerFails {
				if err != nil || !moved || store.lossAttempts != 1 || len(store.pushes) != 1 || store.pushes[0].Reason != PushRunsAgain {
					t.Fatalf("failed read moved %v, returned %v, tried %d losses and intended %+v; want one loss and retry",
						moved, err, store.lossAttempts, store.pushes)
				}
				return
			}
			if failedWrites != 1 || !errors.Is(err, writeErr) || moved || store.lossAttempts != 0 || len(store.pushes) != 0 || len(store.stalled) != 0 {
				t.Fatalf("failed write moved %v, returned %v, failed %d writes, tried %d losses, intended %+v and stalled %+v; want the write error and the same push waiting",
					moved, err, failedWrites, store.lossAttempts, store.pushes, store.stalled)
			}
		})
	}
}

func TestBuildStepRereadsThePushAfterAnotherReplicaRecordsItsResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		refusal    error
		wantMoved  bool
		wantFailed bool
	}{
		{name: "another_replica_recorded_a_result", refusal: errors.Join(ErrBuildResultExists), wantMoved: true},
		{name: "journal_write_fails", refusal: errors.New("the journal could not record the result"), wantFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			r.read()
			r.mgr.remove(r.jobName(r.jobsOf(BuildRolePlan)[0]))
			resultWrites := 0
			r.jr.refuseAppend = func(e BuildEvent) error {
				if e.Kind == BuildResult {
					resultWrites++
					return tc.refusal
				}
				return nil
			}
			bot := r.replica(store, r.otherProcess(nil))
			moved, err := bot.advanceStaging(t.Context(), r.s, r.now, &causeCache{})
			failed, _ := bot.buildPassFailed.Load(r.s.Repo)
			if resultWrites != 1 || moved != tc.wantMoved || (failed == true) != tc.wantFailed {
				t.Fatalf("the pass attempted %d result writes, moved %v and marked failure %v; want one write, moved %v and failure %v (error %v)",
					resultWrites, moved, failed, tc.wantMoved, tc.wantFailed, err)
			}
			if tc.wantFailed && !errors.Is(err, tc.refusal) || !tc.wantFailed && err != nil {
				t.Fatalf("the pass returned %v for journal refusal %v, failed pass expected %v", err, tc.refusal, tc.wantFailed)
			}
			if len(store.ended) != 0 || len(store.pushes) != 0 {
				t.Fatalf("the pass ended the staging %v or intended a retry %+v from a result it did not record", store.ended, store.pushes)
			}
		})
	}
}
