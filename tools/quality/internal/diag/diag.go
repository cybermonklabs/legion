// Package diag holds one tool's findings and compares a base side's with a head side's.
package diag

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Finding is one diagnostic of one tool, on one side.
type Finding struct {
	Tool    string
	Rule    string // "errcheck", "SC2086", "AM09", "TS2322", "no-circular", "exports", "MD001", "truthy"
	Path    string // repository-relative, slash-separated
	Line    int    // 1-based; 0 when the tool names no line
	Message string
	Anchor  string // the flagged line's text with surrounding white space trimmed; for a finding with no line, the tool's own identity (a cycle, an export name)
}

// Delta is what a change did to one tool's findings. New and Unchanged carry head values;
// Fixed carries base values.
type Delta struct {
	New, Fixed, Unchanged []Finding
}

// Key is a finding's identity on both sides: its tool, rule, path, message and anchor, joined
// with NUL. The line is not part of it, so a line inserted above a finding keeps it the same
// finding. Each run of digits in the message reads as one '#': a message that measures what it
// flags ("Function 'f' is too long (85 > 60)", "This file has too many lines (1204)") keeps its
// identity while the measure moves, so a finding the base already has is never new for growing.
func (f Finding) Key() string {
	return strings.Join([]string{f.Tool, f.Rule, f.Path, countless(f.Message), f.Anchor}, "\x00")
}

// countless is s with each run of ASCII digits replaced by one '#'.
func countless(s string) string {
	if !strings.ContainsAny(s, "0123456789") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inRun := false
	for i := range len(s) {
		digit := '0' <= s[i] && s[i] <= '9'
		switch {
		case !digit:
			b.WriteByte(s[i])
		case !inRun:
			b.WriteByte('#')
		}
		inRun = digit
	}
	return b.String()
}

// Compare matches base and head findings as multisets of Key, after mapping each base Path
// through renames (old path to new path). Of b equal findings at the base and h at the head,
// min(b, h) are unchanged, the other head ones new and the other base ones fixed. Each list is in
// path and line order, and within one key the findings earliest in the file are the matched ones.
func Compare(base, head []Finding, renames map[string]string) Delta {
	base, head = sorted(base), sorted(head)
	baseKeys := make([]string, len(base))
	unmatched := make(map[string]int, len(base))
	for i, f := range base {
		if to, ok := renames[f.Path]; ok {
			f.Path = to
		}
		baseKeys[i] = f.Key()
		unmatched[baseKeys[i]]++
	}
	var d Delta
	for _, f := range head {
		k := f.Key()
		if unmatched[k] > 0 {
			unmatched[k]--
			d.Unchanged = append(d.Unchanged, f)
		} else {
			d.New = append(d.New, f)
		}
	}
	// What is left of each key's count is the base findings no head finding matched: the last
	// ones of the key in file order.
	seen := make(map[string]int, len(unmatched))
	total := make(map[string]int, len(unmatched))
	for _, k := range baseKeys {
		total[k]++
	}
	for i, f := range base {
		k := baseKeys[i]
		seen[k]++
		if seen[k] > total[k]-unmatched[k] {
			d.Fixed = append(d.Fixed, f)
		}
	}
	return d
}

func sorted(findings []Finding) []Finding {
	out := slices.Clone(findings)
	slices.SortStableFunc(out, func(a, b Finding) int {
		return cmp.Or(
			strings.Compare(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			strings.Compare(a.Rule, b.Rule),
			strings.Compare(a.Message, b.Message),
			strings.Compare(a.Anchor, b.Anchor),
		)
	})
	return out
}

// AnchorAt is the text of line line of the file path under root, with surrounding white space
// trimmed: the anchor of a finding a tool placed on that line. Line 0 gives "" and reads no file;
// a line past the file's end gives "".
func AnchorAt(root, path string, line int) (string, error) {
	if line <= 0 {
		return "", nil
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		return "", err
	}
	return AnchorIn(content, line), nil
}

// AnchorIn is AnchorAt over a file's content already read, for a caller that anchors many
// findings of one file.
func AnchorIn(content []byte, line int) string {
	if line <= 0 {
		return ""
	}
	for ; line > 1; line-- {
		i := bytes.IndexByte(content, '\n')
		if i < 0 {
			return ""
		}
		content = content[i+1:]
	}
	if i := bytes.IndexByte(content, '\n'); i >= 0 {
		content = content[:i]
	}
	return string(bytes.TrimSpace(content))
}
