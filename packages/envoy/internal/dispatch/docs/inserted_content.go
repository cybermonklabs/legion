package docs

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func insertedLength(item crdt.InsertedItem) uint64 {
	if content, ok := item.Content.(crdt.Content); ok {
		return content.Len()
	}
	return uint64(max(1, len(item.Values)))
}

func shownBytes(parent crdt.SharedType, key string, content any, kind crdt.SharedType) int {
	if kind != nil {
		return 1
	}
	if wrapped, ok := content.(crdt.Content); ok {
		text, inText := parent.(*crdt.YXmlText)
		if _, mark := wrapped.(*crdt.ContentFormat); key != "" || mark && inText && inFrontmatter(text) {
			return 0
		}
		return shownContentBytes(wrapped)
	}
	if element, ok := parent.(*crdt.YXmlElement); ok {
		return shownAttributeBytes(element.NodeName, key, content)
	}
	return 0
}

type insertedContent struct {
	shown, hidden, repeated int
}

func (c insertedContent) facts() messageSize {
	return messageSize{visible: int64(c.shown), hidden: int64(c.hidden), repeated: int64(c.repeated)}
}

func (c insertedContent) overflows() bool { return c.facts().overflows() }

type insertedShare struct {
	visible, shown, repeating, all int
}

func (s insertedShare) hidden() int { return s.all - s.shown - s.repeating }

func together(clients map[crdt.ClientID]insertedShare) insertedShare {
	var total insertedShare
	for _, share := range clients {
		total.visible += share.visible
		total.shown += share.shown
		total.repeating += share.repeating
		total.all += share.all
	}
	return total
}

type insertedIDs struct {
	types            map[crdt.SharedType]crdt.ID
	clients          map[crdt.ClientID]insertedShare
	different        differentMarks
	content, pending []guardedRange
	gone             map[crdt.SharedType]struct{}
	withheld         int
}

func (e *insertedIDs) inserted() insertedContent {
	share, different := together(e.clients), e.different.bytes
	return insertedContent{shown: share.visible, hidden: share.hidden() + different, repeated: share.repeating - different}
}

func (e *insertedIDs) deletes(id crdt.ID) bool { return hasClock(e.pending, id) }

func (e *insertedIDs) add(client crdt.ClientID, visible, shown int) {
	share := e.clients[client]
	share.visible += visible
	share.shown += shown
	e.clients[client] = share
}

func (r *roomRendering) insertedItems(view *crdt.ApplyView, pending []guardedRange) *insertedIDs {
	edit := &insertedIDs{
		clients: make(map[crdt.ClientID]insertedShare),
		pending: pending,
		gone:    make(map[crdt.SharedType]struct{}),
	}
	content := crdt.NewIDSet()
	view.EachInserted(func(item crdt.InsertedItem) bool {
		r.paths.limitItems.Add(1)
		share, size := edit.clients[item.ID.Client], insertedBytes(item)
		share.all += size + nameBytes(item.Type)
		if mark := repeatedMark(item); mark != nil {
			edit.different.add(mark.Key, mark.Val)
			share.repeating += size
		} else if isBlockID(item.Key, size) {
			share.repeating += size
		}
		edit.clients[item.ID.Client] = share
		if held, wrapped := item.Content.(crdt.Content); wrapped && item.Type == nil {
			content.Add(item.ID.Client, item.ID.Clock, held.Len())
		}
		return true
	})
	edit.content = guardedRangesOf(content)
	return edit
}

func (r *roomRendering) measureBlocks(view *crdt.ApplyView, edit *insertedIDs) insertedContent {
	var scratch noteScratch
	scratch.noteChanged(view, r.fragment)
	edit.types = make(map[crdt.SharedType]crdt.ID)
	view.EachInserted(func(item crdt.InsertedItem) bool {
		if item.Type != nil {
			edit.types[item.Type] = item.ID
		}
		return true
	})
	for block := range edit.types {
		if block.Parent() == r.fragment {
			scratch.changed[block] = struct{}{}
		}
	}
	for block := range scratch.changed {
		if view.Deleted(block) {
			continue
		}
		if id, added := edit.types[block]; added && edit.deletes(id) {
			edit.gone[block] = struct{}{}
			continue
		}
		r.paths.limitBlocks.Add(1)
		measureBlock(view, block, edit)
	}
	return edit.inserted()
}

