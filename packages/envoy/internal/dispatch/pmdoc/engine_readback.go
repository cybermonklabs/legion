package pmdoc

import (
	"slices"
	"strings"

	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"
)

// engineMarkdown reads inline markdown as inlineMarkdown does, except that it judges whether a
// `*`, `_` or `~` run opens or closes by the browser editor's engine's classes (emphasisParser and
// tildeParser with engine set), which differ from goldmark's for a character the two class apart
// (classifiedApart): U+0085, a symbol outside the Basic Multilingual Plane, a byte-order mark. Its
// two parsers stand right before inlineMarkdown's own for those characters (priority 500), which
// so read no run; every other parser, Parse's and the default ones alike, is unchanged. That is all
// it models of the engine: every other way the engine reads markdown otherwise than Parse does is
// read as Parse reads it. The writer reads a run back under it only where U+000B or U+0085 stands
// at a text's edge (engineRefuses), where it writes those characters as they are.
var engineMarkdown = func() inlineReader {
	runs := parser.WithInlineParsers(util.Prioritized(emphasisParser{rules: editorRules, engine: true}, 499),
		util.Prioritized(tildeParser{rules: editorRules, engine: true}, 499))
	return inlineReader{
		run:             parser.NewParser(append(inlineParserOptions(editorRules), runs)...),
		withDefinitions: parser.NewParser(append(append(inlineParserOptions(editorRules), footnoteParserOptions()...), runs)...),
	}
}()

// engineRefuses reports whether the browser editor's engine, as far as the writer can read it
// (engineMarkdown), reads the inline run written from from, its later lines behind prefix,
// otherwise than as nodes, whose footnote labels are labels and whose inlineSignature is
// signature; with lossEngine, otherwise than as nodes less marks whose delimiter run stands right
// beside U+000B or U+0085, with their delimiters read as text (losesOnlyBesideAsIs).
func (r *renderer) engineRefuses(from int, prefix string, labels, signature []string, nodes []*Node, loss asIsLoss) bool {
	read, _, err := parseInlineWithDefinitions(runLines(r.b.Bytes()[from:], prefix), labels, engineMarkdown)
	return err != nil || !slices.Equal(inlineSignature(read), signature) && (loss != lossEngine || !losesOnlyBesideAsIs(read, nodes))
}

// runLines is written, the inline markdown a run or a segment of one wrote, as the readers read
// it: its own lines, with the prefix its later lines are written behind taken off (blockLine).
func runLines(written []byte, prefix string) string {
	var lines strings.Builder
	lines.Grow(len(written))
	for start := 0; start < len(written); {
		stop, next := blockLine(written, start, prefix)
		lines.Write(written[start:stop])
		start = next
	}
	return lines.String()
}

// inlineUnit is a unit of a textblock's inline nodes as the readers' check reads them: a
// character of a text (char), or a node that is not text (its inlineSignature, node).
type inlineUnit struct {
	char rune
	node string
}

// delimiter reports whether the unit is a `*`, `_` or `~` of a text.
func (u inlineUnit) delimiter() bool {
	return u.node == "" && (u.char == '*' || u.char == '_' || u.char == '~')
}

// inlineUnits is a textblock's inline nodes as units, and the range of units each mark covers,
// side by side texts under one mark being one range.
type inlineUnits struct {
	units []inlineUnit
	spans []markSpan
}

// markSpan is a mark over the units from start to end: its type and, for a link, its address
// and title (key), as inlineSignature compares them.
type markSpan struct {
	key, markType string
	start, end    int
}

func unitsOf(nodes []*Node) inlineUnits {
	var read inlineUnits
	for _, node := range nodes {
		start := len(read.units)
		if node.Type != "text" {
			read.units = append(read.units, inlineUnit{node: inlineSignature([]*Node{node})[0]})
			continue
		}
		for _, char := range node.Text {
			read.units = append(read.units, inlineUnit{char: char})
		}
	marks:
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			key := mark.Type + "|" + link.Href.Value() + "|" + link.Title.Value()
			for at := range read.spans {
				if read.spans[at].key == key && read.spans[at].end == start {
					read.spans[at].end = len(read.units)
					continue marks
				}
			}
			read.spans = append(read.spans, markSpan{key: key, markType: mark.Type, start: start, end: len(read.units)})
		}
	}
	return read
}

