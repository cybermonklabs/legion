package mergebot

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestMergeBotBuildWatchRecordsDeletedPart(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigSecondWorker)
	job := part.terminalJobBatch("finished/job")
	pod := r.publish(part, r.partObjects(1, 0, nil))

	r.showWorkerObjects(part, pod)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, job)
	r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("finished/pod", pod))
	r.removeWorkerObjects(part)
	r.completeManagerJob(part)

	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchRefusesChangedAdmission(t *testing.T) {
	for _, worker := range []string{rigSecondWorker, rigWorker} {
		t.Run(worker, func(t *testing.T) {
			r := newBuildWatchRig(t)
			part := r.toWatchedPart(rigWorker)
			pod := r.publish(part, r.partObjects(1, 0, nil))
			r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
			r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("pod/terminal", pod))
			if got := r.read(); got.State != BuildPending {
				t.Fatalf("before re-admission: %+v, want pending", got)
			}
			r.mgr.edit(part.job.Name, func(j *fakeBuildJob) {
				j.workload.Cluster = worker
				if worker == rigWorker {
					j.workload.AdmittedAt = j.workload.AdmittedAt.Add(time.Second)
				}
				j.job.Complete = true
			})
			wantNoResult(t, r.read(), "admission changed")
		})
	}
}

func TestMergeBotBuildWatchRejectsUnknownAdmittedWorker(t *testing.T) {
	r := newBuildWatchRig(t)
	r.toWatchedPart("unconfigured-worker")

	wantNoResult(t, r.read(), `no endpoint for worker "unconfigured-worker"`)
}

func TestMergeBotBuildWatchRejectsAnotherJobNameForRunToken(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	other := part
	other.job.Name = "another-worker-job"
	other.job.UID = "another-worker-job-uid"
	pod := r.publish(other, r.partObjects(1, 0, nil))
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, other.terminalJobBatch("other/job"))
	r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("other/pod", pod))
	r.completeManagerJob(part)

	wantNoResult(t, r.read(), "a worker Job with the run token has another name")
}

func TestMergeBotBuildWatchRejectsMultipleUIDsForSameJobName(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	pod := r.publish(part, r.partObjects(1, 0, nil))
	jobs := r.stream(part, BuildWatchJobs, "list-jobs-1")
	jobs.deliver(t, part.terminalJobBatch("first/job"))
	other := part
	other.job.UID = "another-worker-job-uid"
	jobs.deliver(t, other.terminalJobBatch("second/job"))
	r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("first/pod", pod))
	r.completeManagerJob(part)

	wantNoResult(t, r.read(), "more than one worker Job UID carried the run token")
}

type watchFaultJournal struct {
	BuildJournal
	appendEvent func(context.Context, BuildEvent) error
}

func (j watchFaultJournal) AppendBuildEvent(ctx context.Context, event BuildEvent) error {
	return j.appendEvent(ctx, event)
}

func TestMergeBotBuildWatchRequiresDurableBaseline(t *testing.T) {
	for _, step := range []string{"list", "journal"} {
		t.Run(step, func(t *testing.T) {
			r := newBuildWatchRig(t)
			defer r.tester.stopWorkerWatches(r.s, r.push.N)
			unavailable := errors.New("the Pod watch baseline is unavailable")
			if step == "list" {
				r.watch.listError = func(q BuildWatchQuery) error {
					if q.Cluster == rigSecondWorker && q.Resource == BuildWatchPods {
						return unavailable
					}
					return nil
				}
			} else {
				r.tester.Journal = watchFaultJournal{BuildJournal: r.jr, appendEvent: func(ctx context.Context, e BuildEvent) error {
					if e.Kind == BuildWorkerWatch && e.Worker == rigSecondWorker && e.WatchResource == BuildWatchPods {
						return unavailable
					}
					return r.jr.AppendBuildEvent(ctx, e)
				}}
			}
			r.read()
			r.mgr.mu.Lock()
			defer r.mgr.mu.Unlock()
			if len(r.mgr.creates) != 0 {
				t.Fatalf("manager creates %v after %s failed, want none before a durable baseline", r.mgr.creates, step)
			}
		})
	}
}

