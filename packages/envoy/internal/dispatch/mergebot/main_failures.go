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
// A Flaky batch is a named-test run, R5's second run of a group's failed tests: each named test
// with a first-run test attempt of status FAILED or TIMEOUT that passed there, with its output, is
// flaky, and goes on main's failure document at the staging commit Commit, with the evidence of
// the first run, FirstRun, and an owner read at the group's base, BaseSHA.
// Actions is, for a flaky batch of a GitHub-tested staging, the Actions run and attempt whose failed
// tests passed when the bot ran its failed jobs once more (StagingRerun); Run names the staging and
// the push whose checks failed. It is zero for a batch of the build service.
type MainFailureBatch struct {
	ID       int64
	Group    uuid.UUID
	Run      BuildRunRef
	Commit   string
	Tree     string
	Main     bool
	Flaky    bool
	FirstRun int
	BaseSHA  string
	Named    []string
	Actions  GroupRun
}

type mainFailureRecords interface {
	BuildEvents(context.Context, string, uuid.UUID, int) ([]BuildEvent, error)
	PendingMainFailureRecords(context.Context, string, int64, int) ([]MainFailureBatch, error)
	RecordMainFailures(context.Context, string, MainFailureBatch, map[string]string) error
	AcknowledgeMainFailureRecord(context.Context, string, MainFailureBatch) error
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
	parts := acceptedParts(events)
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

func acceptedParts(events []BuildEvent) map[string]BuildEvent {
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
	return parts
}

func flakyTestEvidence(ctx context.Context, tester *BuildTester, s Staging, push StagingPush, first, second []BuildEvent) (map[string]string, error) {
	if ForeignBuildPlan(second, s, push) != "" {
		return nil, nil
	}
	again, ok := replayResult(second)
	if !ok || again.State != BuildPassed && again.State != BuildFailed {
		return nil, errors.New("the second run has no accepted result")
	}
	if again.Unlisted || !again.reportsRecorded {
		return nil, nil
	}
	failedAgain := map[string]bool{}
	for _, job := range again.Failures.Jobs {
		if len(job.Failed) == 0 && len(job.Blocked) == 0 {
			return nil, nil
		}
		for _, label := range slices.Concat(job.Failed, job.Blocked) {
			failedAgain[label] = true
		}
	}
	read, ok := replayResult(first)
	if !ok || read.State != BuildFailed {
		return nil, errors.New("the run that the second run follows has no accepted failure")
	}
	candidates := push.Named
	if len(candidates) == 0 {
		for _, job := range read.Failures.Jobs {
			candidates = append(candidates, job.failedTests()...)
		}
		candidates = slices.Compact(slices.Sorted(slices.Values(candidates)))
	}
	parts := acceptedParts(first)
	links := map[string]string{}
	for _, label := range candidates {
		if failedAgain[label] || slices.Contains(again.MissingTestOutputs, label) {
			continue
		}
		at := slices.IndexFunc(read.Failures.Jobs, func(job FailedJob) bool { return slices.Contains(job.failedTests(), label) })
		if at < 0 {
			if slices.ContainsFunc(read.Failures.Jobs, func(job FailedJob) bool {
				return slices.Contains(job.Failed, label) || slices.Contains(job.Blocked, label)
			}) {
				continue
			}
			return nil, fmt.Errorf("the first run has no failed part for %s", label)
		}
		job := read.Failures.Jobs[at]
		link, err := flakyTestLink(ctx, tester, parts[job.Name], job.Evidence.File, label)
		if err != nil {
			return nil, err
		}
		links[label] = link
	}
	return links, nil
}

func (job FailedJob) failedTests() []string {
	if len(job.Failed)+len(job.Blocked) > 0 {
		return slices.DeleteFunc(slices.Clone(job.Failed), func(label string) bool { return !slices.Contains(job.Tests, label) })
	}
	var tests []string
	if file := job.Evidence.File; file != nil && !file.TargetsOnly {
		for _, target := range file.Targets {
			if failedTestAttempt(target.Status) {
				tests = append(tests, target.Label)
			}
		}
	}
	return tests
}

func failedTestAttempt(status string) bool {
	return status == "FAILED" || status == "TIMEOUT"
}

func flakyTestLink(ctx context.Context, tester *BuildTester, event BuildEvent, file *FailedTargetsFile, label string) (string, error) {
	if file != nil && slices.ContainsFunc(file.Targets, func(target FailedTarget) bool {
		return target.Label == label && failedTestAttempt(target.Status)
	}) && (event.FailedTargetsURL != "" || slices.ContainsFunc(event.Objects, func(o BuildObjectRef) bool { return o.Name == BuildFailedObject })) {
		return acceptedFailureLink(ctx, tester, event)
	}
	if event.BEPURL != "" {
		return event.BEPURL, nil
	}
	for _, object := range event.Objects {
		if object.Name == BuildBEPObject && object.Generation > 0 && tester != nil {
			return failedTargetObjectLink(tester.Settings, event.Job, object), nil
		}
	}
	return "", fmt.Errorf("the accepted evidence of Job %s has no object for a flaky test", event.Job)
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
	// The flaky tests of GitHub's reruns (spec R5) are owed apart from the build journal's pages:
	// each pass over the pages starts with them.
	var pending error
	if after == 0 {
		pending = b.recordRerunFlakes(ctx, store, repo)
	}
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

func (b *Bot) writeMainFailureBatch(ctx context.Context, store mainFailureRecords, repo string, batch MainFailureBatch) error {
	failures, err := b.batchFailures(ctx, store, repo, batch)
	if err != nil {
		return err
	}
	if len(failures) != 0 {
		if err := store.RecordMainFailures(ctx, repo, batch, failures); err != nil {
			return err
		}
	}
	return store.AcknowledgeMainFailureRecord(ctx, repo, batch)
}

func (b *Bot) batchFailures(ctx context.Context, store mainFailureRecords, repo string, batch MainFailureBatch) (map[string]string, error) {
	events, err := store.BuildEvents(ctx, repo, batch.Run.Staging, batch.Run.Push)
	if err != nil {
		return nil, err
	}
	if !batch.Flaky {
		return mainFailureEvidence(ctx, b.BuildTester, events, batch.Main)
	}
	first, err := store.BuildEvents(ctx, repo, batch.Run.Staging, batch.FirstRun)
	if err != nil {
		return nil, err
	}
	return flakyTestEvidence(ctx, b.BuildTester, Staging{Repo: repo, ID: batch.Run.Staging, SHA: batch.Commit},
		StagingPush{N: batch.Run.Push, Named: batch.Named, NamedOf: batch.FirstRun}, first, events)
}
