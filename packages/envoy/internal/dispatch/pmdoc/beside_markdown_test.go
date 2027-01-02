//go:build testhooks

package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheRendererWritesTheMarkdownOfTheRecordedRulesTests(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"The quick brown fox.\n",
		"A **XB**\n",
		"Intro, edited.\n\n[![x](i.png \"t\")](https://u.com \"lt\") tail\n",
		"Intro, edited.\n\n![x](i.png \"t\") tail\n",
		"![x](i.png) tail\n",
		"![x](i.png \"t\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - ![](k.png)\n",
		"[![x](i.png \"t\")](https://u.com \"lt\") and ![y](j.png) and [text](https://v.com \"vt\")\n\n> - [![](k.png)](dispatch://KEY-1)\n",
		"| ax | b | c |\n| --- | :---: | ---: |\n| dy | e | f |\n\n```\ncodez\n```\n\n![alt2](src.png) [![x](i.png \"t\")](https://u.com \"lt\") tail\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" selected=\"[&#x22;REST&#x22;]\"}\nQuestion?\n:::\n",
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;Ship&#x22;]\" answer=\"Ship it.\"}\nQuestion?\n:::\n",
	} {
		if rendered, err := Render(recorded(t, markdown)); err != nil || rendered != markdown {
			t.Errorf("Render of the blocks of %q = %q, %v", markdown, rendered, err)
		}
	}
}

func TestACalloutWithoutKindAndTitleIsWrittenWithTheirDefaults(t *testing.T) {
	t.Parallel()
	const want = ":::callout{#callout-1 kind=\"note\" title=\"\"}\nBody.\n:::\n"
	if rendered, err := Render(calloutWithoutKindAndTitle()); err != nil || rendered != want {
		t.Fatalf("render a callout without kind and title = %q, %v; want %q", rendered, err, want)
	}
}

func TestTheRendererDrawsTheTablesThatShareOneSpanBudget(t *testing.T) {
	t.Parallel()
	for name, tables := range tablesSharingOneSpanBudget() {
		markdown, err := Render(tables.doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		spanned, wide, unspanned := strings.Index(markdown, "| Owner |  | Due | Notes |"), strings.Index(markdown, "| Wide |"), strings.Index(markdown, "| Owner | Due | Notes |")
		if spanned < 0 || wide < spanned || unspanned < wide {
			t.Errorf("%s: the renderer draws the tables at %d, %d and %d of %.300q, want the first with Owner's second column, then the spending table, then the last without it", name, spanned, wide, unspanned, markdown)
		}
	}
}

func TestAHeadingLevelTheEditorCannotHoldReadsBackAsAHeading(t *testing.T) {
	t.Parallel()
	for _, level := range levelsTheEditorCannotHold {
		tree, err := yjsTreeOf(t, "heading", map[string]any{"level": level})
		if err != nil {
			continue
		}
		markdown, err := Render(tree)
		if err != nil {
			t.Errorf("render a heading whose Yjs level is %v: %v", level, err)
			continue
		}
		if got := parsedDoc(t, markdown).Children[0].Type; got != "heading" {
			t.Errorf("a heading whose Yjs level is %v renders %q, which reads back as a %s", level, markdown, got)
		}
	}
}

func TestMarksCoveringGivesEachOfTwoMarksOfOneTypeOnOneRun(t *testing.T) {
	t.Parallel()
	for name, doc := range twoCommentsOnOneRun() {
		covering, spans := MarksCovering(doc, Range{From: 7, To: 12})
		if len(covering) != 2 || !containsSameMark(covering, bobsComment) || !containsSameMark(covering, alicesComment) || len(spans) != 0 {
			t.Errorf("%s: MarksCovering(brown) = %v, %v, want both comments and no span", name, covering, spans)
		}
	}
}

func TestTheReaderRefusesAnIssueAttributeThatNamesNoOneIssue(t *testing.T) {
	t.Parallel()
	for _, value := range valuesNamingNoOneIssue {
		if value, ok := value.(string); ok {
			if _, err := Parse(":::plan_task{#child issue=\"" + value + "\"}\nBuild.\n:::\n"); err == nil {
				t.Errorf("read invalid issue %q", value)
			}
		}
	}
}

func TestATreeAtTheDepthBoundRenders(t *testing.T) {
	t.Parallel()
	if _, err := Render(quotesAroundText(expectedMaxTreeDepth)); err != nil {
		t.Fatalf("render a tree %d deep: %v", expectedMaxTreeDepth, err)
	}
}

func TestAStoredRenderingNamesAnEnumValueThisBuildDoesNotListByItsAttribute(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	_, err := ParseRendering(":::callout{#b1 kind=\"" + address + "\" title=\"T\"}\nBody.\n:::\n")
	if !errors.Is(err, ErrUnknownElement) || !strings.Contains(err.Error(), address) {
		t.Fatalf("read = %v, want ErrUnknownElement quoting the value", err)
	}
	if got, want := UnknownElements(err), []string{"callout kind value"}; !slices.Equal(got, want) {
		t.Fatalf("UnknownElements(%v) = %q, want %q", err, got, want)
	}
}

func TestTheReaderNamesATypedBlocksUndeclaredAttributesSorted(t *testing.T) {
	t.Parallel()
	const want = `outside Proof schema: typed block "callout" does not declare attributes "bar", "foo"`
	markdown := ":::callout{#block-1 kind=\"note\" title=\"T\" foo=\"x\" bar=\"y\"}\nBody.\n:::\n"
	for range 100 {
		if _, err := Parse(markdown); err == nil || err.Error() != want {
			t.Fatalf("Parse(%q) = %v, want %q", markdown, err, want)
		}
	}
}

func TestARenderedTaskWithoutTextCountsAsNoTask(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		doc  *Node
		want TaskProgress
	}{
		"empty items":                    {emptyTasks(), TaskProgress{Done: 0, Total: 1}},
		"an emptied item holding blocks": {emptiedTaskHoldingBlocks(), TaskProgress{Done: 1, Total: 3}},
	} {
		markdown, err := Render(test.doc)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		if got := CountTasks(parsedDoc(t, markdown)); got != test.want {
			t.Errorf("%s: CountTasks of the rendering %q = %+v, want %+v", name, markdown, got, test.want)
		}
		if got, err := CountTasksMarkdown(markdown); err != nil || got != test.want {
			t.Errorf("%s: CountTasksMarkdown(%q) = %+v, %v, want %+v", name, markdown, got, err, test.want)
		}
	}
}

