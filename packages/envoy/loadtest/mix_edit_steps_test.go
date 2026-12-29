package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// largeEditTexts is a document's short version and the one that holds the given number of blocks
// more: paragraphs of one text, lists, code, tables and typed blocks, which no exact edit removes.
func largeEditTexts(blocks int) (short, long string) {
	short = "# Spec\n\nThe service reads the queue.\n"
	var b strings.Builder
	b.WriteString(short)
	for i := range blocks {
		b.WriteString("\n" + [...]string{
			"The worker waits.\n",
			fmt.Sprintf("- Read job %d.\n- Ack it.\n", i),
			fmt.Sprintf("```\njob %04d %s\n```\n", i, strings.Repeat("value ", 90)),
			fmt.Sprintf("- Keep job %d.\n", i),
			fmt.Sprintf(":::callout{#note-%d}\nJob %d is late.\n:::\n", i, i),
			fmt.Sprintf("| Job | State |\n| --- | --- |\n| %d | late |\n", i),
		}[i%6])
	}
	return short, b.String()
}

func TestAFallbackWalkHoldsEachStepToTheMostOperationsOfOneEdit(t *testing.T) {
	t.Parallel()
	short, long := largeEditTexts(838)
	vs := []mixEditVersion{{number: 2, text: long}, {number: 1, text: short}}
	walk := planEditWalk(vs)
	if walk == nil || !walk.fallback {
		t.Fatalf("UNKNOWN: the walk between the two texts is %+v, want a fallback", walk)
	}
	if len(walk.steps) < 838/40 {
		t.Fatalf("a change of 838 blocks takes %d edits, want at least %d of 40 operations", len(walk.steps), 838/40)
	}
	if walk.texts[0] != long || walk.texts[len(walk.texts)-1] != short {
		t.Error("the walk does not run from the newer version's text to the older one's")
	}
	fresh := planEditWalk(vs)
	for depth, text := range walk.texts {
		if !fresh.align(text) || fresh.depth != depth {
			t.Fatalf("a walk planned again finds the text at depth %d at %d", depth, fresh.depth)
		}
		tree, err := pmdoc.ParseRendering(text)
		if err != nil {
			t.Fatalf("the text at depth %d is no document: %v", depth, err)
		}
		if again, err := pmdoc.Render(tree); err != nil || depth > 0 && depth < len(walk.steps) && again != text {
			t.Fatalf("the text at depth %d does not render as it reads: %v", depth, err)
		}
	}
}

// The document goes from its long version to its short one and back in edits of at most 40
// operations, each of which leaves the text its walk names, byte for byte.
func TestALargeFallbackIsCarriedOverToTheDocumentsNextEdits(t *testing.T) {
	t.Parallel()
	short, long := largeEditTexts(100)
	h := writeEditHistory(t, 0, short, []map[string]any{{"op": "insert", "after": "end", "markdown": strings.TrimSpace(strings.TrimPrefix(long, short))}})
	walk := planEditWalk([]mixEditVersion{{number: 2, text: h.texts[2]}, {number: 1, text: h.texts[1]}})
	if walk == nil || !walk.fallback {
		t.Fatalf("UNKNOWN: the walk between the two texts is %+v, want a fallback", walk)
	}
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	n := len(walk.steps)
	for i := range 2 * n {
		before, _ := newestVersion(t, h.database.Pool, h.doc)
		ops := 0
		res, sent := h.replayed(t, s, uint64(i+1)).(*mixEdit).write(context.Background(), func(body any) callResult {
			req := body.(mixEditRequest)
			ops = len(req.Ops)
			status, answer := editTestCall(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "", req)
			return callResult{status: status, body: answer}
		})
		after, now := newestVersion(t, h.database.Pool, h.doc)
		if !sent || res.status != http.StatusOK || after != before+1 {
			t.Fatalf("edit %d was sent %t, answered %d %.300s and left version %d (from %d), want 200 and the next version", i+1, sent, res.status, res.body, after, before)
		}
		if ops == 0 || ops > 40 {
			t.Errorf("edit %d holds %d operations, want 1 to 40", i+1, ops)
		}
		want := walk.texts[min(i+1, 2*n-1-i)]
		if i < n {
			want = walk.texts[i+1]
		}
		if now != want {
			t.Fatalf("edit %d of %d left a text of %d bytes, want the walk's %d", i+1, 2*n, len(now), len(want))
		}
	}
	if _, now := newestVersion(t, h.database.Pool, h.doc); now != h.texts[2] {
		t.Error("the document does not end at its stored version's text, byte for byte")
	}
}
