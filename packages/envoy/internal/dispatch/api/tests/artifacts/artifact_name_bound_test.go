//go:build testhooks

package artifacts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type nameBoundTarget struct {
	name, base, owner string
	upload            func(t *testing.T, handler http.Handler, base, name string, standing *string) *httptest.ResponseRecorder
}

func nameBoundTargets(issueKey, session string) []nameBoundTarget {
	document := func(t *testing.T, handler http.Handler, base, name string, _ *string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, base, map[string]any{
			"name": name, "content": "# Notes\n", "precondition": apitest.UploadBaseNamed(t, handler, base, name),
		}, "alice")
	}
	form := func(t *testing.T, name string, standing *string) map[string]string {
		fields := map[string]string{"name": name}
		if standing != nil {
			fields["precondition"] = apitest.EncodeUploadBase(t, map[string]string{"document": *standing})
		}
		return fields
	}
	file := func(t *testing.T, handler http.Handler, base, name string, standing *string) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, handler, base, form(t, name, standing), "notes.bin", "application/octet-stream", []byte("bytes"), "alice")
	}
	picture := func(t *testing.T, handler http.Handler, base, name string, standing *string) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, handler, base, form(t, name, standing), "photo.png", "image/png", apitest.PngBytes("photo"), "alice")
	}
	return []nameBoundTarget{
		{"an issue's document, JSON", "/api/v2/artifacts?issue=" + issueKey, issueKey, document},
		{"an issue's file, multipart", "/api/v2/artifacts?issue=" + issueKey, issueKey, file},
		{"a project's document, JSON", "/api/v2/artifacts?project=CORE", "CORE", document},
		{"a project's file, multipart", "/api/v2/artifacts?project=CORE", "CORE", file},
		{"an agent's conversation's picture, multipart", "/api/v2/artifacts?agent=" + session, "agent/" + session, picture},
	}
}

func TestANewArtifactNamePastTheBoundIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Long artifact names", "Context paragraph.\n")
	const session = "session-0123456789abcdef"
	refused := func(t *testing.T, what string, response *httptest.ResponseRecorder, limit int) {
		t.Helper()
		bound := fmt.Sprintf("past the %d bytes", limit)
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "INVALID_ARTIFACT" || !strings.Contains(response.Body.String(), bound) {
			t.Fatalf("%s: status=%d body=%.400s, want 400 INVALID_ARTIFACT %q", what, response.Code, response.Body.String(), bound)
		}
	}
	stored := func(t *testing.T) map[string]string {
		t.Helper()
		all := apitest.DatabaseFingerprint(t, database)
		return map[string]string{"artifacts": all["artifacts"], "artifact_versions": all["artifact_versions"], "events": all["events"], "refs": all["refs"]}
	}

	for _, target := range nameBoundTargets(issue.Key, session) {
		t.Run(target.name, func(t *testing.T) {
			atBound := apitest.RandomBlockID(t, documentkit.MaxNewArtifactKeyBytesForTest-len(target.owner+"/"))
			before := stored(t)
			refused(t, "a name of 3000 characters", target.upload(t, handler, target.base, apitest.RandomBlockID(t, 3000), nil), core.MaxNewArtifactNameBytesForTest)
			refused(t, "a name one byte past the bound", target.upload(t, handler, target.base, apitest.RandomBlockID(t, core.MaxNewArtifactNameBytesForTest+1), nil), core.MaxNewArtifactNameBytesForTest)
			refused(t, "a name at its bound, whose key is past the key's", target.upload(t, handler, target.base, apitest.RandomBlockID(t, core.MaxNewArtifactNameBytesForTest), nil), documentkit.MaxNewArtifactKeyBytesForTest)
			refused(t, "a name whose key is one byte past the bound", target.upload(t, handler, target.base, atBound+"a", nil), documentkit.MaxNewArtifactKeyBytesForTest)
			apitest.AssertUnchanged(t, "a refused name", before, stored(t))

			created := target.upload(t, handler, target.base, atBound, nil)
			if created.Code != http.StatusCreated {
				t.Fatalf("a name whose key is the bound: status=%d body=%.400s, want 201", created.Code, created.Body.String())
			}
			made := apitest.DecodeBody[apitest.UploadedArtifact](t, created)
			artifact := made.Artifact
			if len(artifact.RefKey) != documentkit.MaxNewArtifactKeyBytesForTest {
				t.Fatalf("the reference key is %d bytes, want the bound %d", len(artifact.RefKey), documentkit.MaxNewArtifactKeyBytesForTest)
			}
			if listed := apitest.ReadDecoded[core.PageForTest[model.Artifact]](t, handler, target.base+"&slug="+artifact.Slug).Items; len(listed) != 1 || listed[0].ID != artifact.ID {
				t.Fatalf("the artifacts at the slug of the artifact at the bound = %.400v, want %s alone", listed, artifact.ID)
			}
			again := target.upload(t, handler, target.base, atBound, made.Version.Token)
			if again.Code != http.StatusCreated {
				t.Fatalf("upload the name at the bound again: status=%d body=%.400s", again.Code, again.Body.String())
			}
			if second := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
				Version  model.Version  `json:"version"`
			}](t, again); second.Artifact.ID != artifact.ID || second.Version.Number != 2 {
				t.Fatalf("the second upload stored artifact %s version %d, want %s version 2", second.Artifact.ID, second.Version.Number, artifact.ID)
			}

			before = stored(t)
			refused(t, "a name whose slug, suffixed, puts the key past the bound", target.upload(t, handler, target.base, atBound+"!", nil), documentkit.MaxNewArtifactKeyBytesForTest)
			apitest.AssertUnchanged(t, "a refused suffixed slug", before, stored(t))
		})
	}
}

func TestAnArtifactStoredPastTheNameBoundTakesVersionsAndEdits(t *testing.T) {
	t.Parallel()
	_, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Stored long name", "Context paragraph.\n")
	ctx := context.Background()
	long := strings.Repeat("a", 5000)
	name := long + ".md"
	var id string
	var keyBytes int
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'CORE', $2, $3, 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, length(ref_key)
	`, issue.Key, long+"-md", name).Scan(&id, &keyBytes); err != nil {
		t.Fatalf("store an artifact past the bound: %v", err)
	}
	if keyBytes <= core.MaxNewArtifactNameBytesForTest {
		t.Fatalf("the stored reference key is %d bytes, want past the name's bound %d", keyBytes, core.MaxNewArtifactNameBytesForTest)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'Written before the bound.\n', '[{"kind":"user","id":"alice"}]')
	`, id); err != nil {
		t.Fatalf("store its first version: %v", err)
	}

	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts?issue="+issue.Key, map[string]any{
		"name": name, "content": "Uploaded after the bound.\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload under the stored long name: status=%d body=%.400s, want 201", uploaded.Code, uploaded.Body.String())
	}
	if version := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, uploaded); version.Artifact.ID != id || version.Version.Number != 2 {
		t.Fatalf("the upload stored artifact %s version %d, want %s version 2", version.Artifact.ID, version.Version.Number, id)
	}
	if edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+id+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "An agent's line."}},
	}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit the long-named artifact: status=%d body=%.400s", edited.Code, edited.Body.String())
	}
	var versions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, id).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 3 {
		t.Fatalf("the long-named artifact has %d versions, want 3: the stored one, the upload's and the edit's", versions)
	}
	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("read the long-named artifact: status=%d body=%.400s", read.Code, read.Body.String())
	}
}
