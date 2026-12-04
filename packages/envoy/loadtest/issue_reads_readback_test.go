package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// TestTheReadbackCountsTheAsksTheWritesUploadsMake holds the read-back's count of an issue's asks
// in each state to the shape's and to the asks the writes' uploads make of its documents' ask
// blocks and set (uploadedAsks): doc-1's newest, uploaded, holds three ask blocks the capture read
// answered, resolved and of no state, which the writes leave open, so beside the shape's 1 open and
// 2 answered the stack holds 2 open, 3 answered and 6 in all, and that is no difference; a
// project's document and an empty document, which the writes do not upload, add none. Its negative
// control is the shape's counts alone, the read-back before the uploads were counted: each state
// is a difference.
func TestTheReadbackCountsTheAsksTheWritesUploadsMake(t *testing.T) {
	t.Parallel()
	answered := map[string]int{"open": 2, "answered": 3, "all": 6}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/issues/PRJA-1":
			fmt.Fprint(w, `{"key":"PRJA-1","comment_count":0,"artifacts":[{}],"children":[],"blocks":[]}`)
		case "/api/v1/issues/PRJA-1/asks":
			fmt.Fprintf(w, "[%s]", strings.TrimSuffix(strings.Repeat(`{"state":"open"},`, answered[r.URL.Query().Get("state")]), ","))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	asks := func(states ...string) []writesAsk {
		out := []writesAsk{}
		for _, state := range states {
			out = append(out, writesAsk{State: state})
		}
		return out
	}
	askBlocks := []writesBlock{{Type: "ask", Bytes: 100}, {Type: "paragraph", Bytes: 100}, {Type: "ask", Bytes: 100}, {Type: "ask", Bytes: 100}}
	writes := writesFile{Documents: []writesDocument{
		{Artifact: "doc-1", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 2, Bytes: 400, Blocks: askBlocks}, Asks: asks("answered", "resolved", "")},
		{Artifact: "doc-2", OwnerKind: "project", Owner: "PRJA", Newest: writesText{Number: 1, Bytes: 400, Blocks: askBlocks}, Asks: asks("answered", "answered", "answered")},
		{Artifact: "doc-3", OwnerKind: "issue", Owner: "PRJA-1", Newest: writesText{Number: 1}, Asks: asks("answered")},
	}}
	shapes := []seedShape{{Key: "PRJA-1", OpenAsks: 1, AnsweredAsks: 2, Artifacts: []seedArtifact{{Name: "doc-1", Filename: "doc-1.md", Kind: "doc", Primary: true, Versions: 2}}}}
	for _, row := range []struct {
		name        string
		writes      writesFile
		differences []string
	}{
		{"the shape's and the uploads' asks", writes, nil},
		{"negative control: the shape's asks alone", writesFile{}, []string{"state=open: 2 asks", "state=answered: 3 asks", "state=all: 6 asks"}},
	} {
		r := &readbackRun{api: newAPI(srv.URL, "token", 1), shapes: shapes, writes: row.writes}
		if err := r.checkIssues(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(r.differences) != len(row.differences) {
			t.Fatalf("%s: the read-back finds %q, want %d differences", row.name, r.differences, len(row.differences))
		}
		for index, want := range row.differences {
			if !strings.Contains(r.differences[index], want) {
				t.Errorf("%s: difference %d is %q, want one of %s", row.name, index, r.differences[index], want)
			}
		}
		if len(row.differences) > 0 {
			t.Logf("%s: %q", row.name, r.differences)
		}
	}
}

// TestTheReadbackHoldsADecompressedDownloadToItsBody holds the read-back's download check to a JSON
// file's download the server compresses (its response compression): Go's client asks for gzip,
// decompresses the answer and takes its Content-Length off, so the body's length alone holds the
// size, and a download of the shape's size is no difference, as one sent whole with its
// Content-Length is not. Its negative controls are a compressed download whose body is not the
// shape's size, and a download sent whole with no Content-Length (chunked), which the client did
// not decompress: each is a difference of its size.
func TestTheReadbackHoldsADecompressedDownloadToItsBody(t *testing.T) {
	pool := loopTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `create table public.artifact_versions (artifact_id uuid not null, number integer not null, content bytea)`); err != nil {
		t.Fatal(err)
	}
	const (
		compressed = "5e5e5e5e-0000-4000-8000-000000000001"
		whole      = "5e5e5e5e-0000-4000-8000-000000000002"
		short      = "5e5e5e5e-0000-4000-8000-000000000003"
		chunked    = "5e5e5e5e-0000-4000-8000-000000000004"
	)
	for _, id := range []string{compressed, whole, short, chunked} {
		if _, err := pool.Exec(ctx, `insert into public.artifact_versions values ($1, 1, null)`, id); err != nil {
			t.Fatal(err)
		}
	}
	// A JSON file of 6,809 bytes, the size of PRJC-101/file-1691's version 7 in the rehearsal.
	const size = 6809
	file := []byte(`{"words":"` + strings.Repeat("a", size-12) + `"}`)
	gzipped := func(body []byte) []byte {
		var out bytes.Buffer
		writer := gzip.NewWriter(&out)
		_, _ = writer.Write(body)
		_ = writer.Close()
		return out.Bytes()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="file-1.json"`)
		switch r.URL.Path {
		case "/api/v1/artifacts/" + compressed + "/versions/1", "/api/v1/artifacts/" + short + "/versions/1":
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				t.Errorf("the read-back's download of %s asks for no gzip", r.URL.Path)
			}
			body := file
			if strings.Contains(r.URL.Path, short) {
				body = file[:size-100]
			}
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipped(body))
		case "/api/v1/artifacts/" + whole + "/versions/1":
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			_, _ = w.Write(file)
		case "/api/v1/artifacts/" + chunked + "/versions/1":
			w.(http.Flusher).Flush()
			_, _ = w.Write(file)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	r := &readbackRun{api: newAPI(srv.URL, "token", 1), pool: pool}
	read := seedRead{Number: 1, Representation: "bytes", Mime: "application/json", Bytes: int64(len(file)), Source: "object", Served: true}
	for _, row := range []struct {
		id         string
		difference string
	}{
		{compressed, ""},
		{whole, ""},
		{short, fmt.Sprintf("%d bytes (Content-Length ), and the shape gives %d", len(file)-100, len(file))},
		{chunked, fmt.Sprintf("%d bytes (Content-Length ), and the shape gives %d", len(file), len(file))},
	} {
		r.differences = nil
		r.checkDownload(ctx, row.id, artifactRef{"issue", "PRJA-1", "file-1"}, read)
		switch {
		case row.difference == "" && len(r.differences) > 0:
			t.Errorf("the download of %s reads back as %q, want no difference", row.id, r.differences)
		case row.difference != "" && (len(r.differences) != 1 || !strings.HasSuffix(r.differences[0], row.difference)):
			t.Errorf("the download of %s reads back as %q, want the one difference %q", row.id, r.differences, row.difference)
		case row.difference != "":
			t.Logf("negative control: %s", r.differences[0])
		}
	}
}
