package main

import (
	"fmt"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// markdownSyntax is a document's markdown with what the replay's planners take of its syntax, every
// fact of it read off the editor parser's syntax tree (pmdoc.ReadSyntax), the parser Dispatch reads
// the document with: no planner here reads Markdown grammar itself.
type markdownSyntax struct {
	text string
	root *pmdoc.SyntaxNode
	// plain is which bytes of text are plain: the parser reads each as a character of a text node
	// that stands directly in a paragraph, a heading or a table cell outside every container
	// directive, so outside every mark, link, code span and inline HTML, and none is a tab or a
	// character that can open or close a mark, an autolink, inline HTML or an entity, escape, part
	// a table's cells or open an image (inlineSyntax). A find of a run of plain bytes on one line
	// matches Dispatch's text as the markdown writes it, and text written over it stays text.
	plain []bool
	// content is which bytes of text are a textblock's inline content outside every container
	// directive: a text node's characters as the parser reads them, and the whole of any other
	// inline node. A line's block text starts at its first such byte (contentStart).
	content []bool
	// rendered is the document's text as Dispatch's find matches it: each textblock's text, a code
	// block's and the body of a container directive included, every soft break a space and a space
	// after each block; front matter and HTML hold none.
	rendered string
}

// inlineSyntax are the characters that open or close an inline mark, an autolink, inline HTML or
// an entity, or escape, or part a table's cells: never plain, even where the parser reads one as
// text, so no planned find or with holds one. A "!" opening an image is not either.
const inlineSyntax = "`*_~[]<>\\|&@"

// readMarkdownSyntax reads text's syntax tree and the facts the planners take of it. An error of
// the Markdown engine is returned, never a document read as holding nothing.
func readMarkdownSyntax(text string) (*markdownSyntax, error) {
	root, err := pmdoc.ReadSyntax(text)
	if err != nil {
		return nil, fmt.Errorf("read the syntax of a document: %w", err)
	}
	s := &markdownSyntax{text: text, root: root, plain: make([]bool, len(text)), content: make([]bool, len(text))}
	var rendered strings.Builder
	var walk func(node *pmdoc.SyntaxNode, inDirective bool)
	walk = func(node *pmdoc.SyntaxNode, inDirective bool) {
		switch node.Type {
		case "yaml", "html", "definition":
			return
		case "code":
			if node.Value != nil {
				rendered.WriteString(strings.ReplaceAll(*node.Value, "\n", " "))
				rendered.WriteByte(' ')
			}
			return
		case "containerDirective", "leafDirective", "footnoteDefinition":
			inDirective = true
		case "paragraph", "heading", "tableCell":
			s.readTextblock(node, inDirective, &rendered)
			return
		}
		for index := range node.Children {
			walk(&node.Children[index], inDirective)
		}
	}
	walk(root, false)
	s.rendered = rendered.String()
	return s, nil
}

// readTextblock records block's text in rendered and, outside a container directive, its content
// and plain bytes.
func (s *markdownSyntax) readTextblock(block *pmdoc.SyntaxNode, inDirective bool, rendered *strings.Builder) {
	for index := range block.Children {
		child := &block.Children[index]
		writeInlineText(child, rendered)
		if inDirective || child.From < 0 || child.To > len(s.text) {
			continue
		}
		if child.Type != "text" || child.Value == nil {
			for at := child.From; at < child.To; at++ {
				s.content[at] = true
			}
			continue
		}
		alignValue(s.text, child.From, child.To, *child.Value, func(at int) {
			s.content[at] = true
			s.plain[at] = s.text[at] != '\t' && strings.IndexByte(inlineSyntax, s.text[at]) < 0 &&
				!(s.text[at] == '!' && at+1 < len(s.text) && s.text[at+1] == '[')
		})
	}
	rendered.WriteByte(' ')
}

// writeInlineText writes node's text as Dispatch's find reads it: a text node's characters and a
// code span's, a break and a soft break as a space, and the text of a mark or a link inside it.
func writeInlineText(node *pmdoc.SyntaxNode, rendered *strings.Builder) {
	switch node.Type {
	case "text", "inlineCode":
		if node.Value != nil {
			rendered.WriteString(strings.ReplaceAll(*node.Value, "\n", " "))
		}
	case "break":
		rendered.WriteByte(' ')
	case "html", "image", "imageReference", "footnoteReference":
	default:
		for index := range node.Children {
			writeInlineText(&node.Children[index], rendered)
		}
	}
}

// alignValue calls mark with the offset of each byte of text[from:to) that writes a character of
// value as it is: each character of value is the next byte of the source equal to it, and a source
// byte equal to none - a container's marker or indentation on a later line, an escape's backslash,
// the rest of an entity, the spaces the parser drops at a line's ends - is skipped.
func alignValue(text string, from, to int, value string, mark func(at int)) {
	next := 0
	for at := from; at < to && next < len(value); at++ {
		if text[at] == value[next] {
			mark(at)
			next++
		}
	}
}

// topLevelBlockAt is the top-level block of the document that starts at byte at, and false where
// none does.
func (s *markdownSyntax) topLevelBlockAt(at int) (*pmdoc.SyntaxNode, bool) {
	for index := range s.root.Children {
		if child := &s.root.Children[index]; child.From == at {
			return child, true
		}
	}
	return nil, false
}

// holdsDirective says whether the document holds a directive anywhere.
func (s *markdownSyntax) holdsDirective() bool {
	held := false
	pmdoc.WalkSyntax(s.root, func(node *pmdoc.SyntaxNode) bool {
		held = held || node.Type == "containerDirective" || node.Type == "leafDirective"
		return !held
	})
	return held
}

// endsWithList says whether the document's last top-level block is a list.
func (s *markdownSyntax) endsWithList() bool {
	return len(s.root.Children) > 0 && s.root.Children[len(s.root.Children)-1].Type == "list"
}

// askOpener is the opening line of a typed block of a type that waits on a person, an ask, as the
// parser places it: from its first colon to end, the end of its line less the whitespace after it,
// and its type, attributes and id as pmdoc reads that line (pmdoc.ParseTypedDirectiveOpen).
type askOpener struct {
	from, end int
	kind      string
	attrs     pmdoc.BlockValues
	id        string
}

// askOpeners is the opener of every container directive of the document, wherever it stands, that
// opens a typed block waiting on a person (pmdoc.TypeWaitsOnPerson), in document order.
func (s *markdownSyntax) askOpeners() []askOpener {
	var openers []askOpener
	pmdoc.WalkSyntax(s.root, func(node *pmdoc.SyntaxNode) bool {
		if node.Type != "containerDirective" || node.From < 0 || node.From >= len(s.text) {
			return true
		}
		end := node.From + len(strings.TrimRight(s.text[node.From:lineEnd(s.text, node.From)], " \t\r"))
		kind, attrs, ok := pmdoc.ParseTypedDirectiveOpen(s.text[node.From:end])
		if ok && pmdoc.TypeWaitsOnPerson(kind) {
			id, _ := attrs[pmdoc.BlockIDAttr].(string)
			openers = append(openers, askOpener{from: node.From, end: end, kind: kind, attrs: attrs, id: id})
		}
		return true
	})
	return openers
}

// lineEnd is the offset of the line feed ending the line that holds byte at, or len(text).
func lineEnd(text string, at int) int {
	if end := strings.IndexByte(text[at:], '\n'); end >= 0 {
		return at + end
	}
	return len(text)
}

// renderedText is markdown's text as Dispatch's find matches it, without the space after its last
// block: what a quote written as markdown reads as.
func renderedText(markdown string) (string, error) {
	s, err := markdownSyntaxOf(markdown)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s.rendered), nil
}

