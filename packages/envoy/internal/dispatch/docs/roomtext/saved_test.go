package roomtext_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomtext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const nested = document + "\n> Quoted\n>\n> 1. one\n>\n>    more of one\n> 2. two\n\nWords[^a]\n\n[^a]: A note.\n\n" +
	":::ask{#ask}\nWhich one?\n\n- This\n- That\n:::\n\nEnd\n"

func empty(id string) *pmdoc.Node {
	paragraph := &pmdoc.Node{Type: "paragraph"}
	paragraph.SetID(id)
	return paragraph
}

func savedAs(text *roomtext.Text, blocks []*pmdoc.Node, same bool) *roomtext.Text {
	return roomtext.Saved(text.Document.Markdown, text.Document.Writer, text.Document.Schema, standFor(blocks), same)
}

func made(t *testing.T, codec doctext.Codec, from *roomtext.Text, position uint64, now []*pmdoc.Node) (text *roomtext.Text, written string, read int) {
	t.Helper()
	var asks asked
	text, err := roomtext.Behind(from, standFor(now)).Make(t.Context(), asks.of(codec), position, now)
	if err != nil {
		t.Fatalf("make the text at change %d: %v", position, err)
	}
	return text, asks.written(), len(asks.pieces)
}

func assertReadsAs(t *testing.T, text *roomtext.Text, blocks []*pmdoc.Node) {
	t.Helper()
	whole := textOf(t, doctext.Go(), 0, blocks)
	if !roomtext.SameContent(standFor(blocksOf(t, text.Document.Markdown, "read")), standFor(blocksOf(t, whole.Document.Markdown, "read"))) {
		t.Errorf("the text is\n%s\nand reads otherwise than the document written whole:\n%s", text.Document.Markdown, whole.Document.Markdown)
	}
}

func TestASavedTextIsReadOnceAndWritesNothing(t *testing.T) {
	t.Parallel()
	codecs := map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()}
	trees := map[string]func(blocks []*pmdoc.Node) []*pmdoc.Node{
		"each kind of block": func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocks },
		"empty paragraphs": func(blocks []*pmdoc.Node) []*pmdoc.Node {
			return slices.Concat([]*pmdoc.Node{empty("e1"), empty("e2")}, blocks[:2], []*pmdoc.Node{empty("e3")}, blocks[2:], []*pmdoc.Node{empty("e4"), empty("e5")})
		},
		"one empty paragraph":    func([]*pmdoc.Node) []*pmdoc.Node { return []*pmdoc.Node{empty("e1")} },
		"two empty paragraphs":   func([]*pmdoc.Node) []*pmdoc.Node { return []*pmdoc.Node{empty("e1"), empty("e2")} },
		"blocks without an id":   func(blocks []*pmdoc.Node) []*pmdoc.Node { blocks[3].Children[0].Children[1].SetID(""); return blocks },
		"a rule and a paragraph": func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocksOf(t, "***\n\nafter\n", "r") },
	}
	for writer, wrote := range codecs {
		for reader, codec := range codecs {
			for name, tree := range trees {
				for _, same := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s, written by %s, read by %s, same %v", name, writer, reader, same), func(t *testing.T) {
						t.Parallel()
						now := tree(blocksOf(t, nested, "b"))
						text := textOf(t, new(asked).of(wrote), 3, now)
						saved := savedAs(text, now, same)
						if step := roomtext.Behind(saved, standFor(now)); !step.Reads() || step.Whole() || step.Current() {
							t.Fatalf("the step reads %v, is whole %v and current %v, want a step that reads", step.Reads(), step.Whole(), step.Current())
						}
						got, written, read := made(t, codec, saved, 0, now)
						if written != "" || read != 1 {
							t.Errorf("the codec wrote %q and read %d pieces, want nothing and one", written, read)
						}
						if got.Whole || got.Document.Writer != wrote.Writer() || !got.Document.Layout.Reading().Known() {
							t.Errorf("the text is whole %v, by writer %d, and known to read back %v", got.Whole, got.Document.Writer, got.Document.Layout.Reading().Known())
						}
						got.Document.Layout = got.Document.Layout.WithReading(text.Document.Layout.Reading())
						assertSameText(t, got, text)
						if again := roomtext.Behind(got, standFor(now)); !again.Current() {
							t.Errorf("the text that was read lacks something: %+v", again)
						}
					})
				}
			}
		}
	}
}

