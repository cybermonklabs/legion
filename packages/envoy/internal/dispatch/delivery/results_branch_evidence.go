package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errDefaultBranchNotRecorded = errors.New("the repository's default branch has not been recorded")

// RecordResultsDefaultBranch keeps the repository object observed on a pull
// request or push, independent of delivery settings or the merge window.
func RecordResultsDefaultBranch(ctx context.Context, q refs.Execer, repo, branch string, at time.Time) error {
	if repo == "" || branch == "" || at.IsZero() {
		return nil
	}
	_, err := q.Exec(ctx, `
		insert into results_default_branches as old (repo, branch, observed_at)
		values (lower($1), $2, $3)
		on conflict (repo) do update
		set branch = case when old.observed_at = excluded.observed_at then '' else excluded.branch end,
		    observed_at = excluded.observed_at
		where old.observed_at < excluded.observed_at or
			(old.observed_at = excluded.observed_at and old.branch <> excluded.branch)
	`, repo, branch, at)
	return err
}

// ResultsDefaultBranch reads the observed repository object without a GitHub request.
func ResultsDefaultBranch(ctx context.Context, q store.Queryer, repo string) (string, RepositoryRead, error) {
	var branch string
	err := q.QueryRow(ctx, `select branch from results_default_branches where repo = lower($1)`, repo).Scan(&branch)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && branch == "" {
		return "", RepositoryReadFailed, errDefaultBranchNotRecorded
	}
	if err != nil {
		return "", RepositoryReadFailed, fmt.Errorf("read the stored default branch of %s: %w", repo, err)
	}
	return branch, RepositoryReadable, nil
}

