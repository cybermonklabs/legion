package pmdoc

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
)

func stampIdentified(id string, node *Node) *Node {
	node.SetID(id)
	return node
}

// This live ask is valid before settlement, but a heading breaks the display
// rule for an ask's children. The display reader draws its fences separately.
func stampSplitDirective(body *Node) *Node {
	return stampIdentified("ask-block", &Node{Type: "ask", Children: []*Node{
		body, {Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{synthText("Other")}},
	}})
}

func stampLog(t *testing.T) (*slog.Logger, *logtest.Buffer) {
	t.Helper()
	var output logtest.Buffer
	return slog.New(slog.NewJSONHandler(&output, nil)).With("artifact_id", "stamp-fixture"), &output
}

func requireStampWarnings(t *testing.T, output *logtest.Buffer, wants ...map[string]any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(output.String()))
	for i, want := range wants {
		var got map[string]any
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("missing WARN %d with fields %v: %v", i+1, want, err)
		}
		if got["level"] != "WARN" || got["artifact_id"] != "stamp-fixture" {
			t.Errorf("warning %d has level %v and artifact_id %v, want WARN for stamp-fixture", i+1, got["level"], got["artifact_id"])
		}
		for key, value := range want {
			if got[key] != value {
				t.Errorf("warning %d field %s = %v, want %v", i+1, key, got[key], value)
			}
		}
	}
	var extra map[string]any
	if err := dec.Decode(&extra); err == nil {
		t.Errorf("unexpected stamp warning: %v", extra)
	}
}

type stampedText struct {
	block, offset int // textblock ordinal and UTF-16 offset
	text          string
	marks         []Mark
}

func (s stampedText) String() string {
	return fmt.Sprintf("textblock %d offset %d %q %v", s.block, s.offset, s.text, s.marks)
}

func stampedAnchorText(t *testing.T, served *Node) []stampedText {
	t.Helper()
	var got []stampedText
	ordinal := 0
	Walk(served, func(n *Node) bool {
		if !IsTextblock(n.Type) {
			return true
		}
		offset := 0
		for _, child := range n.Children {
			var marks []Mark
			for _, mark := range child.Marks {
				if anchorMarkTypes[mark.Type] {
					marks = append(marks, mark)
				}
			}
			if len(marks) != 0 {
				if child.Type != "text" {
					t.Errorf("%s in textblock %d has anchor marks %v; only text carries them", child.Type, ordinal, marks)
				}
				got = append(got, stampedText{ordinal, offset, child.Text, marks})
			}
			offset += len16(TextContent(child))
		}
		ordinal++
		return true
	})
	return got
}

// Collect requests from the live marks, joining adjacent runs of one mark across
// formatting boundaries but starting a new segment at a hard break or textblock.
func renderStampFixture(t *testing.T, live *Node, records map[string]map[string]any) (string, []BlockOffset, []AnchorMarkSegment) {
	t.Helper()
	var wants []RenderSourceSegment
	var marks []Mark
	ordinal := 0
	Walk(live, func(n *Node) bool {
		if !IsTextblock(n.Type) {
			return true
		}
		offset := 0
		starts := len(wants)
		for _, child := range n.Children {
			end := offset + len16(TextContent(child))
			for _, mark := range child.Marks {
				if !anchorMarkTypes[mark.Type] {
					continue
				}
				for attr, value := range records[mark.Attrs.ID().Value()] {
					mark = mark.WithAttr(attr, value)
				}
				joined := false
				for i := starts; i < len(wants); i++ {
					if wants[i].To == offset && sameMark(marks[i], mark) {
						wants[i].To = end
						joined = true
						break
					}
				}
				if !joined {
					wants = append(wants, RenderSourceSegment{Textblock: ordinal, From: offset, To: end})
					marks = append(marks, mark)
				}
			}
			offset = end
		}
		ordinal++
		return true
	})
	if len(wants) == 0 {
		t.Fatal("live fixture has no mark segments")
	}
	markdown, _, blocks, ranges, err := RenderWithSources(live, wants)
	if err != nil {
		t.Fatalf("RenderWithSources: %v", err)
	}
	if len(ranges) != len(wants) {
		t.Fatalf("RenderWithSources returned %d ranges for %d segments", len(ranges), len(wants))
	}
	segments := make([]AnchorMarkSegment, len(ranges))
	for i, span := range ranges {
		if !span.OK {
			t.Fatalf("live mark %v drew no bytes for %+v in %q", marks[i], wants[i], markdown)
		}
		segments[i] = AnchorMarkSegment{Mark: marks[i], Range: span}
	}
	return markdown, blocks, segments
}

