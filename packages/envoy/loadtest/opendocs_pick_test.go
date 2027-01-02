package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
)

// The pick gives each document of a row an id of -docs within the row's size tolerance, and where
// those run short, the ids of -fallback in their order, whatever their size, each id once and none
// -docs gave already; it reads each fallback document's stored size for the report and names how
// each document was picked. Without -fallback, the same short rows refuse the drive, naming them;
// with too few fallback ids left, the drive refuses too.
func TestTheOpenDocumentsPickFallsBackToTheListedDocumentsWhereTheSizeMatchRunsShort(t *testing.T) {
	t.Parallel()
	sizes := map[string]int64{"small-a": 1000, "small-b": 1010, "big-near": 90000, "mention-1": 4321, "mention-2": 77, "mention-3": 50}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/artifacts/"), "/versions")
		size, ok := sizes[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(listPage[openDocsArtifactVersion]{Items: []openDocsArtifactVersion{{Number: 1, CreatedAt: "2026-12-01T00:00:00Z", Size: size}}, Total: new(1)})
	}))
	t.Cleanup(server.Close)
	drive := func(fallback ...string) (*openDocsDrive, error) {
		dr := &openDocsDrive{api: newAPI(server.URL, "token", 4), docsFile: "candidates.txt", out: t.TempDir(), multiple: 2,
			rows: []openDocsMixRow{{Bytes: 1000, Sockets: 1}, {Bytes: 50000, Sockets: 2}}, stderr: io.Discard,
			report: openDocsReport{Documents: []openDocsReportDocument{}}}
		if fallback != nil {
			dr.fallbackFile, dr.fallback = "mentions.txt", fallback
		}
		for range dr.multiple {
			for r, row := range dr.rows {
				dr.docs = append(dr.docs, &openDocsDocument{row: r, target: row.Bytes, sockets: row.Sockets})
			}
		}
		return dr, dr.pick(context.Background(), []string{"small-a", "small-b", "big-near"})
	}

	dr, err := drive("small-a", "mention-1", "mention-2", "mention-3")
	if err != nil {
		t.Fatalf("the pick with a fallback list: %v", err)
	}
	type picked struct {
		row    int
		id     string
		stored int64
		pick   string
	}
	var got []picked
	for _, doc := range dr.docs {
		if doc.stored == nil {
			t.Fatalf("document of row %d (%s) has no stored size read", doc.row, doc.id)
		}
		got = append(got, picked{doc.row, doc.id, *doc.stored, doc.pick})
	}
	want := []picked{
		{0, "small-a", 1000, openDocsPickSize}, {1, "mention-1", 4321, openDocsPickFallback},
		{0, "small-b", 1010, openDocsPickSize}, {1, "mention-2", 77, openDocsPickFallback},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pick gave %+v, want the two small documents by size and the big rows the fallback's first ids -docs did not give: %+v", got, want)
	}
	if err := dr.write(); err != nil {
		t.Fatalf("write the report: %v", err)
	}
	var picks []string
	for _, doc := range dr.report.Documents {
		picks = append(picks, doc.Pick)
	}
	if !slices.Equal(picks, []string{openDocsPickSize, openDocsPickFallback, openDocsPickSize, openDocsPickFallback}) {
		t.Errorf("the report names the picks %q, want size, fallback, size, fallback", picks)
	}

	if _, err := drive(); err == nil || !strings.Contains(err.Error(), "row 1 (50000 bytes): none for 2 of 2 copies") {
		t.Errorf("the pick with no fallback list: %v, want a refusal naming the big row short", err)
	}
	if _, err := drive("small-a", "mention-1"); err == nil || !strings.Contains(err.Error(), "-fallback mentions.txt has too few ids left") ||
		!strings.Contains(err.Error(), "row 1 (50000 bytes): none for 1 of 2 copies") {
		t.Errorf("the pick with one fallback id left for two documents: %v, want a refusal naming the row and the fallback list", err)
	}
}

// A document the lists hold that was deleted and restored stands at a count of deletes above 0, and
// Dispatch admits a socket to it only from a page with the document-delete capability that sends
// that count. The drive reads each picked document's count from its text read and dials the
// restored document's sockets with both; a document never deleted is dialed too.
func TestTheOpenDocumentsDriveDialsARestoredDocumentAtItsCountOfDeletes(t *testing.T) {
	t.Parallel()
	sizes := map[string]int64{"restored": 1000, "never-deleted": 2000}
	deletes := map[string]int64{"restored": 2, "never-deleted": 0}
	var mu sync.Mutex
	dialed := map[string][]url.Values{}
	var upgrader gws.Upgrader
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch id := strings.TrimPrefix(r.URL.Path, "/ws/doc/"); {
		case id != r.URL.Path:
			mu.Lock()
			dialed[id] = append(dialed[id], r.URL.Query())
			mu.Unlock()
			if c, err := upgrader.Upgrade(w, r, nil); err == nil {
				_ = c.Close()
			}
		case strings.HasSuffix(r.URL.Path, "/text"):
			count, ok := deletes[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/artifacts/"), "/text")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"delete_count": count, "markdown": "# A document\n", "token": "t", "unsettled": false, "version": 1})
		default:
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/artifacts/"), "/versions")
			size, ok := sizes[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(listPage[openDocsArtifactVersion]{Items: []openDocsArtifactVersion{{Number: 1, CreatedAt: "2026-12-01T00:00:00Z", Size: size}}, Total: new(1)})
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	files := map[string]string{
		"mix.json":  `{"peak": {"documents": 2, "sockets": 2, "at": "2026-11-30T12:00:00Z"}, "rows": [{"bytes": 1000, "sockets": 1}, {"bytes": 2000, "sockets": 1}]}`,
		"docs.txt":  "restored\nnever-deleted\n",
		"token.txt": "token\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-url", server.URL, "-multiple", "1", "-mix", filepath.Join(dir, "mix.json"), "-docs", filepath.Join(dir, "docs.txt"),
		"-token-file", filepath.Join(dir, "token.txt"), "-out", dir, "-warmup", "0s", "-duration", "1ms", "-updates-per-minute", "0"}
	if err := openDocsDriveRunWith(t.Context(), args, openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard}); err != nil {
		t.Fatalf("the drive over two listed documents, one restored: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed["never-deleted"]) == 0 {
		t.Errorf("the drive never dialed the document never deleted; it dialed %v", dialed)
	}
	if len(dialed["restored"]) == 0 {
		t.Fatalf("the drive never dialed the restored document; it dialed %v", dialed)
	}
	for _, query := range dialed["restored"] {
		if query.Get("delete_count") != "2" || !slices.Contains(strings.Split(query.Get("web_capabilities"), ","), "document-delete") {
			t.Errorf("the drive dialed the restored document, deleted twice, with the query %v; want delete_count 2 and web_capabilities holding document-delete", query)
		}
	}
}
