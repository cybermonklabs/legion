// Copyright (c) 2013, Patrick Mezard
// All rights reserved.
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
//     Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//     Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//     The names of its contributors may not be used to endorse or promote
// products derived from this software without specific prior written
// permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS
// IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED
// TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A
// PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
// HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
// SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED
// TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
//
// Modified: sequenceMatcher, matchingBlocks, opCodes, groupedOpCodes and writeUnifiedDiff are
// github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2's SequenceMatcher,
// GetMatchingBlocks, GetOpCodes, GetGroupedOpCodes and WriteUnifiedDiff (difflib/difflib.go),
// holding each line as the number of its class of equal lines rather than as a string.

package text

import (
	"hash/maphash"
	"math"
	"strconv"
	"strings"
	"sync"
)

// The unified diff a named version's event carries is the one github.com/pmezard/go-difflib
// writes (GetUnifiedDiffString over NewMatcher, with three lines of context), byte for byte:
// the diff is an answer, and a reader compares it with what that library writes. This is that
// library's SequenceMatcher and unified-diff grouping, ported to hold a document's lines as
// numbers rather than as strings: a line is the class of lines of the same content it belongs
// to, found in an open-addressing table over the second text's lines, so the matcher holds a few
// words for each line and copies no line. The library cuts each text into a slice of strings and
// keeps, for every line of the first text it passes, a map of the run lengths it found, which
// for a document of a megabyte is several times the document.
//
// Every rule is the library's own: autojunk on, as NewMatcher sets it, with no junk function, so
// a line of the second text more than one in a hundred of its lines carry, in a text of 200
// lines or more, is popular and is found by no line of the first; the longest match is the one
// starting earliest in the first text, then earliest in the second, extended over equal lines
// on both sides, popular ones included; the matching blocks are found by recursing to the left
// of each match before the right, and adjacent ones are joined; and the grouping and the ranges
// of each hunk are those of GetGroupedOpCodes and WriteUnifiedDiff.

// diffSide is one text of a diff, cut into lines as wholeUnifiedDiff cuts it: the empty text has
// no line, and any other is its text less one final line feed (text), split after each "\n",
// with a "\n" written after the last line. Every line then ends in a "\n" its content holds no
// other of, so two lines are one exactly where their contents are.
type diffSide struct {
	text  string
	lines int
}

func newDiffSide(text string) diffSide {
	if text == "" {
		return diffSide{}
	}
	text = strings.TrimSuffix(text, "\n")
	return diffSide{text: text, lines: strings.Count(text, "\n") + 1}
}

// each calls visit with the content of every line of the side in turn.
func (s diffSide) each(visit func(line int, content string)) {
	at := 0
	for line := range s.lines {
		end := strings.IndexByte(s.text[at:], '\n')
		if end < 0 {
			end = len(s.text) - at
		}
		visit(line, s.text[at:at+end])
		at += end + 1
	}
}

// diffLines reads the lines of a side forward from its first, which is the order a unified diff
// writes them in: content is the line asked for, at or after the one asked before.
type diffLines struct {
	side diffSide
	line int
	at   int
}

func (l *diffLines) content(line int) string {
	for l.line < line {
		l.at += strings.IndexByte(l.side.text[l.at:], '\n') + 1
		l.line++
	}
	end := strings.IndexByte(l.side.text[l.at:], '\n')
	if end < 0 {
		end = len(l.side.text) - l.at
	}
	return l.side.text[l.at : l.at+end]
}

// lineClasses is the classes of the second text's lines: slots is an open-addressing table, under
// three quarters full, whose slot holds a class plus one and 0 when empty, and a class's content
// is the second text's bytes from starts to ends, the first line of the class. A probe compares
// the content of every class it passes, so two contents whose hashes meet are two classes.
type lineClasses struct {
	seed   maphash.Seed
	text   string
	slots  []int32
	starts []int32
	ends   []int32
}

// slot is where content stands in the table, or the empty slot it would take.
func (c *lineClasses) slot(content string) uint64 {
	mask := uint64(len(c.slots) - 1)
	at := maphash.String(c.seed, content) & mask
	for {
		class := c.slots[at] - 1
		if class < 0 || c.text[c.starts[class]:c.ends[class]] == content {
			return at
		}
		at = (at + 1) & mask
	}
}

