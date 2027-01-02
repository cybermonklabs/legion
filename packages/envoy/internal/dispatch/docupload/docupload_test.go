package docupload_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func storedText(t testing.TB, markdown string) *pmdoc.RenderedDocument {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("read the stored text: %v", err)
	}
	text, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("write the stored text: %v", err)
	}
	if text != markdown {
		t.Fatalf("the stored text %q is written %q", markdown, text)
	}
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: text, Offsets: offsets, Layout: layout}
}

func blockText(stored *pmdoc.RenderedDocument, block *pmdoc.Node) string {
	for _, offset := range stored.Offsets {
		if offset.ID == block.ID() {
			return strings.TrimRight(stored.Markdown[offset.From:offset.To], "\n")
		}
	}
	return ""
}

func settled(t testing.TB, codec doctext.Codec, stored *pmdoc.RenderedDocument, reading docupload.Reading) docupload.Reading {
	t.Helper()
	given := 0
	write := func(run doctext.Run) doctext.Writing {
		for _, block := range run.Blocks {
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				if pmdoc.IsTypedBlock(node.Type) && node.ID() == "" {
					given++
					node.SetID(fmt.Sprintf("given-%d", given))
				}
				return true
			})
		}
		writings, err := codec.Write(t.Context(), []doctext.Run{run})
		if err != nil || writings[0].Refused != nil {
			t.Fatalf("write the blocks with their new ids: %v %v", err, writings)
		}
		return writings[0]
	}
	if whole := reading.Whole; whole != nil {
		if whole.Written == nil {
			written := write(doctext.Run{Blocks: whole.Blocks, Place: doctext.Whole})
			whole.Written = &written
		}
		return reading
	}
	for index := range reading.Changes {
		change := &reading.Changes[index]
		if change.Written.Same {
			continue
		}
		run := doctext.Run{Blocks: change.Blocks, Place: doctext.Inside, Footnotes: pmdoc.FootnoteDefinitionLabels(stored.Tree)}
		if change.From == 0 {
			run.Place = doctext.Opening
		}
		change.Written = write(run)
	}
	return reading
}

func assemble(t testing.TB, codec doctext.Codec, stored *pmdoc.RenderedDocument, reading docupload.Reading) (*pmdoc.Node, string) {
	t.Helper()
	reading = settled(t, codec, stored, reading)
	if reading.Whole != nil {
		return &pmdoc.Node{Type: "doc", Children: reading.Whole.Blocks}, strings.TrimRight(reading.Whole.Written.Markdown, "\n") + "\n"
	}
	tree := &pmdoc.Node{Type: "doc"}
	var texts []string
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			tree.Children = append(tree.Children, stored.Tree.Children[at])
			texts = append(texts, blockText(stored, stored.Tree.Children[at]))
		}
	}
	for index := 0; index < len(reading.Changes); {
		change := reading.Changes[index]
		keep(change.From)
		tree.Children = append(tree.Children, change.Blocks...)
		if change.Inside == nil {
			if len(change.Blocks) > 0 {
				texts = append(texts, strings.TrimRight(change.Written.Markdown, "\n"))
			}
			index++
		} else {
			old, next, from := blockText(stored, stored.Tree.Children[at]), "", 0
			for index < len(reading.Changes) && reading.Changes[index].From == change.From && reading.Changes[index].Inside != nil {
				one := reading.Changes[index]
				next += old[from:one.Inside.From] + one.Written.Markdown
				from = one.Inside.To
				index++
			}
			texts = append(texts, next+old[from:])
		}
		at = change.To
	}
	keep(len(stored.Tree.Children))
	return tree, strings.Join(texts, "\n\n") + "\n"
}

type counted struct {
	doctext.Codec
	pieces []doctext.Piece
}

func (c *counted) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	c.pieces = append(c.pieces, pieces...)
	return c.Codec.Read(ctx, pieces)
}

func (c *counted) bytes() int {
	bytes := 0
	for _, piece := range c.pieces {
		bytes += len(piece.Markdown)
	}
	return bytes
}

func refusalOf(reading docupload.Reading) string {
	switch {
	case reading.Whole == nil:
		return ""
	case reading.Whole.Refused != nil:
		return reading.Whole.Refused.Error()
	case len(reading.Whole.Broken) > 0:
		return reading.Whole.Broken[0].Broke
	}
	return ""
}

func TestAnUploadStoresTheDocumentOfItsWholeText(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			stored := storedText(t, upload.Stored)
			reading, err := docupload.Read(t.Context(), doctext.Go(), stored, upload.Uploaded)
			if err != nil {
				t.Fatal(err)
			}
			if upload.Needs != uploadtest.More && reading.Whole != nil {
				t.Errorf("the whole text was read, since %s; the upload needs %s", reading.Why, upload.Needs)
			}
			if got := refusalOf(reading); got != upload.Refusal {
				t.Errorf("refused with %q, want %q", got, upload.Refusal)
			}
			if upload.Refusal != "" {
				return
			}
			tree, text := assemble(t, doctext.Go(), stored, reading)
			if text != upload.Document {
				t.Errorf("stores %q, want %q", text, upload.Document)
			}
			if want, err := pmdoc.Parse(upload.Uploaded); err != nil || !want.Equal(tree) {
				t.Errorf("the blocks are not those of the whole text (%v)", err)
			}
		})
	}
}

