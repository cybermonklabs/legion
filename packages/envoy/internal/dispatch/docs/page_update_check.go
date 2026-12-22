package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// judgedOrigin selects only page applies and guarded landings for the bounded, checked path.
// Loads, catch-ups, relays and server writes stay on the unbounded, unjudged path. A
// landing's drain of the ordinary pending queue runs inside the landing's commit, where the check
// passes it (ApplyView.Drained), so those trusted bytes are not judged either.
func (s *Service) judgedOrigin(origin any) bool {
	if isGuardedLanding(origin) {
		return true
	}
	_, page := s.pageApplies.Load(origin)
	return page
}

func isGuardedLanding(origin any) bool {
	_, landing := origin.(*crdt.GuardedLanding)
	return landing
}

// installPageUpdateCheck runs after the room's trusted load. The judged-origin predicate, guarded
// queue and membership check therefore never see that load. It answers the counts the check admits
// as held (heldSizes), which the room's commit note keeps current (roomRendering.note).
func (s *Service) installPageUpdateCheck(room string, doc *crdt.Doc, issue string) *heldSizes {
	fragment := doc.GetXmlFragment(fragmentName)
	holds := heldSizesOf(doc, fragment, issue)
	doc.SetJudgedOrigins(s.judgedOrigin)
	doc.SetGuardedParking(true)
	doc.SetApplyCheck(insertedMembershipCheck(fragment, holds, s.pageCheckJudged))
	doc.OnGuardedRefused(func(items []crdt.ID, cause error) { s.refuseGuardedLater(room, items, cause) })
	return holds
}

// heldSizes indexes the sizes outside the write bound and the qualified references a block may
// keep. Both use the typed block's ID and attribute name. It remembers a deleted block for moves
// that cut and paste in separate commits. A commit refreshes references from changed live blocks
// and drops a size hold once a live block no longer has an out-of-bound value.
type heldSizes struct {
	mu     sync.Mutex
	counts map[heldBlock]map[string][]float64
	issue  string
	refs   issueTreeHolds
	// scanned is set only by tests, under the document lock.
	scanned func(full bool, id string)
}

// heldBlock is a typed block's id and type, under which heldSizes keeps its counts.
type heldBlock struct{ id, typ string }

// issueTreeHolds tracks the live elements of each typed ID that can carry qualified references.
// A task with only local needs is tracked by ID, but has no reference entries. The reverse map
// lets a deletion retire an element even after the CRDT has removed its ID attribute.
type issueTreeHolds struct {
	byBlock   map[heldBlock]issueTreeOwners
	byElement map[weak.Pointer[crdt.YXmlElement]]heldBlock
}

// The first slot is inline: only a repeated ID needs the extra slice. A first slot with no
// element holds the last values of a temporarily absent block.
type issueTreeOwners struct {
	first issueTreeOwner
	more  []issueTreeOwner
}

type issueTreeOwner struct {
	element weak.Pointer[crdt.YXmlElement]
	values  map[string][]string
}

func (g *issueTreeOwners) owner(element weak.Pointer[crdt.YXmlElement]) *issueTreeOwner {
	if g.first.element == (weak.Pointer[crdt.YXmlElement]{}) {
		g.first = issueTreeOwner{element: element}
	}
	if g.first.element == element {
		return &g.first
	}
	for i := range g.more {
		if g.more[i].element == element {
			return &g.more[i]
		}
	}
	g.more = append(g.more, issueTreeOwner{element: element})
	return &g.more[len(g.more)-1]
}

func (r *issueTreeHolds) forget(block heldBlock, element weak.Pointer[crdt.YXmlElement]) {
	delete(r.byElement, element)
	group := r.byBlock[block]
	if group.first.element == element {
		if len(group.more) == 0 {
			delete(r.byBlock, block)
			return
		}
		group.first = group.more[0]
		group.more = slices.Delete(group.more, 0, 1)
	} else if i := slices.IndexFunc(group.more, func(owner issueTreeOwner) bool { return owner.element == element }); i >= 0 {
		group.more = slices.Delete(group.more, i, i+1)
	}
	r.byBlock[block] = group
}

