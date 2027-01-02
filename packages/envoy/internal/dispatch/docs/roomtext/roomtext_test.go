package roomtext_test

import (
	"context"
	"errors"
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

type asked struct {
	runs   []doctext.Run
	pieces []doctext.Piece
}

func (a *asked) of(codec doctext.Codec) doctext.Codec {
	return doctexttest.Codec{
		WriterNumber: codec.Writer(),
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			a.runs = append(a.runs, runs...)
			return codec.Write(ctx, runs)
		},
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			a.pieces = append(a.pieces, pieces...)
			return codec.Read(ctx, pieces)
		},
	}
}

func (a *asked) written() string {
	var types []string
	for _, run := range a.runs {
		for _, block := range run.Blocks {
			types = append(types, block.Type+strings.Repeat("+", len(block.Children)))
		}
	}
	return strings.Join(types, " ")
}

func counter(prefix string) func() string {
	given := 0
	return func() string {
		given++
		return fmt.Sprintf("%s-%08d", prefix, given)
	}
}

func blocksOf(t *testing.T, markdown, prefix string) []*pmdoc.Node {
	t.Helper()
	tree, _, err := doctext.ReadStored(t.Context(), doctext.Go(), markdown, counter(prefix))
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	return tree.Children
}

func standFor(blocks []*pmdoc.Node) []roomtext.Block {
	stand := make([]roomtext.Block, len(blocks))
	for index, block := range blocks {
		stand[index] = roomtext.Of(block)
	}
	return stand
}

func textOf(t *testing.T, codec doctext.Codec, position uint64, blocks []*pmdoc.Node) *roomtext.Text {
	t.Helper()
	text, err := roomtext.Behind(nil, standFor(blocks)).Make(t.Context(), codec, position, blocks)
	if err != nil {
		t.Fatalf("write %d blocks: %v", len(blocks), err)
	}
	return text
}

func changed(block *pmdoc.Node, at int, children ...*pmdoc.Node) *pmdoc.Node {
	next := *block
	next.Children = slices.Concat(block.Children[:at], children, block.Children[min(at+1, len(block.Children)):])
	return &next
}

func words(text, id string) *pmdoc.Node {
	paragraph := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	paragraph.SetID(id)
	return paragraph
}

func with(blocks []*pmdoc.Node, at int, block *pmdoc.Node) []*pmdoc.Node {
	next := slices.Clone(blocks)
	next[at] = block
	return next
}

func assertSameText(t *testing.T, got, want *roomtext.Text) {
	t.Helper()
	if got.Document.Markdown != want.Document.Markdown {
		t.Errorf("the text is\n%s\nwant\n%s", got.Document.Markdown, want.Document.Markdown)
		return
	}
	if was, is := fmt.Sprint(want.Document.Offsets), fmt.Sprint(got.Document.Offsets); was != is {
		t.Errorf("its blocks stand at\n%s\nwant\n%s", is, was)
	}
	if was, is := fmt.Sprint(want.Document.Layout.Blocks()), fmt.Sprint(got.Document.Layout.Blocks()); was != is {
		t.Errorf("it is laid out as\n%s\nwant\n%s", is, was)
	}
	if was, is := want.Document.Layout.Reading(), got.Document.Layout.Reading(); was != is {
		t.Errorf("its reading is %+v, want %+v", is, was)
	}
}

const document = "Before [x] words\n\n" +
	"| Name | Value |\n| --- | --- |\n| one | 1 |\n| two | 2 |\n| three | 3 |\n\n" +
	":::callout{#call kind=\"note\" title=\"Old\"}\nFirst\n\nSecond\n\nThird\n:::\n\n" +
	"- item\n\n  more of it\n\nAfter\n"

