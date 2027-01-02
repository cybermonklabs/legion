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
	"unicode"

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

const (
	spelledOtherwise = "an address is spelled with other words"
	startsElsewhere  = "the words of a task start behind the line end that follows their box"
	readsOtherwise   = "the editor's text reads back otherwise, so a change there is refused"
	keepsOtherBlocks = "a refused stored text keeps other blocks, since the two parsers cut it otherwise"
)

var accepted = map[string][]string{
	spelledOtherwise: {
		"corpus/bare-address-after-punctuation.md",
		"corpus/bare-addresses-each-with-its-own-host.md",
		"corpus/email-autolinks-in-a-spec.md",
		"corpus/link-addresses-after-a-bracket-no-link-opens.md",
		"corpus/links-followed-by-a-word-or-an-email.md",
		"corpus/standalone-issue-queries.md",
		"corpus/writer-spells-a-flanked-letter-after-a-backslash.md",
	},
	keepsOtherBlocks: {
		"an old opener, stored, whole",
		"corpus-errors/quoted-paragraph-then-a-tab-indented-block-tag.md",
		"corpus-errors/quoted-paragraph-then-a-tab-indented-comment.md",
	},
	startsElsewhere: {
		"corpus/task-markers.md",
	},
	readsOtherwise: {
		"corpus/callout-nested.md",
		"corpus/callout.md",
		"corpus/definition-items-spaced-around-callouts-holding-an-unclosed-fence.md",
		"corpus/footnote-placement.md",
		"corpus/generated-indented-code-g21-g10436-round6.md",
		"corpus/generated-indented-code-g21-g11819-round6.md",
		"corpus/generated-indented-code-g21-g7991-round6.md",
		"corpus/generated-indented-code-g21-g9089-round6.md",
		"corpus/generated-indented-code-g21-g9305-round6.md",
		"corpus/generated-indented-code-g21-g9745-round6.md",
		"corpus/generated-indented-code-g22-g1471-round6.md",
		"corpus/generated-indented-code-g22-g6351-round6.md",
		"corpus/generated-indented-code-g22-g6776-round6.md",
		"corpus/generated-indented-code-g22-g7832-round6.md",
		"corpus/leaf-marks-in-one-document.md",
		"corpus/links-around-more-than-one-image.md",
		"corpus/links-holding-an-autolink.md",
		"corpus/list-spacing-in-containers.md",
		"corpus/marks-on-addresses-before-inline-html.md",
		"corpus/marks-on-footnote-references.md",
		"corpus/marks-on-images.md",
		"corpus/marks-on-inline-html.md",
		"corpus/nested-code.md",
		"corpus/ordered-list-prefixes.md",
		"corpus/quoted-definition-fences-over-two-blank-lines.md",
		"corpus/quoted-definition-first-items.md",
		"corpus/quoted-item-typed-blocks-ending-in-blank-lines.md",
		"corpus/quoted-items-spaced-around-callouts-holding-an-unclosed-fence.md",
		"corpus/quoted-lists-before-a-container-in-an-outer-quote.md",
		"corpus/quoted-lists-in-quoted-typed-blocks.md",
		"corpus/quoted-typed-block-inner-list-ends.md",
		"corpus/quoted-typed-block-list-ends.md",
		"corpus/sublists-under-words-opening-with-a-block.md",
		"corpus/tight-quote-markers-with-a-tab-at-the-item-content.md",
		"corpus/typed-block-items-before-a-container.md",
		"corpus/typed-block-list-ending-in-a-line-of-spaces.md",
		"corpus/typed-block-opening-a-list-item-then-blank-lines.md",
		"corpus/unclosed-fences-before-the-next-block.md",
	},
}

type comparison struct {
	*testing.T
	editor doctext.Codec
	name   string
}

func (c comparison) differs(kind, format string, values ...any) {
	c.Helper()
	if !slices.Contains(accepted[kind], c.name) {
		c.Errorf("%s: %s: %s", c.name, kind, fmt.Sprintf(format, values...))
	}
}

func TestTheEditorsCodeReadsAndWritesAsTheGoCode(t *testing.T) {
	t.Parallel()
	editor := editorcode.New(bunAnswers(t), pmdoc.ServedSchema)
	texts, pieces := serverTexts(t)
	rewritten := 0
	for _, text := range texts {
		markdowns := []string{text.Markdown}
		if text.Written.Markdown != "" {
			markdowns = append(markdowns, text.Written.Markdown)
			rewritten++
		}
		for _, markdown := range markdowns {
			for _, source := range sources {
				comparison{t, editor, text.Name}.of(doctext.Piece{Markdown: markdown, Source: source, Place: doctext.Whole, WriteBack: true})
			}
		}
	}
	if rewritten == 0 {
		t.Error("the Go code writes no text of the fixtures otherwise")
	}
	for _, given := range pieces {
		comparison{t, editor, given.Name + ", " + given.Source + ", " + given.Place}.of(doctext.Piece{
			Markdown: given.Markdown, Source: sources[given.Source], Place: places[given.Place],
			Parent: given.Parent, Footnotes: given.Footnotes, WriteBack: true,
		})
	}
}

