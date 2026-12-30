package mergebot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clock"
)

// buildWatched is what Dispatch's watches saw since the process started, and when each run read
// the manager last.
type buildWatched struct {
	// listed counts the manager's snapshots: a run reads the manager once after each.
	listed int
	// tokens are the run tokens of the runs that this process reads.
	tokens map[string]bool
	// changed holds each token whose Job or pod changed after its run's last manager read.
	changed map[string]bool
	worker  map[string]*buildSeen
	reads   map[string]buildReadMark
}

// buildSeen is the worker's copies of one run token's Job and their pods, by UID, as the watch
// saw them last. A pod's end stays after a later state that is not an end, and after its delete.
type buildSeen struct {
	jobs map[string]BuildJob
	pods map[string]BuildPod
}

type buildReadMark struct {
	listed int
	again  time.Time
}

func buildRunKey(repo string, staging uuid.UUID, push int) string {
	return fmt.Sprintf("%s/%s/%d", repo, staging, push)
}

func (t *BuildTester) clock() clock.Clock {
	if t.Clock != nil {
		return t.Clock
	}
	return clock.Real()
}

func (t *BuildTester) watchedLocked() *buildWatched {
	if t.watched.tokens == nil {
		t.watched = buildWatched{tokens: map[string]bool{}, changed: map[string]bool{},
			worker: map[string]*buildSeen{}, reads: map[string]buildReadMark{}}
	}
	return &t.watched
}

// Watch keeps a watch open on Dispatch's Jobs on the manager, and on their copies and pods on the
// worker, until ctx ends. Each change of a Job or pod of a run that Dispatch reads calls wake.
// After a lost connection, a watch reads its objects once and opens again.
func (t *BuildTester) Watch(ctx context.Context, wake func()) {
	query := func(resource string) BuildWatchQuery {
		return BuildWatchQuery{Resource: resource, Label: t.Settings.TokenLabel}
	}
	var wg sync.WaitGroup
	wg.Go(func() { t.keepWatch(ctx, "manager", t.Manager, query(BuildWatchJobs), wake) })
	wg.Go(func() { t.keepWatch(ctx, t.Settings.Worker, t.Worker, query(BuildWatchJobs), wake) })
	wg.Go(func() { t.keepWatch(ctx, t.Settings.Worker, t.Worker, query(BuildWatchPods), wake) })
	wg.Wait()
}

// buildWatchWait is the wait before the next read of a watch whose last read failed or whose
// connection gave nothing: it grows from one second to one minute.
func buildWatchWait(last time.Duration) time.Duration {
	return min(max(2*last, time.Second), time.Minute)
}

func (t *BuildTester) keepWatch(ctx context.Context, cluster string, source BuildWatchSource, q BuildWatchQuery, wake func()) {
	manager := cluster == "manager"
	var wait time.Duration
	for {
		if wait > 0 && t.clock().Sleep(ctx, wait) != nil {
			return
		}
		batch, err := source.ListWatch(ctx, q)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.log().Warn("merge bot: the build-service watch cannot read its objects", "cluster", cluster, "resource", q.Resource, "error", err)
			wait = buildWatchWait(wait)
			continue
		}
		t.observe(q.Resource, manager, batch, wake)
		delivered := false
		err = source.Watch(ctx, q, batch.Version, func(b BuildWatchBatch) error {
			delivered = true
			t.observe(q.Resource, manager, b, wake)
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, ErrBuildWatchExpired) {
			t.log().Warn("merge bot: the build-service watch lost its connection", "cluster", cluster, "resource", q.Resource, "error", err)
		}
		if delivered {
			wait = 0
		} else {
			wait = buildWatchWait(wait)
		}
	}
}

func (t *BuildTester) observe(resource string, manager bool, batch BuildWatchBatch, wake func()) {
	t.mu.Lock()
	w := t.watchedLocked()
	changed := manager && batch.Snapshot
	if changed {
		w.listed++
	}
	for _, o := range batch.Objects {
		if o.Token == "" {
			continue
		}
		if !manager {
			w.see(resource, o)
		}
		if w.tokens[o.Token] {
			w.changed[o.Token], changed = true, true
		}
	}
	t.mu.Unlock()
	if changed && wake != nil {
		wake()
	}
}

