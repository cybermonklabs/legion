package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAnInputPastTheLimitsFillsTheDocumentLimitAndNoMore: each input is its head, as many whole
// units as fit, and its tail, within the limit, and a unit more would pass it.
func TestAnInputPastTheLimitsFillsTheDocumentLimitAndNoMore(t *testing.T) {
	in := elInput{Name: "t", Head: "dispatch://CORE-1", Unit: ")_", Tail: " end"}
	text := in.text(1000)
	if len(text) != 999 || !strings.HasPrefix(text, "dispatch://CORE-1)_") || !strings.HasSuffix(text, ")_ end") {
		t.Fatalf("a 1,000-byte fill is %d bytes, %q...%q; want 17 + 489 × 2 + 4 = 999", len(text), text[:20], text[len(text)-6:])
	}
	for _, input := range elOverLimitInputs {
		text := input.text(elDocumentLimit)
		if len(text) > elDocumentLimit || len(text)+len(input.Unit) <= elDocumentLimit {
			t.Errorf("%s: %d bytes, not the most whole units within %d", input.Name, len(text), elDocumentLimit)
		}
	}
}

// TestSizesTakeOnlyDocumentsWithinTheLimit: -sizes refuses a size of no bytes, one past the
// document limit and a word, and keeps the order of the sizes it takes.
func TestSizesTakeOnlyDocumentsWithinTheLimit(t *testing.T) {
	sizes, err := elSizes("1048576, 4096")
	if err != nil || len(sizes) != 2 || sizes[0] != 1048576 || sizes[1] != 4096 {
		t.Fatalf("elSizes(1048576, 4096) = %v, %v", sizes, err)
	}
	for _, bad := range []string{"0", "1048577", "big", ""} {
		if _, err := elSizes(bad); err == nil {
			t.Errorf("elSizes(%q) took it", bad)
		}
	}
}

// TestASummaryTakesNearestRankPercentilesAndLeavesAMissingCPUOut: ten samples of 10 to 100 ms
// give a p50 of 50, a p90 of 90 and a p95 and p99 of 100; a sample whose CPU was not read is
// counted and left out of the mean.
func TestASummaryTakesNearestRankPercentilesAndLeavesAMissingCPUOut(t *testing.T) {
	var records []elRecord
	for i := 10; i >= 1; i-- {
		cpu := float64(i * 2)
		rec := elRecord{Op: "upload", Doc: "d", Bytes: 7, Status: 201, ElapsedMs: float64(i * 10), CPUMs: &cpu}
		if i == 1 {
			rec.CPUMs = nil
		}
		records = append(records, rec)
	}
	records = append(records, elRecord{Op: "text read", Doc: "d", Status: 0, Note: "refused", ElapsedMs: 3})
	got := elSummarize(records)
	if len(got) != 2 {
		t.Fatalf("%d summaries, want one per request kind: %+v", len(got), got)
	}
	s := got[0]
	if s.N != 10 || s.ElapsedP50 != 50 || s.ElapsedP90 != 90 || s.ElapsedP95 != 100 || s.ElapsedP99 != 100 || s.ElapsedMax != 100 {
		t.Errorf("upload: n %d, p50 %v, p90 %v, p95 %v, p99 %v, max %v; want 10, 50, 90, 100, 100, 100",
			s.N, s.ElapsedP50, s.ElapsedP90, s.ElapsedP95, s.ElapsedP99, s.ElapsedMax)
	}
	if s.SamplesWithNoCPU != 1 || s.CPUMean == nil || *s.CPUMean != 12 || *s.CPUMax != 20 {
		t.Errorf("upload CPU: mean %v, max %v, missing %d; want 12 (4 to 20 by 2), 20 and 1", elFloat(s.CPUMean), elFloat(s.CPUMax), s.SamplesWithNoCPU)
	}
	if got[1].Statuses["no answer"] != 1 || got[1].CPUMean != nil {
		t.Errorf("text read: answers %v, CPU %v; want one with no answer and no CPU", got[1].Statuses, elFloat(got[1].CPUMean))
	}
}

