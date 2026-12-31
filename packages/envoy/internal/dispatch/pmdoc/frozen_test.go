package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/units16cases"
)

func frozenFindAllUnits(haystack, needle []uint16) []int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return nil
	}
	matches := make([]int, 0)
	for start := 0; start <= len(haystack)-len(needle); start++ {
		if matched := true; matched {
			for offset, unit := range needle {
				if haystack[start+offset] != unit {
					matched = false
					break
				}
			}
			if matched {
				matches = append(matches, start)
			}
		}
	}
	return matches
}

func frozenFindAllRunes(haystack, needle []rune) []int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return nil
	}
	matches := make([]int, 0)
	for start := 0; start <= len(haystack)-len(needle); start++ {
		matched := true
		for offset, value := range needle {
			if haystack[start+offset] != value {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, start)
		}
	}
	return matches
}

func frozenMarkedQuoteOffsets(text, quote flattenedText) []int {
	normalizedText, textSpans := text.normalizedForm()
	needle, quoteSpans := quote.normalizedForm()
	var matches []int
	for _, offset := range frozenFindAllRunes(normalizedText, needle) {
		matched := true
		for index, quoteSpan := range quoteSpans {
			required := markupInRange(quote.marks, quoteSpan)
			if markupInRange(text.marks, textSpans[offset+index])&required != required {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, offset)
		}
	}
	return matches
}

func markedText(value string, marks []byte) flattenedText {
	units := text.Units16(value)
	flat := flattenedText{value: value, positions: make([]int, units), marks: make([]inlineMarkup, units), forms: &textForms{}}
	for unit := range units {
		flat.positions[unit] = unit
		if len(marks) > 0 {
			flat.marks[unit] = inlineMarkup(marks[unit%len(marks)] & 15)
		}
	}
	return flat
}

func requireMarkedQuoteMatchesFrozen(t *testing.T, value string, marks []byte, quoted string, quoteMarks []byte) (matches int) {
	t.Helper()
	flat, quote := markedText(value, marks), markedText(quoted, quoteMarks)
	var got []int
	for _, match := range streamedMarkedMatches(flat, &quote) {
		got = append(got, match.offset)
	}
	if want := frozenMarkedQuoteOffsets(flat, quote); !slices.Equal(got, want) {
		t.Fatalf("%q marked %v matches %q marked %v at %v, frozen %v", quoted, quoteMarks, value, marks, got, want)
	}
	return len(got)
}

func frozenImageAlt(alt string, context inlineContext) string {
	written := escapeTablePipes(strings.ReplaceAll(strings.ReplaceAll(alt, "]", "\\]"), "\r", "&#13;"), context.tableCell)
	writtenDepth := altReadsBack(written, alt, context)
	if writtenDepth == 2 {
		return written
	}
	var out strings.Builder
	for index := 0; index < len(alt); index++ {
		switch {
		case alt[index] == '\n':
			out.WriteString("&#10;")
		case alt[index] == '\r':
			out.WriteString("&#13;")
		case isASCIIPunctuation(alt[index]) && (alt[index] != '|' || !context.tableCell):
			out.WriteString(escaped(rune(alt[index])))
		default:
			out.WriteByte(alt[index])
		}
	}
	fallback := escapeTablePipes(out.String(), context.tableCell)
	if altReadsBack(fallback, alt, context) > writtenDepth {
		return fallback
	}
	return written
}

