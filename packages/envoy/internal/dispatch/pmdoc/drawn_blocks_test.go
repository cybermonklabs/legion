package pmdoc

func heading(level int, text string) *Node {
	node := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(level))}}}
	if text != "" {
		node.Children = []*Node{{Type: "text", Text: text}}
	}
	return node
}

func blockquote(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }

func codeBlock(language, text string) *Node {
	return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{{Type: "text", Text: text}}}
}

func linkMark(href string, title Attr[string]) Mark {
	return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}}
}

func strongMark() Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
}

func emphasisMark() Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
}

func codeMark() Mark { return Mark{Type: "inlineCode"} }

func linkedParagraph(before, text, href, title, after string) *Node {
	return synthParagraph(synthText(before), synthText(text, linkMark(href, Some(title))), synthText(after))
}

func runs(text string, marks ...Mark) []*Node { return []*Node{synthText(text, marks...)} }

func joinedRuns(separator string, parts ...[]*Node) []*Node {
	var joined []*Node
	add := func(run *Node) {
		if last := len(joined) - 1; last >= 0 && marksEqual(joined[last].Marks, run.Marks) {
			joined[last].Text += run.Text
			return
		}
		joined = append(joined, synthText(run.Text, run.Marks...))
	}
	for at, part := range parts {
		if at > 0 && separator != "" {
			add(synthText(separator))
		}
		for _, run := range part {
			add(run)
		}
	}
	return joined
}

func table(rows ...[]string) *Node {
	drawn := make([][][]*Node, len(rows))
	for at, texts := range rows {
		for _, text := range texts {
			drawn[at] = append(drawn[at], paragraph(text).Children)
		}
	}
	return tableOfRuns(drawn...)
}

func tableOfRuns(rows ...[][]*Node) *Node {
	drawn := &Node{Type: "table"}
	for at, cells := range rows {
		row, kind := &Node{Type: "table_row"}, "table_cell"
		if at == 0 {
			row.Type, kind = "table_header_row", "table_header"
		}
		for _, cell := range cells {
			row.Children = append(row.Children, &Node{
				Type:     kind,
				Attrs:    Attrs{Core: TableCellAttrs{Colspan: Some(1.0), Rowspan: Some(1.0), Colwidth: Null[[]float64](), Alignment: Null[string]()}},
				Children: []*Node{synthParagraph(cell...)},
			})
		}
		drawn.Children = append(drawn.Children, row)
	}
	if len(rows) == 1 {
		drawn.Children = append(drawn.Children, &Node{Type: "table_row"})
	}
	return drawn
}

func bulletListAsRead(apart bool, items ...[]*Node) *Node {
	list := bulletList(false)
	for _, children := range items {
		list.Children = append(list.Children, listItem(false, children...))
	}
	setSpreadAsRead(list, apart)
	return list
}

func orderedListAsRead(apart bool, items ...[]*Node) *Node {
	list := bulletListAsRead(apart, items...)
	list.Type, list.Attrs = "ordered_list", Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(listSpread(list).Value())}}
	return list
}

func setSpreadAsRead(list *Node, apart bool) {
	setListSpread(list, Some(apart && len(list.Children) > 1))
	for _, item := range list.Children {
		setListSpread(item, Some(holdsASecondParagraph(item)))
	}
}

func holdsASecondParagraph(item *Node) bool {
	for at, child := range item.Children {
		if at > 0 && child.Type == "paragraph" {
			return true
		}
	}
	return false
}

func drawnTyped(name, id string, attributes BlockValues, children ...*Node) *Node {
	typ, _ := typedBlock(name)
	values := defaultAttributes(typ)
	for attribute, value := range attributes {
		values[attribute] = value
	}
	block := &Node{Type: name, Attrs: Attrs{Block: values}, Children: children}
	block.SetID(id)
	return block
}

func joinedAsRead(blocks []*Node) []*Node {
	var joined []*Node
	for _, block := range blocks {
		if last := len(joined) - 1; last >= 0 && isListBlock(block) && joined[last].Type == block.Type {
			joined[last].Children = append(joined[last].Children, block.Children...)
			setListSpread(joined[last], Some(true))
			continue
		}
		joined = append(joined, block)
	}
	return joined
}

func isListBlock(node *Node) bool { return node.Type == "bullet_list" || node.Type == "ordered_list" }

func paragraphsOf(texts ...string) *Node {
	doc := &Node{Type: "doc"}
	for _, text := range texts {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}})
	}
	return doc
}
