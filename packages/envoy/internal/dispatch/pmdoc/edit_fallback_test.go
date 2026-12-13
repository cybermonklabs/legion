package pmdoc

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
)

// shapeEdit is one way an API edit writes a writer's markdown into a document of one paragraph,
// `Start.`, as docs' edits write it (docs/edits.go, applyOperation and applyReplace; docs/marks.go,
// applySuggestion): an insert after the paragraph; a replace of its text, written into the
// paragraph where the markdown is one paragraph of text (docs' inlineReplacement) and as blocks
// over it otherwise (blockReplacement, settled as settleBlockReplacement settles it); and an
// accepted suggestion over the same text, its replacement read as a fragment (inlineAware). Only
// the trees the fallback judges are made here; docs' other checks of each write are held by its
// own twin of these tests (TestAnEditOfAGeneratedShapeStoresWhatAnUploadStores).
type shapeEdit struct {
	name             string
	insert, accepted bool
}

var shapeEdits = []shapeEdit{{name: "an insert", insert: true}, {name: "a replace"}, {name: "an accepted suggestion", accepted: true}}

// editedShape is what a shapeEdit of a markdown leaves: the document before it, the tree it leaves
// with the rule's reading of the markdown (after), the same edit with the base reader's reading
// (written, the edit fallback's second reading, FallBackMisreadWrite), and the markdown an upload
// of the edited document's text is sent (upload).
type editedShape struct {
	name          string
	before, after *Node
	written       func() (*Node, error)
	upload        string
}

// of is edit of markdown, the paragraph holding a comment's anchor over its text where anchored,
// which a replace and an accept carry over what they write as docs' do (MarksCovering's anchors).
// rejected is a reason no part of the fallback where docs' edit refuses markdown before the
// fallback judges it, such as blocks written over an anchored paragraph that hold no line of text
// to carry the anchor (markBlockReplacement).
func (edit shapeEdit) of(markdown string, anchored bool) (edited editedShape, rejected string, err error) {
	start := "Start."
	if edit.accepted {
		start = `<span data-proof="suggestion" data-id="s1" data-by="user:x" data-kind="replace">` + start + `</span>`
	}
	if anchored {
		start = `<span data-proof="comment" data-id="c1" data-by="user:x">` + start + `</span>`
	}
	before, err := Parse(start + "\n")
	if err != nil {
		return editedShape{}, "", err
	}
	valid, err := ValidateDocument(before, "Splice")
	if err != nil {
		return editedShape{}, "", err
	}
	edited = editedShape{name: edit.name, before: before, upload: markdown}
	if edit.insert {
		at := Range{From: Size(before), To: Size(before)}
		rule, err := ParseFragment(markdown, false, NewWriteBudget())
		if err != nil {
			return editedShape{}, "", err
		}
		if edited.after, err = valid.Splice(at, StripAnchorMarks(rule)); err != nil {
			return editedShape{}, "", err
		}
		edited.written = func() (*Node, error) {
			base, err := ParseFragmentAsBase(markdown, false)
			if err != nil {
				return nil, err
			}
			return valid.Splice(at, StripAnchorMarks(base))
		}
		edited.upload = "Start.\n\n" + markdown
		return edited, "", nil
	}
	match := Range{From: 1, To: 1 + len("Start.")}
	with := strings.TrimSuffix(markdown, "\n")
	anchors, _ := MarksCovering(before, match)
	covering := slices.DeleteFunc(anchors, func(mark Mark) bool { return mark.Type == "proofSuggestion" })
	rule, err := ParseFragment(with, true, NewWriteBudget())
	if err != nil {
		return editedShape{}, "", err
	}
	inline := inlineFragment(rule)
	switch {
	case inline && edit.accepted:
		edited.name = "an accepted suggestion written inline"
	case inline:
		edited.name = "an inline replace"
	case edit.accepted:
		edited.name = "an accepted suggestion of blocks"
	default:
		edited.name = "a block replace"
		if len(covering) > 0 && anchoredTextblock(rule) == nil {
			return editedShape{}, "its blocks hold no line of text to carry the anchor", nil
		}
	}
	// read is the edit's reading of with, by the rule or by the base reader: a replace written
	// into the paragraph reads its text again as one textblock's inline content.
	read := func(fragment func(string, bool) (*Node, error), inlineContent func(string) ([]*Node, error)) (*Node, error) {
		if inline && !edit.accepted {
			nodes, err := inlineContent(with)
			if err != nil {
				return nil, err
			}
			return StripAnchorMarks(&Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: nodes}}}), nil
		}
		tree, err := fragment(with, true)
		if err != nil {
			return nil, err
		}
		return StripAnchorMarks(tree), nil
	}
	// write writes a reading of with over the paragraph's text, carrying the anchors covering it.
	write := func(fragment *Node) (*Node, error) {
		switch {
		case inline:
			AddMarks(fragment, covering)
		case !edit.accepted && len(covering) > 0:
			AddMarks(anchoredTextblock(fragment), covering)
		}
		next, err := valid.Splice(match, fragment)
		if err != nil || inline {
			return next, err
		}
		return AgreeWithReadBack(before, next, 0, len(next.Children)-1, true), nil
	}
	ruleTree, err := read(func(markdown string, opens bool) (*Node, error) {
		return ParseFragment(markdown, opens, NewWriteBudget())
	}, func(markdown string) ([]*Node, error) { return ParseInline(markdown, NewWriteBudget()) })
	if err != nil {
		return editedShape{}, "", err
	}
	if edited.after, err = write(ruleTree); err != nil {
		return editedShape{}, "", err
	}
	edited.written = func() (*Node, error) {
		base, err := read(ParseFragmentAsBase, ParseInlineAsBase)
		if err != nil {
			return nil, err
		}
		return write(base)
	}
	return edited, "", nil
}

