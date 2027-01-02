package doctext_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func writer(number int) *int { return &number }

func storedBlocks(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole})
	if read.Refused != nil {
		t.Fatalf("%q: %v", markdown, read.Refused)
	}
	return read.Blocks
}

func sameDocument(t *testing.T, codec doctext.Codec, one, other doctext.Text) bool {
	t.Helper()
	same, err := doctext.SameDocument(t.Context(), codec, one, other)
	if err != nil {
		t.Fatal(err)
	}
	return same
}

func documentSum(t *testing.T, text, beside doctext.Text) [32]byte {
	t.Helper()
	sum, read, err := doctext.DocumentSum(t.Context(), doctext.Go(), text, beside.Writer)
	if err != nil || !read {
		t.Fatalf("the sum of %q: read %t, %v", text.Markdown, read, err)
	}
	return sum
}

func TestOneDocumentInTwoSpellings(t *testing.T) {
	t.Parallel()
	today, editor, before := writer(pmdoc.RendererVersion), writer(doctext.EditorWriter), writer(12)
	for _, row := range []struct {
		name, one, other string
		oneBy, otherBy   *int
		want             bool
	}{
		{name: "a paragraph in the other spelling", one: "a\n\n**1\\. Every**\n\nb\n", other: "a\n\n**1. Every**\n\nb\n", oneBy: today, otherBy: editor, want: true},
		{name: "the same number", one: "a\n\n**1\\. Every**\n\nb\n", other: "a\n\n**1. Every**\n\nb\n", oneBy: today, otherBy: today, want: true},
		{name: "another word", one: "a\n\nb\n", other: "a\n\nc\n", oneBy: today, otherBy: editor},
		{name: "a paragraph more", one: "a\n\nb\n", other: "a\n\nnew\n\nb\n", oneBy: today, otherBy: editor},
		{name: "a paragraph less", one: "a\n\nold\n\nb\n", other: "a\n\nb\n", oneBy: today, otherBy: editor},
		{name: "two blocks that change places", one: "a\n\nb\n", other: "b\n\na\n", oneBy: today, otherBy: editor},
		{name: "two blocks of one content, each in the other spelling", one: "**1\\. Every**\n\n**1. Every**\n", other: "**1. Every**\n\n**1\\. Every**\n", oneBy: editor, otherBy: today, want: true},
		{name: "an empty paragraph between two blocks", one: "a\n\nb\n", other: "a\n\n\n\nb\n", oneBy: today, otherBy: editor},
		{name: "an empty paragraph at the end", one: "a\n\nb\n", other: "a\n\nb\n\n\n", oneBy: today, otherBy: today},
		{name: "an empty paragraph in a quote", one: "> a\n>\n> b\n\nc\n", other: "> a\n>\n>\n>\n> b\n\nc\n", oneBy: today, otherBy: editor},
		{name: "a space on an empty line", one: "> a\n>\n> b\n\nc\n", other: "> a\n> \n> b\n\nc\n", oneBy: today, otherBy: editor, want: true},
		{name: "the empty lines of an older text", one: "a\n\n- first\n- second\n\n- third\n", other: "a\n\n- first\n\n- second\n\n- third\n", oneBy: today, otherBy: before, want: true},
		{name: "the empty lines of a text without a number", one: "a\n\nb\n", other: "a\n\n\n\nb\n", oneBy: today, want: true},
		{name: "a paragraph that the other list takes in", one: "- a\n\nb\n\nc\n", other: "- a\n\n  b\n\nc\n", oneBy: today, otherBy: editor},
		{name: "a list that the other list takes in", one: "* a\n\n- b\n\n- c\n\nd\n", other: "- a\n\n- b\n\n- c\n\nd\n", oneBy: today, otherBy: editor},
		{name: "a code block that is not closed", one: "```\na\n```\n\nb\n", other: "```\na\n\nb\n", oneBy: today, otherBy: editor},
		{name: "a block that is refused", one: "a\n\n- b\n\n  <div>\n\nc\n", other: "a\n\n* b\n\n  <div>\n\nc\n", oneBy: today, otherBy: editor},
		{name: "a block that is refused, beside one in the other spelling", one: "- b\n\n  <div>\n\n**1\\. Every**\n", other: "- b\n\n  <div>\n\n**1. Every**\n", oneBy: today, otherBy: editor, want: true},
		{name: "a reference to a footnote", one: "a\n\n**1\\. Every**[^n]\n\n[^n]: note\n", other: "a\n\n**1. Every**[^n]\n\n[^n]: note\n", oneBy: today, otherBy: editor, want: true},
		{name: "a reference to a footnote, and its text", one: "a\n\nEvery[^n]\n\n[^n]: note\n", other: "a\n\nEvery\\[^n]\n\n[^n]: note\n", oneBy: today, otherBy: editor},
		{name: "a link to an address that stands elsewhere", one: "a [b]\n\nc\n\n[b]: https://a.example\n", other: "a \\[b]\n\nc\n\n[b]: https://a.example\n", oneBy: today, otherBy: editor},
	} {
		one, other := doctext.Text{Markdown: row.one, Writer: row.oneBy}, doctext.Text{Markdown: row.other, Writer: row.otherBy}
		for name, same := range map[string]bool{
			"":                  sameDocument(t, doctext.Go(), one, other),
			", the other way":   sameDocument(t, doctext.Go(), other, one),
			", by another copy": sameDocument(t, doctexttest.Respelled(), one, other),
		} {
			if same != row.want {
				t.Errorf("%s%s: the same document is %t, want %t", row.name, name, same, row.want)
			}
		}
	}
}

