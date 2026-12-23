package text

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The code context CodeAtOffsets answers at an offset is the one CodeRanges reads there:
// a reader that scans one block of a rendered document
// starting from that context stands where a reading of the whole document stands, so a
// reference written inside a fenced code block is in code for both.
//
// The two are compared over every document of pmdoc's corpus, the shapes this repository's
// renderer is held to, at the first byte of every line of each: a block of a rendered document
// begins at a line, so every block offset of every shape is among them and so is every offset
// between them. The relation is strict containment - an offset inside a code block's range but
// not on its opening line - because the reading enters a block on that line: CodeRanges holds
// the opening line in the range, so that an address written in an info string is in code, while
// a reading standing at the line's first byte has not entered it yet.
func TestTheCodeContextOfAnOffsetIsTheOneCodeRangesReads(t *testing.T) {
	t.Parallel()
	shapes, err := filepath.Glob(filepath.Join("..", "pmdoc", "testdata", "corpus", "*.md"))
	if err != nil {
		t.Fatalf("list pmdoc's corpus: %v", err)
	}
	if len(shapes) == 0 {
		t.Fatal("pmdoc's corpus holds no shape to compare")
	}
	compared := 0
	for _, shape := range shapes {
		read, err := os.ReadFile(shape)
		if err != nil {
			t.Fatalf("read %s: %v", shape, err)
		}
		body := string(read)
		offsets := lineStarts(body)
		carried := CodeAtOffsets(body, offsets)
		if len(carried) != len(offsets) {
			t.Fatalf("%s: CodeAtOffsets answered %d offsets, want %d", shape, len(carried), len(offsets))
		}
		ranges := CodeRanges(body)
		for index, offset := range offsets {
			compared++
			want := insideACodeBlock(ranges, offset)
			if got := carried[index].InCode(); got != want {
				t.Fatalf("%s: the reading at offset %d stands in code = %v, want %v (%#v)",
					shape, offset, got, want, carried[index])
			}
			if !carried[index].InCode() || carried[index].Indented {
				continue
			}
			if char := carried[index].FenceChar; char != '`' && char != '~' {
				t.Fatalf("%s: the fence open at offset %d was written with %q, want a backtick or a tilde", shape, offset, char)
			}
			if width := carried[index].FenceWidth; width < 3 {
				t.Fatalf("%s: the fence open at offset %d is %d characters wide, want three or more", shape, offset, width)
			}
		}
	}
	t.Logf("the code context of %d offsets over %d shapes of pmdoc's corpus is the one CodeRanges reads", compared, len(shapes))
}

// A block-local scan that reads FenceLine before the bytes from an offset on stands where the
// whole reading stands there: at every line of pmdoc's corpus inside a fenced code block opened at
// the top level, the fence line and then those bytes open a code block at once, and it ends
// exactly where the whole body's block does.
func TestAFenceLineReopensTheFenceItsOffsetStandsIn(t *testing.T) {
	t.Parallel()
	shapes, err := filepath.Glob(filepath.Join("..", "pmdoc", "testdata", "corpus", "*.md"))
	if err != nil {
		t.Fatalf("list pmdoc's corpus: %v", err)
	}
	compared := 0
	for _, shape := range shapes {
		read, err := os.ReadFile(shape)
		if err != nil {
			t.Fatalf("read %s: %v", shape, err)
		}
		body := string(read)
		offsets := lineStarts(body)
		contexts := CodeAtOffsets(body, offsets)
		ranges := CodeRanges(body)
		for index, offset := range offsets {
			line := contexts[index].FenceLine()
			if line == "" {
				continue
			}
			end := -1
			for _, held := range ranges {
				if held.Block && held.Start < offset && offset < held.End && body[held.Start] == contexts[index].FenceChar {
					end = held.End
				}
			}
			if end < 0 {
				continue
			}
			shift := len(line) + len("\n")
			got := -1
			for _, local := range CodeRanges(line + "\n" + body[offset:]) {
				if local.Block && local.Start == 0 {
					got = local.End - shift + offset
					break
				}
			}
			if got != end {
				t.Fatalf("%s: read from offset %d behind the fence line %q, the code block ends at %d, want the whole body's %d", shape, offset, line, got, end)
			}
			compared++
		}
	}
	if compared == 0 {
		t.Fatal("no line of pmdoc's corpus stands in a top-level fence, so nothing is compared")
	}
	t.Logf("%d offsets inside top-level fences over %d shapes read their fence's end behind the fence line", compared, len(shapes))
}

// lineStarts is the first byte of every line of body, in order: 0 for a body holding anything at
// all, and the byte after each line feed that is not the body's last.
func lineStarts(body string) []int {
	if body == "" {
		return nil
	}
	starts := []int{0}
	for at := range len(body) {
		if body[at] == '\n' && at+1 < len(body) {
			starts = append(starts, at+1)
		}
	}
	return starts
}

// insideACodeBlock reports whether offset stands inside one of the code blocks of ranges and
// past the first byte of the line that opened it.
func insideACodeBlock(ranges []CodeRange, offset int) bool {
	for _, candidate := range ranges {
		if candidate.Block && candidate.Start < offset && offset < candidate.End {
			return true
		}
	}
	return false
}

// For top-level fences CodeAtOffsets allocates its answer and sink: two allocations,
// independent of how many code blocks the body holds. Container state is not exercised here.
//
//nolint:paralleltest // it measures allocation (testing.AllocsPerRun refuses a parallel test).
func TestCodeAtOffsetsAllocatesItsAnswerAlone(t *testing.T) {
	var body strings.Builder
	for range 500 {
		body.WriteString("A paragraph of prose.\n\n```\nfenced code\n```\n\n")
	}
	held := body.String()
	offsets := []int{len(held) - 1}
	allocated := testing.AllocsPerRun(5, func() { CodeAtOffsets(held, offsets) })
	if allocated > 2 {
		t.Errorf("CodeAtOffsets made %.0f allocations over 500 code blocks, want only its answer and sink (two allocations)", allocated)
	}
}

// The whole reader drops exactly one leading mark. A block context uses the same ranges
// without moving the caller's offsets, including offsets on either side of that mark.
func TestCodeAtOffsetsCountsTheLeadingByteOrderMark(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"\ufeff```\ndispatch://CORE-1\n```\n\nTail.",
		"\ufeff    dispatch://CORE-1\n\nTail.",
		"\ufeff\ufeff```\ndispatch://CORE-1\n```\n\nTail.",
		"\ufeff> ```\n> dispatch://CORE-1\n> ```\n\nTail.",
	} {
		offsets := make([]int, len(body)+1)
		for index := range offsets {
			offsets[index] = index
		}
		contexts := CodeAtOffsets(body, offsets)
		ranges := CodeRanges(body)
		for index, offset := range offsets {
			if offsets[index] != index {
				t.Fatal("the context read changed its caller's offsets")
			}
			if want := insideACodeBlock(ranges, offset); contexts[index].InCode() != want {
				t.Fatalf("%q at %d: context %+v, ranges %+v", body, offset, contexts[index], ranges)
			}
		}
	}
}
