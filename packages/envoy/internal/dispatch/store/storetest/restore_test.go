package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type dbView struct {
	name string
	def  string
}

type dbConstraint struct {
	table     string
	name      string
	kind      string
	validated bool
	def       string
}

// TestARestoreKeepsEveryRowViewAndConstraint verifies that storetest.Restore preserves every base
// table's row count, every public view and its definition, and every constraint on public tables.
func TestARestoreKeepsEveryRowViewAndConstraint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	source := Open(t)

	// Seed a document with block texts, spans (including a held span), and an owed row so the
	// restore carries live rows across foreign keys, check constraints, triggers, and views.
	var artifactID string
	if err := source.Pool.QueryRow(ctx, `
		with p as (insert into projects (key, name, default_assignee) values ('RST', 'Restore', 'alice@d.example') returning key),
		i as (insert into issues (key, project_key, number, title, created_by, rank)
		      select 'RST-1', key, 1, 'Restore check', '{"kind":"user","id":"alice"}', 'U' from p returning key),
		a as (insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		      select key, 'RST', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
		select id::text from a
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed artifact: %v", err)
	}
	if _, err := source.Pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text) values
			($1::uuid, 'b-outer', 1, 'alpha beta gamma'),
			($1::uuid, 'b-inner', 1, 'beta'),
			($1::uuid, 'b-del', 2, null)
	`, artifactID); err != nil {
		t.Fatalf("seed block texts: %v", err)
	}
	if _, err := source.Pool.Exec(ctx, `
		insert into document_block_spans (artifact_id, block_id, version, text, held_in, start, length) values
			($1::uuid, 'b-outer', 1, 'alpha beta gamma', null, null, null),
			($1::uuid, 'b-inner', 1, null, 'b-outer', 6, 4),
			($1::uuid, 'b-del', 2, null, null, null, null)
	`, artifactID); err != nil {
		t.Fatalf("seed block spans: %v", err)
	}

	restored := Restore(t, source)

	sourceCounts := publicTableRowCounts(t, source)
	restoredCounts := publicTableRowCounts(t, restored)
	if len(sourceCounts) == 0 {
		t.Fatal("expected at least one public base table")
	}
	if len(sourceCounts) != len(restoredCounts) {
		t.Fatalf("table count mismatch: source=%d restored=%d", len(sourceCounts), len(restoredCounts))
	}
	for table, want := range sourceCounts {
		got, ok := restoredCounts[table]
		if !ok {
			t.Errorf("restored database is missing table %s", table)
			continue
		}
		if got != want {
			t.Errorf("table %s row count: restored=%d want=%d", table, got, want)
		}
	}

	sourceViews := publicViews(t, source)
	restoredViews := publicViews(t, restored)
	if !slices.Equal(sourceViews, restoredViews) {
		t.Errorf("public views differ after restore:\nsource:   %+v\nrestored: %+v", sourceViews, restoredViews)
	}

	sourceConstraints := publicConstraints(t, source)
	restoredConstraints := publicConstraints(t, restored)
	if !slices.Equal(sourceConstraints, restoredConstraints) {
		t.Errorf("public constraints differ after restore: source=%d restored=%d", len(sourceConstraints), len(restoredConstraints))
		for i := 0; i < len(sourceConstraints) || i < len(restoredConstraints); i++ {
			if i >= len(sourceConstraints) {
				t.Errorf("extra constraint in restored: %+v", restoredConstraints[i])
			} else if i >= len(restoredConstraints) {
				t.Errorf("missing constraint in restored: %+v", sourceConstraints[i])
			} else if sourceConstraints[i] != restoredConstraints[i] {
				t.Errorf("constraint[%d] differs:\n  source:   %+v\n  restored: %+v", i, sourceConstraints[i], restoredConstraints[i])
				break
			}
		}
	}
}

func publicTableRowCounts(t *testing.T, s *store.Store) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	rows, err := s.Pool.Query(ctx, `
		select c.relname
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'r'
		order by c.relname
	`)
	if err != nil {
		t.Fatalf("list public tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan public tables: %v", err)
	}
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := s.Pool.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count); err != nil {
			t.Fatalf("count rows in %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

func publicViews(t *testing.T, s *store.Store) []dbView {
	t.Helper()
	ctx := context.Background()
	rows, err := s.Pool.Query(ctx, `
		select c.relname, pg_get_viewdef(c.oid, true)
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'v'
		order by c.relname
	`)
	if err != nil {
		t.Fatalf("list public views: %v", err)
	}
	views, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (dbView, error) {
		var v dbView
		return v, r.Scan(&v.name, &v.def)
	})
	if err != nil {
		t.Fatalf("scan public views: %v", err)
	}
	return views
}

func publicConstraints(t *testing.T, s *store.Store) []dbConstraint {
	t.Helper()
	ctx := context.Background()
	rows, err := s.Pool.Query(ctx, `
		select c.relname, con.conname, con.contype::text, con.convalidated, pg_get_constraintdef(con.oid, true)
		from pg_constraint con
		join pg_class c on c.oid = con.conrelid
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public'
		order by c.relname, con.conname
	`)
	if err != nil {
		t.Fatalf("list public constraints: %v", err)
	}
	constraints, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (dbConstraint, error) {
		var c dbConstraint
		return c, r.Scan(&c.table, &c.name, &c.kind, &c.validated, &c.def)
	})
	if err != nil {
		t.Fatalf("scan public constraints: %v", err)
	}
	return constraints
}
