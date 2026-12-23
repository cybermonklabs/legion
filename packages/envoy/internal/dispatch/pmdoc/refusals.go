package pmdoc

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

func refuseBlocks(root ast.Node, source []byte, firstLine int) error {
	htmlFlow := htmlFlowLines(root)
	return ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if err := blockRefusal(node, source, firstLine, htmlFlow); err != nil {
			return ast.WalkStop, err
		}
		switch node.(type) {
		case *ast.Paragraph, *ast.TextBlock, *ast.Heading, *extensionast.TableCell:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
}

func blockRefusal(node ast.Node, source []byte, firstLine int, htmlFlow map[int]ast.HTMLBlockType) error {
	refuse := func(reason string) error { return fmt.Errorf("%w: %s", ErrSchema, reason) }
	switch current := node.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		if reason, ok := paragraphDirectiveReason(current.Lines(), source, firstLine); ok {
			return refuse(reason)
		}
		if err := htmlFlowRefusal(current, htmlFlow, source, firstLine); err != nil {
			return err
		}
	case *ast.Heading:
		if err := htmlFlowRefusal(current, htmlFlow, source, firstLine); err != nil {
			return err
		}
		if _, underlined := current.Attribute(underlinedTextAttr); underlined {
			return refuse("a lone - under a table that text stands before in its paragraph, which the browser editor's parser reads as an empty list item after the table, and goldmark as the underline of a heading holding that text")
		}
	case *ast.FencedCodeBlock:
		// A document's read decodes the language (languagesDecoded); Parse and the readers of a
		// body, which keep goldmark's reading, refuse one the decoding would change.
		if !languagesDecoded(current) && languageDecodes(current.Language(source)) {
			return refuse("a code block whose language holds a backslash escape or a character reference, which the browser editor's parser decodes and goldmark keeps as written")
		}
	case *ast.CodeBlock:
		if current.Lines().Len() <= 1 {
			return nil
		}
		switch heldOpenBy(current).(type) {
		case *ast.List:
			return refuse("an indented code block right after a list, which the browser editor's parser splits after its first line")
		case *ast.Blockquote:
			return refuse("an indented code block right after a quote, which the browser editor's parser splits after its first line")
		}
	case *ast.HTMLBlock:
		// Proof's doc accepts blocks only, while html is an inline atom: a document's read takes the
		// block as the browser editor reads it, a paragraph holding that atom (blocksOfHTMLRead),
		// where that editor reads the same block so (browserReadsBlockOfHTML).
		if blocksOfHTMLRead(current) && browserReadsBlockOfHTML(current, source) {
			return nil
		}
		return ErrBlockHTML
	case *extensionast.Footnote:
		if _, nested := ancestor[*extensionast.Footnote](current); nested {
			return refuse("a footnote definition inside another footnote definition, where the browser editor reads a line of = or - continuing the inner one's paragraph as a heading's underline")
		}
		if bytes.ContainsAny(current.Ref, " \t") {
			return refuse("a footnote definition whose label holds whitespace, which the browser editor's parser reads as a paragraph")
		}
		if err := typedDefinitionRefusal(current); err != nil {
			return err
		}
	case *typedDirective:
		return typedDirectiveRefusal(current)
	case *unsupportedDirective:
		return refuse(current.Reason)
	case *extensionast.Table:
		if _, lazy := current.Attribute(lazyRowAttr); lazy {
			return refuse("a table a line continuing its container lazily would be a row of, which the browser editor's parser reads as ending the table and the container")
		}
		if _, block := current.Attribute(blockRowAttr); block {
			return refuse("a table a line opening another block would be a row of - a list item that cannot interrupt a paragraph, or indented code - which the browser editor's parser reads as that block after the table")
		}
		if value, wide := current.Attribute(wideRowAttr); wide {
			row := value.(wideRow)
			row.firstBlock = current.PreviousSibling() == nil && current.Parent().Kind() == ast.KindDocument
			return fmt.Errorf("%w: %w", ErrSchema, row)
		}
	default:
		if node.Type() == ast.TypeBlock && !convertedBlocks[node.Kind()] {
			return refuse("unsupported markdown block " + node.Kind().String())
		}
	}
	return nil
}

