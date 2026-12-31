package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type operationTouch struct {
	ids      map[string]struct{}
	items    map[crdt.ID]struct{}
	unplaced bool
	children bool
	renamed  map[string]roomName
}

type roomName struct {
	id     string
	item   crdt.ID
	placed bool
}

func (out *operationTouch) rename(id string, held roomName) {
	if out.renamed == nil {
		out.renamed = map[string]roomName{}
	}
	out.renamed[id] = held
}

func (out *operationTouch) name(held roomName) {
	switch {
	case held.id != "":
		out.ids[held.id] = struct{}{}
	case held.placed:
		if out.items == nil {
			out.items = map[crdt.ID]struct{}{}
		}
		out.items[held.item] = struct{}{}
	default:
		out.unplaced = true
	}
}

func (out *operationTouch) rewrote(before, after *pmdoc.Node) {
	for index, block := range after.Children {
		if block.Equal(before.Children[index]) {
			continue
		}
		id := block.ID()
		out.ids[id] = struct{}{}
		if held, renamed := out.renamed[id]; renamed {
			delete(out.renamed, id)
			out.name(held)
		}
	}
}

func (w *liveWrite) nameAsTheRoomDoes(touched *operationTouch) {
	if len(w.roomNames) == 0 {
		return
	}
	pending := make([]string, 0, len(touched.ids))
	for id := range touched.ids {
		pending = append(pending, id)
	}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		held, renamed := w.roomNames[id]
		if !renamed {
			continue
		}
		if _, named := touched.ids[held.id]; held.id != "" && !named {
			pending = append(pending, held.id)
		}
		touched.name(held)
	}
}

type idlessBlocks struct {
	indexes []int
	items   []crdt.ID
	placed  bool
	unread  []string
}

func idlessTopLevel(fragment *crdt.YXmlFragment, tree *pmdoc.Node) idlessBlocks {
	var found idlessBlocks
	children := 0
	if tree != nil {
		children = len(tree.Children)
		for index, child := range tree.Children {
			if child.ID() == "" {
				found.indexes = append(found.indexes, index)
			}
		}
	} else {
		fragment.EachChild(func(index int, child crdt.XMLNode) bool {
			children++
			id := ""
			if element, ok := child.(*crdt.YXmlElement); ok {
				if value, held := element.GetAttributeValue(pmdoc.BlockIDAttr); held {
					id, _ = value.(string)
				}
			}
			if id == "" {
				found.indexes = append(found.indexes, index)
			} else {
				found.unread = append(found.unread, id)
			}
			return true
		})
	}
	if len(found.indexes) > 0 {
		found.items, found.placed = childItemsAt(fragment, found.indexes, children)
	}
	return found
}

func childItemsAt(fragment *crdt.YXmlFragment, indexes []int, children int) ([]crdt.ID, bool) {
	items := make([]crdt.ID, 0, len(indexes))
	live, whole := 0, true
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if length != 1 {
			whole = false
			return false
		}
		if len(items) < len(indexes) && indexes[len(items)] == live {
			items = append(items, id)
		}
		live++
		return true
	})
	if !whole || live != children || len(items) != len(indexes) {
		return nil, false
	}
	return items, true
}

func touchedTopLevel(before, after *pmdoc.Node, idless idlessBlocks, children bool) operationTouch {
	out := operationTouch{ids: map[string]struct{}{}, children: children}
	if after == nil {
		return out
	}
	if before == nil {
		for _, id := range idless.unread {
			out.ids[id] = struct{}{}
		}
		for _, child := range after.Children {
			if id := child.ID(); id != "" {
				out.ids[id] = struct{}{}
			}
		}
		for at := range idless.indexes {
			out.name(idless.named(at))
		}
		return out
	}
	renamed := remintedInPlace(before, after)
	was := make(map[string]*pmdoc.Node, len(before.Children))
	for index, child := range before.Children {
		if _, inPlace := renamed[index]; inPlace {
			continue
		}
		if id := child.ID(); id != "" {
			was[id] = child
		}
	}
	stands := make(map[string]struct{}, len(after.Children))
	for index, child := range after.Children {
		id := child.ID()
		if id == "" {
			continue
		}
		stands[id] = struct{}{}
		if _, inPlace := renamed[index]; inPlace {
			if held := before.Children[index].ID(); held != "" {
				out.rename(id, roomName{id: held})
			}
			continue
		}
		if held, kept := was[id]; !kept || (held != child && !child.Equal(held)) {
			out.ids[id] = struct{}{}
		}
	}
	for id := range was {
		if _, held := stands[id]; !held {
			out.ids[id] = struct{}{}
		}
	}
	for at, index := range idless.indexes {
		if index >= len(before.Children) {
			continue
		}
		if _, inPlace := renamed[index]; inPlace {
			out.rename(after.Children[index].ID(), idless.named(at))
			continue
		}
		block := before.Children[index]
		if index < len(after.Children) {
			if kept := after.Children[index]; kept.ID() == "" && (kept == block || kept.Equal(block)) {
				continue
			}
		}
		out.name(idless.named(at))
	}
	return out
}

func remintedInPlace(before, after *pmdoc.Node) map[int]struct{} {
	var candidates []int
	for index := range min(len(before.Children), len(after.Children)) {
		held, child := before.Children[index], after.Children[index]
		if id := child.ID(); id != "" && id != held.ID() && child.Equal(held) {
			candidates = append(candidates, index)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	holders := make(map[string]int, len(before.Children))
	for _, child := range before.Children {
		if id := child.ID(); id != "" {
			holders[id]++
		}
	}
	stands := make(map[string]struct{}, len(after.Children))
	for _, child := range after.Children {
		if id := child.ID(); id != "" {
			stands[id] = struct{}{}
		}
	}
	reminted := make(map[int]struct{}, len(candidates))
	for _, index := range candidates {
		if holders[after.Children[index].ID()] > 0 {
			continue
		}
		was := before.Children[index].ID()
		if _, kept := stands[was]; was != "" && kept && holders[was] == 1 {
			continue
		}
		reminted[index] = struct{}{}
	}
	return reminted
}

func (idless idlessBlocks) named(at int) roomName {
	if !idless.placed {
		return roomName{}
	}
	return roomName{item: idless.items[at], placed: true}
}
