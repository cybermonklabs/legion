//go:build testhooks

package documents_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	versionAddressCache  = "private, no-cache"
	downloadAddressCache = "private, no-cache"
)

func downloadRoutes(t *testing.T) (http.Handler, []apitest.DownloadRoute) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	readBySlug := testserver.FileIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "FILES", "title": "Read by id", "spec": "# Read by id",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue read by id: status=%d body=%s", created.Code, created.Body.String())
	}
	readByID := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	address := func(id string, number int) string { return fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", id, number) }
	return handler, []apitest.DownloadRoute{
		{Name: "by id", Owner: "/api/v2/issues/" + readByID, ReadsIssue: true, Version: func(artifact model.Artifact, number int) string {
			return address(artifact.ID, number)
		}},
		{Name: "by issue and slug", Owner: "/api/v2/issues/" + readBySlug, ReadsIssue: true, Version: func(artifact model.Artifact, number int) string {
			return address(apitest.IssueDocumentID(t, handler, readBySlug, artifact.Slug), number)
		}},
		{Name: "by project and slug", Owner: "/api/v2/projects/FILES", Version: func(artifact model.Artifact, number int) string {
			return address(apitest.ProjectDocumentID(t, handler, "FILES", artifact.Slug), number)
		}},
		{Name: "by conversation and slug", Owner: "/api/v2/agents/" + apitest.AgentSession, Version: func(artifact model.Artifact, number int) string {
			return address(apitest.ConversationFileID(t, handler, apitest.AgentSession, artifact.Slug), number)
		}},
	}
}

func requireHeaders(t *testing.T, request string, got http.Header, want map[string]string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if value := got.Get(name); value != want[name] {
			t.Errorf("%s: %s %q, want %q", request, name, value, want[name])
		}
	}
}

type fileVersionRead struct {
	address     string
	contentType string
	content     []byte
	disposition string
}

func requireFileVersion(t *testing.T, handler http.Handler, read fileVersionRead, cacheControl string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, read.address, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("GET %s: status=%d body=%s, want 200", read.address, response.Code, response.Body.String())
		return
	}
	if !bytes.Equal(response.Body.Bytes(), read.content) {
		t.Errorf("GET %s: body %q, want the version's bytes %q", read.address, response.Body.String(), read.content)
	}
	requireHeaders(t, "GET "+read.address, response.Header(), map[string]string{
		"Cache-Control":          cacheControl,
		"Content-Disposition":    read.disposition,
		"Content-Type":           read.contentType,
		"X-Content-Type-Options": "nosniff",
	})
	tag := response.Header().Get("ETag")
	if !apitest.StrongETag(tag) {
		t.Errorf("GET %s: ETag %q, want a strong tag", read.address, tag)
	}
	again := testserver.ListRead(t, handler, read.address, apitest.ListReadOptions{Etag: `"another"`})
	apitest.RequireNotModified(t, again, tag, "GET "+read.address+" naming its own tag")
}

var documentVersionKeys = []string{"authors", "created_at", "markdown", "named", "number", "sha256", "size", "summary"}

func documentVersionJSON(t *testing.T, handler http.Handler, address string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", address, response.Code, response.Body.String())
	}
	requireHeaders(t, "GET "+address, response.Header(), map[string]string{
		"Cache-Control":       api.TaggedAnswerCacheControlForTest,
		"Content-Disposition": "",
		"Content-Type":        "application/json",
	})
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %s: decode the JSON answer %q: %v", address, response.Body.String(), err)
	}
	if keys := slices.Sorted(maps.Keys(body)); !slices.Equal(keys, documentVersionKeys) {
		t.Errorf("GET %s answers the members %v, want exactly %v", address, keys, documentVersionKeys)
	}
	var markdown string
	if err := json.Unmarshal(body["markdown"], &markdown); err != nil {
		t.Fatalf("GET %s: read the markdown member: %v", address, err)
	}
	return markdown
}

func requireMarkdownDownload(t *testing.T, handler http.Handler, address, disposition string) string {
	t.Helper()
	markdown := documentVersionJSON(t, handler, address)
	download := address + "?download=true"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, download, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("GET %s: status=%d body=%s, want 200", download, response.Code, response.Body.String())
		return markdown
	}
	if response.Body.String() != markdown {
		t.Errorf("GET %s: body %q, want the version's markdown %q", download, response.Body.String(), markdown)
	}
	requireHeaders(t, "GET "+download, response.Header(), map[string]string{
		"Cache-Control":          downloadAddressCache,
		"Content-Disposition":    disposition,
		"Content-Type":           "text/markdown; charset=utf-8",
		"X-Content-Type-Options": "nosniff",
	})
	return markdown
}

