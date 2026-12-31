package telemetry_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	ciViewsPlanVersion   = 20261231013000
	ciViewsPlanMigration = "20261231013000_ci_views_plan.up.sql"
)

func TestCIViewsKeepEveryRowAfterThePlanningMigration(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, ciViewsPlanVersion); err != nil {
		t.Fatalf("apply the schema preceding the planning migration: %v", err)
	}
	store.GrantReaders(t)

	fixture, err := os.ReadFile("testdata/ci-views-plan/fixture.sql")
	if err != nil {
		t.Fatal(err)
	}
	applyCIViewStatements(t, store, telemetrytest.Admin, string(fixture))
	const population = `SELECT (SELECT count() FROM events.ci_runs), (SELECT count() FROM events.ci_jobs),
		(SELECT count() FROM events.github_deliveries), (SELECT count() FROM events.pull_request_credit_events)`
	if got := store.Query(t, telemetrytest.Admin, population); got != "9000\t17995\t12000\t4" {
		t.Fatalf("fixture run, job, delivery and attribution counts = %q", got)
	}

	output := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if output == "" {
		t.Fatal("set TEST_UNDECLARED_OUTPUTS_DIR to save the one-time migration proof")
	}
	evidence, err := os.Create(filepath.Join(output, "ci-views-parity.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := evidence.Close(); err != nil {
			t.Error(err)
		}
	}()
	encode := json.NewEncoder(evidence)
	record := func(stage string, data any) {
		t.Helper()
		if err := encode.Encode(map[string]any{"stage": stage, "data": data}); err != nil {
			t.Fatal(err)
		}
	}

	reads := ciViewReads()
	strict := ciViewRead{
		source:     "repository_ci_r5_counts(repository = 'GEN/ONE', since = '2026-12-01 00:00:00', until = '2026-12-11 00:00:00') SETTINGS join_use_nulls = 1",
		projection: "figure, items",
		login:      telemetrytest.Admin,
	}
	reads = append(reads, strict)
	before := make([][]string, len(reads))
	for i, read := range reads {
		before[i] = ciViewRows(t, store, read)
	}
	grantsBefore := ciViewReaderGrants(t, store)

	migration, err := telemetry.SchemaFiles.ReadFile("schema/" + ciViewsPlanMigration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(migration))
	if err != nil {
		t.Fatal(err)
	}
	if len(statements) < 2 {
		t.Fatal("the migration has no proper prefix to replay")
	}
	// A failed migration can leave a prefix applied with no recorded version. The retry
	// executes every statement again, including the completed prefix.
	prefix := statements[:len(statements)/2]
	for _, statement := range prefix {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("apply interrupted migration prefix: %v", err)
		}
	}
	applied := store.MigrateSchema(t)
	record("replay", map[string]any{"prefix_statements": len(prefix), "migration_statements": len(statements), "applied": applied})
	if !slices.Contains(applied, ciViewsPlanVersion) {
		t.Fatalf("retry applied %v, want version %d", applied, ciViewsPlanVersion)
	}

	for i, read := range reads {
		after := ciViewRows(t, store, read)
		record("read", map[string]any{
			"source": read.source, "projection": read.projection, "user": read.login.User,
			"before": before[i], "after": after,
		})
		if i == len(reads)-1 && after[1] != "String\tUInt64" {
			t.Errorf("R5 count types with join_use_nulls = 1: %q, want String and UInt64", after[1])
		}
		if !slices.Equal(before[i], after) {
			first := 0
			for first < min(len(before[i]), len(after)) && before[i][first] == after[first] {
				first++
			}
			t.Errorf("%s as %s: rows changed at line %d of the sorted result (before %d rows, after %d): before %q, after %q",
				read.source, read.login.User, first+1, len(before[i])-2, len(after)-2, ciViewLine(before[i], first), ciViewLine(after, first))
		}
		t.Logf("%s as %s: compared %d rows and their column types", read.source, read.login.User, len(after)-2)
	}
	afterGrants := ciViewReaderGrants(t, store)
	record("grants", map[string]string{"before": grantsBefore, "after": afterGrants})
	if afterGrants != grantsBefore {
		t.Errorf("reader grants changed after replay:\nbefore %s\nafter %s", grantsBefore, afterGrants)
	}
}

type ciViewRead struct {
	source     string
	projection string
	login      telemetry.Login
	empty      bool
}

