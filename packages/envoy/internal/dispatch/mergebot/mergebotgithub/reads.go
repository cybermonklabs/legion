// Package mergebotgithub answers the merge bot's reads of GitHub (mergebot.GitHubReads) through
// Dispatch's GitHub App, with delivery's readers of runs, artifacts and pull requests. It reads
// and writes nothing else: the bot's print mode holds GitHub through these reads alone.
package mergebotgithub

import (
	"context"
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// FailedTargetsLimit bounds one failed-target file and its artifact's zip (delivery.ReadArtifactFile):
// a target's inputs are about 2 MB at the whole tree of cybermonklabs/legion (mergebot's
// FailedTargetsFile), so a file holds a dozen such targets within it, and one past it names no
// cause.
const FailedTargetsLimit = 32 << 20

// Reads is mergebot.GitHubReads on client, the App's. Each read of a page waits between its tries
// on clock, as delivery's readers ask.
type Reads struct {
	client   *githubapp.Client
	clock    clock.Clock
	attempts *completedAttempts
}

var _ mergebot.GitHubReads = Reads{}

// New is the reads on client, waiting between a page's tries on the real clock.
func New(client *githubapp.Client) Reads {
	return Reads{client: client, clock: clock.Real(), attempts: &completedAttempts{runs: map[attemptKey]completedAttempt{}}}
}

// PullRequest reads pull request number of repo (delivery.FetchPullRequestEnd): its head now, and
// whether and when it merged.
func (r Reads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	end, err := delivery.FetchPullRequestEnd(githubrate.WithCaller(ctx, mergebot.GitHubCaller), r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	state := mergebot.PullRequestState{Head: end.Head, Merged: end.Merged}
	if end.MergedAt != nil {
		state.MergedAt = end.MergedAt.UTC()
	}
	return state, nil
}

// FailedTargets is what the jobs of run's attempt say of its failure (mergebot.RunFailures): the
// failed-target file of each failed job, in the jobs' order, and whether a job was cancelled beside
// them. A producer must upload each file as the artifact named
// mergebot.FailedTargetsArtifactPrefix plus the job's check run id. The attempt's
// jobs list supplies that id in check_run_url (delivery.FetchedJob.CheckRunID).
// This reader does not supply the producer step. CI may have none, and missing
// files leave causes unknown. Each conclusion is read by its class in the one table of
// conclusion classes (cievidence.Conclusion.Class). Only a pass or no result (success,
// neutral and skipped) counts as passed: they carry no failed work to explain. Other
// conclusions, including missing or unrecognized values, retain an unexplained entry.
// ci-ok's fail is aggregation only where it ran to a failure (ranToAFailure), since it runs
// no configuration groups of its own.
//
// A file may cover only the configuration-group step (mergebot.FailedTargetsStep),
// not other work in the job. It explains the job only when explains says the job
// failed there alone. Every other failed job is a nil entry, so mergebot.FindCause
// keeps its cause unknown and the group splits. This includes jobs that failed in
// other or several steps, had cancelled, timed-out or incomplete steps, had no
// listed steps, or uploaded no file. A job cancelled while another failed (fail-fast) never ran its tests:
// it is no entry, and it sets Cancelled, which forbids the group to land. Where no job failed, each
// cancelled job is a nil entry, an unexplained failure, and Cancelled is set too (the rule is
// beside mergebot.FailedTargetsStep). An artifact of another attempt's job is no entry.
// A listed artifact that cannot be read whole is a read error, not a final unexplained
// job: the bot retries it within its recovery reach.
func (r Reads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, name, run.ID, max(run.Attempt, 1))
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	var failed []delivery.FetchedJob
	cancelled := 0
	for _, job := range jobs {
		if job.Conclusion != nil {
			switch cievidence.Conclusion(*job.Conclusion).Class() {
			case cievidence.ClassPass, cievidence.ClassNoResult:
				continue
			case cievidence.ClassCancelled:
				cancelled++
				continue
			case cievidence.ClassFail:
				if job.Name == mergebot.CIOKCheck && ranToAFailure(job) {
					continue
				}
			}
		}
		failed = append(failed, job)
	}
	failures := mergebot.RunFailures{Cancelled: cancelled > 0}
	if len(failed) == 0 {
		failures.Files = make([][]byte, cancelled)
		return failures, nil
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.ID, "")
	if err != nil {
		return failures, err
	}
	byName := make(map[string]delivery.FetchedArtifact, len(artifacts))
	for _, artifact := range artifacts {
		byName[artifact.Name] = artifact
	}
	failures.Files = make([][]byte, len(failed))
	for k, job := range failed {
		artifact, uploaded := byName[mergebot.FailedTargetsArtifactPrefix+strconv.FormatInt(job.CheckRunID, 10)]
		if job.CheckRunID == 0 || !uploaded || !explains(job) {
			continue
		}
		data, err := delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, artifact, mergebot.FailedTargetsName, FailedTargetsLimit)
		if err != nil {
			return failures, err
		}
		failures.Files[k] = data
	}
	return failures, nil
}