func TestMergeBotBuildWatchRecoversCommittedCursorAfterLostReply(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	first := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	terminal := part.podBatch("pod/committed", pod)
	lostReply := errors.New("journal committed but the reply was lost")
	var once sync.Once
	r.tester.Journal = watchFaultJournal{BuildJournal: r.jr, appendEvent: func(ctx context.Context, e BuildEvent) error {
		err := r.jr.AppendBuildEvent(ctx, e)
		if err == nil && e.Kind == BuildWorkerWatch && e.Watch != nil && e.Watch.Version == terminal.Version {
			once.Do(func() { err = lostReply })
		}
		return err
	}}
	if err := first.deliverResult(t, terminal); !errors.Is(err, lostReply) {
		t.Fatalf("terminal insert returned %v, want the lost reply", err)
	}
	resumed := r.stream(part, BuildWatchPods, terminal.Version)
	resumed.deliver(t, terminal)
	r.wantOneRecordedPodVersion(part, terminal)
	r.completeManagerJob(part)
	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchReplaysObservationAfterCommitFailure(t *testing.T) {
	r := newBuildWatchRig(t)
	const terminalVersion = "pod/uncommitted"
	unavailable := errors.New("journal refused the terminal observation before committing")
	var once sync.Once
	r.tester.Journal = watchFaultJournal{BuildJournal: r.jr, appendEvent: func(ctx context.Context, e BuildEvent) error {
		if e.Kind == BuildWorkerWatch && e.Watch != nil && e.Watch.Version == terminalVersion {
			var err error
			once.Do(func() { err = unavailable })
			if err != nil {
				return err
			}
		}
		return r.jr.AppendBuildEvent(ctx, e)
	}}

	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	first := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	running := pod
	running.Phase, running.Ended = "Running", nil
	first.deliver(t, part.podBatch("pod/running", running))
	terminal := part.podBatch(terminalVersion, pod)
	if err := first.deliverResult(t, terminal); !errors.Is(err, unavailable) {
		t.Fatalf("terminal insert returned %v, want the commit failure", err)
	}

	resumed := r.stream(part, BuildWatchPods, "pod/running")
	resumed.deliver(t, terminal)
	r.wantOneRecordedPodVersion(part, terminal)
	r.completeManagerJob(part)
	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchRejectsReplacedWorkerJob(t *testing.T) {
	for _, changed := range []string{"uid", "token"} {
		t.Run(changed, func(t *testing.T) {
			r := newBuildWatchRig(t)
			part := r.toWatchedPart(rigWorker)
			pod := r.publish(part, r.partObjects(1, 0, nil))
			r.showWorkerObjects(part, pod)
			r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("finished/job"))
			r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("finished/pod", pod))
			if got := r.read(); got.State != BuildPending {
				t.Fatalf("before replacing the live worker Job: %+v, want pending", got)
			}

			replacement := part
			switch changed {
			case "uid":
				replacement.job.UID = "replacement-job"
			case "token":
				replacement.job.Labels = map[string]string{rigLabel: "another-token"}
			}
			r.showWorkerObjects(replacement, pod)
			r.completeManagerJob(part)

			wantNoResult(t, r.read(), "the worker's copy of the Job no longer matches its observed UID and token")
		})
	}
}

