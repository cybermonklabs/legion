//go:build cgo

package mdengine

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"
)

// codeSpanDocument is one paragraph of adjacent inline-code texts: first, spans one-letter texts
// under inline code with strong over every other one, then tail under inline code. A strong
// boundary keeps the text nodes separate, so the serializer writes many spans beside a long tail.
func codeSpanDocument(t *testing.T, first string, spans int, tail string) json.RawMessage {
	t.Helper()
	var content []any
	if first != "" {
		content = append(content, map[string]any{"type": "text", "text": first, "marks": []any{map[string]any{"type": "inlineCode"}}})
	}
	for index := range spans {
		marks := []any{map[string]any{"type": "inlineCode"}}
		if index%2 == 0 {
			marks = append(marks, map[string]any{"type": "strong"})
		}
		content = append(content, map[string]any{"type": "text", "text": "a", "marks": marks})
	}
	content = append(content, map[string]any{"type": "text", "text": tail, "marks": []any{map[string]any{"type": "inlineCode"}}})
	doc, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": content}}})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// Each inline-code span's fence depends on its own text, never the text of a span that follows:
// 200,000 backticks at the end cannot make the earlier spans' fences grow. A bounded write of the
// tree returns the same bytes as the unbounded one, within one document's size, and the next call
// is served.
func TestCodeSpanFencesDoNotReadTheTextOfLaterSpans(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1, HeapLimit: 96 << 20}, f.Schema)
	doc := codeSpanDocument(t, "  ", 38, strings.Repeat("`", 200_000))
	want, err := engine.Write(context.Background(), doc)
	if err != nil {
		t.Fatal(err)
	}
	const documentBytes = 1 << 20
	if len(want.Markdown) > documentBytes {
		t.Fatalf("the tree writes %d bytes, want at most %d", len(want.Markdown), documentBytes)
	}
	got, err := engine.WriteWithin(context.Background(), doc, WriteLimits{Ceiling: documentBytes * 9 / 4, Cap: documentBytes})
	if err != nil || got.Markdown != want.Markdown {
		t.Fatalf("the bounded write = %d bytes, %v; want the unbounded write's %d bytes", len(got.Markdown), err, len(want.Markdown))
	}
	t.Logf("40 code texts ending in 200,000 backticks write %d bytes", len(got.Markdown))
	expectFirstCall(t, engine, f)
}

// Code spans do not copy the text of the ones after them while choosing their fences. The long
// tail dominates the input, so four times the spans adds only their own work: the least CPU time
// of three writes at 2,000 spans is at most three times the 500-span time plus 50 ms, both writes
// take at most eight seconds of wall time, and their Go allocations stay under 64 input bytes per
// input byte plus 8 MiB. The isolate's heap is held to 96 MiB throughout: a write passing it fails
// rather than measuring only the small Go half. Not parallel: Go's process allocation count must
// contain no other test's writes.
func TestManyCodeSpansBeforeALongTailStayWithinLinearWriteBounds(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1, HeapLimit: 96 << 20}, f.Schema)
	expectFirstCall(t, engine, f)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var small time.Duration
	for _, spans := range []int{500, 2_000} {
		doc := codeSpanDocument(t, "", spans, strings.Repeat("a", 700_000))
		least := time.Duration(1<<63 - 1)
		for run := range 3 {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			cpu := threadCPUTime()
			wall := time.Now()
			written, err := engine.WriteWithin(context.Background(), doc, WriteLimits{Ceiling: 9 << 18, Cap: 1 << 20})
			elapsed, spent := time.Since(wall), cpu()
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("%d spans, run %d: %v", spans, run, err)
			}
			if len(written.Markdown) > 1<<20 {
				t.Fatalf("%d spans write %d bytes, want a fitting document", spans, len(written.Markdown))
			}
			allocated, bound := after.TotalAlloc-before.TotalAlloc, uint64(64*len(doc)+8<<20)
			if elapsed > 8*time.Second || allocated > bound {
				t.Fatalf("%d spans, run %d: wall %v (at most 8s), Go allocation %d (at most %d), CPU %v", spans, run, elapsed, allocated, bound, spent)
			}
			if spent < least {
				least = spent
			}
			t.Logf("%d spans, run %d: %d input bytes, %d written bytes, CPU %v, wall %v, Go allocation %d bytes; isolate heap limit 96 MiB", spans, run, len(doc), len(written.Markdown), spent, elapsed, allocated)
		}
		if small == 0 {
			small = least
		} else if limit := 3*small + 50*time.Millisecond; least > limit {
			t.Fatalf("four times the spans before the same tail takes %v CPU, above 3 times %v plus 50ms (%v)", least, small, limit)
		}
	}
}
