package main

import (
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

// TestAGeneratedDocumentStaysWithinItsSize: the generator's document of a size is at most that
// size and within 2% (or 4,096 bytes) under it, at the document limit and at a small size.
func TestAGeneratedDocumentStaysWithinItsSize(t *testing.T) {
	for _, size := range []int{elDocumentLimit, 60000} {
		text, err := elGenerate(size)
		if err != nil {
			t.Fatalf("%d: %v", size, err)
		}
		if len(text) > size || len(text) < size-max(size/50, 4096) {
			t.Errorf("%d: the document is %d bytes", size, len(text))
		}
		if _, ok := currentRevision(text); !ok {
			t.Errorf("%d: the document holds no revision token", size)
		}
	}
}
