package pmdoc

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"
)

type typedAddresses struct {
	reader         parser.Context
	text           []byte
	end, scanned   int
	url, taken     bool
	openLabels     int
	bareUnderscore bool
	openingTildes  map[int]bool
	found          []typedAddress
}

type typedAddress struct {
	at   int
	link *Node
}

func newTypedAddresses(nodes []*Node) *typedAddresses {
	return &typedAddresses{bareUnderscore: !slices.ContainsFunc(nodes, func(node *Node) bool {
		return node.Type == "text" && !HasMark(node, "inlineCode") && freeDelimiterRuns(node.Text, '_') > 0
	})}
}

func (a *typedAddresses) reset() {
	if a == nil {
		return
	}
	*a = typedAddresses{bareUnderscore: a.bareUnderscore, found: a.found[:0]}
}

func (a *typedAddresses) shift(after, by int) {
	if a == nil {
		return
	}
	for index := len(a.found) - 1; index >= 0 && a.found[index].at > after; index-- {
		a.found[index].at += by
	}
}

func escapesNearAddress(written string) bool {
	return strings.Contains(written, `\*`) || strings.Contains(written, `\_`) || holdsBlankOrBreak(written)
}

func holdsBlankOrBreak(written string) bool {
	return strings.Contains(written, escaped(' ')) || strings.Contains(written, escaped('\t')) || strings.Contains(written, "\\\n")
}

func (r *renderer) escapesTyped(node *Node, offset int, char rune, unwritten string, escape bool) bool {
	if HasMark(node, "link") {
		return escape
	}
	typed := r.addresses
	if offset == 0 {
		typed.reader, typed.text, typed.end, typed.scanned = parser.NewContext(), []byte(node.Text), 0, 0
		typed.openingTildes = tildesThatOpenAPair(typed.text, r.characterBefore(unwritten))
	}
	if offset >= typed.scanned && typed.openLabels == 0 && gfmAtext(typed.text[offset]) {
		length, kind, www := literalAddress(typed.text[offset:], r.characterBefore(unwritten), typed.reader, offset)
		typed.end, typed.url, typed.taken = offset+length, length != 0 && kind == ast.AutoLinkURL, false
		if typed.url {
			address := node.Text[offset:typed.end]
			href := address
			if www {
				href = "http://" + address
			}
			link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
			typed.found = append(typed.found, typedAddress{at: r.b.Len() + len(unwritten), link: &Node{Type: "text", Text: address, Marks: []Mark{link}}})
			for typed.bareUnderscore && typed.end < len(typed.text) && typed.text[typed.end] == '_' {
				typed.end++
			}
		}
		typed.scanned = typed.end
	}
	inside := offset < typed.end
	if char == '~' && !inside && !escape {
		escape = typed.openingTildes[offset]
	}
	if char == '~' && offset == 0 && !flankingNeutral(r.characterBefore(unwritten)) && !HasMark(node, "strike_through") {
		return false
	}
	switch {
	case escape && inside && typed.url && (char == '*' || char == '_' || char == '~'):
		typed.taken = typed.taken || r.addressTakes(unwritten, escaped(char))
		if !typed.taken {
			typed.end = offset
		}
		return !typed.taken
	case !escape && !inside && char == '[':
		typed.openLabels++
	case !escape && !inside && char == ']' && typed.openLabels > 0:
		typed.openLabels--
	}
	return escape
}

func tildesThatOpenAPair(text []byte, previous rune) map[int]bool {
	if bytes.IndexByte(text, '~') < 0 {
		return nil
	}
	openers, waiting, reader := map[int]bool{}, map[int][]int{}, parser.NewContext()
	inWord := !util.IsSpaceRune(previous)
	for start, end := 0, 0; start < len(text); start = end {
		if start > 0 {
			previous, _ = utf8.DecodeLastRune(text[:start])
		}
		end = start + 1
		if text[start] != '~' {
			inWord = !isLineWhitespace(text[start]) && (inWord || isASCIIAlphaNumeric(text[start]))
			if gfmAtext(text[start]) {
				if length, _, _ := literalAddress(text[start:], previous, reader, start); length != 0 {
					end, inWord = start+length, true
				}
			}
			continue
		}
		for end < len(text) && text[end] == '~' {
			end++
		}
		after, _ := utf8.DecodeRune(text[end:])
		opens, closes := flanks(previous, after)
		if closes {
			for _, opener := range waiting[end-start] {
				for at := opener; at < opener+end-start; at++ {
					openers[at] = true
				}
			}
			waiting[end-start] = nil
		}
		if opens && !inWord {
			waiting[end-start] = append(waiting[end-start], start)
		}
	}
	return openers
}

