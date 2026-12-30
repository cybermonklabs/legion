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

type buildWatched struct {
	listed  int
	tokens  map[string]bool
	runs    map[string]map[string]bool
	changed map[string]bool
	worker  map[string]map[string]*buildSeen
	reads   map[string]buildReadMark
}

type buildSeen struct {
	jobs map[string]BuildJob
	pods map[string]BuildPod
}

type buildReadMark struct {
	listed int
	again  time.Time
}

type buildObserved struct {
	jobs []BuildJob
	pods []BuildPod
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
		t.watched = buildWatched{tokens: map[string]bool{}, runs: map[string]map[string]bool{}, changed: map[string]bool{},
			worker: map[string]map[string]*buildSeen{}, reads: map[string]buildReadMark{}}
	}
	return &t.watched
}

// Watch keeps a watch open on Dispatch's Jobs on the manager, and on their copies and pods on each
// worker, until ctx ends. Each change of a Job or pod of a run that Dispatch reads calls wake.
// Before the worker watches open, it reads from the journal each run that has no result, so a
// worker's delete of such a run's Job and pods keeps what Dispatch saw of them for the run's read.
// After a lost connection, a watch reads its objects once and opens again after the last change
// it delivered, or after that read where the cluster can no longer resume there. A watch that did
// not open opens again from the same place, with no read.
func (t *BuildTester) Watch(ctx context.Context, wake func()) {
	query := func(resource string) BuildWatchQuery {
		return BuildWatchQuery{Resource: resource, Label: t.Settings.TokenLabel}
	}
	var wg sync.WaitGroup
	wg.Go(func() { t.keepWatch(ctx, "manager", true, t.Manager, query(BuildWatchJobs), wake) })
	if t.restoreRuns(ctx) {
		for _, cluster := range slices.Sorted(maps.Keys(t.Workers)) {
			source := t.Workers[cluster]
			wg.Go(func() { t.keepWatch(ctx, cluster, false, source, query(BuildWatchJobs), wake) })
			wg.Go(func() { t.keepWatch(ctx, cluster, false, source, query(BuildWatchPods), wake) })
		}
	}
	wg.Wait()
}

