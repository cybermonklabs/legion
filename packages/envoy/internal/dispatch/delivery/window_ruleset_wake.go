package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// writeRulesetWake writes the wake-up of a ruleset delivery (windowRulesetSource) of each repository
// it names (source.wakes), in the transaction that claims the delivery (applyWindowSourceTx).
func writeRulesetWake(ctx context.Context, tx pgx.Tx, source windowSource) error {
	// A ruleset change can change what each pull request's GitHub facts answer: a review
	// decision or the runs a read kept answer the rules read with them. So the change drops the
	// rules each observation was read under, but for a pull request merged at the observed head,
	// whose review may still wait for a required check those rules name: it keeps its rules
	// (readMergedReviewChecks reads the checks; invalidateWindowReadiness keeps them the same
	// way). The change drops GitHub's review decision too, which no reader then
	// takes as current (the window's judgment, a workflow task's readiness, whose write trigger
	// owes the task a new answer), with the non_candidate mark, which that decision can set and
	// the intake reads to pass over a pull request's statuses (the readiness sweep drops it from
	// facts it leaves unread too), and owes a readiness read of each pull request of the woken
	// repositories, one with no observation yet too: the read stores facts only under rules
	// read after this invalidation, and after the settle margin past it
	// (storeReadinessSubject).
	//
	// The wake first takes, shared, the lock each repository's record of its default branch holds
	// alone (LockRepositoryHeadWrites), the record that creates the repository's merge window
	// row (writeRepositoryBranch): a row created before the wake is seen by the wake's row lock,
	// and one created after waits for the wake's fence. The repository's row is locked next, as
	// a push to its default branch locks it before the facts rows (recordWindowPush, then
	// invalidateWindowReadiness), so the two wait in one order. A readiness write holds the row
	// shared from before it inserts a pull request's first facts row until it commits, and
	// stores nothing without the row (storeReadinessSubject): a write that committed first is
	// among the rows this wake drops, and one that waits reads this wake's fence. Facts rows
	// lock in key order, as every other writer of them takes them.
	if err := LockRepositoryHeadWrites(ctx, tx, source.wakes); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select from merge_window_repositories where repo = any($1::text[])
		order by repo for no key update`, source.wakes); err != nil {
		return err
	}
	const drop = `with owed as (
			select repo, number from pull_request_window_facts
			where repo = any($3::text[])
			order by repo, number for update),
		invalidated as (
			update pull_request_window_facts f
			set github_readiness = jsonb_set((case when (
				select h.state = 'merged' and h.head_sha = f.github_readiness->>'head'
					and h.base_ref = f.github_readiness->>'base_ref'
					and h.pull_repository_id::text = f.github_readiness->>'repository_id'
					and h.pull_request_id::text = f.github_readiness->>'pull_id'
				from pull_request_heads h where lower(h.repo) = f.repo and h.number = f.number
				order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C" limit 1
			) then f.github_readiness else jsonb_set(f.github_readiness, '{rules}', 'null'::jsonb) end)
				- 'non_candidate', '{review}', 'null'::jsonb),
				github_readiness_invalidated_at = clock_timestamp()
			from owed where f.repo = owed.repo and f.number = owed.number)
		select pg_notify($1, ''), pg_notify($2, '') where cardinality($3::text[]) > 0`
	if _, err := tx.Exec(ctx, drop, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel, source.wakes); err != nil {
		return err
	}
	// The repository's own fence holds the wake for a pull request with no facts row yet, whose
	// first read may have begun before it, and times the settle margin. The rules recorded on
	// the repository's row are unread until a read of them after the margin
	// (mergewindow.recordBranchRules): until then the intake journals each status, not only
	// those of the checks the old rules required. The row takes the reserved ruleset id and a
	// deleted ruleset's witness, the form the release before this one reads as met
	// (mergewindow.RulesetWakeFenceID).
	if _, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences as p (repo, ruleset_id, recorded_at, witness)
		select repo, $2::bigint, clock_timestamp(), jsonb_build_object('action', 'deleted', 'id', $2::bigint) from unnest($1::text[]) repo
		on conflict (repo, ruleset_id) do update set recorded_at = greatest(p.recorded_at, excluded.recorded_at)`,
		source.wakes, mergewindow.RulesetWakeFenceID); err != nil {
		return err
	}
	// The release before this one also stored a row for each ruleset delivered to it, under the
	// ruleset's own id and with the ruleset's rules whole, and fails each of its reads where those
	// rules are not the rules GitHub applies now: after a roll back, a rule changed since such a row
	// was stored (the change this wake follows, or one no delivery reported) leaves every pull
	// request of the repository unread. This build reads only the time of the rows, and the wake's
	// own row is the latest, so the wake deletes every other row of its repositories.
	if _, err := tx.Exec(ctx, `delete from merge_window_readiness_policy_fences where repo = any($1::text[]) and ruleset_id <> $2`,
		source.wakes, mergewindow.RulesetWakeFenceID); err != nil {
		return err
	}
	// The wake is an event of the window's decision journal: one entry for each repository it wakes,
	// keyed by the delivery's GUID. writeWindowEvent writes no second entry of a GUID, so a
	// redelivery that runs the wake again, its applied_deliveries row gone, journals nothing more.
	for _, repo := range source.wakes {
		if err := writeWindowEvent(ctx, tx, repo, windowEvent{kind: "ruleset_changed", id: source.delivery}); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `update merge_window_repositories set reviews_read = false where repo = any($1::text[]) and reviews_read`,
		source.wakes)
	return err
}