// inlineFragment reports whether fragment, a parsed `with`, is one paragraph of text and inline
// leaves, which docs' replace writes into the textblock the match lies in (isInlineDocument).
func inlineFragment(fragment *Node) bool {
	if len(fragment.Children) != 1 || fragment.Children[0].Type != "paragraph" {
		return false
	}
	for _, child := range fragment.Children[0].Children {
		switch child.Type {
		case "text", "hardbreak", "image", "html", "footnote_reference":
		default:
			return false
		}
	}
	return true
}

// anchoredTextblock is the block of a fragment that docs' block replace carries the anchors over
// its match onto (anchoredBlock): the first paragraph or heading holding text, outside any table.
func anchoredTextblock(node *Node) *Node {
	for _, child := range node.Children {
		if child.Type == "table" {
			continue
		}
		if (child.Type == "paragraph" || child.Type == "heading") && slices.ContainsFunc(child.Children, func(inline *Node) bool { return inline.Type == "text" }) {
			return child
		}
		if found := anchoredTextblock(child); found != nil {
			return found
		}
	}
	return nil
}

// The edit fallback stores what an upload stores (R1): each of the deep review's 20,000 shapes
// (reviewshapes.Shapes), written by each shapeEdit, a replace and an accept both into a paragraph
// that holds a comment's anchor and into one that holds none, and judged by FallBackMisreadWrite
// with the base reader's reading of the same markdown beside it, is stored as an upload of the
// edited document's text stores it: its rendering is that upload's. A shape main stores is never
// refused; one main refuses (reviewshapes.MainRefuses) is refused, its parse included, or stored
// as the upload stores it. Before the edit fallback took the writer's markdown, an insert refused
// the 10 shapes R1 names (8d2cff66), whose upload then took the base reader's reading, as 8 of them
// still do (reviewshapes.UploadReadsAsBase), and which no tree of the rule's reading stored.
func TestTheEditFallbackStoresEveryReviewShapeAsAnUploadDoes(t *testing.T) {
	t.Parallel()
	const shown = 40
	began := time.Now()
	failures := 0
	fail := func(format string, args ...any) {
		t.Helper()
		if failures++; failures <= shown {
			t.Errorf(format, args...)
		}
	}
	mainRefuses := map[int]bool{}
	for _, index := range reviewshapes.MainRefuses {
		mainRefuses[index] = true
	}
	edits, refused, rejected := 0, 0, 0
	for index, shape := range reviewshapes.Shapes() {
		for _, edit := range shapeEdits {
			for _, anchored := range []bool{false, true} {
				if anchored && edit.insert {
					// An insert writes no text an anchor covers.
					continue
				}
				edited, rejection, err := edit.of(shape.Markdown, anchored)
				switch {
				case err != nil && mainRefuses[index]:
					refused++
					continue
				case err != nil:
					fail("shape %d: %s of %q, which main stores: %v", index, edit.name, shape.Markdown, err)
					continue
				case rejection != "":
					rejected++
					continue
				}
				edits++
				_, uploaded, uploadErr := ParseWritten(edited.upload, nil)
				stored, err := FallBackMisreadWrite(edited.before, edited.after, edited.written)
				switch {
				case err != nil && mainRefuses[index]:
					refused++
				case err != nil:
					fail("shape %d: %s of %q (anchored %t), which main stores, is refused: %v", index, edited.name, shape.Markdown, anchored, err)
				case uploadErr != nil:
					fail("shape %d: %s of %q (anchored %t) is stored as %s, where an upload of %q is refused: %v", index, edited.name, shape.Markdown, anchored, inlineSummaries(stored), edited.upload, uploadErr)
				default:
					if rendering, err := Render(stored); err != nil || rendering != uploaded.Markdown {
						fail("shape %d: %s of %q (anchored %t) stores %q (%v), where an upload of the same text stores %q", index, edited.name, shape.Markdown, anchored, rendering, err, uploaded.Markdown)
					}
				}
			}
		}
	}
	t.Logf("%d edits of the review's shapes; %d of a shape main refuses refused, %d rejected before the fallback; in %v", edits, refused, rejected, time.Since(began))
	if failures > shown {
		t.Errorf("%d failures, the first %d shown", failures, shown)
	}
}

