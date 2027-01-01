//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	paragraphsSince     = 1
	planTaskStepsSince  = 5
	planTaskMergesSince = 11
)

const (
	schemaVersionParagraphs = "The first paragraph.\n\nThe second paragraph.\n"
	schemaVersionSteps      = "Intro paragraph.\n\n:::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n"
	schemaVersionMerges     = "Intro paragraph.\n\n:::plan_task{#b merges=\"true\" steps=\"implementer reviewer\"}\nDo the change.\n:::\n"
)

func requireRecordedSchemaVersion(t *testing.T, database *store.Store, row, artifactID string, number, want int) {
	t.Helper()
	var markdown *string
	var recorded *int
	if err := database.Pool.QueryRow(t.Context(), `
		select v.markdown, f.schema_version
		  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid and v.number = $2`,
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

func recordedText(recorded *int) string {
	if recorded == nil {
		return "null"
	}
	return fmt.Sprint(*recorded)
}

func TestAStoredVersionRecordsTheSchemaVersionThatReadsIt(t *testing.T) {
	t.Parallel()
	for _, since := range []int{paragraphsSince, planTaskStepsSince, planTaskMergesSince} {
		if since >= pmdoc.SchemaVersion() {
			t.Fatalf("a row records schema version %d, which is not below this build's manifest (%d): a writer that recorded the manifest's version would pass it",
				since, pmdoc.SchemaVersion())
		}
	}
	documentClock := clocktest.New(time.Now())
	var broken *apitest.InvalidLoadOnceStore
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentClock:  documentClock,
		DocumentSocket: true,
		Persistence: func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		},
	})
	apitest.AddVersionFormTable(t, database)
	documents := deps.Docs.(*docs.Service)

	issue := apitest.CreateInteractionIssue(t, handler, "SCHV", "Record the schema version of each version", schemaVersionParagraphs)
	requireRecordedSchemaVersion(t, database, "issue creation", issue.PrimaryArtifactID, 1, paragraphsSince)

	artifacts := "/api/v2/issues/" + issue.Key + "/artifacts"
	plan := apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.WantStatus(t, "upload plan.md", apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "plan.md", "content": schemaVersionSteps,
	}, "alice"), http.StatusCreated)).Artifact.ID
	requireRecordedSchemaVersion(t, database, "upload", plan, 1, planTaskStepsSince)

	apitest.WantStatus(t, "replace plan.md", apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "plan.md", "content": schemaVersionMerges, "precondition": apitest.UploadBase(t, handler, plan),
	}, "alice"), http.StatusCreated)
	requireRecordedSchemaVersion(t, database, "replacement", plan, 2, planTaskMergesSince)

	apitest.WantStatus(t, "edit plan.md down to its paragraph", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+plan+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete", "block": "b"}},
		"precondition": apitest.UploadBase(t, handler, plan),
	}, "alice"), http.StatusOK)
	requireRecordedSchemaVersion(t, database, "edit", plan, 3, paragraphsSince)

	rebuilt := apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.WantStatus(t, "upload rebuild.md", apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "rebuild.md", "content": schemaVersionParagraphs,
	}, "alice"), http.StatusCreated)).Artifact.ID
	broken.FailNextLoad(rebuilt)
	rebuild := apitest.WantStatus(t, "rebuild rebuild.md from supplied markdown", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+rebuilt+"/rebuilds", map[string]any{
		"markdown": schemaVersionSteps,
	}, "alice"), http.StatusOK)
	if !strings.Contains(rebuild.Body.String(), `"source_version":2`) {
		t.Fatalf("rebuild rebuild.md from supplied markdown: body=%s, want source_version 2, the version it wrote", rebuild.Body.String())
	}
	requireRecordedSchemaVersion(t, database, "rebuild", rebuilt, 2, planTaskStepsSince)

	apitest.WriteBrowserDocument(t, documents, plan, schemaVersionSteps)
	named := apitest.WantStatus(t, "name the version of what the browser wrote", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+plan+"/versions", map[string]any{
		"summary": "The plan as the browser left it",
	}, "alice"), http.StatusCreated)
	if version := apitest.DecodeBody[model.Version](t, named); version.Number != 4 {
		t.Fatalf("the named version is version %d of plan.md, want 4", version.Number)
	}
	requireRecordedSchemaVersion(t, database, "named version", plan, 4, planTaskStepsSince)

	apitest.WriteBrowserDocument(t, documents, plan, schemaVersionMerges)
	apitest.AwaitArtifactVersionOn(t, handler, plan, 5, documentClock)
	requireRecordedSchemaVersion(t, database, "settlement", plan, 5, planTaskMergesSince)

	file := apitest.WantStatus(t, "upload diagram.txt", apitest.MultipartRequest(t, handler, artifacts, map[string]string{"name": "diagram.txt"},
		"diagram.txt", "text/plain", []byte("The diagram as drawn."), "alice"), http.StatusCreated)
	requireRecordedSchemaVersion(t, database, "file upload", apitest.DecodeBody[apitest.UploadedArtifact](t, file).Artifact.ID, 1, 0)
}
