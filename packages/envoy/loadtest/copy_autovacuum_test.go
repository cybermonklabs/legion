package main

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAutovacuumIsOffWhileReplicasAreWritten stops a copy in its first replica: autovacuum is off on every
// table but the one whose own setting says that it runs. The stopped copy then loses that pause, which is
// how a program without one leaves a copy that stopped there. Going on, the copy pauses again and ends with
// each table's options as the source had them, and one with a table still paused is not complete.
func TestAutovacuumIsOffWhileReplicasAreWritten(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeResumeCopySource(t, database)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	read := func(sql string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	const options = `select relname || ' ' || coalesce(array_to_string(reloptions, ','), '') from pg_class
		where relnamespace = 'public'::regnamespace and relkind = 'r' and relname <> 'loadtest_copy_progress' order by 1`
	exec(`alter table public.comments set (autovacuum_enabled = true)`)
	source := read(options)

	opts := copyOptions{CopyID: "autovacuum", Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the first run ended with %v, want errCopyStopped", err)
	}
	var on []string
	for _, line := range read(options) {
		if !strings.Contains(line, "autovacuum_enabled=false") {
			on = append(on, line)
		}
	}
	if want := []string{"comments autovacuum_enabled=true"}; !slices.Equal(on, want) {
		t.Errorf("in the first replica autovacuum may run on %q, want %q alone", on, want)
	}

	for _, statement := range read(`select format('alter table public.%I reset (autovacuum_enabled)', jsonb_array_elements_text(record))
		from public.loadtest_copy_progress where step = 'autovacuum off'`) {
		exec(statement)
	}
	exec(`delete from public.loadtest_copy_progress where step = 'autovacuum off'`)
	opts.StopAfterSteps = 0
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	open := len(source) - strings.Count(strings.Join(source, "\n"), "autovacuum_enabled=")
	if paused := read(`select jsonb_array_elements_text(record) from public.loadtest_copy_progress where step = 'autovacuum off'`); len(paused) < open {
		t.Errorf("the resumed copy paused autovacuum on %d tables, want each of the %d whose own options do not name it", len(paused), open)
	}
	if ended := read(options); !slices.Equal(ended, source) {
		t.Errorf("the finished copy's tables have the options\n%s\nwant the source's\n%s", strings.Join(ended, "\n"), strings.Join(source, "\n"))
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, newLogger("copy", io.Discard)); err != nil {
		t.Errorf("the finished copy: %v", err)
	}
	exec(`alter table public.events set (autovacuum_enabled = false)`)
	if err := checkCopyComplete(ctx, database, opts.CopyID, newLogger("copy", io.Discard)); err == nil || !strings.Contains(err.Error(), "autovacuum is off on events,") {
		t.Errorf("a copy with autovacuum off on events: %v, want it refused by that table's name", err)
	}
}
