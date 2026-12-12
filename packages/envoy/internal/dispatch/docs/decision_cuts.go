package docs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The cut of a decisions document's markdown into the texts the release before's Decisions read
// showed for its decisions, which a Keep recorded on a heading of the document summed
// (decision_keeps.text_sha256). It is main's cut of that read (#4369's decisionCuts), which this
// release's Decisions read no longer makes: the conversion reads a Keep through it where the Keep
// holds another sum than its section as this build renders it (keptAcrossRenderers), so a Keep
// recorded before a renderer change carries to the section's decision as that read kept it. It
// goes with the decisions step.

// decisionCut is one decision as a document's markdown holds it: the text the release before's
// Decisions read showed for it, that text's sum (decisionread.TextSum), where its heading's line
// starts in the markdown, and whether it stands alone (decisionCuts). A Keep holds the sum of the
// text that read showed the person who kept the decision, so the cut must be exactly that read's
// text.
//
// kept for one release: decisions-step
type decisionCut struct {
	text  string
	sum   string
	start int
	alone bool
}

// sectionKey names one decision of a document across its versions: its heading, and how many
// decisions before it the document's cut gives that heading (decisionCuts).
//
// kept for one release: decisions-step
type sectionKey struct {
	heading    string
	occurrence int
}

// decisionCuts is a document's markdown cut into its decisions, each one's text and the sum of
// that text, and whether the parser read the markdown. Each cut is the text the release before's
// Decisions read showed for its decision, and a decision that read showed whose heading a list
// item, a quote or a footnote definition holds has none. It cuts by the rule that read's block
// walk cut the document by: a `##` heading outside `## Replaced` and a `###` heading under it
// opens a decision (opensDecisionSection), and a heading of its own level or higher closes it
// wherever it stands - `#` included, which opens none, and a heading inside a typed block, a list
// item, a quote or a footnote definition included - and a deeper heading is text of the decision
// it stands in.
//
// A stored version holds no block id, so a decision is keyed by its heading and by how many
// decisions before it this cut gives that heading (sectionKey): a document that carries one
// heading twice, which a replaced decision made again does, is two decisions here as it is two in
// that read, rather than one the sum cannot name. Its text ends where its last block ends, as that
// read's does, so the same section of two versions sums alike whatever follows it; the text is a
// slice of markdown, so the cut copies nothing.
//
// The cut takes the document's headings and typed blocks from pmdoc's parse of the markdown as a
// stored rendering (pmdoc.RenderingOutline), not from its lines, so it places each where the
// parser does: a heading inside fenced code is no heading, and a list item's fenced code or typed
// block, whose closing line carries the item's indentation, opens no code and closes no typed
// block of the document's. A heading inside a typed block can open a decision. A heading inside a
// list item, a quote or a footnote definition opens none, so the decision that read opened there
// has no cut, but it closes the open one and sets whether the headings after it stand under
// `## Replaced`, as that read's walk read it. Each heading's level and title are the parser's
// heading that starts where the outline's does (pmdoc.OutlineHeading.Start, decisionHeadings), and
// a decision's text starts where its heading's line does (pmdoc.OutlineHeading.LineStart).
//
// That read's text of a decision runs from its heading to the end of the furthest block between
// that heading and the heading that closes it, the blocks inside typed blocks and every other
// container included. The renderer writes one blank line between two blocks at the document's
// level or in a typed block the outline holds, one line feed between a typed block's last block
// and its closing line, and one after the document's last block, and an empty paragraph, which
// writes no text, ends where it starts, right after the blank line before it
// (pmdoc.RenderWithBlockOffsets). So the section's last block ends where the separator the
// renderer writes ahead of the line that closes the section starts: a cut's text runs from its
// heading's line to the start of the two line feeds, a line's end and a blank line, ahead of the
// line of the heading that closes it, or of the one line feed that ends the markdown, so it holds
// the separator before each empty paragraph that ends the section, as that read's text does.
// Where fewer line feeds stand there (the heading that closes it is a typed block's first block,
// one line feed after the block's opening line, which the rule below holds whole, or the markdown
// is not the renderer's), the text ends where they start. Where that text then ends with the
// closing line of a typed block that holds its heading, the section's last block stands inside
// that typed block, so the text ends at the line feed ahead of that closing line, again holding
// the separator before each empty paragraph that ends the section there; the typed blocks that
// hold the heading are read so from the outermost in, since the outermost one's closing line
// comes last. Where an empty paragraph right after that closing line ends the section, the text
// holds that closing line. Each typed block that opens inside the cut, before the line of the
// heading that closes it, is a block of the section, so the text runs at least to the end of that
// block's closing line: a section that a heading inside a typed block closes holds that typed
// block whole. The outermost list, quote or footnote definition that holds the heading that closes
// the decision opens inside the cut too, before that heading, so it is a block of the section and
// the text runs at least to its end: a section that a heading inside a list item, a quote or a
// footnote definition closes holds that whole list, quote or footnote definition. The outline
// gives where each typed block's closing line ends (pmdoc.OutlineTypedBlock.End), where the
// outermost list, quote or footnote definition that holds each heading ends
// (pmdoc.OutlineHeading.ContainerEnd), the innermost typed block that holds each heading
// (pmdoc.OutlineHeading.Within), and the innermost one that holds each typed block
// (pmdoc.OutlineTypedBlock.Within).
//
// A cut stands alone (decisionCut.alone) unless it runs past the closing line of a typed block
// that holds its heading, and only a cut that stands alone then and now is read alone
// (pmdoc.FragmentReadsAs); any other is compared by its sum alone. Such a cut holds that closing
// line without the block's opening line, a fence its text read alone does not read as that
// block's, so two trees can read as one. Typed blocks nest, so the innermost one decides: a cut
// that ends at or before that block's closing line ends before the closing line of every typed
// block that holds it. Such a cut, as a cut whose heading no typed block holds, lies wholly inside
// each typed block that holds its heading and holds whole each typed block that opens inside it,
// so it holds no typed block's opening or closing line without the other, and it holds whole each
// list, quote or footnote definition it touches, so it loses none of their prefixes
// (pmdoc.FragmentReadsAs). A typed block writes its lines with no prefix, so such a cut reads
// alone as it stands.
//
// A document the parser refuses gives no cuts, and read false: a version the conversion could not
// read, whose Keep it carries by its sum alone.
//
// kept for one release: decisions-step
func decisionCuts(markdown string) (cuts map[sectionKey]decisionCut, read bool) {
	outline, err := pmdoc.RenderingOutline(markdown)
	if err != nil {
		return map[sectionKey]decisionCut{}, false
	}
	syntax, err := pmdoc.ReadSyntax(markdown)
	if err != nil {
		return map[sectionKey]decisionCut{}, false
	}
	headings := decisionHeadings(markdown, syntax)
	typed := outline.TypedBlocks
	cuts = map[sectionKey]decisionCut{}
	seen := map[string]int{}
	type section struct {
		key   sectionKey
		level int
		start int
		// within is the innermost typed block that holds the heading, as its index in typed, or
		// -1 where none does (pmdoc.OutlineHeading.Within).
		within int
	}
	var open *section
	inReplaced := false
	// holders lists the typed blocks that hold the open decision's heading, the innermost first.
	var holders []int
	// next is the first typed block no cut has read. The cuts come in document order, and each
	// reads the typed blocks that open before the line of the heading that closes it, where the
	// next cut starts at the earliest, so no two cuts read one typed block.
	next := 0
	// ended is where the open decision's text ends where the line at closing closes the section
	// and the renderer writes separator line feeds ahead of that line: closing, backed up over at
	// most separator line feeds, and so over fewer where fewer stand there.
	ended := func(closing, separator int) int {
		end := closing
		for end > open.start && closing-end < separator {
			char := markdown[end-1]
			// A lone CR ends a line in the outline's read.
			if char != '\n' && (char != '\r' || end < len(markdown) && markdown[end] == '\n') {
				break
			}
			end--
		}
		return end
	}
	// closeAt closes the open decision at closing, which separator line feeds stand ahead of: the
	// start of the line of the heading that closes it, after a blank line, or the markdown's end,
	// after the line feed that ends its last line. containerEnd is where the outermost list, quote
	// or footnote definition that holds that heading ends (pmdoc.OutlineHeading.ContainerEnd), or
	// -1 where none does.
	closeAt := func(closing, separator, containerEnd int) {
		if open == nil {
			return
		}
		end := ended(closing, separator)
		holders = holders[:0]
		for index := open.within; index >= 0; index = typed[index].Within {
			holders = append(holders, index)
		}
		// The section's last block stands before the closing line of each typed block that holds
		// the heading and that the text ends with, the outermost first, and ends at the line feed
		// ahead of that line.
		for index := len(holders) - 1; index >= 0; index-- {
			if end == typed[holders[index]].End {
				end = strings.LastIndexAny(markdown[:end], "\r\n")
			}
		}
		// A list, quote or footnote definition that holds the heading that closes the decision is
		// a block of the section, held whole, and so is each typed block that opens inside the cut.
		end = max(end, containerEnd)
		for next < len(typed) && typed[next].Start <= open.start {
			next++
		}
		for ; next < len(typed) && typed[next].Start < closing; next++ {
			end = max(end, typed[next].End)
		}
		text := markdown[open.start:end]
		cuts[open.key] = decisionCut{
			text:  text,
			sum:   decisionread.TextSum(text),
			start: open.start,
			alone: open.within == -1 || end <= typed[open.within].End,
		}
		open = nil
	}
	for _, at := range outline.Headings {
		read, held := headings[at.Start]
		if !held {
			continue
		}
		level, heading := read.level, read.title
		if open != nil && level <= open.level {
			closeAt(at.LineStart, len("\n\n"), at.ContainerEnd)
		}
		if level <= 2 {
			inReplaced = level == 2 && heading == replacedPartTitle
		}
		// A heading inside a list item, a quote or a footnote definition opens no decision.
		if open == nil && at.ContainerEnd < 0 && opensDecisionSection(level, inReplaced) {
			occurrence := seen[heading]
			seen[heading] = occurrence + 1
			open = &section{
				key:    sectionKey{heading: heading, occurrence: occurrence},
				level:  level,
				start:  at.LineStart,
				within: at.Within,
			}
		}
	}
	closeAt(len(markdown), len("\n"), -1)
	return cuts, true
}

// decisionHeading is a heading of the parser's syntax tree: its level and its title, the source of
// its content from its first inline node to its last, trimmed. In the markdown a document stores,
// that is the title the release before's Decisions read read off a heading block's own markdown,
// the line after its `#` run, so the heading a version is keyed by is the heading that read named.
type decisionHeading struct {
	level int
	title string
}

// decisionHeadings is each heading of syntax, the parser's syntax tree of markdown, by the byte
// offset it starts at (pmdoc.OutlineHeading.Start).
//
// kept for one release: decisions-step
func decisionHeadings(markdown string, syntax *pmdoc.SyntaxNode) map[int]decisionHeading {
	headings := map[int]decisionHeading{}
	pmdoc.WalkSyntax(syntax, func(node *pmdoc.SyntaxNode) bool {
		if node.Type != "heading" || node.Depth == nil || node.From < 0 {
			return true
		}
		heading := decisionHeading{level: *node.Depth}
		if content := node.Children; len(content) > 0 && content[0].From >= 0 && content[len(content)-1].To >= content[0].From {
			heading.title = strings.TrimSpace(markdown[content[0].From:content[len(content)-1].To])
		}
		headings[node.From] = heading
		return false
	})
	return headings
}
