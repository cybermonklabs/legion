package pmdoc

import (
	"bytes"
	"errors"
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
		if languageDecodes(current.Language(source)) {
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
		err := typedDirectiveRefusal(current)
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrBlockPointer) {
			err = fmt.Errorf("line %d: %w", firstLine+bytes.Count(source[:current.opener], []byte("\n")), err)
		}
		id, _ := current.Attrs[BlockIDAttr].(string)
		return &BlockFault{Block: id, Err: err}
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

func withTypedContentLocation(err error, root ast.Node, source []byte, firstLine int) error {
	var contents *typedParagraphsError
	if !errors.As(err, &contents) {
		return err
	}
	located := ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		directive, ok := node.(*typedDirective)
		if !entering || !ok || directive.converted != contents.block {
			return ast.WalkContinue, nil
		}
		child := directive.FirstChild()
		for child != nil && isParagraph(child) {
			child = child.NextSibling()
		}
		if code, ok := child.(*ast.CodeBlock); ok && code.Lines().Len() > 0 {
			line := firstLine + bytes.Count(source[:code.Lines().At(0).Start], []byte("\n"))
			return ast.WalkStop, fmt.Errorf("line %d: indented code block: %w", line, err)
		}
		return ast.WalkStop, nil
	})
	if located != nil {
		return located
	}
	return err
}
