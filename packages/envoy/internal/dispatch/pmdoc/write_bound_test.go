package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestARenderingStopsPastItsLimitAlone(t *testing.T) {
	t.Parallel()
	documents := map[string]*Node{}
	for _, written := range append(corpusMarkdown(t),
		namedMarkdown{"code spans beside one with a long fence", "`a`*`b`*`c`**`d`**`e`*`f`*" + strings.Repeat("`", 401) + " " + strings.Repeat("`", 400) + "g " + strings.Repeat("`", 401) + "\n"},
		namedMarkdown{"addresses written as their text", "a@b.test\\__c@d.test_* e@f.test [www.g.test](http://www.g.test) <https://h.test>\n"},
	) {
		doc, err := ParseRendering(written.markdown)
		if err != nil {
			t.Fatalf("%s: %v", written.name, err)
		}
		documents[written.name] = doc
	}
	for name, doc := range documents {
		whole, err := Render(doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if whole == "" {
			continue
		}
		if r, err := renderDocument(doc, maxSpanCells, true, false, 2*len(whole)); err != nil || r.b.String() != whole {
			t.Errorf("%s renders %d bytes, and a limit of twice that stops it: %v", name, len(whole), err)
		}
		if _, err := renderDocument(doc, maxSpanCells, true, false, len(whole)-1); !errors.Is(err, errRenderingStopped) {
			t.Errorf("%s renders %d bytes, and a limit of one less answers %v", name, len(whole), err)
		}
	}
}

func TestAWritesRenderingStopsPastTwiceWhatItMayStore(t *testing.T) {
	t.Parallel()
	block := func(bytes int) *Node {
		return &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: strings.Repeat("0123456\n", bytes/8)}}}
	}
	document := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	ask := func(answer string) *Node {
		return &Node{Type: "ask", Attrs: Attrs{BlockID: Some("ask-1"), Block: BlockValues{"urgency": "med", "state": "answered", "answer": answer}},
			Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Question?"}}}}}
	}
	length := func(doc *Node) int {
		markdown, err := Render(doc)
		if err != nil {
			t.Fatal(err)
		}
		return len(markdown)
	}
	large := document(block(MaxDocumentBytes * 3 / 2))
	for _, test := range []struct {
		name          string
		before, after *Node
		refusal       string
	}{
		{"a new document past the bound", nil, large, ""},
		{"a new document past twice the bound", nil, document(block(2 * MaxDocumentBytes)), "more than 2097152 bytes (it was 0)"},
		{"a small document made past twice the bound", document(block(80)), document(block(2 * MaxDocumentBytes)),
			fmt.Sprintf("more than 2097152 bytes (it was %d)", length(document(block(80))))},
		{"a document past the bound made longer", large, document(block(MaxDocumentBytes * 5 / 2)), ""},
		{"a document past the bound made past twice its length", large, document(block(MaxDocumentBytes*3 + 64)),
			fmt.Sprintf("more than %d bytes (it was %d)", 2*length(large), length(large))},
		{"server state alone", document(ask("Yes.")), document(ask(strings.Repeat("Yes. ", MaxDocumentBytes/2))), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r, err := WriteOver(test.before).render(test.after, maxSpanCells, true, false)
			if test.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got, want := r.b.Len(), length(test.after); got != want {
					t.Errorf("rendered %d bytes, want %d", got, want)
				}
				return
			}
			if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), test.refusal) {
				t.Errorf("got %v, want a refusal saying %q", err, test.refusal)
			}
		})
	}
}

func TestARunIsHeldToTheLengthOfTheSpellingItKeeps(t *testing.T) {
	t.Parallel()
	doc, err := ParseRendering(strings.Repeat("a", 300) + "@b.test&#42;(*`c`*\n")
	if err != nil {
		t.Fatal(err)
	}
	whole, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	first := &renderer{}
	first.writeInlineRun(asWritten(doc).Children[0].Children, "", inlineContext{startsLine: true, paragraph: true}, runSpelling{})
	if first.err != nil || first.b.Len() <= 2*len(whole) {
		t.Fatalf("the first spelling holds %d bytes and the one kept %d (%v), want a first one more than twice as long", first.b.Len(), len(whole), first.err)
	}
	if r, err := renderDocument(doc, maxSpanCells, true, false, len(whole)); err != nil || r.b.String() != whole {
		t.Errorf("a limit of the %d bytes that are kept stops the rendering: %v", len(whole), err)
	}
	if _, err := renderDocument(doc, maxSpanCells, true, false, len(whole)-1); !errors.Is(err, errRenderingStopped) {
		t.Errorf("a limit of one byte less than the %d kept answers %v", len(whole), err)
	}
}
