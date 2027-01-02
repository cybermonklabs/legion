package pmdoc

import (
	"bytes"
	"io"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"
)

func writtenTokenOf(t *testing.T, tree *Node) []byte {
	t.Helper()
	var written bytes.Buffer
	if err := tree.WriteToken(&written); err != nil {
		t.Fatalf("write the token: %v", err)
	}
	return written.Bytes()
}

func tokenOfText(text string) *Node {
	return &Node{Type: "doc", Children: []*Node{
		{Type: "code_block", Children: []*Node{{Type: "text", Text: text}}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "After."}}},
	}}
}

func TestATokenWrittenInPiecesIsTheEncodedToken(t *testing.T) {
	t.Parallel()
	for name, repeated := range map[string]string{
		"one byte a rune": "a", "four bytes a rune": "\U0001f600", "escaped runes": "\u2028<", "bytes that are no text": "\x80",
		"a rune cut short": "\xf0\x9f\x98",
	} {
		for shift := range 4 {
			tree := tokenOfText(strings.Repeat("x", shift) + strings.Repeat(repeated, 3*tokenPiece/len(repeated)))
			want, err := EncodeTokenJSON(tree, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := writtenTokenOf(t, tree); !bytes.Equal(got, want) {
				t.Errorf("%s after %d bytes: %d bytes are written, want the %d bytes of the encoded token", name, shift, len(got), len(want))
			}
		}
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestWritingATokenAllocatesNoCopyOfTheDocument(t *testing.T) {
	doc, size := synthDoc(), 0
	for size < 1<<20 {
		text := strings.Repeat("A paragraph of some words, as people write them. ", 20) + "End."
		doc.Children, size = append(doc.Children, paragraph(text)), size+len(text)+len("\n\n")
	}
	EnsureBlockIDs(doc)
	tree := validOf(t, doc)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := tree.WriteToken(io.Discard)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if allocated, most := after.TotalAlloc-before.TotalAlloc, uint64(4*tokenPiece); allocated > most {
		t.Errorf("the token of a document of %d bytes allocates %d bytes, want at most %d", size, allocated, most)
	}
}

func TestSameTokenAnswersAsTheEncodedTokensDo(t *testing.T) {
	t.Parallel()
	differ, agree := 0, 0
	compare := func(name string, left, right *Node) bool {
		t.Helper()
		one, oneErr := EncodeTokenJSON(left, nil)
		other, otherErr := EncodeTokenJSON(right, nil)
		if oneErr != nil || otherErr != nil {
			t.Fatalf("%s: encode the tokens: %v, %v", name, oneErr, otherErr)
		}
		want := bytes.Equal(one, other)
		for _, pair := range [][2]*Node{{left, right}, {right, left}} {
			if got, err := SameToken(pair[0], pair[1]); err != nil || got != want {
				t.Errorf("%s: SameToken = %t, %v, want %t", name, got, err, want)
			}
		}
		return want
	}
	for index, fixture := range loadFixtures(t) {
		doc, err := FromJSON(fixture.PMJSON)
		if err != nil {
			t.Fatal(err)
		}
		rng, texts := rand.New(rand.NewPCG(7430, uint64(index))), insertionsFor(doc)
		for at, block := range doc.Children {
			for _, kind := range mutationKinds {
				changed := cloneNode(block)
				mutate(changed, kind, rng, texts)
				next := replaceBlocks(doc, map[int]*Node{at: changed})
				if next.Validate() != nil {
					continue
				}
				if compare(fixture.Name+" "+kind, doc, next) {
					agree++
				} else {
					differ++
				}
			}
		}
	}
	if differ < 1000 || agree < 100 {
		t.Errorf("%d pairs have two tokens and %d have one, want at least 1000 and 100", differ, agree)
	}
}

func TestSameTokenLeavesOutWhatNoTokenHolds(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	strong, emphasis := Mark{Type: "strong"}, Mark{Type: "emphasis"}
	named := paragraph(text("Alpha"))
	named.SetID("b1")
	ask := func(state string) *Node {
		return &Node{Type: "ask", Attrs: Attrs{BlockID: Some("q1"), Block: BlockValues{"urgency": "med", "state": state}}, Children: []*Node{paragraph(text("Ship?"))}}
	}
	carried := func(value any) *Node {
		return &Node{Type: "paragraph", Attrs: decodeNodeAttrs("paragraph", map[string]any{"future": value}, false, false), Children: []*Node{text("Alpha")}}
	}
	for _, test := range []struct {
		name        string
		left, right *Node
		same        bool
	}{
		{"another block id", doc(paragraph(text("Alpha"))), doc(named), true},
		{"another state of an ask", doc(ask("open")), doc(ask("answered")), true},
		{"marks in another order", doc(paragraph(text("Alpha", strong, emphasis))), doc(paragraph(text("Alpha", emphasis, strong))), true},
		{"a number of another type", doc(carried(int64(2))), doc(carried(2.0)), true},
		{"no value in place of an unset one", doc(carried(nil)), doc(paragraph(text("Alpha"))), true},
		{"a text in two parts", doc(paragraph(text("Alpha"))), doc(paragraph(text("Al"), text("pha"))), false},
		{"a byte that no text holds", doc(paragraph(text("a\xff"))), doc(paragraph(text("a\ufffd"))), true},
		{"another word", doc(paragraph(text("Alpha"))), doc(paragraph(text("Bravo"))), false},
		{"another mark", doc(paragraph(text("Alpha", strong))), doc(paragraph(text("Alpha", emphasis))), false},
		{"blocks in another order", doc(paragraph(text("Alpha")), paragraph(text("Bravo"))), doc(paragraph(text("Bravo")), paragraph(text("Alpha"))), false},
		{"a block more", doc(paragraph(text("Alpha"))), doc(paragraph(text("Alpha")), paragraph(text("Alpha"))), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got, err := SameToken(test.left, test.right); err != nil || got != test.same {
				t.Errorf("SameToken = %t, %v, want %t", got, err, test.same)
			}
			if encoded := bytes.Equal(writtenTokenOf(t, test.left), writtenTokenOf(t, test.right)); encoded != test.same {
				t.Errorf("the encoded tokens are equal: %t, want %t", encoded, test.same)
			}
		})
	}
}
