package sentence

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func parsed(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	doc, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return doc
}

func placeOf(t *testing.T, doc *pmdoc.Node, words ...string) pmdoc.Range {
	t.Helper()
	var place pmdoc.Range
	for index, each := range words {
		found, err := pmdoc.FindQuote(doc, each, nil)
		if err != nil {
			t.Fatalf("find %q: %v", each, err)
		}
		if index == 0 {
			place.From = found.From
		}
		place.To = found.To
	}
	return place
}

func spliced(t *testing.T, doc *pmdoc.Node, place pmdoc.Range, with string) *pmdoc.Node {
	t.Helper()
	valid, err := pmdoc.ValidateDocument(doc, "Splice")
	if err != nil {
		t.Fatal(err)
	}
	after, err := valid.Splice(place, parsed(t, with))
	if err != nil {
		t.Fatalf("put %q in the place of %v: %v", with, place, err)
	}
	return after
}

func TestAfterGivesTheChangedSentence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, before string
		words        []string
		with, want   string
	}{
		{"words replaced", "Bo reads. Ana is on leave every Friday in May. Cy writes.", []string{"Friday"}, "Monday",
			"Ana is on leave every Monday in May."},
		{"words deleted", "Bo reads. Ana is on leave every Friday in May. Cy writes.", []string{" in May"}, "",
			"Ana is on leave every Friday."},
		{"a whole sentence replaced", "Bo reads. Ana rests. Cy writes.", []string{"Ana rests."}, "Ana works!", "Ana works!"},
		{"a whole sentence deleted before another", "Bo reads. Ana rests. Cy writes.", []string{"Ana rests."}, "", ""},
		{"a whole sentence deleted at the end", "Bo reads. Ana rests.", []string{"Ana rests."}, "", ""},
		{"a whole paragraph deleted", "Bo reads.\n\nAna rests.\n\nCy writes.", []string{"Ana rests."}, "", ""},
		{"words over two sentences", "Bo reads. Ana rests now. Then Cy writes. Di sings.", []string{"now. Then"}, "while",
			"Ana rests while Cy writes."},
		{"words over two sentences that stay two", "Bo reads. Ana rests now. Then Cy writes. Di sings.", []string{"now. Then"},
			"here. There", "Ana rests here. There Cy writes."},
		{"words over two paragraphs", "Bo reads. Ana rests.\n\nCy writes a lot. Di sings.", []string{"rests.", "Cy writes"}, "writes",
			"Ana writes a lot."},
		{"two paragraphs in place of a word", "Bo reads. Ana rests now today. Di sings.", []string{"now"}, "a bit.\n\nAnd Ana works",
			"Ana rests \n\na bit.\n\nAnd Ana works\n\n today."},
		{"new words without the stop that went", "Bo reads. Ana rests. Cy writes. Di sings.", []string{"rests."}, "works",
			"Ana works Cy writes."},
		{"a whole sentence replaced without its stop", "Bo reads. Ana rests. Cy writes.", []string{"Ana rests."}, "Later",
			"Later Cy writes."},
		{"a cell with a number alone", "| Day | Count |\n| --- | --- |\n| Friday | 300 |\n", []string{"300"}, "400", "400"},
		{"a cell beside another", "| Day | Count |\n| --- | --- |\n| On Friday | 300 |\n", []string{"Friday"}, "Monday", "On Monday"},
		{"a heading", "# The Friday plan\n\nAna rests.", []string{"Friday"}, "Monday", "The Monday plan"},
		{"a list item", "- Bo reads\n- Ana rests on Friday\n- Cy writes", []string{"Friday"}, "Monday", "Ana rests on Monday"},
		{"a code line", "```go\na := 1\nlog(\"Hi. You. All.\")\nb := 2\n```", []string{"You"}, "Ana", `log("Hi. Ana. All.")`},
		{"an emoji in front", "Bo \U0001F600 reads. \U0001F680 Ana rests on Friday. Cy writes.", []string{"Friday"}, "Monday",
			"\U0001F680 Ana rests on Monday."},
		{"a stop inside inline code", "Bo reads. Run `go test ./...` before each merge. Cy writes.", []string{"each"}, "every",
			"Run go test ./... before every merge."},
		{"a stop after inline code", "Run `go test ./...`. Ana rests on Friday.", []string{"Friday"}, "Monday", "Ana rests on Monday."},
		{"an abbreviation with stops", "Bo reads. The U.S. office rests on Friday. Cy writes.", []string{"Friday"}, "Monday",
			"The U.S. office rests on Monday."},
		{"a closing quotation mark after the stop", `Bo says "Ana rests on Friday." Cy writes.`, []string{"Friday"}, "Monday",
			`Bo says "Ana rests on Monday."`},
		{"a hard break", "Bo reads\\\nAna rests on Friday\\\nCy writes", []string{"Friday"}, "Monday", "Ana rests on Monday"},
		{"new words with a hard break", "Bo reads. Ana rests on Friday. Cy writes.", []string{"rests on"}, "rests\\\non",
			"Ana rests\non Friday."},
		{"a picture in the sentence", "Bo reads. Ana ![a cat](https://example.com/cat.png)rests on Friday. Cy writes.", []string{"Friday"},
			"Monday", "Ana rests on Monday."},
		{"a number alone between two sentences", "Bo reads. 300. Ana rests.", []string{"300"}, "400", "400. Ana rests."},
		{"a question mark inside an address", "Bo reads. See `https://example.com/a.b?c=d` and https://example.com/a?b=c early. Cy writes.",
			[]string{"early"}, "late", "See https://example.com/a.b?c=d and https://example.com/a?b=c late."},
		{"an exclamation mark inside a word", "Bo reads. The test a != b fails early. Cy writes.", []string{"early"}, "late",
			"The test a != b fails late."},
		{"words in angle brackets beside the change", "Bo reads. Read the <KEY> of the issue early each <b>day</b>. Cy writes.",
			[]string{"early"}, "late", "Read the <KEY> of the issue late each <b>day</b>."},
		{"words in angle brackets with a stop in them", `Bo reads. Read <a title="Why? Now."> early. Cy writes.`, []string{"early"}, "late",
			`Read <a title="Why? Now."> late.`},
		{"new words in angle brackets", "Bo reads. Write it in the early form. Cy writes.", []string{"early"}, `<late> & "x"`,
			`Write it in the <late> & "x" form.`},
		{"words in angle brackets that go", "Bo reads. Read the <KEY> early. Cy writes.", []string{"the", "early"}, "it", "Read it."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := parsed(t, test.before)
			place := placeOf(t, before, test.words...)
			if got := After(before, spliced(t, before, place, test.with), place); got != test.want {
				t.Errorf("After = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAfterGivesTheSentenceOfInsertedWords(t *testing.T) {
	t.Parallel()
	doc := parsed(t, "Bo reads. Ana rests every long Friday. Cy writes.")
	if got := After(doc, doc, placeOf(t, doc, "long")); got != "Ana rests every long Friday." {
		t.Errorf("After = %q, want the sentence with the inserted word", got)
	}
}

func TestAfterKeepsTheLinesOfCode(t *testing.T) {
	t.Parallel()
	before := parsed(t, "```\na\nb\nc\n```")
	after := parsed(t, "```\na\nx\n\n  y\nc\n```")
	if got := After(before, after, placeOf(t, before, "b")); got != "x\n\n  y" {
		t.Errorf("After = %q, want the three lines in the place of one", got)
	}
}

func TestAfterCountsTextAndNotPositions(t *testing.T) {
	t.Parallel()
	before := parsed(t, "| Day | Count |\n| --- | --- |\n| Bo | 1 |\n| On Friday | 2 |\n")
	short := before.Children[0].Children[1]
	short.Children = short.Children[:1]
	after := parsed(t, "| Day | Count |\n| --- | --- |\n| Bo |  |\n| On Monday | 2 |\n")
	if got := After(before, after, placeOf(t, before, "Friday")); got != "On Monday" {
		t.Errorf("After = %q, want the changed cell", got)
	}
}

func TestAfterReadsASoftBreakAsASpace(t *testing.T) {
	t.Parallel()
	before := parsed(t, "Bo reads. Ana is on leave\\\nevery Friday in May. Cy writes.")
	soft := 0
	for _, node := range before.Children[0].Children {
		if node.Type == "hardbreak" {
			node.Attrs.Core = pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(true)}
			soft++
		}
	}
	if soft != 1 {
		t.Fatalf("the paragraph holds %d soft breaks, want one", soft)
	}
	place := placeOf(t, before, "Friday")

	if got, want := After(before, spliced(t, before, place, "Monday"), place), "Ana is on leave every Monday in May."; got != want {
		t.Errorf("After = %q, want %q", got, want)
	}
}

func TestAfterOfWhiteSpaceAloneGivesTheSentencesBesideIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, marked, with, want string }{
		{"between two sentences", "Bo reads.[ ]Ana rests. Cy writes.", "", "Bo reads.Ana rests."},
		{"between two sentences, among other spaces", "Bo reads. [ ] Ana rests.", "", "Bo reads.  Ana rests."},
		{"beside a no-break space", "Bo reads.\u00a0[ ]Ana rests.", "", "Bo reads.\u00a0Ana rests."},
		{"at the start of a document", "```\n[\t]go home\n```", "  ", "  go home"},
		{"at the end of a document", "```\ngo home[  ]\n```", " ", "go home "},
		{"a whole document", "```\n[  ]\n```", " ", ""},
		{"at the start of a block", "Bo reads.\n\n```\n[  ]go home\n```", "", "go home"},
		{"at the end of a block", "```\ngo home[  ]\n```\n\nCy writes.", "", "go home"},
		{"a part of an indent", "```\nif late\n  [  ]go home\n```", "", "  go home"},
		{"a line break of code", "```\nif late[\n]go home\nstay\n```", "", "if latego home"},
		{"a line break of code and the indent behind it", "```\nif late[\n  ]go home\n```", " ", "if late go home"},
		{"a space of code that becomes a line break", "```\nif late[ ]go home\n```", "\n", "if late\ngo home"},
		{"an empty line of code", "```\nif late\n[\n]go home\n```", "", "go home"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			marks := parsed(t, test.marked)
			space := pmdoc.Range{From: placeOf(t, marks, "[").From, To: placeOf(t, marks, "]").From - 1}
			before := parsed(t, strings.NewReplacer("[", "", "]", "").Replace(test.marked))
			valid, err := pmdoc.ValidateDocument(before, "Splice")
			if err != nil {
				t.Fatal(err)
			}
			paragraph := &pmdoc.Node{Type: "paragraph"}
			if test.with != "" {
				paragraph.Children = []*pmdoc.Node{{Type: "text", Text: test.with}}
			}
			after, err := valid.Splice(space, &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraph}})
			if err != nil {
				t.Fatal(err)
			}
			if got := After(before, after, space); got != test.want {
				t.Errorf("After = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAfterOfEveryPlaceIsWholeText(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"```\n\tgo\n\n  on \n```",
		"- Bo \U0001F600  reads.\n- \u00a0 Ana\n",
		"| A | \u00e9 |\n| --- | --- |\n|  | On \u00a0 |\n",
		"One\\\n\u2003 two <b> x</b>\n\n```\n  \n```",
	} {
		doc := parsed(t, markdown)
		valid, err := pmdoc.ValidateDocument(doc, "Splice")
		if err != nil {
			t.Fatal(err)
		}
		size, changed := 0, 0
		for _, block := range doc.Children {
			size += pmdoc.Size(block)
		}
		for from := range size + 1 {
			for to := from; to <= size; to++ {
				place := pmdoc.Range{From: from, To: to}
				if got := After(doc, doc, place); !utf8.ValidString(got) {
					t.Errorf("%q: After of the words at %v = %q, which is no whole text", markdown, place, got)
				}
				for _, with := range []string{"", "x"} {
					after, err := valid.Splice(place, parsed(t, with))
					if err != nil {
						continue
					}
					changed++
					if got := After(doc, after, place); !utf8.ValidString(got) {
						t.Errorf("%q: After of %q at %v = %q, which is no whole text", markdown, with, place, got)
					}
				}
			}
		}
		if changed < size {
			t.Errorf("%q: compared %d changes, fewer than its %d places", markdown, changed, size)
		}
	}
}

var (
	word       = regexp.MustCompile(`\S+`)
	onSentence = regexp.MustCompile(`[^\s.!?][^\n.!?]*[.!?]?[)\x{201d}]*`)
	samples    = []string{
		"Ana rests. Bo reads a book! Does Cy write? Di sings (at home.) Ed says \u201cgo on.\u201d Flo waits.",
		"One goes. Two stays.\n\nThree runs. Four walks.\n\nFive sits.",
		"# A plan\n\n- First part. Second part.\n- Third part\n\nLast words here.",
		"Ana \U0001F600 rests. Gus **reads** a paper. Cy\\\nwrites here. Di sings.",
		"Ana reads <KEY> now. Gus writes <b>less</b> today. <i>Di</i> sings.",
		"| Day | Work |\n| --- | --- |\n| Early. Later. | Rest now. |\n| 300 | Go on. |\n",
	}
)

func written(node *pmdoc.Node) string {
	switch node.Type {
	case "text":
		return node.Text
	case "hardbreak":
		return "\n"
	case "html":
		return node.Attrs.Core.(pmdoc.HTMLAttrs).Value.Value()
	}
	var parts []string
	for _, child := range node.Children {
		if part := written(child); part != "" {
			parts = append(parts, part)
		}
	}
	if node.Type == "paragraph" || node.Type == "heading" {
		return strings.Join(parts, "")
	}
	return strings.Join(parts, "\n\n")
}

func wordPlaces(doc *pmdoc.Node) []pmdoc.Range {
	var places []pmdoc.Range
	position := -1
	var visit func(node *pmdoc.Node)
	visit = func(node *pmdoc.Node) {
		for _, at := range word.FindAllStringIndex(node.Text, -1) {
			places = append(places, pmdoc.Range{
				From: position + text.Units16(node.Text[:at[0]]), To: position + text.Units16(node.Text[:at[1]]),
			})
		}
		if len(node.Children) == 0 {
			position += pmdoc.Size(node)
			return
		}
		position++
		for _, child := range node.Children {
			visit(child)
		}
		position++
	}
	visit(doc)
	return places
}

func TestAfterKeepsTheText(t *testing.T) {
	t.Parallel()
	for _, sample := range samples {
		before := parsed(t, sample)
		valid, err := pmdoc.ValidateDocument(before, "Splice")
		if err != nil {
			t.Fatal(err)
		}
		stood := map[string]bool{}
		for _, sentence := range onSentence.FindAllString(written(before), -1) {
			stood[strings.TrimSpace(sentence)] = true
		}
		places := wordPlaces(before)
		compared := 0
		for first := range places {
			for _, last := range places[first:] {
				place := pmdoc.Range{From: places[first].From, To: last.To}
				for _, with := range []string{"", "Monday"} {
					after, err := valid.Splice(place, parsed(t, with))
					if err != nil {
						continue
					}
					compared++
					now, want := written(after), ""
					from := -1
					for _, at := range onSentence.FindAllStringIndex(now, -1) {
						if stood[strings.TrimSpace(now[at[0]:at[1]])] {
							continue
						}
						if from < 0 {
							from = at[0]
						}
						want = strings.TrimSpace(now[from:at[1]])
					}
					if got := After(before, after, place); got != want {
						t.Fatalf("After = %q, want %q; the text is %q", got, want, now)
					}
				}
			}
		}
		if compared < len(places) {
			t.Errorf("%q: compared %d changes, fewer than its %d words", sample, compared, len(places))
		}
	}
}

func TestEnds(t *testing.T) {
	t.Parallel()
	for word, want := range map[string]bool{
		"rests.": true, "rests!": true, "rests?": true, "rests.)": true, "rests.\u201d": true, `"rests."`: true,
		"rests": false, "rests,": false, "U.S.": false, "(U.S.)": false, "e.g.": false, "v1.2": false, "Dr.": true,
	} {
		if got := Ends(word); got != want {
			t.Errorf("Ends(%q) = %v, want %v", word, got, want)
		}
	}
}
