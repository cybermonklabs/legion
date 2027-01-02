D='/legion/scratch/tmp/edit-size.EMSQLO/second-tree/packages/envoy/internal/dispatch/docs/'
def sub(name,*pairs):
    t=open(D+name).read()
    for old,new,*n in pairs:
        want=n[0] if n else 1
        assert t.count(old)==want,(name,t.count(old),old)
        t=t.replace(old,new)
    open(D+name,'w').write(t)
open(D+'uncovered_text.go','w').write('''package docs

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
	return u.pending.Contains(id)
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
''')
sub('inserted_content.go',
('''	if wrapped, ok := content.(crdt.Content); ok {
		if key == "" {
			return shownContentBytes(wrapped)
		}
		return 0
	}
''','''	if wrapped, ok := content.(crdt.Content); ok {
		text, inText := parent.(*crdt.YXmlText)
		if _, mark := wrapped.(*crdt.ContentFormat); key != "" || mark && inText && inFrontmatter(text) {
			return 0
		}
		return shownContentBytes(wrapped)
	}
'''),
('''				mark := waitingMark{}
				if inserted {
					mark = waitingMark{client: item.ID.Client, visible: visible,
						shown: len(format.Key) + jsonBytes(format.Val) - unshownFieldBytes(format.Key, format.Val)}
				}
''','''				mark := waitingMark{client: item.ID.Client, visible: visible}
				if inserted {
					mark.shown = len(format.Key) + jsonBytes(format.Val) - unshownFieldBytes(format.Key, format.Val)
				}
'''),
('''		for key, mark := range waiting {
			if mark.shown > 0 {
''','''		for key, mark := range waiting {
			text += mark.visible
			if mark.shown > 0 {
'''),
('''	fields, shown := shownMarks[typ]
	if !shown {
		return 0
	}
	size := len(typ)
''','''	fields, shown := shownMarks[typ]
	if !shown || value == nil {
		return 0
	}
	size := len(typ)
'''))
sub('measured_text.go',
('textAround(view *crdt.ApplyView, gone map[crdt.SharedType]struct{})','textAround(view *crdt.ApplyView, edit *insertedIDs)'),
('before.after(view, r.fragment, gone)','before.after(view, r.fragment, edit.gone)'),
('max(after.size, before.size+r.messages.shown-deleted)','max(after.size, before.size+r.messages.shown+r.messages.uncovered.bytes-deleted)'),
('r.limit, measured = measureText(view, r.fragment), r.fragment.Len()','r.limit, measured = measureText(view, r.fragment, nil), r.fragment.Len()'),
('''		inserted, r.messages.growth = r.committedBytes(view)
''','''		inserted, r.messages.growth = r.committedBytes(view)
		if r.messages.checked {
			inserted += r.messages.uncovered.total()
		}
'''),
('func measureText(view *crdt.ApplyView, fragment *crdt.YXmlFragment) *measuredText {','func measureText(view *crdt.ApplyView, fragment *crdt.YXmlFragment, gone map[crdt.SharedType]struct{}) *measuredText {'),
('''		block, _ := child.(crdt.SharedType)
		children = append(children, block)
		return true
	})
	if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
''','''		block, _ := child.(crdt.SharedType)
		if _, absent := gone[block]; !absent {
			children = append(children, block)
		}
		return true
	})
	if tree, err := pmdoc.ReadInView(view, fragment); err == nil && len(children) == fragment.Len() {
'''),
('return measureText(view, fragment), fragment.Len()','return measureText(view, fragment, gone), fragment.Len()',2))
sub('page_update_size.go',
('''func (r *roomRendering) textFits(view *crdt.ApplyView, landing *insertedIDs, earlier, shown int64) bool {
	before, after := r.textAround(view, landing.gone)
	prior := int64(before) - earlier
	return int64(after-landing.withheld) <= max(pmdoc.MaxDocumentBytes, prior) || typedNearTheLimit(prior, shown)
}
''','''func (r *roomRendering) textFits(view *crdt.ApplyView, edit *insertedIDs, earlier, shown int64) bool {
	uncovered := &r.messages.uncovered
	before, after := r.textAround(view, edit)
	prior, later := int64(before)-earlier, int64(uncovered.later)
	grown := int64(after) - prior
	if !uncovered.unread {
		grown = min(grown, shown+int64(uncovered.bytes))
	}
	return int64(after-edit.withheld)+later <= max(pmdoc.MaxDocumentBytes, prior) || typedNearTheLimit(prior, max(shown, grown)+later)
}
'''),
('''	facts := inserted.facts()
	r.messages.judged = &facts
	switch {
	case inserted.overflows():
	case inserted.shown == 0,
		before+inserted.shown <= pmdoc.MaxDocumentBytes,
		typedNearTheLimit(int64(before), int64(inserted.shown)):
		return nil
''','''	facts := inserted.facts()
	r.messages.judged = &facts
	fits := func() bool {
		return r.messages.uncovered.fits(int64(before), facts.visible, int64(before), facts.visible)
	}
	switch {
	case inserted.overflows():
	case fits():
		return nil
'''),
('''		if !inserted.overflows() &&
			(inserted.shown == 0 ||
				typedNearTheLimit(int64(before), int64(inserted.shown)) ||
				r.textFits(view, &insertedIDs{}, 0, int64(inserted.shown))) {
			return nil
''','''		if !inserted.overflows() && (fits() || r.textFits(view, edit, 0, facts.visible)) {
			return nil
'''),
('''	if len(items) == 0 {
		return nil
	}
	return &crdt.RefusedItemsError{Items: items, Cause''','''	if len(items) == 0 {
		return errUncoveredText
	}
	return &crdt.RefusedItemsError{Items: items, Cause'''),
('''		(size.visible == 0 || text+int64(measured.visible) <= pmdoc.MaxDocumentBytes ||
			typedNearTheLimit(prior, size.visible) ||
			r.textFits(view, landing, text-prior, size.visible)) {
''','''		(r.messages.uncovered.fits(text, int64(measured.visible), prior, size.visible) ||
			r.textFits(view, landing, text-prior, size.visible)) {
'''),
('''	r.messages.checked = false
	var refused []crdt.ID
''','''	r.messages.checked = false
	if ids.IsEmpty() {
		return errUncoveredText
	}
	var refused []crdt.ID
'''))
sub('owed_parts.go',('''	ids := insertedIDsOf(view)
	if ids.IsEmpty() {
		return nil
	}
''','''	ids := insertedIDsOf(view)
	if ids.IsEmpty() && r.messages.uncovered.none() {
		return nil
	}
'''))
sub('waiting_messages.go',
('''	shown        int
''','''	shown        int
	uncovered    uncoveredText
'''),
('''		if r.textBytes()+measured.visible > pmdoc.MaxDocumentBytes || most.with(measured).overflows() {
''','''		uncovered := &r.messages.uncovered
		if uncovered.unread || r.textBytes()+measured.visible+uncovered.total() > pmdoc.MaxDocumentBytes || most.with(measured).overflows() {
'''))
sub('page_update_check.go',
('''		shown := 0
		seen := make(map[crdt.SharedType]bool)
''','''		shown := 0
		var uncovered uncoveredText
		seen := make(map[crdt.SharedType]bool)
'''),
('''				shown += shownBytes(parent, item.Key, item.Content, item.Type)
''','''				shown += shownBytes(parent, item.Key, item.Content, item.Type)
				uncovered.note(view, parent, item)
'''),
('''			judge.messages.shown = shown
''','''			uncovered.finish(view)
			judge.messages.shown, judge.messages.uncovered = shown, uncovered
'''),
('''				"room", info.Room, "connection", connection, "actor", actor, "error", LoggedError(err))
		}
		return answer
''','''				"room", info.Room, "connection", connection, "actor", actor, "error", LoggedError(err))
		} else if errors.Is(err, errUncoveredText) {
			s.log().Warn("dispatch: a page's deletion is not confirmed, since the text that it makes visible takes the document past its size limit",
				"room", info.Room, "connection", connection, "actor", actor)
		}
		return answer
'''))
