package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

func (r *buildRig) settle() int {
	r.t.Helper()
	for range 3 {
		r.read()
	}
	return r.mgr.managerReads()
}

func (r *buildRig) readStill() BuildRead {
	r.t.Helper()
	read, err := r.tester.Read(context.Background(), r.s, r.push, r.now)
	if err != nil {
		r.t.Fatalf("read: %v", err)
	}
	return read
}

func (r *buildRig) loseConnection(w *fakeWatch, resource string) {
	r.t.Helper()
	before := w.streamState(resource).lists
	w.mu.Lock()
	w.stream(resource).lose = true
	w.notify()
	w.mu.Unlock()
	w.await(r.t, resource, func(s *fakeWatchStream) bool { return s.lists == before+1 && s.active == 1 })
}

func TestBuildWatchReadsOnceAfterALostConnection(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	reads := r.settle()
	if read := r.read(); read.State != BuildPending || r.mgr.managerReads() != reads {
		t.Fatalf("a read with no change: state %v, %d manager reads; want none", read.State, r.mgr.managerReads()-reads)
	}
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		r.loseConnection(r.workers, resource)
	}
	if r.read(); r.mgr.managerReads() != reads {
		t.Fatalf("a lost worker connection gave %d manager reads; want none", r.mgr.managerReads()-reads)
	}
	wakes := r.wakes.Load()
	r.loseConnection(r.mgr.fakeWatch, BuildWatchJobs)
	if r.wakes.Load() == wakes {
		t.Fatal("the manager's new snapshot did not wake the bot")
	}
	r.read()
	once := r.mgr.managerReads() - reads
	if once == 0 {
		t.Fatal("the run did not read the manager after the lost connection")
	}
	if r.read(); r.mgr.managerReads() != reads+once {
		t.Fatalf("the run read the manager %d times after the lost connection; want one read", (r.mgr.managerReads()-reads)/once)
	}
	if state := r.mgr.streamState(BuildWatchJobs); state.lists != 2 || len(state.starts) != 2 {
		t.Fatalf("the manager watch listed %d times and opened %v; want one list and one watch after the loss", state.lists, state.starts)
	}
}

func TestBuildReadsTheManagerOnlyOnAChangeOrAStoredTime(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	reads := r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	inventory := r.jobsOf(BuildRoleInventory)[0]
	created := r.jobEvent(plan, BuildJobCreated).At
	r.now = created.Add(r.tester.Settings.AdmitLimit - time.Minute)
	read := r.read()
	if read.State != BuildPending || r.mgr.managerReads() != reads || !read.ReadAgainAt.Equal(created.Add(r.tester.Settings.AdmitLimit)) {
		t.Fatalf("a Job waiting for admission: state %v, %d manager reads, read again at %v; want no read until %v",
			read.State, r.mgr.managerReads()-reads, read.ReadAgainAt, created.Add(r.tester.Settings.AdmitLimit))
	}
	r.admit(plan)
	r.admit(inventory)
	if read := r.read(); r.mgr.managerReads() == reads || len(r.jr.kinds(BuildJobAdmitted)) != 2 {
		t.Fatalf("the admissions' change: state %v, %d manager reads, admissions %v; want both read and recorded", read.State, r.mgr.managerReads()-reads, r.jr.kinds(BuildJobAdmitted))
	}
	admitted := r.jobEvent(plan, BuildJobAdmitted).At
	limit := admitted.Add(r.tester.Settings.Deadline + r.tester.Settings.EndGrace)
	reads = r.mgr.managerReads()
	r.now = limit.Add(-time.Minute)
	if read := r.read(); read.State != BuildPending || r.mgr.managerReads() != reads || !read.ReadAgainAt.Equal(limit) {
		t.Fatalf("a running Job: state %v, %d manager reads, read again at %v; want no read until %v", read.State, r.mgr.managerReads()-reads, read.ReadAgainAt, limit)
	}
	r.now = limit.Add(time.Minute)
	wantNoResult(t, r.read(), "no terminal condition 15m0s after its deadline")
}

func TestBuildWatchWakesTheBotOnAChangeOfItsOwnJobs(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	wakes := r.wakes.Load()
	r.mgr.put(BuildJob{Name: "other-sender-job", UID: "other-uid", Labels: map[string]string{rigLabel: "another-run"}})
	if r.wakes.Load() != wakes {
		t.Fatal("a Job of no run that Dispatch reads woke the bot")
	}
	r.finishJob(plan, jobRun{})
	if r.wakes.Load() == wakes {
		t.Fatal("the end of the plan Job did not wake the bot")
	}
	wakes = r.wakes.Load()
	pod := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Running"}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &pod}, false)
	if r.wakes.Load() == wakes {
		t.Fatal("a pod of the plan Job did not wake the bot")
	}
}

func TestBuildWatchKeepsThePodEndAfterItsDelete(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	token := r.token(plan)
	running := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Running"}
	end := running
	end.Phase, end.Ended = "Succeeded", []BuildContainerEnd{{Name: "test", Message: "termination evidence"}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &running}, false)
	r.read()
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, false)
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, true)
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &running}, false)
	r.read()
	r.read()
	seen, ends := r.jr.kinds(BuildPodSeen), r.jr.kinds(BuildPodEnd)
	if len(seen) != 1 || seen[0].Pod.Phase != "Running" || len(ends) != 1 || ends[0].Pod == nil ||
		ends[0].Pod.Phase != "Succeeded" || len(ends[0].Pod.Ended) != 1 || ends[0].Pod.Ended[0].Message != "termination evidence" {
		t.Fatalf("pods journaled after an end, its delete and a later state that is not an end: seen %+v, ends %+v; want one of each", seen, ends)
	}
}

// TestBuildWatchJournalsAPodEndWithANULOnce: the journal keeps a NUL of a termination message as
// U+FFFD, so the end it gives back is not byte for byte the end the watch holds. Each later read
// still finds that end journaled and writes it no second time.
func TestBuildWatchJournalsAPodEndWithANULOnce(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	end := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Succeeded",
		Ended: []BuildContainerEnd{{Name: "test", Message: "termination evidence\x00"}}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &end}, false)
	r.read()
	if ends := r.jr.kinds(BuildPodEnd); len(ends) != 1 || ends[0].Pod == nil || len(ends[0].Pod.Ended) != 1 ||
		ends[0].Pod.Ended[0].Message != "termination evidence\uFFFD" {
		t.Fatalf("control: the first read journaled pod ends %+v; want one, with U+FFFD for the NUL", ends)
	}
	for range 2 {
		r.read()
	}
	if ends := r.jr.kinds(BuildPodEnd); len(ends) != 1 {
		t.Fatalf("after three reads of a pod end with a NUL in its termination message, pod ends %+v; want one", ends)
	}
}

