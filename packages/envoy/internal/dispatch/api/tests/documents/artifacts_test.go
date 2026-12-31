//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestUploadArtifactJSONCreatesDocumentVersionOne(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "architect-spec.md", "content": "# Spec\n", "summary": "Initial spec",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if upload.Artifact.Kind != "doc" || upload.Artifact.Primary || upload.Version.Number != 1 {
		t.Fatalf("JSON artifact = %#v version=%#v, want non-primary document version 1", upload.Artifact, upload.Version)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Spec\n"`) {
		t.Fatalf("read JSON artifact text: status=%d body=%s", text.Code, text.Body.String())
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"artifact.created"`) {
		t.Fatalf("JSON artifact events: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestUploadArtifactRejectsPrimaryFlag(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"

	assertRejected := func(t *testing.T, name string, responseCode int, body string, artifactName string) {
		t.Helper()
		if responseCode != http.StatusBadRequest || !strings.Contains(body, `"code":"ARTIFACT_INPUT"`) || !strings.Contains(body, "fixed at issue creation") {
			t.Fatalf("%s primary flag: status=%d body=%s", name, responseCode, body)
		}
		list := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if list.Code != http.StatusOK {
			t.Fatalf("list artifacts after %s primary flag: status=%d body=%s", name, list.Code, list.Body.String())
		}
		for _, artifact := range apitest.DecodeBody[[]model.Artifact](t, list) {
			if artifact.Name == artifactName {
				t.Fatalf("%s primary flag created artifact %#v", name, artifact)
			}
		}
	}

	for _, test := range []struct {
		name    string
		primary any
	}{
		{name: "true", primary: true},
		{name: "false", primary: false},
		{name: "null", primary: nil},
	} {
		t.Run("JSON "+test.name, func(t *testing.T) {
			artifactName := "json-primary-" + test.name + ".md"
			response := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"name": artifactName, "content": "# JSON primary\n", "primary": test.primary,
			}, "alice")
			assertRejected(t, "JSON "+test.name, response.Code, response.Body.String(), artifactName)
		})
	}

	multipartResponse := apitest.MultipartRequest(t, handler, path, map[string]string{
		"name": "multipart-primary.md", "primary": "true",
	}, "multipart-primary.md", "text/markdown", []byte("# Multipart primary\n"), "alice")
	assertRejected(t, "multipart", multipartResponse.Code, multipartResponse.Body.String(), "multipart-primary.md")
}

func TestUploadArtifactJSONIgnoresAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "architect-spec.md", "content": "# Spec\n", "summary": "Initial spec", "template": "rfc",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("JSON upload with a member the route does not declare: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if upload.Artifact.Kind != "doc" || upload.Version.Number != 1 || upload.Version.Summary == nil || *upload.Version.Summary != "Initial spec" {
		t.Fatalf("JSON artifact = %#v version=%#v, want document version 1 summarised %q", upload.Artifact, upload.Version, "Initial spec")
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Spec\n"`) {
		t.Fatalf("read JSON artifact text: status=%d body=%s", text.Code, text.Body.String())
	}
}

