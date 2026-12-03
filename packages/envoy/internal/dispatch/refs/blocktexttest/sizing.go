package blocktexttest

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Production's shape on 2026-12-01T23:38:50Z (dispatch://INFRA-7336/comment/307436e9-27d1-4803-9a61-667a60b96698),
// which the sizing fixtures of api's TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape and
// docs' TestTheDocUpdatesFixtureIsShapedLikeProductions hold their documents to: 466,413 indexed
// versions of 63,028 documents, 4,507,539 blocks of 63,029 documents and 1,629,398 links.
const (
	ProductionVersionsPerDocument = 466413.0 / 63028
	ProductionBlocksPerDocument   = 4507539.0 / 63029
	ProductionLinksPerBlock       = 1629398.0 / 4507539
)

// SizingVersions is how many versions document of a sizing fixture of documents documents is
// written in: the first three fifths in 7 and the rest in 8, which over 300 documents is 180 in 7
// and 120 in 8, 7.40 a document, as production's 7.40.
func SizingVersions(document, documents int) int {
	if document < documents*3/5 {
		return 7
	}
	return 8
}

// SizingDocument is the markdown of document (from 0) of a sizing fixture at version (from 1),
// drawn from the fixture's sources (designSource and workerSource): a run of their top-level
// blocks from a start of the document's own, as long as brings its blocks nearest production's
// blocks a document, with a leaf edit of its own for each version after the first (a sentence
// added to one paragraph or list item, which the later versions keep), and with links at
// production's rate of links a block, each appended to one of the paragraphs and list items,
// spread evenly over them. link answers the dispatch:// reference of each link slot, the same at
// every version; a slot it answers empty for holds no link.
func SizingDocument(document, version int, link func(slot int) string) string {
	window := sizingWindowOf(document)
	lines := slices.Clone(window.lines)
	var prose []int
	fenced := false
	for index, line := range lines {
		switch {
		case strings.HasPrefix(line, "```"):
			fenced = !fenced
		case fenced, strings.TrimSpace(line) == "", strings.HasPrefix(line, "#"), strings.HasPrefix(line, "|"):
		default:
			prose = append(prose, index)
		}
	}
	for edit := 2; edit <= version; edit++ {
		at := prose[(document+(edit-2)*5)%len(prose)]
		lines[at] += fmt.Sprintf(" Revised in version %d.", edit)
	}
	slots := int(math.Round(ProductionLinksPerBlock * float64(window.blocks)))
	for slot := range slots {
		reference := link(slot)
		if reference == "" {
			continue
		}
		at := prose[(2*slot+1)*len(prose)/(2*slots)]
		lines[at] += " See " + reference + "."
	}
	return joinLines(lines)
}

// sizingWindow is the run of the sources' top-level blocks a sizing document is drawn from, and
// how many blocks it holds.
type sizingWindow struct {
	lines  []string
	blocks int
}

// sizingWindows is each sizing document's window, by its document, made once.
var sizingWindows sync.Map

// sizingWindowOf is document's window: the sources' top-level blocks from its own start on, as
// many as bring the blocks the run parses into nearest ProductionBlocksPerDocument. A run is
// counted whole, since a list that follows a list continues it; the segments' own counts, which
// that can only lower, give the first run to count.
func sizingWindowOf(document int) sizingWindow {
	if window, made := sizingWindows.Load(document); made {
		return window.(sizingWindow)
	}
	segments, alone := sizingSegments(), sizingSegmentBlocks()
	start := (document * 7) % len(segments)
	run := func(taken int) sizingWindow {
		var lines []string
		for index := range taken {
			if index > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, segments[(start+index)%len(segments)]...)
		}
		return sizingWindow{lines: lines, blocks: countBlocks(lines)}
	}
	nearer := func(a, b sizingWindow) bool {
		return math.Abs(float64(a.blocks)-ProductionBlocksPerDocument) < math.Abs(float64(b.blocks)-ProductionBlocksPerDocument)
	}
	taken, estimate := 0, 0
	for taken < len(segments) && float64(estimate) < ProductionBlocksPerDocument {
		estimate += alone[(start+taken)%len(segments)]
		taken++
	}
	window := run(taken)
	for ; taken > 1; taken-- {
		shorter := run(taken - 1)
		if !nearer(shorter, window) {
			break
		}
		window = shorter
	}
	for ; taken < len(segments); taken++ {
		longer := run(taken + 1)
		if !nearer(longer, window) {
			break
		}
		window = longer
	}
	sizingWindows.Store(document, window)
	return window
}

// countBlocks is how many identified blocks the markdown of lines renders.
func countBlocks(lines []string) int {
	tree, err := pmdoc.Parse(joinLines(lines))
	if err != nil {
		panic(fmt.Sprintf("blocktexttest: parse a sizing document of the fixture's sources: %v", err))
	}
	pmdoc.EnsureBlockIDs(tree)
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		panic(fmt.Sprintf("blocktexttest: render a sizing document of the fixture's sources: %v", err))
	}
	return len(offsets)
}

func joinLines(lines []string) string {
	return strings.Join(lines, "\n") + "\n"
}

// sizingSegments is the top-level blocks of the fixture's sources, in order, each as its lines, the
// worker skill's front matter left out. A top-level block starts after a blank line, outside a
// code block, at a line that is not indented: an indented line after a blank one continues the
// list item above it.
var sizingSegments = sync.OnceValue(func() [][]string {
	var segments [][]string
	for _, source := range []string{designSource, workerSource} {
		lines := strings.Split(strings.TrimRight(source, "\n"), "\n")
		if lines[0] == "---" {
			for end := 1; end < len(lines); end++ {
				if lines[end] == "---" {
					lines = lines[end+1:]
					break
				}
			}
		}
		var current []string
		flush := func() {
			for len(current) > 0 && strings.TrimSpace(current[len(current)-1]) == "" {
				current = current[:len(current)-1]
			}
			if len(current) > 0 {
				segments = append(segments, current)
			}
			current = nil
		}
		fenced := false
		for index, line := range lines {
			if !fenced && index > 0 && strings.TrimSpace(lines[index-1]) == "" && line != "" && line[0] != ' ' {
				flush()
			}
			if strings.HasPrefix(line, "```") {
				fenced = !fenced
			}
			if len(current) == 0 && strings.TrimSpace(line) == "" {
				continue
			}
			current = append(current, line)
		}
		flush()
	}
	return segments
})

// sizingSegmentBlocks is how many blocks each of sizingSegments renders alone.
var sizingSegmentBlocks = sync.OnceValue(func() []int {
	segments := sizingSegments()
	blocks := make([]int, len(segments))
	for index, segment := range segments {
		blocks[index] = countBlocks(segment)
	}
	return blocks
})
