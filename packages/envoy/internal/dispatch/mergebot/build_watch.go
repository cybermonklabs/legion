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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

type buildWatched struct {
	listed      int
	tokens      map[string]bool
	runs        map[string]map[string]bool
	changed     map[string]bool
	worker      map[string]map[string]*buildSeen
	manager     map[string]map[string]BuildJob
	workerLists map[string]bool
	retired     map[string]bool
	restoreGone map[string]map[string]bool
	reads       map[string]buildReadMark
	// ends counts the versions of the manager's Jobs that the watch saw end: completed, failed,
	// being deleted or deleted. Each frees a slot of MaxRunningParts.
	ends int
}

type buildSeen struct {
	jobs    map[string]BuildJob
	deleted map[string]bool
	pods    map[string]BuildPod
}

type buildReadMark struct {
	listed int
	again  time.Time
	// ends is the watch's count of Job ends at the read, and held says that the read held parts
	// back because the tester's part Jobs filled MaxRunningParts: a Job end after it makes the run
	// due again, whichever run the Job is of.
	ends int
	held bool
}

type buildObserved struct {
	jobs    []BuildJob
	deleted map[string]bool
	pods    []BuildPod
}

func buildListKey(cluster, resource string) string {
	return cluster + "/" + resource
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
			worker: map[string]map[string]*buildSeen{}, manager: map[string]map[string]BuildJob{}, workerLists: map[string]bool{},
			reads: map[string]buildReadMark{}}
	}
	return &t.watched
}

// Watch keeps a watch open on Dispatch's Jobs on the manager, and on their copies and pods on each
// worker, until ctx ends. Each change of a Job or pod of a run that Dispatch reads calls wake.
// Before the worker watches open, it reads from the journal each run that has no result, so a
// worker's delete of such a run's Job and pods keeps what Dispatch saw of them for the run's read.
// From the start of Watch until that read ends, the manager's watch keeps the last version of
// each Job deleted on the manager, and after it keeps those only for the runs read. A complete
// or failed version of a Job on the manager stays against a later version of the same Job that
// is neither.
// Until each worker's first read of its Jobs and of its pods ends, a run whose Jobs ended with no
// worker evidence waits, up to its Jobs' deadline and end grace; the end of each such first read
// calls wake. After a lost connection, a watch reads its objects once and opens again after the
// last change it delivered, or after that read where the cluster can no longer resume there. A
// worker's Job or pod that a watch saw and that a read lacks counts as deleted only where the
// watch opens after that read. A watch that did not open opens again from the same place, with no
// read.
func (t *BuildTester) Watch(ctx context.Context, wake func()) {
	query := func(resource string) BuildWatchQuery {
		return BuildWatchQuery{Resource: resource, Label: t.Settings.TokenLabel}
	}
	t.mu.Lock()
	w := t.watchedLocked()
	w.retired, w.restoreGone = map[string]bool{}, map[string]map[string]bool{}
	t.mu.Unlock()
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
	defer func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		w := t.watchedLocked()
		for token, uids := range w.restoreGone {
			if w.tokens[token] {
				continue
			}
			for uid := range uids {
				delete(w.manager[token], uid)
			}
			if len(w.manager[token]) == 0 {
				delete(w.manager, token)
			}
		}
		w.retired, w.restoreGone = nil, nil
	}()
	var wait time.Duration
	for {
		intents, err := t.Journal.UnfinishedBuildIntents(ctx)
		if err == nil {
			t.mu.Lock()
			w := t.watchedLocked()
			for _, e := range intents {
				if key := buildRunKey(e.Repo, e.Staging, e.Push); e.Token != "" && !w.retired[key] {
					w.trackLocked(key, e.Token)
				}
			}
			t.mu.Unlock()
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		t.log().Warn("merge bot: the build-service watch cannot read the runs that have no result", "error", err)
		wait = buildWatchBackoff.Next(wait)
		if t.clock().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

var buildWatchBackoff = retry.Backoff{Base: time.Second, Cap: time.Minute}

func (t *BuildTester) keepWatch(ctx context.Context, cluster string, manager bool, source BuildWatchSource, q BuildWatchQuery, wake func()) {
	var wait time.Duration
	var listed, resume string
	var list []BuildWatchObject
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
				wait = buildWatchBackoff.Next(wait)
				continue
			}
			listed = batch.Version
			fresh := resume == ""
			if fresh {
				resume = listed
			}
			list = batch.Objects
			t.observe(cluster, q.Resource, manager, batch, fresh, wake)
		}
		delivered := false
		consume := func(b BuildWatchBatch) error {
			delivered = true
			if b.Version != "" {
				resume = b.Version
			}
			t.observe(cluster, q.Resource, manager, b, false, wake)
			return nil
		}
		err := source.Watch(ctx, q, resume, consume)
		if errors.Is(err, ErrBuildWatchExpired) && resume != listed && !delivered && ctx.Err() == nil {
			resume = listed
			if !manager {
				t.reconcileList(cluster, q.Resource, list, wake)
			}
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
			wait = buildWatchBackoff.Next(wait)
		}
	}
}

