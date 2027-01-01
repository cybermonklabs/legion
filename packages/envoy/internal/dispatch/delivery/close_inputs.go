package delivery

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owePullRequestInputs owes, in tx, a close-inputs mark to each refused close that reads one of the
// pull requests numbers of repo, or that is one of issues: the issues a row of the pull request
// named before the write (store.OweCloseInputs). A write of a pull request's stored head calls it
// in its own transaction.
func owePullRequestInputs(ctx context.Context, tx pgx.Tx, repo string, numbers []int, issues ...*string) error {
	return store.RunWrite(ctx, tx, oweClosePullInputs(ctx, repo, numbers, issues...))
}

// oweClosePullInputs is owePullRequestInputs as a step of a write batch, for a caller that sends
// the mark with its own statements.
func oweClosePullInputs(ctx context.Context, repo string, numbers []int, issues ...*string) func(*store.WriteBatch) error {
	changed := store.CloseInputs{Input: model.CloseInputPullRequest}
	for _, number := range numbers {
		changed.PullRepos = append(changed.PullRepos, strings.ToLower(repo))
		changed.PullNumbers = append(changed.PullNumbers, number)
	}
	for _, issue := range issues {
		if issue != nil && *issue != "" {
			changed.Issues = append(changed.Issues, *issue)
		}
	}
	return store.OweCloseInputs(ctx, changed)
}

// execHeadWrite runs sql, a write of the stored head of pull request number of repo, as
// execDiscoveryWrite does, and owes the refused closes that read the pull request a close-inputs
// mark in the same transaction (owePullRequestInputs).
func execHeadWrite(ctx context.Context, pool *store.Pool, repo string, number int, sql string, args ...any) error {
	return duty.WriteFenced(store.AsideFromRequest(ctx), pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		return owePullRequestInputs(ctx, tx, repo, []int{number})
	})
}

// oweDeployInputs owes each refused close a mark for a recorded deploy. A close reads the current
// deploys of each repository a check of it names, which need not be the issue's own, so the mark
// reaches every refused close (CloseInputs.Everywhere).
func oweDeployInputs(ctx context.Context, tx pgx.Tx) error {
	return store.RunWrite(ctx, tx, store.OweCloseInputs(ctx, store.CloseInputs{Input: model.CloseInputDeploy, Everywhere: true}))
}
