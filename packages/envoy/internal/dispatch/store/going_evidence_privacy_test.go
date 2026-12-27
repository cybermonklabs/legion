package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestGoingEvidenceStampsLiveAndHistoricalSourceProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	for _, project := range []string{"HOME", "SOURCE", "MOVED", "OTHER"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "OTHER-1", "project_key": "OTHER"})
<<<<<<< 05a4f6ee
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'writer', 'file', 'File', 'file', '{"kind":"user","id":"carol","project":"SOURCE"}')`, rowSecurityFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body)
		values ($1, $2, '{"kind":"user","id":"carol","project":"SOURCE"}', 'old source words')`, rowSecurityCommentSource, rowSecurityFile)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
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
>>>>>>> origin/legion/i19-e812
	var run string
	if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"carol"}', 'HOME', 'source protection', now()+interval '1 hour') returning id::text`).Scan(&run); err != nil {
		t.Fatal(err)
	}
<<<<<<< 05a4f6ee
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'comment', $2)`, run, rowSecurityCommentSource)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'SOURCE-1')`, run)
=======
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'document', $2)`, run, file)
>>>>>>> origin/legion/i19-e812
	changeRow(t, database, `insert into going_events (request_id, sequence, name, data)
<<<<<<< 05a4f6ee
		values ($1, 1, 'item', jsonb_build_object('kind', 'comment', 'id', $2::text, 'title', 'old source words'))`, run, rowSecurityCommentSource)
	assert := func(want []string) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		values ($1, 1, 'item', '{"kind":"issue","id":"SOURCE-1","title":"old source words"}')`, run)
	assert := func(want []string) {
=======
		values ($1, 1, 'item', jsonb_build_object('kind', 'document', 'id', $2::text, 'title', 'old source words'))`, run, file)
	assert := func(project string, want []string) {
>>>>>>> origin/legion/i19-e812
		t.Helper()
		var current string
		if err := database.Pool.QueryRow(ctx, `select subject_project from artifacts where id=$1`, file).Scan(&current); err != nil || current != project {
			t.Fatalf("source project=%q (%v), want %s", current, err, project)
		}
		for _, table := range []string{"going_request_sources", "going_events"} {
			var targets, copied []string
			if err := database.Pool.QueryRow(ctx, `select target_project_keys, copied_project_keys from `+table+` where request_id=$1`, run).Scan(&targets, &copied); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(copied, "SOURCE") || !slices.Equal(targets, want) {
				t.Fatalf("%s targets=%v copied=%v, want targets=%v and retained SOURCE", table, targets, copied, want)
			}
		}
	}
<<<<<<< 05a4f6ee
	assert([]string{"SOURCE"})
	contentCredentialWrite(t, database, "carol", "MOVED", rowSecurityEditSource, rowSecurityCommentSource)
	assert([]string{"MOVED", "SOURCE"})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	assert([]string{"SOURCE"})
	changeRow(t, database, `update issues set project_key='MOVED' where key='SOURCE-1'`)
	assert([]string{"MOVED", "SOURCE"})
=======
	assert("SOURCE", []string{"SOURCE"})
	writeAs(Viewer{Person: "carol", Sees: []string{"HOME", "SOURCE", "MOVED", "OTHER"}, Open: true}, newVersion, file, 2)
	assert("MOVED", []string{"MOVED", "SOURCE"})
>>>>>>> origin/legion/i19-e812
	changeRow(t, database, `update going_events set data = data || '{"writer_update":true}' where request_id=$1`, run)
<<<<<<< 05a4f6ee
	assert([]string{"MOVED", "SOURCE"})
	changeRow(t, database, `update going_request_sources set kind='issue', item_id='OTHER-1' where request_id=$1`, run)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	assert([]string{"MOVED", "SOURCE"})
	changeRow(t, database, `update going_request_sources set item_id='OTHER-1' where request_id=$1`, run)
=======
	assert("MOVED", []string{"MOVED", "SOURCE"})
	changeRow(t, database, `update going_request_sources set kind='issue', item_id='OTHER-1' where request_id=$1`, run)
>>>>>>> origin/legion/i19-e812
	changeRow(t, database, `update going_events set data='{"kind":"issue","id":"OTHER-1","title":"replacement words"}' where request_id=$1`, run)
	for _, table := range []string{"going_request_sources", "going_events"} {
		var targets []string
		if err := database.Pool.QueryRow(ctx, `select target_project_keys from `+table+` where request_id=$1`, run).Scan(&targets); err != nil || !slices.Equal(targets, []string{"OTHER"}) {
			t.Fatalf("replacement %s targets=%v (%v), want OTHER only", table, targets, err)
		}
	}
}

func TestGoingEvidenceUnknownIdentityStaysIncompleteAfterFillAndOldWriterUpdate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	// A full member reads a row of unknown identity while no project is hidden from them.
	plant(t, database, "projects", map[string]any{"key": "HIDDEN", "visibility": "private", "owner": "alice"})
	var run string
	if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"carol"}', '', 'unknown inputs', now()+interval '1 hour') returning id::text`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values
		($1, 'unknown', 'retained-unknown'), ($1, 'document', 'malformed-uuid'), ($1, 'issue', 'MISSING-1')`, run)
	changeRow(t, database, `insert into going_events (request_id, sequence, name, data) values
		($1, 1, 'item', '{"kind":"unknown","id":"retained-event"}'),
		($1, 2, 'item', '{"kind":"document","id":null}')`, run)
	for _, table := range []string{"going_request_sources", "going_events"} {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		want := 3
		if table == "going_events" {
			want = 2
		}
		assert := func() {
			t.Helper()
			var incomplete, visible int
			if err := database.Pool.QueryRow(ctx, `select count(*) from `+table+` t where request_id=$1
				and (`+metadata.Complete+`) is not true`, run).Scan(&incomplete); err != nil || incomplete != want {
				t.Fatalf("%s incomplete=%d (%v), want %d", table, incomplete, err, want)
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
	if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"carol"}', '', 'earlier writer', now()+interval '1 hour') returning id::text`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'issue', 'LIVE-1')`, run)
	changeRow(t, database, `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', '{"kind":"issue","id":"LIVE-1"}')`, run)
	for _, table := range []string{"going_request_sources", "going_events"} {
		statement, err := RowSecurityClasses.fillStatement(table)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role=replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update `+table+` set target_project_keys=null, copied_project_keys=null,
				target_owner_required=null, copied_owner_required=null, target_parties=null, copied_parties=null where request_id=$1`, run)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var changed int
		if err := database.Pool.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil || changed != 1 {
			t.Fatalf("%s fill changed=%d (%v), want 1", table, changed, err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: []string{"LIVE"}, Open: true}); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(ctx, `select count(*) from `+table+` where request_id=$1`, run).Scan(&n); err != nil {
				return err
			} else if n != 1 {
				t.Errorf("%s restored authorized evidence=%d, want 1", table, n)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