// TestAGeneratedDocumentIsExactlyItsSize: the generator's document of a size is exactly that many
// bytes, at the document limit, at a size of production's largest documents that is not a round
// number, and at a small size.
func TestAGeneratedDocumentIsExactlyItsSize(t *testing.T) {
	for _, size := range []int{elDocumentLimit, 1048483, 60000} {
		text, err := elGenerate(size, 0)
		if err != nil {
			t.Fatalf("%d: %v", size, err)
		}
		if len(text) != size {
			t.Errorf("%d: the document is %d bytes", size, len(text))
		}
		if _, ok := currentRevision(text); !ok {
			t.Errorf("%d: the document holds no revision token", size)
		}
	}
}

// TestEachSampleUploadsTheDocumentAtExactlyItsSize: each sample uploads over what the sample before
// left - its agent edit's revision and a browser marker 17 bytes long - and every upload is exactly
// the document's size, the sample where the token passes from r9 to r10 among them, and so is the
// document each agent edit leaves.
func TestEachSampleUploadsTheDocumentAtExactlyItsSize(t *testing.T) {
	const size = 1048569
	g, err := newElGenerator(size)
	if err != nil {
		t.Fatal(err)
	}
	readBack, err := g.text(0)
	if err != nil {
		t.Fatal(err)
	}
	const marker = " lgx000000000001x"
	for sample, want := range []int{2, 4, 6, 8, 10, 12} {
		upload, rev, err := elSampleUpload(g, readBack)
		if err != nil {
			t.Fatalf("sample %d: %v", sample+1, err)
		}
		got, ok := currentRevision(upload)
		if len(upload) != size || rev != want || !ok || got != want || strings.Contains(upload, marker) {
			t.Fatalf("sample %d uploads %d bytes at revision %d (token r%d, %t), marker kept %t; want %d bytes at r%d with no marker",
				sample+1, len(upload), rev, got, ok, strings.Contains(upload, marker), size, want)
		}
		edited := strings.Replace(upload, revisionToken(rev), revisionToken(rev+1), 1)
		if len(edited) != size {
			t.Fatalf("sample %d's agent edit, r%d to r%d, leaves %d bytes; want %d", sample+1, rev, rev+1, len(edited), size)
		}
		readBack = strings.Replace(edited, " the ", marker+" the ", 1)
		if len(readBack) != size+len(marker) {
			t.Fatalf("the read-back of sample %d holds no marker", sample+1)
		}
	}
}

// TestEachDocumentOfARepeatedSizeHasANameAndARowOfItsOwn: production's three documents of 1,048,537
// bytes are three documents, each with its own summary rows.
func TestEachDocumentOfARepeatedSizeHasANameAndARowOfItsOwn(t *testing.T) {
	names := elDocumentNames([]int{1048569, 1048537, 1048537, 1048537, 1048496})
	want := []string{"spec-1048569", "spec-1048537", "spec-1048537-2", "spec-1048537-3", "spec-1048496"}
	if !slices.Equal(names, want) {
		t.Fatalf("names %q; want %q", names, want)
	}
	var records []elRecord
	for _, name := range names[1:4] {
		records = append(records, elRecord{Op: "upload", Doc: name, Bytes: 1048537, Status: 201, ElapsedMs: 100})
	}
	rows := elSummarize(records)
	if len(rows) != 3 || rows[0].Doc != "spec-1048537" || rows[1].Doc != "spec-1048537-2" || rows[2].Doc != "spec-1048537-3" {
		t.Fatalf("%d upload rows %+v; want one for each of the three documents", len(rows), rows)
	}
}