// The edit fallback's second tier keeps an anchor (R1, "dropping no comment anchor"). For each of
// the 8 shapes main stores whose upload takes the base reader's reading
// (reviewshapes.UploadReadsAsBase, found again here by the tier each upload takes), written by each
// shapeEdit, a comment's anchor laid over the edited textblock's whole text, over a part of it the
// misread is not in, and over a part that crosses the misread - the first run of characters whose
// link the rule's and the base's readings hold otherwise - is carried onto the base reader's
// reading (carryUnwrittenMarks): the edit is stored as an upload of the edited document's text
// stores it, with its anchor, one span, over the same text.
func TestTheSecondTierKeepsAnAnchorOverTheTextItCovers(t *testing.T) {
	t.Parallel()
	shapes := reviewshapes.Shapes()
	var takesTheBaseReading []int
	for index, shape := range shapes {
		if slices.Contains(reviewshapes.MainRefuses, index) {
			continue
		}
		if _, _, tier, err := parseWritten(shape.Markdown, nil); err == nil && tier == baseReadingTier {
			takesTheBaseReading = append(takesTheBaseReading, index)
		}
	}
	if !slices.Equal(takesTheBaseReading, reviewshapes.UploadReadsAsBase) {
		t.Fatalf("the uploads that take the base reader's reading are of shapes %v, want %v", takesTheBaseReading, reviewshapes.UploadReadsAsBase)
	}
	for _, index := range reviewshapes.UploadReadsAsBase {
		markdown := shapes[index].Markdown
		for _, edit := range shapeEdits {
			edited, rejection, err := edit.of(markdown, false)
			if err != nil || rejection != "" {
				t.Fatalf("shape %d: %s of %q: %v %s", index, edit.name, markdown, err, rejection)
			}
			_, upload, err := ParseWritten(edited.upload, nil)
			if err != nil {
				t.Fatalf("shape %d: an upload of %q is refused: %v", index, edited.upload, err)
			}
			written, err := edited.written()
			if err != nil {
				t.Fatalf("shape %d: %s of %q read by the base reader: %v", index, edited.name, markdown, err)
			}
			textblock, misreadFrom, misreadTo := firstMisreadTextblock(edited.after, written)
			if textblock == nil {
				t.Fatalf("shape %d: %s of %q leaves no textblock whose links the base reader reads otherwise", index, edited.name, markdown)
			}
			length := len(stretchText(textNodes(textblock.Children)))
			// outside is a part of the text the misread is not in: before it, or else after it.
			outside := [2]int{0, misreadFrom}
			if misreadFrom == 0 {
				outside = [2]int{misreadTo, length}
			}
			// crossing starts in the text before the misread and ends inside it, or, where it
			// starts the text, starts inside it and ends after it.
			crossing := [2]int{misreadFrom - 1, misreadFrom + 1}
			if misreadFrom == 0 {
				crossing = [2]int{misreadTo - 1, misreadTo + 1}
			}
			for _, anchor := range []struct {
				name  string
				cover [2]int
			}{
				{"its whole text", [2]int{0, length}},
				{"a part the misread is not in", outside},
				{"a part that crosses the misread", crossing},
			} {
				from, to := runeStart(textblock, max(0, anchor.cover[0])), runeStart(textblock, min(length, anchor.cover[1]))
				if from >= to {
					// The misread takes the whole text: no part of it lies outside the misread.
					t.Logf("shape %d: %s of %q: the misread at %d to %d of %d leaves no text for %s", index, edited.name, markdown, misreadFrom, misreadTo, length, anchor.name)
					continue
				}
				anchored := withNode(edited.after, textblock, commentOver(textblock, from, to))
				_, quote, ok := FindMark(anchored, "proofComment", "c1")
				if !ok {
					t.Fatalf("shape %d: %s: no anchor laid over %s", index, edited.name, anchor.name)
				}
				stored, err := FallBackMisreadWrite(edited.before, anchored, edited.written)
				if err != nil {
					t.Errorf("shape %d: %s of %q, anchored over %s, is refused: %v", index, edited.name, markdown, anchor.name, err)
					continue
				}
				if rendering, err := Render(stored); err != nil || rendering != upload.Markdown {
					t.Errorf("shape %d: %s of %q, anchored over %s, stores %q (%v), where an upload of the same text stores %q", index, edited.name, markdown, anchor.name, rendering, err, upload.Markdown)
				}
				spans := MarkSpans(stored, "proofComment", "c1")
				if _, got, ok := FindMark(stored, "proofComment", "c1"); !ok || got != quote || len(spans) != 1 {
					t.Errorf("shape %d: %s of %q, anchored over %s, stores the anchor over %q (found %t, %d spans), want one span over %q", index, edited.name, markdown, anchor.name, got, ok, len(spans), quote)
				}
			}
		}
	}
}