func TestTheReaderCountsTheTasksOfEachTaskForm(t *testing.T) {
	t.Parallel()
	fixtures, near := loadFixtures(t), loadTaskFormNear(t)
	for at, fx := range slices.Concat(fixtures, near) {
		doc, err := Parse(fx.Markdown)
		if at >= len(fixtures) && taskFormNearRefusesHTML(fx.Name) {
			if !errors.Is(err, ErrBlockHTML) {
				t.Errorf("%s: Parse = %v, want the near fixture's ErrBlockHTML", fx.Name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", fx.Name, err)
			continue
		}
		fromTree := CountTasks(doc)
		if got, err := CountTasksMarkdown(fx.Markdown); err != nil || got != fromTree {
			t.Errorf("%s: CountTasksMarkdown = %+v, %v; CountTasks = %+v", fx.Name, got, err, fromTree)
		}
	}
}

func TestATreeWithAnchorMarksRendersAsTheTreeWithout(t *testing.T) {
	t.Parallel()
	tree := recorded(t, markdownForAnchorMarks)
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, markType := range []string{"proofComment", "dispatchAsk", "proofSuggestion"} {
		gotMarkdown, gotOffsets, gotLayout, err := RenderWithLayout(withAnchorMarks(tree, markType))
		if err != nil {
			t.Fatal(err)
		}
		if gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) || !reflect.DeepEqual(gotLayout, layout) {
			t.Errorf("with a %s in each text, the tree renders as %q with the offsets %v and the layout %+v, want %q, %v and %+v", markType, gotMarkdown, gotOffsets, gotLayout, markdown, offsets, layout)
		}
	}
}

func TestStripAnchorMarksSharesNothingWithTheTreeThatARenderingReads(t *testing.T) {
	t.Parallel()
	doc := stripSampleDoc()
	doc.Children[0].Attrs.carried = carriedAttrs{"note": "node"}
	doc.Children[1].Children[3].Marks[0].Attrs.carried = carriedAttrs{"note": "mark"}
	if shared := sharedWith(StripAnchorMarks(doc), asWritten(doc)); shared != "" {
		t.Errorf("StripAnchorMarks' tree shares %s with the tree its rendering reads", shared)
	}
}

func TestAChangedTypedTextIsNoUnchangedUploadedBlock(t *testing.T) {
	t.Parallel()
	for _, row := range changedTypedUploads() {
		live := typedUploadTree(t, "X", row.nodes)
		written, _, _, err := ParseWritten("first\n\n"+row.upload+"\n\nlast\n", live)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if UnchangedUploadedBlock(written.Children[1], live.Children[1]) {
			t.Errorf("%s: UnchangedUploadedBlock = true for the changed paragraph, want false", row.name)
		}
	}
}

func rendered(t *testing.T, markdown string) string {
	t.Helper()
	return mustRender(t, parsedDoc(t, markdown))
}

func TestHoldsWaitingOpenerFindsAnOpenerInEachRendering(t *testing.T) {
	forEachWaitingSchema(t, func(t *testing.T, rows []waitingRow) {
		for _, test := range rows {
			if written := rendered(t, test.markdown); HoldsWaitingOpener(written) != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of the rendering %q = %t, want %t", test.name, written, !test.holdsWaiting, test.holdsWaiting)
			}
		}
	})
}