func TestBuildWatchHoldsAPodSeenBeforeARestartsFirstRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.restart(nil)
	end := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Succeeded", Ended: []BuildContainerEnd{{Name: "test"}}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &end}, false)
	r.read()
	if ends := r.jr.kinds(BuildPodEnd); len(ends) != 1 || ends[0].Job != plan {
		t.Fatalf("a pod end seen before the new process read its run: journaled %+v; want it under %s", ends, plan)
	}
}

func TestBuildWatchKeepsAWorkerCleanupBeforeARestartsFirstRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	r.restart(nil)
	r.runPlan(r.planObjects())
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		for _, e := range r.workers.streamState(resource).events {
			if !e.deleted {
				r.workers.send(resource, e.object, true)
			}
		}
	}
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
		t.Fatalf("a plan Job that ended, and whose worker copy and pods were deleted, before the new process read its run: state %v (%s), %d parts, pod ends %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildPodEnd))
	}
}

func TestBuildWatchReadsTheWorkerTheWorkloadNames(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	parts := r.toParts(jobRun{workerCluster: rigSecondWorker})
	for i, name := range parts {
		r.run(name, jobRun{objects: r.partObjects(i+1, 0, nil), workerCluster: rigSecondWorker})
	}
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("a run whose Jobs the manager placed on the second worker: state %v (%s); want passed", read.State, read.Reason)
	}
	ends := r.jr.kinds(BuildPodEnd)
	if len(ends) != 2+len(parts) {
		t.Fatalf("journaled pod ends %+v; want one for the plan, one for the inventory and one for each part", ends)
	}
	for _, kind := range []string{BuildJobAdmitted, BuildJobWorker, BuildPodSeen, BuildPodEnd} {
		for _, e := range r.jr.kinds(kind) {
			if e.Worker != rigSecondWorker {
				t.Fatalf("a %s event names worker %q; want %s, where the manager placed every Job: %+v", kind, e.Worker, rigSecondWorker, e)
			}
		}
	}
}

func TestBuildWatchKeepsTheWorkerApartFromTheManagerWhatEverItsName(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.restart(func(tester *BuildTester) { tester.Workers = map[string]BuildWatchSource{"manager": r.workers} })
	end := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Succeeded", Ended: []BuildContainerEnd{{Name: "test"}}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &end}, false)
	r.read()
	if ends := r.jr.kinds(BuildPodEnd); len(ends) != 1 || ends[0].Worker != "manager" {
		t.Fatalf("a pod end on a worker named manager: journaled %+v; want it under that worker", ends)
	}
}

var growingBuildWatchWaits = []time.Duration{
	time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute,
}

func requireWait(t *testing.T, fake *clocktest.Fake, what string, want time.Duration) {
	t.Helper()
	if armed := fake.AwaitArmed(t, what, 1); len(armed) != 1 || armed[0].Sub(fake.Now()) != want {
		t.Fatalf("%s is armed for %v at %v, want one wait of %v", what, armed, fake.Now(), want)
	}
}

func TestBuildWatchRetriesWithGrowingWaits(t *testing.T) {
	t.Parallel()
	unreachable := errors.New("the manager's API server is unreachable")
	failures := len(growingBuildWatchWaits)
	for _, tc := range []struct {
		name string
		fail func(*fakeWatchStream)
	}{
		{"failed_read", func(s *fakeWatchStream) { s.listErrors = slices.Repeat([]error{unreachable}, failures) }},
		{"watch_ends_with_nothing", func(s *fakeWatchStream) { s.endEmpty = failures }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.stopWatch()
			listed := r.mgr.streamState(BuildWatchJobs).lists
			fake := clocktest.New(r.now)
			r.tester.Clock = fake
			r.mgr.fakeWatch.mu.Lock()
			tc.fail(r.mgr.stream(BuildWatchJobs))
			r.mgr.fakeWatch.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				r.tester.Watch(ctx, nil)
			}()
			t.Cleanup(func() {
				cancel()
				<-stopped
			})
			for i, wait := range growingBuildWatchWaits {
				requireWait(t, fake, "the wait before the next read", wait)
				if lists := r.mgr.streamState(BuildWatchJobs).lists - listed; lists != i+1 {
					t.Fatalf("before wait %d the manager was listed %d times; want %d", i+1, lists, i+1)
				}
				fake.Advance(wait)
			}
			r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == listed+failures+1 && s.active == 1 })
			r.mgr.changed(BuildJob{Name: "mbb-other", UID: "uid-other", Labels: map[string]string{rigLabel: "token-of-no-run"}}, false)
			r.mgr.fakeWatch.mu.Lock()
			s := r.mgr.stream(BuildWatchJobs)
			s.listErrors, s.lose = []error{unreachable}, true
			r.mgr.notify()
			r.mgr.fakeWatch.mu.Unlock()
			requireWait(t, fake, "the first wait after a watch that delivered", time.Second)
			if lists := r.mgr.streamState(BuildWatchJobs).lists; lists != listed+failures+2 {
				t.Fatalf("at the first wait after a watch that delivered the manager was listed %d times; want %d, the last at once", lists, listed+failures+2)
			}
		})
	}
}

func TestBuildWatchReadsTheUnfinishedRunsAgainAfterGrowingWaits(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	failReads := func(fail bool) {
		r.jr.mu.Lock()
		defer r.jr.mu.Unlock()
		r.jr.readFail = fail
	}
	failReads(true)
	fake := clocktest.New(r.now)
	r.restartWithoutWaiting(func(tester *BuildTester) { tester.Clock = fake })
	for i, wait := range growingBuildWatchWaits {
		requireWait(t, fake, "the wait before the next read of the runs", wait)
		if open := r.workers.streamState(BuildWatchJobs).active; open != 0 {
			t.Fatalf("before wait %d %d worker Job watches are open; want none until the runs are read", i+1, open)
		}
		if i == len(growingBuildWatchWaits)-1 {
			failReads(false)
		}
		fake.Advance(wait)
	}
	r.awaitWatches(1)
}

