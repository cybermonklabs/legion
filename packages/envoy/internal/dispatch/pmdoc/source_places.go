package pmdoc

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"
)

type sourceText struct {
	markdown string
	root     ast.Node
	source   []byte
	rest     int
	stored   func(int) int
}

func sourceBlocks(doc *Node, text sourceText) []SourceBlock {
	list := sourceList{sourceText: text}
	first := 0
	if text.rest > 0 {
		front := doc.Children[0]
		until := strings.TrimSuffix(strings.TrimSuffix(text.markdown[:text.stored(0)], "\n"), "\r")
		list.blocks = append(list.blocks, SourceBlock{Path: "0", Type: front.Type, SavedID: front.ID(), From: text.stored(-text.rest), To: len(until)})
		first = 1
	}
	list.within(doc, text.root, first, nil, -1)
	return list.blocks
}

type sourceList struct {
	sourceText
	blocks []SourceBlock
}

func (l *sourceList) within(parent *Node, of ast.Node, first int, prefix []byte, enclosing int) (end int) {
	end = -1
	children, block := parent.Children[first:], of.FirstChild()
	unwritten := 0
	if of.Kind() != extensionast.KindTable {
		unwritten = len(children)
		for child := block; child != nil; child = child.NextSibling() {
			unwritten--
		}
	}
	for index, child := range children {
		var own ast.Node
		if index >= unwritten && block != nil {
			own, block = block, block.NextSibling()
		} else if opensEmpty(of) {
			end = max(end, l.addEmpty(child, of, strconv.AppendInt(prefix, int64(first+index), 10)))
			continue
		}
		end = max(end, l.add(child, own, strconv.AppendInt(prefix, int64(first+index), 10), enclosing))
	}
	return end
}

func (l *sourceList) add(node *Node, block ast.Node, path []byte, enclosing int) (end int) {
	at := len(l.blocks)
	l.blocks = append(l.blocks, SourceBlock{Path: string(path), Type: node.Type, SavedID: node.ID(), From: -1, To: -1})
	directive, typed := block.(*typedDirective)
	if typed != IsTypedBlock(node.Type) || typed && directive.Name != node.Type {
		panic(fmt.Sprintf("the listing of a text reached block %s, a %s, where the goldmark tree holds another", path, node.Type))
	}
	if block == nil {
		return -1
	}
	from, inside := l.start(block), -1
	if typed {
		if end = directive.end; !directive.Closed && enclosing >= 0 {
			end = enclosing
		}
		inside = end
		l.blocks[at].Typed = &TypedSource{From: l.stored(directive.opener), To: l.stored(end), Attributes: heldAttributes(directive, node)}
	}
	switch block.(type) {
	case *ast.List, *ast.ListItem, *ast.Blockquote, *extensionast.Footnote, *extensionast.Table, *extensionast.TableHeader, *extensionast.TableRow, *typedDirective:
		last := l.within(node, block, 0, append(path, '.'), inside)
		if !typed {
			end = l.containerEnd(block, last)
		}
	case *extensionast.TableCell:
		end = l.leafEnd(block)
		paragraph := SourceBlock{Path: string(append(path, ".0"...)), Type: node.Children[0].Type, SavedID: node.Children[0].ID(), From: -1, To: -1}
		if from >= 0 {
			paragraph.From, paragraph.To = l.stored(from), l.stored(end)
		}
		l.blocks = append(l.blocks, paragraph)
	default:
		end = l.leafEnd(block)
	}
	if from < 0 || end < 0 {
		return -1
	}
	l.blocks[at].From, l.blocks[at].To = l.stored(from), l.stored(end)
	return end
}

func opensEmpty(block ast.Node) bool {
	switch block.(type) {
	case *ast.ListItem, *ast.Blockquote, *extensionast.Footnote, *typedDirective:
		return true
	}
	return false
}

