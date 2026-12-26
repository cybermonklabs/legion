package mergebotstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Store) WithMainFailureWriter(write func(context.Context, mergebot.Staging, int, string, map[string]string) error) *Store {
	copy := *s
	copy.mainFailureWriter = write
	return &copy
}

func (s *Store) RecordMainFailures(ctx context.Context, staging mergebot.Staging, push int, commit string, failures map[string]string) error {
	if len(failures) == 0 {
		return nil
	}
	if s.mainFailureWriter == nil {
		return errors.New("the merge bot's main failure document is not configured")
	}
	return s.mainFailureWriter(ctx, staging, push, commit, failures)
}

func (s *Store) PendingMainFailureRecords(ctx context.Context, repo string, after int64, limit int) ([]mergebot.MainFailureBatch, error) {
	rows, err := s.pool.Query(ctx, `select j.id,s.group_id,j.staging,j.push,
			case when `+allStagingMembersConfirmed+` then landed.commit else '' end,s.tree
		from merge_bot_build_journal j join merge_bot_stagings s on (s.repo,s.id)=(j.repo,j.staging)
		join lateral (
			select coalesce(l->>'commit','') as commit
			from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
			where a.repo=s.repo and a.staging=s.id
			  and (a.confirmed_at is not null or (a.action='success_posted' and a.refused_at is null))
			  and l->>'number'=s.members->(-1)->>'number' and l->>'head'=s.members->(-1)->>'head'
			order by (a.confirmed_at is not null) desc,a.id desc limit 1
		) landed on true
		where j.repo=$1 and j.id>$2 and j.kind='evidence' and j.job='' and j.payload->'Cause'->'Targets'->0->>'Label' is not null
		  and s.tester='build' and s.started_mode='land'
		  and j.push=(select max(p.n) from merge_bot_staging_pushes p where (p.repo,p.staging)=(j.repo,j.staging))
		  and not exists (select 1 from merge_bot_build_journal written
		    where (written.repo,written.staging,written.push)=(j.repo,j.staging,j.push)
		      and written.kind='evidence' and written.job='' and written.payload ? 'MainFailureWritten')
		order by j.id limit $3`, repo, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.MainFailureBatch, error) {
		var batch mergebot.MainFailureBatch
		err := row.Scan(&batch.ID, &batch.Group, &batch.Run.Staging, &batch.Run.Push, &batch.Commit, &batch.Tree)
		return batch, err
	})
}

func (s *Store) AcknowledgeMainFailureRecord(ctx context.Context, repo string, run mergebot.BuildRunRef) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := store.ExecLockWaitTag(ctx, tx, `select 1 from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='evidence' and job='' and payload ? 'Cause'
		order by id limit 1 for update`, repo, run.Staging, run.Push)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	var written bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from merge_bot_build_journal
		where repo=$1 and staging=$2 and push=$3 and kind='evidence' and job='' and payload ? 'MainFailureWritten')`, repo, run.Staging, run.Push).Scan(&written); err != nil {
		return err
	}
	if written {
		return nil
	}
	e := mergebot.BuildEvent{Repo: repo, Staging: run.Staging, Push: run.Push, Kind: mergebot.BuildEvidence, MainFailureWritten: true}
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, appendBuildEventSQL, repo, run.Staging, run.Push, e.Kind, e.Job, payload); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
