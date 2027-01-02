package pmdoc

import (
	"maps"
	"strings"

	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

type outsideFootnotes struct {
	byKey  map[string]*extensionast.Footnote
	labels map[int]string
}

var outsideFootnotesKey = parser.NewContextKey()

const firstOutsideFootnote = 1 << 30

func (form PieceForm) outside(markdown string) *outsideFootnotes {
	if len(form.Footnotes) == 0 || !strings.Contains(markdown, "[^") {
		return nil
	}
	outside := &outsideFootnotes{
		byKey:  make(map[string]*extensionast.Footnote, len(form.Footnotes)),
		labels: make(map[int]string, len(form.Footnotes)),
	}
	for _, label := range form.Footnotes {
		key := FootnoteLabelKey(label)
		if outside.byKey[key] != nil {
			continue
		}
		written := escapeFootnoteLabel(label)
		definition := extensionast.NewFootnote([]byte(written))
		definition.Index = firstOutsideFootnote + len(outside.byKey)
		outside.byKey[key], outside.labels[definition.Index] = definition, written
	}
	return outside
}

func outsideFootnotesOf(pc parser.Context) *outsideFootnotes {
	outside, _ := pc.Get(outsideFootnotesKey).(*outsideFootnotes)
	return outside
}

func (o *outsideFootnotes) named(label string) *extensionast.Footnote {
	if o == nil {
		return nil
	}
	return o.byKey[FootnoteLabelKey(decodeMarkdownText([]byte(label)))]
}

func (o *outsideFootnotes) with(labels map[int]string) map[int]string {
	if o != nil {
		maps.Copy(labels, o.labels)
	}
	return labels
}
