package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func acknowledgeWorkHandover(ctx context.Context, tx pgx.Tx, issue engineIssue, receiving string) error {
	row, err := tx.Exec(ctx, `
		insert into work_handover_acknowledgements
		    (issue_key, receiving_parent, previous_parent, custodian_session, claimed_at, run_epoch, mode_epoch)
		select i.key, p.key, i.parent_key, i.claimed_by->>'id', i.claimed_at, i.run_epoch, i.mode_epoch
		from issues i join issues p on p.key = $2 and p.project_key = i.project_key
		where i.key = $1 and i.key <> p.key and i.claimed_at is not null
		on conflict (issue_key, receiving_parent) do update
		set previous_parent = excluded.previous_parent, custodian_session = excluded.custodian_session,
		    claimed_at = excluded.claimed_at, run_epoch = excluded.run_epoch, mode_epoch = excluded.mode_epoch
	`, issue.Key, receiving)
	if err != nil {
		return err
	}
	if row.RowsAffected() == 0 {
		return errorf(apicode.IssueNotFound, "receiving parent not found")
	}
	return nil
}

func takeWorkCustody(ctx context.Context, tx pgx.Tx, writer issueWriter, before model.Issue, parent string) (*model.Actor, error) {
	actor := writer.actor
	if before.Mode != "a2" || actor.Kind != "session" || writer.credential.IsPerson() {
		return nil, nil
	}
	var holdsParent bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues
		where key = $1 and project_key = $2 and claimed_by->>'kind' = 'session' and claimed_by->>'id' = $3)`,
		parent, before.Project, actor.ID).Scan(&holdsParent); err != nil {
		return nil, err
	}
	if !holdsParent {
		return nil, nil
	}
	if !actor.Proven || !credentialProvesSession(actor) {
		return nil, statusWriteRefusal("only the receiving issue's architect can take over work")
	}
	if before.Claim != nil && issueClaimSession(before.Claim) == actor.ID {
		return nil, nil
	}
	if before.Claim != nil {
		used, err := tx.Exec(ctx, `delete from work_handover_acknowledgements
			where issue_key = $1 and receiving_parent = $2 and previous_parent is not distinct from $3
			  and custodian_session = $4 and claimed_at = $5 and run_epoch = $6 and mode_epoch = $7`,
			before.Key, parent, before.Parent, issueClaimSession(before.Claim), before.Claim.At, before.RunEpoch, before.ModeEpoch)
		if err != nil {
			return nil, err
		}
		if used.RowsAffected() == 0 {
			return nil, statusWriteRefusal("the current architect must acknowledge this handover")
		}
	}
	holder := actor.Recorded()
	return &holder, nil
}