func (l *sourceList) addEmpty(paragraph *Node, container ast.Node, path []byte) int {
	at := -1
	if start := l.start(container); start >= 0 {
		at = l.lineEnd(start)
		if _, typed := container.(*typedDirective); typed {
			at = l.pastMarkers(at + 1)
		}
		if first := container.FirstChild(); first != nil && l.start(first) >= 0 {
			at = min(at, l.start(first))
		}
	}
	place := -1
	if at >= 0 {
		place = l.stored(at)
	}
	l.blocks = append(l.blocks, SourceBlock{Path: string(path), Type: paragraph.Type, SavedID: paragraph.ID(), From: place, To: place})
	return at
}

func (l *sourceList) start(block ast.Node) int {
	switch block := block.(type) {
	case *typedDirective:
		return block.opener
	case *extensionast.Table:
		return l.pastSpaces(block.FirstChild().Pos())
	case *extensionast.TableCell:
		if lines := block.Lines(); lines.Len() > 0 && lines.At(0).Start < lines.At(0).Stop {
			return lines.At(0).Start
		}
		return -1
	}
	start := sourceStart(block)
	item, inItem := block.Parent().(*ast.ListItem)
	if start < 0 || !inItem || !isParagraph(block) || item.FirstChild() != block || taskCheckbox(item) == nil {
		return start
	}
	return l.pastSpaces(start + len("[x]"))
}

func (l *sourceList) pastSpaces(at int) int {
	for at < len(l.source) && (l.source[at] == ' ' || l.source[at] == '\t') {
		at++
	}
	return at
}

func (l *sourceList) pastMarkers(at int) int {
	at = min(at, len(l.source))
	return at + len(l.source[at:]) - len(bytes.TrimLeft(l.source[at:], "> \t"))
}

func (l *sourceList) lineEnd(at int) int {
	if length := bytes.IndexByte(l.source[at:], '\n'); length >= 0 {
		return at + length
	}
	return len(l.source)
}

func (l *sourceList) lastLineEnd(lines *gmtext.Segments) int {
	last := lines.At(lines.Len() - 1)
	return l.lineEnd(max(last.Start, last.Stop-1))
}

func (l *sourceList) nextLineEnd(end int) int {
	if end < len(l.source) {
		return l.lineEnd(end + 1)
	}
	return end
}

func (l *sourceList) leafEnd(block ast.Node) int {
	lines := block.Lines()
	switch block := block.(type) {
	case *extensionast.TableCell:
		if lines.Len() == 0 {
			return -1
		}
		return lines.At(0).Stop
	case *ast.ThematicBreak:
		return l.lineEnd(block.Pos())
	case *ast.Heading:
		if lines.Len() == 0 || lines.At(0).Start > block.Pos() {
			return l.lineEnd(block.Pos())
		}
		return l.nextLineEnd(l.lastLineEnd(lines))
	case *ast.FencedCodeBlock:
		end := l.lineEnd(block.Pos())
		if lines.Len() > 0 {
			end = l.lastLineEnd(lines)
		}
		if _, closed := block.Attribute(fenceClosedAttr); closed {
			end = l.nextLineEnd(end)
		}
		return end
	}
	if lines.Len() == 0 {
		return -1
	}
	return l.lastLineEnd(lines)
}

func (l *sourceList) containerEnd(block ast.Node, last int) int {
	start := l.start(block)
	if start < 0 {
		return last
	}
	end := max(last, l.lineEnd(start))
	switch block := block.(type) {
	case *extensionast.Table:
		if block.ChildCount() == 1 {
			end = l.nextLineEnd(end)
		}
	case *ast.Blockquote:
		end = l.quoteEnd(block, end)
	}
	return end
}

func (l *sourceList) quoteEnd(quote *ast.Blockquote, end int) int {
	limit, depth := len(l.source), quoteDepth(quote)+1
	if next := nextBlock(quote); next != nil {
		if start := l.start(next); start >= 0 {
			limit = start
		}
	}
	for end < limit {
		next := l.lineEnd(end + 1)
		if line := l.source[end+1 : next]; next >= limit || !markersOrWhitespace(line) || leadingQuoteMarkers(line) < depth {
			break
		}
		end = next
	}
	return end
}
