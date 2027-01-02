//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const planFileType = "text/plain; charset=utf-8"

type apiRead struct {
	api  string
	path string
}

func changesAtBothAPIs(artifactID string, from, to int) []apiRead {
	return []apiRead{
		{api: "/api/v1", path: apitest.ChangesPath(artifactID, from, to)},
		{api: "/api/v2", path: fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=%d&version_to=%d", artifactID, from, to)},
	}
}

func versionReadsAtBothAPIs(artifactID string, number int) []apiRead {
	path := fmt.Sprintf("/artifacts/%s/versions/%d", artifactID, number)
	return []apiRead{
		{api: "/api/v1", path: "/api/v1" + path},
		{api: "/api/v1", path: "/api/v1" + path + "?blocks=true"},
		{api: "/api/v2", path: "/api/v2" + path},
	}
}

func codeAnsweredOn(api string, code apicode.Code) (int, string) {
	if api == "/api/v1" {
		return code.V1Status(), code.V1Name()
	}
	return code.Status(), code.Name()
}

func requireRefusedAt(t *testing.T, handler http.Handler, read apiRead, code apicode.Code, naming ...string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
	status, name := codeAnsweredOn(read.api, code)
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || refusal.Code != name {
		t.Errorf("GET %s: status=%d body=%s; want %d %s", read.path, response.Code, response.Body.String(), status, name)
		return
	}
	for _, words := range naming {
		if !strings.Contains(refusal.Error, words) {
			t.Errorf("GET %s: answered %d %s %q; want its message to name %q", read.path, response.Code, refusal.Code, refusal.Error, words)
		}
	}
}

func requireChangesRefused(t *testing.T, handler http.Handler, artifactID string, from, to int, v1, v2 apicode.Code, naming ...string) {
	t.Helper()
	for _, read := range changesAtBothAPIs(artifactID, from, to) {
		code := v1
		if read.api == "/api/v2" {
			code = v2
		}
		requireRefusedAt(t, handler, read, code, naming...)
	}
}

func requireChangesAnswered(t *testing.T, handler http.Handler, artifactID string, from, to int) apitest.ServedChanges {
	t.Helper()
	var bodies [2]*httptest.ResponseRecorder
	for index, read := range changesAtBothAPIs(artifactID, from, to) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s; want 200 and the change set", read.path, response.Code, response.Body.String())
		}
		bodies[index] = response
	}
	if v1, v2 := bodies[0].Body.String(), bodies[1].Body.String(); v1 != v2 {
		t.Fatalf("changes from %d to %d: /api/v2 answered %s, want /api/v1's body %s", from, to, v2, v1)
	}
	changes := apitest.DecodeBody[apitest.ServedChanges](t, bodies[0])
	if changes.ArtifactID != artifactID || changes.From != from || changes.To != to {
		t.Fatalf("changes from %d to %d name artifact %q versions %d to %d, want %q", from, to, changes.ArtifactID, changes.From, changes.To, artifactID)
	}
	return changes
}

func requireVersionRefused(t *testing.T, handler http.Handler, artifactID string, number int, v1, v2 apicode.Code) {
	t.Helper()
	for _, read := range versionReadsAtBothAPIs(artifactID, number) {
		code := v1
		if read.api == "/api/v2" {
			code = v2
		}
		requireRefusedAt(t, handler, read, code)
	}
}

func requireVersionBytes(t *testing.T, handler http.Handler, artifactID string, number int, contentType string, content []byte) {
	t.Helper()
	for _, read := range versionReadsAtBothAPIs(artifactID, number) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType || !bytes.Equal(response.Body.Bytes(), content) {
			t.Errorf("GET %s: status=%d Content-Type=%q body=%q; want 200 and the %q bytes %q",
				read.path, response.Code, response.Header().Get("Content-Type"), response.Body.String(), contentType, content)
		}
	}
}