func (t *BuildTester) observe(cluster, resource string, manager bool, batch BuildWatchBatch, reconcile bool, wake func()) {
	t.mu.Lock()
	w := t.watchedLocked()
	list := buildListKey(cluster, resource)
	first := !manager && batch.Snapshot && !w.workerLists[list]
	changed := manager && batch.Snapshot || first
	if changed {
		w.listed++
	}
	if first {
		w.workerLists[list] = true
	}
	if reconcile && !manager && batch.Snapshot && w.reconcileLocked(cluster, resource, batch.Objects) {
		changed = true
	}
	if manager && batch.Snapshot {
		w.reconcileManagerLocked(batch.Objects)
	}
	for _, o := range batch.Objects {
		if o.Token == "" {
			continue
		}
		if manager {
			w.seeManager(o)
			if j := o.Job; j != nil && (o.Deleted || j.Complete || j.Failed || !j.DeletionAt.IsZero()) {
				w.ends++
				changed = changed || w.holdsLocked()
			}
		} else {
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

func (t *BuildTester) reconcileList(cluster, resource string, objects []BuildWatchObject, wake func()) {
	t.mu.Lock()
	changed := t.watchedLocked().reconcileLocked(cluster, resource, objects)
	t.mu.Unlock()
	if changed && wake != nil {
		wake()
	}
}

func (w *buildWatched) reconcileLocked(cluster, resource string, objects []BuildWatchObject) bool {
	listed := map[string]bool{}
	for _, o := range objects {
		switch {
		case o.Job != nil:
			listed[o.Job.UID] = true
		case o.Pod != nil:
			listed[o.Pod.UID] = true
		}
	}
	changed := false
	for _, token := range slices.Sorted(maps.Keys(w.worker)) {
		seen := w.worker[token][cluster]
		if seen == nil {
			continue
		}
		var gone []BuildWatchObject
		switch resource {
		case BuildWatchJobs:
			for uid, job := range seen.jobs {
				if !listed[uid] && !seen.deleted[uid] {
					gone = append(gone, BuildWatchObject{Deleted: true, Token: token, Job: &job})
				}
			}
		case BuildWatchPods:
			for uid, pod := range seen.pods {
				if !listed[uid] {
					gone = append(gone, BuildWatchObject{Deleted: true, Token: token, Pod: &pod})
				}
			}
		}
		for _, o := range gone {
			w.see(cluster, resource, o)
			if o.Job != nil && w.tokens[token] {
				w.changed[token], changed = true, true
			}
		}
	}
	return changed
}

func (w *buildWatched) reconcileManagerLocked(objects []BuildWatchObject) {
	listed := map[string]bool{}
	for _, o := range objects {
		if o.Job != nil {
			listed[o.Job.UID] = true
		}
	}
	var gone []BuildWatchObject
	for _, token := range slices.Sorted(maps.Keys(w.manager)) {
		for _, uid := range slices.Sorted(maps.Keys(w.manager[token])) {
			if !listed[uid] {
				job := w.manager[token][uid]
				gone = append(gone, BuildWatchObject{Deleted: true, Token: token, Job: &job})
			}
		}
	}
	for _, o := range gone {
		w.seeManager(o)
	}
}

func (w *buildWatched) seeManager(o BuildWatchObject) {
	if o.Job == nil || o.Job.UID == "" {
		return
	}
	jobs := w.manager[o.Token]
	if o.Deleted && !w.tokens[o.Token] {
		if w.restoreGone == nil {
			delete(jobs, o.Job.UID)
			if len(jobs) == 0 {
				delete(w.manager, o.Token)
			}
			return
		}
		if w.restoreGone[o.Token] == nil {
			w.restoreGone[o.Token] = map[string]bool{}
		}
		w.restoreGone[o.Token][o.Job.UID] = true
	}
	if old, ok := jobs[o.Job.UID]; ok && (old.Complete || old.Failed) && !o.Job.Complete && !o.Job.Failed {
		return
	}
	if jobs == nil {
		jobs = map[string]BuildJob{}
		w.manager[o.Token] = jobs
	}
	jobs[o.Job.UID] = *o.Job
}

func (w *buildWatched) see(cluster, resource string, o BuildWatchObject) {
	clusters := w.worker[o.Token]
	if clusters == nil {
		clusters = map[string]*buildSeen{}
		w.worker[o.Token] = clusters
	}
	seen := clusters[cluster]
	if seen == nil {
		seen = &buildSeen{jobs: map[string]BuildJob{}, deleted: map[string]bool{}, pods: map[string]BuildPod{}}
		clusters[cluster] = seen
	}
	gone := o.Deleted && !w.tokens[o.Token]
	switch {
	case resource == BuildWatchJobs && o.Job != nil && o.Job.UID != "":
		if gone {
			delete(seen.jobs, o.Job.UID)
			delete(seen.deleted, o.Job.UID)
		} else {
			seen.jobs[o.Job.UID] = *o.Job
			if o.Deleted {
				seen.deleted[o.Job.UID] = true
			}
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

func (t *BuildTester) forgetRun(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.watchedLocked().forgetLocked(key)
}

func (w *buildWatched) forgetLocked(key string) {
	if w.retired != nil {
		w.retired[key] = true
	}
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
	delete(w.manager, token)
}

// forgetStaging drops the watch state of the ended staging's runs. It reads nothing.
func (t *BuildTester) forgetStaging(s Staging) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	for _, push := range s.Pushes {
		w.forgetLocked(buildRunKey(s.Repo, s.ID, push.N))
	}
}

// retire runs once, where the bot commits the end of a staging (Bot.retireBuild). It forgets the
// ended staging's runs, then deletes the plan and part Jobs that have not ended of each run with
// no result, by the own-Jobs rules of DeleteOwnJob, so they free MaxRunningParts' slots. It
// forgets first, so the watch sees each delete as the end of a Job that no run tracks, which makes
// a run that the cap holds due. A main build's run is not the staging's to end. A read or delete
// that fails is logged, and the Job runs to its deadline.
func (t *BuildTester) retire(ctx context.Context, s Staging) {
	t.forgetStaging(s)
	for _, push := range s.Pushes {
		events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
		if err == nil && !slices.ContainsFunc(events, func(e BuildEvent) bool { return e.Kind == BuildResult || e.Kind == BuildMainIntent }) {
			run := foldBuildEvents(events)
			err = t.deleteUnended(ctx, s, push.N, append([]*buildJobState{run.plan()}, run.parts()...))
		}
		if err != nil {
			t.log().Warn("merge bot: the ended staging's build Jobs that have not ended were not all deleted", "repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		}
	}
}

func (t *BuildTester) due(key string, run buildRunState, now time.Time) (bool, time.Time, map[string]map[string]buildObserved, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	listed := t.workersListedLocked(w)
	observed := make(map[string]map[string]buildObserved, len(run.jobs))
	for name, j := range run.jobs {
		for cluster, seen := range w.worker[j.token] {
			if observed[name] == nil {
				observed[name] = map[string]buildObserved{}
			}
			observed[name][cluster] = buildObserved{
				jobs:    slices.SortedFunc(maps.Values(seen.jobs), func(a, b BuildJob) int { return strings.Compare(a.UID, b.UID) }),
				deleted: maps.Clone(seen.deleted),
				pods:    slices.SortedFunc(maps.Values(seen.pods), func(a, b BuildPod) int { return strings.Compare(a.UID, b.UID) }),
			}
		}
	}
	mark, read := w.reads[key]
	due := !read || mark.listed < w.listed || !mark.again.IsZero() && !now.Before(mark.again) || mark.held && mark.ends < w.ends
	for _, j := range run.jobs {
		due = due || w.changed[j.token]
	}
	if !due {
		return false, mark.again, observed, listed
	}
	for _, j := range run.jobs {
		delete(w.changed, j.token)
	}
	w.reads[key] = buildReadMark{listed: w.listed, ends: w.ends}
	return true, time.Time{}, observed, listed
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

// hold marks the run's read as one that held parts back for MaxRunningParts, so the next end of
// any of the manager's Jobs makes the run due.
func (t *BuildTester) hold(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := t.watchedLocked()
	if mark, ok := w.reads[key]; ok {
		mark.held = true
		w.reads[key] = mark
	}
}

func (w *buildWatched) holdsLocked() bool {
	for _, mark := range w.reads {
		if mark.held {
			return true
		}
	}
	return false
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

func (t *BuildTester) workersListedLocked(w *buildWatched) bool {
	for cluster := range t.Workers {
		if !w.workerLists[buildListKey(cluster, BuildWatchJobs)] || !w.workerLists[buildListKey(cluster, BuildWatchPods)] {
			return false
		}
	}
	return true
}

func (t *BuildTester) completedManagerJob(j *buildJobState) (BuildJob, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	job, seen := t.watchedLocked().manager[j.token][j.uid]
	return job, seen && j.admitted && job.Complete
}

func deletedWorkerCopy(run buildRunState, observed map[string]map[string]buildObserved, manager map[string]BuildJob) (*buildJobState, string) {
	for _, name := range run.order {
		j := run.jobs[name]
		seen, ok := observed[name][j.worker]
		if !ok || !j.admitted || j.lost != "" || manager[j.name].Complete {
			continue
		}
		for _, job := range seen.jobs {
			if seen.deleted[job.UID] && !job.Complete && job.Name == j.jobName && !workerPodSucceeded(j, seen, job.UID) {
				return j, fmt.Sprintf("the worker copy %s of the Job on worker %s was deleted before it ended", job.UID, j.worker)
			}
		}
	}
	return nil, ""
}

func workerPodSucceeded(j *buildJobState, seen buildObserved, owner string) bool {
	return slices.ContainsFunc(seen.pods, func(p BuildPod) bool { return p.OwnerUID == owner && p.succeeded() }) ||
		slices.ContainsFunc(j.workerPods[j.worker], func(p buildObservedPod) bool { return p.OwnerUID == owner && p.ended && p.succeeded() })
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