// sequenceMatcher is the library's SequenceMatcher over the two sides' lines: aClass and bClass
// are each line's class, aClass -1 for a line of the first text no line of the second carries;
// the lines of the second text that class c holds, ascending, are b2j[b2jStart[c]:b2jStart[c+1]],
// empty for a popular class; and prev and cur are the run lengths the longest-match search
// carries from one line of the first text to the next (the library's j2len and newj2len), zero
// but where a search is running.
type sequenceMatcher struct {
	aClass, bClass []int32
	b2jStart, b2j  []int32
	prev, cur      []int32
	// scratch holds the pooled slices owned by this matcher until release returns them.
	scratch *diffScratch
}

// diffScratch holds pointer-free int32 slices reused across unified diffs so diffing a large
// document allocates no fresh index tables per edit. Slices grown past maxPooledDiffInts are
// dropped on release so an unusually large diff never parks huge buffers in the pool.
type diffScratch struct {
	aClass, bClass []int32
	slots          []int32
	starts, ends   []int32
	counts         []int32
	b2jStart, b2j  []int32
	prev, cur      []int32
}

const maxPooledDiffInts = 65_536

var diffScratchPool sync.Pool

func ensureInt32(dst []int32, n int) []int32 {
	if cap(dst) >= n {
		return dst[:n]
	}
	return make([]int32, n)
}

func capPooledInt32(s []int32) []int32 {
	if cap(s) > maxPooledDiffInts {
		return nil
	}
	return s[:0]
}

func (m *sequenceMatcher) release() {
	s := m.scratch
	if s == nil {
		return
	}
	m.scratch = nil
	s.aClass = capPooledInt32(s.aClass)
	s.bClass = capPooledInt32(s.bClass)
	s.slots = capPooledInt32(s.slots)
	s.starts = capPooledInt32(s.starts)
	s.ends = capPooledInt32(s.ends)
	s.counts = capPooledInt32(s.counts)
	s.b2jStart = capPooledInt32(s.b2jStart)
	s.b2j = capPooledInt32(s.b2j)
	s.prev = capPooledInt32(s.prev)
	s.cur = capPooledInt32(s.cur)
	diffScratchPool.Put(s)
}

func newSequenceMatcher(a, b diffSide) *sequenceMatcher {
	if len(a.text) >= math.MaxInt32 || len(b.text) >= math.MaxInt32 {
		panic("text: a unified diff of a text past 2 GiB")
	}
	scratch, _ := diffScratchPool.Get().(*diffScratch)
	if scratch == nil {
		scratch = &diffScratch{}
	}
	scratch.aClass = ensureInt32(scratch.aClass, a.lines)
	scratch.bClass = ensureInt32(scratch.bClass, b.lines)
	size := 8
	for size*3 < b.lines*4 {
		size *= 2
	}
	scratch.slots = ensureInt32(scratch.slots, size)
	clear(scratch.slots)
	initialClasses := min(b.lines, 256)
	if cap(scratch.starts) < initialClasses {
		scratch.starts = make([]int32, 0, initialClasses)
		scratch.ends = make([]int32, 0, initialClasses)
		scratch.counts = make([]int32, 0, initialClasses)
	} else {
		scratch.starts = scratch.starts[:0]
		scratch.ends = scratch.ends[:0]
		scratch.counts = scratch.counts[:0]
	}
	m := &sequenceMatcher{aClass: scratch.aClass, bClass: scratch.bClass, scratch: scratch}
	classes := lineClasses{seed: maphash.MakeSeed(), text: b.text, slots: scratch.slots, starts: scratch.starts, ends: scratch.ends}
	counts := scratch.counts
	at := 0
	b.each(func(line int, content string) {
		slot := classes.slot(content)
		class := classes.slots[slot] - 1
		if class < 0 {
			class = int32(len(classes.starts))
			classes.slots[slot] = class + 1
			classes.starts = append(classes.starts, int32(at))
			classes.ends = append(classes.ends, int32(at+len(content)))
			counts = append(counts, 0)
		}
		m.bClass[line] = class
		counts[class]++
		at += len(content) + 1
	})
	scratch.starts, scratch.ends, scratch.counts = classes.starts, classes.ends, counts
	a.each(func(line int, content string) {
		m.aClass[line] = classes.slots[classes.slot(content)] - 1
	})
	// A popular class is purged from b2j, as chainB purges it: a text of 200 lines or more, and a
	// class more than one in a hundred of its lines carry.
	if b.lines >= 200 {
		popular := int32(b.lines/100 + 1)
		for class, count := range counts {
			if count > popular {
				counts[class] = 0
			}
		}
	}
	// counts becomes where each class's lines start in b2j, and then, as b2j is filled, where
	// they end, which is where the next class's start.
	scratch.b2jStart = ensureInt32(scratch.b2jStart, len(counts)+1)
	m.b2jStart = scratch.b2jStart
	total := int32(0)
	for class, count := range counts {
		m.b2jStart[class] = total
		total += count
	}
	m.b2jStart[len(counts)] = total
	scratch.b2j = ensureInt32(scratch.b2j, int(total))
	m.b2j = scratch.b2j
	for line, class := range m.bClass {
		if counts[class] > 0 {
			m.b2j[m.b2jStart[class]] = int32(line)
			m.b2jStart[class]++
		}
	}
	for class := len(counts) - 1; class > 0; class-- {
		m.b2jStart[class] = m.b2jStart[class-1]
	}
	if len(counts) > 0 {
		m.b2jStart[0] = 0
	}
	scratch.prev = ensureInt32(scratch.prev, b.lines)
	scratch.cur = ensureInt32(scratch.cur, b.lines)
	clear(scratch.prev)
	clear(scratch.cur)
	m.prev, m.cur = scratch.prev, scratch.cur
	return m
}

