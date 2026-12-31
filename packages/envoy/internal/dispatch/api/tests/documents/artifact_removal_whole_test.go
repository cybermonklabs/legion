//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func removalAt(t *testing.T, handler http.Handler, version, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+artifactID, nil, "alice")
}

func requireNoDeletionRow(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifact_deletions where artifact_id = $1::uuid)`, artifactID).Scan(&held); err != nil {
		t.Fatalf("read the deletion row of %s: %v", artifactID, err)
	}
	if held {
		t.Fatalf("artifact_deletions holds a row for %s, want none: no route writes a delete mark", artifactID)
	}
}

func everyArtifactIDColumn(t *testing.T, database *store.Store) []artifactColumn {
	t.Helper()
	const where = `
		from information_schema.columns c
		join information_schema.tables t
		  on t.table_schema = c.table_schema and t.table_name = c.table_name and t.table_type = 'BASE TABLE'
		where c.table_schema = 'public' and c.column_name like '%artifact\_id' and c.data_type = 'uuid'
	`
	return catalogueColumns(t, database, "the uuid columns named artifact_id",
		`select c.table_name, c.column_name `+where+` order by 1, 2`,
		`select count(*)::int `+where)
}

var censusExempt = []artifactColumn{
	{table: "question_document_revisions", column: "artifact_id"},
	{table: "question_owner_revisions", column: "artifact_id"},
	{table: "question_version_revisions", column: "artifact_id"},
	// It records the removal itself, by which the revisions above keep an owner.
	{table: "question_document_removals", column: "artifact_id"},
	{table: "search_term_queue", column: "artifact_id"},
}

var roomStateColumn = artifactColumn{table: "doc_room_state", column: "artifact_id"}

func assertNoRowNamesTheDocument(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	keys := everyArtifactKey(t, database)
	columns := everyArtifactIDColumn(t, database)
	if len(keys) == 0 || len(columns) < len(keys) {
		t.Fatalf("the census read %d foreign keys and %d uuid artifact_id columns; every key's column is one of those columns",
			len(keys), len(columns))
	}
	for _, exempt := range censusExempt {
		if !slices.Contains(columns, exempt) {
			t.Fatalf("the census exempts %s, which is not one of the uuid artifact_id columns it read: %v", exempt, columns)
		}
	}
	if !slices.Contains(columns, roomStateColumn) {
		t.Fatalf("the census reads %s as the removal's one kept row, which is not one of the uuid artifact_id columns it read: %v",
			roomStateColumn, columns)
	}
	for _, column := range slices.Concat(keys, columns) {
		if slices.Contains(censusExempt, column) {
			continue
		}
		if column == roomStateColumn {
			assertOneRemovedRoomStateRow(t, database, artifactID)
			continue
		}
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists(select 1 from `+column.table+` where `+column.column+` = $1)`, artifactID).Scan(&held); err != nil {
			t.Fatalf("read %s for the removed document: %v", column, err)
		}
		if held {
			t.Fatalf("%s still holds a row for the removed document %s", column, artifactID)
		}
	}
	var cited bool
	if err := database.Pool.QueryRow(ctx,
		`select exists(select 1 from refs where from_id = $1)`, artifactID).Scan(&cited); err != nil {
		t.Fatalf("read refs for the removed document: %v", err)
	}
	if cited {
		t.Fatalf("refs still holds a row for the removed document %s", artifactID)
	}
	for _, queue := range []string{
		"refs_grammar_owed", "refs_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_one_source_owed", "refs_one_source_seed_owed",
		"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
	} {
		var owed bool
		if err := database.Pool.QueryRow(ctx,
			`select exists(select 1 from `+queue+` where id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read %s for the removed document: %v", queue, err)
		}
		if owed {
			t.Fatalf("%s still holds a row for the removed document %s", queue, artifactID)
		}
	}
	var embedded string
	if err := database.Pool.QueryRow(ctx, `
		select concat_ws(',',
			(select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
			(select count(*) from embeddings where kind = 'document' and id = $1),
			(select count(*) from embedding_window_states where kind = 'document_block' and owner_key = $1),
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1))
	`, artifactID).Scan(&embedded); err != nil {
		t.Fatalf("read the embedding rows of the removed document: %v", err)
	}
	if embedded != "0,0,0,0" {
		t.Fatalf("the removed document %s still holds windows, a whole-text embedding, a window state and meaning copies %s, want none", artifactID, embedded)
	}
}

func assertOneRemovedRoomStateRow(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	var rows, removed int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int, count(*) filter (where removed and removed_at is not null)::int
		from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&rows, &removed); err != nil {
		t.Fatalf("read doc_room_state for the removed document: %v", err)
	}
	if rows != 1 || removed != 1 {
		t.Fatalf("doc_room_state holds %d rows naming the removed document %s, %d of them removed with a removal time; want exactly one removed row",
			rows, artifactID, removed)
	}
}

type removedEvent struct {
	Artifact model.Artifact `json:"artifact"`
}

func TestAnUntouchedRetiredDocumentIsRemovedWhole(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An untouched retired document", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	apitest.RetireTestDocument(t, database, document.ID)

	apitest.RemovedDocument(t, handler, document.ID)

	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&held); err != nil || held {
		t.Fatalf("the removed artifact row exists: %t (%v), want false", held, err)
	}
	assertNoRowNamesTheDocument(t, database, document.ID)
}

func TestUntouchedRoleLessDecisionsDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An untouched decisions document", "# Spec\n")
	made := apitest.EmptyDocument(t, handler, issue.Key, "Scratch notes")
	apitest.SeedExec(t, database, "the role-less decisions.md an earlier build made", `
		update artifacts set slug = 'decisions-md', name = 'decisions.md' where id = $1::uuid
	`, made.ID)
	document := apitest.ReadDocument(t, handler, made.ID)
	if document.Slug != "decisions-md" || document.Role != "" {
		t.Fatalf("the document made as decisions.md is %s with role %q, want the role-less slug decisions-md", document.Slug, document.Role)
	}

	apitest.RemovedDocument(t, handler, document.ID)

	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&held); err != nil || held {
		t.Fatalf("the removed artifact row exists: %t (%v), want false", held, err)
	}
	assertNoRowNamesTheDocument(t, database, document.ID)
}

func TestRemovedNameTakesANewUpload(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A name taken again", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Notes")
	apitest.RemovedDocument(t, handler, document.ID)

	again := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Notes", "# Notes\n\nWritten this time.\n").Artifact
	if again.ID == document.ID || again.Slug != document.Slug {
		t.Fatalf("the upload under the removed document's name made %s at %s, want a new document at %s", again.ID, again.Slug, document.Slug)
	}
}

func TestDeleteOfAMarkedDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A document a mark names", "# Spec\n")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Marked notes", "# Marked\n\nWritten in.\n").Artifact
	apitest.SeedExec(t, database, "a delete mark an earlier build wrote", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, '2026-12-10T00:00:00Z', '{"kind":"user","id":"bob"}', 1)
	`, document.ID)
	events := func() int {
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*)::int from events where payload->'artifact'->>'id' = $1`, document.ID).Scan(&count); err != nil {
			t.Fatalf("count the events of %s: %v", document.ID, err)
		}
		return count
	}
	before := events()

	for _, version := range []string{"v1", "v2"} {
		if response := removalAt(t, handler, version, document.ID); response.Code != http.StatusNoContent {
			t.Fatalf("delete the marked document at /api/%s: status=%d body=%s, want 204", version, response.Code, response.Body.String())
		}
	}

	var at time.Time
	var by string
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select d.deleted_at, d.deleted_by->>'id', d.delete_count
		from artifacts a join artifact_deletions d on d.artifact_id = a.id where a.id = $1
	`, document.ID).Scan(&at, &by, &count); err != nil {
		t.Fatalf("read the marked document after the deletes: %v", err)
	}
	if !at.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) || by != "bob" || count != 1 {
		t.Fatalf("the mark after the deletes is %s by %s, count %d; want it as it stood: 2026-12-10 by bob, count 1", at, by, count)
	}
	if after := events(); after != before {
		t.Fatalf("the deletes appended %d events of the document, want none", after-before)
	}
}

