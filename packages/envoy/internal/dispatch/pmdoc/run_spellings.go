package pmdoc

import (
	"cmp"
	"crypto/sha256"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/util"
)

func (r *renderer) inlineWithEscapes(nodes []*Node, prefix string, context inlineContext) {
	from := r.b.Len()
	fused := r.writeInlineRun(nodes, prefix, context, runSpelling{})
	needs := runNeedsOf(nodes, context, fused, r.misflanked(from))
	if r.err != nil || needs == (runNeeds{}) {
		return
	}
	labels, signature := referencedLabels(nodes), inlineSignature(nodes)
	firstReads := readsBackUnder(r.b.Bytes()[from:], prefix, labels, signature)
	if firstReads == readBackReaderCount {
		return
	}
	written := string(r.b.Bytes()[from:])
	var segments *runSegments
	if firstReads <= readBackByEditorAlone {
		segments = newRunSegments(nodes, prefix)
	}
	held := firstReads
	var editorAlone *runSpelling
	readsByBytes := map[[sha256.Size]byte]int{sha256.Sum256(r.b.Bytes()[from:]): firstReads}
	keepsDeeper := func(spellings []runSpelling) bool {
		reads := make([]int, len(spellings))
		for index, spelling := range spellings {
			r.b.Truncate(from)
			r.segments = segments
			discarded := r.writeInlineRun(nodes, prefix, context, spelling) && spelling.discardsFused()
			r.segments = nil
			bound := readBackReaderCount
			if segments != nil && r.err == nil {
				bound = segments.read(r.b.Bytes()[from:], spelling, readsByBytes)
			}
			if discarded {
				reads[index] = -1
				continue
			}
			digest := sha256.Sum256(r.b.Bytes()[from:])
			count, read := readsByBytes[digest]
			if !read {
				count = bound
				if bound > held && !segments.readWhole() {
					count = readsBackUnder(r.b.Bytes()[from:], prefix, labels, signature)
				}
				if count == readBackReaderCount {
					return true
				}
				if count == 0 || bound > held || segments.readWhole() {
					readsByBytes[digest] = count
				}
			}
			reads[index] = count
			if held == 0 && count == readBackByEditorAlone {
				held, editorAlone = count, &spellings[index]
			}
		}
		for under := readBackReaderCount - 1; under > max(held, readBackByEditorAlone); under-- {
			for index, spelling := range spellings {
				if reads[index] >= under {
					r.b.Truncate(from)
					r.writeInlineRun(nodes, prefix, context, spelling)
					return true
				}
			}
		}
		return false
	}
	spellings := runSpellings(needs)
	if keepsDeeper(spellings) {
		return
	}
	var final []runSpelling
	if firstReads <= readBackByEditorAlone {
		if keepsDeeper(lastResorts(needs, spellings)) {
			return
		}
		if final = finalResorts(needs, nestsMarks(nodes)); keepsDeeper(final) {
			return
		}
	}
	if segments != nil && r.spellBySegment(segments, from, context, labels, signature, readsByBytes) > firstReads {
		return
	}
	if endsBehindBackslash(nodes) && keepsDeeper(pairedResorts(final)) {
		return
	}
	r.b.Truncate(from)
	if editorAlone != nil {
		r.writeInlineRun(nodes, prefix, context, *editorAlone)
		return
	}
	if firstReads == 0 && (needs.colons || needs.dots) && (needs.held == delimitersTildes || escapesNearAddress(written)) {
		r.writeBesideAddresses(nodes, prefix, context)
		return
	}
	r.b.WriteString(written)
}

type runNeeds struct {
	held, lastHeld                                      delimiterEscapes
	bareURL, colons, dots, ats, fused, flanking, emails bool
	fusedRun, misflanked, splitCode                     bool
}

func runNeedsOf(nodes []*Node, context inlineContext, fused, misflanked bool) runNeeds {
	colons, dots, ats := writesAddressSyntax(nodes)
	held, lastHeld := delimitersInText(nodes)
	return runNeeds{
		held:       held,
		lastHeld:   lastHeld,
		bareURL:    writesBareURL(nodes, context.tableCell),
		colons:     colons,
		dots:       dots,
		ats:        ats,
		fused:      fused && nestsMarks(nodes),
		flanking:   delimiterBesidePunctuation(nodes) && letterBesideDelimiter(nodes),
		emails:     writesBareEmail(nodes),
		fusedRun:   fused,
		misflanked: misflanked,
		splitCode:  splitsCodeFence(nodes),
	}
}