func (t *BuildTester) restoreRuns(ctx context.Context) bool {
	var wait time.Duration
	for {
		intents, err := t.Journal.UnfinishedBuildIntents(ctx)
		if err == nil {
			t.mu.Lock()
			w := t.watchedLocked()
			for _, e := range intents {
				if e.Token != "" {
					w.trackLocked(buildRunKey(e.Repo, e.Staging, e.Push), e.Token)
				}
			}
			t.mu.Unlock()
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		t.log().Warn("merge bot: the build-service watch cannot read the runs that have no result", "error", err)
		wait = buildWatchWait(wait)
		if t.clock().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

func buildWatchWait(last time.Duration) time.Duration {
	return min(max(2*last, time.Second), time.Minute)
}

func (t *BuildTester) keepWatch(ctx context.Context, cluster string, manager bool, source BuildWatchSource, q BuildWatchQuery, wake func()) {
	var wait time.Duration
	var listed, resume string
	for {
		if wait > 0 && t.clock().Sleep(ctx, wait) != nil {
			return
		}
		if listed == "" {
			batch, err := source.ListWatch(ctx, q)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				t.log().Warn("merge bot: the build-service watch cannot read its objects", "cluster", cluster, "resource", q.Resource, "error", err)
				wait = buildWatchWait(wait)
				continue
			}
			t.observe(cluster, q.Resource, manager, batch, wake)
			listed = batch.Version
			if resume == "" {
				resume = listed
			}
		}
		delivered := false
		consume := func(b BuildWatchBatch) error {
			delivered = true
			if b.Version != "" {
				resume = b.Version
			}
			t.observe(cluster, q.Resource, manager, b, wake)
			return nil
		}
		err := source.Watch(ctx, q, resume, consume)
		if errors.Is(err, ErrBuildWatchExpired) && resume != listed && ctx.Err() == nil {
			resume = listed
			err = source.Watch(ctx, q, resume, consume)
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case errors.Is(err, ErrBuildWatchNotOpened):
			t.log().Warn("merge bot: the build-service watch did not open", "cluster", cluster, "resource", q.Resource, "error", err)
		case errors.Is(err, ErrBuildWatchExpired):
			listed, resume = "", ""
		default:
			listed = ""
			if err != nil && !errors.Is(err, io.EOF) {
				t.log().Warn("merge bot: the build-service watch lost its connection", "cluster", cluster, "resource", q.Resource, "error", err)
			}
		}
		if delivered {
			wait = 0
		} else {
			wait = buildWatchWait(wait)
		}
	}
}

func (t *BuildTester) observe(cluster, resource string, manager bool, batch BuildWatchBatch, wake func()) {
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
			w.see(cluster, resource, o)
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

func (w *buildWatched) see(cluster, resource string, o BuildWatchObject) {
	clusters := w.worker[o.Token]
	if clusters == nil {
		clusters = map[string]*buildSeen{}
		w.worker[o.Token] = clusters
	}
	seen := clusters[cluster]
	if seen == nil {
		seen = &buildSeen{jobs: map[string]BuildJob{}, pods: map[string]BuildPod{}}
		clusters[cluster] = seen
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
		case !known || o.Pod.progress() >= old.progress():
			seen.pods[o.Pod.UID] = *o.Pod
		}
	}
	if len(seen.jobs) == 0 && len(seen.pods) == 0 {
		delete(clusters, cluster)
	}
	if len(clusters) == 0 {
		delete(w.worker, o.Token)
	}
}

func (t *BuildTester) track(key string, run buildRunState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	for _, j := range run.jobs {
		if j.token != "" {
			w.trackLocked(key, j.token)
		}
	}
}

func (t *BuildTester) trackToken(key, token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.watchedLocked().trackLocked(key, token)
}

func (w *buildWatched) trackLocked(key, token string) {
	w.tokens[token] = true
	if w.runs[key] == nil {
		w.runs[key] = map[string]bool{}
	}
	w.runs[key][token] = true
}

func (t *BuildTester) forget(key string, run buildRunState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	w.forgetLocked(key)
	for _, j := range run.jobs {
		w.dropLocked(j.token)
	}
}

func (w *buildWatched) forgetLocked(key string) {
	delete(w.reads, key)
	for token := range w.runs[key] {
		w.dropLocked(token)
	}
	delete(w.runs, key)
}

func (w *buildWatched) dropLocked(token string) {
	delete(w.tokens, token)
	delete(w.changed, token)
	delete(w.worker, token)
}

func (t *BuildTester) retire(s Staging) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	for _, push := range s.Pushes {
		w.forgetLocked(buildRunKey(s.Repo, s.ID, push.N))
	}
}

func (t *BuildTester) due(key string, run buildRunState, now time.Time) (bool, time.Time, map[string]map[string]buildObserved) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	observed := make(map[string]map[string]buildObserved, len(run.jobs))
	for name, j := range run.jobs {
		for cluster, seen := range w.worker[j.token] {
			if observed[name] == nil {
				observed[name] = map[string]buildObserved{}
			}
			observed[name][cluster] = buildObserved{
				jobs: slices.SortedFunc(maps.Values(seen.jobs), func(a, b BuildJob) int { return strings.Compare(a.UID, b.UID) }),
				pods: slices.SortedFunc(maps.Values(seen.pods), func(a, b BuildPod) int { return strings.Compare(a.UID, b.UID) }),
			}
		}
	}
	mark, read := w.reads[key]
	due := !read || mark.listed < w.listed || !mark.again.IsZero() && !now.Before(mark.again)
	for _, j := range run.jobs {
		due = due || w.changed[j.token]
	}
	if !due {
		return false, mark.again, observed
	}
	for _, j := range run.jobs {
		delete(w.changed, j.token)
	}
	w.reads[key] = buildReadMark{listed: w.listed}
	return true, time.Time{}, observed
}

func (t *BuildTester) changedSinceDue(run buildRunState) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	for _, j := range run.jobs {
		if w.changed[j.token] {
			return true
		}
	}
	return false
}

func (t *BuildTester) readAgain(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.watchedLocked().reads, key)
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

func (t *BuildTester) recordWorker(ctx context.Context, s Staging, push int, run buildRunState, observed map[string]map[string]buildObserved) (bool, error) {
	moved := false
	for _, name := range run.order {
		j := run.jobs[name]
		for _, worker := range slices.Sorted(maps.Keys(observed[name])) {
			seen := observed[name][worker]
			for _, job := range seen.jobs {
				if _, recorded := j.workerJobs[worker][job.UID]; recorded {
					continue
				}
				if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobWorker, Job: j.name, Worker: worker, Name: job.Name, UID: job.UID}); err != nil {
					return moved, err
				}
				moved = true
			}
			for _, pod := range seen.pods {
				kind := BuildPodSeen
				if pod.terminal() {
					kind = BuildPodEnd
				}
				if slices.ContainsFunc(j.workerPods[worker], func(old buildObservedPod) bool {
					return old.UID == pod.UID && (kind == BuildPodSeen || old.ended && old.sameEnd(pod))
				}) {
					continue
				}
				if err := t.append(ctx, s, push, BuildEvent{Kind: kind, Job: j.name, Worker: worker, Pod: &pod}); err != nil {
					return moved, err
				}
				moved = true
			}
		}
	}
	return moved, nil
}