func frozenUpdateYText(txn *crdt.Transaction, ytext *crdt.YXmlText, want []*Node) error {
	operations, err := yTextDeltaInTransaction(ytext)
	if err != nil {
		return err
	}
	var current string
	for _, operation := range operations {
		value, ok := operation.Insert.(string)
		if !ok {
			return fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, operation.Insert)
		}
		current += value
	}

	var desired string
	for _, node := range want {
		if node.Type != "text" {
			return fmt.Errorf("%w: Yjs text wants %q", ErrSchema, node.Type)
		}
		desired += node.Text
	}
	index, remove, insert := simpleDiff(current, desired)
	if remove > 0 {
		ytext.Delete(txn, index, remove)
	}
	if insert != "" {
		ytext.Insert(txn, index, insert, nil)
	}

	actual, err := yTextDeltaInTransaction(ytext)
	if err != nil {
		return err
	}
	offset := 0
	for _, node := range want {
		length := text.Units16(node.Text)
		attributes, matches, err := textRangeMarks(actual, offset, length, node.Marks)
		if err != nil {
			return err
		}
		if !matches {
			ytext.Format(txn, offset, length, formatAttributes(attributes, node.Marks))
		}
		offset += length
	}
	return nil
}

func textRangeMarks(operations []crdt.Delta, from, length int, marks []Mark) (crdt.Attributes, bool, error) {
	to := from + length
	offset := 0
	matches := true
	attributes := make(crdt.Attributes)
	for _, operation := range operations {
		value, ok := operation.Insert.(string)
		if !ok {
			return nil, false, fmt.Errorf("%w: unsupported Yjs text embed %T", ErrSchema, operation.Insert)
		}
		end := offset + text.Units16(value)
		if from < end && offset < to {
			if !equalYMarks(operation.Attributes, marks) {
				matches = false
			}
			for key := range operation.Attributes {
				attributes[key] = nil
			}
		}
		offset = end
	}
	if offset != to && offset < to {
		return nil, false, fmt.Errorf("%w: Yjs text is shorter than target", ErrSchema)
	}
	return attributes, matches, nil
}

func frozenContext16(value string, from, to int) string {
	units := utf16.Encode([]rune(value))
	if splitsPair(units, from) {
		from--
	}
	if splitsPair(units, to) {
		to++
	}
	return string(utf16.Decode(units[from:to]))
}

func almostMatchingCorpus() (haystack, needle string) {
	const needleLength = 1 << 10
	block := strings.Repeat("a", needleLength-1) + "b"
	return strings.Repeat(block, (1<<20)/len(block)), strings.Repeat("a", needleLength)
}

func BenchmarkFindAllUnits(b *testing.B) {
	haystack, needle := almostMatchingCorpus()
	units, pattern := utf16.Encode([]rune(haystack)), utf16.Encode([]rune(needle))
	b.Run("live", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if matches := streamedUnitOffsets(units, pattern); len(matches) != 0 {
				b.Fatalf("found %d matches, want none", len(matches))
			}
		}
	})
	b.Run("frozen", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if matches := frozenFindAllUnits(units, pattern); len(matches) != 0 {
				b.Fatalf("found %d matches, want none", len(matches))
			}
		}
	})
}

func BenchmarkFindAllRunes(b *testing.B) {
	haystack, needle := almostMatchingCorpus()
	text, pattern := []rune(haystack), []rune(needle)
	b.Run("live", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if matches := streamedRuneOffsets(text, pattern); len(matches) != 0 {
				b.Fatalf("found %d matches, want none", len(matches))
			}
		}
	})
	b.Run("frozen", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if matches := frozenFindAllRunes(text, pattern); len(matches) != 0 {
				b.Fatalf("found %d matches, want none", len(matches))
			}
		}
	})
}

var imageAltBenchmarkAlts = []struct{ name, alt string }{
	{"no punctuation", "a plain alt text with no punctuation at all in it"},
	{"punctuation", "an alt [with] brackets, *stars*, `ticks` and a <tag> in it"},
}

func BenchmarkImageAlt(b *testing.B) {
	context := inlineContext{startsLine: true}
	for _, test := range imageAltBenchmarkAlts {
		b.Run(test.name, func(b *testing.B) {
			b.Run("live", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if written := imageAlt(test.alt, context); written == "" {
						b.Fatal("the alt was written as nothing")
					}
				}
			})
			b.Run("frozen", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if written := frozenImageAlt(test.alt, context); written == "" {
						b.Fatal("the alt was written as nothing")
					}
				}
			})
		})
	}
}