func TestUploadArtifactJSONCreatesNextVersion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"

	first := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{
		"name": "architect-spec.md", "content": "# Initial\n",
	}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact: status=%d body=%s", first.Code, first.Body.String())
	}
	second := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": "architect-spec.md", "content": "# Revised\n", "summary": "Revision",
		"precondition": apitest.UploadBaseNamed(t, handler, path, "architect-spec.md"),
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact version: status=%d body=%s", second.Code, second.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, second)
	if upload.Version.Number != 2 || !upload.Version.Named || upload.Version.Summary == nil || *upload.Version.Summary != "Revision" {
		t.Fatalf("JSON artifact version = %#v, want named version 2", upload.Version)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Revised\n"`) {
		t.Fatalf("read revised JSON artifact: status=%d body=%s", text.Code, text.Body.String())
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"artifact.version"`) {
		t.Fatalf("JSON artifact version events: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestUploadArtifactJSONRejectsBlankContent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	owner := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Spec\n",
	}, "alice")
	if owner.Code != http.StatusCreated {
		t.Fatalf("create architect-spec.md: status=%d body=%s", owner.Code, owner.Body.String())
	}
	want := `"architect-spec.md" names artifact architect-spec-md (architect-spec.md), which exists; ` +
		`a write with no content makes no document and writes no version: edit it with dispatch doc-edit, ` +
		`or give the new document another name`
	for _, content := range []string{"", " \n\t "} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": "architect-spec.md", "content": content,
		}, "alice")
		body := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_INPUT" || body.Error != want {
			t.Fatalf("blank JSON content %q: status=%d body=%s, want 400 ARTIFACT_INPUT %q", content, response.Code, response.Body.String(), want)
		}
	}
}

func TestUploadArtifactJSONReturnsCanonicalMarkdown(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": " \n# Architect spec\n ",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload nonblank JSON content: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response)
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read nonblank JSON content: status=%d body=%s", text.Code, text.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, text)
	if document.Markdown != "# Architect spec\n" {
		t.Fatalf("stored Markdown = %q, want canonical heading", document.Markdown)
	}
}

func TestUploadArtifactJSONKeepsALinkedImagesLink(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, test := range []struct{ name, content, stored string }{
		{"linked-image.md", "[![x](i.png)](https://u.com \"t\")\n", "[![x](i.png)](https://u.com \"t\")\n"},
		{"linked-text-and-image.md", "[a ![x](i.png) b](https://u.com)\n", "[a ](https://u.com)![x](i.png)[ b](https://u.com)\n"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": test.name, "content": test.content,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s: status=%d body=%s, want 201", test.name, response.Code, response.Body.String())
		}
		upload := apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response)
		text := apitest.TreesRequest(t, handler, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", true)
		if text.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", test.name, text.Code, text.Body.String())
		}
		if got := apitest.DecodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, text).Markdown; got != test.stored {
			t.Errorf("%s: stored Markdown = %q, want %q", test.name, got, test.stored)
		}
		if test.name != "linked-image.md" {
			continue
		}
		tree, ok := apitest.ValueAt(t, text, "markdown_tree")
		if !ok {
			t.Fatalf("GET /text with Dispatch-Trees: 1 carries no markdown_tree: %s", text.Body.String())
		}
		if !strings.Contains(string(tree), `"link":"https://u.com"`) || !strings.Contains(string(tree), `"linkTitle":"t"`) {
			t.Errorf("markdown_tree %s draws no image with link https://u.com and linkTitle t", tree)
		}
	}
}

func TestUploadRejectsMarkdownOutsideProofSchema(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "<details>x</details>",
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_MARKDOWN"`) {
		t.Fatalf("invalid JSON Markdown: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestUploadArtifactRejectsFileAndContent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Inline\n",
	}, "architect-spec.md", "text/markdown", []byte("# File\n"), "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_INPUT"`) {
		t.Fatalf("file and content: status=%d body=%s", response.Code, response.Body.String())
	}
}
func TestUploadArtifactMultipartTrimsNameBeforeMIMEInference(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": " architect-spec.md ",
	}, "architect-spec.md", "", []byte("# Architect spec\n"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload whitespace-named document: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response)
	if upload.Artifact.Name != "architect-spec.md" || upload.Artifact.Kind != "doc" || upload.Artifact.Primary {
		t.Fatalf("whitespace-named document = %#v, want non-primary Markdown document", upload.Artifact)
	}
}

func TestAnUploadIsAPictureOnlyWhenItsBytesAreOne(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: memory})
	issue := testserver.FileIssue(t, handler)
	for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/agents/" + apitest.AgentSession} {
		for _, test := range []struct {
			name, declared string
			content        []byte
			kind, mime     string
		}{
			{"not-a-picture.png", "image/png", []byte("these bytes are text, whatever the type says"), "file", "image/png"},
			{"undeclared.png", "application/octet-stream", apitest.PngBytes("pixels"), "image", "image/png"},
			{"jpeg-declared-png.png", "image/png", []byte("\xff\xd8\xff\xe0\x00\x10JFIF"), "image", "image/jpeg"},
			{"animation.gif", "image/gif", []byte("GIF89a\x01\x00\x01\x00"), "image", "image/gif"},
			{"photo.webp", "application/octet-stream", []byte("RIFF\x24\x00\x00\x00WEBPVP8 frame"), "image", "image/webp"},
			{"drawing.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "file", "image/svg+xml"},
		} {
			t.Run(owner+"/"+test.name, func(t *testing.T) {
				response := apitest.MultipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": test.name}, test.name, test.declared, test.content, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
				}
				created := apitest.DecodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
					Version  model.Version  `json:"version"`
				}](t, response)
				if created.Artifact.Kind != test.kind || created.Version.MIME == nil || *created.Version.MIME != test.mime {
					t.Fatalf("declared %s: kind %q, version %+v; want kind %q stored as %s", test.declared, created.Artifact.Kind, created.Version, test.kind, test.mime)
				}
				if stored := memory.MIME(files.SHA256(test.content)); stored != test.mime {
					t.Errorf("the file store holds it as %q, want %s", stored, test.mime)
				}
				served := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+created.Artifact.ID+"/versions/1", nil, "alice")
				if served.Code != http.StatusOK || served.Header().Get("Content-Type") != test.mime || !bytes.Equal(served.Body.Bytes(), test.content) {
					t.Fatalf("download: status=%d Content-Type %q, want 200 %s with the bytes", served.Code, served.Header().Get("Content-Type"), test.mime)
				}
			})
		}
	}
}

func TestUploadArtifactJSONRejectsOversizedContent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": strings.Repeat("x", core.MaxArtifactBlobSizeForTest+1),
	}, "alice")
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) {
		t.Fatalf("oversized JSON content: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestUploadRefusesAMarkdownDocumentOverOneMiB(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	over := []byte(strings.Repeat("word ", (core.MaxDocumentMarkdownBytesForTest/5)+1))
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.md"}, "big.md", "text/markdown", over, "alice")
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) || !strings.Contains(response.Body.String(), "1 MiB") {
		t.Fatalf("markdown over 1 MiB: status=%d body=%s, want 413 CAP_EXCEEDED naming 1 MiB", response.Code, response.Body.String())
	}
	blob := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", over, "alice")
	if blob.Code != http.StatusCreated {
		t.Fatalf("binary of the same size: status=%d body=%s, want 201", blob.Code, blob.Body.String())
	}
}

func TestUploadRefusesAMalformedMultipartBodyAsBadInput(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	send := func(contentType string, body []byte) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	malformed := send("multipart/form-data; boundary=b", []byte("--b\r\n"+
		"Content-Disposition: form-data; name=\"file\"; filename=\"notes.md\"\r\n"+
		"Content-Type: text/markdown; x=\"a\x00b\"\r\n\r\n# Notes\r\n--b--\r\n"))
	if malformed.Code != http.StatusBadRequest || !strings.Contains(malformed.Body.String(), `"code":"ARTIFACT_INPUT"`) || !strings.Contains(malformed.Body.String(), `"error":"invalid multipart body: `) {
		t.Fatalf("part header holding a control character: status=%d body=%s, want 400 ARTIFACT_INPUT with the parser's reason", malformed.Code, malformed.Body.String())
	}
	over := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, core.MaxArtifactBlobSizeForTest+(1<<20)+1), "alice")
	if over.Code != http.StatusRequestEntityTooLarge || !strings.Contains(over.Body.String(), `"code":"CAP_EXCEEDED"`) {
		t.Fatalf("body past the upload limit: status=%d body=%s, want 413 CAP_EXCEEDED", over.Code, over.Body.String())
	}
}