// readWhole is what two texts read as a whole say of them, by another path than SameDocument's.
func readWhole(t *testing.T, one, other doctext.Text, emptyLines bool) bool {
	t.Helper()
	sums := func(markdown string) []string {
		blocks := storedBlocks(t, markdown)
		sums := make([]string, len(blocks))
		for index, block := range blocks {
			sums[index] = pmdoc.BlockSum(block)
		}
		return sums
	}
	layout := func(markdown string) string {
		lines := strings.Split(strings.TrimSuffix(markdown, "\n"), "\n")
		for index, line := range lines {
			if strings.Trim(line, " >") != "" {
				lines[index] = "x"
			} else {
				lines[index] = ""
			}
		}
		return strings.Join(lines, "\n")
	}
	return slices.Equal(sums(one.Markdown), sums(other.Markdown)) && (!emptyLines || layout(one.Markdown) == layout(other.Markdown))
}

func TestTwoTextsReadInPartsAreWhatTheyAreReadWhole(t *testing.T) {
	t.Parallel()
	kinds := []string{
		"one", "two", "[x] word", "**1. Every** case", "# one", "- one", "- one\n- two", "- one\n\n- two", "1. one\n\n   two", "- [x] one\n  - two",
		"> one\n>\n> - two", "```\none\n\ntwo\n```", ":::callout{#c%d kind=\"note\"}\none\n\n- two\n:::", "***", "- one\n\n  ```\n  two\n\n  one\n  ```",
		"| one |\n| --- |\n| two |", "one[^n]", "[^n]: one\n\n    two", "**1. Every**[^n]", "1984 was one", "",
	}
	random := rand.New(rand.NewPCG(1, 2))
	respell := strings.NewReplacer("**1\\. ", "**1. ", "\\[x]", "[x]", "[x] w", "\\[x] w")
	draw := func(chosen []int) doctext.Text {
		blocks := []*pmdoc.Node{}
		for index, kind := range chosen {
			if kinds[kind] == "" {
				blocks = append(blocks, &pmdoc.Node{Type: "paragraph"})
				continue
			}
			blocks = append(blocks, storedBlocks(t, strings.ReplaceAll(kinds[kind], "%d", fmt.Sprint(index))+"\n")...)
		}
		written := writeOne(t, doctext.Go(), doctext.Run{Blocks: blocks, Place: doctext.Whole})
		if written.Markdown == "" && written.Refused != nil {
			t.Fatalf("%v: %v", chosen, written.Refused)
		}
		return doctext.Text{Markdown: written.Markdown, Writer: writer(pmdoc.RendererVersion)}
	}
	verdicts := map[bool]int{}
	for range 3000 {
		chosen := make([]int, 1+random.IntN(6))
		for index := range chosen {
			chosen[index] = random.IntN(len(kinds))
		}
		changed := slices.Clone(chosen)
		switch at := random.IntN(len(chosen)); random.IntN(5) {
		case 0:
			changed[at] = random.IntN(len(kinds))
		case 1:
			changed = slices.Insert(changed, at, random.IntN(len(kinds)))
		case 2:
			changed = slices.Delete(changed, at, at+1)
		}
		if len(changed) == 0 {
			continue
		}
		one, other := draw(chosen), draw(changed)
		paragraphs := strings.Split(other.Markdown, "\n\n")
		for index, paragraph := range paragraphs {
			switch random.IntN(6) {
			case 0, 1, 2:
				paragraphs[index] = respell.Replace(paragraph)
			case 3:
				paragraphs[index] = strings.ReplaceAll("\n"+paragraph, "\n- ", "\n* ")[1:]
			}
		}
		other.Markdown = strings.Join(paragraphs, "\n\n")
		today := random.IntN(3) > 0
		if !today {
			other.Writer = nil
		}
		whole := readWhole(t, one, other, today)
		verdicts[whole]++
		for name, same := range map[string]bool{
			"read in parts": sameDocument(t, doctext.Go(), one, other), "read in parts, the other way": sameDocument(t, doctext.Go(), other, one),
			"by their sums": documentSum(t, one, other) == documentSum(t, other, one),
		} {
			if same != whole {
				t.Errorf("%s, the texts are the same document: %t; read whole: %t\n%q\n%q", name, same, whole, one.Markdown, other.Markdown)
			}
		}
	}
	if verdicts[true] < 300 || verdicts[false] < 300 {
		t.Errorf("the drawn texts are one document %d times and two documents %d times; want each often", verdicts[true], verdicts[false])
	}
}

