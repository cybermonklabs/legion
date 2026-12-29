package mergebot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
)

type buildFollowerKey struct {
	repo         string
	staging      uuid.UUID
	push         int
	run, cluster string
}

type buildFollower struct {
	cancel context.CancelFunc
}

func (t *BuildTester) follow(ctx context.Context, s Staging, push int, run, token, cluster string) {
	key := buildFollowerKey{s.Repo, s.ID, push, run, cluster}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.followers[key] != nil {
		return
	}
	if t.followers == nil {
		t.followers = make(map[buildFollowerKey]*buildFollower)
	}
	lifetime := t.Settings.AdmitLimit + t.Settings.Deadline + t.Settings.EndGrace + t.Settings.Interval
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lifetime)
	follower := &buildFollower{cancel}
	t.followers[key] = follower
	context.AfterFunc(ctx, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.followers[key] == follower {
			delete(t.followers, key)
		}
	})
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		query := BuildWatchQuery{Cluster: cluster, Resource: resource, Label: t.Settings.TokenLabel, Token: token}
		go t.followWorker(ctx, s, push, run, query)
	}
}

func (t *BuildTester) unfollow(s Staging, push int, run, keepCluster string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, follower := range t.followers {
		if key.repo == s.Repo && key.staging == s.ID && key.push == push &&
			(run == "" || key.run == run) && key.cluster != keepCluster {
			delete(t.followers, key)
			follower.cancel()
		}
	}
}

func (t *BuildTester) followWorker(ctx context.Context, s Staging, push int, run string, q BuildWatchQuery) {
	var version string
	var snapshot BuildWatchBatch
	var lastError error
	jobs := map[string]bool{}
	pods := map[string]BuildPod{}
	consume := func(batch BuildWatchBatch) error {
		if batch.Version == "" {
			return errors.New("build service: worker watch returned no resourceVersion")
		}
		for _, object := range batch.Objects {
			if object.Token != q.Token {
				continue
			}
			e := BuildEvent{Job: run, Worker: q.Cluster}
			switch {
			case q.Resource == BuildWatchJobs && object.Job != nil:
				job := object.Job
				if job.UID == "" || jobs[job.UID] {
					continue
				}
				e.Kind, e.Name, e.UID = BuildJobWorker, job.Name, job.UID
				if err := t.append(ctx, s, push, e); err != nil {
					return err
				}
				jobs[job.UID] = true
			case q.Resource == BuildWatchPods && object.Pod != nil:
				pod := *object.Pod
				old := pods[pod.UID]
				if pod.UID == "" || old.terminal() && !pod.terminal() ||
					old.Name == pod.Name && old.OwnerUID == pod.OwnerUID && old.Phase == pod.Phase && slices.Equal(old.Ended, pod.Ended) {
					continue
				}
				e.Kind, e.Pod = BuildPodSeen, &pod
				if pod.terminal() {
					e.Kind = BuildPodEnd
				}
				if err := t.append(ctx, s, push, e); err != nil {
					return err
				}
				pods[pod.UID] = pod
			}
		}
		version = batch.Version
		return nil
	}
	for ctx.Err() == nil {
		var err error
		if version == "" {
			if snapshot.Version == "" {
				var batch BuildWatchBatch
				batch, err = t.Workers.ListWatch(ctx, q)
				if err == nil {
					snapshot = batch
				}
			}
			if err == nil {
				err = consume(snapshot)
				if err == nil {
					snapshot = BuildWatchBatch{}
				}
			}
		}
		if err == nil {
			err = t.Workers.Watch(ctx, q, version, consume)
			if errors.Is(err, ErrBuildWatchExpired) {
				version = ""
				continue
			}
		}
		if err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil {
			level := slog.LevelDebug
			if lastError == nil || err.Error() != lastError.Error() {
				level = slog.LevelWarn
			}
			t.log().Log(ctx, level, "merge bot: worker watch interrupted", "worker", q.Cluster, "resource", q.Resource, "error", err)
			lastError = err
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
