package editorcode_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type exchange struct {
	Request string `json:"request"`
	Answer  string `json:"answer"`
}

func bunExchanges(t *testing.T) []exchange {
	t.Helper()
	file, err := os.ReadFile("answers/answers.json")
	if err != nil {
		t.Fatalf("Bazel makes Bun's answers: %v", err)
	}
	var exchanges []exchange
	if err := json.Unmarshal(file, &exchanges); err != nil {
		t.Fatal(err)
	}
	return exchanges
}

type recorded map[string]string

func bunAnswers(t *testing.T) recorded {
	t.Helper()
	answers := recorded{}
	for _, given := range bunExchanges(t) {
		answers[sameJSON([]byte(given.Request))] = given.Answer
	}
	return answers
}

func sameJSON(given []byte) string {
	var value any
	if err := json.Unmarshal(given, &value); err != nil {
		return string(given)
	}
	written, err := json.Marshal(value)
	if err != nil {
		return string(given)
	}
	return string(written)
}

func (r recorded) Install([]byte) error { return nil }

func (r recorded) Call(_ context.Context, request []byte) (string, error) {
	answer, ok := r[sameJSON(request)]
	if !ok {
		return "", fmt.Errorf("Bun was not asked %.300s", request)
	}
	return answer, nil
}

type serverText struct {
	Name, Markdown string
	Written        struct{ Markdown string }
}

type serverPiece struct {
	Name, Markdown, Source, Place, Parent string
	Footnotes                             []string
}

func serverTexts(t *testing.T) (texts []serverText, pieces []serverPiece) {
	t.Helper()
	file, err := os.ReadFile("../testdata/server-text.json")
	if err != nil {
		t.Fatal(err)
	}
	given := struct {
		Texts  *[]serverText
		Pieces *[]serverPiece
	}{&texts, &pieces}
	if err := json.Unmarshal(file, &given); err != nil {
		t.Fatal(err)
	}
	return texts, pieces
}

var (
	sources = map[string]doctext.Source{"sent": doctext.Sent, "stored": doctext.Stored}
	places  = map[string]doctext.Place{"whole": doctext.Whole, "opening": doctext.Opening, "inside": doctext.Inside}
)

func TestTheEditorsCodeReadsAndWritesAsTheGoCode(t *testing.T) {
	t.Parallel()
	editor := editorcode.New(bunAnswers(t), pmdoc.ServedSchema)
	texts, pieces := serverTexts(t)
	for _, text := range texts {
		for name, source := range sources {
			compareCopies(t, editor, text.Name+", "+name, doctext.Piece{Markdown: text.Markdown, Source: source, Place: doctext.Whole, WriteBack: true})
		}
	}
	for _, given := range pieces {
		compareCopies(t, editor, given.Name+", "+given.Source+", "+given.Place, doctext.Piece{
			Markdown: given.Markdown, Source: sources[given.Source], Place: places[given.Place],
			Parent: given.Parent, Footnotes: given.Footnotes, WriteBack: true,
		})
	}
}

func readOne(t *testing.T, codec doctext.Codec, piece doctext.Piece) doctext.Reading {
	t.Helper()
	readings, err := codec.Read(t.Context(), []doctext.Piece{piece})
	if err != nil {
		t.Errorf("%.200q: %v", piece.Markdown, err)
		return doctext.Reading{Refused: err}
	}
	return readings[0]
}

var refusals = []error{
	pmdoc.ErrBlockHTML, pmdoc.ErrTooManyElements, pmdoc.ErrTablePadding, pmdoc.ErrUnknownElement, pmdoc.ErrBlockPointer, pmdoc.ErrSchema,
}

func kindOf(refused error) string {
	if refused == nil {
		return "taken"
	}
	for _, kind := range refusals {
		if errors.Is(refused, kind) {
			return kind.Error()
		}
	}
	return refused.Error()
}