func TestBothCodesKnowFromWhichSizeEveryBackslashStays(t *testing.T) {
	t.Parallel()
	editor := editorcode.New(bunAnswers(t), pmdoc.ServedSchema)
	for bytes, opening := range map[int]string{doctext.EveryEscapeBytes - 1: "a_b ", doctext.EveryEscapeBytes: `a\_b `} {
		filler := strings.Repeat("w", bytes-len(`a\_b `)) + "\n"
		read := readOne(t, editor, doctext.Piece{Markdown: "a_b " + filler, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true})
		if read.Written == nil || !read.Written.Same || read.Written.Markdown != opening+filler {
			t.Errorf("a paragraph of %d bytes with every backslash is written as %.40v, want it to open with %q", bytes, read.Written, opening)
		}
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

func (c comparison) of(piece doctext.Piece) {
	c.Helper()
	t, name := c.T, fmt.Sprintf("%s: %.60q", c.name, piece.Markdown)
	got, want := readOne(t, c.editor, piece), readOne(t, doctext.Go(), piece)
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
	if given, held := blocksIn(t, got.Blocks), blocksIn(t, want.Blocks); given != held {
		if want.Refused != nil {
			c.differs(keepsOtherBlocks, "the blocks are\n%s, want\n%s", given, held)
			return
		}
		t.Errorf("%s: the blocks are\n%s, want\n%s", name, given, held)
		return
	}
	if given, held := sumsOf(got.Blocks), sumsOf(want.Blocks); !slices.Equal(given, held) {
		t.Errorf("%s: the sums of the blocks are %v, want %v", name, given, held)
	}
	if want.Refused != nil {
		if !slices.Equal(got.Starts, want.Starts) {
			t.Errorf("%s: the blocks of the refused text start at %v, want %v", name, got.Starts, want.Starts)
		}
		return
	}
	if given, held := listed(got.Source), listed(want.Source); !slices.Equal(given, held) {
		t.Errorf("%s: the source is\n%v, want\n%v", name, given, held)
	}
	if given, held := startsOf(got.Source), startsOf(want.Source); !slices.Equal(given, held) {
		c.differs(startsElsewhere, "the blocks start at %v, want %v", given, held)
	}
	if given, held := endsIn(piece.Markdown, got.Source), endsIn(piece.Markdown, want.Source); !slices.Equal(given, held) {
		t.Errorf("%s: the blocks end at %v, want %v", name, given, held)
	}
	c.ofTexts(piece, got, want)
}

func brokenOf(reading doctext.Reading) []doctext.BrokenBlock {
	return slices.Concat([]doctext.BrokenBlock{}, reading.Broken)
}

func sumsOf(blocks []*pmdoc.Node) []string {
	var sums []string
	for _, block := range blocks {
		sums = append(sums, pmdoc.BlockSum(block))
	}
	return sums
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
			line += fmt.Sprintf(" %v", block.Typed.Attributes)
		}
		lines = append(lines, line)
	}
	return lines
}

func startsOf(source []pmdoc.SourceBlock) []int {
	var starts []int
	for _, block := range source {
		starts = append(starts, block.From)
	}
	return starts
}

func endsIn(markdown string, source []pmdoc.SourceBlock) []int {
	var ends []int
	for _, block := range source {
		end := max(block.To, 0)
		ends = append(ends, len(strings.TrimRight(markdown[:end], " \t>\n:")))
	}
	return ends
}

func (c comparison) ofTexts(piece doctext.Piece, got, want doctext.Reading) {
	c.Helper()
	if got.Open && got.Written == nil {
		return
	}
	if (got.Written == nil) != (want.Written == nil) {
		c.Errorf("%s: the text is %v, want %v", c.name, got.Written, want.Written)
		return
	}
	if got.Written == nil {
		return
	}
	given, held := *got.Written, *want.Written
	if given.Same != held.Same {
		c.differs(readsOtherwise, "the text is the same %t (%v), want %t (%v)", given.Same, given.Refused, held.Same, held.Refused)
		return
	}
	if !given.Same || given.Markdown == held.Markdown {
		return
	}
	if words(given.Markdown) != words(held.Markdown) {
		c.differs(spelledOtherwise, "the words are\n%q, want\n%q", words(given.Markdown), words(held.Markdown))
	}
	back := piece
	back.Markdown, back.Source, back.WriteBack = given.Markdown, doctext.Stored, false
	read := readOne(c.T, doctext.Go(), back)
	if given, held := blocksIn(c.T, read.Blocks), blocksIn(c.T, want.Blocks); given != held {
		c.Errorf("%s: the Go code reads the editor's text\n%q as\n%s, %v, want\n%s", c.name, back.Markdown, given, read.Refused, held)
	}
}

var escaped = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")

func words(markdown string) string {
	return strings.Join(strings.FieldsFunc(html.UnescapeString(escaped.ReplaceAllString(markdown, "$1")), func(sign rune) bool {
		return !unicode.IsLetter(sign) && !unicode.IsNumber(sign)
	}), " ")
}
