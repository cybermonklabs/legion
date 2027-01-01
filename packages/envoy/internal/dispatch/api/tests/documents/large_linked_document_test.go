//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestALargeDocumentThatKeepsItsLinksIsStoredAsTheBaseStoresIt(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := apitest.CreateArtifactIssue(t, handler)
	upload := func(t *testing.T, name, markdown string) *httptest.ResponseRecorder {
		uploads, fields := "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": name}
		if base := apitest.UploadBaseNamed(t, handler, uploads, name); base != nil {
			fields["precondition"] = apitest.EncodeUploadBase(t, base)
		}
		return apitest.MultipartRequest(t, handler, uploads, fields, name, "text/markdown", []byte(markdown), "alice")
	}
	uploaded := func(t *testing.T, name, markdown string) string {
		t.Helper()
		response := upload(t, name, markdown)
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s of %d bytes: status=%d body=%.400s, want 201", name, len(markdown), response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID
	}
	baseForm := func(t *testing.T, markdown string) string {
		t.Helper()
		tree, _, _, err := pmdoc.ParseWritten(markdown, nil)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		head, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		unlinked, _ := pmdoc.WithoutImageLinks(tree)
		base, err := pmdoc.Render(unlinked)
		if err != nil {
			t.Fatalf("render the base's form: %v", err)
		}
		sent, kept, dropped := pmdoc.MeasureDocument(markdown), pmdoc.MeasureDocument(head), pmdoc.MeasureDocument(base)
		if sent.TooLong() || sent.TooHeavy() || !kept.TooLong() && !kept.TooHeavy() || dropped.TooLong() || dropped.TooHeavy() {
			t.Fatalf("sent %+v, rendered %+v with its links and %+v without, want only the rendering with its links past a bound", sent, kept, dropped)
		}
		return base
	}
	escaped := strings.Repeat(`\&amp;`, 1000)
	linkedImages := func(count int, destination string) string {
		return strings.Repeat("[![](i)]("+destination+")\n\n", count)
	}
	pictures := func(count int) string { return strings.Repeat("![](i)\n\n", count) }
	for _, test := range []struct {
		name, markdown, stored string
		over                   bool
	}{
		{"bytes.md", linkedImages(117, escaped), strings.TrimSuffix(pictures(117), "\n"), false},
		{"replaced.md", linkedImages(117, escaped), strings.TrimSuffix(pictures(117), "\n"), true},
		{"elements.md", linkedImages(9320, "v") + strings.Repeat("a_\n\n", 64), pictures(9320) + strings.TrimSuffix(strings.Repeat("a\\_\n\n", 64), "\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if want := baseForm(t, test.markdown); want != test.stored {
				t.Fatalf("the head's base form renders %d bytes, want the base's %d", len(want), len(test.stored))
			}
			if test.over {
				uploaded(t, test.name, "A line of text.\n")
			}
			id := uploaded(t, test.name, test.markdown)
			if got := testserver.DocumentMarkdown(t, handler, id); got != test.stored {
				t.Errorf("/text reads %d bytes opening %.80q, want the base's %d bytes opening %.80q", len(got), got, len(test.stored), test.stored)
			}
		})
	}

	t.Run("an edit", func(t *testing.T) {
		prose := strings.TrimSpace(strings.Repeat("word ", 30_000))
		edited := uploaded(t, "edited.md", linkedImages(104, escaped))
		if got, want := testserver.DocumentMarkdown(t, handler, edited), strings.TrimSuffix(linkedImages(104, strings.ReplaceAll(escaped, `\&amp;`, "&amp;amp;")), "\n"); got != want {
			t.Fatalf("the document of linked images reads %d bytes, want its links' %d", len(got), len(want))
		}
		stored := pictures(104) + prose + "\n"
		if want := baseForm(t, linkedImages(104, escaped)+prose+"\n"); want != stored {
			t.Fatalf("the head's base form renders %d bytes, want the base's %d", len(want), len(stored))
		}
		before := len(apitest.AccessLines(t, logged))
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+edited+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": prose}},
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the edit past the bound with the links: status=%d body=%.400s, want 200", response.Code, response.Body.String())
		}
		line := apitest.OneAccessLogLine(t, logged, before)
		if size := accesslogtest.Field(line, "edit_document_bytes"); size != strconv.Itoa(len(stored)) {
			t.Errorf("the edit's request line has edit_document_bytes %q, want the %d bytes stored without the links:\n%s", size, len(stored), line)
		}
		if got := testserver.DocumentMarkdown(t, handler, edited); got != stored {
			t.Errorf("after the edit /text reads %d bytes opening %.80q, want the base's %d bytes opening %.80q", len(got), got, len(stored), stored)
		}
	})

	t.Run("past the bound either way", func(t *testing.T) {
		heading := "# " + strings.Repeat("a", 62) + "\n"
		if response := upload(t, "past.md", strings.Repeat(heading, 16_000)+"\n[![](i)](v)\n"); !apitest.RefusedTooLarge(t, response) ||
			!strings.Contains(response.Body.String(), "this change would make the document's markdown 1056007 bytes") {
			t.Fatalf("status=%d body=%.400s, want 413 CAP_EXCEEDED naming the base's 1,056,007 bytes", response.Code, response.Body.String())
		}
	})

	t.Run("linked images that fit", func(t *testing.T) {
		kept := "[![x](i.png)](https://u.com/a \"t\")\n\n[![](j.png)](https://u.com/b)\n"
		if got := testserver.DocumentMarkdown(t, handler, uploaded(t, "kept.md", kept)); got != kept {
			t.Errorf("/text reads %q, want every link kept: %q", got, kept)
		}
	})
}