func (o issueTreeOwner) livesAt(view *crdt.ApplyView, id string) bool {
	element := o.element.Value()
	return element != nil && !view.Deleted(element) && blockIDOf(view, element) == id
}

func (o issueTreeOwner) departedValues(view *crdt.ApplyView) map[string][]string {
	if element := o.element.Value(); element != nil && !view.Deleted(element) {
		return nil // A rename is not a cut.
	}
	return o.values
}

// retire keeps a cut block's values only when its whole typed ID is absent. A surviving duplicate
// keeps its own values, not the deleted element's. Neither case needs to revisit other blocks.
func (r *issueTreeHolds) retire(view *crdt.ApplyView, element *crdt.YXmlElement) {
	key := weak.Make(element)
	block, ok := r.byElement[key]
	if !ok {
		return
	}
	group := r.byBlock[block]
	if group.first.livesAt(view, block.id) || slices.ContainsFunc(group.more, func(owner issueTreeOwner) bool {
		return owner.livesAt(view, block.id)
	}) {
		r.forget(block, key)
		return
	}
	kept := group.first.departedValues(view)
	delete(r.byElement, group.first.element)
	for _, owner := range group.more {
		delete(r.byElement, owner.element)
		if len(kept) == 0 {
			kept = owner.departedValues(view)
		}
	}
	if len(kept) == 0 {
		delete(r.byBlock, block)
	} else {
		r.byBlock[block] = issueTreeOwners{first: issueTreeOwner{values: kept}}
	}
}

// rememberIssueTree refreshes only canonical references into another issue. It still records the
// identity of a live task with no qualified references so that a cut cannot transfer another
// task's hold to it.
func (h *heldSizes) rememberIssueTree(view *crdt.ApplyView, element *crdt.YXmlElement, block heldBlock) {
	if h.issue == "" {
		return
	}
	names := pmdoc.IssueTreeAttributes(block.typ)
	if len(names) == 0 {
		return
	}
	key := weak.Make(element)
	if previous, ok := h.refs.byElement[key]; ok && previous != block {
		h.refs.forget(previous, key)
	}
	if block.id == "" {
		return
	}
	if h.refs.byBlock == nil {
		h.refs.byBlock = make(map[heldBlock]issueTreeOwners)
		h.refs.byElement = make(map[weak.Pointer[crdt.YXmlElement]]heldBlock)
	}
	h.refs.byElement[key] = block
	group := h.refs.byBlock[block]
	owner := group.owner(key)
	for _, name := range names {
		value, _ := view.XMLAttribute(element, name)
		refs := pmdoc.CrossIssueReferences(h.issue, value)
		if len(refs) == 0 {
			delete(owner.values, name)
			continue
		}
		if owner.values == nil {
			owner.values = make(map[string][]string)
		}
		owner.values[name] = refs
	}
	if len(owner.values) == 0 {
		owner.values = nil
	}
	h.refs.byBlock[block] = group
}

// references lets each live element keep only its own values. A new element may use the
// departed block's values if no old element of that ID survives in this update.
func (g issueTreeOwners) references(view *crdt.ApplyView, node *crdt.YXmlElement, id, attribute string) []string {
	if len(g.first.values) == 0 && len(g.more) == 0 {
		return nil
	}
	first := g.first.element.Value()
	if first == node {
		return g.first.values[attribute]
	}
	var held []string
	live := first != nil && !view.Deleted(first)
	if live {
		live = blockIDOf(view, first) == id
	} else {
		held = g.first.values[attribute]
	}
	for _, owner := range g.more {
		element := owner.element.Value()
		if element == node {
			return owner.values[attribute]
		}
		if element != nil && !view.Deleted(element) {
			live = live || blockIDOf(view, element) == id
		} else if len(held) == 0 {
			held = owner.values[attribute]
		}
	}
	if live {
		return nil
	}
	return held
}

