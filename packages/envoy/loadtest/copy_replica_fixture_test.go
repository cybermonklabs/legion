package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const copyReplicaIssueRows = `
insert into projects (key, name, default_assignee, visibility) values ('WORK', 'Work project', 'fixture@example.invalid', 'public');
insert into issues (key, project_key, number, title, created_by, rank)
select 'WORK-' || n, 'WORK', n, 'Fixture issue', '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0') from unnest(array[1, 9]) n;`

// openReplicas restores the target server's own database, writes the two public issues WORK-1 and
// WORK-9 and the given rows, and prepares the tables' replicas up to the first one. The replicas
// of WORK-1 are WORK-10 and WORK-19, and those of WORK-9 are WORK-18 and WORK-27.
func openReplicas(t *testing.T, multiple int, rows string, tables ...string) *copyMultiplier {
	t.Helper()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(t.Context(), copyReplicaIssueRows+rows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the source rows: %v", err)
	}
	return prepareReplicas(t, target, multiple, tables...)
}

// copyDocumentProjects adds to the public issues the private issues QUOKKA-1 and QUOKKA-9.
const copyDocumentProjects = copyReplicaIssueRows + `
insert into projects (key, name, default_assignee, visibility) values ('QUOKKA', 'Quokka project', 'fixture@example.invalid', 'private');
insert into issues (key, project_key, number, title, created_by, rank)
select 'QUOKKA-' || n, 'QUOKKA', n, 'Fixture issue', '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0') from unnest(array[1, 9]) n;`

func openCopyDocuments(t *testing.T, rows string) *store.Store {
	t.Helper()
	target := openFillCompatibilityDatabase(t, "f860341")
	if _, err := target.Pool.Exec(t.Context(), copyDocumentProjects+rows, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("write the source rows: %v", err)
	}
	return target
}

func prepareReplicas(t *testing.T, target *store.Store, multiple int, tables ...string) *copyMultiplier {
	t.Helper()
	ctx := t.Context()
	meta, err := loadCopyTableMeta(ctx, target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: target.Pool, copyID: "target-replicas"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	order, deferred := copyReplicatedTables(meta)
	order = slices.DeleteFunc(order, func(table string) bool { return !slices.Contains(tables, table) })
	if len(order) != len(tables) {
		t.Fatalf("the copy replicates %v of the tables %v", order, tables)
	}
	mp := &copyMultiplier{db: target, progress: progress, rec: &copyRecord{Multiple: multiple}, meta: meta, deferred: deferred, writeWorkers: 1}
	if err := mp.maps(ctx, order); err != nil {
		t.Fatalf("map the replicas' keys: %v", err)
	}
	if err := mp.writeTexts(ctx, newLogger("copy"), copyOptions{}, order); err != nil {
		t.Fatalf("write the replicas' texts: %v", err)
	}
	return mp
}

func writeReplicas(t *testing.T, mp *copyMultiplier, tables ...string) {
	t.Helper()
	for r := 1; r < mp.rec.Multiple; r++ {
		for _, table := range tables {
			if err := mp.replicate(t.Context(), newLogger("copy"), table, r); err != nil {
				t.Fatalf("write replica %d of %s: %v", r, table, err)
			}
		}
	}
}

func wantReplicas(t *testing.T, mp *copyMultiplier, query string, want ...string) {
	t.Helper()
	rows, err := mp.db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s\nreads  %q\nwanted %q", query, got, want)
	}
}
