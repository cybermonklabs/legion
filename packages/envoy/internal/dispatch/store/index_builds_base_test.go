package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// tableSize reads an ordinary table as pg_total_relation_size does, its indexes counted, with its
// relkind r, by its name as a migration writes it, qualified or not, and as pgx.Identifier writes
// it; a name that resolves to no relation reads 0 and no relkind.
func TestTableSizeReadsAnOrdinaryTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	for _, statement := range []string{
		"create table measured_plain (id integer primary key, note text)",
		"create index measured_plain_note on measured_plain (note)",
		"insert into measured_plain select i, repeat('x', 200) from generate_series(1, 2000) i",
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var want, heap int64
	if err := s.Pool.QueryRow(ctx, "select pg_total_relation_size('measured_plain'), pg_relation_size('measured_plain')").Scan(&want, &heap); err != nil {
		t.Fatalf("read the size of measured_plain: %v", err)
	}
	if want <= heap {
		t.Fatalf("measured_plain's total size %d is not past its heap's %d; want its indexes counted", want, heap)
	}
	for _, name := range []string{"measured_plain", "public.measured_plain", pgx.Identifier{"public", "measured_plain"}.Sanitize()} {
		if got, kind, err := tableSize(ctx, s.Pool, name); err != nil || got != want || kind != "r" {
			t.Errorf("tableSize(%s) = %d, %q, %v; want pg_total_relation_size's %d and r", name, got, kind, err, want)
		}
	}
	if got, kind, err := tableSize(ctx, s.Pool, "no_such_table"); err != nil || got != 0 || kind != "" {
		t.Errorf("tableSize(no_such_table) = %d, %q, %v; want 0 and no relkind", got, kind, err)
	}
}

// tableSize reads a partitioned table, relkind p, as 0, since the step refuses a marked build of it
// before it reads a size (PartitionedIndexBuildError); a leaf partition reads as an ordinary table,
// relkind r.
func TestTableSizeReadsAPartitionedTableAsPartitioned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	for _, statement := range []string{
		"create table measured (id integer not null, note text) partition by range (id)",
		"create table measured_low partition of measured for values from (0) to (1000)",
		"insert into measured select i, repeat('x', 200) from generate_series(0, 999) i",
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var low int64
	if err := s.Pool.QueryRow(ctx, "select pg_total_relation_size('measured_low')").Scan(&low); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		table string
		want  int64
		kind  string
	}{
		{"measured", 0, "p"},
		{"measured_low", low, "r"},
	} {
		if got, kind, err := tableSize(ctx, s.Pool, row.table); err != nil || got != row.want || kind != row.kind {
			t.Errorf("tableSize(%s) = %d, %q, %v; want %d and %s", row.table, got, kind, err, row.want, row.kind)
		}
	}
}
