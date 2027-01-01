//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func summaryRead(t *testing.T, handler http.Handler, path string) map[string]*httptest.ResponseRecorder {
	t.Helper()
	return map[string]*httptest.ResponseRecorder{
		"cookie": apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
		"bearer": apitest.AgentRequest(t, handler, http.MethodGet, path, nil, "agent-token"),
	}
}

func TestIssueSummaryCarriesTheIssueAndEveryDocumentsLatestVersion(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Summarised", "A spec")
	apitest.UploadImage(t, handler, issue.Key, "diagram.png", "first pixels")
	image := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "second pixels")
	if image.Version.Number != 2 || image.Artifact.Kind != "image" {
		t.Fatalf("second upload of the picture = %#v version %d, want its version 2", image.Artifact, image.Version.Number)
	}
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n")
	apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nTwo.\n")
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThree.\n")
	if notes.Version.Number != 3 {
		t.Fatalf("third upload of the document = version %d, want 3", notes.Version.Number)
	}

	full := apitest.DispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
	if full.Code != http.StatusOK {
		t.Fatalf("full read: status=%d body=%s", full.Code, full.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Artifacts []model.Artifact `json:"artifacts"`
	}](t, full)
	if len(read.Artifacts) != 3 {
		t.Fatalf("full read lists %d artifacts, want the spec, the picture and the notes", len(read.Artifacts))
	}
	want := make([]issues.IssueSummaryDocumentForTest, len(read.Artifacts))
	for index, artifact := range read.Artifacts {
		latest := artifact.Versions[len(artifact.Versions)-1].Number
		want[index] = issues.IssueSummaryDocumentForTest{ID: artifact.ID, Slug: artifact.Slug, Name: artifact.Name, Kind: artifact.Kind, LatestVersion: &latest, Primary: artifact.Primary}
	}

	for caller, response := range summaryRead(t, handler, owner+"/summary") {
		if response.Code != http.StatusOK {
			t.Fatalf("%s summary: status=%d body=%s", caller, response.Code, response.Body.String())
		}
		summary := apitest.DecodeBody[issues.IssueSummaryForTest](t, response)
		if summary.Key != issue.Key || summary.Project != "TEST" || summary.Title != "Summarised" || summary.Status != model.IssueStatusTriage {
			t.Fatalf("%s summary = %#v, want the issue's key, project, title and status", caller, summary)
		}
		if len(summary.Documents) != len(want) {
			t.Fatalf("%s summary documents = %#v, want %#v", caller, summary.Documents, want)
		}
		for index, document := range summary.Documents {
			expected := want[index]
			if document.ID != expected.ID || document.Slug != expected.Slug || document.Name != expected.Name || document.Kind != expected.Kind ||
				document.Primary != expected.Primary || document.LatestVersion == nil || *document.LatestVersion != *expected.LatestVersion {
				t.Fatalf("%s summary document %d = %#v (latest %v), want %#v (latest %d)", caller, index, document, document.LatestVersion, expected, *expected.LatestVersion)
			}
		}
		byID := map[string]int{}
		var primary []string
		for _, document := range summary.Documents {
			byID[document.ID] = *document.LatestVersion
			if document.Primary {
				primary = append(primary, document.Slug)
			}
		}
		if byID[image.Artifact.ID] != 2 || byID[notes.Artifact.ID] != 3 {
			t.Fatalf("%s summary latest versions = %#v, want the picture at 2 and the notes at 3", caller, byID)
		}
		if len(primary) != 1 || primary[0] == notes.Artifact.Slug || primary[0] == image.Artifact.Slug {
			t.Fatalf("%s summary marks %v primary, want the spec alone", caller, primary)
		}
		for _, absent := range []string{`"versions"`, `"approval"`, `"children"`, `"open_asks"`, `"route_status"`} {
			if strings.Contains(response.Body.String(), absent) {
				t.Fatalf("%s summary carries %s: %s", caller, absent, response.Body.String())
			}
		}
	}

	for caller, response := range summaryRead(t, handler, "/api/v1/issues/TEST-999/summary") {
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"NOT_FOUND"`) {
			t.Fatalf("%s summary of a missing issue: status=%d body=%s, want 404 NOT_FOUND", caller, response.Code, response.Body.String())
		}
	}
}

func TestProjectDocumentSummaryResolvesAsTheDocumentReadDoes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	owner := "/api/v1/projects/CORE"
	apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nFirst.\n")
	plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nSecond.\n")
	if plan.Version.Number != 2 {
		t.Fatalf("second upload of the plan = version %d, want 2", plan.Version.Number)
	}
	want := documents.DocumentSummaryForTest{ID: plan.Artifact.ID, Project: "CORE", Slug: plan.Artifact.Slug, Name: "plan.md", Kind: "doc"}

	for _, reference := range []string{plan.Artifact.Slug, "plan.md"} {
		path := owner + "/artifacts/" + reference
		full := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if full.Code != http.StatusOK || apitest.DecodeBody[model.Artifact](t, full).ID != plan.Artifact.ID {
			t.Fatalf("full read of %q: status=%d body=%s, want the plan", reference, full.Code, full.Body.String())
		}
		for caller, response := range summaryRead(t, handler, path+"/summary") {
			if response.Code != http.StatusOK {
				t.Fatalf("%s summary of %q: status=%d body=%s", caller, reference, response.Code, response.Body.String())
			}
			summary := apitest.DecodeBody[documents.DocumentSummaryForTest](t, response)
			latest := summary.LatestVersion
			summary.LatestVersion = nil
			if summary != want || latest == nil || *latest != 2 {
				t.Fatalf("%s summary of %q = %#v (latest %v), want %#v at version 2", caller, reference, summary, latest, want)
			}
		}
	}

	for caller, response := range summaryRead(t, handler, owner+"/artifacts/missing/summary") {
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
			t.Fatalf("%s summary of a missing document: status=%d body=%s, want the document read's 404", caller, response.Code, response.Body.String())
		}
		full := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/artifacts/missing", nil, "alice")
		if full.Code != response.Code || full.Body.String() != response.Body.String() {
			t.Fatalf("%s summary of a missing document answers %d %s, the full read %d %s; want the same refusal", caller, response.Code, response.Body.String(), full.Code, full.Body.String())
		}
	}
}