func markedRuns(prefix string, count int) []*Node {
	runs := make([]*Node, count)
	for index := range runs {
		runs[index] = &Node{Type: "text", Text: "x", Marks: []Mark{
			{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(fmt.Sprintf("%s%d", prefix, index)), By: Some("user:alice")}}},
		}}
	}
	return runs
}

func yTextOfRuns(runs []*Node) (*crdt.Doc, *crdt.YXmlText, error) {
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: runs}}})
	})
	if err != nil {
		return nil, nil, err
	}
	children := frag.Children()
	if len(children) != 1 {
		return nil, nil, fmt.Errorf("the document holds %d blocks, want one paragraph", len(children))
	}
	paragraph, ok := children[0].(*crdt.YXmlElement)
	if !ok {
		return nil, nil, fmt.Errorf("the document's block is %T, want a paragraph", children[0])
	}
	blockChildren := paragraph.Children()
	if len(blockChildren) != 1 {
		return nil, nil, fmt.Errorf("the paragraph holds %d children, want one text", len(blockChildren))
	}
	text, ok := blockChildren[0].(*crdt.YXmlText)
	if !ok {
		return nil, nil, fmt.Errorf("the paragraph's child is %T, want a text", blockChildren[0])
	}
	return doc, text, nil
}

func BenchmarkUpdateYText(b *testing.B) {
	for _, runs := range []int{10_000, 20_000} {
		for _, variant := range []struct {
			name   string
			update func(*crdt.Transaction, *crdt.YXmlText, []*Node) error
		}{
			{name: "live", update: func(txn *crdt.Transaction, text *crdt.YXmlText, want []*Node) error {
				return updateYText(txn, text, want, newStrictTexts())
			}},
			{name: "frozen", update: frozenUpdateYText},
		} {
			b.Run(fmt.Sprintf("%d/%s", runs, variant.name), func(b *testing.B) {
				doc, text, err := yTextOfRuns(markedRuns("seed", runs))
				if err != nil {
					b.Fatalf("build a Y text of %d runs: %v", runs, err)
				}
				wants := [2][]*Node{markedRuns("a", runs), markedRuns("b", runs)}
				turn := 0
				b.ReportAllocs()
				for b.Loop() {
					var err error
					doc.Transact(func(txn *crdt.Transaction) { err = variant.update(txn, text, wants[turn%2]) })
					if err != nil {
						b.Fatalf("update %d runs: %v", runs, err)
					}
					turn++
				}
			})
		}
	}
}

func TestContextsInAnyOrderAnswerLikeContext16(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7304, 15041))
	for range 2_000 {
		value := make([]rune, random.IntN(60))
		for index := range value {
			value[index] = []rune("a \n\u00e9\U0001f600")[random.IntN(5)]
		}
		around, units := contexts16{value: string(value)}, text.Units16(string(value))
		for range 8 {
			from := random.IntN(units + 1)
			to := from + random.IntN(units-from+40)
			if got, want := around.between(from, to), context16(string(value), from, min(units, to)); got != want {
				t.Fatalf("the context of %q from %d to %d is %q, want %q", string(value), from, to, got, want)
			}
		}
	}
}

