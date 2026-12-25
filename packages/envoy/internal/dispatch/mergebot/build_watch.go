package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

type buildWatchKey struct {
	cluster, resource string
}

type buildWatchVersion struct {
	uid, version string
}

type buildWatchState struct {
	cursor  string
	objects map[string]BuildWatchObject
	seen    map[buildWatchVersion]bool
}

func (o BuildWatchObject) uid(resource string) string {
	switch {
	case resource == BuildWatchJobs && o.Job != nil && o.Pod == nil:
		return o.Job.UID
	case resource == BuildWatchPods && o.Pod != nil && o.Job == nil:
		return o.Pod.UID
	}
	return ""
}

func (s *buildWatchState) record(resource string, batch BuildWatchBatch) {
	s.cursor = batch.Version
	if s.objects == nil {
		s.objects = make(map[string]BuildWatchObject)
		s.seen = make(map[buildWatchVersion]bool)
	}
	for _, object := range batch.Objects {
		uid := object.uid(resource)
		if uid == "" || object.Version == "" {
			continue
		}
		key := buildWatchVersion{uid, object.Version}
		if s.seen[key] {
			continue
		}
		s.seen[key] = true
		if old := s.objects[uid].Pod; old != nil && (old.Phase == "Succeeded" || old.Phase == "Failed") {
			continue
		}
		s.objects[uid] = object
	}
}

type buildWatchRun struct {
	repo    string
	staging uuid.UUID
	push    int
}

type buildWatchAttempt struct {
	cancel     context.CancelFunc
	ready      chan struct{}
	initialErr error
	started    time.Time
}

func (t *BuildTester) startWorkerWatches(ctx context.Context, s Staging, push int, job *buildJobState, now time.Time) *buildWatchAttempt {
	key := buildWatchRun{s.Repo, s.ID, push}
	t.mu.Lock()
	if t.watches == nil {
		t.watches = make(map[buildWatchRun]map[string]*buildWatchAttempt)
	}
	active := t.watches[key]
	if active == nil {
		active = make(map[string]*buildWatchAttempt)
		t.watches[key] = active
	}
	if attempt := active[job.name]; attempt != nil {
		t.mu.Unlock()
		return attempt
	}
	lifetime := t.Settings.AdmitLimit + t.Settings.Deadline + t.Settings.EndGrace + t.Settings.Interval
	watchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifetime)
	attempt := &buildWatchAttempt{cancel: cancel, ready: make(chan struct{}), started: now}
	active[job.name] = attempt
	t.mu.Unlock()

	clusters := t.Watcher.Clusters()
	if job.admitted {
		clusters = []string{job.worker}
	}
	if len(clusters) == 0 {
		attempt.initialErr = errors.New("no worker endpoints are configured")
	}
	var initial, streams sync.WaitGroup
	var firstInitialError sync.Once
	for _, cluster := range clusters {
		for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
			query := BuildWatchQuery{Cluster: cluster, Resource: resource, Label: t.Settings.TokenLabel, Token: job.token}
			state := job.watches[buildWatchKey{cluster, resource}]
			initial.Add(1)
			streams.Add(1)
			go func() {
				defer streams.Done()
				var initialReport sync.Once
				t.watchWorkerStream(watchCtx, s, push, job.name, query, state, func(err error) {
					initialReport.Do(func() {
						if err != nil {
							firstInitialError.Do(func() {
								attempt.initialErr = fmt.Errorf("%s %s: %w", cluster, resource, err)
							})
						}
						initial.Done()
					})
				})
			}()
		}
	}
	go func() {
		initial.Wait()
		close(attempt.ready)
		streams.Wait()
		cancel()
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.watches[key][job.name] == attempt {
			delete(t.watches[key], job.name)
			if len(t.watches[key]) == 0 {
				delete(t.watches, key)
			}
		}
	}()
	return attempt
}

func (t *BuildTester) stopWorkerWatches(s Staging, push int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := buildWatchRun{s.Repo, s.ID, push}
	for _, attempt := range t.watches[key] {
		attempt.cancel()
	}
	delete(t.watches, key)
}

