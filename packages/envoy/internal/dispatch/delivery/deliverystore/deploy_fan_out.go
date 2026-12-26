package deliverystore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var claimDeployFanOut = store.NewStatement("delivery.claimDeployFanOut", `select `+deployColumns+`, fan_out_cursor from deploys
	where fanned_out_at is null order by id limit 1 for no key update skip locked`, store.Lock)

var completeDeployFanOut = store.NewStatement("delivery.completeDeployFanOut", `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, store.Write)

var advanceDeployFanOutCursor = store.NewStatement("delivery.advanceDeployFanOutCursor", `update deploys set fan_out_cursor = $2 where id = $1`, store.Write)

var liveCheckIssues = store.NewStatement("delivery.liveCheckIssues", `with recursive subjects as (
		select distinct candidate.issue_key as key
		from check_results r
		cross join lateral (values (r.issue_key), (r.check_issue_key)) candidate(issue_key)
		join issues issue on issue.key = candidate.issue_key and issue.closed_at is null and issue.key > $3
		where r.check_subject in ('production', 'graph')
			and (r.check_program = $1 or r.check_program = '')
			and not exists (select 1 from check_result_retractions x where x.result_id = r.id)
	), `+refs.IssueRepoTerms+`
	select i.key
	from issues i `+refs.IssueRepoJoin+`
	where i.key in (select key from subjects)
		and not `+refs.IssueRepoTooDeep+` and lower(`+refs.IssueRepoResolved+`) = lower($2)
	order by i.key
	limit $4`, store.Read)

// ClaimDeployFanOut locks the next unannounced deploy row and returns its resume cursor.
func ClaimDeployFanOut(ctx context.Context, tx pgx.Tx) (deploy deliverydata.Deploy, cursor string, found bool, err error) {
	var raw *string
	deploy, err = scanDeploy(claimDeployFanOut.QueryRow(ctx, tx), &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return deliverydata.Deploy{}, "", false, nil
	}
	if err != nil {
		return deliverydata.Deploy{}, "", false, err
	}
	if raw != nil {
		cursor = *raw
	}
	return deploy, cursor, true, nil
}

// CompleteDeployFanOut marks a deploy row announced and clears its cursor.
func CompleteDeployFanOut(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := completeDeployFanOut.Exec(ctx, tx, id)
	return err
}

// AdvanceDeployFanOutCursor saves the last announced issue key so the next batch resumes after it.
func AdvanceDeployFanOutCursor(ctx context.Context, tx pgx.Tx, id int64, cursor string) error {
	_, err := advanceDeployFanOutCursor.Exec(ctx, tx, id, cursor)
	return err
}

// LiveCheckIssues returns open issues with active production or graph checks for the repository and program past after.
func LiveCheckIssues(ctx context.Context, db store.Queryer, repo, program, after string, limit int) ([]string, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]string, error) {
		rows, err := liveCheckIssues.Query(ctx, tx, program, repo, after, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}
