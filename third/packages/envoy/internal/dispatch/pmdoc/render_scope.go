package pmdoc

type typedScope struct {
	prefix string
	colons int
	quotes int
}

type scope struct {
	node           renderNode
	prefix         string
	items          int
	quotes         int
	footnote       *footnoteScope
	typed          *typedScope
	listReadsLoose bool
}

type footnoteScope struct {
	quotes   int
	indentAt int
}

func (r *renderer) scope() scope {
	if len(r.scopes) == 0 {
		return scope{}
	}
	return r.scopes[len(r.scopes)-1]
}

func (r *renderer) inFootnote() bool { return r.scope().footnote != nil }

func (r *renderer) enter(container renderNode, prefix string) {
	frame := r.scope()
	frame.node, frame.prefix = container, prefix
	switch container.renderType() {
	case "blockquote":
		frame.quotes++
	case "list_item":
		frame.items++
	case "footnote_definition":
		frame.footnote = &footnoteScope{quotes: frame.quotes, indentAt: len(prefix) - len(definitionIndent)}
	}
	r.scopes = append(r.scopes, frame)
}

func (r *renderer) enterTyped(container renderNode, prefix string, colons int) {
	r.enter(container, prefix)
	frame := &r.scopes[len(r.scopes)-1]
	frame.typed = &typedScope{prefix: prefix, colons: colons, quotes: frame.quotes}
}

func (r *renderer) enterItem(item renderNode, indent string, listReadsLoose bool) {
	r.enter(item, indent)
	r.scopes[len(r.scopes)-1].listReadsLoose = listReadsLoose
}

func (r *renderer) leave() { r.scopes = r.scopes[:len(r.scopes)-1] }

func (r *renderer) definitionOpensOnALaterLine() bool {
	frame := r.scope()
	if frame.node == nil || frame.quotes > 0 || frame.footnote != nil {
		return false
	}
	item := frame.node
	return item.renderType() == "list_item" && item.renderSpread() && !spreadByItsOwnLines(item, false, false)
}

func (r *renderer) itemBelowQuotes() renderNode {
	for index := len(r.scopes) - 1; index >= 0; index-- {
		switch node := r.scopes[index].node; node.renderType() {
		case "blockquote":
			return nil
		case "list_item":
			return node
		}
	}
	return nil
}

func (r *renderer) inTightItemBelowQuotes() bool {
	item := r.itemBelowQuotes()
	return item != nil && !item.renderSpread()
}

func (r *renderer) emptyCodeWrittenBare() bool {
	typed := false
	for index := len(r.scopes) - 1; index >= 0; index-- {
		switch r.scopes[index].node.renderType() {
		case "blockquote":
			return false
		case "footnote_definition":
			return true
		case "list_item":
			if !typed {
				continue
			}
			if r.bareEmptyCode || !r.scopes[index].node.renderSpread() || !r.scopes[index].listReadsLoose {
				return true
			}
			r.wroteBlankEmptyCode = true
			return false
		default:
			typed = true
		}
	}
	return false
}
