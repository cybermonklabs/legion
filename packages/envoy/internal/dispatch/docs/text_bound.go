package docs

import (
	"errors"
	"strings"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	mostEscapeBytes = len("&#126;")
	mostIndentBytes = len("999999999. ")
)

var errUncoveredText = errors.New("the edit makes text visible that takes the document past its size limit")

type textBound struct {
	typed    map[crdt.SharedType]int64
	inMarks  map[*crdt.YXmlText]*crdt.IDSet
	touched  map[crdt.SharedType]struct{}
	blocks   []crdt.SharedType
	tops     noteScratch
	pending  *crdt.IDSet
	covering map[coveringMark]struct{}
	later    int64
	most     int64
	measured bool
	unread   bool
}

type coveringMark struct {
	text *crdt.YXmlText
	key  string
}

func (u *textBound) none() bool {
	return len(u.typed) == 0 && len(u.inMarks) == 0 && len(u.blocks) == 0 && u.later == 0 && !u.unread
}

func (u *textBound) touch(root, parent, added crdt.SharedType) {
	block, under := u.tops.topLevelBlock(root, parent)
	if !under {
		return
	}
	if block == nil {
		block = added
	}
	if _, touched := u.touched[block]; touched || block == nil {
		return
	}
	if u.touched == nil {
		u.touched = make(map[crdt.SharedType]struct{})
	}
	u.touched[block] = struct{}{}
	u.blocks = append(u.blocks, block)
}

func (u *textBound) note(r *roomRendering, view *crdt.ApplyView, parent crdt.SharedType, depth int, item crdt.InsertedItem) {
	if item.Type != nil {
		u.touch(r.fragment, parent, item.Type)
		u.unread = u.unread || definesFootnote(item.Type)
		return
	}
	switch node := parent.(type) {
	case *crdt.YXmlElement:
		if item.Key != "" && item.Key != pmdoc.BlockIDAttr {
			u.touch(r.fragment, node, nil)
			u.unread = u.unread || definesFootnote(node)
		}
	case *crdt.YXmlText:
		if item.Key == "" {
			u.noteText(r, view, node, depth, item)
		}
	}
}

func (u *textBound) noteText(r *roomRendering, view *crdt.ApplyView, node *crdt.YXmlText, depth int, item crdt.InsertedItem) {
	if format, mark := item.Content.(*crdt.ContentFormat); mark {
		if showsText(format.Key) {
			u.touch(r.fragment, node, nil)
			u.noteCovering(view, node, format.Key, item.ID)
		}
		return
	}
	if r.holdsShownMark(node) {
		u.changeInMarks(node, item.ID, insertedLength(item))
	}
	block, under := u.tops.topLevelBlock(r.fragment, node)
	if !under {
		return
	}
	content, _ := item.Content.(crdt.Content)
	most := shownContentBytes(content) * mostEscapeBytes
	if text, typed := content.(*crdt.ContentString); typed {
		most += strings.Count(text.Str, "\n") * depth * mostIndentBytes
	}
	if u.typed == nil {
		u.typed = make(map[crdt.SharedType]int64)
	}
	u.typed[block] += int64(most)
}

func (u *textBound) changeInMarks(node *crdt.YXmlText, id crdt.ID, length uint64) {
	if u.inMarks == nil {
		u.inMarks = make(map[*crdt.YXmlText]*crdt.IDSet)
	}
	if u.inMarks[node] == nil {
		u.inMarks[node] = crdt.NewIDSet()
	}
	u.inMarks[node].Add(id.Client, id.Clock, length)
}

func marksAround(node *crdt.YXmlText, changed *crdt.IDSet) int64 {
	size, beside := 0, false
	open := make(map[string]int)
	node.EachTextItem(func(item crdt.TextItem) bool {
		format, mark := item.Content.(*crdt.ContentFormat)
		switch {
		case mark && !item.Deleted:
			delete(open, format.Key)
			if format.Val == nil {
				break
			}
			if bytes := shownMarkBytes(format.Key, format.Val); beside {
				size += bytes
			} else {
				open[format.Key] = bytes
			}
		case changed.HasID(item.ID):
			beside = true
			for key, bytes := range open {
				size += bytes
				delete(open, key)
			}
		case !item.Deleted && shownContentBytes(item.Content) > 0:
			beside = false
		}
		return true
	})
	return int64(size)
}

func (u *textBound) noteCovering(view *crdt.ApplyView, node *crdt.YXmlText, key string, id crdt.ID) {
	if u.pending == nil {
		u.pending = crdt.NewIDSet()
		view.EachPendingDelete(func(id crdt.ID, length uint64) bool {
			u.pending.Add(id.Client, id.Clock, length)
			return true
		})
	}
	covering := coveringMark{text: node, key: key}
	if _, noted := u.covering[covering]; noted || !u.pending.HasID(id) {
		return
	}
	if u.covering == nil {
		u.covering = make(map[coveringMark]struct{})
	}
	u.covering[covering] = struct{}{}
	node.EachTextItem(func(item crdt.TextItem) bool {
		if format, mark := item.Content.(*crdt.ContentFormat); mark && !item.Deleted && item.ID != id && format.Key == key && format.Val != nil {
			u.later += int64(shownMarkBytes(key, format.Val))
		}
		return true
	})
}

