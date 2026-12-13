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
	"strings"
	"testing"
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
		text, err := elGenerate(size)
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
