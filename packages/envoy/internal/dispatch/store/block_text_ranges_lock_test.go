package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeBlockTextRename = 20261229063003
	blockTextRename       = 20261229071433
)

func shippedMigration(t *testing.T, version int) pgmigrate.Migration {
	t.Helper()
	for _, m := range shippedMigrations(t) {
		if m.Version == version {
			return m
		}
	}
	t.Fatalf("migration %d is missing", version)
	return pgmigrate.Migration{}
}

func waitsForBlockTexts(t *testing.T, s *Store, what, query string) {
	t.Helper()
	testwait.Until(t, what+" to wait for document_block_texts", func() (bool, bool) {
		var waits bool
		if err := s.Pool.QueryRow(t.Context(), `select exists (select from pg_locks l join pg_stat_activity a using (pid)
			where l.database = (select oid from pg_database where datname = current_database())
			and l.relation = 'document_block_texts'::regclass and not l.granted and a.query like $1)`, query).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
}

func TestAReadOfTheHistoryThatStartsInsideTheBlockTextRenameAnswersRight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, beforeBlockTextRename)
	artifact := blockRangeDocument(t, s, "original")
	if _, err := s.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'block', 1, 'original')`, artifact); err != nil {
		t.Fatal(err)
	}
	const lock = "nowait;"
	first, rest, found := strings.Cut(shippedMigration(t, blockTextRename).SQL, lock)
	if !found {
		t.Fatalf("the migration holds no %q", lock)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, first+lock); err != nil {
		t.Fatalf("take the rename's first lock: %v", err)
	}
	type answer struct {
		text string
		err  error
	}
	read := make(chan answer, 1)
	go func() {
		var a answer
		a.err = s.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1`, artifact).Scan(&a.text)
		read <- a
	}()
	waitsForBlockTexts(t, s, "the read", "select text from document_block_history%")
	if _, err := tx.Exec(ctx, rest); err != nil {
		t.Errorf("the statements after the rename's first lock: %v", err)
		_ = tx.Rollback(ctx)
	} else if err := tx.Commit(ctx); err != nil {
		t.Errorf("commit the rename: %v", err)
	}
	if a := testwait.Receive(t, "the read's answer", read); a.err != nil || a.text != "original" {
		t.Errorf("the read answers %q, %v, want %q", a.text, a.err, "original")
	}
}

func TestTheBlockTextRenameIsRefusedBesideAReadAndHoldsUpNoReadOrSave(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	s := openMigratedTestStore(t, beforeBlockTextRename)
	artifact := blockRangeDocument(t, s, "original")
	save := func(text string) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
			values ($1, 'block', 1, $2) on conflict (artifact_id, block_id, version) do update set kept_text = excluded.kept_text`, artifact, text); err != nil {
			t.Fatalf("save %q: %v", text, err)
		}
	}
	requireRead := func(when, want string) {
		t.Helper()
		var text string
		if err := s.Pool.QueryRow(ctx, `select text from document_block_history where artifact_id = $1`, artifact).Scan(&text); err != nil || text != want {
			t.Fatalf("%s the history reads %q, %v, want %q", when, text, err, want)
		}
	}
	save("original")
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select text from document_block_history`); err != nil {
		t.Fatal(err)
	}
	fake := underLocking(s, 0)
	pause := fake.Now().Add(pgmigrate.LockRefusedRetryPause)
	migrated := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		migrated <- s.MigrateThrough(ctx, blockTextRename)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.Until(t, "the rename to be refused its lock at once and to pause", func() (bool, bool) {
		select {
		case err := <-migrated:
			t.Fatalf("the rename ended beside a read that holds the table: %v", err)
		default:
		}
		armed := slices.ContainsFunc(fake.Armed(), pause.Equal)
		return armed, armed
	})
	var left string
	if err := s.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s granted=%s', mode, granted), ', '), '') from pg_locks
		where database = (select oid from pg_database where datname = current_database())
		and relation = 'document_block_texts'::regclass and pid <> $1`,
		holder.Conn().PgConn().PID()).Scan(&left); err != nil || left != "" {
		t.Fatalf("in the pause the refused rename leaves %q on the table, %v, want no lock", left, err)
	}
	save("saved in the pause")
	requireRead("in the pause", "saved in the pause")
	if _, err := s.Pool.Exec(ctx, `select text from document_block_texts`); err != nil {
		t.Fatalf("the refused rename left the column without its name: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(pgmigrate.LockRefusedRetryPause)
	if err := testwait.Receive(t, "the rename to end once the table is free", migrated); err != nil {
		t.Fatal(err)
	}
	requireRead("after the rename", "saved in the pause")
	save("saved after the rename")
	requireRead("after a save by the view's name", "saved after the rename")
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
		err := s.Pool.QueryRow(ctx, `select exists (select from pg_locks where database = (select oid from pg_database where datname = current_database())
			and relation = 'document_block_texts'::regclass and not granted)`).Scan(&waiting)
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
