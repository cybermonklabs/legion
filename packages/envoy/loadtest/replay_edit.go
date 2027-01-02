package main

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

type replayEditOp struct {
	Op       string  `json:"op"`
	Find     string  `json:"find,omitempty"`
	With     *string `json:"with,omitempty"`
	After    string  `json:"after,omitempty"`
	Before   string  `json:"before,omitempty"`
	Block    string  `json:"block,omitempty"`
	Markdown string  `json:"markdown,omitempty"`
}

func planEdit(text, diff string, delta int, rngSeed uint64, docID, itemID string) ([]replayEditOp, string, bool, bool) {
	if diff != "" && !diffCut(diff) {
		if ops, next, ok := diffOps(text, diff); ok {
			return ops, next, true, true
		}
	}
	ops, next, ok := substituteEdit(text, delta, rngSeed, docID, itemID)
	if !ok {
		return nil, text, false, false
	}
	return ops, next, false, true
}

func diffCut(diff string) bool {
	if len(diff) >= replayDiffCap {
		return true
	}
	lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	return strings.HasPrefix(lines[len(lines)-1], "… (")
}

type diffRun struct {
	at             int
	removed, added []string
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+\d+(?:,\d+)? @@`)

func diffRuns(lines []string, diff string) ([]diffRun, bool) {
	var runs []diffRun
	open := false
	old := -1
	for _, l := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			m := hunkHeader.FindStringSubmatch(l)
			if m == nil {
				return nil, false
			}
			start, _ := strconv.Atoi(m[1])
			old, open = max(0, start-1), false
			if m[2] == "0" {
				old = start
			}
		case old < 0, strings.HasPrefix(l, `\`):
		case l == "" || l[0] == ' ' || l[0] == '-':
			text := ""
			if l != "" {
				text = l[1:]
			}
			if old >= len(lines) || lines[old] != text {
				return nil, false
			}
			switch {
			case l == "" || l[0] == ' ':
				open = false
			case !open || len(runs[len(runs)-1].added) > 0:
				runs, open = append(runs, diffRun{at: old, removed: []string{text}}), true
			default:
				runs[len(runs)-1].removed = append(runs[len(runs)-1].removed, text)
			}
			old++
		case l[0] == '+':
			if !open {
				runs, open = append(runs, diffRun{at: old}), true
			}
			runs[len(runs)-1].added = append(runs[len(runs)-1].added, l[1:])
		default:
			return nil, false
		}
	}
	return runs, len(runs) > 0
}

func diffOps(text, diff string) ([]replayEditOp, string, bool) {
	lines := strings.Split(text, "\n")
	runs, ok := diffRuns(lines, diff)
	if !ok {
		return nil, "", false
	}
	var ops []replayEditOp
	shift := 0
	for _, run := range runs {
		at := run.at + shift
		switch {
		case len(run.removed) == len(run.added):
			for k, a := range run.added {
				if run.removed[k] == a {
					continue
				}
				find, with, ok := lineOp(scanMarkdown(strings.Join(lines, "\n")), at+k, a)
				if !ok {
					return nil, "", false
				}
				lines[at+k] = a
				ops = append(ops, replayEditOp{Op: "replace", Find: find, With: &with})
			}
		case len(run.removed) == 0:
			op, ok := insertOp(scanMarkdown(strings.Join(lines, "\n")), at, run.added)
			if !ok {
				return nil, "", false
			}
			lines = slices.Insert(lines, at, run.added...)
			ops = append(ops, op)
		default:
			return nil, "", false
		}
		shift += len(run.added) - len(run.removed)
	}
	return ops, strings.Join(lines, "\n"), true
}

func lineOp(d *mdDoc, li int, a string) (find, with string, ok bool) {
	l := d.lines[li]
	r := l.text
	lPlain := d.plain(li)
	aContent, aPlain := plainBytes(a)
	if lPlain == nil || aPlain == nil {
		return "", "", false
	}
	p := 0
	for p < len(r) && p < len(a) && r[p] == a[p] {
		p++
	}
	q := 0
	for q < len(r)-p && q < len(a)-p && r[len(r)-1-q] == a[len(a)-1-q] {
		q++
	}
	shift := len(a) - len(r)
	s, e := wordStart(r, p), wordEnd(r, len(r)-q)
	for {
		if !allPlain(lPlain, s, e) || !allPlain(aPlain, s, e+shift) {
			return "", "", false
		}
		find, with = r[s:e], a[s:e+shift]
		if strings.TrimSpace(find) != "" && with != "" && (s > aContent || opensText(with)) && d.unique(find, l.start+s) {
			return find, with, true
		}
		if ne := wordEnd(r, skipSpaces(r, e)); ne > e && allPlain(lPlain, s, ne) && allPlain(aPlain, s, ne+shift) {
			e = ne
		} else if ns := wordStart(r, skipSpacesBack(r, s)); ns < s && allPlain(lPlain, ns, e) && allPlain(aPlain, ns, e+shift) {
			s = ns
		} else {
			return "", "", false
		}
	}
}

func insertOp(d *mdDoc, at int, added []string) (replayEditOp, bool) {
	n, lines := len(added), d.lines
	blank := func(i int) bool { return i >= len(lines) || lines[i].text == "" }
	var j int
	var frag []string
	switch {
	case n >= 2 && added[0] == "" && added[n-1] != "" && at > 0 && !blank(at-1) && blank(at):
		j, frag = at-1, added[1:]
	case n >= 2 && added[n-1] == "" && added[0] != "" && at >= 2 && blank(at-1) && !blank(at):
		j, frag = at-2, added[:n-1]
	default:
		return replayEditOp{}, false
	}
	if frag[0] == "" || frag[len(frag)-1] == "" || slices.ContainsFunc(frag, func(f string) bool { return strings.HasPrefix(strings.TrimSpace(f), ":::") }) {
		return replayEditOp{}, false
	}
	l := lines[j].text
	if !lines[j].editable || (j > 0 && !blank(j-1)) || !blank(j+1) || strings.HasPrefix(l, "|") || (blockStart(l) > 0 && !strings.HasPrefix(l, "#")) {
		return replayEditOp{}, false
	}
	if listItem.MatchString(frag[len(frag)-1]) && j+2 < len(lines) && listItem.MatchString(lines[j+2].text) {
		return replayEditOp{}, false
	}
	quote, ok := d.anchorRun(j)
	if !ok {
		return replayEditOp{}, false
	}
	return replayEditOp{Op: "insert", After: quote, Markdown: strings.Join(frag, "\n")}, true
}

var listItem = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])(?:\s|$)`)

