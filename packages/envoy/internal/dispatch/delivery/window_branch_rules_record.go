package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// RecordBranchRules writes rules on repo's row of merge_window_repositories in tx, where branch is
// still the row's default branch and the rules differ from the recorded ones. The window judges by
// the rules it read; the intake reads the row's required checks to know which check runs to journal
// and which statuses can make a read due.
//
// A ruleset wake made the row's rules unread (reviews_read, writeWindowSource); rules whose read
// started, at started on the database's clock, within mergewindow.RulesSettle of the latest wake's
// fence keep them unread, since that read may have answered the rules from before the change,
// however late its answer is written. The write first locks the row, which a ruleset wake holds
// from before its fence until it commits: the update then reads the fence of a wake it waited for.
// The lock and the update are two statements, since under READ COMMITTED one statement that waits
// for the wake's lock still reads the fences as they were when it began.
func RecordBranchRules(ctx context.Context, tx pgx.Tx, repo, branch string, rules mergewindow.GitHubReadinessRules, started time.Time) error {
	apps := rules.Checks.CheckApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	required := rules.Required
	if required == nil {
		required = []string{}
	}
	reviews := rules.Reviews
	// The lock takes the repository's row whatever its default branch: the update's own check of
	// the branch then runs on a row this write holds.
	if _, err := tx.Exec(ctx, `select from merge_window_repositories where repo = lower($1)
		for no key update`, repo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		with settled as (
			select not exists (select from merge_window_readiness_policy_fences p
				where p.repo = lower($1) and p.recorded_at + $11::float8 * interval '1 second' >= $12::timestamptz) as rules_read
		)
		update merge_window_repositories set required_checks = $3, required_check_apps = $4::jsonb, merge_queue = $5,
			required_approving_review_count = $6, require_code_owner_review = $7, require_last_push_approval = $8,
			required_review_thread_resolution = $9, required_reviewers = $10, reviews_read = settled.rules_read
		from settled
		where repo = lower($1) and default_branch = $2
			and (required_checks, required_check_apps, merge_queue, required_approving_review_count, require_code_owner_review,
				require_last_push_approval, required_review_thread_resolution, required_reviewers, reviews_read)
			is distinct from ($3, $4::jsonb, $5, $6, $7, $8, $9, $10, settled.rules_read)`,
		repo, branch, required, apps, rules.Checks.MergeQueue, reviews.Approvals, reviews.CodeOwners,
		reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers, mergewindow.RulesSettle.Seconds(), started)
	return err
}

// RecordBranchRules records rules the reader read (RecordBranchRules), so the merge window's
// evaluator given this reader records the rules it reads (mergewindow.BranchRulesRecorder).
func (r *BranchRulesReader) RecordBranchRules(ctx context.Context, tx pgx.Tx, repo, branch string, rules mergewindow.GitHubReadinessRules, started time.Time) error {
	return RecordBranchRules(ctx, tx, repo, branch, rules, started)
}