func (h *heldSizes) checkIssueTree(view *crdt.ApplyView, node *crdt.YXmlElement, id, attribute string, value any) error {
	if h == nil || h.issue == "" {
		return nil
	}
	block := heldBlock{id: id, typ: node.NodeName}
	// The commit note has not indexed a rename yet. Only the same live element
	// can use its previous key; an inserted element must use the ID it presents.
	if len(h.refs.byElement) != 0 && slices.Contains(pmdoc.IssueTreeAttributes(block.typ), attribute) {
		if previous, ok := h.refs.byElement[weak.Make(node)]; ok {
			block = previous
		}
	}
	group := h.refs.byBlock[block]
	return pmdoc.CheckIssueTreeCreation(node.NodeName, attribute, id, h.issue, value, group.references(view, node, block.id, attribute))
}

// heldSizesOf reads fragment, doc's, once for its heldSizes.
func heldSizesOf(doc *crdt.Doc, fragment *crdt.YXmlFragment, issue string) *heldSizes {
	holds := &heldSizes{counts: map[heldBlock]map[string][]float64{}, issue: issue}
	doc.View(func(view *crdt.ApplyView) {
		holds.scan(view, fragment, func(element *crdt.YXmlElement, id string) {
			block := heldBlock{id: id, typ: element.NodeName}
			holds.rememberIssueTree(view, element, block)
			if id == "" {
				return
			}
			for name, value := range view.XMLAttributes(element) {
				count, outside := pmdoc.SetOutsideBound(element.NodeName, name, value)
				if !outside {
					continue
				}
				if holds.counts[block] == nil {
					holds.counts[block] = map[string][]float64{}
				}
				if !slices.Contains(holds.counts[block][name], count) {
					holds.counts[block][name] = append(holds.counts[block][name], count)
				}
			}
		})
	})
	return holds
}

// holds reports whether a block of id and type typ held count under attribute name.
func (h *heldSizes) holds(id, typ, name string, count float64) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.counts[heldBlock{id: id, typ: typ}][name], count)
}

// noteCommit shares one walk for both indexes over each changed live top-level subtree. An
// empty reference index is not a reason to skip: a trusted commit can add its first reference.
func (h *heldSizes) noteCommit(view *crdt.ApplyView, changes *noteScratch) {
	if h == nil || (len(changes.changed) == 0 && len(changes.removed) == 0) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.issue == "" && len(h.counts) == 0 {
		return
	}
	if len(h.refs.byElement) != 0 {
		for _, element := range changes.removed {
			h.refs.retire(view, element)
		}
	}
	refresh := func(element *crdt.YXmlElement, id string) {
		block := heldBlock{id: id, typ: element.NodeName}
		h.rememberIssueTree(view, element, block)
		if id == "" {
			return
		}
		names := h.counts[block]
		for name := range names {
			value, _ := view.XMLAttribute(element, name)
			if _, outside := pmdoc.SetOutsideBound(block.typ, name, value); !outside {
				delete(names, name)
			}
		}
		if len(names) == 0 {
			delete(h.counts, block)
		}
	}
	for block, elementChanged := range changes.changed {
		if element, ok := block.(*crdt.YXmlElement); ok && elementChanged && !view.Deleted(element) {
			h.scan(view, element, refresh)
		}
	}
}

// scan visits typed blocks. The root fragment is scanned at install; a commit starts
// at a changed element, which may itself be typed or may contain nested typed blocks.
func (h *heldSizes) scan(view *crdt.ApplyView, root crdt.SharedType, fn func(*crdt.YXmlElement, string)) {
	visit := func(element *crdt.YXmlElement) {
		if !pmdoc.IsTypedBlock(element.NodeName) {
			return
		}
		id := blockIDOf(view, element)
		if h.scanned != nil {
			h.scanned(false, id)
		}
		fn(element, id)
	}
	var fragment *crdt.YXmlFragment
	switch node := root.(type) {
	case *crdt.YXmlElement:
		visit(node)
		fragment = &node.YXmlFragment
	case *crdt.YXmlFragment:
		if h.scanned != nil {
			h.scanned(true, "")
		}
		fragment = node
	default:
		return
	}
	var stack [8]*crdt.YXmlFragment
	pending := append(stack[:0], fragment)
	for len(pending) > 0 {
		parent := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		parent.EachChild(func(_ int, child crdt.XMLNode) bool {
			if element, ok := child.(*crdt.YXmlElement); ok {
				visit(element)
				pending = append(pending, &element.YXmlFragment)
			}
			return true
		})
	}
}