// firstMisreadTextblock is the first textblock of after whose text written, another reading of
// the same edit, links otherwise, and where in the text of its text nodes the first run of bytes
// whose link the two hold otherwise starts and ends; nil where none is.
func firstMisreadTextblock(after, written *Node) (textblock *Node, from, to int) {
	inline := map[*Node][]*Node{}
	if !pairReadings(after, written, inline) {
		return nil, 0, 0
	}
	Walk(after, func(node *Node) bool {
		base, ok := inline[node]
		if !ok {
			return true
		}
		rule, read := textNodes(node.Children), textNodes(base)
		text := stretchText(rule)
		if text != stretchText(read) {
			return true
		}
		ruleCursor, readCursor := textCursor{nodes: rule, index: -1}, textCursor{nodes: read, index: -1}
		for at := range len(text) {
			differs := !sameLink(linkMarkOf(ruleCursor.at(at)), linkMarkOf(readCursor.at(at)))
			switch {
			case differs && textblock == nil:
				textblock, from, to = node, at, len(text)
			case !differs && textblock != nil:
				to = at
				return false
			}
		}
		return textblock == nil
	})
	return textblock, from, to
}

// textNodes is the text nodes among nodes, in order.
func textNodes(nodes []*Node) []*Node {
	return slices.DeleteFunc(slices.Clone(nodes), func(node *Node) bool { return node.Type != "text" })
}

// runeStart is offset into textblock's text moved back to the start of the character it falls in.
func runeStart(textblock *Node, offset int) int {
	text := stretchText(textNodes(textblock.Children))
	for offset > 0 && offset < len(text) && !utf8.RuneStart(text[offset]) {
		offset--
	}
	return offset
}

