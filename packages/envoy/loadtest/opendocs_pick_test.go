package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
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
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/artifacts/")
		size, ok := sizes[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(openDocsArtifactResponse{ID: id, Versions: []openDocsArtifactVersion{{Number: 1, CreatedAt: "2026-12-01T00:00:00Z", Size: size}}})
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