func TestOnlyBlocksWhoseBytesDifferAreRead(t *testing.T) {
	t.Parallel()
	paragraphs := make([]string, 400)
	for index := range paragraphs {
		paragraphs[index] = fmt.Sprintf("paragraph %d", index)
	}
	paragraphs[3], paragraphs[350] = "**1\\. Every** case", "**2\\. Every** case"
	document := strings.Join(paragraphs, "\n\n") + "\n"
	for _, row := range []struct {
		name, other  string
		same         bool
		calls, bytes int
	}{
		{name: "the same text", other: document, same: true},
		{name: "two blocks in the other spelling", other: strings.ReplaceAll(document, "\\.", "."), same: true, calls: 2, bytes: 78},
		{name: "two other blocks", other: strings.ReplaceAll(document, "Every", "Each"), calls: 1, bytes: 39},
		{name: "one block more, and another block changed", other: strings.ReplaceAll(document, "Every", "Each") + "\nnew\n", calls: 1, bytes: 39},
		{name: "one block more", other: strings.Replace(document, "paragraph 9\n", "paragraph 9\n\nnew\n", 1), calls: 1, bytes: 5},
	} {
		calls, bytes := 0, 0
		codec := doctexttest.Codec{ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			calls++
			for _, piece := range pieces {
				bytes += len(piece.Markdown)
			}
			return doctext.Go().Read(ctx, pieces)
		}}
		today := writer(pmdoc.RendererVersion)
		same := sameDocument(t, codec, doctext.Text{Markdown: document, Writer: today}, doctext.Text{Markdown: row.other, Writer: today})
		if same != row.same || calls != row.calls || bytes > row.bytes {
			t.Errorf("%s: the same document %t after %d calls for %d bytes; want %t after %d for at most %d", row.name, same, calls, bytes, row.same, row.calls, row.bytes)
		}
	}
}

func TestACodecWithoutAnAnswerSaysNothingOfTwoTexts(t *testing.T) {
	t.Parallel()
	_, err := doctext.SameDocument(t.Context(), doctexttest.Failing(doctext.ErrLimit), doctext.Text{Markdown: "a\n"}, doctext.Text{Markdown: "b\n"})
	if !errors.Is(err, doctext.ErrLimit) {
		t.Errorf("the comparison ends in %v, want %v", err, doctext.ErrLimit)
	}
	if _, _, err := doctext.DocumentSum(t.Context(), doctexttest.Failing(doctext.ErrLimit), doctext.Text{Markdown: "a\n"}, nil); !errors.Is(err, doctext.ErrLimit) {
		t.Errorf("the sum ends in %v, want %v", err, doctext.ErrLimit)
	}
	if _, read, err := doctext.DocumentSum(t.Context(), doctext.Go(), doctext.Text{Markdown: ":::future{#a}\nBody.\n:::\n"}, nil); read || err != nil {
		t.Errorf("the sum of a text with an unknown block: read %t, %v", read, err)
	}
}

func TestAnotherWriterIsEachOtherNumber(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		stamp *int
		want  bool
	}{{nil, true}, {writer(12), true}, {writer(pmdoc.RendererVersion), true}, {writer(doctext.EditorWriter), false}} {
		if other := doctext.OtherWriter(doctexttest.Respelled(), row.stamp); other != row.want {
			t.Errorf("another writer than the editor: %t, want %t", other, row.want)
		}
	}
}
