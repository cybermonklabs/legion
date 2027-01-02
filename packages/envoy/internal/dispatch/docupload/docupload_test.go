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

func made(t testing.TB, codec doctext.Codec, stored *pmdoc.RenderedDocument, reading docupload.Reading) (*pmdoc.Node, string, error) {
	t.Helper()
	document, err := reading.Document(stored, stored.Tree)
	if err != nil {
		return nil, "", err
	}
	var texts []string
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			if text := blockText(stored, stored.Tree.Children[at]); text != "" {
				texts = append(texts, text)
			}
		}
	}
	changes := document.Changes
	for len(changes) > 0 {
		change := changes[0]
		keep(change.From)
		text := strings.TrimRight(change.Written.Markdown, "\n")
		changes = changes[1:]
		switch {
		case change.Inside != nil:
			old := blockText(stored, stored.Tree.Children[change.From])
			text = old[:change.Inside.From] + change.Written.Markdown
			from := change.Inside.To
			for len(changes) > 0 && changes[0].Inside != nil && changes[0].From == change.From {
				text += old[from:changes[0].Inside.From] + changes[0].Written.Markdown
				from, changes = changes[0].Inside.To, changes[1:]
			}
			text += old[from:]
		case !change.Written.Same && len(change.Blocks) > 0:
			run := doctext.Run{Blocks: change.Blocks, Place: doctext.Inside, Footnotes: pmdoc.FootnoteDefinitionLabels(document.Tree)}
			if change.From == 0 {
				run.Place = doctext.Opening
			}
			if reading.Whole != nil {
				run.Place, run.Footnotes = doctext.Whole, nil
			}
			writings, err := codec.Write(t.Context(), []doctext.Run{run})
			if err != nil || writings[0].Refused != nil {
				t.Fatalf("write the blocks with their ids: %v %v", err, writings)
			}
			text = strings.TrimRight(writings[0].Markdown, "\n")
		}
		if text != "" {
			texts = append(texts, text)
		}
		at = change.To
	}
	keep(len(stored.Tree.Children))
	return document.Tree, strings.Join(texts, "\n\n") + "\n", nil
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
			if upload.Needs != uploadtest.More && reading.Why == "a changed part does not read as it does in the document" {
				t.Errorf("the whole text was read, since %s; the upload needs %s", reading.Why, upload.Needs)
			}
			document := upload.Document
			want, _, _, err := pmdoc.ParseWritten(upload.Uploaded, stored.Tree)
			if err == nil && pmdoc.UploadTakesOut(want) {
				pmdoc.StripServerOwnedAttrs(want)
				if document != "" {
					document, err = pmdoc.Render(want)
				}
			}
			if err != nil && upload.Refusal == "" {
				t.Fatal(err)
			}
			refusal := refusalOf(reading)
			var tree *pmdoc.Node
			var text string
			if refusal == "" {
				if tree, text, err = made(t, doctext.Go(), stored, reading); err != nil {
					refusal = err.Error()
				}
			}
			if refusal != upload.Refusal || text != document {
				t.Fatalf("stores %q and refuses with %q, want %q and %q", text, refusal, document, upload.Refusal)
			}
			if refusal != "" {
				return
			}
			if !want.Equal(tree) {
				t.Error("the blocks are not those of the whole text")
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
	if _, got, err := made(t, codec, stored, reading); err != nil || got != text {
		t.Errorf("the text put together is not the uploaded text (%v)", err)
	}
}

type wordsEditor struct {
	doctext.Codec
	t        *testing.T
	declines bool
}

func (e wordsEditor) Editor() (doctext.Editor, bool) { return e, true }

// Edit answers each stretch of a paragraph without marks as the changed words alone.
func (e wordsEditor) Edit(_ context.Context, encoded []byte) ([]byte, error) {
	type span struct {
		From int `json:"from"`
		To   int `json:"to"`
	}
	type change struct {
		span
		With string `json:"with"`
	}
	type block struct {
		Markdown  string   `json:"markdown"`
		Changes   []change `json:"changes"`
		PieceOnly bool     `json:"pieceOnly"`
		Inside    *struct {
			Starts bool `json:"starts"`
			Ends   bool `json:"ends"`
		} `json:"inside"`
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
	type part struct {
		Same   bool    `json:"same"`
		Pieces []piece `json:"pieces"`
	}
	var request struct {
		Op     string  `json:"op"`
		Blocks []block `json:"blocks"`
	}
	if err := json.Unmarshal(encoded, &request); err != nil {
		return nil, err
	}
	if request.Op != "upload blocks" {
		e.t.Errorf("the request is %s", encoded)
	}
	parts := make([]part, len(request.Blocks))
	for index, one := range request.Blocks {
		if !one.PieceOnly || one.Inside == nil || len(one.Markdown) > 200 {
			e.t.Errorf("the request hands over %+v", one)
			continue
		}
		if e.declines {
			continue
		}
		units := utf16.Encode([]rune(one.Markdown))
		words := func(from, to int) string { return string(utf16.Decode(units[from:to])) }
		own := span{To: len(units)}
		if !one.Inside.Starts {
			own.From++
		}
		if !one.Inside.Ends {
			own.To--
		}
		text, at := "", own.From
		for _, change := range one.Changes {
			text += words(at, change.From) + change.With
			at = change.To
		}
		text += words(at, own.To)
		answer := piece{Start: 1, Inner: own, Written: own, Markdown: text, Content: []node{{"text", text}}}
		answer.Counts.Before, answer.Counts.After = doctext.Counts{Nodes: 5}, doctext.Counts{Nodes: 3}
		parts[index] = part{Same: true, Pieces: []piece{answer}}
	}
	return json.Marshal(map[string]any{"parts": parts})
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
			tree, got, err := made(t, codec, stored, reading)
			if err != nil || got != text {
				t.Fatalf("stores %q (%v), want %q", got, err, text)
			}
			if want, err := pmdoc.Parse(text); err != nil || !want.Equal(tree) {
				t.Errorf("the blocks are not those of the whole text (%v)", err)
			}
		})
	}
}
