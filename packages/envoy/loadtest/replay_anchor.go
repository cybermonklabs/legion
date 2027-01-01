package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	dispatchtext "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	ruleLoggedQuote  = "logged_quote"
	ruleInBlock      = "in_logged_block"
	ruleNearest      = "nearest_surviving_block"
	ruleNoBlockMap   = "no_block_map"
	ruleUnanchorable = "unanchorable"
)

type anchorChoice struct {
	Branch     string
	BlockID    string
	Start, End int
	Candidates []string
	Occurrence *int
	QuoteAt    int
}

func (bm *replayBlockMap) find(id string) (int, string, bool) {
	if bm == nil || id == "" {
		return -1, "", false
	}
	for i, b := range bm.Blocks {
		if b.ID == id {
			return i, b.Text, true
		}
		for _, in := range b.Inner {
			if in.ID == id {
				if in.Text == "" {
					return i, b.Text, true
				}
				return i, in.Text, true
			}
		}
	}
	return -1, "", false
}

func spanCandidates(text string, start, end int) []string {
	var out []string
	for _, c := range fallbackCandidates(text[start:end]) {
		if strings.Count(text, c) == 1 {
			out = append(out, c)
		}
	}
	return out
}

func locate(text, block string) (int, int, bool) {
	if strings.TrimSpace(block) == "" || strings.Count(text, block) != 1 {
		return 0, 0, false
	}
	i := strings.Index(text, block)
	return i, i + len(block), true
}

func chooseAnchor(text string, bm *replayBlockMap, blockID, quote string, orphaned, skipLogged bool, rngSeed uint64, docID, itemID string) anchorChoice {
	pick := func(branch, id string, start, end int, cands []string) anchorChoice {
		return anchorChoice{Branch: branch, BlockID: id, Start: start, End: end, Candidates: fallbackOrder(rngSeed, docID, itemID, cands)}
	}
	useLogged := !skipLogged && !orphaned && quote != ""
	if bm == nil || len(bm.Blocks) == 0 {
		if useLogged && strings.Count(text, quote) == 1 {
			return anchorChoice{Branch: ruleNoBlockMap, Start: 0, End: len(text), Candidates: []string{quote}}
		}
		if c := fallbackCandidates(text); len(c) > 0 {
			return pick(ruleNoBlockMap, "", 0, len(text), c)
		}
		return anchorChoice{Branch: ruleUnanchorable}
	}
	top, btext, found := bm.find(blockID)
	start, end, located := 0, 0, false
	if found {
		start, end, located = locate(text, btext)
	}
	if useLogged && strings.Count(text, quote) == 1 {
		q := strings.Index(text, quote)
		if located && q >= start && q+len(quote) <= end {
			return anchorChoice{Branch: ruleLoggedQuote, BlockID: blockID, Start: start, End: end, Candidates: []string{quote}}
		}
		return anchorChoice{Branch: ruleLoggedQuote, Start: q, End: q + len(quote), Candidates: []string{quote}}
	}
	if located && useLogged {
		k, at, inside := 0, -1, 0
		for i, off := 0, 0; ; i++ {
			j := strings.Index(text[off:], quote)
			if j < 0 {
				break
			}
			if p := off + j; p >= start && p+len(quote) <= end {
				k, at = i, p
				inside++
			}
			off += j + 1
		}
		if inside == 1 {
			return anchorChoice{Branch: ruleInBlock, BlockID: blockID, Start: start, End: end, Candidates: []string{quote}, Occurrence: &k, QuoteAt: at}
		}
	}
	if located {
		if c := spanCandidates(text, start, end); len(c) > 0 {
			return pick(ruleInBlock, blockID, start, end, c)
		}
	}
	ref := top
	if !found {
		ref = refByQuote(text, bm, quote)
	}
	for d := 0; d < len(bm.Blocks); d++ {
		for _, i := range []int{ref - d, ref + d} {
			if i < 0 || i >= len(bm.Blocks) || (found && i == top && located) {
				continue
			}
			if s, e, ok := locate(text, bm.Blocks[i].Text); ok {
				if c := spanCandidates(text, s, e); len(c) > 0 {
					return pick(ruleNearest, bm.Blocks[i].ID, s, e, c)
				}
			}
			if d == 0 {
				break
			}
		}
	}
	return anchorChoice{Branch: ruleUnanchorable}
}