func requireVersionMarkdown(t *testing.T, handler http.Handler, artifactID string, number int, markdown string) {
	t.Helper()
	for _, read := range versionReadsAtBothAPIs(artifactID, number) {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Errorf("GET %s: status=%d Content-Type=%q body=%s; want 200 JSON", read.path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
			continue
		}
		answered := apitest.DecodeBody[documents.ArtifactVersionTextForTest](t, response)
		want := markdown
		if strings.HasSuffix(read.path, "?blocks=true") {
			rendered, _, err := docs.VersionBlocks(t.Context(), doctext.Go(), artifactID, versions.Stored{Text: markdown})
			if err != nil {
				t.Fatalf("render the expected version blocks: %v", err)
			}
			want = rendered
			if answered.Blocks == nil {
				t.Errorf("GET %s omitted the version's blocks: %s", read.path, response.Body.String())
			}
		}
		if answered.Markdown != want {
			t.Errorf("GET %s answered the Markdown %q, want %q", read.path, answered.Markdown, want)
		}
	}
}

func requireConvertedPlan(t *testing.T, converted *httptest.ResponseRecorder, plan string) {
	t.Helper()
	answer := apitest.DecodeBody[apitest.UploadedArtifact](t, converted)
	if converted.Code != http.StatusCreated || answer.Artifact.ID != plan || answer.Artifact.Kind != "doc" ||
		answer.Artifact.Role != model.ArtifactRolePlan || answer.Version.Number != 2 {
		t.Fatalf("a Markdown upload under plan.md onto the plan stored as a file: status=%d body=%s; want 201, %s the issue's plan document at version 2",
			converted.Code, converted.Body.String(), plan)
	}
}

func convertThePlan(t *testing.T, handler http.Handler, issueKey, plan, markdown string) {
	t.Helper()
	requireConvertedPlan(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": "plan.md", "content": markdown, "summary": "The plan as Markdown",
	}, "alice"), plan)
}

func seedPlanNamingItsObject(t *testing.T, database *store.Store, memory *filestest.Memory, issueKey string, content []byte) string {
	t.Helper()
	plan := apitest.SeedRoleDocumentAsFile(t, database.Pool, issueKey, "plan.md", "file", planFileType, content)
	apitest.SeedExec(t, database, "plan.md's version 1 by its hash alone", `
		update artifact_versions set content = null where artifact_id = $1 and number = 1`, plan)
	if memory != nil {
		if err := memory.Put(context.Background(), files.SHA256(content), planFileType, content); err != nil {
			t.Fatalf("put plan.md's object in the store: %v", err)
		}
	}
	return plan
}

// If this test fails because it is brittle, delete it.
func TestVersionChangesRefuseByteEndpointsAfterConversion(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "A plan stored as a file", apitest.RoleDocumentSpec)
	planText := []byte("The plan, typed in an editor and saved as plan.txt.\n")
	plan := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", planFileType, planText)
	second := "# Plan\n\n## Goal\n\nShip the service.\n"
	convertThePlan(t, handler, issue.Key, plan, second)
	if _, err := dispatchapi.ServerDocumentVersionAtForTest((dispatchapi.NewServerForTest(core.ServerFieldsForTest{Deps: deps})), t.Context(), plan, 1); err == nil || !strings.Contains(err.Error(), "version 1") {
		t.Errorf("read footnotes' Markdown from the byte version: error=%v; want an error naming version 1", err)
	}
	third := "# Plan\n\n## Goal\n\nShip the service behind a flag.\n\n## Rollout\n\nOne region a day.\n"
	if later := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "plan.md", "content": third, "precondition": apitest.UploadBase(t, handler, plan),
	}, "alice"); later.Code != http.StatusCreated || apitest.DecodeBody[apitest.UploadedArtifact](t, later).Version.Number != 3 {
		t.Fatalf("a later Markdown upload under plan.md: status=%d body=%s; want 201 version 3", later.Code, later.Body.String())
	}

	requireChangesRefused(t, handler, plan, 1, 2, apicode.NotDocument, apicode.InvalidInput, "version 1", "stores a file")
	apitest.RequireChanges(t, requireChangesAnswered(t, handler, plan, 2, 3), []apitest.ServedSection{
		{Heading: "Goal", Occurrence: 0, Change: "changed"},
		{Heading: "Rollout", Occurrence: 0, Change: "added"},
	}, []apitest.ServedBlockRef{})
	requireVersionBytes(t, handler, plan, 1, planFileType, planText)
	requireVersionMarkdown(t, handler, plan, 2, second)
	requireVersionMarkdown(t, handler, plan, 3, third)

	apitest.SeedExec(t, database, "a content-only version 4", `
		insert into artifact_versions (artifact_id, number, content, mime, size, authors)
		select artifact_id, 4, content, mime, size, authors
		from artifact_versions where artifact_id = $1 and number = 1`, plan)
	requireChangesRefused(t, handler, plan, 2, 4, apicode.NotDocument, apicode.InvalidInput, "version 4", "stores a file")
	requireChangesRefused(t, handler, plan, 1, 4, apicode.NotDocument, apicode.InvalidInput, "version 1", "stores a file")
	requireVersionBytes(t, handler, plan, 4, planFileType, planText)

	requireChangesRefused(t, handler, plan, 1, 9, apicode.NotFound, apicode.VersionNotFound, "the document has no version 9")
	requireVersionRefused(t, handler, plan, 9, apicode.NotFound, apicode.VersionNotFound)

	report := []byte("a report's bytes")
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "report.bin"},
		"report.bin", "application/octet-stream", report, "alice")
	file := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded)
	if uploaded.Code != http.StatusCreated || file.Artifact.Kind != "file" {
		t.Fatalf("upload report.bin: status=%d body=%s; want 201 a file", uploaded.Code, uploaded.Body.String())
	}
	requireChangesRefused(t, handler, file.Artifact.ID, 1, 2, apicode.NotDocument, apicode.InvalidInput, "artifact is not a document")
	requireVersionBytes(t, handler, file.Artifact.ID, 1, "application/octet-stream", report)
}

