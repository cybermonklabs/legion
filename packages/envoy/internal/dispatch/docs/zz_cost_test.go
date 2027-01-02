//go:build testhooks

package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
)

func TestCostOfAnEdit(t *testing.T) {
	const rounds = 40
	words := strings.Repeat("word ", 200_000)
	marked := func(seed *crdt.Doc) {
		run := editedText(t, seed)
		seed.Transact(func(tx *crdt.Transaction) {
			for at := 0; at+20 < run.Len(); at += 2_000 {
				run.Format(tx, at, 10, crdt.Attributes{"link": map[string]any{"href": "https://example.com/" + strings.Repeat("l", 60)}})
				run.Format(tx, at+1_000, 10, crdt.Attributes{"strong": map[string]any{}})
			}
		})
	}
	for _, shape := range []struct {
		name, markdown string
		seed           func(*crdt.Doc)
	}{
		{"one paragraph of 1 MB", strings.TrimSpace(words) + "\n", nil},
		{"one paragraph of 50 kB in 1 MB", strings.TrimSpace(words[:50_000]) + "\n\n" + strings.Repeat(strings.TrimSpace(strings.Repeat("word ", 20))+"\n\n", 9_400) + "end\n", nil},
		{"one paragraph of 0.95 MB with 950 marks", strings.TrimSpace(words[:900_000]) + "\n", marked},
		{"10,000 paragraphs", strings.Repeat(strings.TrimSpace(strings.Repeat("word ", 20))+"\n\n", 9_900) + "end\n", nil},
		{"7,900 paragraphs with a link in each", strings.Repeat("word [word](https://example.com/a-page-of-some-length) "+strings.TrimSpace(strings.Repeat("word ", 13))+"\n\n", 7_900) + "end\n", nil},
		{"one list of 7,900 items", strings.Repeat("- "+strings.TrimSpace(strings.Repeat("word ", 23))+"\n", 7_900), nil},
	} {
		t.Run(shape.name, func(t *testing.T) {
			r := openSizeRoom(t, shape.markdown, shape.seed)
			page := r.dial(t, currentPageCapabilities)
			writer := r.writer(t, 2000)
			fragment := writer.GetXmlFragment(fragmentName)
			run := editedText(t, writer)
			paste, bold := strings.Repeat("paste ", 334)[:2_000], 0
			for _, edit := range []struct {
				name string
				make func(*crdt.Transaction)
			}{
				{"a letter", func(tx *crdt.Transaction) { run.Insert(tx, run.Len()/2, "s", nil) }},
				{"2 kB typed into a text", func(tx *crdt.Transaction) { run.Insert(tx, run.Len()/2, paste, nil) }},
				{"2 kB as a paragraph", func(tx *crdt.Transaction) {
					insertTypedParagraph(tx, fragment, 1, fmt.Sprintf("p%d", fragment.Len()), paste)
				}},
				{"bold on ten letters", func(tx *crdt.Transaction) {
					bold += 20
					run.Format(tx, bold, 10, crdt.Attributes{"strong": map[string]any{}})
				}},
			} {
				paths := &r.service.renderPaths
				blocks := paths.limitBlocks.Load()
				var took []time.Duration
				n := rounds
				if strings.HasPrefix(edit.name, "2 kB") {
					n = 8
				}
				for range n {
					update := docspeer.Transact(writer, edit.make)
					began := time.Now()
					requireSaved(t, page, edit.name, update)
					took = append(took, time.Since(began))
				}
				slices.Sort(took)
				t.Logf("COST|%s|%s|median %.1f ms|fastest %.1f ms|slowest %.1f ms|%.1f blocks measured for each", shape.name, edit.name,
					took[len(took)/2].Seconds()*1e3, took[0].Seconds()*1e3, took[len(took)-1].Seconds()*1e3, float64(paths.limitBlocks.Load()-blocks)/float64(n))
			}
		})
	}
}