func refByQuote(text string, bm *replayBlockMap, quote string) int {
	if quote != "" {
		for i, b := range bm.Blocks {
			if strings.Contains(b.Text, quote) {
				return i
			}
		}
	}
	rel := 0.5
	if i := strings.Index(text, quote); quote != "" && i >= 0 {
		rel = float64(i) / float64(len(text))
	}
	return min(len(bm.Blocks)-1, int(rel*float64(len(bm.Blocks))))
}

func substituteAnchor(text string, bm *replayBlockMap, blockID, quote string, rngSeed uint64, docID, itemID string) (string, string, error) {
	c := chooseAnchor(text, bm, blockID, quote, false, false, rngSeed, docID, itemID)
	rendered := scanMarkdown(text).rendered
	once := func(q string) bool { return strings.Count(rendered, q) == 1 }
	for _, q := range c.Candidates {
		if once(q) {
			return q, c.Branch, nil
		}
	}
	if all := fallbackOrder(rngSeed, docID, itemID, slices.DeleteFunc(fallbackCandidates(text), func(q string) bool { return !once(q) })); len(all) > 0 {
		return all[0], ruleNoBlockMap, nil
	}
	return "", c.Branch, fmt.Errorf("anchor %s on document %s has no usable quote", itemID, docID)
}

type historyPlan struct {
	Final            int
	Sizes            []int
	Restore          int
	RunStart, RunEnd int
	AskAt            map[int][]askStep
	Flipped, Missing int
	Unreachable      int
}

type askStep struct {
	Ask     int
	Resolve bool
}

const padMin = 8

const maxJSONBody = 1 << 20

const restoreEnvelope = 1024

func (p historyPlan) padLen(n, prevPad int) int { return prevPad + p.Sizes[n-1] - p.Sizes[n-2] }

func padOverhead(baseLen int) int {
	if baseLen == 0 {
		return 1
	}
	return 2
}

var atxHeading = regexp.MustCompile(`^#{1,6} `)

func sectionStarts(text string) []int {
	starts := []int{0}
	code, _ := dispatchtext.CodeBlockLines(text)
	directive, pos, prevBlank := 0, 0, true
	for i, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		switch {
		case code[i]:
		case strings.HasPrefix(s, ":::"):
			if s == ":::" {
				directive = max(0, directive-1)
			} else {
				directive++
			}
		case directive == 0 && pos > 0 && prevBlank && atxHeading.MatchString(line):
			starts = append(starts, pos)
		}
		prevBlank = s == ""
		pos += len(line) + 1
	}
	return starts
}

func chooseRun(text string, need, maxJSON int) (int, int) {
	if need <= 0 {
		return 0, 0
	}
	starts := append(sectionStarts(text), len(text))
	enc := jsonPrefix(text)
	bestS, bestE, longS, longE := 0, 0, 0, 0
	for i := 0; i < len(starts)-1; i++ {
		for j := i + 1; j < len(starts); j++ {
			if pmdoc.HoldsWaitingOpener(text[starts[i]:starts[j]]) || enc[starts[j]]-enc[starts[i]] > maxJSON {
				break
			}
			n := starts[j] - starts[i]
			if n >= need && (bestE == 0 || n < bestE-bestS) {
				bestS, bestE = starts[i], starts[j]
			}
			if n > longE-longS {
				longS, longE = starts[i], starts[j]
			}
		}
	}
	if bestE > 0 {
		return bestS, bestE
	}
	return longS, longE
}

func jsonCost(s string, i int) (cost, size int) {
	if b := s[i]; b < utf8.RuneSelf {
		switch {
		case b == '\\' || b == '"' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
			return 2, 1
		case b < 0x20 || b == '<' || b == '>' || b == '&':
			return 6, 1
		}
		return 1, 1
	}
	c, size := utf8.DecodeRuneInString(s[i:])
	switch {
	case c == utf8.RuneError && size == 1:
		return 3, 1
	case c == '\u2028' || c == '\u2029':
		return 6, size
	}
	return size, size
}

