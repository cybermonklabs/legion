package mergebot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// settle reads until the run's own creates and changes are read, and gives the manager's reads so far.
func (r *buildRig) settle() int {
	r.t.Helper()
	for range 3 {
		r.read()
	}
	return r.mgr.managerReads()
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
	created := r.jobEvent(plan, BuildJobCreated).At
	r.now = created.Add(r.tester.Settings.AdmitLimit - time.Minute)
	read := r.read()
	if read.State != BuildPending || r.mgr.managerReads() != reads || !read.ReadAgainAt.Equal(created.Add(r.tester.Settings.AdmitLimit)) {
		t.Fatalf("a Job waiting for admission: state %v, %d manager reads, read again at %v; want no read until %v",
			read.State, r.mgr.managerReads()-reads, read.ReadAgainAt, created.Add(r.tester.Settings.AdmitLimit))
	}
	r.admit(plan)
	if read := r.read(); r.mgr.managerReads() == reads || len(r.jr.kinds(BuildJobAdmitted)) != 1 {
		t.Fatalf("the admission's change: state %v, %d manager reads, admissions %v; want it read and recorded", read.State, r.mgr.managerReads()-reads, r.jr.kinds(BuildJobAdmitted))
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

func TestBuildWatchKeepsTheWorkerApartFromTheManagerWhatEverItsName(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.settle()
	plan := r.jobsOf(BuildRolePlan)[0]
	r.restart(func(tester *BuildTester) { tester.Settings.Worker = "manager" })
	end := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "uid-worker", Phase: "Succeeded", Ended: []BuildContainerEnd{{Name: "test"}}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(plan), Pod: &end}, false)
	r.read()
	if ends := r.jr.kinds(BuildPodEnd); len(ends) != 1 || ends[0].Worker != "manager" {
		t.Fatalf("a pod end on a worker named manager: journaled %+v; want it under that worker", ends)
	}
}

func TestBuildWatchRetriesWithGrowingWaits(t *testing.T) {
	t.Parallel()
	unreachable := errors.New("the manager's API server is unreachable")
	for _, tc := range []struct {
		name string
		fail func(*fakeWatchStream)
	}{
		{"failed_read", func(s *fakeWatchStream) { s.listErrors = []error{unreachable, unreachable, unreachable} }},
		{"watch_ends_with_nothing", func(s *fakeWatchStream) { s.endEmpty = 3 }},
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
			for i, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
				fake.AwaitArmedAt(t, "the wait before the next read", fake.Now().Add(wait))
				if lists := r.mgr.streamState(BuildWatchJobs).lists - listed; lists != i+1 {
					t.Fatalf("before wait %d the manager was listed %d times; want %d", i+1, lists, i+1)
				}
				fake.Advance(wait)
			}
			r.mgr.await(t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.lists == listed+4 && s.active == 1 })
		})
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
