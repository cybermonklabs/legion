package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Open refuses a connection config that sends IndexBuildApplication as application_name, which
// only the background job's own session may carry, before it connects: where a URL key names
// application_name in any letter case, where PGAPPNAME sets it, and where the URL's options or
// PGOPTIONS sets it with -c or --, an attached -c and a name written with dashes among them, as
// PostgreSQL splits options at each space no backslash escapes and reads each switch. The refusal
// names application_name and the reserved name, though the URL names no server. A config that sets
// another application_name, by a URL key or by options, opens, and so does one whose other setting
// holds the reserved name in its value: a startup parameter's, or an options setting's whose
// escaped space keeps a -capplication_name switch inside that value. The control is an Open that
// reads only the exact key application_name, under which every refused row but the URL's lower-case
// key and PGAPPNAME answers the unreachable server's connect error; a split of options at every
// space, escaped or not, refuses the escaped-space row instead.
func TestOpenRefusesTheIndexBuildsApplicationName(t *testing.T) {
	// Not parallel: t.Setenv sets PGAPPNAME and PGOPTIONS, which pgx reads as it parses a config.
	ctx := context.Background()
	const unreachable = "postgres://user@127.0.0.1:1/never-opened"
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "application_name") || !strings.Contains(err.Error(), IndexBuildApplication) {
			t.Errorf("Open with %s: %v; want the refusal naming application_name and %s", what, err, IndexBuildApplication)
		}
	}
	options := strings.NewReplacer(" ", "%20", "=", "%3D", `\`, "%5C").Replace
	for _, setting := range []string{
		"application_name=" + IndexBuildApplication,
		"APPLICATION_NAME=" + IndexBuildApplication,
		"options=" + options("-c application_name="+IndexBuildApplication),
		"options=" + options("--application_name="+IndexBuildApplication),
		"options=" + options("-c search_path=public -capplication-name="+IndexBuildApplication),
	} {
		_, err := Open(ctx, unreachable+"?"+setting)
		refused("the URL's "+setting, err)
	}
	admin := adminDatabaseURL(t)
	for _, setting := range []string{
		"application_name=dispatch-test-other",
		"options=" + options("-c application_name=dispatch-test-other"),
		"dispatch_test.note=" + IndexBuildApplication,
		"options=" + options(`-c dispatch_test.note=other\ -capplication_name=`+IndexBuildApplication),
	} {
		other, err := Open(ctx, testdb.DatabaseOn(t, admin.String(), "", "dispatch_test", setting))
		if err != nil {
			t.Fatalf("Open with the URL's %s: %v", setting, err)
		}
		t.Cleanup(func() {
			testwait.Returns(t, "every connection of the other store's pool to come back, so the pool closes", other.Pool.Close)
		})
	}
	for _, env := range []struct{ name, value string }{
		{"PGAPPNAME", IndexBuildApplication},
		{"PGOPTIONS", "-c application_name=" + IndexBuildApplication},
	} {
		t.Setenv(env.name, env.value)
		_, err := Open(ctx, unreachable)
		refused(env.name, err)
		t.Setenv(env.name, "")
	}
}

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
