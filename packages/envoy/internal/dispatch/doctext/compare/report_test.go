package compare_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func report(t *testing.T, editor doctext.Codec, texts ...string) compare.Report {
	t.Helper()
	return reportOf(t, doctext.Go(), editor, texts...)
}

func reportOf(t *testing.T, server, editor doctext.Codec, texts ...string) compare.Report {
	t.Helper()
	report := compare.NewReport(compare.Documents{Pmdoc: server, Editor: editor, Listed: compare.Spellings}, clocktest.New(time.Time{}))
	for _, text := range texts {
		report.Add(t.Context(), text)
		report.CountLargeParagraphs(t.Context(), text)
	}
	return *report
}

const secretWords = "zebra quokka 48151 {#marmot}"

func TestTheReportHoldsNoText(t *testing.T) {
	t.Parallel()
	texts := []string{
		"# zebra\n\nquokka **48151** zebra\n",
		"zebra\n\n<div>quokka</div>\n",
		":::callout{#marmot kind=\"note\" title=\"zebra\"}\nquokka 48151\n:::\n",
		"| zebra |\n| --- |\n| 48151 | quokka |\n",
		strings.Repeat("zebra quokka 48151 ", compare.LargeParagraph/18) + "\r\n*zebra*\r\n",
	}
	for name, editor := range map[string]doctext.Codec{
		"the same copy":           doctext.Go(),
		"another text":            rewriting(func(text string) string { return strings.ReplaceAll(text, "quokka", "quokka zebra") }),
		"another sign":            rewriting(func(text string) string { return strings.ReplaceAll(text, "zebra", "**zebra**") }),
		"a backslash":             rewriting(func(text string) string { return strings.ReplaceAll(text, "quokka", `\-quokka`) }),
		"no answer, in its words": silent(errors.New("no answer for zebra quokka 48151 #marmot")),
	} {
		printed, err := json.Marshal(report(t, editor, texts...))
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range strings.FieldsFunc(secretWords, func(sign rune) bool { return strings.ContainsRune(" {#}", sign) }) {
			if strings.Contains(string(printed), word) {
				t.Errorf("%s: the report holds %q: %s", name, word, printed)
			}
		}
	}
}

func TestTheReportCountsEachTextOnce(t *testing.T) {
	t.Parallel()
	same := report(t, doctext.Go(), "zebra\n", "zebra\n", "a 😀**b** c\n", "<div>a</div>\n")
	if same.Texts != 3 || same.SameAsAnother != 1 || same.Written != 2 || len(same.Faults) != 0 || same.WithoutAnswer != 0 || !same.Passed() {
		t.Errorf("three texts of which two can be written: %+v", same)
	}
	if same.RefusedByBoth["sent: block HTML"] != 1 {
		t.Errorf("one text is refused by both copies when it is sent: %v", same.RefusedByBoth)
	}
	if same.EmojiBesideMarks != (compare.FormCount{Texts: 1}) {
		t.Errorf("one text has an emoji beside a mark, and both copies write it alike: %+v", same.EmojiBesideMarks)
	}
	if none := report(t, doctext.Go()); none.Passed() {
		t.Error("a report over no text passes")
	}
	other := report(t, rewriting(func(text string) string { return strings.ReplaceAll(text, "b", "x") }), "a 😀**b** c\n", "zebu\n", "a\n")
	if other.Passed() || other.Faults[string(compare.ReadsOtherwise)] != 2 || other.EmojiBesideMarks != (compare.FormCount{Texts: 1, Different: 1}) {
		t.Errorf("two of three texts read back otherwise, one of them with an emoji beside a mark: %+v", other)
	}
	if unanswered := report(t, silent(context.DeadlineExceeded), "a\n"); unanswered.Passed() || unanswered.WithoutAnswer != 1 {
		t.Errorf("a call without an answer passes: %+v", unanswered)
	}
	if limited := report(t, silent(doctext.ErrLimit), "a\n", "b\n"); limited.Passed() || limited.Unanswered != (compare.Unanswered{PastLimit: 2}) {
		t.Errorf("two texts past the limit of the editor's code: %+v, want them counted apart", limited.Unanswered)
	}
}

func TestTheReportCountsTheFormsInWhichTheServersCopyDiffers(t *testing.T) {
	t.Parallel()
	endingQuotesAt := func(end string) doctexttest.Codec {
		return reading(func(read *doctext.Reading) {
			if block := &read.Source[0]; block.Type == "blockquote" {
				block.To = len(end)
			}
		})
	}
	editor := placing(func(places *doctext.Places) { places.Code = nil })
	editor.ReadFunc = endingQuotesAt("> zebra\n>").ReadFunc
	server := endingQuotesAt("> zebra")
	server.WriterNumber = doctext.Go().Writer()
	found := reportOf(t, server, editor, "---\nzebra: `ZOO-1`\n---\n", "> zebra\n>\n\nquokka\n", "> zebra\n>\n\nmarmot\n")
	code, places := map[string]int{"words like a reference in a code span in front matter": 1}, map[string]int{"an end before the last empty lines or link definitions of a quote, a list or an item": 2}
	if !maps.Equal(found.CodeForms, code) || !maps.Equal(found.PlaceForms, places) || !found.Passed() {
		t.Errorf("one text with other code and two with another end: %+v, want %v, %v and no fault", found, code, places)
	}
}

func TestAnEmojiStandsBesideAMark(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int{
		"a 😀**b** c\n": 1, "a **b😀** c\n": 1, "a **😀b** c\n": 1, "a **b**😀 c\n": 1, "*😀*\n": 1, "- a ~~b😀~~\n": 1,
		"a 😀 **b** c\n": 0, "a **b😀c** d\n": 0, "a ☺**b** c\n": 0, "a😀 b\n": 0, "a 😀[b](/c)\n": 0,
	} {
		if got := report(t, doctext.Go(), text).EmojiBesideMarks.Texts; got != want {
			t.Errorf("%q: %d texts with an emoji beside a mark, want %d", text, got, want)
		}
	}
}

func silent(err error) doctexttest.Codec {
	return doctexttest.Codec{ReadFunc: func(context.Context, []doctext.Piece) ([]doctext.Reading, error) { return nil, err }}
}

type timed struct {
	doctext.Codec
	clock *clocktest.Fake
}

func (c timed) Write(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	for _, run := range runs {
		if run.Place == doctext.Inside {
			c.clock.Advance(time.Duration(len(pmdoc.TextContent(run.Blocks[0]))) * time.Millisecond)
		}
	}
	return c.Codec.Write(ctx, runs)
}

func TestTheReportListsTheTenSlowestWritesOfOneBlock(t *testing.T) {
	t.Parallel()
	at := clocktest.New(time.Time{})
	report := compare.NewReport(compare.Documents{Pmdoc: doctext.Go(), Editor: timed{doctext.Go(), at}, Listed: compare.Spellings}, at)
	for length := 1; length <= 12; length++ {
		report.Add(t.Context(), "# A longer heading than each paragraph\n\n"+strings.Repeat("a", length)+"\n\n- b\n")
	}
	if len(report.SlowestWrites) != 10 {
		t.Fatalf("%d writes, want ten: %+v", len(report.SlowestWrites), report.SlowestWrites)
	}
	for index, write := range report.SlowestWrites {
		if want := 12 - index; write.Milliseconds != float64(want) || write.Bytes != want+1 {
			t.Errorf("write %d took %v ms for %d bytes, want %d ms for %d", index, write.Milliseconds, write.Bytes, want, want+1)
		}
	}
}
