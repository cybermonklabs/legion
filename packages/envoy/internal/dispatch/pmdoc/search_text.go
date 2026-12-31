package pmdoc

import (
	"log/slog"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	gmtext "github.com/yuin/goldmark/text"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// SearchTextOutsideLinkAddresses projects Markdown with link-address digits masked.
// A bar replaces removed syntax so PostgreSQL cannot turn separated text into an HTML tag.
// Display refusals use the page's literal fallback and are logged without source text.
func SearchTextOutsideLinkAddresses(markdown string) (projected string, err error) {
	defer recoverPanic(&projected, &err, "projecting search text")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := nulAsReplacement(lineending.ToLF(unmarked))
	read := searchTextRead{source: source}
	read.out.Grow(len(source))
	displayDocument(source, DisplayLatest, &read)
	read.copyTo(len(source))
	if read.fallback {
		slog.Warn("pmdoc: search text used the display reader's literal fallback")
	}
	return searchTextWithMaskedAddresses(read.out.String()), nil
}

type searchTextRead struct {
	source   string
	out      strings.Builder
	body     int
	copied   int
	stop     int
	blocks   map[int]ast.Node
	fallback bool
}

func (read *searchTextRead) spans(body int, _ []textRange) {
	read.body = body
	read.keep([]byte(read.source[:body]), 0, body)
	read.copied = body
}

func (read *searchTextRead) parsed(root ast.Node, _ []byte, _ int) {
	read.blocks = make(map[int]ast.Node)
	var definitions []*ast.LinkReferenceDefinition
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok {
			definitions = append(definitions, definition)
			return ast.WalkSkipChildren, nil
		}
		if node.Type() == ast.TypeBlock && !convertedBlocks[node.Kind()] {
			read.blocks[max(sourceStart(node), 0)] = node
		}
		return ast.WalkContinue, nil
	})
	for _, definition := range definitions {
		definition.Parent().RemoveChild(definition.Parent(), definition)
	}
}

func (read *searchTextRead) drawn(root ast.Node, source []byte, offset int) {
	base := read.body + offset
	read.copyTo(base)
	segment := func(part gmtext.Segment) {
		read.keep(part.Value(source), base+part.Start, base+part.Stop)
	}
	lines := func(parts *gmtext.Segments) {
		for index := range parts.Len() {
			segment(parts.At(index))
		}
	}
	display := func(node ast.Node, value string) {
		if original, ok := read.blocks[node.Pos()]; ok {
			lines(original.Lines())
			if html, ok := original.(*ast.HTMLBlock); ok && html.HasClosure() {
				segment(html.ClosureLine)
			}
			return
		}
		start := node.Pos()
		if start >= 0 && start+len(value) <= len(source) && string(source[start:start+len(value)]) == value {
			read.keep([]byte(value), base+start, base+start+len(value))
			return
		}
		read.keep([]byte(value), -1, -1)
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch current := node.(type) {
		case *ast.Text:
			segment(current.Segment)
		case *ast.String:
			read.keep(current.Value, -1, -1)
		case *ast.AutoLink:
			start := current.Pos()
			stop := start + len(current.Label(source))
			if source[start] == '<' {
				stop += 2
			}
			read.keep([]byte(searchMaskedAddress(string(source[start:stop]))), base+start, base+stop)
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines(current.Lines())
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			lines(current.Segments)
			return ast.WalkSkipChildren, nil
		case *displayText:
			display(current, current.text)
			return ast.WalkSkipChildren, nil
		case *displayHTML:
			display(current, current.value)
			return ast.WalkSkipChildren, nil
		case *typedDirective:
			opening := displayOpeningLine(current, source)
			start := startOf(current)
			read.keep([]byte(opening), base+start, base+start+len(opening))
		case *extensionast.Footnote:
			read.keep(current.Ref, -1, -1)
		case *extensionast.FootnoteLink:
			if label, ok := current.AttributeString(string(referenceLabelAttr)); ok {
				read.keep([]byte(label.(string)), -1, -1)
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	read.copied = base + len(source)
}

func (read *searchTextRead) keep(value []byte, start, stop int) {
	if len(value) == 0 {
		return
	}
	positioned := start >= 0 && stop >= start && stop <= len(read.source)
	if read.out.Len() > 0 {
		if positioned && read.stop >= 0 && start >= read.stop && strings.TrimSpace(read.source[read.stop:start]) == "" {
			read.out.WriteString(read.source[read.stop:start])
		} else {
			read.out.WriteString(" | ")
		}
	}
	read.out.Write(value)
	read.stop = -1
	if positioned {
		read.stop = stop
	}
}

func (read *searchTextRead) copyTo(stop int) {
	if read.copied < stop {
		read.keep([]byte(read.source[read.copied:stop]), read.copied, stop)
		read.fallback = true
	}
}

func (read *searchTextRead) literal() {
	read.body, read.copied, read.stop = 0, 0, 0
	read.out.Reset()
	read.fallback = true
}

var searchAddressPrefix = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|mailto:|www\.)`)

func searchTextWithMaskedAddresses(value string) string {
	var out strings.Builder
	out.Grow(len(value))
	for {
		prefix := searchAddressPrefix.FindStringIndex(value)
		if prefix == nil {
			out.WriteString(value)
			return out.String()
		}
		out.WriteString(value[:prefix[0]])
		end := prefix[1] + searchAddressEnd(value[prefix[1]:])
		out.WriteString(searchMaskedAddress(value[prefix[0]:end]))
		value = value[end:]
		if len(value) > 0 && strings.ContainsRune(")]}|`", rune(value[0])) {
			out.WriteByte(' ')
		}
	}
}

func searchMaskedAddress(value string) string {
	return strings.Map(func(char rune) rune {
		if char >= '0' && char <= '9' {
			return 'x'
		}
		return char
	}, value)
}

func searchAddressEnd(rest string) int {
	var open [3]int
	for at, char := range rest {
		opener, closer := strings.IndexRune("([{", char), strings.IndexRune(")]}", char)
		switch {
		case opener >= 0:
			open[opener]++
		case closer >= 0 && open[closer] > 0:
			open[closer]--
		case closer >= 0 || unicode.IsSpace(char) || strings.ContainsRune("\"'`<>|", char):
			return at
		}
	}
	return len(rest)
}
