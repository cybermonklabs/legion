//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestArtifactListsGiveANearCapDocumentsStoredSizeWithoutRenderingIt(t *testing.T) {
	t.Parallel()
	var broken *apitest.InvalidLoadOnceStore
	watch := &apitest.RenderWatch{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
		service := docs.New(docs.Deps{Store: database, Persistence: broken, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		watch.API = service
		return watch
	})
	const spec = "Spec.\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Document sizes", spec)
	nearCap := strings.Repeat("word ", (pmdoc.MaxDocumentBytes-100)/5)
	nearCap = nearCap[:len(nearCap)-1] + "\n"
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "near-cap.md", "content": nearCap,
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the near-cap document: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	var stored bool
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown = $2 from artifact_versions where artifact_id = $1 and number = 1
	`, document.ID, nearCap).Scan(&stored); err != nil || !stored {
		t.Fatalf("the stored version is not the uploaded markdown (equal=%v, %v)", stored, err)
	}

	if err := watch.Quiesce(context.Background()); err != nil {
		t.Fatalf("close the live documents: %v", err)
	}
	broken.FailNextLoad(document.ID)
	watch.Watch(true)

	find := func(read string, artifacts []model.Artifact, id string) model.Artifact {
		t.Helper()
		for _, artifact := range artifacts {
			if artifact.ID == id {
				return artifact
			}
		}
		t.Fatalf("%s does not list artifact %s", read, id)
		return model.Artifact{}
	}
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%.300s", path, response.Code, response.Body.String())
		}
		return response
	}
	only := func(read string, artifact model.Artifact) model.Version {
		t.Helper()
		if len(artifact.Versions) != 1 {
			t.Fatalf("%s: %s has %d versions, want 1", read, artifact.Name, len(artifact.Versions))
		}
		return artifact.Versions[0]
	}

	requireRowSize := func(read string, row core.ArtifactV2ForTest, want int) {
		t.Helper()
		if row.VersionCount != 1 || row.LatestVersionSize == nil || *row.LatestVersionSize != want {
			t.Fatalf("GET %s: version_count=%d latest_version_size=%s, want 1 version of %d bytes", read, row.VersionCount, apitest.AsJSON(t, row.LatestVersionSize), want)
		}
	}
	for list, sizes := range map[string]map[string]int{
		"/api/v2/issues/" + issue.Key + "/artifacts": {document.ID: len(nearCap), issue.PrimaryArtifactID: len(spec)},
		"/api/v2/projects/TEST/artifacts":            {document.ID: len(nearCap)},
	} {
		rows := map[string]core.ArtifactV2ForTest{}
		for _, row := range apitest.EveryRow[core.ArtifactV2ForTest](t, handler, list, "alice") {
			rows[row.ID] = row
		}
		for id, size := range sizes {
			requireRowSize(list+" "+id, rows[id], size)
		}
	}

	issueRead := "/api/v1/issues/" + issue.Key
	detail := apitest.DecodeBody[struct {
		Artifacts []model.Artifact `json:"artifacts"`
	}](t, read(issueRead))
	apitest.RequireSize(t, issueRead, only(issueRead, find(issueRead, detail.Artifacts, document.ID)), len(nearCap))

	byID := "/api/v2/artifacts/" + document.ID
	requireRowSize(byID, apitest.DecodeBody[core.ArtifactV2ForTest](t, read(byID)), len(nearCap))
	bySlug := "/api/v2/artifacts/" + apitest.IssueDocumentID(t, handler, issue.Key, document.Slug)
	requireRowSize(bySlug, apitest.DecodeBody[core.ArtifactV2ForTest](t, read(bySlug)), len(nearCap))

	for _, path := range []string{
		"/api/v2/artifacts/" + document.ID + "/versions/1",
		bySlug + "/versions/1",
	} {
		apitest.RequireSize(t, path, apitest.DecodeBody[model.Version](t, read(path)), len(nearCap))
	}

	watch.Watch(false)
	if len(watch.Renders) != 0 {
		t.Fatalf("reading the documents' sizes rendered them: %v", watch.Renders)
	}
	unloadable := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document.ID+"?include=text", nil, "alice")
	if unloadable.Code != http.StatusConflict || !strings.Contains(unloadable.Body.String(), `"code":"DOCUMENT_UNLOADABLE"`) {
		t.Fatalf("the first read that loads the document: status=%d body=%.300s, want the load failure armed before the size reads, 409 DOCUMENT_UNLOADABLE", unloadable.Code, unloadable.Body.String())
	}
}

func TestEveryVersionAWriteOrAReferenceReadAnswersCarriesItsStoredSize(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const cited = "Spec.\n"
	target := apitest.CreateInteractionIssue(t, handler, "TEST", "Transport decision", cited)
	citing := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Rollout plan", "spec": "See dispatch://" + target.Key + "/artifact/spec.\n",
	}, "alice")
	if citing.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", citing.Code, citing.Body.String())
	}
	source := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, citing)

	const notes = "# Notes\n"
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+target.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": notes,
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, uploaded)
	apitest.RequireSize(t, "the upload's answer", upload.Version, len(notes))

	named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+upload.Artifact.ID+"/versions", map[string]string{
		"summary": "Named",
	}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
	}
	apitest.RequireSize(t, "the named version's answer", apitest.DecodeBody[model.Version](t, named), len(notes))

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+upload.Artifact.ID+"/edits", map[string]any{
		"actor":   apitest.SessionActor(),
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "More.\n"}},
		"summary": "Grew",
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	editVersion := apitest.DecodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if editVersion == nil {
		t.Fatal("the edit with a summary answered no version")
	}
	grown := testserver.DocumentMarkdown(t, handler, upload.Artifact.ID)
	apitest.RequireSize(t, "the edit's answer", *editVersion, len(grown))

	events := apitest.DecodeBody[[]struct {
		Type    string `json:"type"`
		Payload struct {
			ArtifactID string        `json:"artifact_id"`
			Version    model.Version `json:"version"`
		} `json:"payload"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key+"/events", nil, "alice"))
	carried := false
	for _, event := range events {
		if event.Type == "artifact.version" && event.Payload.ArtifactID == upload.Artifact.ID && event.Payload.Version.Number == editVersion.Number {
			apitest.RequireSize(t, "the edit's artifact.version event", event.Payload.Version, len(grown))
			carried = true
		}
	}
	if !carried {
		t.Fatalf("no artifact.version event for version %d of %s", editVersion.Number, upload.Artifact.ID)
	}

	closure := apitest.DecodeBody[model.IssueReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+source.Key+"/references", nil, "alice"))
	if len(closure.Members) != 1 || len(closure.Members[0].Artifact.Versions) != 1 {
		t.Fatalf("the citing issue's reference closure = %+v, want the cited spec with its one version", closure)
	}
	apitest.RequireSize(t, "the reference closure", closure.Members[0].Artifact.Versions[0], len(cited))

	outgoing := apitest.EveryRow[struct {
		Artifact *core.ArtifactV2ForTest `json:"artifact"`
	}](t, handler, "/api/v2/artifacts/"+source.PrimaryArtifactID+"/references?direction=out", "alice")
	if len(outgoing) != 1 || outgoing[0].Artifact == nil || outgoing[0].Artifact.VersionCount != 1 ||
		outgoing[0].Artifact.LatestVersionSize == nil || *outgoing[0].Artifact.LatestVersionSize != len(cited) {
		t.Fatalf("the citing spec's outgoing references = %s, want the cited spec with its one version of %d bytes", apitest.AsJSON(t, outgoing), len(cited))
	}
}