func measureBlock(view *crdt.ApplyView, block crdt.SharedType, edit *insertedIDs) int {
	text := 0
	pending := []crdt.SharedType{block}
	for len(pending) > 0 {
		last := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if edit != nil {
			if id, added := edit.types[last]; added {
				if edit.deletes(id) {
					edit.withheld += measureBlock(view, last, nil)
					continue
				}
				edit.add(id.Client, 1, 1+nameBytes(last))
			}
		}
		switch node := last.(type) {
		case *crdt.YXmlElement:
			text += measureAttributes(view, node, edit)
			node.EachChild(func(_ int, child crdt.XMLNode) bool {
				if shared, ok := child.(crdt.SharedType); ok {
					pending = append(pending, shared)
				}
				return true
			})
		case *crdt.YXmlText:
			text += measureRuns(node, edit)
		}
	}
	return text
}

func measureAttributes(view *crdt.ApplyView, node *crdt.YXmlElement, edit *insertedIDs) int {
	written := make(map[string]crdt.ClientID)
	if edit != nil {
		for item := range view.InsertedUnder(node) {
			if item.Type == nil && item.Key != "" && !arrivesDeleted(view, node, item) && !edit.deletes(item.ID) {
				written[item.Key] = item.ID.Client
			}
		}
	}
	text := 0
	for key, value := range view.XMLAttributes(node) {
		size := shownAttributeBytes(node.NodeName, key, value)
		if size == 0 || key == "linkTitle" && !linked(view, node) {
			continue
		}
		if held, ok := value.(string); ok {
			text += len(held)
		}
		if client, ok := written[key]; ok {
			shown := len(key) + jsonBytes(value)
			if isBlockID(key, shown) {
				shown = 0
			}
			edit.add(client, size, shown)
		}
	}
	return text
}

func linked(view *crdt.ApplyView, image *crdt.YXmlElement) bool {
	link, _ := view.XMLAttribute(image, "link")
	target, _ := link.(string)
	return target != ""
}

type waitingMark struct {
	client         crdt.ClientID
	visible, shown int
}

func inFrontmatter(node *crdt.YXmlText) bool {
	block, ok := node.Parent().(*crdt.YXmlElement)
	return ok && block.NodeName == "frontmatter"
}

func measureRuns(node *crdt.YXmlText, edit *insertedIDs) int {
	text, plain := 0, inFrontmatter(node)
	waiting, leaving := make(map[string]waitingMark), make(map[string]int)
	around := make(map[string]bool)
	node.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted {
			return true
		}
		inserted := edit != nil && hasClock(edit.content, item.ID)
		if inserted && len(edit.pending) > 0 {
			withheld := 0
			whole := false
			if value, ok := item.Content.(*crdt.ContentString); ok {
				for _, span := range partsIn(edit.pending, guardedRange{client: item.ID.Client, clock: item.ID.Clock, length: value.Len()}) {
					withheld += utf16Bytes(value.Str, span.clock-item.ID.Clock, span.length)
				}
				whole = withheld == len(value.Str)
			} else if edit.deletes(item.ID) {
				if format, mark := item.Content.(*crdt.ContentFormat); mark {
					if delete(leaving, format.Key); format.Val != nil && !plain {
						leaving[format.Key] = shownMarkBytes(format.Key, format.Val)
					}
					return true
				}
				withheld, whole = shownContentBytes(item.Content), true
			}
			edit.withheld += withheld
			if whole {
				return true
			}
			if withheld > 0 {
				edit.add(item.ID.Client, -withheld, -withheld)
			}
		}
		if format, ok := item.Content.(*crdt.ContentFormat); ok {
			if format.Val == nil && inserted && around[format.Key] {
				edit.add(item.ID.Client, 0, len(format.Key)+jsonBytes(nil))
			}
			delete(waiting, format.Key)
			delete(around, format.Key)
			if visible := shownMarkBytes(format.Key, format.Val); format.Val != nil && visible > 0 && !plain {
				mark := waitingMark{client: item.ID.Client, visible: visible}
				if inserted {
					mark.shown = len(format.Key) + jsonBytes(format.Val) - unshownFieldBytes(format.Key, format.Val)
				}
				waiting[format.Key] = mark
			}
			return true
		}
		size := shownContentBytes(item.Content)
		if size == 0 {
			return true
		}
		text += size
		if inserted {
			edit.add(item.ID.Client, size, size)
		}
		for key, visible := range leaving {
			edit.withheld += visible
			delete(leaving, key)
		}
		for key, mark := range waiting {
			text += mark.visible
			if mark.shown > 0 {
				edit.add(mark.client, mark.visible, mark.shown)
			}
			around[key] = true
			delete(waiting, key)
		}
		return true
	})
	return text
}

