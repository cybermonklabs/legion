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

func TestStartedBuildLimitDistinguishesReadAndWriteFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		managerFails bool
	}{
		{name: "journal_write_fails"},
		{name: "manager_read_fails", managerFails: true},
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
