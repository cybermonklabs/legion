//go:build testhooks

package documents_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	longDocumentVersions = 2000
	commentOnCharter     = "/api/v2/artifacts/{charter}/comments"
)

type versionRowsDocuments struct {
	issue, charter string
	notes          model.Artifact
}

type uploadedNotes string

func newVersionRowsDocuments(t *testing.T, handler http.Handler, database *store.Store, project string, versions int) versionRowsDocuments {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, project)
	text := func(title string) string {
		if versions > 1 {
			return "# " + title + "\n\nThe text.\n"
		}
		return "# " + title + "\n\nThe text.\n\nThe newest paragraph.\n"
	}
	issue := apitest.CreateSpecIssue(t, handler, project, text("Spec"))
	document := versionRowsDocuments{
		issue: issue.Key, notes: testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", text("Notes")),
		charter: testserver.CreateProjectDocument(t, handler, project, "charter.md", text("Charter")).ID,
	}
	testserver.AwaitSettledDocuments(t, database)
	for _, id := range []string{issue.PrimaryArtifactID, document.notes.ID, document.charter} {
		if versions > 1 {
			apitest.SeedExec(t, database, "a long history", `
				insert into artifact_versions (artifact_id, number, markdown, authors, named, summary, created_at, doc_update_version)
				select v.artifact_id, n, v.markdown, v.authors, v.named, v.summary, v.created_at, v.doc_update_version
				from artifact_versions v, generate_series(2, $2::int) n where v.artifact_id = $1 and v.number = 1`, id, versions-1)
			if edited := apitest.EditDocument(t, handler, id, apitest.InsertAtEnd("The newest paragraph.")); edited.Code != http.StatusOK {
				t.Fatalf("write version %d: status=%d body=%s", versions, edited.Code, edited.Body.String())
			}
			testserver.AwaitSettledDocuments(t, database)
		}
		if count := versionCount(t, database, id); count != versions {
			t.Fatalf("document %s holds %d versions, want %d", id, count, versions)
		}
	}
	return document
}

func versionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return count
}

func (d versionRowsDocuments) send(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	target = strings.NewReplacer("{id}", d.notes.ID, "{charter}", d.charter, "{key}", d.issue, "{slug}", d.notes.Slug).Replace(target)
	return apitest.DispatchRequest(t, handler, method, target, body, "alice")
}

func versionRowsOf(t *testing.T, statements []apitest.ReportedStatement) map[string]float64 {
	t.Helper()
	rows := map[string]float64{}
	for _, statement := range statements {
		for _, node := range explaintest.Nodes(t, statement.Plan) {
			if node.Relation == "artifact_versions" {
				rows[strings.Join(strings.Fields(statement.Text), " ")] += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
			}
		}
	}
	return rows
}

func takeRecordingRows(rows map[string]float64) (recording float64) {
	for statement, count := range rows {
		if strings.Contains(statement, "insert into event_recipients (") {
			recording += count
			delete(rows, statement)
		}
	}
	return recording
}

func sumOf(rows map[string]float64) (sum float64) {
	for _, count := range rows {
		sum += count
	}
	return sum
}