// TestARefusedWriteIsAFailureAndNoTime: an upload the server refuses, an edit with no answer and an
// upload that stored another size count in their rows, the refusal and the lost answer in no time,
// and the run names both rows.
func TestARefusedWriteIsAFailureAndNoTime(t *testing.T) {
	stored, off := 1048569, 1048586
	records := []elRecord{
		{Op: "upload", Doc: "spec-1048569", Bytes: 1048569, Status: 201, ElapsedMs: 100, StoredBytes: &stored},
		{Op: "upload", Doc: "spec-1048569", Bytes: 1048569, Status: 413, Code: "CAP_EXCEEDED", ElapsedMs: 5},
		{Op: "upload", Doc: "spec-1048569", Bytes: 1048569, Status: 201, ElapsedMs: 120, StoredBytes: &off},
		{Op: "agent edit", Doc: "spec-1048569", Bytes: 1048569, ElapsedMs: 3, Note: "connection reset"},
		{Op: "agent edit", Doc: "spec-1048569", Bytes: 1048569, Status: 200, ElapsedMs: 40},
	}
	rows := elSummarize(records)
	upload, edit := rows[0], rows[1]
	if upload.N != 3 || upload.Failures != 1 || upload.OffSize != 1 || upload.ElapsedP50 != 100 || upload.ElapsedMax != 120 {
		t.Errorf("upload: n %d, failures %d, off size %d, p50 %v, max %v; want 3, 1, 1, 100 and 120",
			upload.N, upload.Failures, upload.OffSize, upload.ElapsedP50, upload.ElapsedMax)
	}
	if edit.Failures != 1 || edit.ElapsedP50 != 40 || edit.Statuses["no answer"] != 1 {
		t.Errorf("agent edit: failures %d, p50 %v, answers %v; want 1, 40 and one with no answer", edit.Failures, edit.ElapsedP50, edit.Statuses)
	}
	if amiss := elDocumentRowsAmiss(rows); len(amiss) != 2 {
		t.Errorf("the run names %q; want the upload's and the edit's rows", amiss)
	}
	if amiss := elDocumentRowsAmiss(elSummarize(records[4:])); len(amiss) != 0 {
		t.Errorf("a row with no failure is named: %q", amiss)
	}
}

// TestAMarkerTypedOverProseKeepsTheDocumentsSize: the settlement's browser update types its marker
// over as many characters of prose, so the document's Markdown keeps its byte length and holds the
// marker.
func TestAMarkerTypedOverProseKeepsTheDocumentsSize(t *testing.T) {
	const size = 60000
	markdown, err := elGenerate(size, 3)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(proofFragment)
	doc.GetMap("marks")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	if got := render(t, doc); got != markdown {
		t.Fatalf("the document reads back as %d bytes, not the %d it was written from", len(got), len(markdown))
	}
	const marker = " lgx000000000007x"
	if elTypeMarker(doc, marker) == nil {
		t.Fatal("no update")
	}
	written := render(t, doc)
	if len(written) != size || !strings.Contains(written, marker) || !strings.Contains(written, "\n\nRevision token r3\n\n") {
		t.Fatalf("after the marker the document is %d bytes, holds the marker %t and r3 %t; want %d, true and true",
			len(written), strings.Contains(written, marker), strings.Contains(written, "Revision token r3"), size)
	}
}

// TestAControlReadsBackTheDocumentItsUploadNames: an upload answers its document under artifact,
// as POST /api/v1/issues/{key}/artifacts does, and the control reads that document's text back
// as the server stored it.
func TestAControlReadsBackTheDocumentItsUploadNames(t *testing.T) {
	stored := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		const text = "/text"
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/issues/ELM-1/artifacts":
			var body struct {
				Name    string `json:"name"`
				Content string `json:"content"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			id := "a-" + body.Name
			stored[id] = strings.ReplaceAll(body.Content, "*emphasis*", "_emphasis_")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"artifact":{"id":%q,"issue_key":"ELM-1","project":"ELM"},"version":{"number":1}}`, id)
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/artifacts/") && strings.HasSuffix(req.URL.Path, text):
			markdown, ok := stored[strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/api/v1/artifacts/"), text)]
			if !ok {
				http.NotFound(w, req)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"markdown": markdown, "token": "t-1"})
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	r := &elRun{base: server.URL, client: server.Client(), pid: os.Getpid(), lg: log.New(io.Discard, "", 0)}
	write, read, text := r.control(context.Background(), "ELM-1", "control-01.md", elDocument{Name: "links", Issue: "ELM-1"}, 1)
	if write.Status != http.StatusCreated || read.Status != http.StatusOK {
		t.Fatalf("control write %d, read %d; want 201 and 200", write.Status, read.Status)
	}
	if text != "Control: **strong** and _emphasis_.\n" {
		t.Errorf("control read back %q; want the stored text", text)
	}
}
