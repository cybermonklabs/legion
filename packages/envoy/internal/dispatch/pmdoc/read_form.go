package pmdoc

// readForm is the tree that a read of node's Markdown makes, with the ids that node has. It shares no node with
// node. The empty paragraphs that Markdown does not write stay under a document, so that the layout of its
// rendering holds for both. It answers false where only a read of the text can say what the read makes.
func readForm(node *Node) (*Node, bool) {
	attrs, ok := attrsAsRead(node)
	if !ok {
		return nil, false
	}
	form := &Node{Type: node.Type, Attrs: attrs, Text: node.Text, Children: make([]*Node, 0, len(node.Children))}
	if form.Marks, ok = marksAsRead(node.Marks); !ok {
		return nil, false
	}
	for index, child := range node.Children {
		if child.Type == "text" && child.Text == "" || node.Type != "doc" && !isWritten(node, index) {
			continue
		}
		read, ok := readForm(child)
		if !ok {
			return nil, false
		}
		form.Children = append(form.Children, read)
	}
	return form, len(form.Children) > 0 || len(node.Children) == 0 || isTextblock(node.Type) || node.Type == "code_block"
}

func attrsAsRead(node *Node) (Attrs, bool) {
	if typ, typed := typedBlock(node.Type); typed {
		return typedAttrsAsRead(node, typ)
	}
	read := Attrs{BlockID: node.Attrs.BlockID}
	if len(node.Attrs.Block)+len(node.Attrs.carried) > 0 {
		return Attrs{}, false
	}
	switch held := node.Attrs.Core.(type) {
	case nil:
	case HeadingAttrs:
		read.Core = HeadingAttrs{Level: held.Level, ID: Some("")}
	case CodeBlockAttrs:
		read.Core = CodeBlockAttrs{Language: someOrNull(held.Language)}
	case BulletListAttrs:
		read.Core = held
	case OrderedListAttrs:
		read.Core = held
	case ListItemAttrs:
		item := tightListItemCore
		if checked, task := held.Checked.Get(); task {
			item.Checked = Some(checked)
		}
		item.Spread = Null[bool]()
		if spread, written := held.Spread.Get(); written {
			item.Spread = Some(spread)
		}
		read.Core = item
	case TableCellAttrs:
		alignment := Null[string]()
		if held, set := held.Alignment.Get(); set && writesAlignment(held) {
			alignment = Some(held)
		}
		read.Core = tableCellAttrs(alignment).Core
	case FootnoteAttrs:
		read.Core = held
	case ImageAttrs:
		image := ImageAttrs{Src: Some(held.Src.Value()), Alt: Some(held.Alt.Value()), Title: someOrNull(held.Title)}
		if link, linked := held.Link.Get(); linked {
			image.Link = Some(link)
		}
		if title := held.LinkTitle.Value(); title != "" {
			image.LinkTitle = Some(title)
		}
		read.Core = image
	case HardbreakAttrs:
		read.Core = HardbreakAttrs{IsInline: Some(false)}
	case HTMLAttrs:
		read.Core = held
	default:
		return Attrs{}, false
	}
	return read, true
}

func someOrNull(held Attr[string]) Attr[string] {
	if held.Value() == "" {
		return Null[string]()
	}
	return Some(held.Value())
}

func typedAttrsAsRead(node *Node, typ BlockTypeSchema) (Attrs, bool) {
	attrs, _, err := renderTypedAttributes(node, typ)
	if err != nil {
		return Attrs{}, false
	}
	name, written, ok := ParseTypedDirectiveOpen(":::" + node.Type + "{" + attrs + "}")
	if !ok || name != node.Type {
		return Attrs{}, false
	}
	directive := &typedDirective{Name: name, Attrs: written, Closed: true, written: true}
	err = typedDirectiveRefusal(directive)
	return directive.values, err == nil
}

func marksAsRead(marks []Mark) ([]Mark, bool) {
	if len(marks) == 0 {
		return nil, true
	}
	read := make([]Mark, len(marks))
	for index, mark := range marks {
		if len(mark.Attrs.carried) > 0 {
			return nil, false
		}
		read[index] = Mark{Type: mark.Type}
		switch held := mark.Attrs.Core.(type) {
		case nil:
		case StrongAttrs:
			read[index].Attrs.Core = StrongAttrs{Marker: Some("*")}
		case EmphasisAttrs:
			read[index].Attrs.Core = EmphasisAttrs{Marker: Some("*")}
		case LinkAttrs:
			read[index].Attrs.Core = LinkAttrs{Href: Some(held.Href.Value()), Title: someOrNull(held.Title)}
		default:
			return nil, false
		}
	}
	sortMarks(read)
	return read, true
}

func withoutUntypedIDs(node *Node) *Node {
	out := cloneNode(node)
	Walk(out, func(block *Node) bool {
		if !IsTypedBlock(block.Type) {
			block.Attrs.BlockID = Attr[string]{}
		}
		return true
	})
	return out
}