// onRoomReady restores guarded bytes the load cut out. Persistence is registered by now, so a
// complete group's landing commit is stored as an ordinary durable update whose append moves the
// landed bytes out of their guarded rows (landedGuardRewrites).
func (s *Service) onRoomReady(room string, doc *crdt.Doc) {
	value, ok := s.roomLoads.Load(room)
	if !ok {
		return
	}
	guarded := value.(*roomLoad).takeGuarded()
	if len(guarded) == 0 {
		return
	}
	if err := doc.ApplyGuardedUpdateV1(guarded); err != nil {
		s.failRoom(room, fmt.Errorf("restore the document's guarded part: %w", err))
	}
}

// refusePageUpdate is the closing answer for an immediate membership refusal. Every other apply
// error returns unchanged, including decode failures and pending-queue overflow.
func (s *Service) refusePageUpdate(info websocket.PeerUpdateInfo, err error) error {
	// A RefusedItemsError wraps ErrApplyCheck: one in err makes err an apply check's refusal.
	var refused *crdt.RefusedItemsError
	if !errors.As(err, &refused) || len(refused.Items) == 0 {
		return err
	}
	pairs := refusedClientClocks(refused.Items)
	// A slice of uint64 pairs always marshals.
	payload, _ := json.Marshal(pairs)
	var connection uint64
	var actor any
	if info.Context != nil {
		if state, ok := info.Context.Value(connectionContextKey{}).(*connectionState); ok && state != nil {
			connection, actor = state.id, state.caller.Actor
		}
	}
	block, typ, inserted, rule := refusalLogFields(err, pairs[0][0])
	s.log().Warn("dispatch: refuse a page's document update that inserts what the Proof schema never admits",
		"room", info.Room, "connection", connection, "actor", actor, "client", pairs[0][0],
		"block", block, "type", typ, "inserted", inserted, "rule", rule, "error", LoggedError(err))
	return &websocket.PeerClose{
		Code:      contracts.DocumentTooLargeCloseCode,
		Reason:    contracts.DocumentUpdateRefusedCloseReason,
		Stateless: contracts.DocumentUpdateRefusedMessagePrefix + string(payload),
	}
}

func refusedClientClocks(items []crdt.ID) [][2]uint64 {
	clocks := refusedClocks(items)
	pairs := make([][2]uint64, 0, len(clocks))
	for _, client := range slices.Sorted(maps.Keys(clocks)) {
		pairs = append(pairs, [2]uint64{uint64(client), clocks[client]})
	}
	return pairs
}

// refusalLogFields is the block, type, insertion and rule of client's first item that err's
// membership refusal (pageUpdateRefusal) names, all empty when err holds no such refusal or it
// names no item of client. The rule is the item's refusal as its message words it, which names
// only the schema's elements and bounds, except for a refused attribute value
// (pmdoc.ErrAttributeValue): that message quotes the value the page wrote, so the rule is its
// refusal class (RefusalClass) instead.
func refusalLogFields(err error, client uint64) (block, typ, inserted, rule string) {
	var cause *pageUpdateRefusal
	if !errors.As(err, &cause) {
		return "", "", "", ""
	}
	for _, failure := range cause.failures {
		if uint64(failure.id.Client) != client {
			continue
		}
		if errors.Is(failure.rule, pmdoc.ErrAttributeValue) {
			return failure.block, failure.typ, failure.inserted, RefusalClass(failure.rule)
		}
		return failure.block, failure.typ, failure.inserted, failure.rule.Error()
	}
	return "", "", "", ""
}

