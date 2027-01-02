package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	maxHiddenInsertBytes   = pmdoc.MaxDocumentBytes
	maxRepeatedInsertBytes = 12 << 20
	maxTypedInsertBytes    = 1 << 10
	typingHeadroomBytes    = 64 << 10
	maxStepMeasuredBytes   = 8 * pmdoc.MaxDocumentBytes
)

const recordNewMessageFacts = true

type textLimitRefusal struct {
	text     int
	inserted insertedContent
}

// Error starts with the close reason. doc_refused_clients stores this text as the refusal's cause,
// and storedForSize tells a refusal for size from one of the schema by that first word.
func (r *textLimitRefusal) Error() string {
	return fmt.Sprintf("%s: the text was %d bytes, and the edit inserts %d bytes into it, %d that it does not show and %d of repeated marks and block ids",
		contracts.DocumentTooLargeCloseReason, r.text, r.inserted.shown, r.inserted.hidden, r.inserted.repeated)
}

func storedForSize(cause string) bool {
	reason, _, _ := strings.Cut(cause, ":")
	return reason == contracts.DocumentTooLargeCloseReason
}

func textLimitRefusalIn(err error) *textLimitRefusal {
	var refusal *textLimitRefusal
	if errors.As(err, &refusal) {
		return refusal
	}
	return nil
}

func refusalReason(admission *schemaAdmission, tooLarge bool) string {
	if tooLarge && admission != nil && admission.namesTooLarge {
		return contracts.DocumentTooLargeCloseReason
	}
	return contracts.DocumentUpdateRefusedCloseReason
}

func (r *roomRendering) refusedForSize(pairs [][2]uint64) bool {
	if r == nil {
		return false
	}
	return slices.ContainsFunc(pairs, func(pair [2]uint64) bool {
		_, refused := r.tooLarge.Load(crdt.ClientID(pair[0]))
		return refused
	})
}

func (r *roomRendering) noteRefusedForSize(clients []crdt.ClientID) {
	for _, client := range clients {
		r.tooLarge.Store(client, struct{}{})
	}
}

func pageUpdateCheck(membership func(any, *crdt.ApplyView) error, judge *roomRendering) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		judge.messages.origin = origin
		if !view.Drained() {
			judge.messages.checked, judge.messages.judged, judge.messages.landing = false, nil, nil
		}
		if err := membership(origin, view); err != nil {
			return err
		}
		if view.Drained() {
			return nil
		}
		return judge.judgeText(view, isGuardedLanding(origin))
	}
}

func textJudge(fragment *crdt.YXmlFragment) *roomRendering {
	return &roomRendering{fragment: fragment, paths: &renderPathCounts{}, recordsFacts: true}
}

func measuredTextJudge(doc *crdt.Doc, fragment *crdt.YXmlFragment) *roomRendering {
	doc.SetCommitFacts(true)
	judge := textJudge(fragment)
	judge.installDeleteOwners(doc)
	doc.View(judge.noteText)
	return judge
}

func (r *roomRendering) textBytes() int {
	if r.rendering != nil {
		return len(r.rendering.markdown)
	}
	if r.limit != nil {
		return max(r.limit.size, r.messages.floor)
	}
	return 0
}

func (r *roomRendering) judgeText(view *crdt.ApplyView, landing bool) error {
	r.messages.judged = nil
	r.messages.checked = true
	if landing {
		return r.judgeMessages(view)
	}
	r.messages.pending = nil
	if r.frameWillWait(view) {
		r.messages.pending = crdt.NewIDSet()
		view.EachPendingDelete(func(id crdt.ID, length uint64) bool {
			r.messages.pending.Add(id.Client, id.Clock, length)
			return true
		})
	}
	part, message, staged := r.framePart(r.messages.origin, view)
	var err error
	if message != nil {
		err = r.judgePart(view, message)
	} else {
		err = r.judgeArrival(view)
	}
	if err == nil && staged {
		err = r.fitsOwed(r.messages.origin, view, part, message)
	}
	if err != nil {
		r.messages.checked = false
	}
	return err
}

func typedNearTheLimit(text, shown int64) bool {
	return shown <= maxTypedInsertBytes && text < pmdoc.MaxDocumentBytes+typingHeadroomBytes
}