func TestStampAnchorMarks(t *testing.T) {
	t.Parallel()
	comment := writtenCommentMark("c1")
	marked := func(value string) *Node { return synthText(value, comment) }
	prose := func(children ...*Node) *Node { return synthDoc(synthParagraph(children...)) }
	code := func(children ...*Node) *Node { return synthDoc(&Node{Type: "code_block", Children: children}) }
	list := func(children ...*Node) *Node {
		node := &Node{Type: "bullet_list"}
		for _, child := range children {
			node.Children = append(node.Children, &Node{Type: "list_item", Children: []*Node{synthParagraph(child)}})
		}
		return node
	}
	at := func(block, offset int, text string) stampedText {
		return stampedText{block, offset, text, []Mark{comment}}
	}
	single := func(block, offset int, text string) []stampedText { return []stampedText{at(block, offset, text)} }
	strong, emphasis := Mark{Type: "strong"}, Mark{Type: "emphasis"}
	inlineCode := Mark{Type: "inlineCode"}
	link := func(url string) Mark {
		return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}}
	}
	const bare, angle = "https://example.com/docs", "https://x.com/a`b"
	const replaced = "2026-01-02T03:04:05Z"
	suggestion := Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some("s1"), By: Some("user:bob"), Kind: Some("replace")}}}
	records := map[string]map[string]any{"c1": {"resolved": true}, "s1": {"status": "pending", "content": "new", "createdAt": replaced}}
	otherComment := writtenCommentMark("a1")
	enrichedComment := writtenCommentMark("c1").WithAttr("resolved", true)
	enrichedSuggestion := Mark{Type: suggestion.Type, Attrs: MarkAttrs{Core: SuggestionMarkAttrs{
		ID: Some("s1"), By: Some("user:bob"), Kind: Some("replace"), Status: Some("pending"), Content: Some("new"), CreatedAt: Some(replaced),
	}}}

	unreadable, err := Parse(unreadableRun + "lorem ipsum\n")
	if err != nil {
		t.Fatal(err)
	}
	children := unreadable.Children[0].Children
	last := children[len(children)-1]
	if !strings.HasSuffix(last.Text, "lorem ipsum") {
		t.Fatalf("unreadableRun ended with %q, want lorem ipsum", last.Text)
	}
	last.Text = strings.TrimSuffix(last.Text, "lorem ipsum")
	unreadable.Children[0].Children = append(children, marked("lorem ipsum"))

	table := &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{synthParagraph(synthText("h"))}}}},
		{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{synthParagraph(synthText("a|"), marked("cell"))}}}},
	}}
	noSources := func() *Node {
		// Lone CRs in inline code are written as LFs; the display read splits
		// those lines, including a source-less literal directive fence.
		return synthParagraph(synthText("lead\r\r:::", inlineCode), synthText("mystery", inlineCode, comment), synthText("\rbody\r\r:::", inlineCode))
	}

	for _, row := range []struct {
		name      string
		live      *Node
		want      []stampedText
		spelled   string // exact Markdown where the writer branch matters
		warn      bool
		noSources bool
		breaks    int
		ids       []string
		records   map[string]map[string]any
	}{
		{name: "middle code space", live: code(synthText("a "), marked(" "), synthText(" b")), want: single(0, 2, " "), spelled: "```\na   b\n```\n"},
		{name: "after code CRLF", live: code(synthText("a\r\n"), marked("b"), synthText("c")), want: single(0, 2, "b"), spelled: "```\na\r\nbc\n```\n"},
		{name: "CR of code CRLF", live: code(synthText("a"), marked("\r"), synthText("\nbc")), want: single(0, 1, "\n"), spelled: "```\na\r\nbc\n```\n"},
		{name: "code language prefix", live: synthDoc(&Node{
			Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("g\no")}}, Children: []*Node{marked("body")},
		}), want: single(0, 2, "body"), spelled: "```g\no\nbody\n```\n"},
		{name: "respelling restores first writing", live: unreadable, want: single(0, -1, "lorem ipsum")},
		{name: "respelling keeps later writing", live: prose(synthText("Note:", emphasis, strong), synthText(" ", emphasis), synthText("see below", emphasis, comment)), want: single(0, 6, "see below"), spelled: "***Note:** see below*\n"},
		{name: "lone CRs split the paragraph", live: synthDoc(stampIdentified("split", synthParagraph(synthText("a\r\rb", inlineCode, comment)))), want: []stampedText{at(0, 1, "a"), at(1, 0, "b")}, ids: []string{"", ""}},
		{name: "two paragraphs with line feeds", live: synthDoc(synthParagraph(synthText("a\n"), marked("b")), synthParagraph(synthText("a\nb\n"))), want: single(0, 2, "b"), breaks: 2},
		{name: "adjacent lists with equal final items", live: synthDoc(list(synthText("a\n"), synthText("b c"), synthText("hit")), list(synthText("ab\n"), synthText("c"), marked("hit"))), want: single(5, 0, "hit")},
		{name: "escaped asterisks", live: prose(marked("**not"), synthText(" bold**")), want: single(0, 0, "**not"), spelled: `\*\*not bold\*\*` + "\n"},
		{name: "escaped link punctuation", live: prose(marked("[not"), synthText(" link](x)")), want: single(0, 0, "[not"), spelled: `\[not link]\(x)` + "\n"},
		{name: "unescaped underscore", live: prose(synthText("snake_"), marked("case")), want: single(0, 6, "case"), spelled: "snake_case\n"},
		{name: "ampersand", live: prose(synthText("a"), marked("&"), synthText("amp;")), want: single(0, 1, "&")},
		{name: "after NUL", live: prose(synthText("a\x00"), marked("b")), want: single(0, 2, "b"), spelled: "a�b\n"},
		{name: "mark spans written hard break", live: prose(marked("a\nb")), want: []stampedText{at(0, 0, "a"), at(0, 2, "b")}, breaks: 1},
		{name: "mark on written hard break alone", live: prose(synthText("a"), marked("\n"), synthText("b")), warn: true, breaks: 1},
		{name: "live hard break between marked words", live: prose(marked("one"), &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, marked("two")), want: []stampedText{at(0, 0, "one"), at(0, 4, "two")}, breaks: 1},
		{name: "astral character", live: prose(synthText("a"), marked("😀"), synthText("b")), want: single(0, 1, "😀")},
		{name: "bare autolink", live: prose(synthText("https://example.com/", link(bare)), synthText("docs", link(bare), comment)), want: single(0, 20, "docs"), spelled: bare + "\n"},
		{name: "angle autolink", live: prose(synthText("https://x.com/", link(angle)), synthText("a", link(angle), comment), synthText("`b", link(angle))), want: single(0, 14, "a"), spelled: "<" + angle + ">\n"},
		{name: "inside one served text node", live: prose(synthText("start "), marked("middle"), synthText(" end")), want: single(0, 6, "middle")},
		{name: "over two formatted nodes", live: prose(synthText("x "), synthText("bold", strong, comment), synthText("italic", emphasis, comment), synthText(" y")), want: []stampedText{at(0, 2, "bold"), at(0, 6, "italic")}},
		{name: "over two paragraphs", live: synthDoc(synthParagraph(synthText("x "), marked("first")), synthParagraph(marked("second"), synthText(" y"))), want: []stampedText{at(0, 2, "first"), at(1, 0, "second")}},
		{name: "table cell after escaped pipe", live: synthDoc(table), want: single(1, 2, "cell"), spelled: "| h |\n| --- |\n| a\\|cell |\n"},
		{name: "second equal phrase", live: prose(synthText("same / "), marked("same")), want: single(0, 7, "same")},
		{name: "overlapping marks and record attributes", live: prose(synthText("x "), synthText("both", suggestion, comment, otherComment)), want: []stampedText{{0, 2, "both", []Mark{otherComment, enrichedComment, enrichedSuggestion}}}, records: records},
		{name: "directive child keeps mark without ID", live: synthDoc(stampSplitDirective(synthParagraph(marked("Body")))), want: single(1, 0, "Body"), ids: []string{"", "", "", ""}},
		{name: "node with no sources", live: synthDoc(noSources()), warn: true, noSources: true},
		{name: "marked paragraph after node with no sources", live: synthDoc(noSources(), synthParagraph(synthText("then "), marked("kept"))), want: single(4, 5, "kept"), warn: true, noSources: true},
		{name: "duplicate ID does not block the mark", live: synthDoc(stampIdentified("duplicate", synthParagraph(marked("first"))), stampIdentified("duplicate", synthParagraph(synthText("second")))), want: single(0, 0, "first"), ids: []string{"", ""}},
		{name: "trailing LF draws no character", live: prose(synthText("x "), marked("words\n")), want: single(0, 2, "words")},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, blocks, segments := renderStampFixture(t, row.live, row.records)
			if row.spelled != "" && markdown != row.spelled {
				t.Fatalf("rendered Markdown = %q, want %q", markdown, row.spelled)
			}
			served, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
			if row.noSources {
				span := segments[0].Range
				if markdown[span.From:span.To] != "mystery" || len(served.Children) < 2 ||
					TextContent(served.Children[1]) != ":::mystery" || len(sources.Textblocks) < 2 || len(sources.Textblocks[1]) != 0 {
					t.Fatalf("fixture did not serve the mark's bytes as a source-less directive fence: Markdown %q, blocks %s, sources %+v", markdown, BlockNames(served.Children), sources)
				}
			}
			if row.want != nil && row.want[0].offset == -1 {
				text := TextContent(served.Children[0])
				if !strings.HasSuffix(text, row.want[0].text) {
					t.Fatalf("served paragraph = %q, want it to end in %q", text, row.want[0].text)
				}
				row.want[0].offset = len16(text) - len16(row.want[0].text)
			}
			if row.breaks != 0 {
				breaks := 0
				Walk(served, func(n *Node) bool {
					if n.Type == "hardbreak" {
						breaks++
					}
					return true
				})
				if breaks != row.breaks {
					t.Fatalf("served %d hardbreak nodes, want %d", breaks, row.breaks)
				}
			}
			if row.ids != nil {
				StampTopLevelBlockIDs(served, sources, blocks, nil)
				if got := servedStampIDs(served); !reflect.DeepEqual(got, row.ids) {
					t.Errorf("served IDs = %q, want %q", got, row.ids)
				}
			}
			logger, output := stampLog(t)
			StampAnchorMarks(served, sources, blocks, segments, logger.Warn)
			if got := stampedAnchorText(t, served); !reflect.DeepEqual(got, row.want) {
				t.Errorf("stamped text = %+v, want %+v", got, row.want)
			}
			if row.warn {
				requireStampWarnings(t, output, map[string]any{"mark_id": "c1", "offset": float64(segments[0].Range.From)})
			} else {
				requireStampWarnings(t, output)
			}
		})
	}
}