// same reports whether line i of the first text is line j of the second.
func (m *sequenceMatcher) same(i, j int) bool {
	return m.aClass[i] >= 0 && m.aClass[i] == m.bClass[j]
}

// indices is the lines of the second text that line i of the first carries, as b2j holds them.
func (m *sequenceMatcher) indices(i int) []int32 {
	class := m.aClass[i]
	if class < 0 {
		return nil
	}
	return m.b2j[m.b2jStart[class]:m.b2jStart[class+1]]
}

// zeroRuns zeroes the run lengths runs holds for line i of the first text within [blo, bhi), which
// is every one a search set for that line.
func (m *sequenceMatcher) zeroRuns(runs []int32, i, blo, bhi int) {
	for _, j := range m.indices(i) {
		if int(j) < blo {
			continue
		}
		if int(j) >= bhi {
			break
		}
		runs[j] = 0
	}
}

// longestMatch is the library's findLongestMatch over a[alo:ahi] and b[blo:bhi], with no junk.
func (m *sequenceMatcher) longestMatch(alo, ahi, blo, bhi int) diffMatch {
	besti, bestj, bestsize := alo, blo, 0
	for i := alo; i < ahi; i++ {
		for _, j32 := range m.indices(i) {
			j := int(j32)
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := int32(1)
			if j > 0 {
				k += m.prev[j-1]
			}
			m.cur[j] = k
			if int(k) > bestsize {
				besti, bestj, bestsize = i-int(k)+1, j-int(k)+1, int(k)
			}
		}
		if i > alo {
			m.zeroRuns(m.prev, i-1, blo, bhi)
		}
		m.prev, m.cur = m.cur, m.prev
	}
	if ahi > alo {
		m.zeroRuns(m.prev, ahi-1, blo, bhi)
	}
	for besti > alo && bestj > blo && m.same(besti-1, bestj-1) {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && m.same(besti+bestsize, bestj+bestsize) {
		bestsize++
	}
	return diffMatch{a: besti, b: bestj, size: bestsize}
}

type diffMatch struct{ a, b, size int }

// matchingBlocks is the library's GetMatchingBlocks: the matches, adjacent ones joined, and the
// sentinel (len(a), len(b), 0) last.
func (m *sequenceMatcher) matchingBlocks() []diffMatch {
	var matched []diffMatch
	var blocks func(alo, ahi, blo, bhi int)
	blocks = func(alo, ahi, blo, bhi int) {
		match := m.longestMatch(alo, ahi, blo, bhi)
		i, j, k := match.a, match.b, match.size
		if k > 0 {
			if alo < i && blo < j {
				blocks(alo, i, blo, j)
			}
			matched = append(matched, match)
			if i+k < ahi && j+k < bhi {
				blocks(i+k, ahi, j+k, bhi)
			}
		}
	}
	blocks(0, len(m.aClass), 0, len(m.bClass))
	joined := matched[:0]
	i1, j1, k1 := 0, 0, 0
	for _, block := range matched {
		if i1+k1 == block.a && j1+k1 == block.b {
			k1 += block.size
			continue
		}
		if k1 > 0 {
			joined = append(joined, diffMatch{i1, j1, k1})
		}
		i1, j1, k1 = block.a, block.b, block.size
	}
	if k1 > 0 {
		joined = append(joined, diffMatch{i1, j1, k1})
	}
	return append(joined, diffMatch{len(m.aClass), len(m.bClass), 0})
}

type diffOp struct {
	tag            byte
	i1, i2, j1, j2 int
}

// opCodes is the library's GetOpCodes.
func (m *sequenceMatcher) opCodes() []diffOp {
	i, j := 0, 0
	matching := m.matchingBlocks()
	codes := make([]diffOp, 0, len(matching))
	for _, match := range matching {
		ai, bj, size := match.a, match.b, match.size
		tag := byte(0)
		switch {
		case i < ai && j < bj:
			tag = 'r'
		case i < ai:
			tag = 'd'
		case j < bj:
			tag = 'i'
		}
		if tag > 0 {
			codes = append(codes, diffOp{tag, i, ai, j, bj})
		}
		i, j = ai+size, bj+size
		if size > 0 {
			codes = append(codes, diffOp{'e', ai, i, bj, j})
		}
	}
	return codes
}

// groupedOpCodes is the library's GetGroupedOpCodes(n).
func (m *sequenceMatcher) groupedOpCodes(n int) [][]diffOp {
	codes := m.opCodes()
	if len(codes) == 0 {
		codes = []diffOp{{'e', 0, 1, 0, 1}}
	}
	if c := codes[0]; c.tag == 'e' {
		codes[0] = diffOp{c.tag, max(c.i1, c.i2-n), c.i2, max(c.j1, c.j2-n), c.j2}
	}
	if c := codes[len(codes)-1]; c.tag == 'e' {
		codes[len(codes)-1] = diffOp{c.tag, c.i1, min(c.i2, c.i1+n), c.j1, min(c.j2, c.j1+n)}
	}
	nn := n + n
	var groups [][]diffOp
	var group []diffOp
	for _, c := range codes {
		i1, i2, j1, j2 := c.i1, c.i2, c.j1, c.j2
		if c.tag == 'e' && i2-i1 > nn {
			group = append(group, diffOp{c.tag, i1, min(i2, i1+n), j1, min(j2, j1+n)})
			groups = append(groups, group)
			group = nil
			i1, j1 = max(i1, i2-n), max(j1, j2-n)
		}
		group = append(group, diffOp{c.tag, i1, i2, j1, j2})
	}
	if len(group) > 0 && (len(group) != 1 || group[0].tag != 'e') {
		groups = append(groups, group)
	}
	return groups
}

// unifiedDiffOf is GetUnifiedDiffString of the lines of previous and current, from "previous" to
// "current" with three lines of context: an empty string where the two texts hold the same lines.
// It writes the diff twice over the same hunks, once to measure it and once into a builder of
// that size.
func unifiedDiffOf(previous, current string) string {
	a, b := newDiffSide(previous), newDiffSide(current)
	matcher := newSequenceMatcher(a, b)
	groups := matcher.groupedOpCodes(3)
	matcher.release()
	if len(groups) == 0 {
		return ""
	}
	size := writeUnifiedDiff(nil, a, b, groups)
	var out strings.Builder
	out.Grow(size)
	writeUnifiedDiff(&out, a, b, groups)
	return out.String()
}

// writeUnifiedDiff writes the hunks of groups as WriteUnifiedDiff writes them to out, and answers
// how many bytes that is; a nil out is written nothing and only measured.
func writeUnifiedDiff(out *strings.Builder, a, b diffSide, groups [][]diffOp) int {
	written := 0
	write := func(s string) {
		written += len(s)
		if out != nil {
			out.WriteString(s)
		}
	}
	var number [20]byte
	writeRange := func(start, stop int) {
		beginning, length := start+1, stop-start
		if length == 1 {
			write(string(strconv.AppendInt(number[:0], int64(beginning), 10)))
			return
		}
		if length == 0 {
			beginning--
		}
		write(string(strconv.AppendInt(number[:0], int64(beginning), 10)))
		write(",")
		write(string(strconv.AppendInt(number[:0], int64(length), 10)))
	}
	aLines, bLines := diffLines{side: a}, diffLines{side: b}
	write("--- previous\n+++ current\n")
	for _, group := range groups {
		first, last := group[0], group[len(group)-1]
		write("@@ -")
		writeRange(first.i1, last.i2)
		write(" +")
		writeRange(first.j1, last.j2)
		write(" @@\n")
		for _, c := range group {
			if c.tag == 'e' {
				for line := c.i1; line < c.i2; line++ {
					write(" ")
					write(aLines.content(line))
					write("\n")
				}
				continue
			}
			if c.tag == 'r' || c.tag == 'd' {
				for line := c.i1; line < c.i2; line++ {
					write("-")
					write(aLines.content(line))
					write("\n")
				}
			}
			if c.tag == 'r' || c.tag == 'i' {
				for line := c.j1; line < c.j2; line++ {
					write("+")
					write(bLines.content(line))
					write("\n")
				}
			}
		}
	}
	return written
}