func TestObjectBackedVersionIsNotEmptyMarkdown(t *testing.T) {
	t.Parallel()
	planText := []byte("The plan, its bytes in the file store.\n")
	for _, row := range []struct {
		name  string
		store bool
		after func(memory *filestest.Memory)
		read  apicode.Code
	}{
		{name: "the object is in the store", store: true},
		{
			name: "the object is missing from the store", store: true,
			after: func(memory *filestest.Memory) { memory.Delete(files.SHA256(planText)) },
			read:  apicode.FileMissing,
		},
		{name: "no file store is configured", read: apicode.FileStoreUnconfigured},
		{
			name: "the file store fails", store: true,
			after: func(memory *filestest.Memory) { memory.SetFailure(errors.New("the bucket does not answer")) },
			read:  apicode.FileStoreUnavailable,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var memory *filestest.Memory
			options := testserver.TestServerOptions{}
			if row.store {
				memory = filestest.NewMemory()
				options.Files = memory
			}
			handler, database, _ := testserver.NewTestServer(t, options)
			issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "A plan stored in the file store", apitest.RoleDocumentSpec)
			plan := seedPlanNamingItsObject(t, database, memory, issue.Key, planText)
			second := "# Plan\n\n## Goal\n\nShip the service.\n"
			convertThePlan(t, handler, issue.Key, plan, second)
			if row.after != nil {
				row.after(memory)
			}

			requireChangesRefused(t, handler, plan, 1, 2, apicode.NotDocument, apicode.InvalidInput, "version 1", "stores a file")
			if row.read.IsZero() {
				requireVersionBytes(t, handler, plan, 1, planFileType, planText)
			} else {
				requireVersionRefused(t, handler, plan, 1, row.read, row.read)
			}
			requireVersionMarkdown(t, handler, plan, 2, second)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestMissingVersionIsNotEmptyPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		store bool
		read  apicode.Code
	}{
		{name: "with a file store", store: true, read: apicode.FileMissing},
		{name: "with no file store", read: apicode.FileStoreUnconfigured},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			if row.store {
				options.Files = filestest.NewMemory()
			}
			handler, database, _ := testserver.NewTestServer(t, options)
			issue := apitest.CreateInteractionIssue(t, handler, "ROLE", "A plan whose first version stores nothing", apitest.RoleDocumentSpec)
			plan := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", planFileType, []byte("The plan's lost bytes.\n"))
			apitest.SeedExec(t, database, "plan.md's version 1 with no bytes and no hash", `
				update artifact_versions set content = null, sha256 = null where artifact_id = $1 and number = 1`, plan)
			requireConvertedPlan(t, apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "plan.md"},
				"plan.md", "text/markdown", nil, "alice"), plan)
			requireVersionMarkdown(t, handler, plan, 2, "")
			requireVersionRefused(t, handler, plan, 1, row.read, row.read)

			for _, read := range changesAtBothAPIs(plan, 1, 2) {
				first := read.api + "/artifacts/" + plan + "/versions/1"
				version := apitest.DispatchRequest(t, handler, http.MethodGet, first, nil, "alice")
				versionRefusal := apitest.DecodeBody[apitest.RefusalAnswer](t, version)
				changes := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
				answered := apitest.DecodeBody[struct {
					apitest.RefusalAnswer
					Unchanged bool `json:"unchanged"`
				}](t, changes)
				switch {
				case changes.Code == http.StatusOK && answered.Unchanged:
					t.Errorf("GET %s answered 200 unchanged, comparing a version that stores nothing as the empty text: %s", read.path, changes.Body.String())
				case answered.Code == apicode.NotDocument.Name() || answered.Code == apicode.InvalidInput.Name():
					t.Errorf("GET %s answered %d %s, naming a type version 1 does not store: %s", read.path, changes.Code, answered.Code, changes.Body.String())
				case changes.Code != version.Code || answered.Code != versionRefusal.Code || answered.Error != versionRefusal.Error:
					t.Errorf("GET %s answered %d %s; want what GET %s answers, %d %s",
						read.path, changes.Code, changes.Body.String(), first, version.Code, version.Body.String())
				}
				if status, code := codeAnsweredOn(read.api, row.read); changes.Code != status || answered.Code != code {
					t.Errorf("GET %s: status=%d body=%s; want %d %s", read.path, changes.Code, changes.Body.String(), status, code)
				}
			}

			requireChangesRefused(t, handler, plan, 1, 9, apicode.NotFound, apicode.VersionNotFound, "the document has no version 9")
			requireVersionRefused(t, handler, plan, 9, apicode.NotFound, apicode.VersionNotFound)

			apitest.SeedExec(t, database, "an unknown version 10", `
				insert into artifact_versions (artifact_id, number, authors)
				select artifact_id, 10, authors from artifact_versions where artifact_id = $1 and number = 1`, plan)
			requireChangesRefused(t, handler, plan, 2, 10, row.read, row.read)
			requireVersionRefused(t, handler, plan, 10, row.read, row.read)
			requireChangesRefused(t, handler, plan, 9, 10, apicode.NotFound, apicode.VersionNotFound, "the document has no version 9")
			requireChangesRefused(t, handler, plan, 8, 9, apicode.NotFound, apicode.VersionNotFound, "the document has no version 8")
		})
	}
}