func (r *roomRendering) fitTogether(view *crdt.ApplyView, landing *insertedIDs) bool {
	if !r.messages.bound.unread && int64(r.textBytes())+r.mostText(view) <= pmdoc.MaxDocumentBytes {
		return true
	}
	_, after := r.textAround(view, landing)
	return int64(after-landing.withheld)+r.messages.bound.later <= pmdoc.MaxDocumentBytes
}

func (r *roomRendering) textFits(view *crdt.ApplyView, edit *insertedIDs, earlier, shown int64) bool {
	before, after := r.textAround(view, edit)
	prior, later := int64(before)-earlier, r.messages.bound.later
	grown := int64(after) - prior
	if !r.messages.bound.unread && shown <= maxTypedInsertBytes {
		grown = min(grown, r.mostText(view))
	}
	return int64(after-edit.withheld)+later <= max(pmdoc.MaxDocumentBytes, prior) || typedNearTheLimit(prior, max(shown, grown)+later)
}

func (r *roomRendering) judgeArrival(view *crdt.ApplyView) error {
	before := r.textBytes()
	edit := r.insertedItems(view, nil)
	inserted := edit.inserted()
	measured := inserted.overflows() || len(edit.clients) > 0 && r.messages.pending != nil
	if measured {
		inserted = r.measureBlocks(view, edit)
	} else {
		inserted = insertedContent{shown: r.messages.shown}
	}
	facts := inserted.facts()
	r.messages.judged = &facts
	switch {
	case inserted.overflows():
	case r.surelyFits(view, int64(before), int64(before), facts.visible):
		return nil
	default:
		if !measured {
			inserted = r.measureBlocks(view, edit)
		}
		facts = inserted.facts()
		if !inserted.overflows() && r.textFits(view, edit, 0, facts.visible) {
			return nil
		}
	}
	r.messages.judged = nil
	r.messages.checked = false
	var items []crdt.ID
	view.EachInserted(func(item crdt.InsertedItem) bool {
		items = append(items, item.ID)
		return true
	})
	if len(items) == 0 {
		return errUncoveredText
	}
	return &crdt.RefusedItemsError{Items: items, Cause: &textLimitRefusal{text: before, inserted: inserted}}
}

func (r *roomRendering) frameWillWait(view *crdt.ApplyView) bool {
	if r.instance == nil {
		return false
	}
	resyncs := &r.instance.resyncs
	resyncs.mu.Lock()
	defer resyncs.mu.Unlock()
	frame := resyncs.frames[r.messages.origin]
	if frame == nil {
		return false
	}
	for client, end := range frame.reach {
		if end > view.Clock(client) {
			return true
		}
	}
	return false
}

type deletionMeasurement struct {
	growth int64
}

type beforeDeletion struct {
	blocks map[crdt.SharedType]int
	byItem bool
}

type arrivingDeletion struct{}

func (r *roomRendering) installDeleteOwners(doc *crdt.Doc) {
	doc.SetDeleteOwners(r.deleteOwners, r.beforeDeletion, r.afterDeletion)
}

func (r *roomRendering) deleteOwners(origin any) []crdt.DeleteOwner {
	switch origin.(type) {
	case *remoteUpdateOrigin, *restoredDeletion:
		return nil
	}
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var deleting []*waitingMessage
	for _, message := range r.messages.waiting {
		if len(message.deletes) > 0 {
			deleting = append(deleting, message)
		}
	}
	slices.SortStableFunc(deleting, func(a, b *waitingMessage) int {
		return compareArrival(a.record.version.Load(), b.record.version.Load())
	})
	var owners []crdt.DeleteOwner
	for _, message := range deleting {
		owners = append(owners, crdt.DeleteOwner{ID: message, Ranges: rangesForIDs(idsForRanges(message.deletes))})
	}
	if r.messages.pageApplies != nil {
		if raw, listed := r.messages.pageApplies.Load(origin); listed {
			if update, bytes := raw.([]byte); bytes {
				content, err := crdt.ContentIDsFromUpdateV1(update)
				if err != nil {
					panic(err)
				}
				if !content.Deletes.IsEmpty() {
					owners = append(owners, crdt.DeleteOwner{ID: arrivingDeletion{}, Ranges: rangesForIDs(content.Deletes)})
				}
			}
		}
	}
	return owners
}

