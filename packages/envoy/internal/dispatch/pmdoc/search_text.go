package pmdoc

import (
	"log/slog"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// SearchTextOutsideLinkAddresses projects raw Markdown text outside link addresses,
// separating formatting and block boundaries for PostgreSQL's number-word parser.
// Display refusals use the page's literal fallback and are logged without source text.
func SearchTextOutsideLinkAddresses(markdown string) (projected string, err error) {
	defer recoverPanic(&projected, &err, "projecting search text")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := nulAsReplacement(lineending.ToLF(unmarked))
	var read searchTextRead
	displayDocument(source, DisplayLatest, &read)
	var out strings.Builder
	out.Grow(len(source))
	at := 0
	if read.body > 0 {
		out.WriteString(source[:read.body])
		out.WriteByte(' ')
		at = read.body
	}
	for _, part := range read.parts {
		if at < part.start {
			out.WriteString(source[at:part.start])
			out.WriteByte(' ')
			read.fallback = true
		}
		out.WriteString(part.text)
		at = part.stop
	}
	if at < len(source) {
		out.WriteString(source[at:])
		read.fallback = true
	}
	if read.fallback {
		slog.Warn("pmdoc: search text used the display reader's literal fallback")
	}
	return searchTextWithoutAddresses(out.String()), nil
}

type searchTextPart struct {
	start, stop int
	text        string
}

type searchTextRead struct {
	unvisitedDisplay
	body     int
	parts    []searchTextPart
	fallback bool
}

func (read *searchTextRead) spans(body int, _ []textRange) {
	read.body = body
}

func (*searchTextRead) parsed(root ast.Node, _ []byte, _ int) {
	var definitions []*ast.LinkReferenceDefinition
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok && entering {
			definitions = append(definitions, definition)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	for _, definition := range definitions {
		definition.Parent().RemoveChild(definition.Parent(), definition)
	}
}

func (read *searchTextRead) drawn(root ast.Node, source []byte, offset int) {
	var out strings.Builder
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch current := node.(type) {
		case *ast.Text:
			if entering {
				out.Write(current.Segment.Value(source))
				if current.SoftLineBreak() || current.HardLineBreak() {
					out.WriteByte(' ')
				}
			}
		case *ast.String:
			if entering {
				out.Write(current.Value)
			}
		case *ast.AutoLink:
			out.WriteByte(' ')
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			if entering {
				out.WriteByte(' ')
				out.WriteString(segmentsText(current.Lines(), source))
				out.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if entering {
				out.WriteByte(' ')
				out.WriteString(segmentsText(current.Segments, source))
				out.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		case *displayText:
			if entering {
				out.WriteByte(' ')
				out.WriteString(current.text)
				out.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		case *displayHTML:
			if entering {
				out.WriteByte(' ')
				out.WriteString(current.value)
				out.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		case *typedDirective:
			out.WriteByte(' ')
			if entering {
				out.WriteString(displayOpeningLine(current, source))
				out.WriteByte(' ')
			}
		case *extensionast.Footnote:
			out.WriteByte(' ')
			if entering {
				out.Write(current.Ref)
				out.WriteByte(' ')
			}
		case *extensionast.FootnoteLink:
			if entering {
				if label, ok := current.AttributeString(string(referenceLabelAttr)); ok {
					out.WriteByte(' ')
					out.WriteString(label.(string))
					out.WriteByte(' ')
				}
			}
			return ast.WalkSkipChildren, nil
		default:
			out.WriteByte(' ')
		}
		return ast.WalkContinue, nil
	})
	read.parts = append(read.parts, searchTextPart{
		start: read.body + offset, stop: read.body + offset + len(source), text: out.String(),
	})
}

func (read *searchTextRead) literal() {
	read.body, read.parts, read.fallback = 0, nil, true
}

var searchAbsoluteAddress = regexp.MustCompile("(?i)(?:[a-z][a-z0-9+.-]*://(?:\\[[0-9a-f:.]+\\])?|mailto:|www\\.)[^\\t\\n\\f\\r \\p{Z}<>\"'`\\[\\]|]+")

func searchTextWithoutAddresses(value string) string {
	return searchAbsoluteAddress.ReplaceAllString(value, " ")
}