func splitsCodeFence(nodes []*Node) bool {
	for index := range len(nodes) - 1 {
		if !isCodeText(nodes[index]) || !isCodeText(nodes[index+1]) {
			continue
		}
		fence, padded := inlineCodeFence(inlineCodeText(nodes, index))
		ownFence, ownPadded := inlineCodeFence(nodes[index].Text)
		if fence != ownFence || padded != ownPadded {
			return true
		}
	}
	return false
}

const (
	readBackByEditorAlone = iota + 1
	readBackByEditor
	readBackByStored
	readBackReaderCount
)

type runSpelling struct {
	escapes                               delimiterEscapes
	angleURLs, schemeColons, wwwDots, ats bool
	bareURLColons                         bool
	order                                 markOrder
	flanking                              bool
	bareEmails                            bool
	pairBackslash, tildeBackslash         bool
	flankingFused, flankingAll, codeAlone bool
}

func (s runSpelling) discardsFused() bool {
	return s.order != marksAsWritten && !s.flankingFused
}

type markOrder int

const (
	marksAsWritten markOrder = iota
	marksKeptOpen
	marksByReach
	marksReopened
)

func runSpellings(needs runNeeds) []runSpelling {
	escapes := escapesFrom(needs.held)
	var spellings []runSpelling
	for _, bareEmails := range []bool{false, true} {
		if bareEmails && !needs.emails {
			break
		}
		ats := needs.ats || bareEmails
		lead := runSpelling{bareEmails: bareEmails}
		if bareEmails {
			spellings = append(spellings, lead)
		}
		respelled := len(spellings)
		for _, order := range []markOrder{marksAsWritten, marksKeptOpen} {
			if order != marksAsWritten && !needs.fused {
				break
			}
			for _, dotted := range []bool{false, true} {
				if dotted && !needs.dots {
					break
				}
				for _, url := range []runSpelling{{}, {angleURLs: true}, {schemeColons: true}, {ats: true},
					{schemeColons: true, ats: true}, {angleURLs: true, schemeColons: true}, {angleURLs: true, ats: true},
					{angleURLs: true, schemeColons: true, ats: true}} {
					if url.angleURLs && !needs.bareURL || url.schemeColons && !needs.colons || url.ats && !ats {
						continue
					}
					url.wwwDots, url.order, url.bareEmails = dotted, order, bareEmails
					for _, delimiters := range escapes {
						spelling := url
						spelling.escapes = delimiters
						if spelling != lead {
							spellings = append(spellings, spelling)
						}
					}
				}
			}
		}
		if needs.flanking {
			flanked := len(spellings)
			spellings = append(spellings, runSpelling{flanking: true, bareEmails: bareEmails})
			for index := respelled; index < flanked; index++ {
				spelling := spellings[index]
				spelling.flanking = true
				spellings = append(spellings, spelling)
			}
		}
	}
	return spellings
}

func escapesFrom(held delimiterEscapes) []delimiterEscapes {
	escapes := []delimiterEscapes{delimitersAsRuled}
	if held != delimitersAsRuled {
		for next := held; next <= delimitersAll; next++ {
			escapes = append(escapes, next)
		}
	}
	return escapes
}

func lastResorts(needs runNeeds, spellings []runSpelling) []runSpelling {
	escapes := escapesFrom(needs.lastHeld)
	var resorts []runSpelling
	for _, spelling := range spellings {
		if spelling.flanking {
			spelling.pairBackslash = true
			resorts = append(resorts, spelling)
		}
	}
	if needs.held == delimitersAsRuled && needs.lastHeld != delimitersAsRuled {
		for _, delimiters := range escapes[1:] {
			resorts = append(resorts, runSpelling{escapes: delimiters})
		}
	}
	for _, delimiters := range escapes {
		if delimiters >= delimitersTildes {
			resorts = append(resorts, runSpelling{escapes: delimiters, tildeBackslash: true})
		}
	}
	for _, order := range []markOrder{marksByReach, marksReopened} {
		for _, delimiters := range escapes {
			resorts = append(resorts, runSpelling{escapes: delimiters, order: order})
		}
	}
	if needs.bareURL {
		for _, delimiters := range escapes {
			resorts = append(resorts, runSpelling{escapes: delimiters, bareURLColons: true})
		}
	}
	return resorts
}

