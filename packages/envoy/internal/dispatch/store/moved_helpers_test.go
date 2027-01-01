package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}

func graphTestBuild(t *testing.T, ctx context.Context, s *Store, table string, rows int, needMB int64, predicate string) MeaningGraphBuild {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`create table %s (v vector(3), k text);
		insert into %[1]s select array[random(), random(), random()]::vector(3), case when g %% 2 = 0 then 'a' else 'b' end
		from generate_series(1, %d) g`, table, rows)); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	definition := "using hnsw (v vector_l2_ops) with (m = 16, ef_construction = 64)"
	if predicate != "" {
		definition += " where " + predicate
	}
	return MeaningGraphBuild{Partition: table, Kind: testGraphKind, Rows: 4 * needMB / 5, Index: pgmigrate.IndexBuild{
		Name: "meaning graph " + table + "_graph", Schema: "public", Table: table, Index: table + "_graph", Definition: definition}}
}

func awaiting(builds ...MeaningGraphBuild) func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) {
	return func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) { return builds, nil }
}

func readyMeaningFill(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
}

func graphIndex(t *testing.T, ctx context.Context, s *Store, b MeaningGraphBuild) (oid uint32, valid bool) {
	t.Helper()
	err := s.Pool.QueryRow(ctx, `select i.indexrelid, `+searchIndexReadable+` from pg_index i where i.indexrelid = to_regclass($1)`,
		"public."+b.Index.Index).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return oid, valid
}

func holdSessionLock(t *testing.T, ctx context.Context, s *Store, lock string, snapshot bool) func() {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, lock); err != nil {
		t.Fatalf("%s: %v", lock, err)
	}
	if snapshot {
		if _, err := conn.Exec(ctx, `begin isolation level repeatable read; select 1`); err != nil {
			t.Fatalf("open the holder's snapshot: %v", err)
		}
	}
	released := false
	return func() {
		t.Helper()
		if released {
			return
		}
		released = true
		if snapshot {
			if _, err := conn.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Fatal(err)
		}
	}
}
