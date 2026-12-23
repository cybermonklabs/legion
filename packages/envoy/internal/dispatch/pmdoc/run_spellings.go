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
	firstReads := r.memo.readsBackUnder(r.b.Bytes()[from:], prefix, labels, signature, r.budget)
	if firstReads == readBackReaderCount {
		return
	}
	written := string(r.b.Bytes()[from:])
	var segments *runSegments
	if firstReads == 0 {
		if segments = newRunSegments(nodes, prefix); segments != nil {
			segments.memo, segments.budget = r.memo, r.budget
		}
	}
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
				if bound > 0 && !segments.readWhole() {
					count = r.memo.readsBackUnder(r.b.Bytes()[from:], prefix, labels, signature, r.budget)
				}
				if count == readBackReaderCount {
					return true
				}
				readsByBytes[digest] = count
			}
			reads[index] = count
		}
		for under := readBackReaderCount - 1; under > firstReads; under-- {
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
	if keepsDeeper(spellings) || firstReads == 0 && (keepsDeeper(lastResorts(needs, spellings)) || keepsDeeper(finalResorts(needs, nestsMarks(nodes)))) {
		return
	}
	if firstReads == 0 && segments != nil && r.spellBySegment(segments, from, context, labels, signature, readsByBytes) {
		return
	}
	r.b.Truncate(from)
	r.writeSyntax(written)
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
		flanking:   delimiterBesidePunctuation(nodes, context.tableCell) && letterBesideDelimiter(nodes),
		emails:     writesBareEmail(nodes),
		fusedRun:   fused,
		misflanked: misflanked,
		splitCode:  splitsCodeFence(nodes),
	}
}

func splitsCodeFence(nodes []*Node) bool {
	for index := range len(nodes) - 1 {
		if nodes[index].Type != "text" || !HasMark(nodes[index], "inlineCode") || nodes[index+1].Type != "text" || !HasMark(nodes[index+1], "inlineCode") {
			continue
		}
		fence, padded := inlineCodeFence(nodes, index)
		ownFence, ownPadded := inlineCodeFence(nodes[index:index+1], 0)
		if fence != ownFence || padded != ownPadded {
			return true
		}
	}
	return false
}

const readBackReaderCount = 3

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

func orderMarks(active, next []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) ([]Mark, []Mark) {
	var following []Mark
	if index+1 < len(nodes) {
		following = spelledMarks(nodes[index+1], escapePipes, wwwBare, spelling)
	}
	switch spelling.order {
	case marksKeptOpen:
		next = keepingOpen(active, next, following)
		if index+1 < len(nodes) {
			var after []Mark
			if index+2 < len(nodes) {
				after = spelledMarks(nodes[index+2], escapePipes, wwwBare, spelling)
			}
			following = keepingOpen(next, following, after)
		}
	case marksByReach:
		next = byReach(active, next, nodes, index, escapePipes, wwwBare, spelling)
		if index+1 < len(nodes) {
			following = byReach(next, following, nodes, index+1, escapePipes, wwwBare, spelling)
		}
	case marksReopened:
		next = reopening(active, next)
		following = reopening(next, following)
	}
	return next, following
}

func keepingOpen(active, marks, following []Mark) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	for _, carried := range []bool{true, false} {
		for _, mark := range marks {
			if !containsSameMark(active[:kept], mark) && containsSameMark(following, mark) == carried {
				ordered = append(ordered, mark)
			}
		}
	}
	return codeInnermost(ordered)
}

func sharedOpenMarks(active, marks []Mark) int {
	kept := 0
	for kept < len(active) && containsSameMark(marks, active[kept]) {
		kept++
	}
	return kept
}

func byReach(active, marks []Mark, nodes []*Node, index int, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	kept := sharedOpenMarks(active, marks)
	ordered := append(make([]Mark, 0, len(marks)), active[:kept]...)
	type reach struct {
		mark  Mark
		texts int
	}
	rest := make([]reach, 0, len(marks))
	for _, mark := range marks {
		if !containsSameMark(active[:kept], mark) {
			rest = append(rest, reach{mark: mark, texts: 1})
		}
	}
	for texts, reaching := 1, len(rest); reaching > 0 && index+texts < len(nodes); texts++ {
		later := spelledMarks(nodes[index+texts], escapePipes, wwwBare, spelling)
		reaching = 0
		for at := range rest {
			if rest[at].texts == texts && containsSameMark(later, rest[at].mark) {
				rest[at].texts++
				reaching++
			}
		}
	}
	slices.SortStableFunc(rest, func(a, b reach) int { return cmp.Compare(b.texts, a.texts) })
	for _, carried := range rest {
		ordered = append(ordered, carried.mark)
	}
	return codeInnermost(ordered)
}