// explains is whether job's failed-target file explains its failure: GitHub completed the job
// with the conclusion failure, every step it lists completed, none was cancelled or left
// unfinished, and exactly one failed, the step that runs the job's configuration groups, with
// the conclusion failure. A job GitHub lists no step of, or a step with no conclusion, is not
// explained, and neither is one whose own conclusion or a failed step's is another of the fail
// class (failedExactly).
func explains(job delivery.FetchedJob) bool {
	if job.Status != "completed" || !failedExactly(job.Conclusion) || len(job.Steps) == 0 {
		return false
	}
	groupsFailed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch cievidence.Conclusion(*step.Conclusion).Class() {
		case cievidence.ClassCancelled, cievidence.ClassNotCompleted:
			return false
		case cievidence.ClassFail:
			if step.Name != mergebot.FailedTargetsStep || groupsFailed || !failedExactly(step.Conclusion) {
				return false
			}
			groupsFailed = true
		}
	}
	return groupsFailed
}

// failedExactly is whether GitHub gave the conclusion failure, the one word of the fail class
// that a failed-target file can explain. A conclusion of the fail class that is not failure, one
// GitHub does not document or a timed_out step among them, is ambiguous evidence of what failed:
// a timed-out groups step can leave a partial file. Such a job stays unexplained, so its cause
// stays unknown.
func failedExactly(conclusion *string) bool {
	return conclusion != nil && cievidence.Conclusion(*conclusion) == cievidence.ConclusionFailure
}

// ranToAFailure is whether GitHub completed job and lists its steps, each completed with a
// conclusion that is neither cancelled nor unfinished, and one or more of them failed: the job
// ran its work and that work failed, as ci-ok's check of every job fails when another job did.
// A job that never ran its steps (action_required, startup_failure and stale list none) or was
// stopped inside one did not.
func ranToAFailure(job delivery.FetchedJob) bool {
	if job.Status != "completed" || len(job.Steps) == 0 {
		return false
	}
	failed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch cievidence.Conclusion(*step.Conclusion).Class() {
		case cievidence.ClassCancelled, cievidence.ClassNotCompleted:
			return false
		case cievidence.ClassFail:
			failed = true
		}
	}
	return failed
}

// Changes is the change of pull request number of repo at head: each file GitHub lists for it
// (delivery.ListPullRequestFiles) where the pull request is still at head, by GitHub's status of
// it: a removed file's path in Removed; an added or copied file's path in Files and Added; a
// renamed file's new path in Files and Added, and its previous path in Removed; and every other
// file's path in Files. Truncated is set when the listing is shorter than GitHub's count,
// or the head or count differs before and after the file read. A moved head names no
// historical change, and its files must not identify a cause.
func (r Reads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	end, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	change := mergebot.MemberChange{Number: number}
	if end.Head != head {
		change.Truncated = true
		return change, nil
	}
	files, err := delivery.ListPullRequestFiles(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	change.Truncated = len(files) < end.ChangedFiles
	after, err := delivery.FetchPullRequestEnd(ctx, r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.MemberChange{}, err
	}
	if after.Head != head || after.ChangedFiles != end.ChangedFiles {
		return mergebot.MemberChange{Number: number, Truncated: true}, nil
	}
	for _, f := range files {
		switch f.Status {
		case "removed":
			change.Removed = append(change.Removed, f.Filename)
		case "added", "copied", "renamed":
			change.Files, change.Added = append(change.Files, f.Filename), append(change.Added, f.Filename)
			if f.Status == "renamed" && f.PreviousFilename != "" {
				change.Removed = append(change.Removed, f.PreviousFilename)
			}
		default:
			change.Files = append(change.Files, f.Filename)
		}
	}
	return change, nil
}