// RecordResultsPush records the new tip before any comparison reads. It carries
// a stored no forward only across a complete, contiguous push. A forced or
// incomplete push makes an old no unread until a comparison proves the new tip.
func RecordResultsPush(ctx context.Context, pool *store.Pool, repo, branch, before, after, defaultBranch, completeSHAs string, at time.Time) error {
	if repo == "" || branch == "" || at.IsZero() || !commitid.Valid(after) {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := RecordResultsDefaultBranch(ctx, tx, repo, defaultBranch, at); err != nil {
		return err
	}
	var previous *string
	err = tx.QueryRow(ctx, `select tip from results_branch_tips where repo = lower($1) and branch = $2 for update`, repo, branch).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var tip *string
	if !commitid.Zero(after) {
		tip = &after
	}
	var stored *string
	err = tx.QueryRow(ctx, `
		insert into results_branch_tips as old (repo, branch, tip, observed_at)
		values (lower($1), $2, $3, $4)
		on conflict (repo, branch) do update
		set tip = case when old.observed_at = excluded.observed_at then null else excluded.tip end,
		    observed_at = excluded.observed_at
		where old.observed_at < excluded.observed_at or
			(old.observed_at = excluded.observed_at and old.tip is distinct from excluded.tip)
		returning tip
	`, repo, branch, tip, at).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if previous != nil && *previous == before && stored != nil && *stored == after && completeSHAs != "" {
		commits := strings.Split(completeSHAs, ",")
		if _, err := tx.Exec(ctx, `
			update branch_commits
			set on_branch = sha = any($4), compared_tip = $5, checked_at = $6
			where repo = lower($1) and branch = $2 and not on_branch and compared_tip = $3
		`, repo, branch, before, commits, after, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
			select distinct lower($1), $2, merge_commit_sha, true, $3
			from pull_request_heads where lower(repo) = lower($1) and state = 'merged' and merge_commit_sha = any($4)
			on conflict (repo, commit_sha, merge_sha) do nothing
		`, repo, after, at, commits); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

var ErrResultsBranchNotRecorded = errors.New("the branch comparison has not been recorded for the current tip")

// ResultsBranchAnswers returns only proved branch membership. A no is valid
// only at the exact stored tip the comparison used.
func ResultsBranchAnswers(ctx context.Context, q store.Queryer, repo, branch string, shas []string) (map[string]BranchAnswer, error) {
	rows, err := q.Query(ctx, `
		select distinct wanted.sha, case
			when answers.on_branch or wanted.sha = tips.tip then true
			when answers.compared_tip = tips.tip then answers.on_branch
		end as on_branch
		from unnest($3::text[]) as wanted(sha)
		left join results_branch_tips tips on tips.repo = lower($1) and tips.branch = $2
		left join branch_commits answers on answers.repo = lower($1) and answers.branch = $2 and answers.sha = wanted.sha
	`, repo, branch, shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	answers := make(map[string]BranchAnswer, len(shas))
	for rows.Next() {
		var sha string
		var carries *bool
		if err := rows.Scan(&sha, &carries); err != nil {
			return nil, err
		}
		if carries != nil {
			if *carries {
				answers[sha] = BranchCarries
			} else {
				answers[sha] = BranchDoesNotCarry
			}
		}
	}
	return answers, rows.Err()
}

// PrepareResultsBranchAnswer is the write-side proof of membership. It never
// compares against a movable ref: a no records the full tip GitHub compared.
func PrepareResultsBranchAnswer(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, branch, sha string) error {
	answers, err := ResultsBranchAnswers(ctx, pool, repo, branch, []string{sha})
	if err != nil || answers[sha] != BranchUnknown {
		return err
	}
	var tip *string
	err = pool.QueryRow(ctx, `select tip from results_branch_tips where repo = lower($1) and branch = $2`, repo, branch).Scan(&tip)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	owner, name, token, err := repositoryRead(ctx, client, repo)
	if err != nil {
		return err
	}
	if tip == nil {
		observed := time.Now()
		head, err := client.Branch(ctx, token, owner, name, branch)
		if err != nil {
			return err
		}
		if !commitid.Valid(head) || commitid.Zero(head) {
			return ErrResultsBranchNotRecorded
		}
		if err := RecordResultsPush(ctx, pool, repo, branch, "", head, "", "", observed); err != nil {
			return err
		}
		tip = &head
	}
	carries := *tip == sha
	if !carries {
		carries, err = client.CommitOnBranch(ctx, token, owner, name, *tip, sha)
		if err != nil {
			return err
		}
	}
	tag, err := pool.Exec(ctx, `
		insert into branch_commits as previous (repo, branch, sha, on_branch, compared_tip, checked_at)
		select lower($1), $2, $3, $4, $5, clock_timestamp()
		where $4::boolean or exists (
			select 1 from results_branch_tips where repo = lower($1) and branch = $2 and tip = $5
		)
		on conflict (repo, branch, sha) do update
		set on_branch = previous.on_branch or excluded.on_branch,
		    compared_tip = excluded.compared_tip,
		    checked_at = excluded.checked_at
	`, repo, branch, sha, carries, *tip)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrResultsBranchNotRecorded
	}
	return err
}

// repairResultsBranchAnswers revisits previously known negatives made stale by
// a push. It reads the existing facts rather than scheduling a second queue.
func repairResultsBranchAnswers(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, branch string) error {
	if client == nil {
		return nil
	}
	rows, err := pool.Query(ctx, `
		select answers.repo, answers.branch, answers.sha
		from branch_commits answers
		join results_branch_tips tips using (repo, branch)
		where not answers.on_branch and tips.tip is not null
			and answers.compared_tip is distinct from tips.tip
			and ($1 = '' or answers.repo = lower($1) and answers.branch = $2)
		order by answers.checked_at desc, answers.repo, answers.branch, answers.sha
		limit 16
	`, repo, branch)
	if err != nil {
		return err
	}
	type pair struct{ repo, branch, sha string }
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair, error) {
		var p pair
		err := row.Scan(&p.repo, &p.branch, &p.sha)
		return p, err
	})
	if err != nil {
		return err
	}
	ctx = githubrate.WithResultsRepair(ctx)
	var failed error
	for _, p := range pairs {
		err := PrepareResultsBranchAnswer(ctx, pool, client, p.repo, p.branch, p.sha)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s %s at %s: %w", p.repo, p.branch, p.sha, err))
		}
		if ctx.Err() != nil || errors.Is(err, githubapp.ErrResultsRepairBudgetExhausted) {
			break
		}
	}
	return failed
}

// repairMergedResultPairs prepares the facts that become necessary when a pull
// request merges with results already recorded. The merge and the recorded
// results themselves identify missing pairs for intake and for later passes.
func repairMergedResultPairs(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo string, number int) error {
	if client == nil {
		return nil
	}
	rows, err := pool.Query(ctx, `
		select distinct lower(h.repo), h.base_ref, r.commit_sha, h.merge_commit_sha
		from check_results r
		join pull_request_heads h on h.state = 'merged' and h.merge_commit_sha is not null
		where r.comparison_phase in ('after_merge', 'default_branch')
			and ($1 = '' or lower(h.repo) = lower($1) and h.number = $2)
			and (
				(r.commit_repo is null and h.issue_key = r.check_issue_key)
				or (lower(r.commit_repo) = lower(h.repo) and exists (
					select 1 from issue_external_links link
					where link.issue_key = r.check_issue_key and lower(link.url) = lower(h.url)
				))
			)
			and not exists (select 1 from check_result_retractions retracted where retracted.result_id = r.id)
			and (
				(r.commit_sha <> h.merge_commit_sha and not exists (
					select 1 from commit_holds holds where holds.repo = lower(h.repo)
						and holds.commit_sha = r.commit_sha and holds.merge_sha = h.merge_commit_sha
				))
				or (h.base_ref <> '' and not exists (
					select 1 from branch_commits answer
					left join results_branch_tips tip using (repo, branch)
					where answer.repo = lower(h.repo) and answer.branch = h.base_ref and answer.sha = r.commit_sha
						and (answer.on_branch or answer.compared_tip = tip.tip)
				) and not exists (
					select 1 from results_branch_tips tip
					where tip.repo = lower(h.repo) and tip.branch = h.base_ref and tip.tip = r.commit_sha
				))
			)
		order by 1, 2, 3, 4
		limit 16
	`, repo, number)
	if err != nil {
		return err
	}
	type pair struct{ repo, branch, commit, merge string }
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair, error) {
		var p pair
		err := row.Scan(&p.repo, &p.branch, &p.commit, &p.merge)
		return p, err
	})
	if err != nil {
		return err
	}
	ctx = githubrate.WithResultsRepair(ctx)
	branches := &Branches{}
	var failed error
	for _, p := range pairs {
		if p.commit != p.merge {
			_, err := branches.CommitHolds(ctx, pool, client, p.repo, p.commit, p.merge, time.Now())
			failed = errors.Join(failed, err)
			if ctx.Err() != nil || errors.Is(err, githubapp.ErrResultsRepairBudgetExhausted) {
				break
			}
		}
		if p.branch != "" {
			err := PrepareResultsBranchAnswer(ctx, pool, client, p.repo, p.branch, p.commit)
			failed = errors.Join(failed, err)
			if ctx.Err() != nil || errors.Is(err, githubapp.ErrResultsRepairBudgetExhausted) {
				break
			}
		}
	}
	return failed
}

func (r *Reconcile) reconcileResultsEvidence(ctx context.Context) error {
	if r.github == nil {
		return nil
	}
	claim, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := r.pool.Listener(claim)
	if err != nil {
		return fmt.Errorf("open results repair priority connection: %w", err)
	}
	defer func() {
		closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer done()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(claim, `select pg_advisory_lock_shared(hashtextextended($1, 0))`, githubrate.ResultsRepairPriorityKey); err != nil {
		return fmt.Errorf("hold results repair priority: %w", err)
	}
	return errors.Join(
		repairResultsBranchAnswers(ctx, r.pool, r.github, "", ""),
		repairMergedResultPairs(ctx, r.pool, r.github, "", 0),
	)
}