func TestAnUploadTheServerCannotSpoolIsItsOwnFailure(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv).
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, 2<<20), "alice")
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
		t.Fatalf("a part the server cannot spool: status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
	}
}

func TestAnUploadLeavesNoSpooledFileBehind(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv).
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	spool := t.TempDir()
	t.Setenv("TMPDIR", spool)
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	for _, row := range []struct {
		name   string
		fields map[string]string
		status int
	}{
		{name: "stored", fields: map[string]string{"name": "big.bin"}, status: http.StatusCreated},
		{name: "refused after parsing", fields: map[string]string{"name": "big.bin", "content": "inline"}, status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, bodyType, err := apitest.MultipartUpload(row.fields, "big.bin", "application/octet-stream", make([]byte, 2<<20))
			if err != nil {
				t.Fatal(err)
			}
			request, err := http.NewRequest(http.MethodPost, server.URL+"/api/v1/issues/"+issue.Key+"/artifacts", body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("X-Dispatch-User", "alice")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != row.status {
				t.Fatalf("status=%d body=%s, want %d", response.StatusCode, answer, row.status)
			}
			left, err := os.ReadDir(spool)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				names := make([]string, 0, len(left))
				for _, entry := range left {
					names = append(names, entry.Name())
				}
				t.Fatalf("the upload left %v in its temporary directory", names)
			}
		})
	}
}

