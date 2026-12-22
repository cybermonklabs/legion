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
	"time"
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

// pageApply is what pageApplies holds for a page's origin while its apply runs: the schema version
// its page was admitted at (schemaPage.version), which the page apply check holds against the
// room's required version.
type pageApply struct {
	admitted int
}

// admittedOf is the version origin's page was admitted at, and whether origin is a page's apply
// now inside onPeerUpdate.
func (s *Service) admittedOf(origin any) (int, bool) {
	value, page := s.pageApplies.Load(origin)
	if !page {
		return 0, false
	}
	return value.(pageApply).admitted, true
}

// readFloorWriteTimeout bounds the page apply check's store of a document's read floor
// (raiseReadFloor): the wait for a rooms-pool connection and the statement together, since the
// check runs on whatever goroutine applies the frame, under the room's write lock, and has no
// request context. It runs on the service's clock (Deps.Clock), so a test that holds the write
// ends it by moving a fake past it.
const readFloorWriteTimeout = 5 * time.Second

// raiseReadFloor stores room's read floor at version, on the rooms pool (PgVersioned.RaiseReadFloor)
// under a context of its own bounded by readFloorWriteTimeout: the page apply check's write before
// a frame that introduces a content shape commits.
func (s *Service) raiseReadFloor(room string, version int) error {
	ctx, cancel := s.clock.WithTimeout(context.Background(), readFloorWriteTimeout)
	defer cancel()
	return s.persistence.RaiseReadFloor(ctx, room, version)
}

// installPageUpdateCheck runs after the room's trusted load. The judged-origin predicate, guarded
// queue and page apply check therefore never see that load. The check reads rendering's facts
// (roomFacts) and the counts it admits as held (roomRendering.sizeHolds), which the room's commit
// note keeps under the same lock, and stores the room's read floor through raiseReadFloor.
func (s *Service) installPageUpdateCheck(room string, doc *crdt.Doc, rendering *roomRendering) {
	fragment := doc.GetXmlFragment(fragmentName)
	rendering.sizeHolds = heldSizesOf(doc, fragment)
	doc.SetJudgedOrigins(s.judgedOrigin)
	doc.SetGuardedParking(true)
	doc.SetApplyCheck(pageCheck{
		fragment:   fragment,
		room:       rendering,
		holds:      rendering.sizeHolds,
		admittedOf: s.admittedOf,
		raiseFloor: func(version int) error { return s.raiseReadFloor(room, version) },
		judged:     s.pageCheckJudged,
	}.check)
	doc.OnGuardedRefused(func(items []crdt.ID, cause error) { s.refuseGuardedLater(room, items, cause) })
}

// heldSizes is each count outside the bound of a `minutes` attribute this build creates
// (pmdoc.SetOutsideBound) that a typed block of a document held when its check was installed, by
// the block's id and type, and then by the attribute's name. The check admits such a count where an
// update writes it on a block of that id and type: that write leaves the block's count unchanged,
// as when a browser moves a block, which it does by writing the block again with every attribute
// it held. The check refuses every other such count, as a write that sets or changes the
// attribute. The index gains no entry after the install, and the document's commit note drops an
// entry once a block of its id and type holds no count or one inside the bound (noteCommit), so no
// write sets a count back once a write has changed it. A nil index holds no entry.
type heldSizes struct {
	mu     sync.Mutex
	counts map[heldBlock]map[string][]float64
}

// heldBlock is a typed block's id and type, under which heldSizes keeps its counts.
type heldBlock struct{ id, typ string }

