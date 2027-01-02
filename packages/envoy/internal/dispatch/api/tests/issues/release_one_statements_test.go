//go:build !race && testhooks

package issues_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var messageTableNames = regexp.MustCompile(`\b(messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys|user_agent_thread_dismissed|question_message|message_id)\b`)

var sqlComments = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)

var messageReadingObjects = map[string]string{
	"meaning_vectors_owner":          "release 2, the drop, which gives it a body that reads comments alone",
	"graph_edges_messages":           "release 2, the drop, which drops the view",
	"graph_edges_message_block_refs": "release 2, the drop, which drops the view",
	"graph_edges_blocks":             "release 2, the drop, which gives the view no select of message_blocks",
}

// TestReleaseOneSendsNoStatementThatNamesAMessageTable runs every writer of postWriters, every
// reader of postReaders, one pass of each background job and each search by meaning_vectors on a server whose database holds a
// moved post of each shape, and fails on each statement the database counted for them whose text
// names a message table or column: release 1 reads no message table, which the drop of release 2
// needs. The seed and the audit run first, and the database's own counts are reset after them;
// the stored functions and views a statement calls are listed (messageReadingObjects) and held
// to still reading a message table. A statement the rig sends in a base process's place while the
// counts run, which holds baseWriteMarker, is none of release 1's and is left out.
func TestReleaseOneSendsNoStatementThatNamesAMessageTable(t *testing.T) {
	// Not parallel: it resets the statements pg_stat_statements counts for its database and reads them
	rig := testserver.NewReleaseOneRig(t)
	rig.InstallAudit(t)
	requireTopStatements(t, rig)
	ctx := context.Background()
	if _, err := rig.Database.Pool.Exec(ctx, `
		select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`); err != nil {
		t.Fatalf("reset this database's statements: %v", err)
	}
	rig.StartRelay(t)
	for _, writer := range testserver.PostWriters {
		t.Run("write "+writer.Name(), func(t *testing.T) { writer.Drive(t, rig) })
	}
	for _, reader := range testserver.PostReaders {
		t.Run("read "+reader.Name(), func(t *testing.T) {
			reader.Read(t, rig, reader.Posts.Write(t, rig))
			if reader.Posts.Moved != "" {
				reader.Read(t, rig, rig.MovedPost(t, reader.Posts.Moved))
			}
		})
	}
	rig.SettleEveryIntent(t)
	t.Run("one pass of each background job", func(t *testing.T) { rig.PassEachJob(t) })
	t.Run("the searches by the arms of meaning_vectors", func(t *testing.T) { rig.SearchByMeaningVectors(t) })

	rows, err := rig.Database.Pool.Query(ctx, `
		select query from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel`)
	if err != nil {
		t.Fatalf("read this database's statements: %v", err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read this database's statements: %v", err)
	}
	if len(statements) == 0 {
		t.Fatal("pg_stat_statements counted no statement of this database: nothing was read")
	}
	for _, statement := range statements {
		if strings.Contains(statement, apitest.BaseWriteMarker) {
			continue
		}
		if named := messageTableNames.FindString(sqlComments.ReplaceAllString(statement, "")); named != "" {
			t.Errorf("a statement names %s: %s", named, statement)
		}
	}
	for object, replaced := range messageReadingObjects {
		var body string
		if err := rig.Database.Pool.QueryRow(ctx, `
			select coalesce((select string_agg(prosrc, ' ') from pg_proc where proname = $1),
			                (select pg_get_viewdef(c.oid) from pg_class c where c.relname = $1 and c.relkind = 'v'), '')`,
			object).Scan(&body); err != nil {
			t.Fatalf("read the body of %s: %v", object, err)
		}
		if !messageTableNames.MatchString(body) {
			t.Errorf("%s reads no message table now, and messageReadingObjects still names it (replaced by %s)", object, replaced)
		}
	}
}

func requireTopStatements(t *testing.T, rig *testserver.ReleaseOneRig) {
	t.Helper()
	ctx := context.Background()
	var libraries string
	if err := rig.Database.Pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		t.Fatalf("the server does not preload pg_stat_statements (shared_preload_libraries = %q): run this test in //packages/envoy/internal/dispatch/api/tests/issues:pg_stat_test", libraries)
	}
	if _, err := rig.Database.Pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("create pg_stat_statements, which the server preloads: %v", err)
	}
	var track string
	if err := rig.Database.Pool.QueryRow(ctx, "select current_setting('pg_stat_statements.track')").Scan(&track); err != nil || track != "top" {
		t.Fatalf("pg_stat_statements.track is %q (%v), want top: a statement a trigger runs would count as one the server sent", track, err)
	}
}