func TestBuildWatchKeepsItsListAcrossFailedOpens(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	r.stopWatch()
	fake := clocktest.New(r.now)
	r.tester.Clock = fake
	refused := fmt.Errorf("%w: HTTP 429: too many requests", ErrBuildWatchNotOpened)
	r.mgr.fakeWatch.mu.Lock()
	s := r.mgr.stream(BuildWatchJobs)
	listed, opened := s.lists, len(s.starts)
	s.openErrors = []error{refused, refused, refused}
	r.mgr.fakeWatch.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		r.tester.Watch(ctx, nil)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	var reads int
	for i, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		fake.AwaitArmedAt(t, "the wait after a refused open", fake.Now().Add(wait))
		before := r.mgr.managerReads()
		r.read()
		switch {
		case i == 0 && r.mgr.managerReads() == before:
			t.Fatal("control: the run did not read the manager after the watch's list")
		case i == 0:
			reads = r.mgr.managerReads()
		case r.mgr.managerReads() != reads:
			t.Fatalf("after refused open %d the run read the manager %d more times; want no read without a new list", i+1, r.mgr.managerReads()-reads)
		}
		fake.Advance(wait)
	}
	r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return len(s.starts) == opened+4 && s.active == 1 })
	state := r.mgr.streamState(BuildWatchJobs)
	opens := state.starts[opened:]
	if state.lists != listed+1 || slices.ContainsFunc(opens, func(cursor int) bool { return cursor != opens[0] }) {
		t.Fatalf("three refused opens and one that held: %d lists, opens at %v; want one list and every open at its cursor", state.lists-listed, opens)
	}
	if r.read(); r.mgr.managerReads() != reads {
		t.Fatalf("after the watch opened the run read the manager %d more times; want none", r.mgr.managerReads()-reads)
	}
}

func TestBuildWatchReadsAtTheTimeItGave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		pending    func(r *buildRig) BuildRead
	}{
		{"not_admitted", "not admitted within", func(r *buildRig) BuildRead {
			r.settle()
			return r.read()
		}},
		{"no_terminal_condition", "no terminal condition", func(r *buildRig) BuildRead {
			r.read()
			r.admit(r.jobsOf(BuildRolePlan)[0])
			r.admit(r.jobsOf(BuildRoleInventory)[0])
			return r.read()
		}},
		{"result_not_bound", "recorded no end", func(r *buildRig) BuildRead {
			r.read()
			r.runPlanJob(jobRun{objects: r.planObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			return r.read()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			read := tc.pending(r)
			if read.State != BuildPending || read.ReadAgainAt.IsZero() {
				t.Fatalf("control: state %v (%s), read again at %v; want a pending run with a time to read again", read.State, read.Reason, read.ReadAgainAt)
			}
			r.now = read.ReadAgainAt
			wantNoResult(t, r.readStill(), tc.want)
		})
	}
}

func TestBuildWatchReplaysWhatChangedWhileItsConnectionWasLost(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		name := "resumed"
		if expired {
			name = "cursor_expired"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			end := r.publishedEnd(plan, "Succeeded")
			token := r.token(plan)
			w := r.workers
			before := w.streamState(BuildWatchPods)
			w.mu.Lock()
			s := w.stream(BuildWatchPods)
			s.lose = true
			for _, deleted := range []bool{false, true} {
				if deleted && expired {
					continue
				}
				o := BuildWatchObject{Token: token, Pod: &end, Version: strconv.Itoa(len(s.events) + 1)}
				s.events = append(s.events, fakeWatchEvent{object: o, deleted: deleted})
			}
			last := len(s.events)
			if expired {
				s.expiresBefore = last
			}
			w.notify()
			w.mu.Unlock()
			w.await(t, BuildWatchPods, func(s *fakeWatchStream) bool { return s.lists == before.lists+1 && s.active == 1 && s.ack >= last })
			after := w.streamState(BuildWatchPods)
			want := []int{before.ack}
			if expired {
				want = append(want, last)
			}
			if opened := after.starts[len(before.starts):]; after.lists != before.lists+1 || !slices.Equal(opened, want) {
				t.Fatalf("after the lost connection the pod watch listed %d times and opened at %v; want one list and opens at %v",
					after.lists-before.lists, opened, want)
			}
			r.finishJob(plan, jobRun{})
			r.runInventory(jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
				t.Fatalf("a pod that ended while the watch was closed, deleted after it where the watch resumed and still listed where its cursor expired: state %v (%s), %d parts, pod ends %+v; want the plan's result read and its two parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildPodEnd))
			}
		})
	}
}

func TestBuildWatchKeepsAReadDueUntilItSucceeds(t *testing.T) {
	t.Parallel()
	t.Run("manager_error_at_the_deadline", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.settle()
		plan := r.jobsOf(BuildRolePlan)[0]
		r.now = r.jobEvent(plan, BuildJobCreated).At.Add(r.tester.Settings.AdmitLimit + time.Minute)
		r.mgr.mu.Lock()
		r.mgr.getError = errors.New("the manager's API server is unreachable")
		r.mgr.mu.Unlock()
		if _, err := r.tester.Read(t.Context(), r.s, r.push, r.now); err == nil {
			t.Fatal("a read whose manager read failed gave no error")
		}
		r.mgr.mu.Lock()
		r.mgr.getError = nil
		r.mgr.mu.Unlock()
		wantNoResult(t, r.readStill(), "not admitted within")
	})
	t.Run("part_creates_with_no_answer", func(t *testing.T) {
		t.Parallel()
		r := newBuildRig(t)
		r.read()
		r.runPlan(r.planObjects())
		r.mgr.mu.Lock()
		r.mgr.noAnswer, r.mgr.silent = true, true
		r.mgr.mu.Unlock()
		if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobUnknown)) != 2 {
			t.Fatalf("the read after the plan: state %v (%s), %d creates with no answer; want two part creates with no answer",
				read.State, read.Reason, len(r.jr.kinds(BuildJobUnknown)))
		}
		wantNoResult(t, r.readStill(), "the create's outcome is unknown")
	})
}

func TestBuildWatchReadsAPodEndThatCameDuringARead(t *testing.T) {
	t.Parallel()
	for _, atGrace := range []bool{false, true} {
		name := "within_the_grace"
		if atGrace {
			name = "at_the_grace_deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			token := r.token(plan)
			r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			completed := r.now
			r.finishJob(plan, jobRun{})
			end := r.publishedEnd(plan, "Succeeded")
			delivered := false
			r.jr.afterAppend = func(e BuildEvent) {
				if delivered || e.Kind != BuildJobWorker {
					return
				}
				delivered = true
				r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, false)
			}
			var read BuildRead
			if atGrace {
				r.now = completed.Add(r.tester.Settings.EndGrace)
				read = r.readStill()
			} else {
				read = r.read()
			}
			if read.State != BuildPending || !delivered || len(r.jobsOf(BuildRolePart)) != 0 || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("the read during which the pod ended: state %v (%s), end delivered %t, %d parts, losses %+v; want it pending with the end delivered and no loss",
					read.State, read.Reason, delivered, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
			}
			r.runInventory(jobRun{})
			if read := r.readStill(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
				t.Fatalf("the next read with the clock still: state %v (%s), %d parts, pod ends %+v; want the plan's result read and its two parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildPodEnd))
			}
		})
	}
}

