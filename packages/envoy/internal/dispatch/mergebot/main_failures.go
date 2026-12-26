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

// MainFailureBatch refers to a red build whose group reached its final merge intent.
type MainFailureBatch struct {
	ID     int64
	Group  uuid.UUID
	Run    BuildRunRef
	Commit string
	Tree   string
	Main   bool
}

type mainFailureRecords interface {
	BuildEvents(context.Context, string, uuid.UUID, int) ([]BuildEvent, error)
	PendingMainFailureRecords(context.Context, string, int64, int) ([]MainFailureBatch, error)
	RecordMainFailures(context.Context, Staging, int, string, map[string]string) error
	AcknowledgeMainFailureRecord(context.Context, string, BuildRunRef) error
	Merges(context.Context, string, uuid.UUID) ([]MergeAction, error)
	ConfirmMerge(context.Context, int64, []MergeLayer, bool) error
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
	store, stored := b.Stagings.(mainFailureRecords)
	reads, readable := b.StagingGitHub.(LandReads)
	if !stored || !readable {
		return after, nil
	}
	owed, err := store.PendingMainFailureRecords(ctx, repo, after, 100)
	if err != nil {
		return after, err
	}
	if len(owed) == 0 {
		return 0, nil
	}
	var pending error
	for _, batch := range owed {
		if err := b.writeMainFailureBatch(ctx, store, reads, repo, batch); err != nil {
			pending = errors.Join(pending, fmt.Errorf("write main failures from staging %s push %d: %w", batch.Run.Staging, batch.Run.Push, err))
		}
		after = batch.ID
		if ctx.Err() != nil {
			break
		}
	}
	return after, pending
}

func (b *Bot) writeMainFailureBatch(ctx context.Context, store mainFailureRecords, reads LandReads, repo string, batch MainFailureBatch) error {
	if !batch.Main {
		if batch.Commit == "" {
			commit, err := b.recoverMainFailureCommit(ctx, store, reads, repo, batch.Run.Staging)
			if err != nil || commit == "" {
				return err
			}
			batch.Commit = commit
		}
		commit, err := reads.Commit(ctx, repo, batch.Commit)
		if err != nil {
			return err
		}
		if commit.Tree != batch.Tree {
			return fmt.Errorf("the confirmed main commit %s does not have the tested tree", batch.Commit)
		}
	}
	events, err := store.BuildEvents(ctx, repo, batch.Run.Staging, batch.Run.Push)
	if err != nil {
		return err
	}
	failures, err := mainFailureEvidence(ctx, b.BuildTester, events, batch.Main)
	if err != nil {
		return err
	}
	staging := Staging{Repo: repo, ID: batch.Run.Staging, Group: batch.Group}
	if len(failures) != 0 {
		if err := store.RecordMainFailures(ctx, staging, batch.Run.Push, batch.Commit, failures); err != nil {
			return err
		}
	}
	return store.AcknowledgeMainFailureRecord(ctx, repo, batch.Run)
}

func (b *Bot) recoverMainFailureCommit(ctx context.Context, store mainFailureRecords, reads LandReads, repo string, stagingID uuid.UUID) (string, error) {
	staging, found, err := b.Stagings.Staging(ctx, repo, stagingID)
	if err != nil || !found {
		return "", err
	}
	actions, err := store.Merges(ctx, repo, stagingID)
	if err != nil {
		return "", err
	}
	var last string
	for _, unit := range StagingUnits(staging.Members) {
		if action, confirmed := confirmedIn(actions, unit); confirmed {
			last = action.top().Commit
			continue
		}
		at := slices.IndexFunc(actions, func(action MergeAction) bool {
			return action.of(unit) && action.Action == MergeSuccessPosted && action.RefusedAt.IsZero()
		})
		if at < 0 {
			return "", nil
		}
		action := actions[at]
		if last != "" && action.Main != last {
			return "", fmt.Errorf("merge %d does not start at the preceding confirmed commit", action.ID)
		}
		layers := make([]MergeLayer, 0, len(unit))
		for _, member := range unit {
			pull, err := reads.PullRequest(ctx, repo, member.Number)
			if err != nil {
				return "", err
			}
			if !pull.Merged || pull.Head != member.Head || pull.MergeCommit == "" {
				return "", nil
			}
			layers = append(layers, MergeLayer{Number: member.Number, Head: member.Head, Commit: pull.MergeCommit, LandedAt: pull.MergedAt})
		}
		if _, reason, err := readChain(ctx, reads, repo, action.Main, layers); err != nil || reason != "" {
			return "", err
		}
		if err := store.ConfirmMerge(ctx, action.ID, layers, true); err != nil {
			return "", err
		}
		last = layers[len(layers)-1].Commit
	}
	return last, nil
}