func TestWaitingOpenersFindTheBlockInItsRendering(t *testing.T) {
	requireWaitingOpenersFindTheBlock(t, rendered)
}

func TestMinutesAttributeIsWrittenInMarkdownAsAPlainCount(t *testing.T) {
	block := func(duration string) string {
		return ":::timed{#timed-1" + duration + "}\nBody.\n:::\n"
	}
	useTestBlockSchema(t, minutesTestSchema(nil))
	corpus := minutesTestCorpus(t)
	for _, row := range corpus.Valid {
		tree := parsedDoc(t, block(" duration=\""+row.Written+"\""))
		if got := tree.Children[0].Attrs.Block["duration"]; got != row.Minutes {
			t.Errorf("parsed duration = %v (%T), want %v", got, got, row.Minutes)
		}
		want := block(fmt.Sprintf(" duration=\"%.0f\"", row.Minutes))
		for _, stored := range []*Node{tree, timedBlock(row.Minutes)} {
			if written := mustRender(t, stored); written != want || !parsedDoc(t, written).Equal(tree) {
				t.Errorf("canonical minutes = %q, want %q, which reads as %v", written, want, row.Minutes)
			}
		}
	}
	for _, raw := range corpus.Invalid {
		if _, err := Parse(block(" duration=\"" + escapeDirectiveAttribute(raw) + "\"")); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "duration") {
			t.Errorf("markdown duration %q = %v; want ErrSchema naming duration", raw, err)
		}
	}
	omitted := parsedDoc(t, block(""))
	if got, held := omitted.Children[0].Attrs.Block["duration"]; held {
		t.Errorf("omitted duration with no default = %v (%T), want absent", got, got)
	}
	if written := mustRender(t, omitted); strings.Contains(written, "duration=") {
		t.Errorf("omitted duration rendered as %q", written)
	}
	for _, value := range []float64{1, 45, contracts.MinutesAttributeMax} {
		t.Run(fmt.Sprintf("default_%.0f", value), func(t *testing.T) {
			useTestBlockSchema(t, minutesTestSchema(value))
			tree := parsedDoc(t, block(""))
			if got := tree.Children[0].Attrs.Block["duration"]; got != value {
				t.Fatalf("numeric default = %v (%T), want %v", got, got, value)
			}
			if !parsedDoc(t, mustRender(t, tree)).Equal(tree) {
				t.Fatal("numeric default round trip lost the default")
			}
			explicit := block(" duration=\"1\"")
			if written := mustRender(t, parsedDoc(t, explicit)); written != explicit {
				t.Fatalf("explicit 1 rendered as %q, want %q", written, explicit)
			}
		})
	}
}

func TestABlockPointerAttributeIsWrittenInMarkdown(t *testing.T) {
	useTestBlockSchema(t, blockPointerTestSchema(nil))
	for _, pointers := range [][]string{{pointerToRequirement, pointerToHandbook}, {}} {
		markdown := ":::claim{#c1 serves=\"" + strings.Join(pointers, " ") + "\"}\nIt holds.\n:::\n"
		if tree := parsedDoc(t, markdown); !tree.Equal(claimServing(pointers...)) {
			t.Errorf("%q reads as %s, want %s", markdown, described(tree), described(claimServing(pointers...)))
		}
		if written := mustRender(t, claimServing(pointers...)); written != markdown {
			t.Errorf("render = %q, want %q", written, markdown)
		}
	}
	_, err := Parse(":::claim{#c1 serves=\"" + malformedPointer + "\"}\nIt holds.\n:::\n")
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `"serves"`) || !strings.Contains(err.Error(), malformedPointer) {
		t.Fatalf("parse a malformed pointer = %v, want a schema refusal naming serves and %s", err, malformedPointer)
	}
}

func TestTheDisplayReadsEncodingFillsBackAndDecodes(t *testing.T) {
	t.Parallel()
	for _, path := range displayEncodingCorpus(t) {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, mode := range map[string]DisplayMode{"latest": DisplayLatest, "version": DisplayVersion} {
			t.Run(filepath.Base(path)+"/"+name, func(t *testing.T) {
				t.Parallel()
				tree := ReadForDisplay(string(markdown), mode)
				requireDisplayEncodingFillsBack(t, tree)
				requireDecodesToItsDisplayTree(t, tree)
			})
		}
	}
}