// refuseGuardedLater runs on the landing's goroutine outside the document lock. The durable
// rewrite is moved off that goroutine and closes no peer: the parked part's page was already
// answered when its predecessor was absent. If shutdown is closing, a later judged load refuses
// the still-marked part again. items holds every struct the landing dropped, across both of its
// attempts. Each client's suffix from its first dropped clock can never integrate again, because a
// Yjs client's later clocks wait for that one.
func (s *Service) refuseGuardedLater(room string, items []crdt.ID, cause error) {
	if !s.admit(&s.refusals) {
		return
	}
	items = slices.Clone(items)
	go func() {
		defer s.refusals.Done()
		won, err := s.persistence.pgVersioned().RefuseGuarded(context.Background(), room, items, cause)
		if err != nil {
			s.log().Error("dispatch: store the refusal of a parked part of a page's document update", "room", room, "error", LoggedFault(err))
		}
		for _, id := range won {
			block, typ, inserted, rule := refusalLogFields(cause, uint64(id.Client))
			s.log().Warn("dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits",
				"room", room, "client", uint64(id.Client), "clock", id.Clock, "block", block, "type", typ,
				"inserted", inserted, "rule", rule, "error", LoggedError(cause))
		}
		if s.afterGuardedRefusal != nil {
			s.afterGuardedRefusal(room, won, err)
		}
	}()
}

// pageUpdateRefusal describes the inserted items the membership check refused. It holds no
// document handles: a guarded refusal is written to the store after the apply has returned.
type pageUpdateRefusal struct {
	failures []pageItemRefusal
}

type pageItemRefusal struct {
	id       crdt.ID
	block    string
	typ      string
	inserted string
	rule     error
}

func (r *pageUpdateRefusal) Error() string {
	var out strings.Builder
	for index, failure := range r.failures {
		if index > 0 {
			out.WriteString("; ")
		}
		fmt.Fprintf(&out, "block %q type %q item %d:%d inserts %s: %v", failure.block,
			failure.typ, failure.id.Client, failure.id.Clock, failure.inserted, failure.rule)
	}
	return out.String()
}

// insertedMembershipCheck is shared by live page applies and scratch reads of guarded history.
// It reads only inserted items and their parent chains, never a block's children or the whole
// document. A count an update writes outside the bound of a `minutes` attribute this build creates
// (pmdoc.SetOutsideBound) is refused unless holds says the block held it (heldSizes). judged is nil
// in production; a test records exactly the items the check visits.
func insertedMembershipCheck(fragment *crdt.YXmlFragment, holds *heldSizes, judged func(crdt.InsertedItem)) func(any, *crdt.ApplyView) error {
	return func(_ any, view *crdt.ApplyView) error {
		if view.Drained() {
			// An ordinary drain contains only legacy or already durable, unjudged bytes. Guarded
			// content lands in a separate transaction, whose view is not a drain.
			return nil
		}
		locations := membershipLocations{view: view, root: fragment, memo: make(map[crdt.SharedType]membershipLocation)}
		var refusal pageUpdateRefusal
		seen := make(map[crdt.SharedType]bool)
		parents := view.ChangedTypes()
		for at := 0; at < len(parents); at++ {
			parent := parents[at]
			if seen[parent] {
				continue
			}
			seen[parent] = true
			place := locations.of(parent)
			if !place.live {
				continue
			}
			for _, item := range view.Inserted(parent) {
				if arrivesDeleted(view, parent, item) {
					continue
				}
				if judged != nil {
					judged(item)
				}
				// inserted, the description a refusal names, is built only for a refused item.
				var rule error
				var inserted string
				switch node := parent.(type) {
				case *crdt.YXmlElement:
					if item.Key != "" {
						rule = pmdoc.CheckAttribute(node.NodeName, item.Key, item.Content)
						if count, outside := pmdoc.SetOutsideBound(node.NodeName, item.Key, item.Content); rule == nil && outside && !holds.holds(blockIDOf(view, node), node.NodeName, item.Key, count) {
							rule = pmdoc.SetOutsideBoundRefusal(node.NodeName, item.Key)
						}
						if rule == nil {
							rule = holds.checkIssueTree(view, node, place.block, item.Key, item.Content)
						}
						if rule != nil {
							inserted = fmt.Sprintf("attribute %q", item.Key)
						}
						break
					}
					inserted, rule = checkInsertedChild(node.NodeName, place.depth, item)
				case *crdt.YXmlFragment:
					inserted, rule = checkInsertedChild("", place.depth, item)
				case *crdt.YXmlText:
					if item.Key != "" {
						// The reader ignores keyed entries on a text.
						continue
					}
					switch content := item.Content.(type) {
					case *crdt.ContentFormat:
						if content.Val == nil {
							continue // A null format ends a mark; it inserts no mark.
						}
						if rule = pmdoc.CheckMark(place.typ, content.Key, content.Val); rule != nil {
							inserted = fmt.Sprintf("mark %q", content.Key)
						}
					case *crdt.ContentString:
						if content.Str == "" {
							continue
						}
						inserted, rule = "text", checkInsertedText(place.typ, place.depth)
					case *crdt.ContentEmbed:
						if _, text := content.Val.(string); text {
							rule = checkInsertedText(place.typ, place.depth)
						} else {
							rule = fmt.Errorf("%w: unsupported yjs text embed %T", pmdoc.ErrSchema, content.Val)
						}
						if rule != nil {
							inserted = fmt.Sprintf("text embed %T", content.Val)
						}
					default:
						// As readUnsharedText does, ignore non-text content wrappers.
						continue
					}
				default:
					continue // The fragment's reader does not descend into other shared types.
				}
				if rule != nil {
					refusal.failures = append(refusal.failures, pageItemRefusal{
						id: item.ID, block: place.block, typ: place.typ, inserted: inserted, rule: rule,
					})
				}
				if item.Type != nil && item.Key == "" {
					// Newly inserted types need not be in ChangedTypes. Their own inserted items
					// belong to this apply too, including a child of a newly inserted typed block.
					parents = append(parents, item.Type)
				}
			}
		}
		if len(refusal.failures) == 0 {
			return nil
		}
		ids := make([]crdt.ID, len(refusal.failures))
		for index, failure := range refusal.failures {
			ids[index] = failure.id
		}
		return &crdt.RefusedItemsError{Items: ids, Cause: &refusal}
	}
}