func TestBuildWatchJournalsAPodsPhaseAfterItsTestEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, phase string
		arm         bool
	}{
		{name: "succeeded_without_a_claim", phase: "Succeeded", arm: true},
		{name: "claimed_pod_failed", phase: "Failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			target := 1
			if tc.arm {
				target = r.armPart()
			}
			parts := r.toParts(jobRun{})
			part := parts[target-1]
			for i, name := range parts {
				run := jobRun{objects: r.partObjects(i+1, 0, nil)}
				if name == part {
					run.pods = []runPod{{publishes: true, endHidden: true}}
					r.publish(name, run)
					continue
				}
				r.run(name, run)
			}
			pod := r.publishedEnd(part, "Running")
			r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(part), Pod: &pod}, false)
			if read := r.read(); read.State != BuildPending {
				t.Fatalf("a part whose test ended while its pod runs: state %v (%s); want pending", read.State, read.Reason)
			}
			pod.Phase = tc.phase
			r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(part), Pod: &pod}, false)
			r.finishJob(part, jobRun{})
			completed := r.now
			read := r.read()
			var phases []string
			for _, e := range r.jr.kinds(BuildPodEnd) {
				if e.Job == part {
					phases = append(phases, e.Pod.Phase)
				}
			}
			if !slices.Equal(phases, []string{"Running", tc.phase}) {
				t.Fatalf("the part's pod ends journaled in phases %v; want Running, then %s", phases, tc.phase)
			}
			if !tc.arm {
				if read.State != BuildPending {
					t.Fatalf("a claimed pod whose test exited 0 and that ended Failed: state %v (%s); want no result taken from it", read.State, read.Reason)
				}
				r.now = completed.Add(r.tester.Settings.EndGrace)
				wantNoResult(t, r.read(), "which ended Failed")
				return
			}
			if read.State != BuildPassed {
				t.Fatalf("a pod that succeeded after its test ended: state %v (%s); want passed", read.State, read.Reason)
			}
		})
	}
}

func TestBuildWatchLosesARunWhoseWorkerCopyIsDeletedBeforeItEnds(t *testing.T) {
	t.Parallel()
	for _, complete := range []bool{false, true} {
		name := "running_copy"
		if complete {
			name = "completed_copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobWorker)) != 1 || len(r.jr.kinds(BuildPodSeen)) != 1 {
				t.Fatalf("control: the read after the worker copy and its running pod: state %v (%s), copies %+v, pods %+v; want pending with both journaled",
					read.State, read.Reason, r.jr.kinds(BuildJobWorker), r.jr.kinds(BuildPodSeen))
			}
			token := r.token(plan)
			workerCopy := BuildJob{Name: r.jobName(plan), UID: "uid-worker-" + plan, Labels: map[string]string{rigLabel: token}}
			if complete {
				workerCopy.Complete, workerCopy.CompletedAt = true, r.now
			}
			r.workers.send(BuildWatchJobs, BuildWatchObject{Token: token, Job: &workerCopy}, true)
			if !complete {
				wantNoResult(t, r.readStill(), "deleted before it ended")
				return
			}
			r.finishJob(plan, jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("a completed worker copy deleted before its pod's end came: state %v (%s), losses %+v; want the run to wait for the end",
					read.State, read.Reason, r.jr.kinds(BuildJobLost))
			}
			end := r.publishedEnd(plan, "Succeeded")
			r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, false)
			r.runInventory(jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
				t.Fatalf("the pod end of a completed worker copy that was deleted: state %v (%s), %d parts; want the plan's result read and its parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
			}
		})
	}
}

func TestBuildWatchWaitsForEachWorkersFirstListAfterARestart(t *testing.T) {
	t.Parallel()
	for _, listed := range []bool{true, false} {
		name := "lists_complete"
		if !listed {
			name = "list_never_completes"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.runPlan(r.planObjects())
			completed := r.now
			workers := []*fakeWatch{r.workers, r.second}
			blocks := []chan struct{}{make(chan struct{}), make(chan struct{})}
			for i, w := range workers {
				w.mu.Lock()
				w.stream(BuildWatchPods).listBlock = blocks[i]
				w.mu.Unlock()
			}
			r.restartWithoutWaiting(nil)
			r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 })
			for _, w := range workers {
				w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 })
			}
			r.now = completed.Add(r.tester.Settings.EndGrace)
			read := r.read()
			limit := r.jobEvent(plan, BuildJobAdmitted).At.Add(r.tester.Settings.Deadline + r.tester.Settings.EndGrace)
			if read.State != BuildPending || !read.ReadAgainAt.Equal(limit) || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("a run read past its end grace after a restart, before the worker pod lists came: state %v (%s), read again at %v, losses %+v; want it pending until %v",
					read.State, read.Reason, read.ReadAgainAt, r.jr.kinds(BuildJobLost), limit)
			}
			if !listed {
				r.now = limit
				wantNoResult(t, r.readStill(), "which Dispatch did not see on the worker")
				return
			}
			wakes := r.wakes.Load()
			close(blocks[1])
			r.second.await(t, BuildWatchPods, func(s *fakeWatchStream) bool { return s.active == 1 })
			if r.wakes.Load() == wakes {
				t.Fatal("the second worker's first pod list, which is empty, did not wake the bot")
			}
			reads := r.mgr.managerReads()
			if read := r.read(); read.State != BuildPending || r.mgr.managerReads() == reads || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("the read after the empty list, while the first worker's pod list is still to come: state %v (%s), %d manager reads, losses %+v; want the run read again and still pending",
					read.State, read.Reason, r.mgr.managerReads()-reads, r.jr.kinds(BuildJobLost))
			}
			close(blocks[0])
			r.workers.await(t, BuildWatchPods, func(s *fakeWatchStream) bool { return s.active == 1 })
			if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("the read after the worker's pod list: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
			}
		})
	}
}