func finalResorts(needs runNeeds, nested bool) []runSpelling {
	var resorts []runSpelling
	add := func(spelling runSpelling) {
		spelling.codeAlone = needs.splitCode
		resorts = append(resorts, spelling)
	}
	escapes := escapesFrom(needs.lastHeld)
	if needs.splitCode {
		for _, delimiters := range escapes {
			add(runSpelling{escapes: delimiters})
		}
	}
	if !needs.fusedRun && !needs.flanking && !needs.misflanked {
		return resorts
	}
	orders := []markOrder{marksAsWritten}
	if nested {
		orders = append(orders, marksKeptOpen, marksByReach, marksReopened)
	}
	if needs.fusedRun {
		flanking := []bool{false}
		if needs.flanking {
			flanking = append(flanking, true)
		}
		for _, order := range orders {
			for _, delimiters := range escapes {
				for _, flanked := range flanking {
					add(runSpelling{escapes: delimiters, order: order, flanking: flanked, flankingFused: true})
				}
			}
		}
	}
	for _, order := range orders {
		for _, delimiters := range escapes {
			add(runSpelling{escapes: delimiters, order: order, flankingFused: true, flankingAll: true})
		}
	}
	return resorts
}

func endsBehindBackslash(nodes []*Node) bool {
	return slices.ContainsFunc(nodes, func(node *Node) bool {
		_, width := utf8.DecodeLastRuneInString(node.Text)
		return node.Type == "text" && strings.HasSuffix(node.Text[:len(node.Text)-width], `\`)
	})
}

func pairedResorts(resorts []runSpelling) []runSpelling {
	var paired []runSpelling
	for _, spelling := range resorts {
		if spelling.flankingAll {
			spelling.pairBackslash = true
			paired = append(paired, spelling)
		}
	}
	return paired
}

func orderMarks(active, next []Mark, ahead *marksAhead, index int, spelled spelledAs, order markOrder) ([]Mark, []Mark) {
	var following []Mark
	if index+1 < len(ahead.nodes) {
		following = spelledMarks(ahead.nodes[index+1], ahead.escapePipes, spelled)
	}
	switch order {
	case marksKeptOpen:
		next = keepingOpen(active, next, following)
		if index+1 < len(ahead.nodes) {
			var after []Mark
			if index+2 < len(ahead.nodes) {
				after = spelledMarks(ahead.nodes[index+2], ahead.escapePipes, spelled)
			}
			following = keepingOpen(next, following, after)
		}
	case marksByReach:
		next = byReach(active, next, ahead, index, spelled)
		if index+1 < len(ahead.nodes) {
			following = byReach(next, following, ahead, index+1, spelled)
		}
	case marksReopened:
		next = reopening(active, next)
		following = reopening(next, following)
	}
	return next, following
}

func keepingOpen(active, marks, following []Mark) []Mark {
	keyedActive, keyed := keyedMarks(active), keyedMarks(marks)
	kept := sharedOpenMarks(keyedActive, keyed)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	open, next := lookupOf(keyedActive[:kept]), lookupOf(keyedMarks(following))
	for _, carried := range []bool{true, false} {
		for i := range keyed {
			if !open.has(&keyed[i]) && next.has(&keyed[i]) == carried {
				ordered = append(ordered, keyed[i].Mark)
			}
		}
	}
	return codeInnermost(ordered)
}

func sharedOpenMarks(active, marks []keyedMark) int {
	if len(active) == 0 {
		return 0
	}
	carried := lookupOf(marks)
	kept := 0
	for kept < len(active) && carried.has(&active[kept]) {
		kept++
	}
	return kept
}

func byReach(active, marks []Mark, ahead *marksAhead, index int, spelled spelledAs) []Mark {
	keyedActive, keyed := keyedMarks(active), keyedMarks(marks)
	kept := sharedOpenMarks(keyedActive, keyed)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	type reach struct {
		position int
		texts    int
	}
	open := lookupOf(keyedActive[:kept])
	rest := make([]reach, 0, len(marks))
	for i := range keyed {
		if !open.has(&keyed[i]) {
			rest = append(rest, reach{position: i, texts: 1 + ahead.reach(index+1, &keyed[i], spelled)})
		}
	}
	slices.SortFunc(rest, func(a, b reach) int {
		if byTexts := cmp.Compare(b.texts, a.texts); byTexts != 0 {
			return byTexts
		}
		return cmp.Compare(a.position, b.position)
	})
	for _, carried := range rest {
		ordered = append(ordered, marks[carried.position])
	}
	return codeInnermost(ordered)
}

// spelledAs is how spelledMarks spells a text's marks: whether a www link is written bare, and
// whether an email link is.
type spelledAs struct{ wwwBare, bareEmails bool }

// marksAhead is a run's texts as byReach reads them after a text: for each text and each mark it
// is written under, how many texts in a row from it are written under that mark. It is counted
// from the last text back once for each way the texts' marks are spelled, so that ordering a run
// reads each text's marks at most four times, not once for each earlier text whose marks reach it.
type marksAhead struct {
	nodes       []*Node
	escapePipes bool
	counted     map[spelledAs]*textsAhead
}

// textsAhead is, for each text, its marks and how many texts in a row from it are written under
// each of them, by identity key. Where some mark's key is not exact, keys cannot count its reach,
// and reach scans the texts' marks with sameMark instead.
type textsAhead struct {
	marks [][]Mark
	runs  []map[string]int
	exact bool
}

// reach is how many texts in a row from ahead.nodes[from] are written under mark as spelled.
func (a *marksAhead) reach(from int, mark *keyedMark, spelled spelledAs) int {
	if from >= len(a.nodes) {
		return 0
	}
	texts := a.count(spelled)
	if id := mark.identity(); texts.exact && id.exact {
		return texts.runs[from][id.key]
	}
	reached := 0
	for from+reached < len(a.nodes) && containsSameMark(texts.marks[from+reached], mark.Mark) {
		reached++
	}
	return reached
}

func (a *marksAhead) count(spelled spelledAs) *textsAhead {
	if texts, ok := a.counted[spelled]; ok {
		return texts
	}
	texts := &textsAhead{marks: make([][]Mark, len(a.nodes)), runs: make([]map[string]int, len(a.nodes)), exact: true}
	for at := len(a.nodes) - 1; at >= 0; at-- {
		marks := spelledMarks(a.nodes[at], a.escapePipes, spelled)
		runs := make(map[string]int, len(marks))
		for _, mark := range marks {
			id := identityOf(mark)
			texts.exact = texts.exact && id.exact
			runs[id.key] = 1
			if at+1 < len(a.nodes) {
				runs[id.key] += texts.runs[at+1][id.key]
			}
		}
		texts.marks[at], texts.runs[at] = marks, runs
	}
	if a.counted == nil {
		a.counted = make(map[spelledAs]*textsAhead)
	}
	a.counted[spelled] = texts
	return texts
}

func reopening(active, marks []Mark) []Mark {
	ordered := make([]Mark, 0, len(marks))
	keyed := keyedMarks(marks)
	open := lookupOf(keyedMarks(active))
	for _, held := range []bool{false, true} {
		for i := range keyed {
			if open.has(&keyed[i]) == held {
				ordered = append(ordered, keyed[i].Mark)
			}
		}
	}
	return codeInnermost(ordered)
}

func codeInnermost(marks []Mark) []Mark {
	for index, mark := range marks {
		if mark.Type == "inlineCode" && index < len(marks)-1 {
			return append(append(marks[:index:index], marks[index+1:]...), mark)
		}
	}
	return marks
}

func nestsMarks(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		rendered := 0
		for _, mark := range node.Marks {
			if renderedMarkTypes[mark.Type] {
				rendered++
			}
		}
		if rendered > 1 {
			return true
		}
	}
	return false
}

func writesBareURL(nodes []*Node, escapePipes bool) bool {
	for _, node := range nodes {
		if node.Type != "text" || !HasMark(node, "link") {
			continue
		}
		if marks := visibleMarks(node.Marks); isBareURLLink(node, marks, escapePipes) || isBareWWWLink(node, marks, escapePipes) {
			return true
		}
	}
	return false
}

func writesBareEmail(nodes []*Node) bool {
	for _, node := range nodes {
		if node.Type == "text" && isBareEmailLink(node, node.Marks) {
			return true
		}
	}
	return false
}

func spelledMarks(node *Node, escapePipes bool, spelled spelledAs) []Mark {
	marks := writtenMarks(node, escapePipes, spelled.wwwBare)
	if spelled.bareEmails && isBareEmailLink(node, marks) {
		marks = withoutMark(marks, "link")
	}
	return marks
}

func writesAddressSyntax(nodes []*Node) (colons, dots, ats bool) {
	for _, node := range nodes {
		if node.Type != "text" || HasMark(node, "inlineCode") || HasMark(node, "link") {
			continue
		}
		colons = colons || holdsWhere(node.Text, ':', urlSchemeColon)
		dots = dots || holdsWhere(node.Text, '.', wwwDot)
		ats = ats || strings.IndexByte(node.Text, '@') >= 0
	}
	return colons, dots, ats
}

func holdsWhere(text string, char byte, reads func(text string, offset int) bool) bool {
	for offset := 0; ; offset++ {
		next := strings.IndexByte(text[offset:], char)
		if next < 0 {
			return false
		}
		if offset += next; reads(text, offset) {
			return true
		}
	}
}

func readsBackUnder(written []byte, prefix string, labels, signature []string) int {
	var lines strings.Builder
	lines.Grow(len(written))
	for start := 0; start < len(written); {
		stop, next := blockLine(written, start, prefix)
		lines.Write(written[start:stop])
		start = next
	}
	source := lines.String()
	readsBack := func(reader inlineReader) (bool, bool) {
		beforeInlineReadBack(source, reader)
		parsed, diverged, err := parseInlineWithDefinitions(source, labels, reader)
		return err == nil && slices.Equal(inlineSignature(parsed), signature), diverged
	}
	reads, diverged := readsBack(inlineMarkdown)
	if !reads {
		return 0
	}
	if strings.ContainsRune(source, byteOrderMark) {
		if reads, diverged = readsBack(letterMarkMarkdown); !reads {
			return readBackByEditorAlone
		}
	}
	if strings.Contains(source, "~") {
		if reads, diverged = readsBack(storedMarkdown); !reads {
			return readBackByEditor
		}
	}
	if diverged {
		if reads, _ = readsBack(flankingMarkdown); !reads {
			return readBackByStored
		}
	}
	return readBackReaderCount
}

func delimiterBesidePunctuation(nodes []*Node) bool {
	for index, node := range nodes {
		if node.Type != "text" || !hasDelimiterMark(node.Marks) {
			continue
		}
		if index > 0 && nodes[index-1].Type == "text" && punctuationAtEdge(firstRune(node.Text), node, nodes[index-1]) ||
			index+1 < len(nodes) && nodes[index+1].Type == "text" && punctuationAtEdge(lastRune(node.Text), node, nodes[index+1]) {
			return true
		}
	}
	return false
}

func punctuationAtEdge(char rune, node, beside *Node) bool {
	return letterMarkRules.neutral(char) || char == byteOrderMark && !isCodeText(node) && !carriesDelimiters(beside, node.Marks)
}

func carriesDelimiters(beside *Node, marks []Mark) bool {
	carried := lookupOf(keyedMarks(beside.Marks))
	for _, mark := range marks {
		if markDelimiter(mark) != 0 && !carried.has(&keyedMark{Mark: mark}) {
			return false
		}
	}
	return true
}

func letterBesideDelimiter(nodes []*Node) bool {
	for index, node := range nodes {
		if node.Type != "text" {
			continue
		}
		if index > 0 && closesOrOpensDelimiterBeside(nodes[index-1], node) && !letterMarkRules.neutral(firstRune(node.Text)) {
			return true
		}
		if index+1 < len(nodes) && closesOrOpensDelimiterBeside(nodes[index+1], node) && !letterMarkRules.neutral(lastRune(node.Text)) &&
			(flankingNeutral(firstRune(nodes[index+1].Text)) || HasMark(nodes[index+1], "link") || HasMark(nodes[index+1], "inlineCode")) {
			return true
		}
	}
	return false
}

func closesOrOpensDelimiterBeside(beside, text *Node) bool {
	if beside.Type != "text" || !hasDelimiterMark(beside.Marks) {
		return false
	}
	carried := lookupOf(keyedMarks(beside.Marks))
	for _, mark := range text.Marks {
		if (markDelimiter(mark) != 0 || mark.Type == "inlineCode") && !carried.has(&keyedMark{Mark: mark}) {
			return false
		}
	}
	return true
}

func hasDelimiterMark(marks []Mark) bool {
	for _, mark := range marks {
		if markDelimiter(mark) != 0 {
			return true
		}
	}
	return false
}

func flankingNeutral(char rune) bool {
	return util.IsPunctRune(char) || util.IsSpaceRune(char) || jsWhitespace(char)
}

const byteOrderMark = '\ufeff'

func firstRune(text string) rune {
	char, _ := utf8.DecodeRuneInString(text)
	return char
}

func lastRune(text string) rune {
	char, _ := utf8.DecodeLastRuneInString(text)
	return char
}