func TestMergeBotBuildWatchResumesWithoutDoubleCredit(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	first := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	terminal := part.podBatch("pod/z-terminal", pod)
	first.deliver(t, terminal)
	r.wantOneRecordedPodVersion(part, terminal)

	first.disconnect(t, io.EOF)
	resumed := r.stream(part, BuildWatchPods, terminal.Version)
	resumed.deliver(t, terminal)
	r.wantOneRecordedPodVersion(part, terminal)

	r.completeManagerJob(part)
	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchKeepsTerminalPodAfterLaterRunningObservation(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	pods := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	pods.deliver(t, part.podBatch("pod/terminal", pod))
	running := pod
	running.Phase, running.Ended = "Running", nil
	later := part.podBatch("pod/later", running)
	pods.deliver(t, later)
	r.wantOneRecordedPodVersion(part, later)
	r.completeManagerJob(part)

	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchWaitsForTerminalPodOwnedByWorkerJob(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	pods := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	foreign := pod
	foreign.Name, foreign.UID, foreign.OwnerUID = "foreign-pod", "foreign-pod-uid", "foreign-job-uid"
	if err := r.tester.append(r.ctx, r.s, r.push.N, BuildEvent{Kind: BuildPodEnd, Job: part.key, Pod: &foreign}); err != nil {
		t.Fatal(err)
	}

	r.mgr.edit(part.job.Name, func(j *fakeBuildJob) {
		j.job.Complete, j.job.CompletedAt = true, r.now.Add(time.Second)
	})
	if got := r.read(); got.State != BuildPending || len(got.Evidence) != 0 {
		t.Fatalf("manager completed with only a foreign pod's end recorded: %+v, want pending", got)
	}
	pods.deliver(t, part.podBatch("pod/owned-terminal", pod))
	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchReplaysAfterDispatchRestart(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	pod := r.publish(part, r.partObjects(1, 0, nil))
	running := pod
	running.Phase, running.Ended = "Running", nil
	r.stream(part, BuildWatchPods, "list-pods-1").deliver(t, part.podBatch("pod/running", running))

	previous := r.tester
	previous.stopWorkerWatches(r.s, r.push.N)
	r.tester = &BuildTester{Settings: previous.Settings, Manager: r.mgr, Worker: r.wk, Watcher: r.watch, Bucket: r.bkt, Journal: r.jr}
	r.mgr.edit(part.job.Name, func(j *fakeBuildJob) {
		j.job.Complete, j.job.CompletedAt = true, r.now.Add(-time.Minute)
	})
	if got := r.read(); got.State != BuildPending {
		t.Fatalf("first read after Dispatch restarted = %+v, want pending while the watch replays", got)
	}
	r.stream(part, BuildWatchPods, "pod/running").deliver(t, part.podBatch("pod/terminal", pod))
	r.wantPassed(part, pod)
}

func TestMergeBotBuildWatchRelistsExpiredHistory(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	r.stream(part, BuildWatchJobs, "list-jobs-1").deliver(t, part.terminalJobBatch("job/terminal"))
	first := r.stream(part, BuildWatchPods, "list-pods-1")
	pod := r.publish(part, r.partObjects(1, 0, nil))
	running := pod
	running.Phase, running.Ended = "Running", nil
	first.deliver(t, part.podBatch("pod/running", running))

	r.showWorkerObjects(part, pod)
	r.removeWorkerObjects(part)
	first.disconnect(t, ErrBuildWatchExpired)
	resumed := r.stream(part, BuildWatchPods, "list-pods-2")
	if got := len(r.watch.listCalls(part.query(BuildWatchPods))); got != 2 {
		t.Fatalf("pod LIST calls after HTTP 410 = %d, want initial list and a fresh snapshot", got)
	}
	resumed.deliver(t, BuildWatchBatch{Version: "pod/bookmark-after-relist"})
	r.completeManagerJob(part)

	if got := r.read(); got.State != BuildNoResult || len(got.Evidence) != 0 {
		t.Fatalf("expired watch with no terminal pod evidence = %+v, want no result", got)
	}
}

func TestMergeBotBuildWatchRejectsOldPushReplay(t *testing.T) {
	for _, stale := range []string{"job token", "pod token", "pod owner", "old objects alongside current evidence"} {
		t.Run(stale, func(t *testing.T) {
			r := newBuildWatchRig(t)
			old := r.toWatchedPart(rigWorker)
			oldPod := r.publish(old, r.partObjects(1, 0, nil))
			oldJobBatch := old.terminalJobBatch("old/job-terminal")
			oldPodBatch := old.podBatch("old/pod-terminal", oldPod)
			r.stream(old, BuildWatchJobs, "list-jobs-1").deliver(t, oldJobBatch)
			r.stream(old, BuildWatchPods, "list-pods-1").deliver(t, oldPodBatch)
			r.completeManagerJob(old)
			r.wantPassed(old, oldPod)

			r.push.N++
			r.push.Ref = "automation/merge-bot-build/x/2"
			current := r.toWatchedPart(rigWorker)
			currentPod := r.publish(current, r.partObjects(1, 0, nil))
			if current.key == old.key || current.token == old.token || current.job.UID == old.job.UID || currentPod.UID == oldPod.UID {
				t.Fatalf("pushes must have distinct Job, token and Pod identities: old %+v/%s, current %+v/%s", old, oldPod.UID, current, currentPod.UID)
			}

			job := current.terminalJobBatch("current/job-terminal")
			pod := current.podBatch("current/pod-terminal", currentPod)
			jobs := r.stream(current, BuildWatchJobs, "list-jobs-1")
			pods := r.stream(current, BuildWatchPods, "list-pods-1")
			switch stale {
			case "job token":
				job.Objects[0].Token = old.token
				job.Objects[0].Job.Labels = map[string]string{rigLabel: old.token}
			case "pod token":
				pod.Objects[0].Token = old.token
			case "pod owner":
				pod.Objects[0].Pod.OwnerUID = old.job.UID
			case "old objects alongside current evidence":
				jobs.deliver(t, oldJobBatch)
				pods.deliver(t, oldPodBatch)
			}
			jobs.deliver(t, job)
			pods.deliver(t, pod)
			r.completeManagerJob(current)
			if stale == "old objects alongside current evidence" {
				r.wantPassed(current, currentPod)
				return
			}

			got := r.read()
			wantNoResult(t, got, fmt.Sprintf("the one-shot claim names pod %s, which Dispatch did not see on the worker", currentPod.Name))
			if len(got.Evidence) != 0 {
				t.Fatalf("push %d after replay from push %d gave evidence %+v, want none", r.push.N, r.push.N-1, got.Evidence)
			}
		})
	}
}

const buildWatchTestTimeout = 10 * time.Second

type buildWatchRig struct {
	*buildRig
	ctx   context.Context
	watch *fakeBuildWatchSource
}

func newBuildWatchRig(t *testing.T) *buildWatchRig {
	t.Helper()
	r := newBuildRig(t)
	r.tester.Settings.Parts = 1
	ctx, cancel := context.WithTimeout(t.Context(), buildWatchTestTimeout)
	t.Cleanup(cancel)
	watch := &fakeBuildWatchSource{
		ctx: ctx, manager: r.mgr,
		lists:  make(map[BuildWatchQuery][]int),
		starts: make(map[BuildWatchQuery]chan *buildWatchStream),
	}
	r.tester.Watcher = watch
	return &buildWatchRig{buildRig: r, ctx: ctx, watch: watch}
}

func (r *buildWatchRig) read() BuildRead {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	read, err := r.tester.Read(r.ctx, r.s, r.push, r.now)
	if err != nil {
		r.t.Fatalf("read push %d: %v", r.push.N, err)
	}
	return read
}

type watchedBuildAttempt struct {
	key, token, cluster string
	job                 BuildJob
}

func (a watchedBuildAttempt) query(resource string) BuildWatchQuery {
	return BuildWatchQuery{Cluster: a.cluster, Resource: resource, Label: rigLabel, Token: a.token}
}

func (a watchedBuildAttempt) terminalJobBatch(version string) BuildWatchBatch {
	a.job.Complete = true
	return BuildWatchBatch{Version: version, Objects: []BuildWatchObject{{Version: version, Token: a.token, Job: &a.job}}}
}

func (a watchedBuildAttempt) podBatch(version string, pod BuildPod) BuildWatchBatch {
	return BuildWatchBatch{Version: version, Objects: []BuildWatchObject{{Version: version, Token: a.token, Pod: &pod}}}
}

func (r *buildWatchRig) launched(role, cluster string) watchedBuildAttempt {
	r.t.Helper()
	keys := r.jobsOf(role)
	if len(keys) != 1 {
		r.t.Fatalf("push %d has %d %s Job intents, want one", r.push.N, len(keys), role)
	}
	key := keys[0]
	name, token := r.jobName(key), r.token(key)
	r.mgr.mu.Lock()
	createIndex := slices.Index(r.mgr.creates, name)
	r.mgr.mu.Unlock()
	if createIndex < 0 || token == "" {
		r.t.Fatalf("%s Job %q needs a manager create and a token, got name %q and token %q", role, key, name, token)
	}
	for _, worker := range []string{rigWorker, rigSecondWorker} {
		for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
			q := BuildWatchQuery{Cluster: worker, Resource: resource, Label: rigLabel, Token: token}
			if calls := r.watch.listCalls(q); len(calls) == 0 || calls[0] > createIndex {
				r.t.Fatalf("push %d %s Job: want token-filtered LIST of %s on %s before manager create %d, got LIST at create counts %v", r.push.N, role, resource, worker, createIndex+1, calls)
			}
		}
	}
	r.mgr.edit(name, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: cluster}
	})
	return watchedBuildAttempt{
		key: key, token: token, cluster: cluster,
		job: BuildJob{Name: name, UID: "worker-" + name, Labels: map[string]string{rigLabel: token}, CreatedAt: r.now},
	}
}

