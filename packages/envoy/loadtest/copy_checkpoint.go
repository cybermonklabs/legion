package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyStepScrubIDs   = "scrub-ids"
	copyStepScrubStage = "scrub-stage"
	copyScrubFinished  = "finish"
)

type copyScrubCheckpoint struct {
	progress copyProgress
	record   *copyRecord
}

type copyScrubPending struct {
	PrivateProjects []string `json:"private_projects"`
	RenamedProjects []string `json:"renamed_projects"`
	ReseedDocuments []string `json:"reseed_documents"`
}

func (c *copyScrubCheckpoint) stage(ctx context.Context, name string, out any) (bool, error) {
	if c == nil {
		return false, nil
	}
	var raw []byte
	err := c.progress.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = $3 and replica = 0`,
		c.progress.copyID, copyStepScrubStage, name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read private scrub stage %s: %w", name, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, fmt.Errorf("decode private scrub stage %s: %w", name, err)
		}
	}
	return true, nil
}

func (c *copyScrubCheckpoint) commitStage(ctx context.Context, tx pgx.Tx, name string, record any) error {
	if c != nil {
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record)
			values ($1, $2, $3, 0, $4::jsonb)`, c.progress.copyID, copyStepScrubStage, name, raw); err != nil {
			return fmt.Errorf("write private scrub stage %s: %w", name, err)
		}
	}
	return tx.Commit(ctx)
}

func (c *copyScrubCheckpoint) pending(ctx context.Context) (*copyScrubPending, error) {
	if c == nil {
		return nil, nil
	}
	var raw []byte
	err := c.progress.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = '' and replica = 0`, c.progress.copyID, copyStepScrubIDs).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pending private-rename state: %w", err)
	}
	var p copyScrubPending
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("decode pending private-rename state: %w", err)
	}
	return &p, nil
}

func (c *copyScrubCheckpoint) saveTx(ctx context.Context, tx pgx.Tx, ids *copyPrivateIDs, privateProjects, renamedProjects, reseed []string) error {
	if c == nil {
		return nil
	}
	c.record.PrivateProjects = privateProjects
	ids.renameRecord(c.record)
	if err := c.progress.mark(ctx, tx, copyStepCensus, "", 0, c.record); err != nil {
		return err
	}
	encoded, err := json.Marshal(copyScrubPending{
		PrivateProjects: ids.renamedKeys(privateProjects),
		RenamedProjects: renamedProjects,
		ReseedDocuments: reseed,
	})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record)
		values ($1, $2, '', 0, $3::jsonb)
		on conflict (copy_id, step, table_name, replica) do update set record = excluded.record, done_at = now()`,
		c.progress.copyID, copyStepScrubIDs, encoded); err != nil {
		return fmt.Errorf("write pending private-rename state: %w", err)
	}
	return nil
}

func (c *copyScrubCheckpoint) resume(ctx context.Context, database *store.Store) ([]string, bool, error) {
	pending, err := c.pending(ctx)
	if err != nil || pending == nil {
		return nil, false, err
	}
	if done, err := c.stage(ctx, copyScrubFinished, nil); err != nil || done {
		return pending.PrivateProjects, true, err
	}
	if err := finishRenamedPrivateIDs(ctx, database, pending.RenamedProjects, pending.ReseedDocuments); err != nil {
		return nil, true, err
	}
	return pending.PrivateProjects, true, nil
}

func (c *copyScrubCheckpoint) complete(ctx context.Context) error {
	if c == nil {
		return nil
	}
	return pgx.BeginFunc(ctx, c.progress.pool, func(tx pgx.Tx) error {
		if err := c.progress.mark(ctx, tx, copyStepScrub, "", 0, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from public.loadtest_copy_progress
			where copy_id = $1 and step = any($2::text[]) and replica = 0`,
			c.progress.copyID, []string{copyStepScrubIDs, copyStepScrubStage}); err != nil {
			return fmt.Errorf("clear pending private scrub state: %w", err)
		}
		return nil
	})
}