func reopening(active, marks []Mark) []Mark {
	ordered := make([]Mark, 0, len(marks))
	for _, held := range []bool{false, true} {
		for _, mark := range marks {
			if containsSameMark(active, mark) == held {
				ordered = append(ordered, mark)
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
		if node.Type != "text" {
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

func spelledMarks(node *Node, escapePipes, wwwBare bool, spelling runSpelling) []Mark {
	marks := writtenMarks(node, escapePipes, wwwBare)
	if spelling.bareEmails && isBareEmailLink(node, marks) {
		marks = withoutMark(marks, "link")
	}
	return marks
}

func writesAddressSyntax(nodes []*Node) (colons, dots, ats bool) {
	for _, node := range nodes {
		if node.Type != "text" || HasMark(node, "inlineCode") || HasMark(node, "link") {
			continue
		}
		for offset := range len(node.Text) {
			colons = colons || node.Text[offset] == ':' && urlSchemeColon(node.Text, offset)
			dots = dots || node.Text[offset] == '.' && wwwDot(node.Text, offset)
			ats = ats || node.Text[offset] == '@'
			if colons && dots && ats {
				return colons, dots, ats
			}
		}
	}
	return colons, dots, ats
}

func readsBackUnder(written []byte, prefix string, labels, signature []string) int {
	return readsBackUnderIn(written, prefix, labels, signature, nil)
}

// readsBackUnderIn is readsBackUnder made for the spelling u, which counts the bytes its parses
// read.
func readsBackUnderIn(written []byte, prefix string, labels, signature []string, u *spellBudget) int {
	var lines strings.Builder
	lines.Grow(len(written))
	for start := 0; start < len(written); {
		stop, next := blockLine(written, start, prefix)
		lines.Write(written[start:stop])
		start = next
	}
	source := lines.String()
	spellCopyWork.Add(uint64(len(source)))
	readsBack := func(reader inlineReader) (bool, bool) {
		if readBackObserver != nil {
			readBackObserver(source, reader)
		}
		parsed, diverged, err := parseInlineWithDefinitionsIn(source, labels, reader, u)
		return err == nil && slices.Equal(inlineSignature(parsed), signature), diverged
	}
	reads, diverged := readsBack(inlineMarkdown)
	if !reads {
		return 0
	}
	if strings.Contains(source, "~") {
		if reads, diverged = readsBack(storedMarkdown); !reads {
			return 1
		}
	}
	if diverged {
		if reads, _ = readsBack(flankingMarkdown); !reads {
			return 2
		}
	}
	return readBackReaderCount
}

var readBackObserver func(markdown string, reader inlineReader)

func delimiterBesidePunctuation(nodes []*Node, escapePipes bool) bool {
	for index, node := range nodes {
		if node.Type != "text" || !hasDelimiterMark(writtenMarks(node, escapePipes, true)) {
			continue
		}
		if index > 0 && nodes[index-1].Type == "text" && flankingNeutral(firstRune(node.Text)) ||
			index+1 < len(nodes) && nodes[index+1].Type == "text" && flankingNeutral(lastRune(node.Text)) {
			return true
		}
	}
	return false
}

func letterBesideDelimiter(nodes []*Node) bool {
	for index, node := range nodes {
		if node.Type != "text" {
			continue
		}
		if index > 0 && closesOrOpensDelimiterBeside(nodes[index-1], node) && !flankingNeutral(firstRune(node.Text)) {
			return true
		}
		if index+1 < len(nodes) && closesOrOpensDelimiterBeside(nodes[index+1], node) && !flankingNeutral(lastRune(node.Text)) &&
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
	for _, mark := range text.Marks {
		if (markDelimiter(mark) != 0 || mark.Type == "inlineCode") && !containsSameMark(beside.Marks, mark) {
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
	return util.IsPunctRune(char) || util.IsSpaceRune(char)
}

func firstRune(text string) rune {
	char, _ := utf8.DecodeRuneInString(text)
	return char
}

func lastRune(text string) rune {
	char, _ := utf8.DecodeLastRuneInString(text)
	return char
}