func compareCopies(t *testing.T, editor doctext.Codec, name string, piece doctext.Piece) {
	t.Helper()
	got, want := readOne(t, editor, piece), readOne(t, doctext.Go(), piece)
	if kindOf(got.Refused) != kindOf(want.Refused) {
		t.Errorf("%s: refused with %v, want %v", name, got.Refused, want.Refused)
		return
	}
	if got.Open != want.Open || got.Links != want.Links || got.Counts.Cells != want.Counts.Cells {
		t.Errorf("%s: open %t, links %t, %d cells; want %t, %t, %d", name, got.Open, got.Links, got.Counts.Cells, want.Open, want.Links, want.Counts.Cells)
	}
	if !reflect.DeepEqual(brokenOf(got), brokenOf(want)) {
		t.Errorf("%s: the broken blocks are %+v, want %+v", name, got.Broken, want.Broken)
	}
	if want.Refused != nil {
		return
	}
	if given, held := blocksIn(t, got.Blocks), blocksIn(t, want.Blocks); given != held {
		t.Errorf("%s: the blocks are\n%s, want\n%s", name, given, held)
		return
	}
	if given, held := listed(got.Source), listed(want.Source); !slices.Equal(given, held) {
		t.Errorf("%s: the source is\n%v, want\n%v", name, given, held)
	}
	compareWritten(t, editor, name, piece, got, want)
}

func brokenOf(reading doctext.Reading) []doctext.BrokenBlock {
	return slices.Concat([]doctext.BrokenBlock{}, reading.Broken)
}

func blocksIn(t *testing.T, blocks []*pmdoc.Node) string {
	t.Helper()
	encoded, err := pmdoc.EncodeBlocks(blocks)
	if err != nil {
		t.Fatal(err)
	}
	var given any
	if err := json.Unmarshal(encoded, &given); err != nil {
		t.Fatal(err)
	}
	kept, err := json.Marshal(withoutNulls(given))
	if err != nil {
		t.Fatal(err)
	}
	return string(kept)
}

func withoutNulls(value any) any {
	switch value := value.(type) {
	case []any:
		for index := range value {
			value[index] = withoutNulls(value[index])
		}
	case map[string]any:
		for name := range value {
			if value[name] = withoutNulls(value[name]); value[name] == nil {
				delete(value, name)
			}
		}
		if attrs, ok := value["attrs"].(map[string]any); ok && len(attrs) == 0 {
			delete(value, "attrs")
		}
	}
	return value
}

func listed(source []pmdoc.SourceBlock) []string {
	var lines []string
	for _, block := range source {
		line := fmt.Sprintf("%s %s %q", block.Path, block.Type, block.SavedID)
		if block.Typed != nil {
			line += fmt.Sprintf(" %d-%d %v", block.Typed.From, block.Typed.To, block.Typed.Attributes)
		}
		lines = append(lines, line)
	}
	return lines
}

func compareWritten(t *testing.T, editor doctext.Codec, name string, piece doctext.Piece, got, want doctext.Reading) {
	t.Helper()
	if (got.Written == nil) != (want.Written == nil) {
		t.Errorf("%s: the text is %v, want %v", name, got.Written, want.Written)
	}
	if got.Written == nil || want.Written == nil {
		return
	}
	given, held := *got.Written, *want.Written
	if given.Same != held.Same {
		t.Errorf("%s: the text is the same %t (%v), want %t (%v)", name, given.Same, given.Refused, held.Same, held.Refused)
		return
	}
	if !given.Same || given.Markdown == held.Markdown {
		return
	}
	if words(given.Markdown) != words(held.Markdown) {
		t.Errorf("%s: the words are\n%q, want\n%q", name, words(given.Markdown), words(held.Markdown))
	}
	back := piece
	back.Markdown, back.Source, back.WriteBack = given.Markdown, doctext.Stored, false
	if read := readOne(t, doctext.Go(), back); blocksIn(t, read.Blocks) != blocksIn(t, want.Blocks) {
		t.Errorf("%s: the Go code reads the editor's text\n%q as\n%s, %v, want\n%s", name, given.Markdown, blocksIn(t, read.Blocks), read.Refused, blocksIn(t, want.Blocks))
	}
}

var escaped = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")

func words(markdown string) string {
	return strings.Join(strings.Fields(html.UnescapeString(escaped.ReplaceAllString(markdown, "$1"))), " ")
}

func TestTheEditorsCodeReadsTheGoCodesTexts(t *testing.T) {
	t.Parallel()
	editor := editorcode.New(bunAnswers(t), pmdoc.ServedSchema)
	texts, _ := serverTexts(t)
	compared := 0
	for _, text := range texts {
		if text.Written.Markdown == "" {
			continue
		}
		compared++
		for name, source := range sources {
			compareCopies(t, editor, text.Name+", as the Go code writes it, "+name, doctext.Piece{
				Markdown: text.Written.Markdown, Source: source, Place: doctext.Whole, WriteBack: true,
			})
		}
	}
	if compared == 0 {
		t.Error("no text of the fixtures is written otherwise")
	}
}