// syntaxCacheSize is how many documents' syntax markdownSyntaxOf keeps: a planner asks about the
// one document an anchor or an edit is on many times in a row, and each read of a large document is
// a parse in V8.
const syntaxCacheSize = 8

// syntaxCache is the syntax of the documents markdownSyntaxOf read last, oldest first.
var syntaxCache struct {
	sync.Mutex
	read []*markdownSyntax
}

// markdownSyntaxOf is readMarkdownSyntax of text, answered from the syntax of the last documents
// read where text is one of them. A read never changes, so a kept one is the read itself.
func markdownSyntaxOf(text string) (*markdownSyntax, error) {
	syntaxCache.Lock()
	for _, kept := range syntaxCache.read {
		if kept.text == text {
			syntaxCache.Unlock()
			return kept, nil
		}
	}
	syntaxCache.Unlock()
	s, err := readMarkdownSyntax(text)
	if err != nil {
		return nil, err
	}
	syntaxCache.Lock()
	defer syntaxCache.Unlock()
	if len(syntaxCache.read) == syntaxCacheSize {
		syntaxCache.read = syntaxCache.read[1:]
	}
	syntaxCache.read = append(syntaxCache.read, s)
	return s, nil
}

// writtenParagraph is text as Dispatch writes a paragraph holding it as its one text node, through
// pmdoc's writer, without the line feed after it.
func writtenParagraph(text string) (string, error) {
	written, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}},
	}})
	if err != nil {
		return "", fmt.Errorf("write a paragraph: %w", err)
	}
	return strings.TrimRight(written, "\n"), nil
}