func (d *mdDoc) anchorRun(li int) (string, bool) {
	plain, text := d.plain(li), d.lines[li].text
	type run struct{ s, e int }
	var runs []run
	for i := 0; i < len(plain); {
		if !plain[i] {
			i++
			continue
		}
		s := i
		for i < len(plain) && plain[i] {
			i++
		}
		s, e := skipSpaces(text[:i], s), skipSpacesBack(text, i)
		if e > s {
			runs = append(runs, run{s, e})
		}
	}
	slices.SortStableFunc(runs, func(a, b run) int { return (b.e - b.s) - (a.e - a.s) })
	for _, r := range runs {
		if d.unique(text[r.s:r.e], d.lines[li].start+r.s) {
			return text[r.s:r.e], true
		}
	}
	return "", false
}

func opensText(with string) bool {
	r, _ := utf8.DecodeRuneInString(with)
	return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !orderedStart.MatchString(with)
}

var orderedStart = regexp.MustCompile(`^\d+[.)]`)

func wordStart(s string, i int) int {
	for i > 0 && s[i-1] != ' ' {
		i--
	}
	return i
}

func wordEnd(s string, i int) int {
	for i < len(s) && s[i] != ' ' {
		i++
	}
	return i
}

func skipSpaces(s string, i int) int {
	for i < len(s) && s[i] == ' ' {
		i++
	}
	return i
}

func skipSpacesBack(s string, i int) int {
	for i > 0 && s[i-1] == ' ' {
		i--
	}
	return i
}

