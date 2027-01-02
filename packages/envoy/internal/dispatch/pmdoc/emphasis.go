package pmdoc

import (
	"reflect"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

func inlineParsers(rules delimiterRules) []util.PrioritizedValue {
	parsers := parser.DefaultInlineParsers()
	emphasisType := reflect.TypeOf(parser.NewEmphasisParser())
	linkType := reflect.TypeOf(parser.NewLinkParser())
	rawHTMLType := reflect.TypeOf(parser.NewRawHTMLParser())
	for index, prioritized := range parsers {
		switch reflect.TypeOf(prioritized.Value) {
		case emphasisType:
			parsers[index].Value = emphasisParser{rules: rules}
		case linkType:
			parsers[index].Value = imageNesting{prioritized.Value.(goldmarkLinkParser)}
		case rawHTMLType:
			parsers[index].Value = inlineRawHTMLParser{prioritized.Value.(parser.InlineParser)}
		}
	}
	return append(parsers, util.Prioritized(tildeParser{rules: rules}, 500), util.Prioritized(backslashBeforeBreak{}, 500))
}

type delimiterRules uint8

const (
	editorRules delimiterRules = iota
	letterMarkRules
	storedRules
	flankingRules
)

func (r delimiterRules) readsAsEditor() bool {
	return r == editorRules || r == letterMarkRules
}

func (r delimiterRules) neutral(char rune) bool {
	return flankingNeutral(char) && (r == editorRules || char != byteOrderMark)
}

func (r delimiterRules) flanks(before, after rune) (canOpen, canClose bool) {
	canOpen = !jsWhitespace(after) && (!util.IsPunctRune(after) || r.neutral(before))
	canClose = !jsWhitespace(before) && (!util.IsPunctRune(before) || r.neutral(after))
	return canOpen, canClose
}

type emphasisParser struct {
	rules delimiterRules
}

var flankingDivergenceKey = parser.NewContextKey()

func (emphasisParser) Trigger() []byte {
	return []byte{'*', '_'}
}

func (p emphasisParser) Parse(_ ast.Node, block text.Reader, pc parser.Context) ast.Node {
	delimiters := delimitersOf(pc)
	delimiters.tokenized(emphasisRuns)
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	char := line[0]
	length := 1
	for length < len(line) && line[length] == char {
		length++
	}
	after := ' '
	if length < len(line) {
		after = util.ToRune(line, length)
	}
	beforeIsNeutral, afterIsNeutral := p.rules.neutral(before), p.rules.neutral(after)
	canOpen, canClose := p.rules.flanks(before, after)
	if p.rules != flankingRules {
		flankingOpen, flankingClose := underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral)
		canOpen = canOpen || after == '*' || after == '_'
		canClose = canClose || before == '*' || before == '_'
		if storedOpen, storedClose := underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral); storedOpen != flankingOpen || storedClose != flankingClose {
			pc.Set(flankingDivergenceKey, true)
		}
	}
	if p.rules.readsAsEditor() {
		canOpen = canOpen || after == '~'
		canClose = canClose || before == '~'
	}
	canOpen, canClose = underscoreRule(char, canOpen, canClose, beforeIsNeutral, afterIsNeutral)
	if !canOpen && !canClose {
		text := ast.NewTextSegment(segment.WithStop(segment.Start + length))
		block.Advance(length)
		return text
	}
	node := parser.NewDelimiter(canOpen, canClose, length, char, emphasisDelimiters{count: countedElements(pc)})
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	delimiters.push(node, p.rules)
	return node
}

func underscoreRule(char byte, canOpen, canClose, beforeIsNeutral, afterIsNeutral bool) (bool, bool) {
	if char != '_' {
		return canOpen, canClose
	}
	return canOpen && (beforeIsNeutral || !canClose), canClose && (afterIsNeutral || !canOpen)
}

func (emphasisParser) CloseBlock(_ ast.Node, _ text.Reader, pc parser.Context) {
	if delimiters, _ := pc.Get(delimitersKey).(*delimiterList); delimiters != nil {
		delimiters.pairTextblock()
		pc.Set(delimitersKey, nil)
	}
}

type tildeParser struct{ rules delimiterRules }

func (tildeParser) Trigger() []byte {
	return []byte{'~'}
}

func (p tildeParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	if before == '~' && (!p.rules.readsAsEditor() || !escapedTilde(parent, block.Source(), segment.Start-1)) {
		return nil
	}
	node := parser.ScanDelimiter(line, before, 1, tildeDelimiters{rules: p.rules})
	if node == nil {
		return nil
	}
	countScanWork(node.OriginalLength)
	if node.OriginalLength > 2 {
		return nil
	}
	after := ' '
	if node.OriginalLength < len(line) {
		after = util.ToRune(line, node.OriginalLength)
	}
	node.CanOpen, node.CanClose = p.rules.flanks(before, after)
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	delimitersOf(pc).push(node, p.rules)
	return node
}

func escapedTilde(parent ast.Node, source []byte, index int) bool {
	read, ok := parent.LastChild().(*ast.Text)
	if !ok || read.Segment.Stop != index+1 || read.Segment.Start > index {
		return false
	}
	return escapedByBackslashes(source[read.Segment.Start:index+1], index-read.Segment.Start)
}

type tildeDelimiters struct{ rules delimiterRules }

func (tildeDelimiters) IsDelimiter(b byte) bool {
	return b == '~'
}

func (t tildeDelimiters) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	return opener.Char == closer.Char && (!t.rules.readsAsEditor() || opener.Length == closer.Length)
}

func (tildeDelimiters) OnMatch(int) ast.Node {
	return extensionast.NewStrikethrough()
}

type emphasisDelimiters struct{ count *parseCount }

func (emphasisDelimiters) IsDelimiter(b byte) bool {
	return b == '*' || b == '_'
}

func (emphasisDelimiters) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	if opener.Char != closer.Char {
		return false
	}
	opener.OriginalLength, closer.OriginalLength = opener.Length, closer.Length
	return true
}

func (d emphasisDelimiters) OnMatch(consumes int) ast.Node {
	if d.count != nil {
		d.count.charge(1, d.count.last)
	}
	return ast.NewEmphasis(consumes)
}
