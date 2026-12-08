// Package mergebotgithub answers the merge bot's reads of GitHub (mergebot.GitHubReads) through
// Dispatch's GitHub App, with delivery's readers of runs, artifacts and pull requests. It reads
// and writes nothing else: the bot's print mode holds GitHub through these reads alone.
package mergebotgithub

import (
	"context"
	"errors"
	"strconv"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// GitHubCaller is the caller kind of every call the merge bot makes to GitHub
// (githubrate.WithCaller), so Dispatch's GitHub rate reading counts them apart from every other
// caller's.
const GitHubCaller = "merge_bot"

// FailedTargetsLimit bounds one failed-target file and its artifact's zip (delivery.ReadArtifactFile):
// a target's inputs are about 2 MB at the whole tree of cybermonklabs/legion (mergebot's
// FailedTargetsFile), so a file holds a dozen such targets within it, and one past it names no
// cause.
const FailedTargetsLimit = 32 << 20

// Reads is mergebot.GitHubReads on client, the App's. Each read of a page waits between its tries
// on clock, as delivery's readers ask.
type Reads struct {
	client *githubapp.Client
	clock  clock.Clock
}

var _ mergebot.GitHubReads = Reads{}

// New is the reads on client, waiting between a page's tries on the real clock.
func New(client *githubapp.Client) Reads { return Reads{client: client, clock: clock.Real()} }

// PullRequest reads pull request number of repo (delivery.FetchPullRequestEnd): its head now, and
// whether and when it merged.
func (r Reads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	end, err := delivery.FetchPullRequestEnd(githubrate.WithCaller(ctx, GitHubCaller), r.clock, r.client, owner, name, number)
	if err != nil {
		return mergebot.PullRequestState{}, err
	}
	state := mergebot.PullRequestState{Head: end.Head, Merged: end.Merged}
	if end.MergedAt != nil {
		state.MergedAt = end.MergedAt.UTC()
	}
	return state, nil
}

// MergeGroupRuns lists the workflow runs of repo's merge group at sha
// (delivery.ListMergeGroupRuns), each with its attempt (1 where GitHub names none), whether it
// completed, its conclusion and when it completed.
func (r Reads) MergeGroupRuns(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, err
	}
	fetched, err := delivery.ListMergeGroupRuns(githubrate.WithCaller(ctx, GitHubCaller), r.clock, r.client, owner, name, sha)
	if err != nil {
		return nil, err
	}
	runs := make([]mergebot.GroupRun, len(fetched))
	for k, f := range fetched {
		run := mergebot.GroupRun{ID: f.RunID, Attempt: 1, Completed: f.Status == "completed"}
		if f.RunAttempt != nil {
			run.Attempt = *f.RunAttempt
		}
		if f.Conclusion != nil {
			run.Conclusion = *f.Conclusion
		}
		if f.CompletedAt != nil {
			run.CompletedAt = f.CompletedAt.UTC()
		}
		runs[k] = run
	}
	return runs, nil
}

// FailedTargets is what the jobs of run's attempt say of its failure (mergebot.RunFailures): the
// failed-target file of each failed job, in the jobs' order, and whether a job was cancelled beside
// them. Each file is the run's artifact named mergebot.FailedTargetsArtifactPrefix and the job's
// check run id, the `job.check_run_id` the job uploads it under, which GitHub's listing of the
// attempt's jobs gives in each job's check_run_url (delivery.FetchedJob.CheckRunID). A failed job
// is one GitHub concluded failure or timed_out, and a cancelled job one it concluded cancelled, but
// for ci-ok (mergebot.CIOKCheck), which fails for any other job's failure and runs no target of
// its own.
//
// The file covers the targets of the step that runs the job's configuration groups
// (mergebot.FailedTargetsStep) and nothing else the job runs (.github/ci-notes/ci.md, "Which pull
// request a failed target names"), so it explains its job only where explains says the job failed
// there alone. Every other failed job is a nil entry, so the cause is unknown (mergebot.FindCause)
// and the group splits: one that failed in another step, or in that step and another, one a step
// of which was cancelled, timed out or did not complete, one whose steps GitHub did not list, and
// one that uploaded no file. A job cancelled while another failed (fail-fast) never ran its tests:
// it is no entry, and it sets Cancelled, which forbids the group to land. Where no job failed, each
// cancelled job is a nil entry, an unexplained failure, and Cancelled is set too (the rule is
// beside mergebot.FailedTargetsStep). An artifact of another attempt's job is no entry. An
// artifact GitHub no longer holds, or one this read cannot take whole, is a nil entry too; any
// other failure of a read is an error, and the bot reads the run again at its next step.
func (r Reads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, name, run.ID, max(run.Attempt, 1))
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	var failed []delivery.FetchedJob
	cancelled := 0
	for _, job := range jobs {
		if job.Conclusion == nil || job.Name == mergebot.CIOKCheck {
			continue
		}
		switch *job.Conclusion {
		case "failure", "timed_out":
			failed = append(failed, job)
		case "cancelled":
			cancelled++
		}
	}
	failures := mergebot.RunFailures{Cancelled: cancelled > 0}
	if len(failed) == 0 {
		failures.Files = make([][]byte, cancelled)
		return failures, nil
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.ID, "")
	if err != nil {
		return mergebot.RunFailures{}, err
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
		switch {
		case errors.Is(err, delivery.ErrArtifactNotFound), errors.Is(err, delivery.ErrArtifactTooLarge),
			errors.Is(err, delivery.ErrArtifactDigestMismatch), errors.Is(err, delivery.ErrArtifactShape):
			data = nil
		case err != nil:
			return mergebot.RunFailures{}, err
		}
		failures.Files[k] = data
	}
	return failures, nil
}

// explains is whether job's failed-target file explains its failure: GitHub completed the job with
// the conclusion failure, every step it lists completed, none was cancelled or timed out, and
// exactly one failed, the step that runs the job's configuration groups. A job GitHub lists no
// step of, or a step with no conclusion, is not explained.
func explains(job delivery.FetchedJob) bool {
	if job.Status != "completed" || job.Conclusion == nil || *job.Conclusion != "failure" || len(job.Steps) == 0 {
		return false
	}
	groupsFailed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch *step.Conclusion {
		case "cancelled", "timed_out":
			return false
		case "failure":
			if step.Name != mergebot.FailedTargetsStep || groupsFailed {
				return false
			}
			groupsFailed = true
		}
	}
	return groupsFailed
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
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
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
		case "added", "copied":
			change.Files, change.Added = append(change.Files, f.Filename), append(change.Added, f.Filename)
		case "renamed":
			change.Files, change.Added = append(change.Files, f.Filename), append(change.Added, f.Filename)
			if f.PreviousFilename != "" {
				change.Removed = append(change.Removed, f.PreviousFilename)
			}
		default:
			change.Files = append(change.Files, f.Filename)
		}
	}
	return change, nil
}