// commentOver is a copy of textblock with a comment's anchor, c1, over its text from from to to,
// offsets into the text of its text nodes, which it splits where the anchor starts and ends.
func commentOver(textblock *Node, from, to int) *Node {
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:x")}}}
	out := &Node{Type: textblock.Type, Attrs: textblock.Attrs}
	offset := 0
	for _, node := range textblock.Children {
		if node.Type != "text" {
			out.Children = append(out.Children, node)
			continue
		}
		start, end := offset, offset+len(node.Text)
		offset = end
		for _, cut := range [][2]int{{start, min(max(from, start), end)}, {max(from, start), min(to, end)}, {max(to, start), end}} {
			if cut[0] >= cut[1] {
				continue
			}
			piece := &Node{Type: "text", Attrs: node.Attrs, Text: node.Text[cut[0]-start : cut[1]-start], Marks: slices.Clone(node.Marks)}
			if cut[0] >= from && cut[1] <= to {
				piece.Marks = append(piece.Marks, comment)
				sortMarks(piece.Marks)
			}
			out.Children = append(out.Children, piece)
		}
	}
	return out
}

// withNode is tree with old, one of its nodes, replaced by replacement: a copy of each node above
// old.
func withNode(tree, old, replacement *Node) *Node {
	if tree == old {
		return replacement
	}
	for index, child := range tree.Children {
		if next := withNode(child, old, replacement); next != child {
			children := slices.Clone(tree.Children)
			children[index] = next
			return &Node{Type: tree.Type, Attrs: tree.Attrs, Text: tree.Text, Marks: tree.Marks, Children: children}
		}
	}
	return tree
}

// An edit's stored text is judged as an upload of it is (RefuseMisreadStored, docs' judgeStored),
// so an edit the edit fallback stores through its third tier is stored, as an upload of the same
// text stores R1's third case, review shape 17586 (reviewshapes.PasteReadsOtherwiseInLinks): the
// rule reads the stored text back with one link fewer than the stored tree, and the base reader
// reads it back as that tree. Any other difference in the textblock is still refused: the same
// text with a letter gone, which both readers read back without it.
func TestTheStoredTextJudgeTakesAnEditOfTheThirdCaseAsItsUploadTakesIt(t *testing.T) {
	t.Parallel()
	markdown := reviewshapes.Shapes()[reviewshapes.PasteReadsOtherwiseInLinks].Markdown
	if _, _, tier, err := parseWritten(markdown, nil); err != nil || tier != baseStoredTier {
		t.Fatalf("an upload of %q takes tier %d (%v), not the third: the test proves nothing", markdown, tier, err)
	}
	for _, edit := range shapeEdits {
		for _, anchored := range []bool{false, true} {
			if anchored && edit.insert {
				continue
			}
			edited, rejection, err := edit.of(markdown, anchored)
			if err != nil || rejection != "" {
				t.Fatalf("%s of %q (anchored %t): %v %s", edit.name, markdown, anchored, err, rejection)
			}
			stored, err := FallBackMisreadWrite(edited.before, edited.after, edited.written)
			if err != nil {
				t.Fatalf("%s of %q (anchored %t) is refused: %v", edited.name, markdown, anchored, err)
			}
			rendering, previous := mustRender(t, stored), mustRender(t, edited.before)
			if reading, _, err := storedMisread(stored, rendering); err != nil || reading.difference == "" {
				t.Fatalf("%s of %q (anchored %t) stores %q, which the rule reads back as the stored tree (%v): the test proves nothing", edited.name, markdown, anchored, rendering, err)
			}
			verdict, err := RefuseMisreadStored(edited.before, previous, stored, rendering)
			if err != nil || verdict.Refusal != nil || len(verdict.Excused) > 0 {
				t.Errorf("%s of %q (anchored %t) stores %q, judged %v (excused %+v, %v), where an upload of the same text stores it", edited.name, markdown, anchored, rendering, verdict.Refusal, verdict.Excused, err)
			}
			drifted := strings.Replace(rendering, "agent-hosts", "agent-host", 1)
			if verdict, err := RefuseMisreadStored(edited.before, previous, stored, drifted); err != nil || verdict.Refusal == nil {
				t.Errorf("%s of %q (anchored %t): the stored tree written as %q, a letter short, is judged %v (%v), want a refusal", edited.name, markdown, anchored, drifted, verdict.Refusal, err)
			}
		}
	}
}