func TestAnAmbiguousQuoteNamesItsPlacesLikeFrozenContext16(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7304, 15041))
	places := 0
	for range 300 {
		var markdown strings.Builder
		for range 1 + random.IntN(4) {
			markdown.WriteString("x")
			for range random.IntN(120) {
				markdown.WriteString([]string{"a", "b", " a", "\u00e9", "\U0001f600", "**a**"}[random.IntN(6)])
			}
			markdown.WriteString("\n\n")
		}
		doc, err := Parse(markdown.String())
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown.String(), err)
		}
		for _, quote := range []string{"a", "ab", "\U0001f600", "**a**", "a a"} {
			finder := NewQuoteFinder(doc)
			matches, err := finder.matches(quote)
			if err != nil {
				t.Fatalf("matches(%q): %v", quote, err)
			}
			if len(matches) < 2 {
				continue
			}
			value := finder.text.flattened().value
			want := make([]Candidate, 0, len(matches))
			for _, match := range matches {
				want = append(want, Candidate{
					Range:   match.Range,
					Context: frozenContext16(value, max(0, match.textFrom-40), min(text.Units16(value), match.textTo+40)),
				})
			}
			_, err = finder.Find(quote, nil, nil)
			var ambiguous *ErrTargetAmbiguous
			if !errors.As(err, &ambiguous) || !slices.Equal(ambiguous.Candidates, want) {
				t.Fatalf("%q in %q answers %#v, want the places %#v", quote, value, err, want)
			}
			places += len(want)
		}
	}
	if places < 1_000 {
		t.Fatalf("the draws hold %d ambiguous places, want at least 1,000", places)
	}
}

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAnAmbiguousQuoteReadsTheTextOnceForAllItsPlaces(t *testing.T) {
	const runes = 4_096
	doc, err := Parse(strings.Repeat("a", runes))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	before := findWork.Load()
	_, err = NewQuoteFinder(doc).Find("a", nil, nil)
	var ambiguous *ErrTargetAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != runes {
		t.Fatalf("a letter that the text holds %d times answers %v, want each place", runes, err)
	}
	if read := findWork.Load() - before; read != runes-41 {
		t.Errorf("the walk to the places' surroundings read %d bytes, want the %d before the last one's", read, runes-41)
	}
}

func context16Corpus() string {
	const sentence = "The reader writes a comment between blocks: naïve café 𝔸lpha 😀 quote. "
	return strings.Repeat(sentence, (1<<20)/len(sentence)+1)
}

func BenchmarkContext16(b *testing.B) {
	value := context16Corpus()
	const window = 80
	middle := text.Units16(value) / 2
	from, to := middle-window/2, middle+window/2
	b.Run("live", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if cut := context16(value, from, to); len(cut) < window {
				b.Fatalf("the cut is %d bytes, want at least the %d units asked for", len(cut), window)
			}
		}
	})
	b.Run("frozen", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if cut := frozenContext16(value, from, to); len(cut) < window {
				b.Fatalf("the cut is %d bytes, want at least the %d units asked for", len(cut), window)
			}
		}
	})
}

var findAllSeeds = []struct{ haystack, needle string }{
	{"Use `config` with care.", "Use `config`"},
	{"A **bold** statement.", "**bold**"},
	{"A __quiet__ statement.", "__quiet__"},
	{"Read [the guide](https://example.com).", "Read [the guide](https://example.com)"},
	{"See <https://example.com>.", "See <https://example.com>"},
	{"snakecase", "snake_case"},
	{"https://x/ab", "https://x/a_b"},
	{"- one\n- two\n", "one"},
	{"| one |\n| :--- |\n| two |\n", "one"},
	{"aaaaaaaa", "aaa"},
	{"aaab aaab aaab", "aaab"},
	{"short", "a needle longer than its haystack"},
	{"", ""},
	{"a", ""},
	{"", "a"},
	{"naïve café 𝔸lpha 😀 naïve", "naïve"},
	{"😀😀😀", "😀😀"},
	{"a\xffb\xffc", "\xffb"},
}

func FuzzFindAllUnitsMatchesFrozen(f *testing.F) {
	for _, seed := range findAllSeeds {
		f.Add(seed.haystack, seed.needle)
	}
	f.Fuzz(func(t *testing.T, haystack, needle string) {
		if len(haystack) > 16<<10 || len(needle) > 16<<10 {
			return
		}
		text, pattern := utf16.Encode([]rune(haystack)), utf16.Encode([]rune(needle))
		got, want := streamedUnitOffsets(text, pattern), frozenFindAllUnits(text, pattern)
		if !slices.Equal(got, want) {
			t.Fatalf("findAllUnits(%q, %q) = %v, frozen %v", haystack, needle, got, want)
		}
	})
}

