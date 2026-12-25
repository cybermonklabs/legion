package mergebot

import (
	"context"
	"errors"
	"testing"
)

func TestBuildWatchFoldKeepsTheCurrentIntentToken(t *testing.T) {
	const key = "mbb-plan-p1"
	const worker = "worker-one"
	observation := func(token, cursor string) BuildEvent {
		pod := &BuildPod{UID: "pod-" + token, OwnerUID: "job-" + token, Phase: "Succeeded"}
		return BuildEvent{Kind: BuildWorkerWatch, Job: key, Token: token, Worker: worker, WatchResource: BuildWatchPods,
			Watch: &BuildWatchBatch{Version: cursor, Objects: []BuildWatchObject{{Version: cursor, Token: token, Pod: pod}}}}
	}
	run := foldBuildEvents([]BuildEvent{
		{Kind: BuildJobIntent, Job: key, Token: "current", Role: BuildRolePart, Part: 1},
		observation("current", "current-cursor"),
		observation("stale", "other-cursor"),
	})
	state := run.jobs[key].watches[buildWatchKey{worker, BuildWatchPods}]
	if state.cursor != "current-cursor" || len(state.objects) != 1 || state.objects["pod-current"].Pod == nil {
		t.Fatalf("watch state cursor=%q objects=%v, want only the current intent's observation", state.cursor, state.objects)
	}
}

type buildCleanupReadFailure struct {
	BuildManager
	name string
}

func (m buildCleanupReadFailure) GetJob(ctx context.Context, name string) (BuildJob, bool, error) {
	if name == m.name {
		return BuildJob{}, false, errors.New("the manager refused the cleanup read")
	}
	return m.BuildManager.GetJob(ctx, name)
}

func TestMergeBotBuildWatchLostRunCanAdvanceWhenCleanupIsUnavailable(t *testing.T) {
	r := newBuildWatchRig(t)
	part := r.toWatchedPart(rigWorker)
	if err := r.tester.append(r.ctx, r.s, r.push.N, BuildEvent{Kind: BuildJobLost, Job: part.key, At: r.now,
		Reason: "the worker watch baseline failed"}); err != nil {
		t.Fatal(err)
	}
	r.tester.Manager = buildCleanupReadFailure{BuildManager: r.mgr, name: part.job.Name}
	r.now = r.now.Add(r.tester.Settings.EndGrace)
	read, err := r.tester.Read(r.ctx, r.s, r.push, r.now)
	if err != nil || read.State != BuildNoResult {
		t.Fatalf("durable loss with unavailable cleanup = %+v, %v, want no result", read, err)
	}
}