// arrivesDeleted reports whether item is deleted as the apply leaves it: such an item inserts
// nothing, and the check refuses only what an update inserts, never a deletion. The fork applies
// the update's delete set before the check runs. The view tells deletion for collected content
// (crdt.ContentDeleted, always deleted), for a node by its containing item, and for a plain
// attribute value by the element's live value for that key. It gives none for a raw content
// child, a content wrapper set as an attribute, or an uncollected item that holds no type under a
// text, such as a mark's format item or an embed: a text is not a *crdt.YXmlElement, so this
// function never reads such an item as a plain attribute value. Those items are still judged, and
// an invalid one is refused (TestAPageUpdateStillJudgesDeletedItemsWithoutDeletionState): no Yjs
// XML type writes the first two, and the editor writes no embed and no invalid mark.
func arrivesDeleted(view *crdt.ApplyView, parent crdt.SharedType, item crdt.InsertedItem) bool {
	if _, deleted := item.Content.(*crdt.ContentDeleted); deleted {
		return true
	}
	if item.Type != nil {
		return view.Deleted(item.Type)
	}
	element, ok := parent.(*crdt.YXmlElement)
	if !ok || item.Key == "" {
		return false
	}
	// XMLAttribute reads plain values, not content wrappers. A live wrapper must still be judged.
	if _, wrapped := item.Content.(crdt.Content); wrapped {
		return false
	}
	value, live := view.XMLAttribute(element, item.Key)
	return !live || !sameAttributeValue(value, item.Content)
}

// sameAttributeValue reports whether a and b, two values ygo decoded for one key, are the same
// value. A NaN is never equal to itself, and ygo decodes one as it was sent, so two NaNs are the
// same value here; otherwise a live NaN would read as replaced, and the check would skip it. A map
// or a slice read twice from one item is the same reference, which reflect.DeepEqual takes as
// equal at once.
func sameAttributeValue(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && math.IsNaN(x) && math.IsNaN(y)
	case float32:
		y, ok := b.(float32)
		return ok && math.IsNaN(float64(x)) && math.IsNaN(float64(y))
	}
	return false
}