func TestBuildWatchKeepsACompletedJobTheManagerRemoved(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.admit(plan)
	r.read()
	r.runPlan(r.planObjects())
	r.mgr.remove(r.jobName(plan))
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a plan Job that the manager removed after the watch saw it complete: state %v (%s), %d parts, losses %+v; want its result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
	parts := r.jobsOf(BuildRolePart)
	for _, part := range parts {
		r.admit(part)
	}
	r.read()
	for i, part := range parts {
		r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
		r.mgr.remove(r.jobName(part))
	}
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("part Jobs that the manager removed after the watch saw them complete: state %v (%s); want passed", read.State, read.Reason)
	}
}

type mainBuildStore struct {
	LandStore
	intent BuildEvent
}

func (s mainBuildStore) NextMainBuild(context.Context, string) (BuildEvent, bool, error) {
	return s.intent, true, nil
}

func TestBuildWatchFinishesAMainBuildWhosePartCreatesWereRefused(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.now = time.Now().UTC()
	r.s.Members, r.s.Tree = nil, strings.Repeat("e", 40)
	r.push = StagingPush{N: 2, Ref: "refs/heads/main"}
	store := mainBuildStore{intent: BuildEvent{Kind: BuildMainIntent, Repo: r.s.Repo, Staging: r.s.ID, Push: r.push.N,
		MainCommit: r.s.SHA, MainBase: r.s.BaseSHA, MainTree: r.s.Tree}}
	b := &Bot{BuildTester: r.tester}
	advance := func() {
		t.Helper()
		if err := b.advanceMainBuild(t.Context(), store, r.s.Repo); err != nil {
			t.Fatalf("advance the main build: %v", err)
		}
	}
	advance()
	plans := r.jobsOf(BuildRolePlan)
	if len(plans) != 1 {
		t.Fatalf("control: the first main-build step made %d plan Jobs; want one", len(plans))
	}
	r.runPlan(r.planObjects())
	r.mgr.mu.Lock()
	r.mgr.refuse = true
	r.mgr.mu.Unlock()
	advance()
	results := r.jr.kinds(BuildResult)
	if lost := r.jr.kinds(BuildJobLost); len(lost) != len(r.plan().Parts) || len(results) != 1 || results[0].Result != "none" ||
		results[0].MainCommit != r.s.SHA || !strings.Contains(results[0].Reason, "refused the create") {
		t.Fatalf("a main-build step whose part creates were all refused, with no watch event after it: losses %+v, results %+v; want each part lost and one main result of none",
			lost, results)
	}
}

func TestBuildWatchRestoresNoRunRetiredDuringTheRestore(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	token, key := r.token(plan), buildRunKey(r.s.Repo, r.s.ID, r.push.N)
	tracked := func() (bool, bool) {
		r.tester.mu.Lock()
		defer r.tester.mu.Unlock()
		_, run := r.tester.watched.runs[key]
		return r.tester.watched.tokens[token], run
	}
	r.restart(nil)
	if readsToken, readsRun := tracked(); !readsToken || !readsRun {
		t.Fatalf("control: after a restart with no retirement the watch reads the token %t and the run %t; want both", readsToken, readsRun)
	}
	var retired atomic.Bool
	r.restart(func(tester *BuildTester) {
		r.jr.mu.Lock()
		r.jr.afterIntents = func() {
			if !retired.Swap(true) {
				tester.retire(context.Background(), Staging{Repo: r.s.Repo, ID: r.s.ID, Pushes: []StagingPush{r.push}})
			}
		}
		r.jr.mu.Unlock()
	})
	if readsToken, readsRun := tracked(); !retired.Load() || readsToken || readsRun {
		t.Fatalf("a run retired after the restore read the journal: retired %t, the watch reads the token %t and the run %t; want neither read",
			retired.Load(), readsToken, readsRun)
	}
	wakes := r.wakes.Load()
	pod := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Running"}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &pod}, false)
	if r.wakes.Load() != wakes {
		t.Fatal("a pod of the retired run woke the bot")
	}
}

func TestBuildWatchHoldsARunWhoseLastFirstListEndsDuringItsRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	r.runInventory(jobRun{})
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
	r.finishJob(plan, jobRun{})
	completed := r.now
	block := make(chan struct{})
	r.second.mu.Lock()
	r.second.stream(BuildWatchPods).listBlock = block
	r.second.mu.Unlock()
	r.restartWithoutWaiting(nil)
	r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 })
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		r.workers.await(t, resource, func(s *fakeWatchStream) bool { return s.active == 1 })
	}
	r.second.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 })
	journalReads, released := 0, false
	r.jr.afterEvents = func() {
		journalReads++
		if journalReads != 2 {
			return
		}
		released = true
		close(block)
		r.second.await(t, BuildWatchPods, func(s *fakeWatchStream) bool { return s.active == 1 })
	}
	r.now = completed.Add(r.tester.Settings.EndGrace)
	read := r.readStill()
	r.jr.afterEvents = nil
	limit := r.jobEvent(plan, BuildJobAdmitted).At.Add(r.tester.Settings.Deadline + r.tester.Settings.EndGrace)
	if read.State != BuildPending || !released || !read.ReadAgainAt.Equal(limit) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a read past its end grace during which the last worker's first pod list ended: state %v (%s), list ended during the read %t, read again at %v, losses %+v; want it pending until %v",
			read.State, read.Reason, released, read.ReadAgainAt, r.jr.kinds(BuildJobLost), limit)
	}
	end := r.publishedEnd(plan, "Succeeded")
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &end}, false)
	if read := r.readStill(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("the read after the pod end that came once every list had ended: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBuildWatchLosesARunWhoseWorkerCopyIsMissingFromTheListAfterAnExpiredCursor(t *testing.T) {
	t.Parallel()
	for _, complete := range []bool{false, true} {
		name := "running_copy"
		if complete {
			name = "completed_copy"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobWorker)) != 1 || len(r.jr.kinds(BuildPodSeen)) != 1 {
				t.Fatalf("control: the read after the worker copy and its running pod: state %v (%s), copies %+v, pods %+v; want pending with both journaled",
					read.State, read.Reason, r.jr.kinds(BuildJobWorker), r.jr.kinds(BuildPodSeen))
			}
			token := r.token(plan)
			workerCopy := BuildJob{Name: r.jobName(plan), UID: "uid-worker-" + plan, Labels: map[string]string{rigLabel: token}}
			if complete {
				workerCopy.Complete, workerCopy.CompletedAt = true, r.now
				r.workers.send(BuildWatchJobs, BuildWatchObject{Token: token, Job: &workerCopy}, false)
			}
			w := r.workers
			before := w.streamState(BuildWatchJobs)
			w.mu.Lock()
			s := w.stream(BuildWatchJobs)
			s.lose = true
			deleted := BuildWatchObject{Token: token, Job: &workerCopy, Version: strconv.Itoa(len(s.events) + 1)}
			s.events = append(s.events, fakeWatchEvent{object: deleted, deleted: true})
			last := len(s.events)
			s.expiresBefore = last
			w.notify()
			w.mu.Unlock()
			w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == before.lists+1 && s.active == 1 })
			if opened := w.streamState(BuildWatchJobs).starts[len(before.starts):]; !slices.Equal(opened, []int{before.ack, last}) {
				t.Fatalf("control: after the lost connection the Job watch opened at %v; want %v, the expired cursor and then the list's, so that it never delivered the delete",
					opened, []int{before.ack, last})
			}
			if !complete {
				wantNoResult(t, r.readStill(), "deleted before it ended")
				return
			}
			r.finishJob(plan, jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("a completed worker copy missing from the list before its pod's end came: state %v (%s), losses %+v; want the run to wait for the end",
					read.State, read.Reason, r.jr.kinds(BuildJobLost))
			}
			end := r.publishedEnd(plan, "Succeeded")
			r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, false)
			r.runInventory(jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
				t.Fatalf("the pod end of a completed worker copy missing from the list: state %v (%s), %d parts; want the plan's result read and its parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
			}
		})
	}
}

