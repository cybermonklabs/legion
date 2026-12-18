package mergebot

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

var errTreeReadBudget = errors.New("merge bot reconciliation read budget exhausted")

// treeReadBudget is the GitHub reads one tree step may still make.
type treeReadBudget int

func (b *treeReadBudget) take() error {
	if *b <= 0 {
		return errTreeReadBudget
	}
	*b--
	return nil
}

// treePass keeps one read allowance across both resume scans and reconciliation.
// The narrow adapter charges before every reader operation, including failed reads.
type treePass struct {
	*Bot
	TreeGitHub TreeCheckReads
	reads      *treeReadBudget
}

type budgetedTreeReads struct {
	inner TreeCheckReads
	reads *treeReadBudget
}

func (r budgetedTreeReads) PullRequest(ctx context.Context, repo string, number int) (PullRequestState, error) {
	if err := r.reads.take(); err != nil {
		return PullRequestState{}, err
	}
	return r.inner.PullRequest(ctx, repo, number)
}
func (r budgetedTreeReads) RunJobs(ctx context.Context, repo string, run int64) ([]RunJob, error) {
	if err := r.reads.take(); err != nil {
		return nil, err
	}
	return r.inner.RunJobs(ctx, repo, run)
}
func (r budgetedTreeReads) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	if err := r.reads.take(); err != nil {
		return "", err
	}
	return r.inner.CommitTree(ctx, repo, sha)
}
func (r budgetedTreeReads) MergeBase(ctx context.Context, repo, head string) (string, error) {
	if err := r.reads.take(); err != nil {
		return "", err
	}
	return r.inner.MergeBase(ctx, repo, head)
}
func (r budgetedTreeReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]StagingRun, error) {
	if err := r.reads.take(); err != nil {
		return nil, err
	}
	return r.inner.IntentRuns(ctx, repo, sha, intent)
}
func (r budgetedTreeReads) CheckRunsByExternalID(ctx context.Context, repo, sha, external string) ([]int64, error) {
	if err := r.reads.take(); err != nil {
		return nil, err
	}
	return r.inner.CheckRunsByExternalID(ctx, repo, sha, external)
}
func (r budgetedTreeReads) TreeCheckRuns(ctx context.Context, repo, head, name, external string) ([]githubapp.CheckRun, error) {
	if err := r.reads.take(); err != nil {
		return nil, err
	}
	return r.inner.TreeCheckRuns(ctx, repo, head, name, external)
}
