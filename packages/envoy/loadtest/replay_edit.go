package main

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// --- edits -----------------------------------------------------------------------------------------
//
// What POST /api/v1/artifacts/{id}/edits accepts at Dispatch 35efd326 (internal/dispatch/docs/edits.go
// applyOperation, findEditQuote; pmdoc/find.go FindQuote, TargetSpansBlocks), and what an edit
// planned here therefore holds to:
//
//   - A replace's or a delete's find is matched against the document's text as rendered: the text of
//     every text node, concatenated, a space between two that do not touch. Markdown syntax is not in
//     that text: a find holding a list marker, a heading marker, an escape (`\_`) or a table pipe
//     matches nothing (404 TARGET_NOT_FOUND) unless its markdown reading holds inline markup, and one
//     reaching across a line break between blocks spans blocks (400 TARGET_SPANS_BLOCKS).
//   - The find must match once (409 TARGET_AMBIGUOUS) and inside one textblock (400
//     TARGET_SPANS_BLOCKS).
//   - A replace's with is inline markdown: one forming two paragraphs, or opening with the matched
//     block's own marker, is refused (400 INVALID_OP). Text written over a marked span (code,
//     emphasis, a link) loses the mark, and a find covering a whole textblock with an empty with
//     deletes the block.
//   - What the document then holds is its canonical rendering.
//
// So every op planned here replaces a plain run of one line, a run Dispatch renders exactly as the
// markdown writes it, outside every inline mark and inside one textblock, as the parser's syntax
// tree places it (markdownSyntax.plain), by plain text that is never empty: Dispatch then holds the
// client's text with the find replaced, byte for byte (replay_edit_bundle_test.go checks it over a
// bundle).

// replayEditOp is one op of POST /api/v1/artifacts/{id}/edits: a replace of find by with, or an
// insert of markdown after the top-level block holding the quote after.
type replayEditOp struct {
	Op       string  `json:"op"`
	Find     string  `json:"find,omitempty"`
	With     *string `json:"with,omitempty"`
	After    string  `json:"after,omitempty"`
	Markdown string  `json:"markdown,omitempty"`
}

// planEdit is a version's edit of text: the logged diff's changes as ops when the diff is complete
// (not cut at production's 4,094 characters) and every change can be one (diffOps), else
// substitute replaces whose length change is delta, the logged size change (substituteEdit). It
// returns the ops, the text after them, whether they came from the diff, and false when no edit can
// be made. An error is the Markdown engine's, which read no syntax of a text.
func planEdit(text, diff string, delta int, rngSeed uint64, docID, itemID string) ([]replayEditOp, string, bool, bool, error) {
	if diff != "" && !diffCut(diff) {
		ops, next, ok, err := diffOps(text, diff)
		if err != nil {
			return nil, text, false, false, err
		}
		if ok {
			return ops, next, true, true, nil
		}
	}
	ops, next, ok, err := substituteEdit(text, delta, rngSeed, docID, itemID)
	if err != nil || !ok {
		return nil, text, false, false, err
	}
	return ops, next, false, true, nil
}

// diffCut says whether production cut the diff: it ends in the "… (truncated)" line or reaches the
// cap.
func diffCut(diff string) bool {
	if len(diff) >= replayDiffCap {
		return true
	}
	lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	return strings.HasPrefix(lines[len(lines)-1], "… (")
}

