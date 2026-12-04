// version_schema_version_test.go holds the writers' test of INFRA-7476's stored schema version
// (plan S3, "Writers", and task T4): each insert of a document version records
// pmdoc.DocumentSince of the tree whose rendering it stores, by this build's manifest, and a file
// version records none.
//
// The test reaches each writer only through a seam the base commit has, a route or the browser
// editor's socket, and reads the record by SQL, so it compiles at the base and fails there on its
// assertions (plan S7): it adds the column itself (addSchemaVersionColumn), which changes nothing
// at the head and at the base leaves every writer's record null.
package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The schema versions the rows' documents record, each the highest since blocks.json gives an
// element the document holds: a paragraph names no since, which the manifest reads as 1; a
// plan_task is 3, its steps attribute 5 and its merges attribute 11.
const (
	paragraphsSince     = 1
	planTaskStepsSince  = 5
	planTaskMergesSince = 11
)

// The documents the rows write: paragraphs alone, a plan_task with steps, and a plan_task with
// steps and merges, each beside a paragraph that an edit can keep alone.
const (
	schemaVersionParagraphs = "The first paragraph.\n\nThe second paragraph.\n"
	schemaVersionSteps      = "Intro paragraph.\n\n:::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n"
	schemaVersionMerges     = "Intro paragraph.\n\n:::plan_task{#b merges=\"true\" steps=\"implementer reviewer\"}\nDo the change.\n:::\n"
)

// addSchemaVersionColumn adds migration M1's schema_version column where the database lacks it.
// At the head M1 has added it, so the statement changes nothing; at the base it adds it with no
// constraint, and each writer, naming its own columns, leaves it null.
func addSchemaVersionColumn(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(),
		`alter table artifact_versions add column if not exists schema_version integer`); err != nil {
		t.Fatalf("add the schema_version column the database lacks: %v", err)
	}
}