func FuzzFindAllRunesMatchesFrozen(f *testing.F) {
	for _, seed := range findAllSeeds {
		f.Add(seed.haystack, seed.needle)
	}
	f.Fuzz(func(t *testing.T, haystack, needle string) {
		if len(haystack) > 16<<10 || len(needle) > 16<<10 {
			return
		}
		text, pattern := []rune(haystack), []rune(needle)
		got, want := streamedRuneOffsets(text, pattern), frozenFindAllRunes(text, pattern)
		if !slices.Equal(got, want) {
			t.Fatalf("findAllRunes(%q, %q) = %v, frozen %v", haystack, needle, got, want)
		}
	})
}

func FuzzMarkedQuoteMatchesFrozen(f *testing.F) {
	for _, seed := range findAllSeeds {
		f.Add(seed.haystack, []byte{2, 2, 0, 6}, 0, 3, []byte{2, 0})
		f.Add(seed.haystack+seed.needle, []byte{15}, len(seed.haystack), 200, []byte{1, 8, 4})
	}
	f.Add(strings.Repeat("a", 300), []byte{2}, 0, 130, []byte{2})
	f.Add(strings.Repeat("ab ", 100), []byte{2, 2, 0}, 3, 129, []byte{2, 0, 0})
	f.Fuzz(func(t *testing.T, value string, marks []byte, from, length int, quoteMarks []byte) {
		if len(value) > 4<<10 {
			return
		}
		runes := []rune(value)
		from = int(uint(from) % uint(len(runes)+1))
		length = int(uint(length) % uint(len(runes)-from+1))
		requireMarkedQuoteMatchesFrozen(t, value, marks, string(runes[from:from+length]), quoteMarks)
	})
}

func TestAMarkedQuoteMatchesWhereItsMarksHold(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(7304, 15041))
	matched, refused := 0, 0
	for range 4_000 {
		value := make([]rune, 1+random.IntN(400))
		alphabet := []rune("aaab 😀")[:1+random.IntN(6)]
		for index := range value {
			value[index] = alphabet[random.IntN(len(alphabet))]
		}
		// Long stretches of one mark set, so that long quotes match, with a few runes that lack a mark.
		marks := bytes.Repeat([]byte{byte(random.IntN(16))}, 2*len(value))
		for range random.IntN(4) {
			marks[random.IntN(len(marks))] = byte(random.IntN(16))
		}
		quoteMarks := make([]byte, 1+random.IntN(130))
		for index := range quoteMarks {
			quoteMarks[index] = byte(random.IntN(16)) & marks[0]
		}
		from := random.IntN(len(value))
		quoted := string(value[from : from+random.IntN(len(value)-from)+1])
		found := requireMarkedQuoteMatchesFrozen(t, string(value), marks, quoted, quoteMarks)
		matched += found
		refused += requireMarkedQuoteMatchesFrozen(t, string(value), marks, quoted, nil) - found
	}
	if matched == 0 || refused == 0 {
		t.Fatalf("the draws hold %d matches whose marks hold and %d whose marks do not, want both", matched, refused)
	}
}