func (r *roomRendering) measuredBefore() *measuredText {
	if r.rendering == nil {
		return r.limit
	}
	m := &measuredText{size: len(r.rendering.markdown), rendering: r.rendering, blocks: make([]crdt.SharedType, len(r.blocks))}
	for index, block := range r.blocks {
		m.blocks[index] = block.node
	}
	return m
}

func (r *roomRendering) beforeDeletion(view *crdt.ApplyView, step crdt.DeleteStep) any {
	if step.Index == 0 {
		r.messages.stepMeasured = 0
	}
	if r.messages.stepMeasured >= maxStepMeasuredBytes {
		return beforeDeletion{byItem: true}
	}
	blocks := make(map[crdt.SharedType]int)
	var scratch noteScratch
	view.EachStepItem(func(item crdt.DeletedItem) bool {
		if item.Parent == nil {
			return true
		}
		block, under := scratch.topLevelBlock(r.fragment, item.Parent)
		if block == nil {
			block = item.Type
		}
		if under && block != nil {
			blocks[block] = 0
		}
		return true
	})
	for block := range blocks {
		blocks[block] = r.stepBlockBytes(view, block)
	}
	return beforeDeletion{blocks: blocks}
}

func (r *roomRendering) afterDeletion(view *crdt.ApplyView, step crdt.DeleteStep) any {
	before, growth := step.Facts.(beforeDeletion), 0
	if before.byItem {
		var scratch noteScratch
		view.EachStepItem(func(item crdt.DeletedItem) bool {
			growth -= r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type)
			return true
		})
	}
	for block, size := range before.blocks {
		growth += r.stepBlockBytes(view, block) - size
	}
	return deletionMeasurement{growth: int64(growth)}
}

func besideBlock(block ...*pmdoc.Node) *pmdoc.Node {
	paragraph := func() *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}
	}
	return &pmdoc.Node{Type: "doc", Children: slices.Concat([]*pmdoc.Node{paragraph()}, block, []*pmdoc.Node{paragraph()})}
}

var besideBlockBytes = sync.OnceValue(func() int {
	text, err := pmdoc.Render(besideBlock())
	if err != nil {
		panic(err)
	}
	return len(text)
})

func (r *roomRendering) stepBlockBytes(view *crdt.ApplyView, block crdt.SharedType) (size int) {
	if view.Deleted(block) {
		return 0
	}
	r.paths.limitBlocks.Add(1)
	defer func() { r.messages.stepMeasured += size }()
	if element, ok := block.(*crdt.YXmlElement); ok {
		if tree, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
			if text, err := pmdoc.Render(besideBlock(tree)); err == nil {
				return len(text) - besideBlockBytes()
			}
		}
	}
	return brokenBytes(view, block)
}

func (r *roomRendering) judgeMessage(view *crdt.ApplyView, ids *crdt.IDSet, messages []*waitingMessage) error {
	landing := r.measureLanding(view, messages)
	measured := together(landing.clients)
	var size messageSize
	if len(messages) == 0 {
		size.awaitMarks(landing.different.bytes)
	}
	size = size.with(measured)
	text := int64(r.textBytes())
	prior := text
	for _, message := range messages {
		if message.size == nil {
			r.acceptLanding(messages, landing)
			return nil
		}
		prior -= message.size.growth
		size.visible += message.size.visible
		size.hidden += message.size.hidden
		size.repeated += message.size.repeated
	}
	if !size.overflows() &&
		(r.surelyFits(view, text, prior, size.visible) || r.textFits(view, landing, text-prior, size.visible)) {
		r.acceptLanding(messages, landing)
		return nil
	}
	r.messages.checked = false
	if ids.IsEmpty() {
		return errUncoveredText
	}
	var refused []crdt.ID
	for _, span := range guardedRangesOf(ids) {
		refused = append(refused, crdt.ID{Client: span.client, Clock: span.clock})
	}
	return &crdt.RefusedItemsError{Items: refused, Cause: &textLimitRefusal{
		text: int(text), inserted: insertedContent{shown: int(size.visible), hidden: int(size.hidden), repeated: int(size.repeated)},
	}}
}