func TestTheDisplayReadOfAnImageHasItsWire(t *testing.T) {
	t.Parallel()
	for _, test := range imageDisplayWires {
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
			encoded, err := json.Marshal(ReadForDisplay(test.markdown, mode).toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != test.want {
				t.Errorf("the display wire of %q in mode %d is\n\t%s\nwant\n\t%s", test.markdown, mode, encoded, test.want)
			}
		}
		if wire := DisplayJSONWithout(test.markdown, DisplayLatest, nil); string(wire) != test.want {
			t.Errorf("DisplayJSONWithout(%q) = %s, want %s", test.markdown, wire, test.want)
		}
	}
}

func TestTheRemovalOfAnEditIsTheOneWhoseUncoveredBlocksAreAsked(t *testing.T) {
	t.Parallel()
	for _, test := range uncoveredRows() {
		doc := recorded(t, test.markdown)
		valid := validOf(t, doc)
		var removed []int
		var err error
		if test.block != "" {
			removed, err = valid.BlockRemoval(blocksByName(doc)[test.block], nil)
		} else {
			var r Range
			if r, err = FindQuote(doc, test.find, nil); err != nil {
				t.Fatal(err)
			}
			removed, err = valid.TextblockRemoval(r)
		}
		if err != nil || !slices.Equal(removed, test.removed) {
			t.Errorf("%s: the edit removes %v (%v), want %v", test.name, removed, err, test.removed)
		}
	}
}

func TestAZeroValidDocumentRendersAsANilTree(t *testing.T) {
	t.Parallel()
	const want = "outside Proof schema: Render wants a doc, got nil"
	gotMarkdown, gotOffsets, gotErr := (ValidDocument{}).RenderWithBlockOffsets()
	markdown, offsets, err := RenderWithBlockOffsets(nil)
	if err == nil || err.Error() != want || !errors.Is(gotErr, ErrSchema) || errors.Is(gotErr, ErrPanic) || gotErr.Error() != want {
		t.Fatalf("RenderWithBlockOffsets of no tree = %v, and of the zero ValidDocument %v, want %q as ErrSchema alone", err, gotErr, want)
	}
	if gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) {
		t.Fatalf("the zero ValidDocument renders %q and %v, want %q and %v", gotMarkdown, gotOffsets, markdown, offsets)
	}
}

func TestAnEditOfTheZeroValidDocumentWantsADocument(t *testing.T) {
	t.Parallel()
	zero := ValidDocument{}
	for name, got := range map[string]func() error{
		"BlockIndexes":    func() error { _, _, err := zero.BlockIndexes(Range{}); return err },
		"BlockBoundary":   func() error { _, err := zero.BlockBoundary(Range{}, true); return err },
		"DeleteBlock":     func() error { _, err := zero.DeleteBlock("b"); return err },
		"DeleteTextblock": func() error { _, _, err := zero.DeleteTextblock(Range{}); return err },
		"InsertTableRows": func() error {
			_, _, err := zero.InsertTableRows(Range{}, "| a |", true, nil, NewWriteBudget())
			return err
		},
	} {
		if diff := sameAnswer(nil, nil, wantsDocument(name), got()); diff != "" {
			t.Errorf("the zero ValidDocument's %s %s", name, diff)
		}
	}
	if _, err := zero.Splice(Range{}, &Node{Type: "doc"}); err == nil || !isSchemaRefusal(err, "invalid splice") {
		t.Errorf("the zero ValidDocument's Splice = %v, want the invalid-splice refusal", err)
	}
	if out, cut, err := zero.SpliceCut(Range{}, &Node{Type: "doc"}); out != nil || cut != (CutRows{}) || !isSchemaRefusal(err, "invalid splice") {
		t.Errorf("the zero ValidDocument's SpliceCut = %v, %v, %v, want no tree or rows and the invalid-splice refusal", out, cut, err)
	}
}

func TestTheMatchOfRecordedBlocksIsTheReadersCarry(t *testing.T) {
	t.Parallel()
	for _, row := range standInRows {
		t.Run(row.name, func(t *testing.T) {
			for _, budget := range []int{alignBudget, 0} {
				live := recorded(t, row.live)
				next, read := recordedWithoutIDs(t, row.upload), recordedWithoutIDs(t, row.upload)
				got := matched(t, next, live, budget)
				want, err := carryBlockIDsWithin(read, live, writtenBlockIDs(read), budget)
				if err != nil {
					t.Fatal(err)
				}
				if !next.EqualWithBlockIDs(read) {
					t.Errorf("at budget %d, the match gives %s, and the reader's carry %s", budget, described(next), described(read))
				}
				if got, want := alignStandPaths(live, next, got.blocks), alignStandPaths(live, read, want.blocks); !reflect.DeepEqual(got, want) {
					t.Errorf("at budget %d, the blocks stand in at %v, and in the reader's carry at %v", budget, got, want)
				}
			}
		})
	}
}

func TestTheDrawnBlocksAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		markdown string
		blocks   []*Node
	}{
		{"## Head\n", []*Node{heading(2, "Head")}},
		{"***\n", []*Node{rule()}},
		{"> a\n>\n> b\n", []*Node{blockquote(paragraph("a"), paragraph("b"))}},
		{"```go\nsame()\n```\n", []*Node{codeBlock("go", "same()")}},
		{"See [note 1](https://notes.example/1 \"Note 1\") before.\n", []*Node{linkedParagraph("See ", "note 1", "https://notes.example/1", "Note 1", " before.")}},
		{"| A | B |\n| --- | --- |\n| a | |\n", []*Node{table([]string{"A", "B"}, []string{"a", ""})}},
		{"| A | B |\n| --- | --- |\n", []*Node{table([]string{"A", "B"})}},
		{"- a\n- b\n", []*Node{bulletListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n- b\n", []*Node{bulletListAsRead(true, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n  b\n- c\n", []*Node{bulletListAsRead(false, []*Node{paragraph("a"), paragraph("b")}, []*Node{paragraph("c")})}},
		{"1. a\n2. b\n", []*Node{orderedListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")})}},
		{"- a\n\n- b\n\n1. c\n\n1. d\n", joinedAsRead([]*Node{
			bulletListAsRead(false, []*Node{paragraph("a")}), bulletListAsRead(false, []*Node{paragraph("b")}),
			orderedListAsRead(false, []*Node{paragraph("c")}), orderedListAsRead(false, []*Node{paragraph("d")}),
		})},
		{":::callout{#c}\nA.\n:::\n", []*Node{drawnTyped("callout", "c", nil, paragraph("A."))}},
		{":::callout{}\nA.\n:::\n", []*Node{drawnTyped("callout", "", nil, paragraph("A."))}},
		{":::plan_task{#t}\nA.\n\nB.\n:::\n", []*Node{drawnTyped("plan_task", "t", nil, paragraph("A."), paragraph("B."))}},
		{":::ask{#a urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: b\n:::\n", []*Node{
			drawnTyped("ask", "a", BlockValues{"urgency": "med", "multiple": false, "state": "open"}, paragraph("Which?"), bulletListAsRead(false, []*Node{paragraph("A: b")})),
		}},
	} {
		requireRead(t, row.markdown, synthDoc(row.blocks...), row.markdown)
	}
}

func requireRead(t *testing.T, what string, got *Node, markdown string) {
	t.Helper()
	want, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Errorf("%s: read %q: %v", what, markdown, err)
		return
	}
	if !got.Equal(want) || !keepsIDsOf(got, want) || !keepsIDsOf(want, got) {
		t.Errorf("%s: the blocks are\n%s\nand the reader's blocks of\n%s\nare\n%s", what, described(got), markdown, described(want))
	}
}

var unnamedID = regexp.MustCompile(`#` + alignGenUnnamed + `[0-9]+ ?`)

func TestAGeneratedUploadIsReadAndMatchedAsItsBlocks(t *testing.T) {
	t.Parallel()
	for seed := range uint64(alignGenSeeds) {
		draw := alignGenDrawLive(t, seed, alignGenCaps)
		edited, _, edits, upload := draw.edit()
		for _, tree := range []struct {
			what         string
			from, blocks *Node
		}{{"uploaded again", draw.live, draw.written}, {"edited", edited, upload}} {
			what := fmt.Sprintf("seed %d %s (%v)", seed, tree.what, edits)
			rendered, err := Render(tree.from)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			markdown := unnamedID.ReplaceAllString(rendered, "")
			requireRead(t, what, tree.blocks, markdown)
			read, aligned, _, err := ParseWritten(markdown, draw.live)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			blocks := cloneNode(tree.blocks)
			stands := matched(t, blocks, draw.live, alignBudget)
			if !keepsLiveIDsAlike(blocks, read, draw.live) {
				t.Errorf("%s: the match gives\n%s\nand the reader's carry\n%s", what, described(blocks), described(read))
			}
			if got, want := alignStandPaths(draw.live, blocks, stands.blocks), alignStandPaths(draw.live, read, aligned.blocks); !maps.Equal(got, want) {
				t.Errorf("%s: the blocks stand in at %v, and in the reader's carry at %v", what, got, want)
			}
		}
		if t.Failed() && seed%100 == 99 {
			return
		}
	}
}

func keepsLiveIDsAlike(blocks, read, live *Node) bool {
	held := map[string]bool{}
	for block := range blockPaths(live) {
		held[block.ID()] = true
	}
	kept := func(tree *Node) map[string]string {
		ids := map[string]string{}
		for block, path := range blockPaths(tree) {
			if held[block.ID()] {
				ids[path] = block.ID()
			}
		}
		return ids
	}
	return maps.Equal(kept(blocks), kept(read))
}

func TestTheOraclesDrawnTreesAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	require := func(what string, root *oracleDrawn) bool {
		t.Helper()
		var text strings.Builder
		oracleRender(root.children, "", &text)
		read, err := Parse(text.String())
		want := err == nil && oracleSameShape(root.children, blockChildren(read))
		blocks, writable := oracleBlocks(root.children)
		if writable != want {
			t.Errorf("%s: oracleBlocks takes the tree %t, and the reader keeps its shape %t:\n%s", what, writable, want, text.String())
		} else if writable {
			requireRead(t, what, synthDoc(blocks...), text.String())
		}
		return writable
	}
	writable := 0
	for seed := range uint64(2_000) {
		root, upload := oracleDrawnTrees(rand.New(rand.NewPCG(seed, 7439)))
		for _, tree := range []*oracleDrawn{root, upload} {
			if require(fmt.Sprintf("seed %d", seed), tree) {
				writable++
			}
		}
	}
	if writable < 2_000 {
		t.Errorf("only %d of the 4000 drawn trees are written as they are, too few to hold oracleBlocks to the reader", writable)
	}
	for at, live := range oracleNetLives() {
		require(fmt.Sprintf("net %d", at), live)
		for step, upload := range oracleNetSteps(oracleNetUpload{root: live}, 'x') {
			require(fmt.Sprintf("net %d step %d", at, step), upload.root)
		}
	}
	for _, tokens := range oracleLives(3) {
		var paragraphs, rows strings.Builder
		rows.WriteString("| k | v |\n|---|---|\n")
		for _, token := range tokens {
			word := oracleWords[token]
			fmt.Fprintf(&paragraphs, "%s.\n\n", word)
			fmt.Fprintf(&rows, "| %s | %s |\n", strings.ToLower(word[:1]), word)
		}
		requireRead(t, string(tokens), oracleTokens(tokens, false), paragraphs.String())
		requireRead(t, string(tokens), oracleTokens(tokens, true), rows.String())
	}
}

