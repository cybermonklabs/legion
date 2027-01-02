//go:build testhooks

package docs

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
)

func TestGrowthBeyondItsBytes(t *testing.T) {
	t.Parallel()
	quotes := func(tx *crdt.Transaction, fragment *crdt.YXmlFragment, depth int) *crdt.YXmlElement {
		outer := crdt.NewYXmlElement("blockquote")
		fragment.InsertElement(tx, 0, outer)
		for range depth - 1 {
			inner := crdt.NewYXmlElement("blockquote")
			outer.InsertElement(tx, 0, inner)
			outer = inner
		}
		return outer
	}
	code := func(tx *crdt.Transaction, parent *crdt.YXmlElement, text string) {
		block, run := crdt.NewYXmlElement("code_block"), crdt.NewYXmlText()
		parent.InsertElement(tx, 0, block)
		block.InsertText(tx, 0, run)
		run.Insert(tx, 0, text, nil)
	}
	address := "https://example.com/" + strings.Repeat("l", 400_000)
	for _, row := range []struct {
		name  string
		start int
		first func(*testing.T, *crdt.Doc) []byte
		edit  func(*testing.T, *crdt.Doc) []byte
	}{
		{"500,000 stars", 300_000, nil, func(t *testing.T, d *crdt.Doc) []byte {
			return insertedText(t, d, strings.Repeat("*", 500_000), nil)
		}},
		{"a code block of 300,000 lines in 20 quotes", 10_000, nil, func(t *testing.T, d *crdt.Doc) []byte {
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				code(tx, quotes(tx, d.GetXmlFragment(fragmentName), 20), strings.Repeat("\n", 300_000))
			})
		}},
		{"300,000 lines in a code block that stands in 20 quotes", 10_000, func(t *testing.T, d *crdt.Doc) []byte {
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				code(tx, quotes(tx, d.GetXmlFragment(fragmentName), 20), "code")
			})
		}, func(t *testing.T, d *crdt.Doc) []byte {
			block := elementOfType(t, d.GetXmlFragment(fragmentName), "code_block")
			run := block.Children()[0].(*crdt.YXmlText)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { run.Insert(tx, 2, strings.Repeat("\n", 300_000), nil) })
		}},
		{"20,000 paragraphs in 20 quotes", 10_000, nil, func(t *testing.T, d *crdt.Doc) []byte {
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				quote := quotes(tx, d.GetXmlFragment(fragmentName), 20)
				for range 20_000 {
					quote.InsertElement(tx, 0, crdt.NewYXmlElement("paragraph"))
				}
			})
		}},
		{"a pasted link with ten small links of another key in it", 10_000, nil, func(t *testing.T, d *crdt.Doc) []byte {
			fragment := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				paragraph, run := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
				fragment.InsertElement(tx, 0, paragraph)
				paragraph.InsertText(tx, 0, run)
				run.Insert(tx, 0, strings.Repeat("ab", 10), crdt.Attributes{"link": map[string]any{"href": address}})
				for at := range 10 {
					run.Format(tx, 2*at, 1, crdt.Attributes{"link--abcdefgh": map[string]any{"href": "https://example.com"}})
				}
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			state := stateOfText(t, textOfBytes("", row.start))
			live, judge := liveSizeJudge(t, state)
			if row.first != nil {
				if err := applyFromPage(t, live, judge, row.first(t, copyPageDocument(t, state, 1300))); err != nil {
					t.Fatal(err)
				}
			}
			before := judge.textBytes()
			edit := row.edit(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 1301))
			err := applyFromPage(t, live, judge, edit)
			t.Logf("READ|%s|text %d before|edit of %d bytes|text %d after|renders %t|error %.160v", row.name, before, len(edit), judge.textBytes(), judge.rendering != nil, err)
		})
	}
}