func TestStampAnchorMarksLeavesOffAnEndpointNoServedCharacterDraws(t *testing.T) {
	t.Parallel()
	// Byte 7 is the last colon of the closing fence, not a live character.
	served := synthDoc(synthParagraph(synthText("body")), synthParagraph(synthText(":::")))
	sources := DisplaySources{
		Blocks:     []DisplaySourceRange{{From: 0, To: 4}, {From: 5, To: 8}},
		Textblocks: [][]DisplaySourceRun{{{ByteFrom: 0, ByteLen: 4}}, nil},
	}
	segments := []AnchorMarkSegment{{Mark: writtenCommentMark("c-fence"), Range: RenderSourceRange{From: 1, To: 8, OK: true}}}
	logger, output := stampLog(t)
	StampAnchorMarks(served, sources, nil, segments, logger.Warn)
	if got := stampedAnchorText(t, served); len(got) != 0 {
		t.Errorf("stamped text = %+v, want none when the endpoint is on a fence", got)
	}
	requireStampWarnings(t, output, map[string]any{"mark_id": "c-fence", "offset": float64(7)})
}

func TestEveryAnchorMarkTypeReachesTheServedTree(t *testing.T) {
	t.Parallel()
	for _, kind := range contracts.AnchorMarkTypes {
		t.Run(kind, func(t *testing.T) {
			mark := Mark{Type: kind, Attrs: decodeMarkAttrs(kind, map[string]any{"id": "inventory-" + kind, "by": "user:alice"}, false)}
			if kind == "proofSuggestion" {
				mark = mark.WithAttr("kind", "replace")
			}
			live := synthDoc(synthParagraph(synthText("x "), synthText("marked", mark), synthText(" y")))
			markdown, blocks, segments := renderStampFixture(t, live, nil)
			served, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
			StampAnchorMarks(served, sources, blocks, segments, nil)
			if got, want := stampedAnchorText(t, served), ([]stampedText{{0, 2, "marked", []Mark{mark}}}); !reflect.DeepEqual(got, want) {
				t.Errorf("served %s text = %+v, want %+v", kind, got, want)
			}
		})
	}
}