func TestArtifactRoutesResolveUUIDsAndIssueScopedSlugs(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	otherIssueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Separate document record",
	}, "alice")
	if otherIssueResponse.Code != http.StatusCreated {
		t.Fatalf("create other issue: status=%d body=%s", otherIssueResponse.Code, otherIssueResponse.Body.String())
	}
	otherIssue := apitest.DecodeBody[model.Issue](t, otherIssueResponse)

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Artifact routes\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create artifact: status=%d body=%s", created.Code, created.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created)

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "details", method: http.MethodGet},
		{name: "text", method: http.MethodGet, suffix: "/text"},
		{name: "version", method: http.MethodGet, suffix: "/versions/1"},
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run("invalid UUID "+route.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, route.method, "/api/v1/artifacts/"+upload.Artifact.Slug+route.suffix, route.body, "alice")
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"`+notFoundCodeOf(route.suffix)+`"`) {
				t.Fatalf("invalid UUID %s: status=%d body=%s", route.name, response.Code, response.Body.String())
			}
		})
	}

	for _, route := range []struct {
		name   string
		suffix string
	}{
		{name: "details", suffix: ""},
		{name: "text", suffix: "/text"},
		{name: "version", suffix: "/versions/1"},
	} {
		t.Run(route.name, func(t *testing.T) {
			byID := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+route.suffix, nil, "alice")
			bySlug := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/"+upload.Artifact.Slug+route.suffix, nil, "alice")
			if byID.Code != http.StatusOK || bySlug.Code != http.StatusOK {
				t.Fatalf("read by ID=%d body=%s; by slug=%d body=%s", byID.Code, byID.Body.String(), bySlug.Code, bySlug.Body.String())
			}
			if byID.Body.String() != bySlug.Body.String() {
				t.Fatalf("read response by ID=%s, by slug=%s", byID.Body.String(), bySlug.Body.String())
			}
		})
	}

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, target := range []string{
				"/api/v1/artifacts/" + upload.Artifact.ID + route.suffix,
				"/api/v1/issues/" + issue.Key + "/artifacts/" + upload.Artifact.Slug + route.suffix,
			} {
				response := apitest.DispatchRequest(t, handler, route.method, target, route.body, "alice")
				if response.Code != http.StatusOK && response.Code != http.StatusCreated {
					t.Fatalf("%s %s: status=%d body=%s", route.method, target, response.Code, response.Body.String())
				}
			}
		})
	}

	for _, target := range []string{
		"/api/v1/issues/" + issue.Key + "/artifacts/missing",
		"/api/v1/issues/" + otherIssue.Key + "/artifacts/" + upload.Artifact.Slug,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
			t.Fatalf("missing scoped artifact %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestDocumentRoutesResolveUnambiguousFilenameAliases(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	projectDocument := testserver.CreateProjectDocument(t, handler, "TEST", "runbook.md", "# Runbook\n")

	for _, target := range []string{
		"/api/v1/issues/" + issue.Key + "/artifacts/spec.md",
		"/api/v1/projects/TEST/artifacts/" + projectDocument.Name,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read document by filename %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

func TestMissingIssueDocumentRouteListsItsSlugsAndNames(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "plan.md", "content": "# Plan\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create plan document: status=%d body=%s", created.Code, created.Body.String())
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/missing.md", nil, "alice")
	want := `document "missing.md" not found by slug; this issue's documents: spec (spec.md), plan-md (plan.md)`
	raw := response.Body.String()
	body := apitest.DecodeBody[struct {
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusNotFound || !strings.Contains(raw, `"code":"ARTIFACT_NOT_FOUND"`) || body.Error != want {
		t.Fatalf("missing document route: status=%d body=%s, want 404 %q", response.Code, raw, want)
	}
}

func TestMissingDocumentOnABusyOwnerNamesTheClosestAndCountsTheRest(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	names := []string{"prediction-P1.md"}
	for index := range 10 {
		names = append(names, fmt.Sprintf("notes-%d.md", index))
	}
	for _, name := range names {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": "# " + name + "\n",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", name, created.Code, created.Body.String())
		}
	}
	for index := range 11 {
		testserver.CreateProjectDocument(t, handler, "TEST", fmt.Sprintf("runbook-%d.md", index), "# Runbook\n")
	}

	newest := func(prefix string, from, to int) string {
		var labels []string
		for index := from; index >= to; index-- {
			labels = append(labels, fmt.Sprintf("%s-%d-md (%s-%d.md)", prefix, index, prefix, index))
		}
		return strings.Join(labels, ", ")
	}
	for _, test := range []struct {
		target string
		want   string
	}{
		{
			target: "/api/v1/issues/" + issue.Key + "/artifacts/prediction-P1-md",
			want: `document "prediction-P1-md" not found by slug; this issue's 12 documents include: ` +
				"prediction-p1-md (prediction-P1.md), " + newest("notes", 9, 3) +
				"; GET /api/v1/issues/" + issue.Key + "/artifacts lists them all",
		},
		{
			target: "/api/v1/projects/TEST/artifacts/Runbook-2-md",
			want: `document "Runbook-2-md" not found by slug; this project's 11 documents include: ` +
				"runbook-2-md (runbook-2.md), " + newest("runbook", 9, 3) +
				"; GET /api/v1/projects/TEST/artifacts?unlinked=true lists them all",
		},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, test.target, nil, "alice")
		raw := response.Body.String()
		body := apitest.DecodeBody[struct {
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusNotFound || body.Error != test.want {
			t.Fatalf("missing document %s: status=%d body=%s\nwant 404 %q", test.target, response.Code, raw, test.want)
		}
	}
}

func TestDocumentsNearestRanksByExactDistanceAndFoldsOnlyASCII(t *testing.T) {
	t.Parallel()
	documents := func(names ...string) []model.Artifact {
		var out []model.Artifact
		for _, name := range names {
			out = append(out, model.Artifact{Slug: strings.ReplaceAll(name, ".", "-"), Name: name})
		}
		return out
	}
	for _, test := range []struct {
		reference string
		documents []model.Artifact
		want      []string
	}{
		{
			reference: "Plan",
			documents: documents("plan.md", "plan-alpha-archive.md", "plan-beta-archive.md", "plan-gamma-archive.md",
				"plan-delta-archive.md", "plan-omega-archive.md", "plan-kappa-archive.md", "plan-sigma-archive.md", "plan-theta-archive.md"),
			want: []string{"plan.md", "plan-beta-archive.md", "plan-theta-archive.md", "plan-sigma-archive.md", "plan-kappa-archive.md",
				"plan-omega-archive.md", "plan-delta-archive.md", "plan-gamma-archive.md", "plan-alpha-archive.md"},
		},
		{
			reference: "Plan.",
			documents: documents("plan.v1.md", "plan.alpha-archive.md", "plan.beta-archive.md", "plan.gamma-archive.md",
				"plan.delta-archive.md", "plan.omega-archive.md", "plan.kappa-archive.md", "plan.sigma-archive.md", "plan.theta-archive.md"),
			want: []string{"plan.v1.md", "plan.beta-archive.md", "plan.theta-archive.md", "plan.sigma-archive.md", "plan.kappa-archive.md",
				"plan.omega-archive.md", "plan.delta-archive.md", "plan.gamma-archive.md", "plan.alpha-archive.md"},
		},
		{
			reference: "İİİİ-md",
			documents: documents("iiii.md", "notes-0.md", "notes-1.md", "notes-2.md", "notes-3.md", "notes-4.md", "notes-5.md", "notes-6.md", "notes-7.md"),
			want:      []string{"notes-7.md", "notes-6.md", "notes-5.md", "notes-4.md", "notes-3.md", "notes-2.md", "notes-1.md", "notes-0.md", "iiii.md"},
		},
	} {
		var got []string
		for _, document := range core.DocumentsNearestForTest(test.reference, test.documents) {
			got = append(got, document.Name)
		}
		if strings.Join(got, ",") != strings.Join(test.want, ",") {
			t.Errorf("documentsNearest(%q) = %v, want %v", test.reference, got, test.want)
		}
	}
}

func TestDocumentRoutesRejectAmbiguousFilenameWithSlugChoices(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	issueDocument := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "duplicate.md", "content": "# Duplicate\n",
	}, "alice")
	if issueDocument.Code != http.StatusCreated {
		t.Fatalf("create issue document: status=%d body=%s", issueDocument.Code, issueDocument.Body.String())
	}
	projectDocument := testserver.CreateProjectDocument(t, handler, "TEST", "duplicate.md", "# Duplicate\n")
	creator := []byte(`{"kind":"user","id":"alice"}`)
	for _, issueKey := range []any{issue.Key, nil} {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, $4, $5, false, $6)
		`, issueKey, "TEST", "duplicate-md-2", "duplicate.md", "doc", creator); err != nil {
			t.Fatalf("insert duplicate document: %v", err)
		}
	}

	for _, test := range []struct {
		name   string
		target string
		scope  string
	}{
		{name: "issue", target: "/api/v1/issues/" + issue.Key + "/artifacts/duplicate.md", scope: "issue"},
		{name: "project", target: "/api/v1/projects/TEST/artifacts/" + projectDocument.Name, scope: "project"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, test.target, nil, "alice")
			raw := response.Body.String()
			body := apitest.DecodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			want := `"duplicate.md" names 2 documents on this ` + test.scope + "; use a slug: duplicate-md (duplicate.md), duplicate-md-2 (duplicate.md)"
			if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_REFERENCE_AMBIGUOUS" || body.Error != want {
				t.Fatalf("ambiguous document route: status=%d body=%s, want 400 ARTIFACT_REFERENCE_AMBIGUOUS %q", response.Code, raw, want)
			}
		})
	}
}

func TestAnUploadNamedAfterAnArtifactsSlugIsItsNextVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	type answer struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}
	upload := func(path string, body map[string]any) answer {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q to %s: status=%d body=%s", body["name"], path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[answer](t, response)
	}
	uploadImage := func(path, name string, content []byte) answer {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, path, map[string]string{"name": name}, name, "image/png", content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q to %s: status=%d body=%s", name, path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[answer](t, response)
	}
	sessionPath := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"
	for _, test := range []struct {
		name   string
		owner  string
		create func() answer
		again  func() answer
	}{
		{
			name:  "issue",
			owner: issue.Key,
			create: func() answer {
				return upload("/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"})
			},
			again: func() answer {
				return upload("/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan-md", "content": "# Plan, again\n", "precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "plan-md")})
			},
		},
		{
			name:  "project",
			owner: "TEST",
			create: func() answer {
				return upload("/api/v1/projects/TEST/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"})
			},
			again: func() answer {
				return upload("/api/v1/projects/TEST/artifacts", map[string]any{"name": "plan-md", "content": "# Plan, again\n", "precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/projects/TEST/artifacts", "plan-md")})
			},
		},
		{
			name:   "agent conversation",
			owner:  "agent/" + apitest.AgentSession,
			create: func() answer { return uploadImage(sessionPath, "shot.png", apitest.PngBytes("first")) },
			again:  func() answer { return uploadImage(sessionPath, "shot-png", apitest.PngBytes("second")) },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			first := test.create()
			second := test.again()
			if second.Artifact.ID != first.Artifact.ID || second.Artifact.Slug != first.Artifact.Slug || second.Version.Number != 2 {
				t.Fatalf("upload under slug %q = artifact %s (%s, %q) version %d; want %s's version 2",
					first.Artifact.Slug, second.Artifact.ID, second.Artifact.Slug, second.Artifact.Name, second.Version.Number, first.Artifact.ID)
			}
			for _, reference := range []string{first.Artifact.Slug, first.Artifact.Name} {
				var count int
				if err := database.Pool.QueryRow(context.Background(), `
					select count(*) from artifacts
					where coalesce(issue_key, project_key, 'agent/' || session_id) = $1 and $2 in (slug, name)
				`, test.owner, reference).Scan(&count); err != nil {
					t.Fatalf("count artifacts: %v", err)
				}
				if count != 1 {
					t.Fatalf("%q names %d artifacts on %s, want 1", reference, count, test.owner)
				}
			}
		})
	}
}

func TestAnUploadNamedAfterAnArtifactsSlugOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"name": "report.md", "content": "# Report\n"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create report.md: status=%d body=%s", created.Code, created.Body.String())
	}
	response := apitest.MultipartRequest(t, handler, path, map[string]string{"name": "report-md"}, "report-md", "application/octet-stream", []byte("report"), "alice")
	body := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	want := `"report-md" names artifact report-md (report.md), whose kind is doc; this upload's kind is file, so it cannot be its next version: give it another name`
	if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_KIND_MISMATCH" || body.Error != want {
		t.Fatalf("upload under a doc's slug as a file: status=%d body=%s, want 400 ARTIFACT_KIND_MISMATCH %q", response.Code, response.Body.String(), want)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and slug like 'report-md%'`, issue.Key).Scan(&count); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if count != 1 {
		t.Fatalf("issue holds %d report-md artifacts, want 1", count)
	}
}

func TestARefusedFileUploadLeavesNoObjectInTheFileStore(t *testing.T) {
	t.Parallel()
	issueUploads := func(issue model.Issue) string { return "/api/v1/issues/" + issue.Key + "/artifacts" }
	for _, test := range []struct {
		name    string
		before  func(t *testing.T, handler http.Handler, issue model.Issue)
		path    func(issue model.Issue) string
		upload  string
		content []byte
		mime    string
		status  int
		code    string
		objects int
	}{
		{
			name: "a file under a document's slug",
			before: func(t *testing.T, handler http.Handler, issue model.Issue) {
				if response := apitest.DispatchRequest(t, handler, http.MethodPost, issueUploads(issue), map[string]string{"name": "report.md", "content": "# Report\n"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create report.md: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			path:   issueUploads,
			upload: "report-md", content: []byte("report"), mime: "application/octet-stream",
			status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH",
		},
		{
			name: "a file under an image's name",
			before: func(t *testing.T, handler http.Handler, issue model.Issue) {
				if response := apitest.MultipartRequest(t, handler, issueUploads(issue), map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes("first"), "alice"); response.Code != http.StatusCreated {
					t.Fatalf("upload shot.png: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			path:   issueUploads,
			upload: "shot.png", content: []byte("not a picture"), mime: "application/octet-stream",
			status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH", objects: 1,
		},
		{
			name:   "a new name past its bound",
			path:   issueUploads,
			upload: strings.Repeat("n", core.MaxNewArtifactKeyBytesForTest+1), content: apitest.PngBytes("long"), mime: "image/png",
			status: http.StatusBadRequest, code: "INVALID_ARTIFACT",
		},
		{
			name:   "a new reference key past its bound",
			path:   issueUploads,
			upload: strings.Repeat("k", core.MaxNewArtifactKeyBytesForTest), content: apitest.PngBytes("key"), mime: "image/png",
			status: http.StatusBadRequest, code: "INVALID_ARTIFACT",
		},
		{
			name:   "a project that does not exist",
			path:   func(model.Issue) string { return "/api/v1/projects/NOPE/artifacts" },
			upload: "shot.png", content: apitest.PngBytes("nowhere"), mime: "image/png",
			status: http.StatusNotFound,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := filestest.NewMemory()
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: files})
			issue := apitest.CreateArtifactIssue(t, handler)
			if test.before != nil {
				test.before(t, handler, issue)
			}
			response := apitest.MultipartRequest(t, handler, test.path(issue), map[string]string{"name": test.upload}, "upload", test.mime, test.content, "alice")
			if response.Code != test.status || !strings.Contains(response.Body.String(), `"code":"`+test.code) {
				t.Fatalf("refused upload: status=%d body=%s, want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
			if got := files.Len(); got != test.objects {
				t.Fatalf("the file store holds %d objects after a refused upload, want %d", got, test.objects)
			}
		})
	}
}