func TestDeleteOfAMarkedDocumentOfAClosedIssueChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A marked document of a closed issue", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Marked draft")
	apitest.MarkDeleted(t, database, document.ID, 1)
	requireDeletedBy(t, database, document.ID, "user", "alice")
	apitest.CloseIssue(t, handler, issue.Key)
	held := func() string {
		t.Helper()
		var state string
		if err := database.Pool.QueryRow(context.Background(), `
			select jsonb_build_object(
				'row', (select to_jsonb(a) from artifacts a where a.id = $1::uuid),
				'deletion', (select to_jsonb(d) from artifact_deletions d where d.artifact_id = $1::uuid),
				'events', (select count(*) from events where payload->'artifact'->>'id' = $1::uuid::text))::text
		`, document.ID).Scan(&state); err != nil {
			t.Fatalf("read what the database holds of %s: %v", document.ID, err)
		}
		return state
	}
	before := held()

	for _, version := range []string{"v1", "v2"} {
		if response := removalAt(t, handler, version, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("delete the marked document of the closed issue at /api/%s: status=%d body=%s, want 204 and no body",
				version, response.Code, response.Body.String())
		}
	}
	if after := held(); after != before {
		t.Fatalf("the marked document after the deletes is\n%s\nand before them it was\n%s", after, before)
	}

	apitest.UnmarkDeleted(t, database, document.ID)
	unmarked := held()
	for _, version := range []string{"v1", "v2"} {
		apitest.AssertRefusedOnClosedIssue(t, "the delete of the unmarked document at /api/"+version, removalAt(t, handler, version, document.ID))
	}
	if after := held(); after != unmarked {
		t.Fatalf("the unmarked document after the refusals is\n%s\nand before them it was\n%s", after, unmarked)
	}
}