// The check reads 64 runes at a time, and only where a rune lacks the mark. So the quotes here are longer than one or two such
// words and start at every rune of one, the texts end on a word's last rune and on the next one's first, and the plain runes lie
// alone, side by side and in two words that follow each other.
func TestAMarkedQuotesPlainRunesAreFoundAtEveryOffset(t *testing.T) {
	t.Parallel()
	for _, runes := range []int{192, 193, 257} {
		for _, length := range []int{1, 63, 64, 65, 128, 129, 191} {
			value, quoted := strings.Repeat("a", runes), strings.Repeat("a", length)
			for _, apart := range []int{0, 1, 64} {
				for plain := range runes - apart {
					marks := bytes.Repeat([]byte{2}, runes)
					marks[plain], marks[plain+apart] = 0, 0
					want := 0
					for offset := range runes - length + 1 {
						if !bytes.Contains(marks[offset:offset+length], []byte{0}) {
							want++
						}
					}
					if got := requireMarkedQuoteMatchesFrozen(t, value, marks, quoted, []byte{2}); got != want {
						t.Fatalf("a bold quote of %d runes matches %d times in %d bold runes without %d and %d, want %d", length, got, runes, plain, plain+apart, want)
					}
				}
			}
		}
	}
}

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAMarkedQuoteInARepeatedTextIsNotCheckedRuneByRune(t *testing.T) {
	const runes = 4_096
	for _, row := range []struct {
		name          string
		marks, quoted []byte
		matches       int
		words         uint64
	}{
		{"a bold quote of a bold text", []byte{2}, []byte{2}, runes/2 + 1, 0},
		{"a quote with no mark", []byte{0}, nil, runes/2 + 1, 0},
		{"every second rune bold in both", []byte{2, 0}, []byte{2, 0}, runes/4 + 1, runes/2/64 + 2},
		{"a bold quote of a text that is bold up to its last rune", append(bytes.Repeat([]byte{2}, runes-1), 0), []byte{2}, runes / 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			flat, quote := markedText(strings.Repeat("a", runes), row.marks), markedText(strings.Repeat("a", runes/2), row.quoted)
			before := findWork.Load()
			if matches := len(streamedMarkedMatches(flat, &quote)); matches != row.matches {
				t.Fatalf("the quote matches %d times, want %d", matches, row.matches)
			}
			if words, most := findWork.Load()-before, (runes/2+1)*row.words; words > most {
				t.Errorf("the marks took %d words of the text, want at most %d for each of %d places", words, row.words, runes/2+1)
			}
		})
	}
}

var imageAltSeeds = []string{
	"a[b", "[a]", "a\\", "a\\[b", "*a*", "`a`", "a&amp;b", "<b>", "a[b](u)",
	"a\n- b", "a\nb", "a\r\nb", "one|two", "one\\|two",
	"", "a plain alt", "plain words and spaces", "naïve café 𝔸lpha 😀",
	"![nested](u)", "a ~b~~ c", "a <span data-proof=\"comment\">b</span> c", "#", "a # b",
	"a&#13;b", "a\\&#13;b", "a&#10;b",
}

func FuzzImageAltMatchesFrozen(f *testing.F) {
	for _, alt := range imageAltSeeds {
		f.Add(alt)
	}
	f.Fuzz(func(t *testing.T, alt string) {
		if len(alt) > 256 {
			return
		}
		for _, context := range []inlineContext{{startsLine: true}, {heading: true}, {tableCell: true}} {
			if got, want := imageAlt(alt, context), frozenImageAlt(alt, context); got != want {
				t.Fatalf("imageAlt(%q, %+v) = %q, frozen %q", alt, context, got, want)
			}
		}
	})
}

