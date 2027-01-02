package docs

import (
	"errors"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var errUncoveredText = errors.New("the edit makes text visible that takes the document past its size limit")

type uncoveredText struct {
	seen         map[crdt.ID]struct{}
	pending      *crdt.IDSet
	rewritten    []crdt.SharedType
	added        map[crdt.SharedType]struct{}
	bytes, later int
	unread       bool
}

func (u *uncoveredText) total() int { return u.bytes + u.later }

func (u *uncoveredText) none() bool { return u.total() == 0 && !u.unread }

func (u *uncoveredText) fits(text, shown, prior, total int64) bool {
	more := int64(u.total())
	return !u.unread && (total+more == 0 || text+shown+more <= pmdoc.MaxDocumentBytes || typedNearTheLimit(prior, total+more))
}

func (u *uncoveredText) note(view *crdt.ApplyView, parent crdt.SharedType, item crdt.InsertedItem) {
	if item.Type != nil {
		if u.added == nil {
			u.added = make(map[crdt.SharedType]struct{})
		}
		u.added[item.Type] = struct{}{}
	}
	switch node := parent.(type) {
	case *crdt.YXmlElement:
		if item.Key != "" && item.Key != pmdoc.BlockIDAttr {
			u.rewritten = append(u.rewritten, node)
		}
	case *crdt.YXmlText:
		if item.Key == "" && !inFrontmatter(node) {
			u.noteMarks(view, item)
		}
	}
}

func (u *uncoveredText) noteMarks(view *crdt.ApplyView, item crdt.InsertedItem) {
	format, marks := item.Content.(*crdt.ContentFormat)
	if marks && (!showsText(format.Key) || !u.waitsDeleted(view, item.ID)) {
		return
	}
	complete := view.MarksBefore(item.ID, func(mark crdt.OpenMark) bool {
		_, seen := u.seen[mark.ID]
		size := shownMarkBytes(mark.Key, mark.Value)
		if seen || size == 0 || mark.Inserted && !marks {
			return true
		}
		if u.seen == nil {
			u.seen = make(map[crdt.ID]struct{})
		}
		u.seen[mark.ID] = struct{}{}
		if marks {
			u.later += size
		} else {
			u.bytes += size
		}
		return true
	})
	if complete {
		return
	}
	if u.unread = true; marks {
		u.later = pmdoc.MaxDocumentBytes
	}
}

func (u *uncoveredText) waitsDeleted(view *crdt.ApplyView, id crdt.ID) bool {
	if u.pending == nil {
		u.pending = crdt.NewIDSet()
		view.EachPendingDelete(func(id crdt.ID, length uint64) bool {
			u.pending.Add(id.Client, id.Clock, length)
			return true
		})
	}
	return u.pending.HasID(id)
}

func (u *uncoveredText) finish(view *crdt.ApplyView) {
	for _, element := range u.rewritten {
		if _, added := u.added[element]; !added {
			u.unread = true
		}
	}
	u.rewritten, u.added = nil, nil
	if u.unread {
		return
	}
	view.EachDeleted(func(item crdt.DeletedItem) bool {
		format, marks := item.Content.(*crdt.ContentFormat)
		text, inText := item.Parent.(*crdt.YXmlText)
		u.unread = marks && inText && showsText(format.Key) && !view.Deleted(text)
		return !u.unread
	})
}

func showsText(mark string) bool {
	_, shown := shownMarks[pmdoc.MarkTypeOf(mark)]
	return shown
}