// requireRecordedSchemaVersion holds version number of artifactID, which the writer row names
// wrote, to recording want: the schema version that reads the version's text (want > 0), read by
// SQL, or no record for a file version (want 0). A document's want is also what this build's
// manifest says of the text the row stores, pmdoc.DocumentSince of its rendering read back, so a
// writer that recorded anything other than DocumentSince of what it stored fails here, and so does
// a row whose document does not hold what its want says.
func requireRecordedSchemaVersion(t *testing.T, database *store.Store, row, artifactID string, number, want int) {
	t.Helper()
	var markdown *string
	var recorded *int
	if err := database.Pool.QueryRow(t.Context(),
		`select markdown, schema_version from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, number).Scan(&markdown, &recorded); err != nil {
		t.Fatalf("%s: read version %d of %s: %v", row, number, artifactID, err)
	}
	if want == 0 {
		if markdown != nil || recorded != nil {
			t.Errorf("%s: version %d of %s holds markdown %t and records schema version %s, want a file version that records none",
				row, number, artifactID, markdown != nil, recordedText(recorded))
		}
		return
	}
	if markdown == nil {
		t.Fatalf("%s: version %d of %s holds no markdown, want a document version", row, number, artifactID)
	}
	tree, err := pmdoc.ParseRendering(*markdown)
	if err != nil {
		t.Fatalf("%s: read version %d of %s back: %v", row, number, artifactID, err)
	}
	if since := pmdoc.DocumentSince(tree); since != want {
		t.Fatalf("%s: version %d of %s reads as schema version %d by this build's manifest, want %d: the row does not store what it says (%q)",
			row, number, artifactID, since, want, *markdown)
	}
	if recorded == nil || *recorded != want {
		t.Errorf("%s: version %d of %s records schema version %s, want %d, pmdoc.DocumentSince of the text it stores (%q)",
			row, number, artifactID, recordedText(recorded), want, *markdown)
	}
}

// recordedText is a recorded schema version as a failure prints it.
func recordedText(recorded *int) string {
	if recorded == nil {
		return "null"
	}
	return fmt.Sprint(*recorded)
}

// TestAStoredVersionRecordsTheSchemaVersionThatReadsIt holds each writer of a version to the
// record of plan S3: each document version records pmdoc.DocumentSince of the tree it stores the
// rendering of, never the manifest's own version, and a file version records none. Each row is a
// writer reached through the route or the surface it serves, and writes a version whose record
// differs from the one its document's version before it holds, so a writer that copied an earlier
// record fails too: issue creation's spec, an upload of a new document and its replacement, an
// edit (a version the edit route writes itself, SnapshotVersion), a rebuild from supplied markdown
// of a history that does not load, a named version of what a browser wrote, the settlement of
// what a browser wrote next, and a file upload. The document service runs on a fake clock, so the
// one settlement that writes a version runs where the test moves the clock to it
// (awaitArtifactVersionOn), and none writes one before the named version reads the live document.
func TestAStoredVersionRecordsTheSchemaVersionThatReadsIt(t *testing.T) {
	t.Parallel()
	for _, since := range []int{paragraphsSince, planTaskStepsSince, planTaskMergesSince} {
		if since >= pmdoc.SchemaVersion() {
			t.Fatalf("a row records schema version %d, which is not below this build's manifest (%d): a writer that recorded the manifest's version would pass it",
				since, pmdoc.SchemaVersion())
		}
	}
	documentClock := clocktest.New(time.Now())
	var broken *invalidLoadOnceStore
	handler, database, deps := newTestServer(t, testServerOptions{
		documentClock:  documentClock,
		documentSocket: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	addSchemaVersionColumn(t, database)
	documents := deps.Docs.(*docs.Service)

	issue := createInteractionIssue(t, handler, "SCHV", "Record the schema version of each version", schemaVersionParagraphs)
	requireRecordedSchemaVersion(t, database, "issue creation", issue.PrimaryArtifactID, 1, paragraphsSince)

	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	plan := decodeBody[uploadedArtifact](t, wantStatus(t, "upload plan.md", dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "plan.md", "content": schemaVersionSteps,
	}, "alice"), http.StatusCreated)).Artifact.ID
	requireRecordedSchemaVersion(t, database, "upload", plan, 1, planTaskStepsSince)

	wantStatus(t, "replace plan.md", dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "plan.md", "content": schemaVersionMerges, "precondition": uploadBase(t, handler, plan),
	}, "alice"), http.StatusCreated)
	requireRecordedSchemaVersion(t, database, "replacement", plan, 2, planTaskMergesSince)

	wantStatus(t, "edit plan.md down to its paragraph", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "delete", "block": "b"}},
	}, "alice"), http.StatusOK)
	requireRecordedSchemaVersion(t, database, "edit", plan, 3, paragraphsSince)

	rebuilt := decodeBody[uploadedArtifact](t, wantStatus(t, "upload rebuild.md", dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "rebuild.md", "content": schemaVersionParagraphs,
	}, "alice"), http.StatusCreated)).Artifact.ID
	broken.failNextLoad(rebuilt)
	rebuild := wantStatus(t, "rebuild rebuild.md from supplied markdown", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+rebuilt+"/rebuild", map[string]any{
		"markdown": schemaVersionSteps,
	}, "alice"), http.StatusOK)
	if !strings.Contains(rebuild.Body.String(), `"source_version":2`) {
		t.Fatalf("rebuild rebuild.md from supplied markdown: body=%s, want source_version 2, the version it wrote", rebuild.Body.String())
	}
	requireRecordedSchemaVersion(t, database, "rebuild", rebuilt, 2, planTaskStepsSince)

	writeBrowserDocument(t, documents, plan, schemaVersionSteps)
	named := wantStatus(t, "name the version of what the browser wrote", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan+"/versions", map[string]any{
		"summary": "The plan as the browser left it",
	}, "alice"), http.StatusCreated)
	if version := decodeBody[model.Version](t, named); version.Number != 4 {
		t.Fatalf("the named version is version %d of plan.md, want 4", version.Number)
	}
	requireRecordedSchemaVersion(t, database, "named version", plan, 4, planTaskStepsSince)

	writeBrowserDocument(t, documents, plan, schemaVersionMerges)
	awaitArtifactVersionOn(t, handler, plan, 5, documentClock)
	requireRecordedSchemaVersion(t, database, "settlement", plan, 5, planTaskMergesSince)

	file := wantStatus(t, "upload diagram.txt", multipartRequest(t, handler, artifacts, map[string]string{"name": "diagram.txt"},
		"diagram.txt", "text/plain", []byte("The diagram as drawn."), "alice"), http.StatusCreated)
	requireRecordedSchemaVersion(t, database, "file upload", decodeBody[uploadedArtifact](t, file).Artifact.ID, 1, 0)
}
