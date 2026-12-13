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
// context (compactRunsKey) and measures with a run's true length wherever a length decides what it
// reads, as the link parser's bound on open labels does (linkLabelStateLength). Every other read
// sees a run's three bytes, which hold the same character.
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
