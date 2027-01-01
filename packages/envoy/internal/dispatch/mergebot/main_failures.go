package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"
)

// A failed staging verdict has no group failure obligation. Its actual main build is separate.
// A GitHub staging's batch names its run (GitHubRun) and the failed tests that no member can have
// caused (Tests), since its cause is recorded with the run and not in the build journal.
type MainFailureBatch struct {
	ID        int64
	Group     uuid.UUID
	Run       BuildRunRef
	Commit    string
	Tree      string
	Main      bool
	GitHubRun int64
	Tests     []string
}

type mainFailureRecords interface {
	BuildEvents(context.Context, string, uuid.UUID, int) ([]BuildEvent, error)
	PendingMainFailureRecords(context.Context, string, int64, int) ([]MainFailureBatch, error)
	PendingGitHubMainFailureRecords(context.Context, string, int) ([]MainFailureBatch, error)
	RecordMainFailures(context.Context, Staging, int, string, map[string]string) error
	AcknowledgeMainFailureRecord(context.Context, string, BuildRunRef) error
}

func failedTargetObjectLink(settings BuildSettings, job string, object BuildObjectRef) string {
	link := url.URL{Scheme: "https", Host: "console.cloud.google.com",
		Path: fmt.Sprintf("/storage/browser/_details/%s/%s;generation=%d", settings.Bucket, settings.object(job, object.Name), object.Generation)}
	return link.String()
}

func mainFailureEvidence(ctx context.Context, tester *BuildTester, events []BuildEvent, fromMain bool) (map[string]string, error) {
	read, _ := replayResult(events)
	if read.State != BuildFailed || read.Cause == nil {
		return nil, errors.New("a red build landing has no complete recorded cause")
	}
	verdict, _ := read.Cause.Verdict()
	if !fromMain && verdict != CauseLands {
		return nil, errors.New("the recorded build cause does not permit landing")
	}
	parts := map[string]BuildEvent{}
	for _, event := range events {
		if event.ReplayableResult() {
			break
		}
		if event.Kind == BuildResult {
			clear(parts)
		}
		if event.Kind == BuildEvidence && event.Job != "" {
			parts[event.Job] = event
		}
	}
	want := make(map[string]bool, len(read.Cause.Targets))
	for _, target := range read.Cause.Targets {
		want[target.Label] = true
	}
	links := make(map[string]string, len(want))
	for _, job := range read.Failures.Jobs {
		if job.Evidence.File == nil {
			continue
		}
		var link string
		for _, target := range job.Evidence.File.Targets {
			if !want[target.Label] || links[target.Label] != "" || !slices.Contains(FailedStatuses, target.Status) {
				continue
			}
			if slices.ContainsFunc(read.Cause.Omitted, func(omit OmittedTarget) bool { return omit.Job == job.Name && omit.Label == target.Label }) {
				continue
			}
			if link == "" {
				var err error
				link, err = acceptedFailureLink(ctx, tester, parts[job.Name])
				if err != nil {
					return nil, err
				}
			}
			links[target.Label] = link
		}
	}
	for _, target := range read.Cause.Targets {
		if links[target.Label] == "" {
			return nil, fmt.Errorf("the accepted run has no build object for %s", target.Label)
		}
	}
	return links, nil
}

func acceptedFailureLink(ctx context.Context, tester *BuildTester, event BuildEvent) (string, error) {
	if event.FailedTargetsURL != "" {
		return event.FailedTargetsURL, nil
	}
	if tester != nil && tester.Bucket != nil {
		for _, object := range event.Objects {
			if object.Name != BuildFailedObject || object.Generation <= 0 || object.Size <= 0 || object.SHA256 == "" {
				continue
			}
			data, found, err := tester.Bucket.Read(ctx, tester.Settings.object(event.Job, object.Name), object.Generation, object.Size)
			if err != nil {
				return "", err
			}
			if found && data.Generation == object.Generation && int64(len(data.Data)) == object.Size && sha256Hex(data.Data) == object.SHA256 {
				return failedTargetObjectLink(tester.Settings, event.Job, object), nil
			}
		}
	}
	return "", fmt.Errorf("the accepted failed-target object location is unknown for Job %s", event.Job)
}

func (b *Bot) RunMainFailureRecords(ctx context.Context) {
	interval := b.intervals().Staging
	tick := time.NewTicker(interval)
	defer tick.Stop()
	after := map[string]int64{}
	for {
		for _, repo := range slices.Sorted(maps.Keys(b.Modes)) {
			if !b.Modes.HeadChecksEnabled(repo) {
				continue
			}
			pass, cancel := context.WithTimeout(ctx, interval)
			next, err := b.recordMainFailurePage(pass, repo, after[repo])
			after[repo] = next
			cancel()
			if err != nil && ctx.Err() == nil {
				b.log().WarnContext(ctx, "dispatch: record failures on main", "repo", repo, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (b *Bot) RecordMainFailureStep(ctx context.Context, repo string) error {
	_, err := b.recordMainFailurePage(ctx, repo, 0)
	return err
}

func (b *Bot) recordMainFailurePage(ctx context.Context, repo string, after int64) (int64, error) {
	store, ok := b.Stagings.(LandStore)
	if !ok {
		return after, errors.New("the merge bot has no landing store for main failures")
	}
	pending := b.recordGitHubMainFailures(ctx, store, repo)
	owed, err := store.PendingMainFailureRecords(ctx, repo, after, 100)
	if err != nil {
		return after, errors.Join(pending, err)
	}
	if len(owed) == 0 {
		return 0, pending
	}
	for _, batch := range owed {
		if err := b.writeMainFailureBatch(ctx, store, repo, batch); err != nil {
			pending = errors.Join(pending, fmt.Errorf("write main failures from staging %s push %d: %w", batch.Run.Staging, batch.Run.Push, err))
		}
		after = batch.ID
		if ctx.Err() != nil {
			break
		}
	}
	return after, pending
}

// recordGitHubMainFailures writes to main's record the failed tests of each GitHub staging whose
// group merged in land mode though its run failed, since no member can have caused them (spec R5).
func (b *Bot) recordGitHubMainFailures(ctx context.Context, store mainFailureRecords, repo string) error {
	owed, err := store.PendingGitHubMainFailureRecords(ctx, repo, 100)
	if err != nil {
		return err
	}
	var pending error
	for _, batch := range owed {
		if err := b.writeMainFailureBatch(ctx, store, repo, batch); err != nil {
			pending = errors.Join(pending, fmt.Errorf("write main failures from GitHub staging %s push %d: %w", batch.Run.Staging, batch.Run.Push, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return pending
}

func (b *Bot) writeMainFailureBatch(ctx context.Context, store mainFailureRecords, repo string, batch MainFailureBatch) error {
	var failures map[string]string
	if batch.GitHubRun != 0 {
		run := fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, batch.GitHubRun)
		failures = make(map[string]string, len(batch.Tests))
		for _, test := range batch.Tests {
			failures[test] = run
		}
	} else {
		events, err := store.BuildEvents(ctx, repo, batch.Run.Staging, batch.Run.Push)
		if err != nil {
			return err
		}
		if failures, err = mainFailureEvidence(ctx, b.BuildTester, events, batch.Main); err != nil {
			return err
		}
	}
	staging := Staging{Repo: repo, ID: batch.Run.Staging, Group: batch.Group}
	if len(failures) != 0 {
		if err := store.RecordMainFailures(ctx, staging, batch.Run.Push, batch.Commit, failures); err != nil {
			return err
		}
	}
	return store.AcknowledgeMainFailureRecord(ctx, repo, batch.Run)
}