func (w *buildWatched) see(resource string, o BuildWatchObject) {
	seen := w.worker[o.Token]
	if seen == nil {
		seen = &buildSeen{jobs: map[string]BuildJob{}, pods: map[string]BuildPod{}}
		w.worker[o.Token] = seen
	}
	gone := o.Deleted && !w.tokens[o.Token]
	switch {
	case resource == BuildWatchJobs && o.Job != nil && o.Job.UID != "":
		if gone {
			delete(seen.jobs, o.Job.UID)
		} else {
			seen.jobs[o.Job.UID] = *o.Job
		}
	case resource == BuildWatchPods && o.Pod != nil && o.Pod.UID != "":
		old, known := seen.pods[o.Pod.UID]
		switch {
		case gone:
			delete(seen.pods, o.Pod.UID)
		case !known || !old.terminal() || o.Pod.terminal():
			seen.pods[o.Pod.UID] = *o.Pod
		}
	}
	if len(seen.jobs) == 0 && len(seen.pods) == 0 {
		delete(w.worker, o.Token)
	}
}

// track notes the run's tokens as ones this process reads, so their changes wake the bot.
func (t *BuildTester) track(run buildRunState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	for _, j := range run.jobs {
		if j.token != "" {
			w.tokens[j.token] = true
		}
	}
}

func (t *BuildTester) trackToken(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.watchedLocked().tokens[token] = true
}

// forget drops what the watches keep of a run that has its result.
func (t *BuildTester) forget(key string, run buildRunState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	delete(w.reads, key)
	for _, j := range run.jobs {
		delete(w.tokens, j.token)
		delete(w.changed, j.token)
		delete(w.worker, j.token)
	}
}

// due says whether the run reads the manager now: on its first read in this process, after a new
// snapshot of the manager, after a change of one of its Jobs or pods, or after the stored time that
// its last read gave. A run that reads takes its changes.
func (t *BuildTester) due(key string, run buildRunState, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	mark, read := w.reads[key]
	due := !read || mark.listed < w.listed || !mark.again.IsZero() && now.After(mark.again)
	for _, j := range run.jobs {
		due = due || w.changed[j.token]
	}
	if !due {
		return false
	}
	for _, j := range run.jobs {
		delete(w.changed, j.token)
	}
	w.reads[key] = buildReadMark{listed: w.listed}
	return true
}

func (t *BuildTester) readAgainAt(key string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.watchedLocked().reads[key].again
}

func (t *BuildTester) setReadAgainAt(key string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	if mark, ok := w.reads[key]; ok {
		mark.again = at
		w.reads[key] = mark
	}
}

// recordWorker writes to the journal each copy of the run's Jobs and each pod that the worker's
// watches saw and the journal does not hold: a pod once when Dispatch first sees it, and once at
// its end.
func (t *BuildTester) recordWorker(ctx context.Context, s Staging, push int, run buildRunState) (bool, error) {
	worker := t.Settings.Worker
	moved := false
	for _, name := range run.order {
		j := run.jobs[name]
		t.mu.Lock()
		var jobs []BuildJob
		var pods []BuildPod
		if seen := t.watchedLocked().worker[j.token]; seen != nil {
			jobs = slices.SortedFunc(maps.Values(seen.jobs), func(a, b BuildJob) int { return strings.Compare(a.UID, b.UID) })
			pods = slices.SortedFunc(maps.Values(seen.pods), func(a, b BuildPod) int { return strings.Compare(a.UID, b.UID) })
		}
		t.mu.Unlock()
		for _, job := range jobs {
			if _, recorded := j.workerJobs[worker][job.UID]; recorded {
				continue
			}
			if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobWorker, Job: j.name, Worker: worker, Name: job.Name, UID: job.UID}); err != nil {
				return moved, err
			}
			moved = true
		}
		for _, pod := range pods {
			kind := BuildPodSeen
			if pod.terminal() {
				kind = BuildPodEnd
			}
			recorded := false
			for _, old := range j.workerPods[worker] {
				if old.UID == pod.UID {
					recorded = old.ended || kind == BuildPodSeen
				}
			}
			if recorded {
				continue
			}
			if err := t.append(ctx, s, push, BuildEvent{Kind: kind, Job: j.name, Worker: worker, Pod: &pod}); err != nil {
				return moved, err
			}
			moved = true
		}
	}
	return moved, nil
}