func shownContentBytes(content crdt.Content) int {
	switch content := content.(type) {
	case *crdt.ContentString:
		return len(content.Str)
	case *crdt.ContentFormat:
		return shownMarkBytes(content.Key, content.Val)
	case *crdt.ContentEmbed:
		text, _ := content.Val.(string)
		return len(text)
	}
	return 0
}

var shownMarks = map[string][]string{
	"link": {"href", "title"}, "strong": nil, "emphasis": nil, "strike_through": nil, "inlineCode": nil,
}

var shownAttributes = map[string][]string{
	"code_block":          {"language"},
	"image":               {"src", "alt", "title", "link", "linkTitle"},
	"html":                {"value"},
	"footnote_definition": {"label"},
	"footnote_reference":  {"label"},
}

func shownMarkBytes(mark string, value any) int {
	typ := pmdoc.MarkTypeOf(mark)
	fields, shown := shownMarks[typ]
	if !shown {
		return 0
	}
	size := len(typ)
	held, _ := value.(map[string]any)
	for _, field := range fields {
		if text, ok := held[field].(string); ok {
			size += len(text)
		}
	}
	return size
}

func unshownFieldBytes(mark string, value any) int {
	size := 0
	held, _ := value.(map[string]any)
	for field, content := range held {
		if _, text := content.(string); !text || !slices.Contains(shownMarks[pmdoc.MarkTypeOf(mark)], field) {
			size += len(field) + jsonBytes(content)
		}
	}
	return size
}

func shownAttributeBytes(node, key string, value any) int {
	if declared, typed := pmdoc.BlockTypeAttributes(node); typed {
		_, known := declared.Lookup(key)
		server := slices.Contains(pmdoc.ServerAttributes(node), key) && !slices.Contains(pmdoc.ServerAttributesInMarkdown(node), key)
		if key != pmdoc.BlockIDAttr && !known || server {
			return 0
		}
		return len(key) + jsonBytes(value)
	}
	text, ok := value.(string)
	if !ok || !slices.Contains(shownAttributes[node], key) {
		return 0
	}
	return len(text)
}

const unmeasuredName = maxHiddenInsertBytes + 1

func nameBytes(kind crdt.SharedType) int {
	switch kind := kind.(type) {
	case *crdt.YXmlElement:
		return len(kind.NodeName)
	case nil, *crdt.YXmlText, *crdt.YXmlFragment, *crdt.YText, *crdt.YMap, *crdt.YArray:
		return 0
	}
	return unmeasuredName
}

func insertedBytes(item crdt.InsertedItem) int {
	size := len(item.Key)
	switch content := item.Content.(type) {
	case *crdt.ContentDeleted:
		return size
	case *crdt.ContentString:
		return size + len(content.Str)
	case *crdt.ContentFormat:
		return size + len(content.Key) + jsonBytes(content.Val)
	case *crdt.ContentEmbed:
		if text, ok := content.Val.(string); ok {
			return size + len(text)
		}
		return size + jsonBytes(content.Val)
	case *crdt.ContentBinary:
		return size + len(content.Data)
	case *crdt.ContentAny:
		return size + jsonValuesBytes(content.Vals)
	case *crdt.ContentJSON:
		return size + jsonValuesBytes(content.Vals)
	}
	if _, wrapped := item.Content.(crdt.Content); wrapped || item.Type != nil {
		return size + 1
	}
	if len(item.Values) == 0 {
		return size + jsonBytes(item.Content)
	}
	return size + jsonValuesBytes(item.Values)
}

func jsonValuesBytes(values []any) int {
	size := 0
	for _, value := range values {
		size += jsonBytes(value)
	}
	return size
}

type byteCount int

func (c *byteCount) Write(written []byte) (int, error) {
	*c += byteCount(len(written))
	return len(written), nil
}

func isPlainText(text string) bool {
	for at := range len(text) {
		if letter := text[at]; letter < ' ' || letter > '~' || letter == '"' || letter == '\\' {
			return false
		}
	}
	return true
}

func jsonBytes(value any) int {
	switch value := value.(type) {
	case nil:
		return len("null")
	case string:
		if isPlainText(value) {
			return len(value) + len(`""`)
		}
	case []any:
		size := len("[]") + max(0, len(value)-1)
		for _, item := range value {
			size += jsonBytes(item)
		}
		return size
	case map[string]any:
		size := len("{}") + max(0, len(value)-1)
		for key, item := range value {
			size += jsonBytes(key) + len(":") + jsonBytes(item)
		}
		return size
	}
	var size byteCount
	encoder := json.NewEncoder(&size)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return max(1, len(fmt.Sprint(value)))
	}
	return int(size) - len("\n")
}