func TestAChangeInsideATypedBlockReadsTheBlocksBesideItAlone(t *testing.T) {
	t.Parallel()
	var inside []string
	for index := range 400 {
		inside = append(inside, fmt.Sprintf("Paragraph %d of the callout has a few words in it.", index))
	}
	callout := func(first, last string) string {
		lines := append([]string(nil), inside...)
		lines[7], lines[300] = first, last
		return "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\n" + strings.Join(lines, "\n\n") + "\n:::\n\nAfter.\n"
	}
	stored := storedText(t, callout(inside[7], inside[300]))
	text := callout("Another seventh.", inside[300]+"\n\n- and a list")
	codec := &counted{Codec: doctext.Go()}
	reading, err := docupload.Read(t.Context(), codec, stored, text)
	if err != nil {
		t.Fatal(err)
	}
	if got := codec.bytes(); len(codec.pieces) != 4 || got > 1200 {
		t.Errorf("read %d pieces with %d bytes for two changed places, each before and after (the whole text: %q)", len(codec.pieces), got, reading.Why)
	}
	if _, got := assemble(t, codec, stored, reading); got != text {
		t.Error("the text put together is not the uploaded text")
	}
}

type wordsEditor struct {
	doctext.Codec
	t        *testing.T
	declines bool
}

func (e wordsEditor) Editor() (doctext.Editor, bool) { return e, true }

// Edit answers each changed place of a paragraph without marks with the ten letters on each side.
func (e wordsEditor) Edit(_ context.Context, encoded []byte) ([]byte, error) {
	type span struct {
		From int `json:"from"`
		To   int `json:"to"`
	}
	type change struct {
		span
		With string `json:"with"`
	}
	var request struct {
		Op     string `json:"op"`
		Blocks []struct {
			Markdown  string   `json:"markdown"`
			Changes   []change `json:"changes"`
			PieceOnly bool     `json:"pieceOnly"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(encoded, &request); err != nil {
		return nil, err
	}
	if request.Op != "upload blocks" || len(request.Blocks) != 1 || !request.Blocks[0].PieceOnly {
		e.t.Errorf("the request is %s", encoded)
	}
	if e.declines {
		return []byte(`{"parts": [{"same": false}]}`), nil
	}
	type node struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type piece struct {
		Start    int    `json:"start"`
		Inner    span   `json:"inner"`
		Written  span   `json:"written"`
		Markdown string `json:"markdown"`
		Content  []node `json:"content"`
		Counts   struct {
			Before doctext.Counts `json:"before"`
			After  doctext.Counts `json:"after"`
		} `json:"counts"`
	}
	units := utf16.Encode([]rune(request.Blocks[0].Markdown))
	words := func(from, to int) string { return string(utf16.Decode(units[from:to])) }
	var pieces []piece
	for _, one := range request.Blocks[0].Changes {
		around := span{one.From - 10, one.To + 10}
		text := words(around.From, one.From) + one.With + words(one.To, around.To)
		answer := piece{Start: 1, Inner: around, Written: around, Markdown: text, Content: []node{{"text", text}}}
		answer.Counts.Before, answer.Counts.After = doctext.Counts{Nodes: 5}, doctext.Counts{Nodes: 3}
		pieces = append(pieces, answer)
	}
	return json.Marshal(map[string]any{"parts": []any{map[string]any{"same": true, "pieces": pieces}}})
}

func TestChangedWordsInALargeBlockAreReadWithTheWordsAroundThem(t *testing.T) {
	t.Parallel()
	var sentences []string
	for index := range 200 {
		sentences = append(sentences, fmt.Sprintf("Sentence %d has a caf\u00e9 and a \U0001f600 in it.", index))
	}
	paragraph := strings.Join(sentences, " ")
	sentences[20], sentences[150] = "Sentence 20 is another one.", "Sentence 150 is a \U0001f600 alone."
	changed := strings.Join(sentences, " ")
	for _, test := range []struct {
		name, before, after string
		declines            bool
		pieces, changes     int
	}{
		{name: "a block of the document", before: "Before.\n\n", after: "\n\nAfter.\n", changes: 2},
		{name: "a block of a typed block", before: "Before.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nFirst.\n\n", after: "\n\nLast.\n:::\n", changes: 2},
		{name: "words that the editor's code cannot cut out", before: "Before.\n\n", after: "\n\nAfter.\n", declines: true, pieces: 2, changes: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stored, text := storedText(t, test.before+paragraph+test.after), test.before+changed+test.after
			codec := &counted{Codec: wordsEditor{Codec: doctext.Go(), t: t, declines: test.declines}}
			reading, err := docupload.Read(t.Context(), codec, stored, text)
			if err != nil {
				t.Fatal(err)
			}
			if len(codec.pieces) != test.pieces || len(reading.Changes) != test.changes {
				t.Errorf("read %d pieces for %d changes, want %d for %d (the whole text: %q)", len(codec.pieces), len(reading.Changes), test.pieces, test.changes, reading.Why)
			}
			for _, change := range reading.Changes {
				if want := (doctext.Counts{Nodes: -2}); !test.declines && change.Grew != want {
					t.Errorf("a change grew by %+v, want %+v", change.Grew, want)
				}
			}
			tree, got := assemble(t, codec, stored, reading)
			if got != text {
				t.Errorf("stores %q, want %q", got, text)
			}
			if want, err := pmdoc.Parse(text); err != nil || !want.Equal(tree) {
				t.Errorf("the blocks are not those of the whole text (%v)", err)
			}
		})
	}
}