func TestConcurrentUploadsUnderOneNameAndItsSlugLeaveNoReferenceNamingTwo(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue", "project"} {
		t.Run(owner, func(t *testing.T) {
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateArtifactIssue(t, handler)
			path, ownerKey := "/api/v1/projects/TEST/artifacts", "TEST"
			if owner == "issue" {
				path, ownerKey = "/api/v1/issues/"+issue.Key+"/artifacts", issue.Key
			}
			const uploads = 6
			start := make(chan struct{})
			responses := make(chan *httptest.ResponseRecorder, uploads)
			for index := range uploads {
				name := []string{"plan.md", "plan-md"}[index%2]
				go func() {
					<-start
					responses <- apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{
						"name": name, "content": "# Plan " + string(rune('a'+index)) + "\n",
					}, "alice")
				}()
			}
			close(start)
			for range uploads {
				response := apitest.AwaitResponse(t, responses)
				if response.Code != http.StatusCreated {
					t.Fatalf("concurrent upload: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
			}

			rows, err := database.Pool.Query(context.Background(), `
				select a.slug || ' (' || a.name || ') and ' || b.slug || ' (' || b.name || ')'
				from artifacts a join artifacts b
					on coalesce(a.issue_key, a.project_key) = coalesce(b.issue_key, b.project_key) and a.id < b.id
				where coalesce(a.issue_key, a.project_key) = $1 and (a.name in (b.name, b.slug) or a.slug in (b.name, b.slug))
			`, ownerKey)
			if err != nil {
				t.Fatalf("read artifacts sharing a reference: %v", err)
			}
			shared, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read artifacts sharing a reference: %v", err)
			}
			if len(shared) != 0 {
				t.Fatalf("artifacts sharing a reference on %s: %v, want none", ownerKey, shared)
			}
		})
	}
}