func TestTheRandomDocumentsOfTheReadingsAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for seed := range uint64(2_000) {
		live, upload := shortcutRandomTexts(seed)
		for _, blocks := range [][]string{live, upload} {
			requireRead(t, fmt.Sprintf("seed %d", seed), shortcutDocument(blocks), strings.Join(blocks, "\n\n")+"\n")
		}
	}
}

func TestMostShortParagraphsIsWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	measure := func(count int) DocumentSize {
		var markdown strings.Builder
		for index := range count {
			fmt.Fprintf(&markdown, "Short-%05d.\n\n", index)
		}
		return MeasureDocument(markdown.String())
	}
	one, two := measure(1), measure(2)
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	most := min((MaxDocumentElements-(one.Elements-elements))/elements, (MaxDocumentBytes-(one.Bytes-bytes))/bytes)
	if size := measure(most); size.Bytes > MaxDocumentBytes || size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, past what one upload may send", most, size)
	}
	if most != mostShortParagraphs {
		t.Errorf("one upload may hold %d short paragraphs, want mostShortParagraphs, %d", most, mostShortParagraphs)
	}
}

func oracleRender(blocks []*oracleDrawn, prefix string, out *strings.Builder) {
	for at, block := range blocks {
		if at > 0 {
			out.WriteString(strings.TrimRight(prefix, " ") + "\n")
		}
		switch block.kind {
		case 'p':
			out.WriteString(prefix + oracleWords[block.token] + ".\n")
		case 'q':
			oracleRender(block.children, prefix+"> ", out)
		case 't':
			for index, row := range block.children {
				out.WriteString(prefix + "|")
				for _, cell := range row.children {
					out.WriteString(" " + oracleWords[cell.children[0].token] + " |")
				}
				out.WriteString("\n")
				if index == 0 {
					out.WriteString(prefix + "|" + strings.Repeat(" --- |", len(row.children)) + "\n")
				}
			}
		case 'l':
			for index, item := range block.children {
				if index > 0 {
					out.WriteString(strings.TrimRight(prefix, " ") + "\n")
				}
				var inner strings.Builder
				oracleRender(item.children, "", &inner)
				for line, text := range strings.Split(strings.TrimSuffix(inner.String(), "\n"), "\n") {
					switch {
					case line == 0:
						out.WriteString(prefix + "- " + text + "\n")
					case text == "":
						out.WriteString(strings.TrimRight(prefix, " ") + "\n")
					default:
						out.WriteString(prefix + "  " + text + "\n")
					}
				}
			}
		}
	}
}