func TestBuildWatchLosesARunWhoseRunningCopyIsDeletedAfterAFailedPod(t *testing.T) {
	t.Parallel()
	for _, succeeded := range []bool{false, true} {
		name := "replacement_running"
		if succeeded {
			name = "replacement_succeeded"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			arm := r.armPart()
			parts := r.toParts(jobRun{})
			part := parts[arm-1]
			for i, job := range parts {
				if job != part {
					r.run(job, jobRun{objects: r.partObjects(i+1, 0, nil)})
				}
			}
			r.admit(part)
			r.read()
			r.publish(part, jobRun{objects: r.partObjects(arm, 0, nil), pods: []runPod{{fails: true}, {publishes: true, endHidden: !succeeded}}})
			read := r.read()
			failed := 0
			for _, e := range r.jr.kinds(BuildPodEnd) {
				if e.Job == part && e.Pod != nil && e.Pod.Phase == "Failed" {
					failed++
				}
			}
			if read.State != BuildPending || failed != 1 || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("control: the read after the Arm part's first pod failed and its replacement started: state %v (%s), %d failed pod ends, losses %+v; want pending with the failed end journaled",
					read.State, read.Reason, failed, r.jr.kinds(BuildJobLost))
			}
			token := r.token(part)
			workerCopy := BuildJob{Name: r.jobName(part), UID: "uid-worker-" + part, Labels: map[string]string{rigLabel: token}}
			r.workers.send(BuildWatchJobs, BuildWatchObject{Token: token, Job: &workerCopy}, true)
			if !succeeded {
				wantNoResult(t, r.readStill(), "deleted before it ended")
				return
			}
			r.finishJob(part, jobRun{})
			if read := r.read(); read.State != BuildPassed {
				t.Fatalf("a deleted worker copy whose replacement pod succeeded after a failed pod: state %v (%s); want passed", read.State, read.Reason)
			}
		})
	}
}

func TestBuildWatchDeletesACopyByAListOnlyWhenItsCursorExpired(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		expired, completed bool
	}{
		{name: "resumed_manager_running"},
		{name: "resumed_manager_complete", completed: true},
		{name: "expired_manager_complete", expired: true, completed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.read()
			r.publish(plan, jobRun{objects: r.planJobObjects(), pods: []runPod{{publishes: true, endHidden: true}}})
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobWorker)) != 1 || len(r.jr.kinds(BuildPodSeen)) != 1 {
				t.Fatalf("control: the read after the worker copy and its running pod: state %v (%s), copies %+v, pods %+v; want pending with both journaled",
					read.State, read.Reason, r.jr.kinds(BuildJobWorker), r.jr.kinds(BuildPodSeen))
			}
			token := r.token(plan)
			done := BuildJob{Name: r.jobName(plan), UID: "uid-worker-" + plan, Labels: map[string]string{rigLabel: token}, Complete: true, CompletedAt: r.now}
			if tc.completed {
				r.finishJob(plan, jobRun{})
			}
			replay := make(chan struct{})
			w := r.workers
			before := w.streamState(BuildWatchJobs)
			w.mu.Lock()
			s := w.stream(BuildWatchJobs)
			s.lose = true
			for _, deleted := range []bool{false, true} {
				o := BuildWatchObject{Token: token, Job: &done, Version: strconv.Itoa(len(s.events) + 1)}
				s.events = append(s.events, fakeWatchEvent{object: o, deleted: deleted})
			}
			last := len(s.events)
			if tc.expired {
				s.expiresBefore = last
			} else {
				s.replayBlock = replay
			}
			w.notify()
			w.mu.Unlock()
			w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == before.lists+1 && s.active == 1 })
			want := []int{before.ack}
			if tc.expired {
				want = append(want, last)
			}
			if opened := w.streamState(BuildWatchJobs).starts[len(before.starts):]; !slices.Equal(opened, want) {
				t.Fatalf("control: after the lost connection the Job watch opened at %v; want %v", opened, want)
			}
			if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("a read after a list that lacks the worker copy, which completed and was deleted while the watch was closed, before its pod end came: state %v (%s), losses %+v; want pending with no loss",
					read.State, read.Reason, r.jr.kinds(BuildJobLost))
			}
			if !tc.expired {
				close(replay)
				w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.ack >= last })
			}
			if !tc.completed {
				r.finishJob(plan, jobRun{})
			}
			end := r.publishedEnd(plan, "Succeeded")
			r.workers.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &end}, false)
			r.runInventory(jobRun{})
			if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
				t.Fatalf("the read after the copy's end and its pod end came: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
					read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
			}
		})
	}
}