func TestAStretchThatReadsOtherwiseKeepsItsBytesUntilItChanges(t *testing.T) {
	t.Parallel()
	const before = 0
	was := blocksOf(t, document, "b")
	text := textOf(t, doctext.Go(), 3, was)
	parts := []*pmdoc.Node{words("Before", "p1"), words("[x] words", "p2")}
	first, _, _ := strings.Cut(text.Document.Markdown, "\n")
	for name, test := range map[string]struct {
		now     []*pmdoc.Node
		changed string
		ranges  [][2]int
	}{
		"another block":             {now: with(was, before, words("Kept apart", "p1")), changed: "paragraph+", ranges: [][2]int{{0, len(first)}}},
		"two blocks for one":        {now: slices.Concat(parts, was[1:]), changed: "paragraph+ paragraph+", ranges: [][2]int{{0, len(first)}, {len(first), len(first)}}},
		"a block that is not there": {now: was[1:], changed: "table+++", ranges: [][2]int{{0, strings.Index(text.Document.Markdown, "\n\n:::")}}},
	} {
		for writer, codec := range map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()} {
			t.Run(name+", "+writer, func(t *testing.T) {
				t.Parallel()
				got, written, read := made(t, codec, savedAs(text, test.now, true), 0, test.now)
				if written != "" || read != 1 || got.Document.Markdown != text.Document.Markdown {
					t.Fatalf("the codec wrote %q, read %d pieces and made\n%s", written, read, got.Document.Markdown)
				}
				if got.Document.Layout != nil {
					t.Error("the text says where its blocks stand, and they are not those of the document")
				}
				for index, want := range test.ranges {
					if at := slices.IndexFunc(got.Document.Offsets, func(offset pmdoc.BlockOffset) bool { return offset.ID == test.now[index].ID() }); at < 0 {
						t.Errorf("block %d has no place", index)
					} else if place := got.Document.Offsets[at]; place.From != want[0] || place.To != want[1] {
						t.Errorf("block %d stands at %d to %d, want %v", index, place.From, place.To, want)
					}
				}
				last := len(test.now) - 1
				later := with(test.now, last, words("New", "n1"))
				next, written, _ := made(t, codec, got, 1, later)
				if want := strings.Replace(text.Document.Markdown, "After", "New", 1); written != "paragraph+" || next.Document.Markdown != want {
					t.Errorf("a change of the last block wrote %q and made\n%s", written, next.Document.Markdown)
				}
				ids := slices.Clone(later)
				ids[0] = ids[0].Clone()
				ids[0].SetID("other")
				named, written, _ := made(t, codec, next, 2, ids)
				if written != "" || !slices.ContainsFunc(named.Document.Offsets, func(offset pmdoc.BlockOffset) bool { return offset.ID == "other" && offset.From == 0 }) {
					t.Errorf("another id wrote %q and made the places %v", written, named.Document.Offsets)
				}
				touched := slices.Clone(ids)
				touched[len(test.ranges)-1] = touched[len(test.ranges)-1].Clone()
				if block := touched[len(test.ranges)-1]; block.Type == "table" {
					block.Children = block.Children[:3]
				} else {
					block.Children = []*pmdoc.Node{{Type: "text", Text: "Written anew"}}
				}
				anew, written, _ := made(t, codec, named, 3, touched)
				if written != test.changed {
					t.Errorf("a change in the stretch wrote %q, want %q", written, test.changed)
				}
				if len(anew.Document.Layout.Blocks()) != len(touched) {
					t.Errorf("the text says where %d blocks stand, want all %d", len(anew.Document.Layout.Blocks()), len(touched))
				}
				assertReadsAs(t, anew, touched)

				at, written, _ := made(t, codec, savedAs(text, test.now, false), 9, test.now)
				if written == "" && len(test.now) >= len(was) {
					t.Error("a text that is older than the document kept a stretch that reads otherwise")
				}
				assertReadsAs(t, at, test.now)
			})
		}
	}
}