// checkInsertedChild judges item, a child inserted under a node of type parent at depth, and
// describes it for a refusal; the description is empty when the child is admitted.
func checkInsertedChild(parent string, depth int, item crdt.InsertedItem) (string, error) {
	var child string
	switch node := item.Type.(type) {
	case *crdt.YXmlElement:
		child = node.NodeName
	case *crdt.YXmlText:
		child = "text"
	default:
		return fmt.Sprintf("child %T", item.Content), fmt.Errorf("%w: unexpected yjs child %T", pmdoc.ErrSchema, item.Type)
	}
	if !pmdoc.AdmitsChild(parent, child) {
		return fmt.Sprintf("child %q", child), fmt.Errorf("%w: node %q never admits child %q", pmdoc.ErrSchema, parent, child)
	}
	if err := pmdoc.DepthError(depth + 1); err != nil {
		return fmt.Sprintf("child %q", child), err
	}
	return "", nil
}

func checkInsertedText(parent string, depth int) error {
	if !pmdoc.AdmitsChild(parent, "text") {
		return fmt.Errorf("%w: node %q never admits text", pmdoc.ErrSchema, parent)
	}
	return pmdoc.DepthError(depth)
}

type membershipLocation struct {
	live  bool
	depth int
	typ   string
	block string
}

type membershipLocations struct {
	view *crdt.ApplyView
	root crdt.SharedType
	memo map[crdt.SharedType]membershipLocation
}

// of remembers every type on a parent walk. In particular, a nested deletion is visited once,
// not once per deleted descendant, even when legacy content is far deeper than the read bound.
func (m *membershipLocations) of(node crdt.SharedType) membershipLocation {
	var chain []crdt.SharedType
	var place membershipLocation
	for node != nil {
		if node == m.root {
			place.live = true
			break
		}
		if known, ok := m.memo[node]; ok {
			place = known
			break
		}
		chain = append(chain, node)
		if m.view.Deleted(node) {
			break
		}
		node = node.Parent()
	}
	for index := len(chain) - 1; index >= 0; index-- {
		node := chain[index]
		place.depth++
		if element, ok := node.(*crdt.YXmlElement); ok {
			place.typ = element.NodeName
			if id, ok := m.view.XMLAttribute(element, pmdoc.BlockIDAttr); ok {
				if block, ok := id.(string); ok {
					place.block = block
				}
			}
		}
		m.memo[node] = place
	}
	return place
}

// scratchSizes lists the heldSizes of each scratch document restoreGuardedScratch has judged a
// landing on, under the document, weakly (listResident): a fold replays many rows onto one
// document and restores each row's guarded part, and the counts held and dropped at the first
// must outlast the calls after it, or a later call would admit a count an earlier one revoked.
var scratchSizes sync.Map

// restoreGuardedScratch judges only guarded landings, against the counts doc held when this first
// restored a part onto it (heldSizesOf), kept as a room keeps them: doc's commit note drops a
// count each commit changes, so a landing that a later durable row unblocks is judged against the
// counts that row left. Every later call on doc judges against that one index, which the note has
// kept (scratchSizes). Durable bytes applied before or after it stay unjudged, and an incomplete
// group stays out of the scratch document's encodes. doc is a copy no room serves, so it has no
// commit note of its own.
func restoreGuardedScratch(doc *crdt.Doc, guarded []byte, issue string) error {
	if len(guarded) == 0 {
		return nil
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var holds *heldSizes
	if listed, ok := scratchSizes.Load(weak.Make(doc)); ok {
		holds = listed.(*heldSizes)
	} else {
		holds = heldSizesOf(doc, fragment, issue)
		var scratch noteScratch
		doc.SetCommitNote(func(_ *crdt.Transaction, view *crdt.ApplyView) any {
			defer scratch.clear()
			scratch.collectChanged(view, fragment)
			holds.noteCommit(view, &scratch)
			return nil
		})
		listResident(&scratchSizes, doc, holds)
	}
	doc.SetJudgedOrigins(isGuardedLanding)
	doc.SetApplyCheck(insertedMembershipCheck(fragment, holds, nil))
	return doc.ApplyGuardedUpdateV1(guarded)
}
