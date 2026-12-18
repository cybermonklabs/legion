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

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// queue and membership check therefore never see that load.
func (s *Service) installPageUpdateCheck(room string, doc *crdt.Doc) {
	fragment := doc.GetXmlFragment(fragmentName)
	doc.SetJudgedOrigins(s.judgedOrigin)
	doc.SetGuardedParking(true)
	doc.SetApplyCheck(insertedMembershipCheck(fragment, s.pageCheckJudged))
	doc.OnGuardedRefused(func(items []crdt.ID, cause error) { s.refuseGuardedLater(room, items, cause) })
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
			connection, actor = state.id, state.actor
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
		// The room refuses at once a page's later update of a suffix refused here
		// (refuseRefusedSuffixes); a room loaded from now on reads it from the store.
		if live := s.srv.GetDoc(room); live != nil {
			if instance := s.instanceOf(live); instance != nil {
				for _, id := range won {
					instance.refuseSuffix(id.Client, id.Clock)
				}
			}
		}
		if s.afterGuardedRefusal != nil {
			s.afterGuardedRefusal(room, won, err)
		}
	}()
}

// readRefusedSuffixes reads, by client, the first clock of each suffix the document refused
// (doc_refused_clients), nil for a document that refused none.
func readRefusedSuffixes(ctx context.Context, q store.Queryer, room string) (map[crdt.ClientID]uint64, error) {
	rows, err := q.Query(ctx, `select client, from_clock from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	var refused map[crdt.ClientID]uint64
	for rows.Next() {
		var client, from int64
		if err := rows.Scan(&client, &from); err != nil {
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		if refused == nil {
			refused = make(map[crdt.ClientID]uint64)
		}
		id := crdt.ClientID(uint64(client))
		if known, ok := refused[id]; !ok || uint64(from) < known {
			refused[id] = uint64(from)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return refused, nil
}

// refuseSuffix records that the document refused client's suffix from clock from on.
func (instance *roomInstance) refuseSuffix(client crdt.ClientID, from uint64) {
	instance.refusedMu.Lock()
	defer instance.refusedMu.Unlock()
	if instance.refused == nil {
		instance.refused = make(map[crdt.ClientID]uint64)
	}
	if known, ok := instance.refused[client]; !ok || from < known {
		instance.refused[client] = from
	}
}

// refusedSuffixesOf is, of the suffixes the instance knows refused, those ranges holds a struct
// of (refusedSuffixesIn).
func (instance *roomInstance) refusedSuffixesOf(ranges []guardedRange) [][2]uint64 {
	instance.refusedMu.Lock()
	defer instance.refusedMu.Unlock()
	return refusedSuffixesIn(instance.refused, ranges)
}

// refusedSuffixesIn is, of refused (by client, the first clock of each refused suffix), the
// suffixes ranges holds a struct of: each client with the first clock of its refused suffix,
// sorted by client; nil for none.
func refusedSuffixesIn(refused map[crdt.ClientID]uint64, ranges []guardedRange) [][2]uint64 {
	if len(refused) == 0 {
		return nil
	}
	hit := make(map[crdt.ClientID]uint64)
	for _, r := range ranges {
		if from, ok := refused[r.client]; ok && r.clock+r.length > from {
			hit[r.client] = from
		}
	}
	if len(hit) == 0 {
		return nil
	}
	pairs := make([][2]uint64, 0, len(hit))
	for _, client := range slices.Sorted(maps.Keys(hit)) {
		pairs = append(pairs, [2]uint64{uint64(client), hit[client]})
	}
	return pairs
}

// guardedPartRefused reports whether update, a guarded entry its append has just stored in part,
// holds a struct of a suffix the document refused, as doc_refused_clients records it once that
// append has returned. The append's cut read that table under the document's lock
// (cutRefusedGuards), so this read sees every refusal that cut a part of update. A refusal that
// committed after the cut counts as well, and so does a read that fails: each costs the frame only
// its 1, and the page sends its row again, which the room then refuses with the message.
func (s *Service) guardedPartRefused(room string, update []byte) bool {
	ranges, err := insertedRanges(update)
	if err != nil {
		s.log().Error("dispatch: read the structs of a guarded document update after its append", "room", room, "error", LoggedFault(err))
		return true
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		s.log().Error("dispatch: reach the document store after a guarded append", "room", room, "error", LoggedFault(err))
		return true
	}
	refused, err := readRefusedSuffixes(context.Background(), rooms, room)
	if err != nil {
		s.log().Error("dispatch: read the document's refused clients after a guarded append", "room", room, "error", LoggedFault(err))
		return true
	}
	return len(refusedSuffixesIn(refused, ranges)) > 0
}

// refuseRefusedSuffixes refuses at once a page's update that carries a struct of a suffix the
// document refused (roomInstance.refused), with the refusal message and the refused-update close,
// as a resent refused part is refused (refusePageUpdate). Such a struct waits for a refused one
// and can never integrate: guarded, it would be cut from its append, and its frame must get no 1
// (spec R1, R3), since the page deletes a row on a 1 and keeps a refused one as work it cannot
// send. An update ygo cannot decode is left to the apply, which refuses it.
func (s *Service) refuseRefusedSuffixes(info websocket.PeerUpdateInfo) error {
	instance := s.instanceOf(info.Doc)
	if instance == nil {
		return nil
	}
	instance.refusedMu.Lock()
	none := len(instance.refused) == 0
	instance.refusedMu.Unlock()
	if none {
		return nil
	}
	ranges, err := insertedRanges(info.Update)
	if err != nil {
		return nil
	}
	pairs := instance.refusedSuffixesOf(ranges)
	if len(pairs) == 0 {
		return nil
	}
	return s.refusedSuffixClose(info.Room, pairs)
}

// refusedSuffixClose is the close that refuses a page's frame for the refused suffixes pairs
// names, each a client and the first clock of its refused suffix: the refusal message, then the
// refused-update close.
func (s *Service) refusedSuffixClose(room string, pairs [][2]uint64) *websocket.PeerClose {
	// A slice of uint64 pairs always marshals.
	payload, _ := json.Marshal(pairs)
	s.log().Info("dispatch: refused a page's document update of a suffix the document refused",
		"room", room, "client", pairs[0][0], "from_clock", pairs[0][1])
	return &websocket.PeerClose{
		Code:      contracts.DocumentTooLargeCloseCode,
		Reason:    contracts.DocumentUpdateRefusedCloseReason,
		Stateless: contracts.DocumentUpdateRefusedMessagePrefix + string(payload),
	}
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
// document. judged is nil in production; a test records exactly the items the check visits.
func insertedMembershipCheck(fragment *crdt.YXmlFragment, judged func(crdt.InsertedItem)) func(any, *crdt.ApplyView) error {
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
						if rule = pmdoc.CheckAttribute(node.NodeName, item.Key, item.Content); rule != nil {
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

// restoreGuardedScratch judges only guarded landings. Durable bytes applied before or after it
// stay unjudged, and an incomplete group stays out of the scratch document's encodes.
func restoreGuardedScratch(doc *crdt.Doc, guarded []byte) error {
	if len(guarded) == 0 {
		return nil
	}
	fragment := doc.GetXmlFragment(fragmentName)
	doc.SetJudgedOrigins(isGuardedLanding)
	doc.SetApplyCheck(insertedMembershipCheck(fragment, nil))
	return doc.ApplyGuardedUpdateV1(guarded)
}
