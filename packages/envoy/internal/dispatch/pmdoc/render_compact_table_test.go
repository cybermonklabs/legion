package pmdoc

import (
	"sort"

	"github.com/yuin/goldmark/parser"
)

// compactRun is a backtick run four or more long that holds a byte of a code span's fence, written
// as three backticks at at, with its true length.
type compactRun struct {
	at, length int
}

// compactRuns is a compact writing's runs in the order they stand. A reader finds it in its parse
// context (compactRunsKey) and reads each run at its true length: the code span parser
// (codeSpanParser) and the link parser's bound on open labels (linkLabelStateLength). Every other
// reader reads a run's three bytes, which hold the same character.
type compactRuns struct {
	runs []compactRun
	// extra is, for each run, how many bytes it and the runs before it stand for past their three.
	extra []int
}

var compactRunsKey = parser.NewContextKey()

func compactRunsOf(pc parser.Context) *compactRuns {
	table, _ := pc.Get(compactRunsKey).(*compactRuns)
	return table
}

// find is where the run at at stands among t's runs, or where one would.
func (t *compactRuns) find(at int) (int, bool) {
	index := sort.Search(len(t.runs), func(index int) bool { return t.runs[index].at >= at })
	return index, index < len(t.runs) && t.runs[index].at == at
}

// width is the true width of the backtick run of width bytes at at: a run recorded there, or one
// read from a recorded run's second byte, after a backslash escaped its first.
func (t *compactRuns) width(at, width int) int {
	if t == nil {
		return width
	}
	if index, ok := t.find(at); ok && width == 3 {
		return t.runs[index].length
	}
	if index, ok := t.find(at - 1); ok && width == 2 {
		return t.runs[index].length - 1
	}
	return width
}

// trueOffset is the offset in the full writing that compact offset at stands for, and false at a
// run's third byte, which stands for every backtick past its second.
func (t *compactRuns) trueOffset(at int) (int, bool) {
	if t == nil || len(t.runs) == 0 {
		return at, true
	}
	if len(t.extra) != len(t.runs) {
		t.extra = make([]int, len(t.runs))
		sum := 0
		for index, run := range t.runs {
			sum += run.length - 3
			t.extra[index] = sum
		}
	}
	index, _ := t.find(at)
	if index == 0 {
		return at, true
	}
	index--
	run := t.runs[index]
	switch at - run.at {
	case 1:
		return at + t.extra[index] - (run.length - 3), true
	case 2:
		return 0, false
	}
	return at + t.extra[index], true
}