// diffRun is one run of a hunk's changed lines: the lines it removes and the lines it adds, at the
// old text's line at.
type diffRun struct {
	at             int
	removed, added []string
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+\d+(?:,\d+)? @@`)

// diffRuns reads a unified diff's runs of changed lines, each placed by its hunk's old line numbers
// in lines, the text it applies to; false when the diff is not one, or when a context or removed
// line is not the line lines holds there (the text is not the version the diff was taken from).
func diffRuns(lines []string, diff string) ([]diffRun, bool) {
	var runs []diffRun
	open := false // whether the last run takes the next changed line
	old := -1     // the old line the next context or removed line is; -1 before the first hunk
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

// diffOps turns a unified diff into ops: a run of changed lines removing as many lines as it adds is
// one replace for each line it changes, the k-th removed line becoming the k-th added one (lineOp),
// and a run adding lines alone is one insert (insertOp). A diff with any other change, or a change
// neither can make, is not one diffOps can make.
func diffOps(text, diff string) ([]replayEditOp, string, bool, error) {
	lines := strings.Split(text, "\n")
	runs, ok := diffRuns(lines, diff)
	if !ok {
		return nil, "", false, nil
	}
	var ops []replayEditOp
	shift := 0 // the lines the runs before added, less those they removed
	for _, run := range runs {
		at := run.at + shift
		switch {
		case len(run.removed) == len(run.added):
			for k, a := range run.added {
				if run.removed[k] == a {
					continue
				}
				d, err := scanMarkdown(strings.Join(lines, "\n"))
				if err != nil {
					return nil, "", false, err
				}
				find, with, ok, err := lineOp(d, at+k, a)
				if err != nil || !ok {
					return nil, "", false, err
				}
				lines[at+k] = a
				ops = append(ops, replayEditOp{Op: "replace", Find: find, With: &with})
			}
		case len(run.removed) == 0:
			d, err := scanMarkdown(strings.Join(lines, "\n"))
			if err != nil {
				return nil, "", false, err
			}
			op, ok, err := insertOp(d, at, run.added)
			if err != nil || !ok {
				return nil, "", false, err
			}
			lines = slices.Insert(lines, at, run.added...)
			ops = append(ops, op)
		default:
			return nil, "", false, nil
		}
		shift += len(run.added) - len(run.removed)
	}
	return ops, strings.Join(lines, "\n"), true, nil
}

// lineOp is the replace turning line li of d into a: the run of the line from the first to the
// last byte where it and a differ, widened to whole words, then a word at a time while its find is
// not unique, its with empty or its find blank. Both runs must be plain: the line's in d, and a's
// in the text with a in the line's place, so a is read where it lands. A with opening the block's
// text must open with a letter or a digit that Dispatch writes as it is (opensText).
func lineOp(d *mdDoc, li int, a string) (find, with string, ok bool, err error) {
	l := d.lines[li]
	r := l.text
	lPlain := d.plain(li)
	landed, err := scanMarkdown(d.text[:l.start] + a + d.text[l.start+len(r):])
	if err != nil {
		return "", "", false, err
	}
	aContent, aPlain := landed.contentStart(li), landed.plain(li)
	if lPlain == nil || aPlain == nil {
		return "", "", false, nil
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
			return "", "", false, nil
		}
		find, with = r[s:e], a[s:e+shift]
		opens := s > aContent
		if !opens && with != "" {
			if opens, err = opensText(with); err != nil {
				return "", "", false, err
			}
		}
		if strings.TrimSpace(find) != "" && with != "" && opens && d.unique(find, l.start+s) {
			return find, with, true, nil
		}
		// Widen right by a word, else left; a run that can widen neither way is not unique.
		if ne := wordEnd(r, skipSpaces(r, e)); ne > e && allPlain(lPlain, s, ne) && allPlain(aPlain, s, ne+shift) {
			e = ne
		} else if ns := wordStart(r, skipSpacesBack(r, s)); ns < s && allPlain(lPlain, ns, e) && allPlain(aPlain, ns, e+shift) {
			s = ns
		} else {
			return "", "", false, nil
		}
	}
}

// insertOp is the insert of a run adding lines before d's line at: the lines less the blank line at
// one end that parts them from a top-level paragraph or heading of one line between blank lines,
// inserted after it and anchored on a plain run of it that is unique (anchorRun). Dispatch writes
// an insert after the top-level block holding its anchor, a blank line apart, so the text it then
// holds is the text the diff gives. The lines hold no directive (an ask block is the asks route's),
// and a list they end with must not meet a top-level list after them, which it would join. The
// lines are read as the parser reads them on their own, the document as it reads the document.
func insertOp(d *mdDoc, at int, added []string) (replayEditOp, bool, error) {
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
		return replayEditOp{}, false, nil
	}
	if frag[0] == "" || frag[len(frag)-1] == "" || !d.textLine(j) || (j > 0 && !blank(j-1)) || !blank(j+1) {
		return replayEditOp{}, false, nil
	}
	fragment, err := readMarkdownSyntax(strings.Join(frag, "\n"))
	if err != nil {
		return replayEditOp{}, false, err
	}
	if fragment.holdsDirective() || (fragment.endsWithList() && j+2 < len(lines) && d.listAt(j+2)) {
		return replayEditOp{}, false, nil
	}
	quote, ok := d.anchorRun(j)
	if !ok {
		return replayEditOp{}, false, nil
	}
	return replayEditOp{Op: "insert", After: quote, Markdown: strings.Join(frag, "\n")}, true, nil
}

// anchorRun is the longest plain run of line li, its edge spaces trimmed, that is unique.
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

// opensText says whether with can open a block's text: it starts with a letter or a digit, and
// Dispatch's writer writes its first word as it is in a paragraph, where a number and a period or
// parenthesis that would open a list item is written escaped.
func opensText(with string) (bool, error) {
	r, _ := utf8.DecodeRuneInString(with)
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		return false, nil
	}
	written, err := writtenParagraph(with)
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(written, with[:wordEnd(with, 0)]), nil
}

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

// substituteEdit replaces unique sentences of text (fallbackCandidates, fallbackOrder's first, then
// the rest in text order), each one whose occurrence is a plain run, by synthetic words: one
// sentence by words of its length plus delta, or, for a shrink past what a sentence can give while
// keeping a byte, as many sentences as the shrink takes. A shrink larger than all of them shrinks
// what they hold.
func substituteEdit(text string, delta int, rngSeed uint64, docID, itemID string) ([]replayEditOp, string, bool, error) {
	cands, err := fallbackCandidates(text)
	if err != nil {
		return nil, text, false, err
	}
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
	// The sentences are distinct and the synthetic words hold no syntax, so a sentence's plain run
	// in text stays one in the text the ops before it left; it must still occur there once.
	d, err := scanMarkdown(text)
	if err != nil {
		return nil, text, false, err
	}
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
	return ops, cur, len(ops) > 0, nil
}

// --- the markdown as Dispatch's find reads it -----------------------------------------------------

// mdLine is one line of a document: its offset in the text and the line.
type mdLine struct {
	start int
	text  string
}

// mdDoc is a document's lines with its syntax as the parser reads it (markdownSyntax): which of
// its bytes are plain and its rendered text, which a find is matched against.
type mdDoc struct {
	text     string
	lines    []mdLine
	rendered string
	syntax   *markdownSyntax
}

// scanMarkdown is text's lines and syntax. An error is the Markdown engine's.
func scanMarkdown(text string) (*mdDoc, error) {
	syntax, err := markdownSyntaxOf(text)
	if err != nil {
		return nil, err
	}
	d := &mdDoc{text: text, rendered: syntax.rendered, syntax: syntax}
	start := 0
	for line := range strings.SplitSeq(text, "\n") {
		d.lines = append(d.lines, mdLine{start: start, text: line})
		start += len(line) + 1
	}
	return d, nil
}

// plain is line i's plain bytes (markdownSyntax.plain), nil when it has none.
func (d *mdDoc) plain(i int) []bool {
	l := d.lines[i]
	mask := d.syntax.plain[l.start : l.start+len(l.text)]
	if !slices.Contains(mask, true) {
		return nil
	}
	return mask
}

// contentStart is the offset in line i of its block text: its first byte of a textblock's inline
// content (markdownSyntax.content), past its indentation and its containers' and its block's
// markers, and the line's length where it holds none.
func (d *mdDoc) contentStart(i int) int {
	l := d.lines[i]
	if at := slices.Index(d.syntax.content[l.start:l.start+len(l.text)], true); at >= 0 {
		return at
	}
	return len(l.text)
}

// textLine says whether line i is the whole of a top-level paragraph or heading.
func (d *mdDoc) textLine(i int) bool {
	l := d.lines[i]
	block, ok := d.syntax.topLevelBlockAt(l.start)
	return ok && (block.Type == "paragraph" || block.Type == "heading") &&
		block.To <= l.start+len(l.text) && strings.TrimSpace(d.text[block.To:l.start+len(l.text)]) == ""
}

// listAt says whether a top-level list starts on line i.
func (d *mdDoc) listAt(i int) bool {
	l := d.lines[i]
	for index := range d.syntax.root.Children {
		child := &d.syntax.root.Children[index]
		if child.Type == "list" && child.From >= l.start && child.From <= l.start+len(l.text) {
			return true
		}
	}
	return false
}

// unique says whether find occurs once in the text, at at, and once in the rendered text.
func (d *mdDoc) unique(find string, at int) bool {
	return strings.Count(d.text, find) == 1 && strings.Index(d.text, find) == at && strings.Count(d.rendered, find) == 1
}

// plainRun says whether the text's bytes [from, to) are a plain run of one line.
func (d *mdDoc) plainRun(from, to int) bool {
	i := sort.Search(len(d.lines), func(i int) bool { return d.lines[i].start > from }) - 1
	if i < 0 || to > d.lines[i].start+len(d.lines[i].text) {
		return false
	}
	return allPlain(d.plain(i), from-d.lines[i].start, to-d.lines[i].start)
}