func TestBuildWatchKeepsARemovedJobsCompletionUntilItsResultIsSaved(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	parts := r.toParts(jobRun{})
	for _, part := range parts {
		r.admit(part)
	}
	r.read()
	for i, part := range parts {
		r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
		r.mgr.remove(r.jobName(part))
	}
	read := r.read()
	if read.State != BuildPassed {
		t.Fatalf("control: part Jobs that the manager removed after the watch saw them complete: state %v (%s); want passed", read.State, read.Reason)
	}
	refused := false
	r.jr.mu.Lock()
	r.jr.refuseAppend = func(e BuildEvent) error {
		if e.Kind != BuildResult || refused {
			return nil
		}
		refused = true
		return errors.New("the journal's database is unreachable")
	}
	r.jr.mu.Unlock()
	if err := r.tester.recordBuildResult(t.Context(), r.s, r.push.N, read.forDecision(), r.now, false); err == nil || !refused {
		t.Fatalf("control: the save of the verdict whose result append is refused: error %v, refused %t; want the refusal", err, refused)
	}
	retry := r.read()
	if retry.State != BuildPassed || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("the read after the verdict's save failed: state %v (%s), losses %+v; want the same passed verdict from the completions the watch kept",
			retry.State, retry.Reason, r.jr.kinds(BuildJobLost))
	}
	if err := r.tester.recordBuildResult(t.Context(), r.s, r.push.N, retry.forDecision(), r.now, false); err != nil {
		t.Fatalf("the save of the verdict after the retry: %v", err)
	}
	if results := r.jr.kinds(BuildResult); len(results) != 1 || results[0].Result != "passed" {
		t.Fatalf("results journaled %+v; want one passed result", results)
	}
	r.tester.mu.Lock()
	tokens := len(r.tester.watched.tokens)
	r.tester.mu.Unlock()
	if tokens != 0 {
		t.Fatalf("after the result was saved the watch still reads %d run tokens; want none", tokens)
	}
}