func TestArtifactIDRoutesValidateBeforeDatabaseUse(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	api.Register(mux, t.Context(), core.Deps{
		Store:    &store.Store{},
		Identity: identity.HeaderIdentity{People: apitest.UnrecordedPeople{}},
	})

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "details", method: http.MethodGet},
		{name: "text", method: http.MethodGet, suffix: "/text"},
		{name: "version", method: http.MethodGet, suffix: "/versions/1"},
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run(route.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, mux, route.method, "/api/v1/artifacts/not-a-uuid"+route.suffix, route.body, "alice")
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"`+notFoundCodeOf(route.suffix)+`"`) {
				t.Fatalf("invalid UUID %s: status=%d body=%s", route.name, response.Code, response.Body.String())
			}
		})
	}
}

func notFoundCodeOf(suffix string) string {
	if suffix == "/text" {
		return "ARTIFACT_TEXT_NOT_FOUND"
	}
	return "ARTIFACT_NOT_FOUND"
}

type sentUpload struct {
	*httptest.ResponseRecorder
	readWhole bool
}

func sendBigUpload(t *testing.T, handler http.Handler, issueKey, key string) sentUpload {
	t.Helper()
	return sendUpload(t, handler, issueKey, key, bytes.Repeat([]byte("a"), 4<<20))
}

func sendUpload(t *testing.T, handler http.Handler, issueKey, key string, file []byte) sentUpload {
	t.Helper()
	return sendNamedUpload(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", key, "big.bin", "application/octet-stream", file)
}

func sendNamedUpload(t *testing.T, handler http.Handler, path, key, name, contentType string, file []byte) sentUpload {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, contentType, file)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(body.Len())
	sent := &apitest.CountingBody{Reader: body}
	request := httptest.NewRequest(http.MethodPost, path, sent)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return sentUpload{ResponseRecorder: response, readWhole: sent.ReadField.Load() == size}
}

func issueArtifactCount(t *testing.T, database *store.Store, issueKey string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifacts where issue_key = $1`, issueKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

//nolint:paralleltest // it sets the environment variable TMPDIR of the whole process (t.Setenv in unspooled).
func TestAnUploadToAClosedIssueIsRefusedBeforeItsBodyIsSpooled(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	before := issueArtifactCount(t, database, issue.Key)
	for name, key := range map[string]string{"an unkeyed upload": "", "a keyed upload": "closed-upload"} {
		apitest.Unspooled(t, func() {
			response := sendBigUpload(t, handler, issue.Key, key)
			if code, _ := testserver.RefusalOf(t, response.ResponseRecorder); response.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
				t.Errorf("%s to a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED, unspooled", name, response.Code, response.Body.String())
			}
			if !response.readWhole {
				t.Errorf("%s to a closed issue was refused before its body was read to the end", name)
			}
		})
	}
	if after, keys := issueArtifactCount(t, database, issue.Key), apitest.CountRequestKeys(t, database); after != before || keys != 0 {
		t.Fatalf("the refused uploads left %d artifacts (was %d) and %d keys, want nothing written", after, before, keys)
	}
}

func TestARepeatOfAnUploadThatLandedReplaysItsAnswerAfterTheIssueCloses(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	before := issueArtifactCount(t, database, issue.Key)
	landed := sendBigUpload(t, handler, issue.Key, "landed-upload")
	if landed.Code != http.StatusCreated {
		t.Fatalf("the first upload: status=%d body=%s", landed.Code, landed.Body.String())
	}
	apitest.CloseArtifactIssue(t, handler, issue.Key)
	repeat := sendBigUpload(t, handler, issue.Key, "landed-upload")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat.ResponseRecorder) || repeat.Body.String() != landed.Body.String() {
		t.Fatalf("the repeat once the issue closed: status=%d replayed=%v body=%s, want the first upload's 201 replayed",
			repeat.Code, apitest.Replayed(repeat.ResponseRecorder), repeat.Body.String())
	}
	if count := issueArtifactCount(t, database, issue.Key); count != before+1 {
		t.Fatalf("the issue holds %d artifacts (%d before the upload), want the one upload added", count, before)
	}
}