func (r *buildWatchRig) toWatchedPart(cluster string) watchedBuildAttempt {
	r.t.Helper()
	if got := r.read(); got.State != BuildPending {
		r.t.Fatalf("launch plan: %+v, want pending", got)
	}
	plan := r.launched(BuildRolePlan, rigWorker)
	pod := r.publish(plan, r.planObjects())
	r.stream(plan, BuildWatchJobs, "list-jobs-1").deliver(r.t, plan.terminalJobBatch("plan/job-terminal"))
	r.stream(plan, BuildWatchPods, "list-pods-1").deliver(r.t, plan.podBatch("plan/pod-terminal", pod))
	r.completeManagerJob(plan)
	if got := r.read(); got.State != BuildPending {
		r.t.Fatalf("launch part after watched plan: %+v, want pending", got)
	}
	return r.launched(BuildRolePart, cluster)
}

func (r *buildWatchRig) publish(a watchedBuildAttempt, objects map[string][]byte) BuildPod {
	pod := BuildPod{Name: a.job.Name + "-pod", UID: a.job.UID + "-pod", OwnerUID: a.job.UID, Phase: "Succeeded"}
	manifest := buildManifest{Pod: pod.Name, PodUID: pod.UID, JobUID: pod.OwnerUID, Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256}
	for _, name := range slices.Sorted(maps.Keys(objects)) {
		data := objects[name]
		generation := r.bkt.write(r.tester.Settings.object(a.key, name), data)
		manifest.Objects = append(manifest.Objects, buildManifestObject{
			Name: name, Generation: generation, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		})
	}
	data := mustJSON(manifest)
	r.bkt.write(r.tester.Settings.object(a.key, BuildManifestObject), data)
	r.bkt.write(r.tester.Settings.object(a.key, BuildClaimObject), []byte(pod.Name+" "+r.now.Format(time.RFC3339)))
	pod.Ended = []BuildContainerEnd{{Name: buildTestContainer, Message: fmt.Sprintf("LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=%x\n", sha256.Sum256(data))}}
	return pod
}