func ciViewReads() []ciViewRead {
	const full = "repository = 'GEN/ONE', since = '2026-12-01 00:00:00', until = '2026-12-11 00:00:00'"
	const narrow = "repository = 'GEN/ONE', since = '2026-12-06 00:00:00', until = '2026-12-10 00:00:00'"
	const required = ", required = ['ci-ok', 'pr-title']"
	const alternate = ", required = ['ci-ok', 'test']"
	const private = "repository = 'gen/two', since = '2026-12-01 00:00:00', until = '2026-12-11 00:00:00'"
	const heads = "* REPLACE (arraySort(jobs) AS jobs, arraySort(run_times) AS run_times)"
	var reads []ciViewRead
	for _, window := range []struct{ dates, checks string }{{full, required}, {narrow, alternate}} {
		reads = append(reads,
			ciViewRead{"repository_ci_heads(" + window.dates + window.checks + ")", heads, telemetrytest.DispatchRows, false},
			ciViewRead{"repository_ci_wait_part_ranks(" + window.dates + window.checks + ")", "*", telemetrytest.DispatchRows, false},
			ciViewRead{"repository_ci_double_runs(" + window.dates + ")", "*", telemetrytest.DispatchRows, false},
			ciViewRead{"repository_ci_rework(" + window.dates + ")", "*", telemetrytest.DispatchRows, false},
			ciViewRead{"repository_ci_r5_counts(" + window.dates + ")", "*", telemetrytest.DispatchRows, false},
		)
	}
	reads = append(reads,
		ciViewRead{"repository_ci_wait_part_ranks_public(" + full + required + ")", "*", telemetrytest.Reader, false},
		ciViewRead{"repository_ci_rework_public(" + full + ")", "*", telemetrytest.Reader, false},
		ciViewRead{"repository_ci_rework_summary_public(" + full + ")", "*", telemetrytest.Reader, false},
		ciViewRead{"repository_ci_r5_counts_public(" + full + ")", "*", telemetrytest.Reader, false},
		ciViewRead{"repository_ci_r5_counts_public(" + private + ")", "*", telemetrytest.Reader, true},
	)
	for _, issue := range []string{"CI-1", "CI-2"} {
		for _, view := range []string{"issue_ci_waits", "issue_ci_totals"} {
			reads = append(reads, ciViewRead{view + "(project = 'CI', issue_key = '" + issue + "')", "*", telemetrytest.DispatchRows, false})
		}
	}
	return reads
}

func applyCIViewStatements(t *testing.T, store *telemetrytest.Store, login telemetry.Login, sql string) {
	t.Helper()
	statements, err := telemetry.Statements(sql)
	if err != nil {
		t.Fatal(err)
	}
	client := store.Client(login)
	for i, statement := range statements {
		if err := client.Exec(t.Context(), statement); err != nil {
			t.Fatalf("apply statement %d as %s: %v", i+1, login.User, err)
		}
	}
}

func ciViewRows(t *testing.T, store *telemetrytest.Store, read ciViewRead) []string {
	t.Helper()
	query := "SELECT " + read.projection + " FROM events." + read.source + " FORMAT TabSeparatedWithNamesAndTypes"
	answer, err := store.Client(read.login).Query(t.Context(), query)
	if err != nil {
		t.Fatalf("query %s as %s: %v", read.source, read.login.User, err)
	}
	lines := strings.Split(strings.TrimSuffix(answer, "\n"), "\n")
	if len(lines) < 2 || read.empty != (len(lines) == 2) {
		t.Fatalf("%s as %s: got %d lines, expected names, types and empty=%t", read.source, read.login.User, len(lines), read.empty)
	}
	// Views without ORDER BY can change row order with the plan. Sorting preserves duplicate rows.
	slices.Sort(lines[2:])
	return lines
}

func ciViewLine(lines []string, i int) string {
	if i == len(lines) {
		return "<end of result>"
	}
	return lines[i]
}

func ciViewReaderGrants(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	read := store.Query(t, telemetrytest.Admin, "SHOW GRANTS FOR legion_reader")
	dispatch := store.Query(t, telemetrytest.Admin, "SHOW GRANTS FOR legion_dispatch_reader")
	if read == "" || dispatch == "" {
		t.Fatal("no reader grants to compare")
	}
	return read + "\n" + dispatch
}