func allPlain(plain []bool, s, e int) bool {
	if s < 0 || e > len(plain) || s >= e {
		return s == e && s >= 0 && e <= len(plain)
	}
	for _, p := range plain[s:e] {
		if !p {
			return false
		}
	}
	return true
}

func substituteEdit(text string, delta int, rngSeed uint64, docID, itemID string) ([]replayEditOp, string, bool) {
	cands := fallbackCandidates(text)
	order := fallbackOrder(rngSeed, docID, itemID, cands)
	tried := map[string]bool{}
	for _, c := range order {
		tried[c] = true
	}
	for _, c := range cands {
		if !tried[c] {
			order = append(order, c)
		}
	}
	salt := int(replayHash(rngSeed, "edit", itemID) % 1000)
	d := scanMarkdown(text)
	cur, rest := text, delta
	var ops []replayEditOp
	for _, c := range order {
		if at := strings.Index(text, c); !d.plainRun(at, at+len(c)) || !d.unique(c, at) || (len(ops) > 0 && strings.Count(cur, c) != 1) {
			continue
		}
		at := strings.Index(cur, c)
		n := max(1, len(c)+rest)
		with := padText(n, salt+len(ops))
		ops = append(ops, replayEditOp{Op: "replace", Find: c, With: &with})
		cur, rest = cur[:at]+with+cur[at+len(c):], rest-(n-len(c))
		if rest >= 0 {
			break
		}
	}
	return ops, cur, len(ops) > 0
}

type mdLine struct {
	start    int
	text     string
	editable bool
}

type mdDoc struct {
	text     string
	lines    []mdLine
	rendered string
	masks    map[int][]bool
}

func frontMatterEnd(text string) int {
	unmarked, mark := dispatchtext.WithoutLeadingMark(text)
	past, _ := dispatchtext.FrontMatterEnd(unmarked)
	if past == 0 {
		return 0
	}
	return mark + past
}

func scanMarkdown(text string) *mdDoc {
	d := &mdDoc{text: text, masks: map[int][]bool{}}
	var rendered strings.Builder
	code, _ := dispatchtext.CodeBlockLines(text)
	lines := strings.Split(text, "\n")
	front := frontMatterEnd(text)
	directive, start := 0, 0
	for i, line := range lines {
		l := mdLine{start: start, text: line}
		start += len(line) + 1
		trimmed := strings.TrimSpace(line)
		switch {
		case l.start < front:
		case code[i]:
			rendered.WriteString(line + " ")
		case strings.HasPrefix(trimmed, ":::"):
			if closesTypedBlock(trimmed) {
				directive = max(0, directive-1)
			} else {
				directive++
			}
		default:
			l.editable = directive == 0
			if t := renderedLine(line[blockStart(line):]); t != "" {
				rendered.WriteString(t + " ")
			}
		}
		d.lines = append(d.lines, l)
	}
	d.rendered = rendered.String()
	return d
}

func closesTypedBlock(trimmed string) bool {
	return strings.HasPrefix(trimmed, ":::") && strings.Trim(trimmed, ":") == ""
}

func (d *mdDoc) plain(i int) []bool {
	if !d.lines[i].editable {
		return nil
	}
	m, ok := d.masks[i]
	if !ok {
		_, m = plainBytes(d.lines[i].text)
		d.masks[i] = m
	}
	return m
}

func (d *mdDoc) unique(find string, at int) bool {
	return strings.Count(d.text, find) == 1 && strings.Index(d.text, find) == at && strings.Count(d.rendered, find) == 1
}

func (d *mdDoc) plainRun(from, to int) bool {
	i := sort.Search(len(d.lines), func(i int) bool { return d.lines[i].start > from }) - 1
	if i < 0 || to > d.lines[i].start+len(d.lines[i].text) {
		return false
	}
	return allPlain(d.plain(i), from-d.lines[i].start, to-d.lines[i].start)
}

const inlineSyntax = "`*_~[]<>\\|&@"