func (r *buildWatchRig) showWorkerObjects(a watchedBuildAttempt, pod BuildPod) {
	r.wk.mu.Lock()
	defer r.wk.mu.Unlock()
	job := a.job
	job.Complete = true
	r.wk.copies[a.cluster+"/"+job.Name] = job
	r.wk.pods[job.UID] = []BuildPod{pod}
}

func (r *buildWatchRig) removeWorkerObjects(a watchedBuildAttempt) {
	r.wk.mu.Lock()
	defer r.wk.mu.Unlock()
	delete(r.wk.copies, a.cluster+"/"+a.job.Name)
	delete(r.wk.pods, a.job.UID)
}

func (r *buildWatchRig) completeManagerJob(a watchedBuildAttempt) {
	r.mgr.edit(a.job.Name, func(j *fakeBuildJob) { j.job.Complete = true })
}

func (r *buildWatchRig) wantPassed(part watchedBuildAttempt, pod BuildPod) {
	r.t.Helper()
	got := r.read()
	if got.State != BuildPassed || len(got.Evidence) != 2 {
		r.t.Fatalf("push %d result = %+v, want a pass backed by plan and part evidence", r.push.N, got)
	}
	evidence := got.Evidence[1]
	if evidence.Job != part.key || evidence.GroupExit != "0 0" || len(evidence.Objects) != 3 ||
		pod.Ended[0].Message != fmt.Sprintf("LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=%s\n", evidence.Digest) {
		r.t.Fatalf("part evidence = %+v, want %s's passing artifacts and the watched pod's digest", evidence, part.key)
	}
}

func (r *buildWatchRig) wantOneRecordedPodVersion(part watchedBuildAttempt, batch BuildWatchBatch) {
	r.t.Helper()
	events, err := r.jr.BuildEvents(r.ctx, r.s.Repo, r.s.ID, r.push.N)
	if err != nil {
		r.t.Fatal(err)
	}
	object := batch.Objects[0]
	count, recordedCursor := 0, false
	for _, row := range events {
		if row.Job != part.key || row.Worker != part.cluster || row.WatchResource != BuildWatchPods || row.Watch == nil {
			continue
		}
		for _, obj := range row.Watch.Objects {
			if obj.Version == object.Version && obj.Pod != nil && obj.Pod.UID == object.Pod.UID {
				count++
				recordedCursor = recordedCursor || row.Watch.Version == batch.Version
			}
		}
	}
	if count != 1 || !recordedCursor {
		r.t.Fatalf("journal recorded pod %s at resourceVersion %q %d times (cursor recorded: %t), want one observation with that cursor", object.Pod.UID, batch.Version, count, recordedCursor)
	}
}