func jsonPrefix(text string) []int {
	enc := make([]int, len(text)+1)
	for i := 0; i < len(text); {
		cost, size := jsonCost(text, i)
		for k := i + 1; k <= i+size; k++ {
			enc[k] = enc[i]
		}
		enc[i+size] += cost
		i += size
	}
	return enc
}

func baseText(text string, runStart, runEnd int) string {
	if runEnd <= runStart {
		return text
	}
	base := text[:runStart] + text[runEnd:]
	if runEnd == len(text) {
		base = strings.TrimRight(base, "\n")
		if base != "" {
			base += "\n"
		}
	}
	return base
}

func planHistory(text string, sizes []int, final int, steps []askStep, versions []int) (historyPlan, error) {
	p := historyPlan{Final: final, AskAt: map[int][]askStep{}}
	real := make([]int, final)
	for n := range final {
		switch {
		case n < len(sizes) && sizes[n] >= 0:
			real[n] = sizes[n]
		case n > 0:
			real[n] = real[n-1]
			fallthrough
		default:
			p.Missing++
		}
	}
	free := final
	for i, st := range steps {
		v := versions[i]
		if v < 2 || v > final {
			for free > 1 && len(p.AskAt[free]) > 0 {
				free--
			}
			v = free
		}
		p.AskAt[v] = append(p.AskAt[v], st)
	}
	p.Restore = final
	for p.Restore > 1 && len(p.AskAt[p.Restore]) > 0 {
		p.Restore--
	}
	for v := range p.AskAt {
		if v <= 1 {
			return p, fmt.Errorf("an answer or resolve cannot land at version %d", v)
		}
	}
	local := func(n int) int { return real[n-1] - real[final-1] + len(text) }
	p.Sizes = make([]int, final)
	for n := p.Restore; n <= final; n++ {
		p.Sizes[n-1] = local(n)
	}
	if p.Restore == 1 {
		if len(p.AskAt) > 0 {
			return p, fmt.Errorf("every version is an answer or resolve: no version is left to create the document")
		}
		return p, nil
	}
	smallest := len(text)
	for n := 1; n < p.Restore; n++ {
		smallest = min(smallest, local(n))
	}
	p.RunStart, p.RunEnd = chooseRun(text, len(text)+padOverhead(len(text))+padMin-smallest, maxJSONBody-restoreEnvelope)
	base := baseText(text, p.RunStart, p.RunEnd)
	floor := len(base) + padOverhead(len(base)) + padMin
	for n := p.Restore - 1; n >= 1; n-- {
		d := real[n] - real[n-1]
		size := p.Sizes[n] - d
		if len(p.AskAt[n+1]) == 0 && size < floor && d != 0 {
			size = p.Sizes[n] + d
			p.Flipped++
		}
		if size < floor {
			size = floor
			p.Unreachable++
		}
		p.Sizes[n-1] = size
	}
	return p, nil
}

func stripAnswers(text string, ids map[string]bool) string {
	if len(ids) == 0 {
		return text
	}
	return rewriteAskDirectives(text, func(_, id string, attrs *pmdoc.BlockValues) bool {
		if !ids[id] {
			return false
		}
		view := pmdoc.AskOfValues(attrs)
		changed := view.ClearState()
		changed = view.ClearAnsweredBy() || changed
		changed = view.ClearAnsweredAt() || changed
		changed = view.ClearSelected() || changed
		return view.ClearAnswer() || changed
	})
}

func servedText(markdown string) string {
	return rewriteAskDirectives(markdown, func(kind, _ string, attrs *pmdoc.BlockValues) bool {
		changed := false
		for _, name := range pmdoc.ServerAttributes(kind) {
			if _, present := (*attrs)[name]; present {
				delete(*attrs, name)
				changed = true
			}
		}
		return changed
	})
}