func TestARepeatOfAStoredUploadWhoseAnswerWasLostIsAnsweredWithItsVersion(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: memory})
	issue := apitest.CreateArtifactIssue(t, handler)
	issuePath := "/issues/" + issue.Key + "/artifacts"
	projectPath := "/projects/TEST/artifacts"
	agentPath := "/agents/" + apitest.AgentSession + "/artifacts"
	image := apitest.PngBytes("first upload")
	for _, row := range []struct {
		name, api, path, filename, mime string
		content                         []byte
	}{
		{"v1 issue PNG", "/api/v1", issuePath, "v1.png", "image/png", image},
		{"v1 project PNG", "/api/v1", projectPath, "v1.png", "image/png", image},
		{"v1 agent PNG", "/api/v1", agentPath, "v1.png", "image/png", image},
		{"v2 issue PNG", "/api/v2", issuePath, "v2.png", "image/png", image},
		{"v2 project PNG", "/api/v2", projectPath, "v2.png", "image/png", image},
		{"v2 agent PNG", "/api/v2", agentPath, "v2.png", "image/png", image},
		{"v1 issue PDF", "/api/v1", issuePath, "report.pdf", "application/pdf", []byte("%PDF-1.7\n")},
		{"v1 issue Markdown", "/api/v1", issuePath, "report.md", "text/markdown", []byte("# Report\n")},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := strings.ReplaceAll(row.name, " ", "-")
			path := row.api + row.path
			first := sendNamedUpload(t, handler, path, key, row.filename, row.mime, row.content)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first upload: status=%d body=%s", first.Code, first.Body.String())
			}
			landed := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, first.ResponseRecorder)
			if landed.Artifact.ID == "" || landed.Artifact.Slug == "" || landed.Version.Number != 1 {
				t.Fatalf("the first upload: artifact id=%q slug=%q version=%d, want a new artifact at version 1",
					landed.Artifact.ID, landed.Artifact.Slug, landed.Version.Number)
			}
			if tag, err := database.Pool.Exec(t.Context(), `
				update request_keys set `+unansweredUploadKey+`, leased_at = null
				where idempotency_key = $1 and committed_at is not null
			`, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rewrite the committed key's row: rows=%d err=%v", tag.RowsAffected(), err)
			}

			t.Run("lost answer", func(t *testing.T) {
				repeat := sendNamedUpload(t, handler, path, key, row.filename, row.mime, row.content)
				requireReplayedUpload(t, landed, repeat)
			})
			t.Run("different body", func(t *testing.T) {
				other := apitest.PngBytes("different upload")
				repeat := sendNamedUpload(t, handler, path, key, row.filename, "image/png", other)
				if code, _ := testserver.RefusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
					t.Fatalf("another file under the same key: status=%d body=%s, want 422 %s",
						repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyReused)
				}
				if memory.MIME(files.SHA256(other)) != "" {
					t.Fatal("the file store holds the refused upload")
				}
			})

			if versions := apitest.DocumentVersions(t, handler, landed.Artifact.ID); len(versions) != 1 || versions[0].Number != landed.Version.Number {
				t.Fatalf("stored versions = %+v, want only version %d", versions, landed.Version.Number)
			}
			download := fmt.Sprintf("/api/v1%s/%s/versions/%d?download=true", row.path, landed.Artifact.Slug, landed.Version.Number)
			read := apitest.DispatchRequest(t, handler, http.MethodGet, download, nil, "alice")
			if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), row.content) {
				t.Fatalf("read %s: status=%d body=%q, want 200 with the first upload's bytes %q", download, read.Code, read.Body.Bytes(), row.content)
			}
		})
	}
}

const unansweredUploadKey = `status = null, headers = null, response = null`

func requireReplayedUpload(t *testing.T, landed core.ArtifactUploadResponseForTest, repeat sentUpload) {
	t.Helper()
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat.ResponseRecorder) || !repeat.readWhole {
		t.Fatalf("the repeat: status=%d replayed=%v read whole=%v body=%s, want 201 replayed with its body read to the end",
			repeat.Code, apitest.Replayed(repeat.ResponseRecorder), repeat.readWhole, repeat.Body.String())
	}
	got := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, repeat.ResponseRecorder)
	if got.Artifact.ID != landed.Artifact.ID || got.Artifact.Slug != landed.Artifact.Slug || got.Version.Number != landed.Version.Number {
		t.Fatalf("the repeat: artifact id=%q slug=%q version=%d, want id=%q slug=%q version=%d",
			got.Artifact.ID, got.Artifact.Slug, got.Version.Number, landed.Artifact.ID, landed.Artifact.Slug, landed.Version.Number)
	}
}

type heldFileStore struct {
	*filestest.Memory
	reached chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (s *heldFileStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	s.once.Do(func() { close(s.reached) })
	<-s.release
	return s.Memory.Put(ctx, sha, mime, body)
}

//nolint:paralleltest // it sets the environment variable TMPDIR of the whole process (t.Setenv in unspooled).
func TestARepeatOfAnUploadStillRunningWaitsForItsAnswerAfterTheIssueCloses(t *testing.T) {
	held := &heldFileStore{Memory: filestest.NewMemory(), reached: make(chan struct{})}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: held})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	held.release = release
	issue := apitest.CreateArtifactIssue(t, handler)
	before := issueArtifactCount(t, database, issue.Key)
	answered := make(chan sentUpload, 1)
	go func() { answered <- sendBigUpload(t, handler, issue.Key, "running-upload") }()
	testwait.Receive(t, "the first upload to reach the file store", held.reached)
	apitest.CloseArtifactIssue(t, handler, issue.Key)

	apitest.Unspooled(t, func() {
		repeat := sendBigUpload(t, handler, issue.Key, "running-upload")
		if code, _ := testserver.RefusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
			repeat.Header().Get("Retry-After") != "1" || !repeat.readWhole {
			t.Fatalf("a repeat while the first upload runs on a closed issue: status=%d body=%s read whole=%v, want 409 %s with Retry-After: 1, unspooled, its body read to the end",
				repeat.Code, repeat.Body.String(), repeat.readWhole, contracts.IdempotencyKeyInFlight)
		}
	})

	releaseOnce()
	first := testwait.Receive(t, "the first upload's answer once released", answered)
	if code, _ := testserver.RefusalOf(t, first.ResponseRecorder); first.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("the first upload, which reached its issue after the close: status=%d body=%s, want 409 ISSUE_CLOSED",
			first.Code, first.Body.String())
	}
	after := sendBigUpload(t, handler, issue.Key, "running-upload")
	if after.Code != first.Code || !apitest.Replayed(after.ResponseRecorder) || after.Body.String() != first.Body.String() {
		t.Fatalf("a repeat once the first upload answered: status=%d replayed=%v body=%s, want its answer %s replayed",
			after.Code, apitest.Replayed(after.ResponseRecorder), after.Body.String(), first.Body.String())
	}
	if count := issueArtifactCount(t, database, issue.Key); count != before {
		t.Fatalf("the issue holds %d artifacts (%d before the upload), want none added", count, before)
	}
}