func oracleSameShape(drawn []*oracleDrawn, parsed []*Node) bool {
	if len(drawn) != len(parsed) {
		return false
	}
	for at, block := range drawn {
		want := map[byte]string{'p': "paragraph", 'q': "blockquote", 'l': "bullet_list", 'i': "list_item", 't': "table", 'h': "table_header_row", 'r': "table_row", 'c': "table_cell"}[block.kind]
		if block.kind == 'c' && parsed[at].Type == "table_header" {
			want = "table_header"
		}
		if parsed[at].Type != want || (block.kind != 'p' && len(block.children) == 0) {
			return false
		}
		if block.kind == 'i' && block.children[0].kind != 'p' {
			return false
		}
		if !oracleSameShape(block.children, blockChildren(parsed[at])) {
			return false
		}
	}
	return true
}

func TestTheLargeDrawnDocumentsAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for _, size := range realSizeDocuments {
		kilobytes, err := strconv.Atoi(strings.TrimSuffix(size.name, "KB"))
		if err != nil {
			t.Fatal(err)
		}
		requireReadDocument(t, size.name, realSizeDocument(size.sections, size.seed), realSizeMarkdown(1_000*kilobytes, size.seed))
	}
	requireReadDocument(t, "the document of the walks", walkDocument(), walkMarkdown())
	var marked strings.Builder
	for index := range 4_096 {
		fmt.Fprintf(&marked, "Paragraph %d says **what** it says, and it says it in `some` more words than it would have needed.\n\n", index)
	}
	requireReadDocument(t, "the paragraphs of marked text", paragraphsOfMarkedText(4_096), marked.String())
	requireReadDocument(t, "a paragraph in 4,001 pieces", paragraphInPieces(4_000), strings.Repeat("`a` b ", 2_000)+"`end`")
	words := trialWords(rand.New(rand.NewPCG(1, commentTrialStream)), 2_000)
	written, err := Render(synthDoc(trialSentence(words)))
	if err != nil {
		t.Fatal(err)
	}
	requireReadDocument(t, "a sentence of the comment trials", synthDoc(trialSentence(words)), written)
}

func requireReadDocument(t *testing.T, what string, got *Node, markdown string) {
	t.Helper()
	want, err := Parse(markdown)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if len(got.Children) != len(want.Children) {
		t.Errorf("%s holds %d blocks, and the reader reads %d", what, len(got.Children), len(want.Children))
		return
	}
	for at, block := range got.Children {
		if !block.Equal(want.Children[at]) {
			t.Errorf("%s: block %d is\n%s\nand the reader's is\n%s", what, at, described(block), described(want.Children[at]))
			return
		}
	}
}