func TestAVersionDownloadIsNamedAfterItsArtifactOnEveryRoute(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	reports := [][]byte{[]byte("%PDF-1.7\nreport, version 1"), []byte("%PDF-1.7\nreport, version 2"), []byte("%PDF-1.7\nreport, version 3")}
	quarterly := []byte("%PDF-1.7\nquarterly résumé")
	separated := []byte("a name with both path separators")
	image := apitest.PngBytes("pixels")
	for _, route := range routes {
		t.Run(route.Name, func(t *testing.T) {
			report := testserver.UploadVersions(t, handler, route.Owner, "report.pdf", "application/pdf", reports...)
			shot := testserver.UploadVersions(t, handler, route.Owner, "shot.png", "image/png", image)
			if report.Kind != "file" || shot.Kind != "image" {
				t.Fatalf("report.pdf is a %s and shot.png a %s, want a file and an image", report.Kind, shot.Kind)
			}
			quoted := testserver.UploadVersions(t, handler, route.Owner, `Q3 "final" résumé.pdf`, "application/pdf", quarterly)
			paths := testserver.UploadVersions(t, handler, route.Owner, `a/b\c.txt`, "text/plain", separated)
			for _, read := range []fileVersionRead{
				{route.Version(report, 3), "application/pdf", reports[2], `attachment; filename="report.pdf"; filename*=UTF-8''report.pdf`},
				{route.Version(report, 2), "application/pdf", reports[1], `attachment; filename="report-v2.pdf"; filename*=UTF-8''report-v2.pdf`},
				{route.Version(report, 1), "application/pdf", reports[0], `attachment; filename="report-v1.pdf"; filename*=UTF-8''report-v1.pdf`},
				{route.Version(shot, 1), "image/png", image, `attachment; filename="shot.png"; filename*=UTF-8''shot.png`},
				{route.Version(quoted, 1), "application/pdf", quarterly, `attachment; filename="Q3 _final_ r_sum_.pdf"; filename*=UTF-8''Q3%20%22final%22%20r%C3%A9sum%C3%A9.pdf`},
				{route.Version(paths, 1), "text/plain", separated, `attachment; filename="a_b_c.txt"; filename*=UTF-8''a_b_c.txt`},
			} {
				requireFileVersion(t, handler, read, versionAddressCache)
			}
		})
	}
}

func TestAnOlderVersionDownloadTakesItsNumberBeforeTheExtension(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	byID := routes[0]
	makefiles := [][]byte{[]byte("all:\n\tgo build\n"), []byte("all:\n\tgo build ./...\n")}
	environments := [][]byte{[]byte("MODE=one\n"), []byte("MODE=two\n")}
	archives := [][]byte{[]byte("archive, version 1"), []byte("archive, version 2")}
	makefile := testserver.UploadVersions(t, handler, byID.Owner, "Makefile", "text/plain", makefiles...)
	environment := testserver.UploadVersions(t, handler, byID.Owner, ".env", "text/plain", environments...)
	archive := testserver.UploadVersions(t, handler, byID.Owner, "archive.tar.gz", "application/gzip", archives...)
	for _, read := range []fileVersionRead{
		{byID.Version(makefile, 1), "text/plain", makefiles[0], `attachment; filename="Makefile-v1"; filename*=UTF-8''Makefile-v1`},
		{byID.Version(environment, 1), "text/plain", environments[0], `attachment; filename=".env-v1"; filename*=UTF-8''.env-v1`},
		{byID.Version(archive, 1), "application/gzip", archives[0], `attachment; filename="archive.tar-v1.gz"; filename*=UTF-8''archive.tar-v1.gz`},
	} {
		requireFileVersion(t, handler, read, versionAddressCache)
	}
}

func TestAVersionDownloadNameWritesEveryUnsafeCharacterAsAnUnderscore(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	byID := routes[0]
	content := []byte("a name to make safe")
	controls := testserver.UploadVersions(t, handler, byID.Owner, "a\tb\nc\x7fd\u0085e.txt", "text/plain", content)
	bidirectional := testserver.UploadVersions(t, handler, byID.Owner,
		"b\u061cc\u200ed\u200fe\u202af\u202bg\u202ch\u202di\u202ej\u2066k\u2067l\u2068m\u2069n.txt", "text/plain", content)
	emoji := testserver.UploadVersions(t, handler, byID.Owner, "\U0001F469\u200d\U0001F4BB.txt", "text/plain", content)
	for _, read := range []fileVersionRead{
		{byID.Version(controls, 1), "text/plain", content, `attachment; filename="a_b_c_d_e.txt"; filename*=UTF-8''a_b_c_d_e.txt`},
		{byID.Version(bidirectional, 1), "text/plain", content, `attachment; filename="b_c_d_e_f_g_h_i_j_k_l_m_n.txt"; filename*=UTF-8''b_c_d_e_f_g_h_i_j_k_l_m_n.txt`},
		{byID.Version(emoji, 1), "text/plain", content, `attachment; filename="___.txt"; filename*=UTF-8''%F0%9F%91%A9%E2%80%8D%F0%9F%92%BB.txt`},
	} {
		requireFileVersion(t, handler, read, versionAddressCache)
	}
}