var (
	blockPrefix    = regexp.MustCompile(`^(?:[-*+][ \t]+\[[ xX]\]|[-*+]|\d+[.)]|>|#{1,6})(?:[ \t]+|$)`)
	linkDefinition = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:`)
)

func blockStart(line string) int {
	c := len(line) - len(strings.TrimLeft(line, " "))
	for {
		loc := blockPrefix.FindStringIndex(line[c:])
		if loc == nil || loc[1] == 0 {
			return c
		}
		c += loc[1]
	}
}

func plainBytes(line string) (int, []bool) {
	if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || strings.Trim(line, "-*_= \t") == "" ||
		(strings.HasPrefix(strings.TrimLeft(line, " "), "[") && linkDefinition.MatchString(line)) {
		return 0, nil
	}
	c := blockStart(line)
	if strings.Trim(line[c:], "|:- \t") == "" {
		return c, nil
	}
	plain := make([]bool, len(line))
	for i := c; i < len(line); i++ {
		plain[i] = line[i] != '\t' && strings.IndexByte(inlineSyntax, line[i]) < 0 && !(line[i] == '!' && i+1 < len(line) && line[i+1] == '[')
	}
	for i := c; i < len(line)-1; i++ {
		if line[i] == '\\' {
			plain[i+1] = false
			i++
		}
	}
	for i := c; i < len(line); {
		if line[i] != '`' || (i > 0 && line[i-1] == '\\') {
			i++
			continue
		}
		n := runLen(line, i, '`')
		end := closingRun(line, i+n, '`', n)
		if end < 0 {
			i += n
			continue
		}
		clear(plain[i:end])
		i = end
	}
	for _, delim := range []byte{'*', '_', '~'} {
		first, last := -1, -1
		for i := c; i < len(line); i++ {
			if line[i] == delim && (i == 0 || line[i-1] != '\\') {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		if first >= 0 {
			clear(plain[first : last+1])
		}
	}
	for i := c; i < len(line); i++ {
		switch line[i] {
		case '[':
			if end := matching(line, i, '[', ']'); end > 0 {
				if end+1 < len(line) && line[end+1] == '(' {
					if close := matching(line, end+1, '(', ')'); close > 0 {
						end = close
					}
				}
				clear(plain[i : end+1])
				i = end
			}
		case '<':
			if end := strings.IndexByte(line[i:], '>'); end > 0 {
				clear(plain[i : i+end+1])
				i += end
			}
		}
	}
	for i := c; i < len(line); {
		j := wordEnd(line, i)
		if w := line[i:j]; strings.Contains(w, "://") || strings.Contains(w, "@") || strings.HasPrefix(w, "www.") {
			clear(plain[i:j])
		}
		i = skipSpaces(line, j)
	}
	for i := c; i < len(line); i++ {
		if line[i] != ' ' {
			continue
		}
		j := skipSpaces(line, i)
		if i == c || j == len(line) || line[i-1] == '|' || line[j] == '|' {
			clear(plain[i:j])
		}
		i = j - 1
	}
	return c, plain
}

func runLen(s string, i int, b byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == b {
		n++
	}
	return n
}

func closingRun(s string, i int, b byte, n int) int {
	for i < len(s) {
		if s[i] != b {
			i++
			continue
		}
		m := runLen(s, i, b)
		if m == n {
			return i + m
		}
		i += m
	}
	return -1
}

func matching(s string, i int, open, close byte) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch {
		case s[j] == '\\':
			j++
		case s[j] == open:
			depth++
		case s[j] == close:
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

func renderedLine(s string) string {
	if strings.HasPrefix(s, "|") {
		cells := strings.Split(strings.Trim(s, "| "), "|")
		for i := range cells {
			cells[i] = renderedLine(strings.TrimSpace(cells[i]))
		}
		return strings.Join(cells, " ")
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; {
		case ch == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case ch == ']' && i+1 < len(s) && s[i+1] == '(':
			if close := matching(s, i+1, '(', ')'); close > 0 {
				i = close
			}
		case ch == '<':
			if end := strings.IndexByte(s[i:], '>'); end > 0 {
				i += end
			}
		case strings.IndexByte("`*_~[]|", ch) >= 0:
		default:
			b.WriteByte(ch)
		}
	}
	return strings.TrimSpace(b.String())
}