func realSizeMarkdown(targetBytes int, seed int64) string {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	word := func() string { return realSizeWords[rng.IntN(len(realSizeWords))] }
	words := func(count int) string {
		parts := make([]string, count)
		for index := range parts {
			parts[index] = word()
		}
		return strings.Join(parts, " ")
	}
	link := 0
	sentence := func() string {
		count := 6 + rng.IntN(11)
		parts := make([]string, 0, count)
		for len(parts) < count {
			switch rng.IntN(14) {
			case 0:
				parts = append(parts, "`"+word()+"`")
			case 1:
				parts = append(parts, "**"+words(1+rng.IntN(3))+"**")
			case 2:
				parts = append(parts, "*"+words(1+rng.IntN(2))+"*")
			case 3:
				link++
				parts = append(parts, fmt.Sprintf("[%s](https://example.com/p/%d)", words(1+rng.IntN(3)), link))
			default:
				parts = append(parts, word())
			}
		}
		text := strings.Join(parts, " ")
		first, width := utf8.DecodeRuneInString(text)
		return string(unicode.ToUpper(first)) + text[width:] + "."
	}
	paragraph := func() string {
		sentences := make([]string, 2+rng.IntN(4))
		for index := range sentences {
			sentences[index] = sentence()
		}
		return strings.Join(sentences, " ")
	}
	bulletList := func() string {
		var lines []string
		for range 2 + rng.IntN(4) {
			lines = append(lines, "- "+sentence())
			if rng.IntN(3) == 0 {
				for range 1 + rng.IntN(3) {
					lines = append(lines, "  - "+sentence())
				}
			}
		}
		return strings.Join(lines, "\n")
	}
	orderedList := func() string {
		var lines []string
		for index := range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("%d. %s", index+1, sentence()))
			if rng.IntN(4) == 0 {
				lines = append(lines, "   - "+sentence())
			}
		}
		return strings.Join(lines, "\n")
	}
	table := func() string {
		lines := []string{"| Name | Value | Note |", "| --- | --- | --- |"}
		for range 2 + rng.IntN(4) {
			lines = append(lines, fmt.Sprintf("| %s | %d | %s `%s` |", word(), rng.IntN(1000), words(2+rng.IntN(4)), word()))
		}
		return strings.Join(lines, "\n")
	}
	codeBlock := func(section int) string {
		return fmt.Sprintf("```go\nfunc section%d(reader string) string {\n\t// %s\n\treturn reader + %q\n}\n```", section, words(4), words(3))
	}

	var blocks []string
	size := 0
	add := func(block string) {
		blocks = append(blocks, block)
		size += len(block) + 2
	}
	for section := 1; size < targetBytes; section++ {
		add(fmt.Sprintf("## Section %d", section))
		for range 1 + rng.IntN(3) {
			add(paragraph())
		}
		if rng.IntN(2) == 0 {
			add(bulletList())
		}
		if rng.IntN(3) == 0 {
			add(orderedList())
		}
		for subsection := 1; subsection <= 1+rng.IntN(2); subsection++ {
			add(fmt.Sprintf("### Subsection %d.%d", section, subsection))
			add(paragraph())
			switch rng.IntN(3) {
			case 0:
				add(table())
			case 1:
				add(codeBlock(section))
			}
			add(paragraph())
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func walkSentenceMarkdown(r *rand.Rand) string {
	words := make([]string, 8+r.IntN(12))
	for index := range words {
		word := walkWords[r.IntN(len(walkWords))]
		switch r.IntN(24) {
		case 0:
			word = "**" + word + "**"
		case 1:
			word = "_" + word + "_"
		case 2:
			word = "`" + word + "`"
		case 3:
			word = "~~" + word + "~~"
		case 4:
			word = fmt.Sprintf("[%s](https://example.com/w%d)", word, r.IntN(1000))
		}
		words[index] = word
	}
	return strings.Join(words, " ") + "."
}

func walkParagraphMarkdown(b *strings.Builder, r *rand.Rand) {
	for sentence := range 3 + r.IntN(3) {
		if sentence > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(walkSentenceMarkdown(r))
	}
	b.WriteString("\n\n")
}

func walkNestedListMarkdown(b *strings.Builder, r *rand.Rand, indent string, depth int) {
	for item := range 2 {
		b.WriteString(indent + "- " + walkSentenceMarkdown(r) + "\n")
		if item == 0 && depth > 1 {
			walkNestedListMarkdown(b, r, indent+"  ", depth-1)
		}
	}
}

func walkQuotedOrderedList(b *strings.Builder, r *rand.Rand, indent string, depth int) {
	for item := 1; item <= 2; item++ {
		fmt.Fprintf(b, "> %s%d. %s\n", indent, item, walkSentenceMarkdown(r))
		if item == 1 && depth > 1 {
			walkQuotedOrderedList(b, r, indent+"   ", depth-1)
		}
	}
}

func walkMarkdown() string {
	r := rand.New(rand.NewPCG(641, 2026))
	var b strings.Builder
	for section := 0; b.Len() < 420_000; section++ {
		fmt.Fprintf(&b, "## Section %d %s\n\n", section, walkSentenceMarkdown(r))
		for range 3 {
			walkParagraphMarkdown(&b, r)
		}
		walkNestedListMarkdown(&b, r, "", 6)
		b.WriteString("\n")
		walkParagraphMarkdown(&b, r)
		walkQuotedOrderedList(&b, r, "", 5)
		b.WriteString("\n| Column | Owner | State | Note |\n| --- | --- | --- | --- |\n")
		for range 6 {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", walkWords[r.IntN(len(walkWords))], walkWords[r.IntN(len(walkWords))], walkWords[r.IntN(len(walkWords))], walkSentenceMarkdown(r))
		}
		b.WriteString("\n")
		walkParagraphMarkdown(&b, r)
		fmt.Fprintf(&b, ":::callout{#walk-callout-%d kind=\"note\" title=\"Section %d\"}\n%s\n\n", section, section, walkSentenceMarkdown(r))
		walkNestedListMarkdown(&b, r, "", 2)
		b.WriteString(":::\n\n---\n\n")
	}
	return b.String()
}