func TestEachStateOfARoomsText(t *testing.T) {
	t.Parallel()
	const before, table, callout, list, after = 0, 1, 2, 3, 4
	cases := []struct {
		name    string
		none    bool
		from    func(text *roomtext.Text)
		edit    func(blocks []*pmdoc.Node) []*pmdoc.Node
		whole   bool
		current bool
		writes  string
		reads   int
		refused bool
	}{
		{name: "no text yet", none: true, whole: true, writes: "paragraph+ table++++ callout+++ bullet_list+ paragraph+"},
		{name: "current", current: true},
		{name: "another block schema", from: func(text *roomtext.Text) { text.Document.Schema = pmdoc.Schema{} }, whole: true,
			writes: "paragraph+ table++++ callout+++ bullet_list+ paragraph+"},
		{name: "no places", from: func(text *roomtext.Text) { text.Document.Layout = nil }, current: true},
		{name: "no places, and behind", from: func(text *roomtext.Text) { text.Document.Layout = nil }, whole: true,
			edit:   func(blocks []*pmdoc.Node) []*pmdoc.Node { return with(blocks, after, words("New", "b-after")) },
			writes: "paragraph+ table++++ callout+++ bullet_list+ paragraph+"},
		{name: "behind by a paragraph", writes: "paragraph+", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node { return with(blocks, after, words("New", "b-after")) }},
		{name: "behind by a row", writes: "table++", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				return with(blocks, table, changed(blocks[table], 2, blocksOf(t, "| a | b |\n| - | - |\n| new | 9 |\n", "row")[0].Children[1]))
			}},
		{name: "behind by the heading row", writes: "table++", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				row := blocks[table].Children[0]
				cell := changed(row.Children[0], 0, words("Title", ""))
				return with(blocks, table, changed(blocks[table], 0, changed(row, 0, cell)))
			}},
		{name: "behind by a child", writes: "paragraph+", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				return with(blocks, callout, changed(blocks[callout], 1, words("New", "b-child")))
			}},
		{name: "behind by a child more", writes: "paragraph+",
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				return with(blocks, callout, changed(blocks[callout], 3, words("Last", "b-child")))
			}},
		{name: "behind by a child less", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				return with(blocks, callout, changed(blocks[callout], 1))
			}},
		{name: "behind by the title of a callout and by one of its paragraphs", writes: "callout+++", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				titled := blocksOf(t, ":::callout{#call kind=\"note\" title=\"New\"}\nx\n:::\n", "t")[0]
				titled.Children = changed(blocks[callout], 1, words("New", "b-child")).Children
				return with(blocks, callout, titled)
			}},
		{name: "a block moved", writes: "paragraph+", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
				return slices.Concat(blocks[1:], blocks[:1])
			}},
		{name: "a block gone", reads: 1,
			edit: func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocks[1:] }},
		{name: "other ids", edit: func(blocks []*pmdoc.Node) []*pmdoc.Node {
			fresh := blocksOf(t, document, "fresh")
			return []*pmdoc.Node{fresh[before], fresh[table], fresh[callout], fresh[list], fresh[after]}
		}},
		{name: "no block", whole: true, refused: true,
			edit: func([]*pmdoc.Node) []*pmdoc.Node { return nil }},
	}
	for writer, codec := range map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()} {
		for _, test := range cases {
			t.Run(test.name+", "+writer, func(t *testing.T) {
				t.Parallel()
				was := blocksOf(t, document, "b")
				var room roomtext.Room
				if !test.none {
					text := textOf(t, new(asked).of(codec), 4, was)
					if test.from != nil {
						test.from(text)
					}
					room.Publish(text)
				}
				now := was
				if test.edit != nil {
					now = test.edit(was)
				}
				step := roomtext.Behind(room.Newest(), standFor(now))
				if step.Whole() != test.whole || step.Current() != test.current {
					t.Errorf("the step is whole %v and current %v, want %v and %v", step.Whole(), step.Current(), test.whole, test.current)
				}
				var asks asked
				made, err := step.Make(t.Context(), asks.of(codec), 7, now)
				if test.refused {
					if made != nil || !errors.Is(err, pmdoc.ErrSchema) || room.Newest().Position != 4 {
						t.Errorf("a document without a block: %v, %v", made, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if made.Position != 7 || made.Document.Writer != codec.Writer() || !slices.EqualFunc(made.Blocks, standFor(now), func(one, other roomtext.Block) bool {
					return roomtext.SameContent([]roomtext.Block{one}, []roomtext.Block{other})
				}) {
					t.Errorf("the text holds change %d, by writer %d", made.Position, made.Document.Writer)
				}
				if asks.written() != test.writes || len(asks.pieces) != test.reads {
					t.Errorf("the codec wrote %q and read %d pieces, want %q and %d", asks.written(), len(asks.pieces), test.writes, test.reads)
				}
				if made.Document.Layout != nil {
					assertSameText(t, made, textOf(t, new(asked).of(codec), 7, now))
				}
				if !room.Publish(made) || room.Newest() != made {
					t.Error("the room does not hold the new text")
				}
				if again := roomtext.Behind(room.Newest(), standFor(now)); !again.Current() {
					t.Errorf("the text lacks something of its own blocks: %+v", again)
				}
			})
		}
	}
}

func TestACodecWithoutAnAnswerLeavesTheText(t *testing.T) {
	t.Parallel()
	was := blocksOf(t, document, "b")
	now := with(was, 4, words("New", "b-after"))
	for _, want := range []error{doctext.ErrUnavailable, doctext.ErrLimit, context.Canceled} {
		for name, text := range map[string]*roomtext.Text{"behind": textOf(t, doctext.Go(), 4, was), "no text yet": nil} {
			var room roomtext.Room
			if text != nil {
				room.Publish(text)
			}
			made, err := roomtext.Behind(room.Newest(), standFor(now)).Make(t.Context(), doctexttest.Failing(want), 5, now)
			if made != nil || !errors.Is(err, want) || room.Newest() != text {
				t.Errorf("%s: a codec that ends in %v gives %v, %v", name, want, made, err)
			}
			made, err = roomtext.Behind(room.Newest(), standFor(now)).Make(t.Context(), doctext.Go(), 5, now)
			if err != nil {
				t.Fatalf("%s: once the codec answers again: %v", name, err)
			}
			assertSameText(t, made, textOf(t, doctext.Go(), 5, now))
		}
	}
}

func TestARoomHoldsTheNewestText(t *testing.T) {
	t.Parallel()
	blocks := blocksOf(t, "Words\n", "b")
	at := func(position uint64, other bool) *roomtext.Text {
		text := textOf(t, doctext.Go(), position, blocks)
		if other {
			text.Document.Schema = pmdoc.Schema{}
		}
		return text
	}
	read := func(position uint64) *roomtext.Text {
		text := at(position, false)
		text.Document.Layout = text.Document.Layout.WithReading(pmdoc.ReadWhole(&pmdoc.Node{Type: "doc", Children: blocks}, text.Document.Markdown))
		return text
	}
	for _, test := range []struct {
		name       string
		held, next *roomtext.Text
		takes      bool
	}{
		{"a later change", at(4, false), at(5, false), true},
		{"an earlier change", at(4, false), at(3, false), false},
		{"the same change", at(4, false), at(4, false), false},
		{"the same change, read back", at(4, false), read(4), true},
		{"the same change, not read back", read(4), at(4, false), false},
		{"a later change, not read back", read(4), at(5, false), true},
		{"the same change for the served schema", at(4, true), at(4, false), true},
		{"the same change for another schema", at(4, false), at(4, true), false},
		{"an earlier change for the served schema", at(4, true), at(3, false), true},
		{"a later change for another schema", at(4, false), at(5, true), false},
	} {
		var room roomtext.Room
		if room.Newest() != nil || !room.Publish(test.held) {
			t.Errorf("%s: an empty room takes no text", test.name)
		}
		want := test.held
		if test.takes {
			want = test.next
		}
		if room.Publish(test.next) != test.takes || room.Newest() != want {
			t.Errorf("%s: the room holds change %d, want %d", test.name, room.Newest().Position, want.Position)
		}
		room.Close()
		if room.Newest() != nil || room.Publish(at(9, false)) || room.Newest() != nil {
			t.Errorf("%s: a closed room takes a text", test.name)
		}
	}
}

func TestAChangeKeepsTheBytesOfAnotherWriter(t *testing.T) {
	t.Parallel()
	was := blocksOf(t, document, "b")
	old := textOf(t, doctext.Go(), 4, was)
	now := with(was, 4, words("New [y] words", "b-after"))
	made, err := roomtext.Behind(old, standFor(now)).Make(t.Context(), doctexttest.Respelled(), 5, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(old.Document.Markdown, "After", `New \[y] words`, 1); made.Document.Markdown != want || made.Document.Writer != doctext.EditorWriter {
		t.Errorf("writer %d made\n%s\nwant\n%s", made.Document.Writer, made.Document.Markdown, want)
	}
	back, err := roomtext.Behind(made, standFor(was)).Make(t.Context(), doctext.Go(), 6, was)
	if err != nil {
		t.Fatal(err)
	}
	assertSameText(t, back, old)
	same, err := roomtext.Behind(made, standFor(now)).Make(t.Context(), doctexttest.Failing(doctext.ErrUnavailable), 7, now)
	if err != nil || same.Document.Writer != made.Document.Writer || same.Document.Markdown != made.Document.Markdown {
		t.Errorf("a text that lacks nothing: %v, %v", same, err)
	}
}

func TestANestedBlockGetsItsFirstID(t *testing.T) {
	t.Parallel()
	now := blocksOf(t, "First\n\n> - item\n>\n>   more of it\n\nWords[^a]\n\n[^a]: A note.\n", "b")
	was := blocksOf(t, "First\n\n> - item\n>\n>   more of it\n\nWords[^a]\n\n[^a]: A note.\n", "b")
	pmdoc.Walk(was[1], func(node *pmdoc.Node) bool {
		node.SetID("")
		return true
	})
	for _, codec := range []doctext.Codec{doctext.Go(), doctexttest.Respelled()} {
		var asks asked
		step := roomtext.Behind(textOf(t, codec, 4, was), standFor(now))
		made, err := step.Make(t.Context(), asks.of(codec), 5, now)
		if err != nil {
			t.Fatal(err)
		}
		if step.Current() || asks.written() != "" || len(asks.pieces) != 1 {
			t.Errorf("the codec wrote %q and read %d pieces, want nothing and one", asks.written(), len(asks.pieces))
		}
		assertSameText(t, made, textOf(t, codec, 5, now))
	}
}

func TestAListFollowsTheListsBesideIt(t *testing.T) {
	t.Parallel()
	was := blocksOf(t, "Words\n\n- one\n\nBetween\n\n- two\n", "b")
	now := slices.Concat(was[:2], was[3:])
	made, err := roomtext.Behind(textOf(t, doctexttest.Respelled(), 4, was), standFor(now)).Make(t.Context(), doctexttest.Respelled(), 5, now)
	if err != nil {
		t.Fatal(err)
	}
	assertSameText(t, made, textOf(t, doctexttest.Respelled(), 5, now))
	if made, err := roomtext.Behind(nil, standFor(now)).Make(t.Context(), doctext.Go(), 5, was); made != nil || !errors.Is(err, doctext.ErrRequest) {
		t.Errorf("a text of other blocks than the compared ones: %v, %v", made, err)
	}
}

func TestWhatChangesTheContent(t *testing.T) {
	t.Parallel()
	marked := func(mark string) func(blocks []*pmdoc.Node) []*pmdoc.Node {
		return func(blocks []*pmdoc.Node) []*pmdoc.Node {
			next := words("Before [x] words", blocks[0].ID())
			next.Children[0].Marks = []pmdoc.Mark{{Type: mark}}
			return with(blocks, 0, next)
		}
	}
	for _, test := range []struct {
		name    string
		edit    func(blocks []*pmdoc.Node) []*pmdoc.Node
		changes bool
	}{
		{"nothing", func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocks }, false},
		{"a letter", func(blocks []*pmdoc.Node) []*pmdoc.Node { return with(blocks, 4, words("Afters", blocks[4].ID())) }, true},
		{"the mark of a comment", marked("proofComment"), false},
		{"strong words", marked("strong"), true},
		{"the id of a paragraph", func(blocks []*pmdoc.Node) []*pmdoc.Node { return with(blocks, 4, words("After", "other")) }, false},
		{"the id of a typed block", func(blocks []*pmdoc.Node) []*pmdoc.Node {
			next := *blocks[2]
			next.SetID("other")
			return with(blocks, 2, &next)
		}, true},
		{"a moved block", func(blocks []*pmdoc.Node) []*pmdoc.Node { return slices.Concat(blocks[1:], blocks[:1]) }, true},
		{"a new block", func(blocks []*pmdoc.Node) []*pmdoc.Node { return append(slices.Clone(blocks), words("More", "more")) }, true},
		{"an empty paragraph", func(blocks []*pmdoc.Node) []*pmdoc.Node {
			return append(slices.Clone(blocks), &pmdoc.Node{Type: "paragraph"})
		}, true},
		{"a block less", func(blocks []*pmdoc.Node) []*pmdoc.Node { return blocks[:4] }, true},
	} {
		was := blocksOf(t, document, "b")
		if same := roomtext.SameContent(standFor(was), standFor(test.edit(was))); same == test.changes {
			t.Errorf("%s: the content is the same %v, want %v", test.name, same, !test.changes)
		}
	}
	unread := make([]roomtext.Block, 1)
	if roomtext.SameContent(unread, unread) {
		t.Error("a block that cannot be read has the same content as itself")
	}
}

func TestABlockCostsWhatItHolds(t *testing.T) {
	t.Parallel()
	blocks := standFor(blocksOf(t, document, "b"))
	paragraph, rows, children := blocks[0].HeapBytes(), blocks[1].HeapBytes(), blocks[2].HeapBytes()
	if each := rows - children; paragraph <= 0 || each <= 0 || children <= paragraph+3*each {
		t.Errorf("a paragraph takes %d bytes, a table of four rows %d and a callout of three children %d", paragraph, rows, children)
	}
}

func TestEachStepGivesTheTextOfTheWholeDocument(t *testing.T) {
	t.Parallel()
	pool := blocksOf(t, document+"\n- other\n- list\n\n1. first\n2. second\n\n> quoted\n\n***\n\n## Title\n\n```go\nx\n```\n\nWords [x] again\n\n"+
		":::callout{#c2 kind=\"note\"}\n- inside\n\nIn it\n:::\n\n| a |\n| --- |\n| b |\n| c |\n", "b")
	for writer, codec := range map[string]doctext.Codec{"Go": doctext.Go(), "another spelling": doctexttest.Respelled()} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(8402, 1))
			now := slices.Clone(pool)
			text := textOf(t, codec, 0, now)
			mint := counter("new")
			for position := uint64(1); position <= 400; position++ {
				for range 1 + random.IntN(3) {
					now = edited(random, mint, pool, now)
				}
				next, err := roomtext.Behind(text, standFor(now)).Make(t.Context(), codec, position, now)
				if err != nil {
					t.Fatalf("change %d: %v", position, err)
				}
				whole := textOf(t, codec, position, now)
				if rest, first := strings.CutPrefix(next.Document.Markdown, "***\n"); first && strings.HasPrefix(whole.Document.Markdown, "---\n") {
					next.Document.Markdown = "---\n" + rest
				}
				if assertSameText(t, next, whole); t.Failed() {
					t.Fatalf("change %d came after\n%s", position, text.Document.Markdown)
				}
				text = next
			}
		})
	}
}

