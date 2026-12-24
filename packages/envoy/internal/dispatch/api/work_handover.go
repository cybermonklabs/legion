package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

type workAdoption struct {
	receiving bool
	proven    bool
	priority  *int
	custodian *model.Actor
	repo      *string
	advances  []string
}

func readWorkAdoption(ctx context.Context, tx pgx.Tx, writer issueWriter, before *model.Issue, parent string, nextPriority *int, priorityProvided bool) (workAdoption, error) {
	actor := writer.actor
	if before.Mode != "a2" || actor.Kind != "session" || writer.credential.IsPerson() {
		return workAdoption{}, nil
	}
	var adoption workAdoption
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues
		where key = $1 and project_key = $2 and claimed_by->>'kind' = 'session' and claimed_by->>'id' = $3)`,
		parent, before.Project, actor.ID).Scan(&adoption.receiving); err != nil {
		return workAdoption{}, err
	}
	adoption.proven = adoption.receiving && actor.Proven && credentialProvesSession(actor)
	if adoption.proven && !priorityProvided && before.Priority == nil && before.ResolvedPriority != nil &&
		!intPointersEqual(before.ResolvedPriority, nextPriority) {
		adoption.priority = before.ResolvedPriority
	}
	return adoption, nil
}

func (adoption *workAdoption) adoptWork(ctx context.Context, tx pgx.Tx, actor model.Actor, before *model.Issue, parent string, repoProvided bool) error {
	if !adoption.proven {
		if !adoption.receiving || before.Claim == nil {
			return nil
		}
		return statusWriteRefusal("only the receiving issue's architect can take over work")
	}
	if before.Claim != nil && issueClaimSession(before.Claim) != actor.ID {
		used, err := tx.Exec(ctx, `delete from work_handover_acknowledgements
			where issue_key = $1 and receiving_parent = $2 and previous_parent is not distinct from $3
			  and custodian_session = $4 and claimed_at = $5 and run_epoch = $6 and mode_epoch = $7`,
			before.Key, parent, before.Parent, issueClaimSession(before.Claim), before.Claim.At, before.RunEpoch, before.ModeEpoch)
		if err != nil {
			return err
		}
		if used.RowsAffected() == 0 {
			return statusWriteRefusal("the current architect must acknowledge this handover")
		}
		holder := actor.Recorded()
		adoption.custodian = &holder
	}
	if !repoProvided && before.Repo == nil && before.ResolvedRepo != nil {
		inherited, err := refs.IssueRepository(ctx, tx, parent)
		if err != nil {
			return err
		}
		if !stringPointersEqual(before.ResolvedRepo, inherited) {
			adoption.repo = before.ResolvedRepo
		}
	}
	advances, err := advancesLostByAdoption(ctx, tx, parent, before.Advances)
	if err != nil {
		return err
	}
	adoption.advances = advances
	return nil
}

var adoptionParentAdvances = `with recursive subjects as (select $1::text as key), ` + issueAdvancesTerms + `
	select coalesce(advances.ids, '{}'), coalesce(advances.inherited, '{}')
	from subjects i ` + issueAdvancesJoin

func advancesLostByAdoption(ctx context.Context, tx pgx.Tx, parent string, source []model.IssueAdvance) ([]string, error) {
	if !slices.ContainsFunc(source, func(advance model.IssueAdvance) bool { return advance.Inherited }) {
		return nil, nil
	}
	var own, inherited []string
	if err := tx.QueryRow(ctx, adoptionParentAdvances, parent).Scan(&own, &inherited); err != nil {
		return nil, err
	}
	var lost []string
	for _, advance := range source {
		if !advance.Inherited {
			continue
		}
		if _, kept := slices.BinarySearch(own, advance.ID); kept {
			continue
		}
		if _, kept := slices.BinarySearch(inherited, advance.ID); !kept {
			lost = append(lost, advance.ID)
		}
	}
	return lost, nil
}
