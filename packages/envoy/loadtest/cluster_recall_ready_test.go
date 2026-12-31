package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestAnInstancesLogSettingsAreReadOnAServer runs the read of the settings that keep a copy's rows out of an
// instance's log (cluster/scratch.sh's SCRATCH_LOG_SQL). This server has no cloudsql.iam_authentication, so
// that one is always named.
func TestAnInstancesLogSettingsAreReadOnAServer(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("cluster", "scratch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	between := func(start, end string) string {
		_, after, _ := strings.Cut(string(script), start)
		text, _, ended := strings.Cut(after, end)
		if !ended {
			t.Fatalf("cluster/scratch.sh holds no %s", start)
		}
		return text
	}
	flags, samples := strings.Fields(between("SCRATCH_LOG_FLAGS=(", ")")), strings.Fields(between("SCRATCH_LOG_SAMPLES=(", ")"))
	read := strings.NewReplacer("${SCRATCH_LOG_FLAGS[*]}", strings.Join(flags, " "), "${SCRATCH_LOG_SAMPLES[*]}", strings.Join(samples, " ")).
		Replace(between("SCRATCH_LOG_SQL=\"", "\"\n"))
	conn, err := pgx.Connect(t.Context(), testdb.DatabaseOn(t, os.Getenv("LEGION_TEST_PG_DSN"), "", "log_settings_test"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	for _, flag := range append(flags, samples...) {
		name, value, _ := strings.Cut(flag, "=")
		if _, err := conn.Exec(t.Context(), "select set_config($1, $2, false)", name, value); err != nil {
			t.Fatalf("set %s: %v", flag, err)
		}
	}
	const absent = "cloudsql.iam_authentication not in force, not off"
	for _, set := range []struct{ statement, want string }{
		{"select 1", absent},
		{"set log_statement = 'all'", absent + "; log_statement all, not none"},
		{"set log_min_duration_sample = 100", absent + "; log_min_duration_sample 100, not -1; log_statement all, not none"},
	} {
		if _, err := conn.Exec(t.Context(), set.statement); err != nil {
			t.Fatal(err)
		}
		var open string
		if err := conn.QueryRow(t.Context(), read).Scan(&open); err != nil {
			t.Fatalf("read the log settings after %s: %v", set.statement, err)
		}
		if open != set.want {
			t.Errorf("after %s the read answers %q, want %q", set.statement, open, set.want)
		}
	}
}

// TestARecallReadsTheTargetServersReadiness runs the read that a recall's pod waits on
// (cluster/scratch.sh's RECALL_READY_SH) on the target server's schema. That server keeps no record
// of the fill of the search items, since it runs none at boot, so there is none to wait for. A
// server that keeps the record is still waited for.
func TestARecallReadsTheTargetServersReadiness(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("cluster", "scratch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, read, _ := strings.Cut(string(script), "RECALL_READY_SH <<")
	_, read, _ = strings.Cut(read, "<<'SQL'\n")
	read, _, ended := strings.Cut(read, "\nSQL\n")
	if !ended {
		t.Fatal("cluster/scratch.sh holds no readiness query of a recall")
	}
	conn, err := openFillCompatibilityDatabase(t, "f860341").Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, server := range []struct{ record, want string }{
		{"", "true"},
		{"create table public.search_items_fill (done boolean not null); insert into public.search_items_fill values (true), (false)", "false"},
		{"update public.search_items_fill set done = true", "true"},
	} {
		if _, err := conn.Exec(t.Context(), server.record, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("write the fill's record: %v", err)
		}
		results, err := conn.Conn().PgConn().Exec(t.Context(), read).ReadAll()
		if err != nil {
			t.Fatalf("read the readiness after %q: %v", server.record, err)
		}
		var fill []string
		for _, row := range results[len(results)-1].Rows {
			if string(row[0]) == "fill" {
				fill = append(fill, string(row[1]))
			}
		}
		if len(fill) != 1 || fill[0] != server.want {
			t.Errorf("after %q the fill reads %q, want one %s", server.record, fill, server.want)
		}
	}
}
