package text

import (
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	markdowntext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// BoundedReferenceDefinitions is Goldmark's reference definition reader, limited to the first
// 1,024 lines of a paragraph. Goldmark copies the remaining lines for every definition it removes,
// so running it on a paragraph of consecutive definitions without the bound is quadratic.
func BoundedReferenceDefinitions() util.PrioritizedValue {
	return util.Prioritized(boundedReferenceDefinitions{}, 100)
}

type boundedReferenceDefinitions struct{}

func (boundedReferenceDefinitions) Transform(node *ast.Paragraph, reader markdowntext.Reader, pc parser.Context) {
	const maxReferenceLines = 1_024
	lines := node.Lines()
	transform := parser.LinkReferenceParagraphTransformer
	if lines.Len() <= maxReferenceLines {
		transform.Transform(node, reader, pc)
		return
	}
	parent, next := node.Parent(), node.NextSibling()
	rest := lines.Sliced(maxReferenceLines, lines.Len())
	head := markdowntext.NewSegments()
	head.AppendAll(lines.Sliced(0, maxReferenceLines))
	node.SetLines(head)
	transform.Transform(node, reader, pc)
	if node.Parent() == nil {
		// The first lines were all definitions. The remaining lines still form a paragraph.
		node = ast.NewParagraph()
		node.SetLines(markdowntext.NewSegments())
		if next != nil {
			parent.InsertBefore(parent, next, node)
		} else {
			parent.AppendChild(parent, node)
		}
	}
	node.Lines().AppendAll(rest)
}

type pickerReferenceImage struct {
	opener, closer int // the opening ! and the ] ending the alt text
	resolved       bool
}

// suppressReferenceImageMentions asks Goldmark to resolve only the image labels the code-aware
// bracket scan found around picker links. The block parser reads definitions in their real
// context, but the inline parser need not parse other brackets or build their nested links.
func suppressReferenceImageMentions(body string, refs []Located, images []pickerReferenceImage) {
	if len(images) == 0 || !strings.Contains(body, "]:") {
		return
	}
	unmarked, mark := WithoutLeadingMark(body)
	at := make(map[int]*pickerReferenceImage, 2*len(images))
	for i := range images {
		image := &images[i]
		at[image.opener-mark] = image
		at[image.closer-mark] = image
	}
	context := parser.NewContext()
	context.Set(pickerImageProbeKey, pickerImageProbe{at: at, mark: mark})
	pickerImageReader.Parse(markdowntext.NewReader([]byte(unmarked)), parser.WithContext(context))

	// The bracket scan records closing order. Reading backward visits an outer image before its
	// nested images, so each reference is visited at most once even with overlapping labels.
	next := len(refs) - 1
	for _, image := range slices.Backward(images) {
		if !image.resolved {
			continue
		}
		for next >= 0 && refs[next].Offset >= image.closer {
			next--
		}
		for next >= 0 && refs[next].Offset > image.opener {
			refs[next].PersonMention = false
			next--
		}
	}
}

type pickerImageProbe struct {
	at   map[int]*pickerReferenceImage
	mark int
}

var pickerImageProbeKey = parser.NewContextKey()

var pickerImageReader = parser.NewParser(
	parser.WithBlockParsers(parser.DefaultBlockParsers()...),
	// Dispatch displays footnote definitions as footnotes, not as image references.
	parser.WithBlockParsers(util.Prioritized(extension.NewFootnoteBlockParser(), 999)),
	parser.WithInlineParsers(util.Prioritized(pickerImageLinkParser{}, 200)),
	parser.WithParagraphTransformers(BoundedReferenceDefinitions()),
)

var pickerImageLink = parser.NewLinkParser()

type pickerImageLinkParser struct{}

func (pickerImageLinkParser) Trigger() []byte { return []byte{'!', ']'} }

func (pickerImageLinkParser) Parse(parent ast.Node, reader markdowntext.Reader, pc parser.Context) ast.Node {
	_, position := reader.Position()
	probe := pc.Get(pickerImageProbeKey).(pickerImageProbe)
	candidate := probe.at[position.Start]
	if candidate == nil {
		return nil
	}
	node := pickerImageLink.Parse(parent, reader, pc)
	if image, ok := node.(*ast.Image); ok && image.Reference != nil && image.Pos()+probe.mark == candidate.opener {
		candidate.resolved = true
	}
	return node
}

func (pickerImageLinkParser) CloseBlock(parent ast.Node, reader markdowntext.Reader, pc parser.Context) {
	pickerImageLink.(parser.CloseBlocker).CloseBlock(parent, reader, pc)
}
