//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestGoingEvidenceStampsLiveAndHistoricalSourceProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	for _, project := range []string{"HOME", "SOURCE", "MOVED", "OTHER"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "OTHER-1", "project_key": "OTHER"})
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker) values ('source-writer', 'MOVED', true)`)
	const file = "71000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'source-conversation', 'notes-txt', 'notes.txt', 'file', '{"kind":"user","id":"carol"}')`, file)
	writeAs := func(viewer Viewer, statement string, args ...any) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := SetViewer(ctx, tx, viewer); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, statement, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	const newVersion = `insert into artifact_versions (artifact_id, number, authors) values ($1, $2, '[{"kind":"session","id":"source-writer","owner":"dave"}]')`
	writeAs(Viewer{Person: "dave", Sees: []string{"SOURCE"}, HeldTo: "SOURCE"}, newVersion, file, 1)
	var run string
	facts.Row(t, database.Pool, &run, `insert into going_requests (author, project)
		values ('{"kind":"user","id":"carol"}', 'HOME') returning id::text`)
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'document', $2)`, run, file)
	assert := func(project string, want []string) {
		t.Helper()
		var current string
		if err := database.Pool.QueryRow(ctx, `select subject_project from artifacts where id=$1`, file).Scan(&current); err != nil || current != project {
			t.Fatalf("source project=%q (%v), want %s", current, err, project)
		}
		var targets, copied []string
		if err := database.Pool.QueryRow(ctx, `select target_project_keys, copied_project_keys from going_request_sources where request_id=$1`, run).Scan(&targets, &copied); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(copied, "SOURCE") || !slices.Equal(targets, want) {
			t.Fatalf("targets=%v copied=%v, want targets=%v and retained SOURCE", targets, copied, want)
		}
	}
	assert("SOURCE", []string{"SOURCE"})
	writeAs(Viewer{Person: "carol", Sees: []string{"HOME", "SOURCE", "MOVED", "OTHER"}, Open: true}, newVersion, file, 2)
	assert("MOVED", []string{"MOVED", "SOURCE"})
	changeRow(t, database, `update going_request_sources set kind='issue', item_id='OTHER-1' where request_id=$1`, run)
	var targets []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from going_request_sources where request_id=$1`, run).Scan(&targets); err != nil || !slices.Equal(targets, []string{"OTHER"}) {
		t.Fatalf("after the replacement targets=%v (%v), want [OTHER]", targets, err)
	}
}

// TestEvidenceOfAnUnknownItemIsReadByNobody: a run can have read an item that is no longer found. Its rows stay hidden from
// a full member beside a private project, also after the key fill and after a write of an older server.
func TestEvidenceOfAnUnknownItemIsReadByNobody(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	plant(t, database, "projects", map[string]any{"key": "HIDDEN", "visibility": "private", "owner": "alice"})
	var run string
	facts.Row(t, database.Pool, &run, `insert into going_requests (author, project)
		values ('{"kind":"user","id":"carol"}', '') returning id::text`)
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values
		($1, 'unknown', 'retained-unknown'), ($1, 'document', 'malformed-uuid'), ($1, 'issue', 'MISSING-1')`, run)
	for table, want := range map[string]int{"going_request_sources": 3} {
		assert := func() {
			t.Helper()
			var marked, visible int
			if err := database.Pool.QueryRow(ctx, `select count(*) from `+table+` t where request_id=$1
				and $2 = any(target_project_keys)`, run, NobodyTarget).Scan(&marked); err != nil || marked != want {
				t.Fatalf("%s holds %d rows that nobody may read (%v), want %d", table, marked, err, want)
			}
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if err := SetViewer(ctx, tx, Viewer{Person: "carol", Open: true}); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select count(*) from `+table+` where request_id=$1`, run).Scan(&visible)
			})
			if err != nil || visible != 0 {
				t.Fatalf("%s unknown identity visible=%d (%v)", table, visible, err)
			}
		}
		assert()
		if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, []keyFill{{table: table}}); err != nil {
			t.Fatal(err)
		}
		assert()
		changeRow(t, database, `update `+table+` set request_id=request_id where request_id=$1`, run)
		assert()
	}
}

func TestGoingEvidenceOldWriterAndUnfilledBackfillKeepAllowedRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "LIVE"})
	plant(t, database, "issues", map[string]any{"key": "LIVE-1", "project_key": "LIVE"})
	ctx := t.Context()
	var run string
	facts.Row(t, database.Pool, &run, `insert into going_requests (author, project)
		values ('{"kind":"user","id":"carol"}', '') returning id::text`)
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'LIVE-1')`, run)
	statement, err := RowSecurityClasses.fillStatement("going_request_sources")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role=replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update going_request_sources set target_project_keys=null, copied_project_keys=null,
			target_owner_required=null, copied_owner_required=null, target_parties=null, copied_parties=null where request_id=$1`, run)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var changed int
	if err := database.Pool.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil || changed != 1 {
		t.Fatalf("the fill changed %d rows (%v), want 1", changed, err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: []string{"LIVE"}, Open: true}); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from going_request_sources where request_id=$1`, run).Scan(&n); err != nil {
			return err
		} else if n != 1 {
			t.Errorf("the reader sees %d of the restored evidence, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