func (r *renderer) addressTakes(unwritten, next string) bool {
	at, written := r.addresses.found[len(r.addresses.found)-1].at, r.b.Bytes()
	word := string(written[min(at, len(written)):]) + unwritten[max(0, at-len(written)):]
	return literalLength(word+next) > len(word)
}

func (r *renderer) writeBesideAddresses(nodes []*Node, prefix string, context inlineContext, held delimiterEscapes) {
	from := r.b.Len()
	addresses, spelling := newTypedAddresses(nodes), runSpelling{tildeBackslash: true}
	fused := r.writeWithAddresses(addresses, nodes, prefix, context, spelling)
	written := string(r.b.Bytes()[from:])
	if !fused && addresses.needALink(written, from) {
		if held != delimitersAsRuled {
			spelling.escapes = delimitersAll
		}
		linked := &typedAddresses{}
		r.b.Truncate(from)
		r.writeWithAddresses(linked, nodes, prefix, context, spelling)
		if r.linkAddressesThatTakeAnEscape(linked, from, context.tableCell) {
			return
		}
		r.b.Truncate(from)
		r.b.WriteString(written)
	}
	if last := len(addresses.found) - 1; last >= 0 {
		if _, end, taken := addresses.takenBy(last, written, from); end+len(taken) == len(written) && !strings.Contains(taken, `\`) {
			r.b.Truncate(from + len(strings.TrimSuffix(strings.TrimSuffix(written, escaped(' ')), escaped('\t'))))
		}
	}
}

func (r *renderer) writeWithAddresses(addresses *typedAddresses, nodes []*Node, prefix string, context inlineContext, spelling runSpelling) (fused bool) {
	r.addresses = addresses
	defer func() { r.addresses = nil }()
	return r.writeInlineRun(nodes, prefix, context, spelling)
}

func (a *typedAddresses) needALink(written string, from int) bool {
	for index := range a.found {
		_, _, taken := a.takenBy(index, written, from)
		behind := strings.TrimLeft(taken, "*~")
		if holdsBlankOrBreak(taken) || behind != taken && strings.HasPrefix(behind, `\`) {
			return true
		}
	}
	return false
}

func (a *typedAddresses) takenBy(index int, written string, from int) (start, end int, taken string) {
	start, stop := a.found[index].at-from, len(written)
	if index+1 < len(a.found) {
		stop = a.found[index+1].at - from
	}
	stop = min(stop, start+literalLength(written[start:stop])+1)
	end = start + len(a.found[index].link.Text)
	if _, offsets := decodeMarkdown([]byte(written[start:stop]), true); offsets != nil {
		end = start + int(offsets[min(len(a.found[index].link.Text), len(offsets)-1)])
	}
	return start, end, written[min(end, stop):stop]
}

func (r *renderer) linkAddressesThatTakeAnEscape(addresses *typedAddresses, from int, tableCell bool) bool {
	written, copied := string(r.b.Bytes()[from:]), 0
	r.b.Truncate(from)
	for index, address := range addresses.found {
		start, end, taken := addresses.takenBy(index, written, from)
		if !strings.ContainsAny(taken, `\&`) {
			continue
		}
		if marksHoldAWord(written[:start], written[end:]) {
			return false
		}
		r.b.WriteString(written[copied:start])
		if escapedByBackslashes(r.b.Bytes(), r.b.Len()) {
			r.b.WriteByte('\\')
		}
		at := r.b.Len()
		r.writeInlineNodes([]*Node{address.link}, "", inlineContext{tableCell: tableCell}, runSpelling{angleURLs: true, escapes: delimitersAll})
		if link := string(r.b.Bytes()[at:]); strings.HasPrefix(link, "[") && strings.HasSuffix(written[:start], "!") {
			r.b.Truncate(at - len("!"))
			r.b.WriteString(escaped('!') + link)
		}
		copied = end
	}
	r.b.WriteString(written[copied:])
	return true
}

func marksHoldAWord(before, after string) bool {
	outside, behind := strings.TrimRight(before, "*~"), strings.TrimLeft(after, "*~")
	return outside != "" && outside != before && !flankingNeutral(lastRune(outside)) ||
		behind != "" && behind != after && !flankingNeutral(firstRune(behind))
}

func (r *renderer) characterBefore(unwritten string) rune {
	if unwritten != "" {
		return lastRune(unwritten)
	}
	if r.b.Len() == 0 {
		return '\n'
	}
	char, _ := utf8.DecodeLastRune(r.b.Bytes())
	return char
}
