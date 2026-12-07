// Package mergebotgithub answers the merge bot's reads of GitHub (mergebot.GitHubReads) through
// Dispatch's GitHub App, with delivery's readers of runs, artifacts and pull requests. It reads
// and writes nothing else: the bot's print mode holds GitHub through these reads alone.
package mergebotgithub

import (
	"context"
	"errors"
	"strings"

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

// FailedTargets is the failed-target file of each failed job of run's attempt: the bytes of each
// artifact of the run whose name begins mergebot.FailedTargetsArtifactPrefix, and a nil entry for
// each failed job beyond them, so a failed job that wrote no file makes the cause unknown
// (mergebot.FindCause).
//
// Neither GitHub's listing of a run's artifacts nor its listing of the jobs names the other, so
// the two are matched by count: a Bazel leg writes its file only when its command failed, and the
// step of a job that runs after a failed step does not run, so a failed job wrote one file or
// none. A failed job is one GitHub concluded failure or timed_out, but for ci-ok
// (mergebot.CIOKCheck), which fails for any other job's failure and runs no target of its own. An
// artifact GitHub no longer holds, or one this read cannot take whole, is a nil entry too; any
// other failure of a read is an error, and the bot reads the run again at its next step.
func (r Reads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) ([][]byte, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, err
	}
	ctx = githubrate.WithCaller(ctx, GitHubCaller)
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, name, run.ID, max(run.Attempt, 1))
	if err != nil {
		return nil, err
	}
	failed := 0
	for _, job := range jobs {
		if job.Conclusion != nil && (*job.Conclusion == "failure" || *job.Conclusion == "timed_out") && job.Name != mergebot.CIOKCheck {
			failed++
		}
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.ID, "")
	if err != nil {
		return nil, err
	}
	var files [][]byte
	for _, artifact := range artifacts {
		if !strings.HasPrefix(artifact.Name, mergebot.FailedTargetsArtifactPrefix) {
			continue
		}
		data, err := delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, artifact, mergebot.FailedTargetsName, FailedTargetsLimit)
		switch {
		case errors.Is(err, delivery.ErrArtifactNotFound), errors.Is(err, delivery.ErrArtifactTooLarge),
			errors.Is(err, delivery.ErrArtifactDigestMismatch), errors.Is(err, delivery.ErrArtifactShape):
			data = nil
		case err != nil:
			return nil, err
		}
		files = append(files, data)
	}
	for len(files) < failed {
		files = append(files, nil)
	}
	return files, nil
}

// Changes is the change of pull request number of repo at head: each file GitHub lists for it
// (delivery.ListPullRequestFiles) where the pull request is still at head, by GitHub's status of
// it: a removed file's path in Removed; an added or copied file's path in Files and Added; a
// renamed file's new path in Files and Added, and its previous path in Removed; and every other
// file's path in Files. Truncated is set where the listing holds fewer files than GitHub counts for
// the change. A pull request at another head now is Truncated with no file: its files now are not
// the change its merge group held.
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
