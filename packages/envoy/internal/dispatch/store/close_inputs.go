package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CloseInputs names a write that changed an input of the close check, and the issues whose close
// check reads that input: each issue of Projects, and each issue with a pull request or a check
// result at one of the commits of Repos, where Repos[i] holds Commits[i].
type CloseInputs struct {
	Input    string
	Projects []string
	Repos    []string
	Commits  []string
}

type closingIssuesKey struct{}

// WithClosingIssues marks the issues whose own close runs under ctx. A write under ctx owes no
// close-inputs mark to them: their close reads what the write stores, and a wake would move the
// revision that the close judges.
func WithClosingIssues(ctx context.Context, keys ...string) context.Context {
	held, _ := ctx.Value(closingIssuesKey{}).([]string)
	return context.WithValue(ctx, closingIssuesKey{}, append(append([]string{}, held...), keys...))
}

func closingIssues(ctx context.Context) []string {
	held, _ := ctx.Value(closingIssuesKey{}).([]string)
	return append([]string{}, held...)
}

// CloseRefusedCodes are the refusals that a change of a close check input can lift.
var CloseRefusedCodes = []string{"CLOSE_CHECK_PENDING", "CLOSE_CHECK_FAILED", "CLOSE_DELIVERY_MISSING"}

// OweCloseInputs records, in tx, a mark of changed.Input in check_states_owed for each open issue
// that changed reaches whose close stands refused (CloseRefusedCodes at the issue's current
// revision), except the issues whose own close runs under ctx (WithClosingIssues). It takes no lock
// on the issues. The check-states settler takes each mark in a transaction of its own under the
// issue's owner lock and, while the close still stands refused, appends issue.close_inputs_changed
// there. The event moves the issue's revision, so the daemon's project stream wakes a pass that
// sends the close again under a new request id.
func OweCloseInputs(ctx context.Context, tx pgx.Tx, changed CloseInputs) error {
	if changed.Input == "" {
		return fmt.Errorf("owe a close-inputs mark: the write names no input")
	}
	if len(changed.Repos) != len(changed.Commits) {
		return fmt.Errorf("owe a close-inputs mark of %s: %d repositories for %d commits", changed.Input, len(changed.Repos), len(changed.Commits))
	}
	if len(changed.Projects) == 0 && len(changed.Commits) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		with at (repo, sha) as (select lower(repo), sha from unnest($4::text[], $5::text[]) as given (repo, sha)),
		marked as (
			insert into check_states_owed (issue_key, close_input)
			select distinct i.key, $1
			from issue_close_requests r
			join issues i on i.key = r.issue_key and r.revision = i.last_seq and i.status <> 'done'
			where r.outcome = 'refused' and r.code = any($6::text[]) and i.key <> all($2::text[])
				and (i.project_key = any($3::text[])
					or exists (select 1 from pull_request_heads h join at on at.repo = lower(h.repo)
						where h.issue_key = i.key and at.sha in (h.head_sha, h.merge_commit_sha))
					or exists (select 1 from check_results c join at on at.sha = c.commit_sha
						where c.issue_key = i.key and (c.commit_repo is null or lower(c.commit_repo) = at.repo)))
			returning 1
		)
		select pg_notify('dispatch_check_states_owed', '') from (select 1 from marked limit 1) one`,
		changed.Input, closingIssues(ctx), changed.Projects, changed.Repos, changed.Commits, CloseRefusedCodes); err != nil {
		return fmt.Errorf("owe a close-inputs mark of %s to the refused closes it reaches: %w", changed.Input, err)
	}
	return nil
}