func TestBuildWatchKeepsACompletionDeliveredWhileTheManagerJobIsRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.admit(plan)
	r.read()
	r.publish(plan, jobRun{objects: r.planJobObjects()})
	r.runInventory(jobRun{})
	name := r.jobName(plan)
	delivered := false
	r.mgr.mu.Lock()
	r.mgr.beforeGet = func() {
		if delivered {
			return
		}
		delivered = true
		r.finishJob(plan, jobRun{})
		r.mgr.remove(name)
	}
	r.mgr.mu.Unlock()
	read := r.read()
	if read.State != BuildPending || !delivered || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a read whose fetch of the listed plan Job found it gone after the watch delivered its completion and delete: state %v (%s), delivered during the fetch %t, %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, delivered, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBuildWatchKeepsAManagerDeleteThatCameWhileARestartReadTheJournal(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.admit(plan)
	r.read()
	r.publish(plan, jobRun{objects: r.planJobObjects()})
	if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobWorker)) != 1 || len(r.jr.kinds(BuildPodEnd)) != 1 {
		t.Fatalf("control: the read after the worker copy and its succeeded pod: state %v (%s), copies %+v, pod ends %+v; want pending with both journaled",
			read.State, read.Reason, r.jr.kinds(BuildJobWorker), r.jr.kinds(BuildPodEnd))
	}
	paused, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	free := func() { released.Do(func() { close(release) }) }
	t.Cleanup(free)
	r.restartWithoutWaiting(func(*BuildTester) {
		r.jr.mu.Lock()
		r.jr.afterIntents = func() {
			r.jr.mu.Lock()
			r.jr.afterIntents = nil
			r.jr.mu.Unlock()
			close(paused)
			<-release
		}
		r.jr.mu.Unlock()
	})
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("the restarted tester did not read the runs that have no result")
	}
	r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 })
	r.finishJob(plan, jobRun{})
	r.mgr.remove(r.jobName(plan))
	other := BuildJob{Name: "mbb-other", UID: "uid-other", Labels: map[string]string{rigLabel: "token-of-no-run"}, Complete: true, CompletedAt: r.now}
	r.mgr.changed(other, false)
	r.mgr.changed(other, true)
	if open := r.workers.streamState(BuildWatchJobs).active; open != 0 {
		t.Fatalf("control: %d worker Job watches are open while the restart reads the journal; want none", open)
	}
	free()
	r.awaitWatches(1)
	r.tester.mu.Lock()
	_, kept := r.tester.watched.manager["token-of-no-run"]
	r.tester.mu.Unlock()
	if kept {
		t.Fatal("after the restore the watch keeps a Job deleted during it whose token no restored run has; want it dropped")
	}
	r.runInventory(jobRun{})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a restored run whose manager Job completed and was deleted while the restart read the journal: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBuildWatchKeepsAManagerDeleteThatCameAsTheRestartStarted(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.admit(plan)
	r.read()
	r.publish(plan, jobRun{objects: r.planJobObjects()})
	if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobWorker)) != 1 || len(r.jr.kinds(BuildPodEnd)) != 1 {
		t.Fatalf("control: the read after the worker copy and its succeeded pod: state %v (%s), copies %+v, pod ends %+v; want pending with both journaled",
			read.State, read.Reason, r.jr.kinds(BuildJobWorker), r.jr.kinds(BuildPodEnd))
	}
	paused, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	free := func() { released.Do(func() { close(release) }) }
	t.Cleanup(free)
	var listed int
	r.restartWithoutWaiting(func(*BuildTester) {
		r.jr.mu.Lock()
		r.jr.afterIntents = func() {
			r.jr.mu.Lock()
			r.jr.afterIntents = nil
			r.jr.mu.Unlock()
			close(paused)
			<-release
		}
		r.jr.mu.Unlock()
		r.mgr.fakeWatch.mu.Lock()
		s := r.mgr.stream(BuildWatchJobs)
		listed = len(s.events)
		s.listAt = listed
		r.mgr.fakeWatch.mu.Unlock()
		r.finishJob(plan, jobRun{})
		r.mgr.remove(r.jobName(plan))
	})
	r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == 1 && s.ack >= listed+2 })
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("the restarted tester did not read the runs that have no result")
	}
	state := r.mgr.streamState(BuildWatchJobs)
	given := state.events[listed:]
	if opened := state.starts[len(state.starts)-1]; opened != listed || len(given) != 2 || !given[0].object.Job.Complete || given[0].deleted || !given[1].deleted {
		t.Fatalf("control: the restarted manager watch opened at %d and gave %+v; want it opened at %d and given the completion, then the delete", opened, given, listed)
	}
	if open := r.workers.streamState(BuildWatchJobs).active; open != 0 {
		t.Fatalf("control: %d worker Job watches are open while the restart reads the journal; want none", open)
	}
	free()
	r.awaitWatches(1)
	r.runInventory(jobRun{})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a restored run whose manager Job completed and was deleted as the restart opened its manager watch: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBuildWatchKeepsAManagerCompletionAgainstAnOlderVersionItReplays(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.admit(plan)
	r.read()
	r.publish(plan, jobRun{objects: r.planJobObjects()})
	if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildPodEnd)) != 1 {
		t.Fatalf("control: the read after the worker's succeeded pod: state %v (%s), pod ends %+v; want pending with the end journaled",
			read.State, read.Reason, r.jr.kinds(BuildPodEnd))
	}
	r.runInventory(jobRun{})
	name, token := r.jobName(plan), r.token(plan)
	running, found, err := r.mgr.GetJob(t.Context(), name)
	if err != nil || !found || running.Complete {
		t.Fatalf("control: the plan Job on the manager: found %t, complete %t, error %v; want it running", found, running.Complete, err)
	}
	done := running
	done.Complete, done.CompletedAt = true, r.now
	hold := make(chan struct{})
	defer close(hold)
	w := r.mgr.fakeWatch
	before := w.streamState(BuildWatchJobs)
	w.mu.Lock()
	s := w.stream(BuildWatchJobs)
	s.lose = true
	for _, job := range []BuildJob{running, done} {
		s.events = append(s.events, fakeWatchEvent{object: BuildWatchObject{Token: token, Job: &job, Version: strconv.Itoa(len(s.events) + 1)}})
	}
	s.hold, s.holdAt = hold, len(s.events)-1
	w.notify()
	w.mu.Unlock()
	w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == before.lists+1 && s.active == 1 && s.ack >= s.holdAt })
	if opened := w.streamState(BuildWatchJobs).starts[len(before.starts):]; !slices.Equal(opened, []int{before.ack}) {
		t.Fatalf("control: after the lost connection the manager's Job watch opened at %v; want %v", opened, []int{before.ack})
	}
	r.mgr.mu.Lock()
	delete(r.mgr.jobs, name)
	r.mgr.silent = true
	r.mgr.mu.Unlock()
	w.mu.Lock()
	s.events = append(s.events, fakeWatchEvent{object: BuildWatchObject{Token: token, Job: &done, Version: strconv.Itoa(len(s.events) + 1)}, deleted: true})
	w.notify()
	w.mu.Unlock()
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a read after the manager removed a Job whose completion the recovery list gave, while the replay from the old cursor had given an older running version of it: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBuildWatchKeepsOnlyARunItReadsOfTheManagerJobsARelistLacks(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	parts := r.toParts(jobRun{})
	for _, part := range parts {
		r.admit(part)
	}
	r.read()
	for i, part := range parts {
		r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
	}
	read := r.read()
	if read.State != BuildPassed {
		t.Fatalf("control: the first run's parts: state %v (%s); want passed", read.State, read.Reason)
	}
	if err := r.tester.recordBuildResult(t.Context(), r.s, r.push.N, read.forDecision(), r.now, false); err != nil {
		t.Fatalf("the save of the first run's verdict: %v", err)
	}
	var finished []string
	for _, run := range append([]string{r.jobsOf(BuildRolePlan)[0], r.jobsOf(BuildRoleInventory)[0]}, parts...) {
		finished = append(finished, r.jobName(run))
	}
	cached := func() map[string]map[string]BuildJob {
		r.tester.mu.Lock()
		defer r.tester.mu.Unlock()
		out := map[string]map[string]BuildJob{}
		for token, jobs := range r.tester.watched.manager {
			out[token] = maps.Clone(jobs)
		}
		return out
	}
	r.loseConnection(r.mgr.fakeWatch, BuildWatchJobs)
	r.tester.mu.Lock()
	reads := len(r.tester.watched.tokens)
	r.tester.mu.Unlock()
	if c := cached(); len(c) != len(finished) || reads != 0 {
		t.Fatalf("control: after a relist the watch caches the Jobs of %d run tokens and reads %d; want the %d Jobs of the finished run cached and no token read",
			len(c), reads, len(finished))
	}
	r.push = StagingPush{N: 2, Ref: "automation/merge-bot-build/x/2"}
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	inventory := r.jobsOf(BuildRoleInventory)[0]
	r.runInventory(jobRun{})
	r.admit(plan)
	r.read()
	r.publish(plan, jobRun{objects: r.planJobObjects()})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("control: the second run's read after its plan's succeeded pod: state %v (%s), %d parts; want pending", read.State, read.Reason, len(r.jobsOf(BuildRolePart)))
	}
	r.finishJob(plan, jobRun{})
	token := r.token(plan)
	w := r.mgr.fakeWatch
	before := w.streamState(BuildWatchJobs)
	var gone []BuildJob
	r.mgr.mu.Lock()
	for _, name := range append(finished, r.jobName(plan)) {
		gone = append(gone, r.mgr.jobs[name].job)
		delete(r.mgr.jobs, name)
	}
	r.mgr.mu.Unlock()
	uid := gone[len(gone)-1].UID
	w.mu.Lock()
	s := w.stream(BuildWatchJobs)
	s.lose = true
	for i := range gone {
		s.events = append(s.events, fakeWatchEvent{object: BuildWatchObject{Token: gone[i].Labels[rigLabel], Job: &gone[i], Version: strconv.Itoa(len(s.events) + 1)}, deleted: true})
	}
	last := len(s.events)
	s.expiresBefore = last
	w.notify()
	w.mu.Unlock()
	w.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == before.lists+1 && s.active == 1 })
	if opened := w.streamState(BuildWatchJobs).starts[len(before.starts):]; !slices.Equal(opened, []int{before.ack, last}) {
		t.Fatalf("control: after the lost connection the manager's Job watch opened at %v; want %v", opened, []int{before.ack, last})
	}
	if c := cached(); len(c) != 2 || len(c[token]) != 1 || !c[token][uid].Complete || len(c[r.token(inventory)]) != 1 {
		t.Fatalf("after a relist that lacks the finished run's Jobs and the read run's completed plan Job, deleted while the cursor expired, the watch caches %+v; want only the read run's plan completion and its inventory Job, which the relist holds", c)
	}
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("the read run after that relist: state %v (%s), %d parts, losses %+v; want the plan's result read and its parts started",
			read.State, read.Reason, len(r.jobsOf(BuildRolePart)), r.jr.kinds(BuildJobLost))
	}
}

func TestBotWakeNeverWaitsAndLeavesOneStep(t *testing.T) {
	t.Parallel()
	var b Bot
	for range 3 {
		b.Wake()
	}
	if len(b.wake) != 1 {
		t.Fatalf("three wakes with no step between them left %d steps due; want one", len(b.wake))
	}
	<-b.wake
	b.Wake()
	if len(b.wake) != 1 {
		t.Fatal("a wake after the step's start left no step due")
	}
}