// heldSizesOf reads fragment, doc's, once for its heldSizes.
func heldSizesOf(doc *crdt.Doc, fragment *crdt.YXmlFragment) *heldSizes {
	holds := &heldSizes{counts: map[heldBlock]map[string][]float64{}}
	doc.View(func(view *crdt.ApplyView) {
		eachTypedElement(view, fragment, func(element *crdt.YXmlElement, id string) {
			for name, value := range view.XMLAttributes(element) {
				count, outside := pmdoc.SetOutsideBound(element.NodeName, name, value)
				if !outside {
					continue
				}
				block := heldBlock{id: id, typ: element.NodeName}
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

// noteCommit drops each entry whose attribute a block of its id and type, in the state view reads
// of fragment, holds no count outside the bound under: no value, or a count a write may set. A
// block that no element of the fragment is keeps its entries, so a block that a commit deletes and
// a later one writes again, as an undo does, keeps its count. It reads the whole fragment, each
// element against its own block's entries alone, and only while the index holds an entry.
func (h *heldSizes) noteCommit(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.counts) == 0 {
		return
	}
	eachTypedElement(view, fragment, func(element *crdt.YXmlElement, id string) {
		block := heldBlock{id: id, typ: element.NodeName}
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
	})
}

// eachTypedElement calls fn for each typed block of fragment, at any depth, that carries a block
// id, with that id, read through view.
func eachTypedElement(view *crdt.ApplyView, fragment *crdt.YXmlFragment, fn func(*crdt.YXmlElement, string)) {
	pending := []*crdt.YXmlFragment{fragment}
	for len(pending) > 0 {
		parent := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		parent.EachChild(func(_ int, child crdt.XMLNode) bool {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				return true
			}
			if pmdoc.IsTypedBlock(element.NodeName) {
				if id := blockIDOf(view, element); id != "" {
					fn(element, id)
				}
			}
			pending = append(pending, &element.YXmlFragment)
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

// roomFacts is what the page apply check reads of the room under the document's write lock, which
// the room's commit note keeps (roomRendering): the room's required version, and whether it holds
// a content shape.
type roomFacts interface {
	requiredVersion() int
	holdsShape(pmdoc.Element) bool
}

// staleFrameRefusal is the page apply check's refusal of a frame from a page admitted at admitted,
// below required, the room's required version: the page cannot represent everything the room
// holds, so nothing it sends may apply. onPeerUpdate revokes its admission and closes it.
type staleFrameRefusal struct {
	admitted, required int
}

func (r staleFrameRefusal) Error() string {
	return fmt.Sprintf("a page admitted at schema version %d sent a document update, and the document's read version is %d", r.admitted, r.required)
}

// floorWriteFailure is the page apply check's refusal of a page's frame that introduces a content
// shape of read version since, whose read floor the store did not take (err). onPeerUpdate closes
// the page with the transient DOC_BUSY, and its next try writes the floor again.
type floorWriteFailure struct {
	since int
	err   error
}

func (f floorWriteFailure) Error() string {
	return fmt.Sprintf("store the document's read floor at %d before the update that introduces its content: %v", f.since, f.err)
}

func (f floorWriteFailure) Unwrap() error { return f.err }

// pageCheck is the page apply check, which ygo runs for each judged apply under the document's
// write lock, after the update's delete set applies and before the commit; its refusal rolls the
// whole apply back. It is shared by live page applies and scratch reads of guarded history. Its
// membership step reads only inserted items and their parent chains, never a block's children or
// the whole document. holds is the counts outside the bound of a `minutes` attribute this build
// creates (pmdoc.SetOutsideBound) that the membership step admits as held (heldSizes), nil for
// none. raiseFloor stores the document's read floor, nil for a scratch, which stores none. judged
// is nil in production; a test records exactly the items the check visits.
type pageCheck struct {
	fragment   *crdt.YXmlFragment
	room       roomFacts
	holds      *heldSizes
	admittedOf func(origin any) (int, bool)
	raiseFloor func(version int) error
	judged     func(crdt.InsertedItem)
}

// check judges one apply, in this order: a drain of the ordinary pending queue passes; a page
// admitted below the room's required version is refused whatever it sends (staleFrameRefusal),
// which a guarded landing, having no page, skips; every inserted item the schema never admits is
// refused, and so is a content shape this build does not create into a room that holds none
// (pmdoc.AdmitsChildHolding), and a count outside a `minutes` attribute's bound that holds does
// not name; and an apply that inserts a content shape the room does not hold stores the document's
// read floor at that shape's read version before it commits, or is refused: a page's with
// floorWriteFailure, a guarded landing's with a plain error, on which ygo keeps its structs guarded
// for a later try rather than dropping them as it drops a refusal's items.
func (c pageCheck) check(origin any, view *crdt.ApplyView) error {
	if view.Drained() {
		// An ordinary drain contains only legacy or already durable, unjudged bytes. Guarded
		// content lands in a separate transaction, whose view is not a drain.
		return nil
	}
	admitted, page := c.admittedOf(origin)
	if page {
		if required := c.room.requiredVersion(); admitted < required {
			return staleFrameRefusal{admitted: admitted, required: required}
		}
	}
	introduced, err := c.membership(view)
	if err != nil || introduced == 0 || c.raiseFloor == nil {
		return err
	}
	if err := c.raiseFloor(introduced); err != nil {
		if page {
			return floorWriteFailure{since: introduced, err: err}
		}
		return fmt.Errorf("store the document's read floor at %d before a guarded landing that introduces its content: %w", introduced, err)
	}
	return nil
}

// membership judges every item the apply inserts against the schema's alphabets, and answers the
// highest read version among the content shapes it inserts that the room does not hold, 0 where it
// inserts none, or the refusal of the items it does not admit. A count an update writes outside
// the bound of a `minutes` attribute this build creates (pmdoc.SetOutsideBound) is refused unless
// holds says the block held it (heldSizes).
func (c pageCheck) membership(view *crdt.ApplyView) (introduced int, err error) {
	locations := membershipLocations{view: view, root: c.fragment, memo: make(map[crdt.SharedType]membershipLocation)}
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
			if c.judged != nil {
				c.judged(item)
			}
			// inserted, the description a refusal names, is built only for a refused item.
			var rule error
			var inserted string
			var since int
			switch node := parent.(type) {
			case *crdt.YXmlElement:
				if item.Key != "" {
					rule = pmdoc.CheckAttribute(node.NodeName, item.Key, item.Content)
					if count, outside := pmdoc.SetOutsideBound(node.NodeName, item.Key, item.Content); rule == nil && outside && !c.holds.holds(blockIDOf(view, node), node.NodeName, item.Key, count) {
						rule = pmdoc.SetOutsideBoundRefusal(node.NodeName, item.Key)
					}
					if rule != nil {
						inserted = fmt.Sprintf("attribute %q", item.Key)
					}
					break
				}
				inserted, rule, since = checkInsertedChild(node.NodeName, place.depth, item, c.room.holdsShape)
			case *crdt.YXmlFragment:
				inserted, rule, since = checkInsertedChild("", place.depth, item, c.room.holdsShape)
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
			introduced = max(introduced, since)
			if item.Type != nil && item.Key == "" {
				// Newly inserted types need not be in ChangedTypes. Their own inserted items
				// belong to this apply too, including a child of a newly inserted typed block.
				parents = append(parents, item.Type)
			}
		}
	}
	if len(refusal.failures) == 0 {
		return introduced, nil
	}
	ids := make([]crdt.ID, len(refusal.failures))
	for index, failure := range refusal.failures {
		ids[index] = failure.id
	}
	return 0, &crdt.RefusedItemsError{Items: ids, Cause: &refusal}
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
// describes it for a refusal; the description is empty when the child is admitted. A child that
// only a wider content rule parent's type declares admits is admitted where holds says the room
// holds that rule's shape, or where this build creates it (pmdoc.AdmitsChildHolding), and since is
// the read version of that shape where the room does not hold it, which the apply introduces;
// since is 0 for every other child.
func checkInsertedChild(parent string, depth int, item crdt.InsertedItem, holds func(pmdoc.Element) bool) (inserted string, rule error, since int) {
	var child string
	switch node := item.Type.(type) {
	case *crdt.YXmlElement:
		child = node.NodeName
	case *crdt.YXmlText:
		child = "text"
	default:
		return fmt.Sprintf("child %T", item.Content), fmt.Errorf("%w: unexpected yjs child %T", pmdoc.ErrSchema, item.Type), 0
	}
	admission := pmdoc.AdmitsChildHolding(parent, child, holds)
	if !admission.Admitted {
		if admission.Shape != (pmdoc.Element{}) {
			return fmt.Sprintf("child %q", child), fmt.Errorf("%w: node %q holds child %q only as %s, which this Dispatch build reads but cannot create yet",
				pmdoc.ErrSchema, parent, child, admission.Shape), 0
		}
		return fmt.Sprintf("child %q", child), fmt.Errorf("%w: node %q never admits child %q", pmdoc.ErrSchema, parent, child), 0
	}
	if err := pmdoc.DepthError(depth + 1); err != nil {
		return fmt.Sprintf("child %q", child), err, 0
	}
	if admission.Created {
		versions, _ := admission.Shape.ContentVersions()
		since = versions.Since
	}
	return "", nil, since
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

// restoreGuardedScratch judges only guarded landings, by the page apply check's membership step.
// It judges them against the content shapes doc's own tree holds before they land (scratchFacts):
// a cold read of the stored history then admits what the live room admits. It judges them too
// against the counts doc held when this first restored a part onto it (heldSizesOf), kept as a
// room keeps them: doc's commit note drops a count each commit changes, so a landing that a later
// durable row unblocks is judged against the counts that row left. Every later call on doc judges
// against that one index, which the note has kept (scratchSizes). Durable bytes applied before or
// after it stay unjudged, and an incomplete group stays out of the scratch document's encodes. doc
// is a copy no room serves, so it has no commit note of its own. A scratch stores no read floor:
// the live room's landing of the same bytes does.
func restoreGuardedScratch(doc *crdt.Doc, guarded []byte) error {
	if len(guarded) == 0 {
		return nil
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var facts scratchFacts
	if tree, err := pmdoc.Read(fragment); err == nil {
		_, facts = pmdoc.BlockFacts(tree)
	}
	var holds *heldSizes
	if listed, ok := scratchSizes.Load(weak.Make(doc)); ok {
		holds = listed.(*heldSizes)
	} else {
		holds = heldSizesOf(doc, fragment)
		doc.SetCommitNote(func(_ *crdt.Transaction, view *crdt.ApplyView) any {
			holds.noteCommit(view, fragment)
			return nil
		})
		listResident(&scratchSizes, doc, holds)
	}
	doc.SetJudgedOrigins(isGuardedLanding)
	doc.SetApplyCheck(pageCheck{fragment: fragment, room: facts, holds: holds, admittedOf: func(any) (int, bool) { return 0, false }}.check)
	return doc.ApplyGuardedUpdateV1(guarded)
}

// scratchFacts is the roomFacts of a document no room holds: the content shapes its tree holds,
// read once before the guarded bytes land, and none for a tree that does not read, as a room
// counts a block that does not read. A scratch judges guarded landings alone, which no page sent,
// so the check never reads its required version.
type scratchFacts []pmdoc.Element

func (f scratchFacts) requiredVersion() int { return 0 }

func (f scratchFacts) holdsShape(e pmdoc.Element) bool { return slices.Contains(f, e) }