func TestASavedTextInAnotherFormIsKeptOrWritten(t *testing.T) {
	t.Parallel()
	now := blocksOf(t, document, "b")
	text := textOf(t, doctext.Go(), 3, now)
	for name, test := range map[string]struct {
		markdown, want, written string
	}{
		"a text that no reader takes": {strings.Repeat("> ", 2000) + "deep\n", text.Document.Markdown, "paragraph+ table++++ callout+++ bullet_list+ paragraph+"},
		"more lines between blocks":   {strings.Replace(text.Document.Markdown, "\n\nAfter", "\n\n\nAfter", 1), strings.Replace(text.Document.Markdown, "\n\nAfter", "\n\n\nAfter", 1), ""},
		"more lines before the text":  {"\n\n\n" + text.Document.Markdown, text.Document.Markdown, ""},
		"no line end":                 {strings.TrimSuffix(text.Document.Markdown, "\n"), text.Document.Markdown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, codec := range []doctext.Codec{doctext.Go(), doctexttest.Respelled()} {
				saved := roomtext.Saved(test.markdown, codec.Writer(), text.Document.Schema, standFor(now), true)
				got, written, _ := made(t, codec, saved, 0, now)
				if written != test.written {
					t.Errorf("the codec wrote %q, want %q", written, test.written)
				}
				if got.Document.Markdown != test.want && test.written == "" {
					t.Errorf("the text is\n%s\nwant\n%s", got.Document.Markdown, test.want)
				}
				if got.Whole != (test.written != "") {
					t.Errorf("the text is whole: %v", got.Whole)
				}
			}
		})
	}
}

func TestEachTextMadeFromASavedOneReadsAsTheDocument(t *testing.T) {
	t.Parallel()
	pool := blocksOf(t, nested+"\n- other\n- list\n\n***\n\n## Title\n\n```go\nx\n\n```\n", "b")
	for writer, wrote := range map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()} {
		for reader, codec := range map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()} {
			t.Run(writer+" and "+reader, func(t *testing.T) {
				t.Parallel()
				random := rand.New(rand.NewPCG(8402, 2))
				mint := counter("new")
				now := slices.Clone(pool)
				for round := range 120 {
					was, atLoad := now, now
					for range random.IntN(3) {
						atLoad = edited(random, mint, pool, atLoad)
					}
					now = atLoad
					for range random.IntN(3) {
						now = edited(random, mint, pool, now)
					}
					text := textOf(t, wrote, 0, was)
					same := roomtext.SameContent(standFor(was), standFor(atLoad))
					got, _, _ := made(t, codec, savedAs(text, atLoad, same), 1, now)
					if got.Whole {
						t.Fatalf("round %d wrote the whole document", round)
					}
					if assertReadsAs(t, got, now); t.Failed() {
						t.Fatalf("that was round %d", round)
					}
					if want := textOf(t, codec, 1, now); len(want.Document.Offsets) != len(got.Document.Offsets) {
						t.Fatalf("round %d: the text places %d blocks, want %d", round, len(got.Document.Offsets), len(want.Document.Offsets))
					}
				}
			})
		}
	}
}

func TestASavedTextGivesWayToOneThatWasMade(t *testing.T) {
	t.Parallel()
	now := blocksOf(t, document, "b")
	text := textOf(t, doctext.Go(), 0, now)
	saved := savedAs(text, now, true)
	var room roomtext.Room
	if !room.Publish(saved) || !room.Publish(text) || room.Publish(saved) || room.Newest() != text {
		t.Error("a saved text stands before one that was made at the same change")
	}
}