func edited(random *rand.Rand, mint func() string, pool, now []*pmdoc.Node) []*pmdoc.Node {
	at := random.IntN(len(now))
	fresh := func(block *pmdoc.Node) *pmdoc.Node {
		next := block.Clone()
		pmdoc.Walk(next, func(node *pmdoc.Node) bool {
			if node.ID() != "" {
				node.SetID(mint())
			}
			return true
		})
		return next
	}
	switch block := now[at]; random.IntN(6) {
	case 0:
		return slices.Insert(slices.Clone(now), at, fresh(pool[random.IntN(len(pool))]))
	case 1:
		if len(now) > 3 {
			return slices.Delete(slices.Clone(now), at, at+1)
		}
	case 2:
		moved := slices.Delete(slices.Clone(now), at, at+1)
		return slices.Insert(moved, random.IntN(len(moved)+1), block)
	case 3:
		return with(now, at, words(fmt.Sprintf("Words [x] %d", random.IntN(9)), mint()))
	case 4:
		if block.Type == "table" {
			row := block.Children[random.IntN(len(block.Children))]
			cell := changed(row.Children[0], 0, words(fmt.Sprintf("cell %d", random.IntN(9)), ""))
			return with(now, at, changed(block, slices.Index(block.Children, row), changed(row, 0, cell)))
		}
		if block.Type == "callout" {
			return with(now, at, changed(block, random.IntN(len(block.Children)+1), words(fmt.Sprintf("In it %d", random.IntN(9)), mint())))
		}
	case 5:
		if !pmdoc.IsTypedBlock(block.Type) {
			return with(now, at, fresh(block))
		}
	}
	return now
}
