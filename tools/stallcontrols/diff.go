package main

import (
	"fmt"
	"strings"
)

// opcode is a run of lines that is equal ('='), replaced ('r'), deleted ('-') or inserted ('+')
// between before[i1:i2] and after[j1:j2].
type opcode struct {
	tag            byte
	i1, i2, j1, j2 int
}

// unifiedDiff is the patch from before to after of the file at name, with three lines of context
// and a/ and b/ prefixes: the record a verdict keeps of its mutation. It is empty when nothing
// changed.
func unifiedDiff(before, after, name string) string {
	a, b := linesWithEnds(before), linesWithEnds(after)
	groups := grouped(opcodes(a, b), 3)
	if len(groups) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("--- a/" + name + "\n+++ b/" + name + "\n")
	for _, group := range groups {
		first, last := group[0], group[len(group)-1]
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(first.i1, last.i2), hunkRange(first.j1, last.j2))
		for _, op := range group {
			if op.tag == '=' {
				for _, line := range a[op.i1:op.i2] {
					out.WriteString(" " + line)
				}
				continue
			}
			if op.tag == 'r' || op.tag == '-' {
				for _, line := range a[op.i1:op.i2] {
					out.WriteString("-" + line)
				}
			}
			if op.tag == 'r' || op.tag == '+' {
				for _, line := range b[op.j1:op.j2] {
					out.WriteString("+" + line)
				}
			}
		}
	}
	return out.String()
}

func linesWithEnds(text string) []string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func hunkRange(start, stop int) string {
	beginning, length := start+1, stop-start
	if length == 1 {
		return fmt.Sprint(beginning)
	}
	if length == 0 {
		beginning--
	}
	return fmt.Sprintf("%d,%d", beginning, length)
}

// opcodes is the edit from a to b: the common head and tail of the two, and a longest common
// subsequence of the lines between, which a mutation keeps to a few lines.
func opcodes(a, b []string) []opcode {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	middleA, middleB := a[head:len(a)-tail], b[head:len(b)-tail]
	// longest[i][j] is the length of a longest common subsequence of middleA[i:] and middleB[j:].
	longest := make([][]int, len(middleA)+1)
	for i := range longest {
		longest[i] = make([]int, len(middleB)+1)
	}
	for i := len(middleA) - 1; i >= 0; i-- {
		for j := len(middleB) - 1; j >= 0; j-- {
			if middleA[i] == middleB[j] {
				longest[i][j] = longest[i+1][j+1] + 1
			} else {
				longest[i][j] = max(longest[i+1][j], longest[i][j+1])
			}
		}
	}
	type match struct{ i, j int }
	matches := []match{}
	for i := range head {
		matches = append(matches, match{i, i})
	}
	for i, j := 0, 0; i < len(middleA) && j < len(middleB); {
		switch {
		case middleA[i] == middleB[j]:
			matches = append(matches, match{head + i, head + j})
			i, j = i+1, j+1
		case longest[i+1][j] >= longest[i][j+1]:
			i++
		default:
			j++
		}
	}
	for k := range tail {
		matches = append(matches, match{len(a) - tail + k, len(b) - tail + k})
	}
	matches = append(matches, match{len(a), len(b)})
	var codes []opcode
	i, j := 0, 0
	for _, m := range matches {
		switch {
		case i < m.i && j < m.j:
			codes = append(codes, opcode{'r', i, m.i, j, m.j})
		case i < m.i:
			codes = append(codes, opcode{'-', i, m.i, j, m.j})
		case j < m.j:
			codes = append(codes, opcode{'+', i, m.i, j, m.j})
		}
		if m.i < len(a) {
			if n := len(codes); n > 0 && codes[n-1].tag == '=' && codes[n-1].i2 == m.i {
				codes[n-1].i2, codes[n-1].j2 = m.i+1, m.j+1
			} else {
				codes = append(codes, opcode{'=', m.i, m.i + 1, m.j, m.j + 1})
			}
		}
		i, j = m.i+1, m.j+1
	}
	return codes
}

// grouped is the hunks of codes with n lines of context: changes closer than 2n equal lines share
// a hunk, and a run of codes with no change is no hunk.
func grouped(codes []opcode, n int) [][]opcode {
	if len(codes) == 0 {
		return nil
	}
	codes = append([]opcode(nil), codes...)
	if first := &codes[0]; first.tag == '=' {
		first.i1, first.j1 = max(first.i1, first.i2-n), max(first.j1, first.j2-n)
	}
	if last := &codes[len(codes)-1]; last.tag == '=' {
		last.i2, last.j2 = min(last.i2, last.i1+n), min(last.j2, last.j1+n)
	}
	var groups [][]opcode
	var group []opcode
	for _, op := range codes {
		if op.tag == '=' && op.i2-op.i1 > 2*n {
			group = append(group, opcode{'=', op.i1, min(op.i2, op.i1+n), op.j1, min(op.j2, op.j1+n)})
			groups = append(groups, group)
			group = nil
			op.i1, op.j1 = max(op.i1, op.i2-n), max(op.j1, op.j2-n)
		}
		group = append(group, op)
	}
	if len(group) > 0 && !(len(group) == 1 && group[0].tag == '=') {
		groups = append(groups, group)
	}
	return groups
}