type lapsingKeyBody struct {
	io.Reader
	lapse func()
	once  sync.Once
}

func (b *lapsingKeyBody) Read(p []byte) (int, error) {
	b.once.Do(b.lapse)
	return b.Reader.Read(p)
}

func TestAKeyedUploadWhoseKeyLapsesBeforeItsClaimIsRefusedAtOnceAndLeavesNoFile(t *testing.T) {
	t.Parallel()
	for _, refused := range []struct {
		name   string
		issue  func(t *testing.T, handler http.Handler, database *store.Store, landed string) string
		status int
		code   string
	}{
		{name: "a missing issue", issue: func(t *testing.T, _ http.Handler, database *store.Store, _ string) string {
			return apitest.NextIssueKey(t, database, "TEST")
		}, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "a closed issue", issue: func(t *testing.T, handler http.Handler, _ *store.Store, landed string) string {
			apitest.CloseArtifactIssue(t, handler, landed)
			return landed
		}, status: http.StatusConflict, code: "ISSUE_CLOSED"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			memory := filestest.NewMemory()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: memory})
			issue := apitest.CreateArtifactIssue(t, handler)
			const key = "lapsing-upload"
			if landed := sendUpload(t, handler, issue.Key, key, []byte("landed")); landed.Code != http.StatusCreated {
				t.Fatalf("the upload that answers the key: status=%d body=%s", landed.Code, landed.Body.String())
			}
			target := refused.issue(t, handler, database, issue.Key)
			body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "lapsing.bin"}, "lapsing.bin", "application/octet-stream", []byte("lapsing"))
			if err != nil {
				t.Fatal(err)
			}
			lapsing := &lapsingKeyBody{Reader: body, lapse: func() {
				if tag, err := database.Pool.Exec(context.Background(), `delete from request_keys where idempotency_key = $1`, key); err != nil || tag.RowsAffected() != 1 {
					t.Errorf("lapse the key %s: rows=%d err=%v", key, tag.RowsAffected(), err)
				}
			}}
			request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+target+"/artifacts", lapsing)
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			stored := memory.Len()
			response := testserver.AnsweredWhileHeld(t, deps, target, request, "an upload to "+target+" whose key lapsed before its claim")
			if code, _ := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code {
				t.Errorf("the upload to %s: status=%d body=%s, want %d %s", target, response.Code, response.Body.String(), refused.status, refused.code)
			}
			if left := memory.Len() - stored; left != 0 {
				t.Errorf("the refused upload to %s left %d stored files, want none", target, left)
			}
		})
	}
}

//nolint:paralleltest // it sets the environment variable TMPDIR of the whole process (t.Setenv in unspooled).
func TestAClosedIssueRefusesAnUploadOnlyWhereItsHandlerWouldRun(t *testing.T) {
	for _, state := range []struct {
		name      string
		set       string
		args      []any
		code      string
		unspooled bool
	}{
		{name: "in flight, its upload committed", set: unansweredUploadKey + `, leased_at = now()`, code: contracts.IdempotencyKeyInFlight, unspooled: true},
		{name: "lapsed after committing its upload", set: unansweredUploadKey + `, leased_at = null`},
		{name: "abandoned with nothing committed", set: unansweredUploadKey + `, leased_at = null, committed_at = null, recovery = null`, code: "ISSUE_CLOSED", unspooled: true},
		{
			name: "past its window", set: `created_at = now() - make_interval(secs => $1) - interval '1 minute'`,
			args: []any{contracts.IdempotencyKeyTTL.Seconds()}, code: "ISSUE_CLOSED", unspooled: true,
		},
	} {
		t.Run(state.name, func(t *testing.T) {
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
			issue := apitest.CreateArtifactIssue(t, handler)
			landed := sendBigUpload(t, handler, issue.Key, "an-upload")
			if landed.Code != http.StatusCreated {
				t.Fatalf("the first upload: status=%d body=%s", landed.Code, landed.Body.String())
			}
			apitest.CloseArtifactIssue(t, handler, issue.Key)
			if tag, err := database.Pool.Exec(context.Background(), `update request_keys set `+state.set, state.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rewrite the key's row: rows=%d err=%v", tag.RowsAffected(), err)
			}
			send := func() {
				repeat := sendBigUpload(t, handler, issue.Key, "an-upload")
				if state.code == "" {
					requireReplayedUpload(t, apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, landed.ResponseRecorder), repeat)
					return
				}
				if code, _ := testserver.RefusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusConflict || code != state.code || !repeat.readWhole {
					t.Fatalf("the repeat: status=%d body=%s read whole=%v, want 409 %s, its body read to the end",
						repeat.Code, repeat.Body.String(), repeat.readWhole, state.code)
				}
			}
			if state.unspooled {
				apitest.Unspooled(t, send)
			} else {
				send()
			}
		})
	}
}