// asIsAlignmentChoices bounds how many times losesOnlyBesideAsIs's search may try both readings
// of a delimiter character that is both want's own and one a lost run could leave: past it, a
// reading counts as changed. Every other step of the search has one way to go and is not counted.
const asIsAlignmentChoices = 1 << 10

// losesOnlyBesideAsIs reports whether read, a reading of the inline nodes want, differs from them
// only as the readers' check excuses for text holding U+000B or U+0085
// (packages/proof-editor/docs/touching-marks-probe.md, "The check"): no U+FFFD, and only strong,
// emphasis or strikethrough marks lost whose delimiter run stands right beside one of those
// characters (its start or end is beside one), each with its delimiter characters (`*` or `_`, or
// `~`) read as text where one of its runs may stand: at a mark's bound within it. Every other unit
// reads as itself and every other mark keeps its type and range. It tries each alignment of read
// with want that inserts only such characters, since want's own text can hold them too: it walks
// both in step, and only where read's unit both matches want's and could have been left by a lost
// run does it try both, the one choice it counts (asIsAlignmentChoices).
func losesOnlyBesideAsIs(read, want []*Node) bool {
	got, tree := unitsOf(read), unitsOf(want)
	if slices.Contains(got.units, inlineUnit{char: '\uFFFD'}) {
		return false
	}
	besideAsIs := func(gap int) bool {
		return gap > 0 && whitespaceAsIs(tree.units[gap-1].char) || gap < len(tree.units) && whitespaceAsIs(tree.units[gap].char)
	}
	mayBeLost := func(span markSpan) bool {
		return markDelimiter(Mark{Type: span.markType}) != 0 && (besideAsIs(span.start) || besideAsIs(span.end))
	}
	runGap := make([]bool, len(tree.units)+1)
	for _, lost := range tree.spans {
		for _, bound := range tree.spans {
			for _, gap := range [...]int{bound.start, bound.end} {
				runGap[gap] = runGap[gap] || mayBeLost(lost) && lost.start <= gap && gap <= lost.end
			}
		}
	}
	runChar := func(span markSpan, unit inlineUnit) bool {
		if span.markType == "strike_through" {
			return unit.char == '~'
		}
		return unit.char == '*' || unit.char == '_'
	}
	inserted := make([]bool, 0, len(got.units))
	fits := func() bool {
		gap := make([]int, len(inserted)+1)
		for at, extra := range inserted {
			gap[at+1] = gap[at]
			if !extra {
				gap[at+1]++
			}
		}
		kept := make(map[markSpan]bool, len(got.spans))
		for _, span := range got.spans {
			span.start, span.end = gap[span.start], gap[span.end]
			if kept[span] || !slices.Contains(tree.spans, span) {
				return false
			}
			kept[span] = true
		}
		var lost []markSpan
		for _, span := range tree.spans {
			if !kept[span] {
				if !mayBeLost(span) {
					return false
				}
				lost = append(lost, span)
			}
		}
		for at, extra := range inserted {
			if extra && !slices.ContainsFunc(lost, func(span markSpan) bool {
				return span.start <= gap[at] && gap[at] <= span.end && runChar(span, got.units[at])
			}) {
				return false
			}
		}
		return true
	}
	choices := 0
	// walk aligns read from j with want from i, inserted holding the alignment so far; on failure
	// it leaves inserted as it found it.
	var walk func(i, j int) bool
	walk = func(i, j int) bool {
		from := len(inserted)
		for {
			if len(got.units)-j < len(tree.units)-i {
				break
			}
			if j == len(got.units) {
				if fits() {
					return true
				}
				break
			}
			matches := i < len(tree.units) && got.units[j] == tree.units[i]
			extra := runGap[i] && got.units[j].delimiter()
			if matches && extra {
				if choices++; choices > asIsAlignmentChoices {
					break
				}
				inserted = append(inserted, false)
				if walk(i+1, j+1) {
					return true
				}
				inserted[len(inserted)-1] = true
				if walk(i, j+1) {
					return true
				}
				break
			}
			if !matches && !extra {
				break
			}
			inserted = append(inserted, extra)
			if !extra {
				i++
			}
			j++
		}
		inserted = inserted[:from]
		return false
	}
	return walk(0, 0)
}