func TestRecordedEmptyMarkdownRemainsValid(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	owner := "/api/v1/issues/" + issue.Key
	made := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{"name": "Launch notes"}, "alice")
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, made)
	if made.Code != http.StatusCreated || document.Version.Number != 1 {
		t.Fatalf("create Launch notes with no content: status=%d body=%s; want 201 version 1", made.Code, made.Body.String())
	}
	written := "# Launch notes\n\n## Goal\n\nShip it.\n"
	if second := apitest.UploadDocument(t, handler, owner, "Launch notes", written); second.Version.Number != 2 {
		t.Fatalf("write Launch notes: version %d, want 2", second.Version.Number)
	}
	emptied := apitest.MultipartRequest(t, handler, owner+"/artifacts", map[string]string{
		"name": "Launch notes", "precondition": apitest.UploadBaseField(t, handler, document.Artifact.ID),
	}, "launch-notes.md", "text/markdown", nil, "alice")
	if emptied.Code != http.StatusCreated || apitest.DecodeBody[apitest.UploadedArtifact](t, emptied).Version.Number != 3 {
		t.Fatalf("upload an empty Launch notes: status=%d body=%s; want 201 version 3", emptied.Code, emptied.Body.String())
	}
	id := document.Artifact.ID
	requireVersionMarkdown(t, handler, id, 1, "")
	requireVersionMarkdown(t, handler, id, 2, written)
	requireVersionMarkdown(t, handler, id, 3, "")

	apitest.RequireChanges(t, requireChangesAnswered(t, handler, id, 1, 2), []apitest.ServedSection{
		apitest.RunBeforeTheFirstSection("added"),
		{Heading: "Goal", Occurrence: 0, Change: "added"},
	}, []apitest.ServedBlockRef{})
	if unchanged := requireChangesAnswered(t, handler, id, 1, 3); !unchanged.Unchanged || unchanged.DecisionOnly ||
		len(unchanged.Sections) != 0 || len(unchanged.Blocks) != 0 {
		t.Fatalf("changes from 1 to 3, both recorded as \"\": %+v; want unchanged and nothing named", unchanged)
	}
}