// TestARequestForOneDocumentReadsNoMoreVersionsOfALongHistory counts the rows of artifact_versions
// that Postgres reads for a request, up to the end of the work that the request leaves behind, for
// a document of 1 version and for one of 2,000. A comment on a document reaches the authors of each
// version, so the statement that records its recipients reads each version once, and no other does.
func TestARequestForOneDocumentReadsNoMoreVersionsOfALongHistory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plans := &apitest.ReportedPlans{}
	envoyURL, _ := testserver.NewFakeListener(t, nil, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: envoyURL, Store: apitest.ExplainedSessions(t, database, plans.Notice), SearchTestOptions: apitest.SearchTestOptions{SearchItemsWorkerRuns: true},
	})
	short, long := newVersionRowsDocuments(t, handler, database, "SHORT", 1), newVersionRowsDocuments(t, handler, database, "LONG", longDocumentVersions)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum analyze artifact_versions`); err != nil {
		t.Fatalf("vacuum artifact_versions: %v", err)
	}
	read := func(document versionRowsDocuments, status int, method, target string, body any) (map[string]float64, *httptest.ResponseRecorder) {
		t.Helper()
		if text, uploads := body.(uploadedNotes); uploads {
			body = map[string]any{"name": "notes.md", "content": string(text), "precondition": apitest.UploadBase(t, handler, document.notes.ID)}
		}
		plans.TakeStatements(t)
		response := document.send(t, handler, method, target, body)
		if response.Code != status {
			t.Errorf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), status)
		}
		if method != http.MethodGet {
			testserver.AwaitSettledDocuments(t, database)
		}
		return versionRowsOf(t, plans.TakeStatements(t)), response
	}

	for _, request := range []struct {
		method, target string
		status         int
		body           any
	}{
		{http.MethodPost, "/api/v1/artifacts/{id}/edits", http.StatusOK, apitest.InsertAtEnd("Added at v1.")},
		{http.MethodPost, "/api/v2/artifacts/{id}/edits", http.StatusOK, apitest.InsertAtEnd("Added at v2.")},
		{http.MethodPost, "/api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusOK, apitest.InsertAtEnd("Added by the slug.")},
		{http.MethodPost, "/api/v1/artifacts/{id}/versions", http.StatusCreated, map[string]string{"summary": "Named at v1"}},
		{http.MethodPost, "/api/v2/artifacts/{id}/versions", http.StatusCreated, map[string]string{"summary": "Named at v2"}},
		{http.MethodPost, "/api/v2/issues/{key}/artifacts", http.StatusCreated, uploadedNotes("# Notes\n\nUploaded at v2.\n")},
		{http.MethodPost, commentOnCharter, http.StatusCreated, map[string]string{"body": "A comment on the charter."}},
		{http.MethodPost, "/api/v2/artifacts/{charter}/asks", http.StatusCreated, map[string]string{"question": "Which way does the charter go?"}},
		{http.MethodPost, "/api/v2/artifacts/{id}/approval-requests", http.StatusCreated, map[string]string{"summary": "Approve the notes."}},
		{http.MethodPost, "/api/v1/artifacts/{id}/reviews", http.StatusCreated, map[string]string{"state": "approved"}},
		{http.MethodGet, "/api/v1/artifacts/{id}/text?blocks=true", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/blocks", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/changes?from=1&to=2", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/versions/1", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/spec-form?version=1", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/reviews", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{id}/references", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{charter}/subscribers", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{charter}/comments", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{charter}/asks", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/artifacts/{charter}/events", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}/text", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}/blocks", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}/artifacts/{slug}/versions/1", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}/decisions", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}?versions=latest", http.StatusOK, nil},
		{http.MethodGet, "/api/v1/issues/{key}/artifacts?versions=latest", http.StatusOK, nil},
		{http.MethodGet, "/api/v2/issues/{key}", http.StatusOK, nil},
		{http.MethodGet, "/api/v2/artifacts/{id}?include=text,blocks", http.StatusOK, nil},
	} {
		ofShort, _ := read(short, request.status, request.method, request.target, request.body)
		ofLong, _ := read(long, request.status, request.method, request.target, request.body)
		if request.method == http.MethodPost && request.target == commentOnCharter {
			takeRecordingRows(ofShort)
			if recording := takeRecordingRows(ofLong); recording != longDocumentVersions {
				t.Errorf("%s %s: the recording of the recipients reads %g rows of artifact_versions for a document of %d versions, want each version once",
					request.method, request.target, recording, longDocumentVersions)
			}
		}
		t.Logf("%s %s: %d statements read %g rows of the short history, %d read %g of the long one",
			request.method, request.target, len(ofShort), sumOf(ofShort), len(ofLong), sumOf(ofLong))
		if sumOf(ofLong) <= sumOf(ofShort) {
			continue
		}
		t.Errorf("%s %s reads %g rows of artifact_versions for a document of %d versions, and %g for one that began with 1",
			request.method, request.target, sumOf(ofLong), longDocumentVersions, sumOf(ofShort))
		for _, statement := range slices.Sorted(maps.Keys(ofLong)) {
			if ofLong[statement] > ofShort[statement] {
				t.Errorf("  %g rows, not %g: %.400s", ofLong[statement], ofShort[statement], statement)
			}
		}
	}

	if whole, _ := read(long, http.StatusOK, http.MethodGet, "/api/v1/artifacts/{id}", nil); sumOf(whole) < longDocumentVersions {
		t.Errorf("the read whose answer lists every version read %g rows of artifact_versions, so the counts above miss rows", sumOf(whole))
	}
	stood := versionCount(t, database, long.notes.ID)
	_, uploaded := read(long, http.StatusCreated, http.MethodPost, "/api/v1/issues/{key}/artifacts", uploadedNotes("# Notes\n\nUploaded at v1.\n"))
	if listed := len(apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.Versions); listed != stood {
		t.Errorf("an upload at v1 lists %d versions, want the %d that stood before it", listed, stood)
	}
}