func TestTheDownloadAddressNamesAFileAndAsksAgainOnEveryRoute(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	reports := [][]byte{[]byte("%PDF-1.7\nreport, version 1"), []byte("%PDF-1.7\nreport, version 2")}
	images := [][]byte{apitest.PngBytes("first pixels"), apitest.PngBytes("second pixels")}
	for _, route := range routes {
		t.Run(route.Name, func(t *testing.T) {
			report := testserver.UploadVersions(t, handler, route.Owner, "report.pdf", "application/pdf", reports...)
			shot := testserver.UploadVersions(t, handler, route.Owner, "shot.png", "image/png", images...)
			if report.Kind != "file" || shot.Kind != "image" {
				t.Fatalf("report.pdf is a %s and shot.png a %s, want a file and an image", report.Kind, shot.Kind)
			}
			for _, read := range []fileVersionRead{
				{route.Version(report, 2) + "?download=true", "application/pdf", reports[1], `attachment; filename="report.pdf"; filename*=UTF-8''report.pdf`},
				{route.Version(report, 1) + "?download=true", "application/pdf", reports[0], `attachment; filename="report-v1.pdf"; filename*=UTF-8''report-v1.pdf`},
				{route.Version(shot, 2) + "?download=true", "image/png", images[1], `attachment; filename="shot.png"; filename*=UTF-8''shot.png`},
				{route.Version(shot, 1) + "?download=true", "image/png", images[0], `attachment; filename="shot-v1.png"; filename*=UTF-8''shot-v1.png`},
			} {
				requireFileVersion(t, handler, read, downloadAddressCache)
			}
		})
	}
}

func TestTheDownloadAddressAnswersADocumentAsItsMarkdownFile(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	for _, route := range routes[:3] {
		t.Run(route.Name, func(t *testing.T) {
			document := testserver.DocumentAtTwoVersions(t, handler, route)
			latest, older := `attachment; filename="spec.md"; filename*=UTF-8''spec.md`, `attachment; filename="spec-v1.md"; filename*=UTF-8''spec-v1.md`
			if !route.ReadsIssue {
				latest, older = `attachment; filename="roadmap.md"; filename*=UTF-8''roadmap.md`, `attachment; filename="roadmap-v1.md"; filename*=UTF-8''roadmap-v1.md`
			}
			second := requireMarkdownDownload(t, handler, route.Version(document, 2), latest)
			if first := requireMarkdownDownload(t, handler, route.Version(document, 1), older); first == second {
				t.Errorf("versions 1 and 2 of %s hold the same markdown %q, want each its own", document.Name, first)
			}

			notes := testserver.UploadVersions(t, handler, route.Owner, "Launch notes", "text/markdown",
				[]byte("# Launch\n"), []byte("# Launch\n\nDraft two.\n"), []byte("# Launch\n\nDraft three.\n"))
			requireMarkdownDownload(t, handler, route.Version(notes, 3), `attachment; filename="Launch notes.md"; filename*=UTF-8''Launch%20notes.md`)
			requireMarkdownDownload(t, handler, route.Version(notes, 1), `attachment; filename="Launch notes-v1.md"; filename*=UTF-8''Launch%20notes-v1.md`)

			upper := testserver.UploadVersions(t, handler, route.Owner, "NOTES.MD", "text/markdown", []byte("# Notes\n"))
			requireMarkdownDownload(t, handler, route.Version(upper, 1), `attachment; filename="NOTES.MD"; filename*=UTF-8''NOTES.MD`)
			design := testserver.UploadVersions(t, handler, route.Owner, "design.markdown", "text/markdown", []byte("# Design\n"))
			requireMarkdownDownload(t, handler, route.Version(design, 1), `attachment; filename="design.markdown"; filename*=UTF-8''design.markdown`)

			draft := testserver.UploadVersions(t, handler, route.Owner, "Draft", "text/markdown", []byte("# Draft\n"))
			requireMarkdownDownload(t, handler, route.Version(draft, 1), `attachment; filename="Draft.md"; filename*=UTF-8''Draft.md`)
			apitest.CorrectedTitle(t, handler, draft.ID, "Final plan")
			requireMarkdownDownload(t, handler, route.Version(draft, 1), `attachment; filename="Final plan.md"; filename*=UTF-8''Final%20plan.md`)
		})
	}
}

func TestADocumentVersionAnswersItsJSONUnlessDownloadIsExactlyTrue(t *testing.T) {
	t.Parallel()
	handler, routes := downloadRoutes(t)
	for _, route := range routes[:3] {
		t.Run(route.Name, func(t *testing.T) {
			document := testserver.DocumentAtTwoVersions(t, handler, route)
			for _, number := range []int{1, 2} {
				address := route.Version(document, number)
				markdown := documentVersionJSON(t, handler, address)
				if got := documentVersionJSON(t, handler, address+"?download=false"); got != markdown {
					t.Errorf("GET %s?download=false answers the markdown %q, want %q, the version's own", address, got, markdown)
				}
				for _, query := range []string{"?download=1", "?download="} {
					refused := apitest.DispatchRequest(t, handler, http.MethodGet, address+query, nil, "alice")
					if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
						t.Errorf("GET %s%s: status=%d body=%s, want 400 INVALID_QUERY", address, query, refused.Code, refused.Body.String())
					}
				}
			}
		})
	}
}