func (t *BuildTester) watchWorkerStream(ctx context.Context, s Staging, push int, job string, query BuildWatchQuery, state buildWatchState, ready func(error)) {
	defer func() { ready(ctx.Err()) }()
	state.seen = maps.Clone(state.seen)
	recoverCursor := false
	persist := func(batch BuildWatchBatch, snapshot bool) error {
		if batch.Version == "" {
			return errors.New("build service: worker watch returned no resourceVersion")
		}
		var objects []BuildWatchObject
		duplicate := len(batch.Objects) > 0
		for _, object := range batch.Objects {
			uid := object.uid(query.Resource)
			key := buildWatchVersion{uid, object.Version}
			if state.seen[key] {
				continue
			}
			duplicate = false
			if uid != "" && object.Version != "" && object.Token == query.Token {
				objects = append(objects, object)
			}
		}
		if len(objects) == 0 && (state.cursor == batch.Version || duplicate && !snapshot) {
			return nil
		}
		batch.Objects = objects
		batch.Snapshot = snapshot
		event := BuildEvent{Kind: BuildWorkerWatch, Job: job, Token: query.Token, Worker: query.Cluster, WatchResource: query.Resource, Watch: &batch}
		if !snapshot && len(objects) == 1 {
			event.UID = objects[0].uid(query.Resource)
		}
		if err := t.append(ctx, s, push, event); err != nil {
			recoverCursor = true
			return err
		}
		if state.seen == nil {
			state.seen = make(map[buildWatchVersion]bool)
		}
		for _, object := range objects {
			state.seen[buildWatchVersion{object.uid(query.Resource), object.Version}] = true
		}
		state.cursor = batch.Version
		return nil
	}

	for ctx.Err() == nil {
		if recoverCursor {
			events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
			if err != nil {
				if !waitWorkerWatchRetry(ctx) {
					return
				}
				continue
			}
			state = buildWatchState{}
			for _, e := range events {
				if e.Kind == BuildWorkerWatch && e.Watch != nil && e.Job == job && e.Token == query.Token &&
					e.Worker == query.Cluster && e.WatchResource == query.Resource {
					state.record(query.Resource, *e.Watch)
				}
			}
			recoverCursor = false
		}
		if state.cursor == "" {
			batch, err := t.Watcher.ListWatch(ctx, query)
			if err == nil {
				err = persist(batch, true)
			}
			ready(err)
			if err != nil {
				t.log().Debug("merge bot: could not list worker objects", "worker", query.Cluster, "resource", query.Resource, "error", err)
				if !waitWorkerWatchRetry(ctx) {
					return
				}
				continue
			}
		}
		ready(nil)
		err := t.Watcher.Watch(ctx, query, state.cursor, func(batch BuildWatchBatch) error {
			return persist(batch, false)
		})
		if errors.Is(err, ErrBuildWatchExpired) {
			state.cursor = ""
			continue
		}
		if !waitWorkerWatchRetry(ctx) {
			return
		}
	}
}

func waitWorkerWatchRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (j *buildJobState) watchedWorkerJob() (BuildJob, bool, string) {
	state := j.watches[buildWatchKey{j.worker, BuildWatchJobs}]
	var copy BuildJob
	for _, object := range state.objects {
		observed := object.Job
		if observed == nil {
			continue
		}
		if observed.Name != j.jobName {
			return BuildJob{}, false, "a worker Job with the run token has another name"
		}
		if copy.UID != "" && copy.UID != observed.UID {
			return BuildJob{}, false, "more than one worker Job UID carried the run token"
		}
		copy = *observed
	}
	return copy, copy.UID != "", ""
}

func (j *buildJobState) watchedWorkerPods() []BuildPod {
	state := j.watches[buildWatchKey{j.worker, BuildWatchPods}]
	var pods []BuildPod
	for _, uid := range slices.Sorted(maps.Keys(state.objects)) {
		if pod := state.objects[uid].Pod; pod != nil {
			pods = append(pods, *pod)
		}
	}
	return pods
}

func (j *buildJobState) hasTerminalPod() bool {
	for uid, pod := range j.pods {
		if !j.ended[uid] || pod.OwnerUID != j.workerUID {
			continue
		}
		if _, ok := pod.end(buildTestContainer); ok && (j.arch == BuildArchNative || pod.Phase == "Succeeded") {
			return true
		}
	}
	return false
}