var fuzzMarkSets = [][]Mark{
	nil,
	{{Type: "strong"}},
	{{Type: "emphasis"}},
	{{Type: "strong"}, {Type: "emphasis"}},
	{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.test/a"), Title: Null[string]()}}}},
	{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:alice")}}}},
}

func fuzzTextRuns(value string, salt int) ([]*Node, bool) {
	if value == "" || len(value) > 1<<10 || !utf8.ValidString(value) {
		return nil, false
	}
	runes := []rune(value)
	runs := make([]*Node, 0, len(runes))
	for index := 0; index < len(runes); {
		width := min(1+(index+salt)%3, len(runes)-index)
		runs = append(runs, &Node{
			Type:  "text",
			Text:  string(runes[index : index+width]),
			Marks: fuzzMarkSets[(index+salt)%len(fuzzMarkSets)],
		})
		index += width
	}
	return runs, true
}

var updateYTextSeeds = []struct {
	before, after string
	salt          uint8
}{
	{before: "abcdef", after: "abcdef", salt: 0},
	{before: "abcdef", after: "abcdefgh", salt: 1},
	{before: "abcdefgh", after: "abcd", salt: 2},
	{before: "abcdef", after: "abXYef", salt: 3},
	{before: "abcdef", after: "", salt: 4},
	{before: "", after: "abcdef", salt: 5},
	{before: "naïve café 😀", after: "naïve café 𝔸lpha", salt: 6},
	{before: "one two three four", after: "one two three four", salt: 7},
}

func FuzzUpdateYTextMatchesFrozen(f *testing.F) {
	for _, seed := range updateYTextSeeds {
		f.Add(seed.before, seed.after, seed.salt)
	}
	f.Fuzz(func(t *testing.T, before, after string, salt uint8) {
		held, ok := fuzzTextRuns(before, int(salt))
		if !ok {
			return
		}
		want, ok := fuzzTextRuns(after, int(salt)/2)
		if !ok {
			return
		}
		liveDoc, liveText, err := yTextOfRuns(held)
		if err != nil {
			return
		}
		frozenDoc, frozenText, err := yTextOfRuns(held)
		if err != nil {
			return
		}
		var liveErr, frozenErr error
		liveDoc.Transact(func(txn *crdt.Transaction) { liveErr = updateYText(txn, liveText, want, newStrictTexts()) })
		frozenDoc.Transact(func(txn *crdt.Transaction) { frozenErr = frozenUpdateYText(txn, frozenText, want) })
		if fmt.Sprint(liveErr) != fmt.Sprint(frozenErr) {
			t.Fatalf("updateYText(%q -> %q, salt %d) = %v, frozen %v", before, after, salt, liveErr, frozenErr)
		}
		var live, frozen []crdt.Delta
		var liveDeltaErr, frozenDeltaErr error
		liveDoc.Transact(func(txn *crdt.Transaction) { live, liveDeltaErr = yTextDeltaInTransaction(liveText) })
		frozenDoc.Transact(func(txn *crdt.Transaction) { frozen, frozenDeltaErr = yTextDeltaInTransaction(frozenText) })
		if fmt.Sprint(liveDeltaErr) != fmt.Sprint(frozenDeltaErr) {
			t.Fatalf("reading the texts back after %q -> %q (salt %d) = %v, frozen %v", before, after, salt, liveDeltaErr, frozenDeltaErr)
		}
		if !reflect.DeepEqual(live, frozen) {
			t.Fatalf("updateYText(%q -> %q, salt %d) left %v, frozen %v", before, after, salt, live, frozen)
		}
	})
}

func FuzzContext16MatchesFrozen(f *testing.F) {
	for _, value := range append([]string{"a" + pairA + "b"}, units16cases.Seeds...) {
		units := text.Units16(value)
		f.Add(value, 0, units)
		f.Add(value, units/2, units)
		f.Add(value, 1, units/2)
	}
	f.Fuzz(func(t *testing.T, value string, from, to int) {
		if len(value) > 16<<10 {
			return
		}
		units := text.Units16(value)
		from, to = int(uint(from)%uint(units+1)), int(uint(to)%uint(units+1))
		if from > to {
			from, to = to, from
		}
		if got, want := context16(value, from, to), frozenContext16(value, from, to); got != want {
			t.Fatalf("context16(%q, %d, %d) = %q, frozen %q", value, from, to, got, want)
		}
	})
}

func yTextDeltaInTransaction(text *crdt.YXmlText) ([]crdt.Delta, error) {
	return newStrictTexts().deltaOf(text)
}
