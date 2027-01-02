package telemetry_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// A single issue's head and CI reads must stay within the dispatch reader's
// limits at volume. The control removes the production view's indexed IN
// filter; a direct indexed IN read provides a second comparison. One noise job and run in 50
// lies in the target repository on other heads, so only the head SHA can select the target job.
func TestIssueCIWaitReadsWithinReaderLimitsAtVolume(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	f := newTimelineFixture(t)
	f.issue("TL-96", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-96", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 96, "to": "TL-96"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 96,
		"pull_request": map[string]any{"number": 96, "state": "open", "head": map[string]any{"sha": "ffffffffffffffffffffffffffffffffffffffff", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)

	admin := store.Client(telemetrytest.Admin)
	if count(t, store, "SELECT count() FROM events.ci_jobs_by_head") == 0 {
		text, err := os.ReadFile(filepath.Join("testdata", "ci-wait-volume", "fill.sql"))
		if err != nil {
			t.Fatal(err)
		}
		fill, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range fill {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("fill CI volume: %v", err)
			}
		}
	}
	for _, statement := range []string{
		`INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at) VALUES
('a/target','ffffffffffffffffffffffffffffffffffffffff',9000001,9000001,1,4,'completed','success','target','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`,
		`INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,conclusion,name,created_at,run_started_at,updated_at,received_at) VALUES
('a/target','ffffffffffffffffffffffffffffffffffffffff',9000001,1,3,'completed','success','target','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill CI volume: %v", err)
		}
	}
	for table, minimum := range map[string]int{"pull_request_head_events": 1000000, "ci_jobs_by_head": 2000000, "ci_runs_by_head": 500000} {
		if got := count(t, store, "SELECT count() FROM events."+table); got < minimum {
			t.Fatalf("events.%s holds %d rows, want at least %d", table, got, minimum)
		}
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT toUInt8(getSetting('enable_join_runtime_filters_index_analysis'))"); got != "0" {
		t.Fatalf("dispatch reader's runtime index analysis = %q, want the 26.8 default 0", got)
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"a/target"}},
	}); err != nil {
		t.Fatal(err)
	}

	const query = "SELECT project, issue_key, repo, number, head_sha, job_id, status FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-96')"
	const want = "TL\tTL-96\ta/target\t96\tffffffffffffffffffffffffffffffffffffffff\t9000001\tcompleted"
	if got := store.Query(t, telemetrytest.DispatchReader, query); got != want {
		t.Fatalf("target job = %q, want %q", got, want)
	}
	pruned := timedRead(t, store, telemetrytest.DispatchReader, query)
	indexed := timedRead(t, store, telemetrytest.Admin, "SELECT * FROM events.ci_jobs_by_head WHERE (repository, head_sha) IN (SELECT repo, head_sha FROM events.pull_request_heads(project = 'TL', issue_key = 'TL-96'))")
	restore := removeCIJobIndexFilter(t, store)
	without, err := admin.Query(t.Context(), query+" FORMAT TabSeparated SETTINGS query_plan_join_swap_table = 0")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(without, "\n"); got != want {
		t.Fatalf("plain-view control changed the result: got %q, want %q", got, want)
	}
	unpruned := timedRead(t, store, telemetrytest.Admin, query)
	restore()
	t.Logf("CI job read: parameterized %d rows/%d bytes; plain view %d rows/%d bytes; indexed IN %d rows/%d bytes", pruned.rows, pruned.bytes, unpruned.rows, unpruned.bytes, indexed.rows, indexed.bytes)
	if unpruned.rows < 10*pruned.rows {
		t.Errorf("plain-view control read %d rows, want at least 10 times the parameterized view's %d", unpruned.rows, pruned.rows)
	}
	if pruned.rows > 10*indexed.rows+10000 {
		t.Errorf("the filtered join read %d rows, not near the indexed IN control's %d", pruned.rows, indexed.rows)
	}
	views := []struct {
		name, columns string
		parameterized bool
	}{
		{"pull_request_heads", "project, issue_key, repo, number, head_sha, from_at, to_at", true},
		{"issue_ci_run_attempts", "*", true},
		{"issue_ci_runs", "*", true},
		{"issue_ci_waits", "*", true},
		{"issue_ci_totals", "*", true},
		{"pull_request_heads_public", "*", true},
		{"issue_ci_jobs_public", "*", true},
		{"issue_ci_runs_public", "*", true},
		{"issue_ci_waits_public", "*", false},
		{"issue_ci_totals_public", "*", false},
		{"issue_pull_requests", "project, issue_key, repo, number, opened_at, reviewed_at, merged_at, closed_at", false},
		{"issue_intervals", "project, issue_key, position, from_at, kind, segment, state, person, detail, ref, open", false},
	}
	for _, view := range views {
		query := "SELECT " + view.columns + " FROM events." + view.name
		if view.parameterized {
			query += "(project = 'TL', issue_key = 'TL-96')"
		} else {
			query += " WHERE project = 'TL' AND issue_key = 'TL-96'"
		}
		figures := timedRead(t, store, telemetrytest.DispatchReader, query)
		t.Logf("events.%s: %d ms, %d rows, %d bytes under dispatch reader limits", view.name, figures.median, figures.rows, figures.bytes)
	}
}

// removeCIJobIndexFilter recreates the production view without only its
// indexed IN clause, so the control takes the same join over the whole table.
// The view of an issue's jobs in parts holds the clause; events.issue_ci_jobs_of
// reads it as one part.
func removeCIJobIndexFilter(t *testing.T, store *telemetrytest.Store) func() {
	t.Helper()
	original := timelineStatement(t, "CREATE OR REPLACE VIEW events.issue_ci_jobs_part_of\n")
	const filter = `    WHERE (j.repository, j.head_sha) IN (
        SELECT repository, head_sha FROM events.pull_request_head_events
        WHERE head_sha != '' AND has({parts:Array(UInt64)}, cityHash64(toString(repository), head_sha) % {part_count:UInt64})
            AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))})
    )
`
	if !strings.Contains(original, filter) {
		t.Fatal("control cannot find the production CI head index filter")
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), strings.Replace(original, filter, "", 1)); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Schema).Exec(ctx, original); err != nil {
			t.Errorf("restore indexed CI view: %v", err)
		}
	}
	t.Cleanup(restore)
	return restore
}
