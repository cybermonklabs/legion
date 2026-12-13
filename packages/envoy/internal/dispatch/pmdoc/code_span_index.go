package pmdoc

import (
	"slices"
	"sync/atomic"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// indexedCodeSpanParser is goldmark's code-span parser with its closer search indexed. For each
// opener, goldmark's parser scans the rest of the block for a backtick run of exactly the opener's
// length, so an opener with none scans to the block's end, and a block holding many unmatched runs
// of distinct lengths costs its length once per run (parser/code_span.go). This parser records,
// once per block, where each backtick run of each length starts, by the rule goldmark's scan
// applies: a maximal run of backticks within one of the block's lines. An opener that has no run of
// its length after it is answered as goldmark answers it, its backticks as text and the reader
// moved past them, without the scan; every other opener goes to goldmark's parser, which finds
// that run and builds the span. Every opener so gets goldmark's result, and the closer scans the
// parser still makes cover disjoint stretches, since each ends at a closer the span consumes.
type indexedCodeSpanParser struct {
	parser.InlineParser
}

// codeSpanRunsKey holds a parse's codeSpanRuns in its parser context.
var codeSpanRunsKey = parser.NewContextKey()

// codeSpanRuns is where the backtick runs of one block start, from the block's first opener on:
// by run length, each run's offset in the source, in ascending order, which is the order goldmark
// scans the block's lines in. parent is the block's node: goldmark parses every block through one
// reader it resets, so the node, which it hands each inline parser, names the block.
type codeSpanRuns struct {
	parent ast.Node
	starts map[int][]int
}

// codeSpanScanned, when set, is told how many bytes of lines the code-span parsers read: the index
// builds and the scans of goldmark's parser behind it. codeSpanOpened, when set, is told where each
// opener starts in the source and where the run of its length after it starts, -1 for none.
// nativeCodeSpans, while set, sends every opener to goldmark's parser, as if it were registered in
// this parser's place. Only tests set them.
var (
	codeSpanScanned func(bytes int)
	codeSpanOpened  func(opener, closer int)
	nativeCodeSpans atomic.Bool
)

func (p indexedCodeSpanParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	line, segment := block.PeekLine()
	opener := 0
	for opener < len(line) && line[opener] == '`' {
		opener++
	}
	if native := nativeCodeSpans.Load(); !native || codeSpanOpened != nil {
		from := segment.Start - segment.Padding
		starts := blockCodeSpanRuns(parent, block, pc).starts[opener]
		at, _ := slices.BinarySearch(starts, from+opener)
		matched := at < len(starts)
		if codeSpanOpened != nil {
			closer := -1
			if matched {
				closer = starts[at]
			}
			codeSpanOpened(from, closer)
		}
		if !matched && !native {
			block.Advance(opener)
			return ast.NewTextSegment(segment.WithStop(segment.Start + opener))
		}
	}
	if codeSpanScanned != nil {
		return p.InlineParser.Parse(parent, countingReader{Reader: block}, pc)
	}
	return p.InlineParser.Parse(parent, block, pc)
}

// blockCodeSpanRuns is the runs of the block whose node is parent, read through block from its
// position once per block: a parse holds those of the block it last read, and a later block
// replaces them.
func blockCodeSpanRuns(parent ast.Node, block text.Reader, pc parser.Context) *codeSpanRuns {
	if held, _ := pc.Get(codeSpanRunsKey).(*codeSpanRuns); held != nil && held.parent == parent {
		return held
	}
	runs := &codeSpanRuns{parent: parent, starts: map[int][]int{}}
	lineIndex, position := block.Position()
	for {
		line, segment := block.PeekLine()
		if line == nil {
			break
		}
		if codeSpanScanned != nil {
			codeSpanScanned(len(line))
		}
		for at := 0; at < len(line); {
			if line[at] != '`' {
				at++
				continue
			}
			start := at
			for at < len(line) && line[at] == '`' {
				at++
			}
			runs.starts[at-start] = append(runs.starts[at-start], segment.Start-segment.Padding+start)
		}
		block.AdvanceLine()
	}
	block.SetPosition(lineIndex, position)
	pc.Set(codeSpanRunsKey, runs)
	return runs
}

// countingReader tells codeSpanScanned how many bytes each line read through it holds.
type countingReader struct {
	text.Reader
}

func (r countingReader) PeekLine() ([]byte, text.Segment) {
	line, segment := r.Reader.PeekLine()
	codeSpanScanned(len(line))
	return line, segment
}