type fakeBuildWatchSource struct {
	ctx       context.Context
	manager   *fakeManager
	mu        sync.Mutex
	lists     map[BuildWatchQuery][]int
	starts    map[BuildWatchQuery]chan *buildWatchStream
	listError func(BuildWatchQuery) error
}

func (w *fakeBuildWatchSource) Clusters() []string { return []string{rigWorker, rigSecondWorker} }

func (w *fakeBuildWatchSource) ListWatch(_ context.Context, query BuildWatchQuery) (BuildWatchBatch, error) {
	w.manager.mu.Lock()
	creates := len(w.manager.creates)
	w.manager.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lists[query] = append(w.lists[query], creates)
	if w.listError != nil {
		if err := w.listError(query); err != nil {
			return BuildWatchBatch{}, err
		}
	}
	return BuildWatchBatch{Version: fmt.Sprintf("list-%s-%d", query.Resource, len(w.lists[query]))}, nil
}

func (w *fakeBuildWatchSource) listCalls(query BuildWatchQuery) []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.lists[query])
}

func (w *fakeBuildWatchSource) watchStarts(query BuildWatchQuery) chan *buildWatchStream {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.starts[query] == nil {
		w.starts[query] = make(chan *buildWatchStream, 4)
	}
	return w.starts[query]
}

func (w *fakeBuildWatchSource) Watch(ctx context.Context, query BuildWatchQuery, version string, consume func(BuildWatchBatch) error) error {
	stream := &buildWatchStream{ctx: w.ctx, query: query, version: version, input: make(chan buildWatchInput)}
	select {
	case w.watchStarts(query) <- stream:
	case <-ctx.Done():
		return ctx.Err()
	case <-w.ctx.Done():
		return w.ctx.Err()
	}
	for {
		select {
		case input := <-stream.input:
			if input.disconnect != nil {
				return input.disconnect
			}
			err := consume(input.batch)
			input.ack <- err
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return w.ctx.Err()
		}
	}
}

func (r *buildWatchRig) stream(a watchedBuildAttempt, resource, wantVersion string) *buildWatchStream {
	r.t.Helper()
	query := a.query(resource)
	select {
	case stream := <-r.watch.watchStarts(query):
		if stream.version != wantVersion {
			r.t.Fatalf("WATCH %+v began at %q, want %q", query, stream.version, wantVersion)
		}
		return stream
	case <-r.ctx.Done():
		r.t.Fatalf("waiting for WATCH %+v at %q: %v", query, wantVersion, r.ctx.Err())
		return nil
	}
}

type buildWatchStream struct {
	ctx     context.Context
	query   BuildWatchQuery
	version string
	input   chan buildWatchInput
}

type buildWatchInput struct {
	batch      BuildWatchBatch
	ack        chan error
	disconnect error
}

func (s *buildWatchStream) deliver(t *testing.T, batch BuildWatchBatch) {
	t.Helper()
	if err := s.deliverResult(t, batch); err != nil {
		t.Fatalf("WATCH %+v rejected callback at %q: %v", s.query, batch.Version, err)
	}
}

func (s *buildWatchStream) deliverResult(t *testing.T, batch BuildWatchBatch) error {
	t.Helper()
	ack := make(chan error, 1)
	s.send(t, buildWatchInput{batch: batch, ack: ack})
	select {
	case err := <-ack:
		return err
	case <-s.ctx.Done():
		t.Fatalf("waiting for WATCH %+v callback at %q: %v", s.query, batch.Version, s.ctx.Err())
		return nil
	}
}

func (s *buildWatchStream) disconnect(t *testing.T, err error) {
	t.Helper()
	s.send(t, buildWatchInput{disconnect: err})
}

func (s *buildWatchStream) send(t *testing.T, input buildWatchInput) {
	t.Helper()
	select {
	case s.input <- input:
	case <-s.ctx.Done():
		t.Fatalf("sending to WATCH %+v: %v", s.query, s.ctx.Err())
	}
}