func (u *textBound) noteDeleted(r *roomRendering, view *crdt.ApplyView) {
	view.EachDeleted(func(item crdt.DeletedItem) bool {
		if item.Inserted || item.Parent == nil || view.Deleted(item.Parent) {
			return true
		}
		switch node := item.Parent.(type) {
		case *crdt.YXmlElement:
			if item.Key != "" && item.Key != pmdoc.BlockIDAttr || item.Key == "" && !r.messages.valid {
				u.touch(r.fragment, node, nil)
			}
		case *crdt.YXmlText:
			format, mark := item.Content.(*crdt.ContentFormat)
			switch {
			case mark && showsText(format.Key):
				u.touch(r.fragment, node, nil)
			case !mark && item.Key == "" && r.holdsShownMark(node):
				u.changeInMarks(node, item.ID, item.Len)
			}
		}
		return true
	})
}

func (r *roomRendering) mostText(view *crdt.ApplyView) int64 {
	u := &r.messages.bound
	if u.measured {
		return u.most
	}
	u.measured, u.most = true, u.later+int64(r.blocksAlone(view, u.blocks))
	for block, typed := range u.typed {
		if _, touched := u.touched[block]; !touched {
			u.most += typed
		}
	}
	for node, changed := range u.inMarks {
		block, under := u.tops.topLevelBlock(r.fragment, node)
		if _, touched := u.touched[block]; under && !touched {
			u.most += marksAround(node, changed)
		}
	}
	return u.most
}

func (r *roomRendering) surelyFits(view *crdt.ApplyView, text, prior, total int64) bool {
	u := &r.messages.bound
	if u.unread || text+int64(r.messages.shown) > pmdoc.MaxDocumentBytes && r.messages.shown > maxTypedInsertBytes {
		return false
	}
	most := r.mostText(view)
	return most == 0 && total == 0 || text+most <= pmdoc.MaxDocumentBytes || typedNearTheLimit(prior, max(total, most))
}

func (r *roomRendering) blocksAlone(view *crdt.ApplyView, blocks []crdt.SharedType) int {
	size := 0
	doc := &pmdoc.Node{Type: "doc"}
	var readable []crdt.SharedType
	for _, block := range blocks {
		if view.Deleted(block) {
			continue
		}
		r.paths.limitBlocks.Add(1)
		if element, ok := block.(*crdt.YXmlElement); ok {
			if tree, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
				doc.Children, readable = append(doc.Children, tree), append(readable, block)
				continue
			}
		}
		size += brokenBytes(view, block)
	}
	if len(readable) == 0 {
		return size
	}
	if text, err := pmdoc.Render(doc); err == nil {
		return size + len(text) + strings.Count(text, "[^")
	}
	for index, block := range readable {
		text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: doc.Children[index : index+1]})
		if err != nil {
			size += brokenBytes(view, block)
			continue
		}
		size += len(text) + strings.Count(text, "[^") + len("\n\n")
	}
	return size
}

func (r *roomRendering) holdsShownMark(node *crdt.YXmlText) bool {
	holds, known := r.messages.shownMarkIn[node]
	if known {
		return holds
	}
	node.EachTextItem(func(item crdt.TextItem) bool {
		format, mark := item.Content.(*crdt.ContentFormat)
		holds = mark && showsText(format.Key)
		return !holds
	})
	if r.messages.shownMarkIn == nil || len(r.messages.shownMarkIn) >= maxMemoizedTopTypes {
		r.messages.shownMarkIn = make(map[*crdt.YXmlText]bool)
	}
	r.messages.shownMarkIn[node] = holds
	return holds
}

func (r *roomRendering) noteShownMarks(view *crdt.ApplyView) {
	if len(r.messages.shownMarkIn) == 0 {
		return
	}
	view.EachCommittedInsert(func(item crdt.CommittedInsert) bool {
		format, mark := item.Content.(*crdt.ContentFormat)
		if node, inText := item.Parent.(*crdt.YXmlText); mark && inText && showsText(format.Key) {
			if _, known := r.messages.shownMarkIn[node]; known {
				r.messages.shownMarkIn[node] = true
			}
		}
		return true
	})
}

func definesFootnote(node crdt.SharedType) bool {
	element, ok := node.(*crdt.YXmlElement)
	return ok && element.NodeName == "footnote_definition"
}

func showsText(mark string) bool {
	_, shown := shownMarks[pmdoc.MarkTypeOf(mark)]
	return shown
}