func rewriteAskDirectives(text string, rewrite func(kind, id string, attrs *pmdoc.BlockValues) bool) string {
	blocks := map[string]bool{}
	for _, id := range askBlockIDs(text) {
		blocks[id] = true
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !strings.Contains(line, ":::") {
			continue
		}
		opener := withoutBlockMarkers(strings.TrimLeft(line, " \t"))
		start := len(line) - len(opener)
		opener = strings.TrimRight(opener, " \t\r")
		kind, attrs, ok := pmdoc.ParseTypedDirectiveOpen(opener)
		if !ok || !pmdoc.TypeWaitsOnPerson(kind) {
			continue
		}
		id, _ := attrs[pmdoc.BlockIDAttr].(string)
		if !blocks[id] {
			continue
		}
		if rewrite(kind, id, &attrs) {
			brace := strings.IndexByte(opener, '{')
			lines[i] = line[:start+brace+1] + renderTypedDirectiveAttributes(kind, attrs) + "}" + line[start+len(opener):]
		}
	}
	return strings.Join(lines, "\n")
}

func renderTypedDirectiveAttributes(blockType string, attrs pmdoc.BlockValues) string {
	parts := make([]string, 0, len(attrs))
	if id, _ := attrs[pmdoc.BlockIDAttr].(string); id != "" {
		parts = append(parts, pmdoc.TypedBlockIDAttribute(id))
	}
	attributes, _ := pmdoc.BlockTypeAttributes(blockType)
	for _, attribute := range attributes {
		if value, ok := attrs[attribute.Name].(string); ok {
			parts = append(parts, pmdoc.TypedBlockAttribute(attribute.Name, value))
		}
	}
	if len(parts) != len(attrs) {
		for _, name := range slices.Sorted(maps.Keys(attrs)) {
			if name != pmdoc.BlockIDAttr && !attributes.Has(name) {
				if value, ok := attrs[name].(string); ok {
					parts = append(parts, pmdoc.TypedBlockAttribute(name, value))
				}
			}
		}
	}
	return strings.Join(parts, " ")
}

func padText(n int, salt int) string {
	var b strings.Builder
	b.WriteString(padToken)
	for i := 0; b.Len() < n; i++ {
		b.WriteByte(' ')
		b.WriteString(words[(salt*7+i*13)%len(words)])
	}
	s := b.String()[:n]
	if strings.HasSuffix(s, " ") {
		s = s[:n-1] + "x"
	}
	return s
}

const padWordLen = len(padToken) + 4

const padStride = padWordLen + 1

func padWord(i int) string {
	b := []byte(padToken + "aaaa")
	for k := len(b) - 1; k >= len(padToken); k-- {
		b[k] = 'a' + byte(i%26)
		i /= 26
	}
	return string(b)
}

func padAt(n int) string {
	var b strings.Builder
	b.Grow(n + padStride)
	for i := 0; b.Len() < n; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(padWord(i))
	}
	s := b.String()[:n]
	if strings.HasSuffix(s, " ") {
		s = s[:n-1] + "x"
	}
	return s
}

func padSwap(pad string) string {
	if len(pad) < padWordLen {
		last := byte('y')
		if pad[len(pad)-1] == 'y' {
			last = 'z'
		}
		return pad[:len(pad)-1] + string(last)
	}
	j := (len(pad) - padWordLen) / padStride
	at := j * padStride
	word := padWord(j)
	if pad[at:at+padWordLen] == word {
		word = fmt.Sprintf("%s%04d", padToken, j%10000)
	}
	return pad[:at] + word + pad[at+padWordLen:]
}

func padEdit(cur, next string) (find, with string) {
	k := 0
	for k < len(cur) && k < len(next) && cur[k] == next[k] {
		k++
	}
	at := 0
	if len(cur) >= padWordLen {
		at = min(k, len(cur)-padWordLen) / padStride * padStride
	}
	return cur[at:], next[at:]
}

func padNext(cur string, n int) string {
	if next := padAt(n); next != cur {
		return next
	}
	return padSwap(cur)
}
