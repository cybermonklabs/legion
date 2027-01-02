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
// caused (Tests), since its cause is recorded with the run and not in the build journal. ID orders
// the batches of one list and is its cursor: the build journal row of a build-service batch, the
// merge that landed a GitHub one.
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
	PendingGitHubMainFailureRecords(context.Context, string, int64, int) ([]MainFailureBatch, error)
	RecordMainFailures(context.Context, Staging, int, string, map[string]string) error
	AcknowledgeMainFailureRecord(context.Context, string, BuildRunRef) error
}

func failedTargetObjectLink(settings BuildSettings, job string, object BuildObjectRef) string {
	link := url.URL{Scheme: "https", Host: "console.cloud.google.com",
		Path: fmt.Sprintf("/storage/browser/_details/%s/%s;generation=%d", settings.Bucket, settings.object(job, object.Name), object.Generation)}
	return link.String()
}

func mainFailureEvidence(events []BuildEvent, fromMain bool) (map[string]string, error) {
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
		if event.Kind == BuildResult {
			break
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
				link, err = acceptedFailureLink(parts[job.Name])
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

func acceptedFailureLink(event BuildEvent) (string, error) {
	if event.FailedTargetsURL == "" {
		return "", fmt.Errorf("the accepted failed-target object location is unknown for Job %s", event.Job)
	}
	return event.FailedTargetsURL, nil
}

const mainFailurePage = 100

var errNoMainFailureStore = errors.New("the merge bot has no landing store for main failures")

type mainFailureList func(context.Context, string, int64, int) ([]MainFailureBatch, error)

type mainFailureCursor struct {
	github, journal int64
}

func (b *Bot) RunMainFailureRecords(ctx context.Context) {
	interval := b.intervals().Staging
	tick := time.NewTicker(interval)
	defer tick.Stop()
	after := map[string]mainFailureCursor{}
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

// RecordMainFailureStep writes to main's record each batch of repo that it can write now. It reads
// each list page by page, from its start to its end, as the passes of RunMainFailureRecords do one
// page of each list at a time: a page of batches that it cannot write hides no later batch.
func (b *Bot) RecordMainFailureStep(ctx context.Context, repo string) error {
	store, ok := b.Stagings.(LandStore)
	if !ok {
		return errNoMainFailureStore
	}
	var pending error
	for _, list := range []mainFailureList{store.PendingGitHubMainFailureRecords, store.PendingMainFailureRecords} {
		for after := int64(0); ; {
			next, err := b.recordMainFailureList(ctx, store, repo, list, after)
			pending = errors.Join(pending, err)
			if next == 0 || next == after || ctx.Err() != nil {
				break
			}
			after = next
		}
	}
	return pending
}

func (b *Bot) recordMainFailurePage(ctx context.Context, repo string, after mainFailureCursor) (mainFailureCursor, error) {
	store, ok := b.Stagings.(LandStore)
	if !ok {
		return after, errNoMainFailureStore
	}
	github, pending := b.recordMainFailureList(ctx, store, repo, store.PendingGitHubMainFailureRecords, after.github)
	journal, err := b.recordMainFailureList(ctx, store, repo, store.PendingMainFailureRecords, after.journal)
	return mainFailureCursor{github: github, journal: journal}, errors.Join(pending, err)
}

func (b *Bot) recordMainFailureList(ctx context.Context, store mainFailureRecords, repo string, list mainFailureList, after int64) (int64, error) {
	owed, err := list(ctx, repo, after, mainFailurePage)
	if err != nil {
		return after, err
	}
	if len(owed) == 0 {
		return 0, nil
	}
	var pending error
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
		if failures, err = mainFailureEvidence(events, batch.Main); err != nil {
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
