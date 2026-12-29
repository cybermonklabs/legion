package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBlockTextRenameReleasesEveryLockBeforeRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, 20261229010500)
	var migration pgmigrate.Migration
	for _, m := range shippedMigrations(t) {
		if m.Version == 20261229071434 {
			migration = m
		}
	}
	if migration.Name == "" {
		t.Fatal("block text range migration is missing")
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select kept_text from document_block_text_store`); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, migration.SQL)
		return err
	}); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("rename beside held read: %v, want lock_not_available", err)
	}
	if _, err := s.Pool.Exec(ctx, `select text from document_block_history`); err != nil {
		t.Errorf("read after failed attempt: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateThrough(ctx, migration.Version); err != nil {
		t.Fatalf("retry after reader ends: %v", err)
	}
}

func TestBlockTextTimestampMigrationRefusesAReadWithoutWaiting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, 20261229071436)
	var migration pgmigrate.Migration
	for _, m := range shippedMigrations(t) {
		if m.Version == 20261229110500 {
			migration = m
		}
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select version from document_block_versions`); err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, migration.SQL)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable || pgErr.Message != "could not obtain lock on relation \"public.document_block_versions\"" {
		t.Fatalf("timestamp migration beside reader: %v, want NOWAIT refusal", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateThrough(ctx, migration.Version); err != nil {
		t.Fatalf("retry timestamp migration after reader ends: %v", err)
	}
}

func TestBlockTextVersionKeyAppliesBesideContinuousVersionWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, 20261229071434)
	artifact := blockRangeDocument(t, s, "base")
	writerCtx, stop := context.WithCancel(ctx)
	defer stop()
	type result struct {
		writes  int
		longest time.Duration
		err     error
	}
	started := make(chan struct{})
	done := make(chan result, 1)
	go func() {
		var r result
		defer func() { done <- r }()
		for version := 2; writerCtx.Err() == nil; version++ {
			began := time.Now()
			err := pgx.BeginFunc(writerCtx, s.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(writerCtx, `insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, $2, 'next', '[]')`, artifact, version); err != nil {
					return err
				}
				if r.writes == 0 {
					close(started)
				}
				_, err := tx.Exec(writerCtx, `select pg_sleep(0.02)`)
				return err
			})
			r.longest = max(r.longest, time.Since(began))
			if err != nil {
				if !errors.Is(err, context.Canceled) && writerCtx.Err() == nil {
					r.err = err
				}
				return
			}
			r.writes++
		}
	}()
	select {
	case <-started:
	case r := <-done:
		t.Fatalf("writer ended before migration: %+v", r)
	}
	if err := s.MigrateThrough(ctx, 20261229071435); err != nil {
		stop()
		<-done
		t.Fatalf("add key beside writer: %v", err)
	}
	stop()
	r := <-done
	if r.err != nil || r.writes == 0 || r.longest > time.Second {
		t.Errorf("writer: saves=%d, longest=%s, error=%v", r.writes, r.longest, r.err)
	}
	t.Logf("foreign key applied beside %d saves; longest save %s", r.writes, r.longest)
}

func TestCancelledBlockTextValidationLeavesTheKeyNotValid(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, 20261229071435)
	var checkValid bool
	if err := s.Pool.QueryRow(ctx, `select convalidated from pg_constraint
		where conrelid = 'document_block_texts'::regclass and conname = 'document_block_texts_shortening_complete'`).Scan(&checkValid); err != nil || checkValid {
		t.Fatalf("before validation: check valid=%v, err=%v", checkValid, err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `lock table document_block_texts in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	attempt, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.MigrateThrough(attempt, 20261229071436) }()
	testwait.Until(t, "validation waiting on its first lock", func() (bool, bool) {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `select exists (select from pg_locks where relation = 'document_block_texts'::regclass and not granted)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled validation succeeded")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var valid, recorded bool
	if err := s.Pool.QueryRow(ctx, `select convalidated, exists(select from schema_migrations where version = 20261229071436)
		from pg_constraint where conname = 'document_block_texts_shortened_version_fkey'`).Scan(&valid, &recorded); err != nil || valid || recorded {
		t.Fatalf("after cancellation: valid=%v recorded=%v err=%v", valid, recorded, err)
	}
	if _, err := s.Pool.Exec(ctx, `select text from document_block_history`); err != nil {
		t.Errorf("previous release read: %v", err)
	}
	if err := s.MigrateThrough(ctx, 20261229071436); err != nil {
		t.Errorf("retry validation: %v", err)
	}
	if err := s.Pool.QueryRow(ctx, `select convalidated from pg_constraint
		where conrelid = 'document_block_texts'::regclass and conname = 'document_block_texts_shortening_complete'`).Scan(&checkValid); err != nil || !checkValid {
		t.Errorf("after validation: check valid=%v, err=%v", checkValid, err)
	}
}