func languageDecodes[T string | []byte](language T) bool {
	return !nothingToDecode(language) && decodeMarkdownText([]byte(language)) != string(language)
}

// convertedBlocks are the block kinds conversion converts: parseBlock's, and the rows and cells
// parseTable converts. blockRefusal refuses every other block - a link reference definition among
// them in Parse and the other reads without the write option, since the write parse removes
// definitions after resolving their uses (lines.go, removeLinkReferenceDefinitions) - so a block
// conversion meets outside this set is this package's bug (parseBlock).
var convertedBlocks = map[ast.NodeKind]bool{
	ast.KindDocument:             true,
	ast.KindParagraph:            true,
	ast.KindTextBlock:            true,
	ast.KindHeading:              true,
	ast.KindBlockquote:           true,
	ast.KindList:                 true,
	ast.KindListItem:             true,
	ast.KindFencedCodeBlock:      true,
	ast.KindCodeBlock:            true,
	ast.KindThematicBreak:        true,
	extensionast.KindFootnote:    true,
	kindTypedDirective:           true,
	extensionast.KindTable:       true,
	extensionast.KindTableHeader: true,
	extensionast.KindTableRow:    true,
	extensionast.KindTableCell:   true,
}

const (
	typedDefinitionInItem       = "a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise"
	typedDefinitionHoldingBlock = "a footnote definition inside a typed block holding a block other than a paragraph: the browser editor reads a list there with other spacing, and the definition's other blocks are refused with it until they are shown to read alike"
)

func typedDefinitionRefusal(definition *extensionast.Footnote) error {
	if _, typed := ancestor[*typedDirective](definition); !typed {
		return nil
	}
	if _, item := ancestor[*ast.ListItem](definition); item {
		return fmt.Errorf("%w: %s", ErrSchema, typedDefinitionInItem)
	}
	for child := definition.FirstChild(); child != nil; child = child.NextSibling() {
		if _, paragraph := child.(*ast.Paragraph); !paragraph {
			return fmt.Errorf("%w: %s", ErrSchema, typedDefinitionHoldingBlock)
		}
	}
	return nil
}

func typedDirectiveRefusal(directive *typedDirective) error {
	if !directive.Closed && directive.Parent().Kind() == ast.KindDocument {
		return fmt.Errorf("%w: typed block %q is unclosed at document level", ErrSchema, directive.Name)
	}
	if _, lazy := directive.Attribute(lazyTypedParagraphAttr); lazy {
		return fmt.Errorf("%w: typed block %q holds a line continuing a paragraph in a typed block from outside the block's container, which the browser editor's parser reads as ending the typed block", ErrSchema, directive.Name)
	}
	typ, ok := typedBlock(directive.Name)
	if !ok {
		return unknownElement(fmt.Errorf("%w: unknown typed block %q (known types: %s)", ErrSchema, directive.Name, strings.Join(typedBlockNames(), ", ")), directive.Name)
	}
	if err := undeclaredAttributes(directive.Name, directive.Attrs, typ.Attributes); err != nil {
		return err
	}
	values := Attrs{Block: defaultAttributes(typ)}
	for name, raw := range directive.Attrs {
		if name == BlockIDAttr {
			values.BlockID = Some(raw.(string))
			continue
		}
		definition := typ.Attributes.Get(name)
		if !definition.InMarkdown() {
			continue
		}
		read := parseStoredTypedAttributeValue
		switch {
		case !directive.written || definition.Kind != BlockAttributeMinutes:
		case bridgesMinutes(Element{Kind: AttributeElement, Block: directive.Name, Name: name}):
			read = parseUncreatedMinutesAttribute
		default:
			read = parseTypedAttributeValue
		}
		value, err := read(directive.Name, name, definition, raw)
		if err != nil {
			return fmt.Errorf("%w: typed block %q attribute %q: %w", ErrSchema, directive.Name, name, err)
		}
		values.Block[name] = value
	}
	directive.values = values
	return nil
}
