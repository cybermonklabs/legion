package docs

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) judgedOrigin(origin any) bool {
	return isGuardedLanding(origin) || s.isPageApply(origin)
}

func (s *Service) isPageApply(origin any) bool {
	_, page := s.pageApplies.Load(origin)
	return page
}

var pageRoots = []string{fragmentName, marksMapName}

func (s *Service) allowedRoots(origin any) []string {
	if s.isPageApply(origin) {
		return pageRoots
	}
	return nil
}

func isGuardedLanding(origin any) bool {
	_, landing := origin.(*crdt.GuardedLanding)
	return landing
}

var errOutsidePageRoots = errors.New("a page writes the text and the marks of a document only")

func landedRootsCheck(doc *crdt.Doc, next func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	roots := []crdt.SharedType{doc.GetXmlFragment(fragmentName), doc.GetMap(marksMapName)}
	return func(origin any, view *crdt.ApplyView) error {
		if !isGuardedLanding(origin) || view.Drained() {
			return next(origin, view)
		}
		outside := make(map[crdt.ID]struct{})
		view.EachInserted(func(item crdt.InsertedItem) bool {
			outside[item.ID] = struct{}{}
			return true
		})
		known := make(map[crdt.SharedType]crdt.SharedType)
		for _, changed := range view.ChangedTypes() {
			if !slices.Contains(roots, rootAbove(known, changed)) {
				continue
			}
			for item := range view.InsertedUnder(changed) {
				delete(outside, item.ID)
			}
		}
		if len(outside) == 0 {
			return next(origin, view)
		}
		var refusal pageUpdateRefusal
		ids := slices.SortedFunc(maps.Keys(outside), func(a, b crdt.ID) int {
			return cmp.Or(cmp.Compare(a.Client, b.Client), cmp.Compare(a.Clock, b.Clock))
		})
		for _, id := range ids {
			refusal.failures = append(refusal.failures, pageItemRefusal{id: id, inserted: "content", rule: errOutsidePageRoots})
		}
		return &crdt.RefusedItemsError{Items: ids, Cause: &refusal}
	}
}

func rootAbove(known map[crdt.SharedType]crdt.SharedType, node crdt.SharedType) crdt.SharedType {
	root := node
	var passed []crdt.SharedType
	for root != nil {
		if above, walked := known[root]; walked {
			root = above
			break
		}
		passed = append(passed, root)
		parent := root.Parent()
		if parent == nil {
			break
		}
		root = parent
	}
	for _, below := range passed {
		known[below] = root
	}
	return root
}

func (s *Service) installPageUpdateCheck(room string, doc *crdt.Doc) *heldSizes {
	fragment := doc.GetXmlFragment(fragmentName)
	holds := heldSizesOf(doc, fragment)
	doc.SetJudgedOrigins(s.judgedOrigin)
	doc.SetGuardedParking(true)
	doc.SetAllowedRoots(s.allowedRoots)
	doc.SetApplyCheck(landedRootsCheck(doc, insertedMembershipCheck(fragment, holds, &s.serviceSeams)))
	doc.OnGuardedRefused(func(items []crdt.ID, cause error) { s.refuseGuardedLater(room, items, cause) })
	return holds
}

type scratchPageOrigin struct{ update []byte }

func (s *Service) checkScratchPageUpdate(doc *crdt.Doc, update []byte) error {
	origin := &scratchPageOrigin{update: update}
	fragment := doc.GetXmlFragment(fragmentName)
	doc.SetJudgedOrigins(func(applying any) bool { return applying == origin })
	doc.SetAllowedRoots(func(applying any) []string {
		if applying == origin {
			return pageRoots
		}
		return nil
	})
	doc.SetApplyCheck(landedRootsCheck(doc, insertedMembershipCheck(fragment, heldSizesOf(doc, fragment), &s.serviceSeams)))
	return crdt.ApplyUpdateV1(doc, update, origin)
}

type heldSizes struct {
	mu     sync.Mutex
	counts map[heldBlock]map[string][]float64
}

type heldBlock struct{ id, typ string }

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

func (h *heldSizes) holds(id, typ, name string, count float64) bool {
	if h == nil || id == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.counts[heldBlock{id: id, typ: typ}][name], count)
}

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

func (s *Service) onRoomReady(room string, doc *crdt.Doc) {
	value, ok := s.roomLoads.Load(room)
	if !ok {
		return
	}
	guarded, attempt := value.(*roomLoad).takeGuarded()
	if len(guarded) == 0 {
		return
	}
	if err := doc.ApplyGuardedUpdateV1(guarded); err != nil {
		s.failRoomOf(attempt, room, fmt.Errorf("restore the document's guarded part: %w", err))
	}
}

func (s *Service) refusePageUpdate(info websocket.PeerUpdateInfo, err error) error {
	var refused *crdt.RefusedItemsError
	if !errors.As(err, &refused) || len(refused.Items) == 0 {
		return err
	}
	pairs := refusedClientClocks(refused.Items)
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

func (s *Service) refuseGuardedLater(room string, items []crdt.ID, cause error) {
	if !s.admit(&s.refusals) {
		return
	}
	items = slices.Clone(items)
	go func() {
		defer s.refusals.Done()
		won, refused, err := s.persistence.pgVersioned().RefuseGuarded(context.Background(), room, items, cause)
		if err != nil {
			s.log().Error("dispatch: store the refusal of a parked part of a page's document update", "room", room, "error", LoggedFault(err))
		}
		for _, id := range won {
			block, typ, inserted, rule := refusalLogFields(cause, uint64(id.Client))
			s.log().Warn("dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits",
				"room", room, "client", uint64(id.Client), "clock", id.Clock, "block", block, "type", typ,
				"inserted", inserted, "rule", rule, "error", LoggedError(cause))
		}
		instance := s.liveInstance(room)
		if load := s.currentLoad(room); instance == nil && load != nil {
			instance = load.refuse(refused)
		}
		if instance != nil {
			for _, id := range refused {
				s.refuseSuffix(instance, id.Client, id.Clock)
			}
		}
		s.serviceSeams.runAfterGuardedRefusal(room, won, err)
	}()
}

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

type roomClients struct {
	retired map[crdt.ClientID]struct{}
	mu      sync.Mutex
	refused map[crdt.ClientID]uint64
}

func (c *roomClients) count() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return int64(len(c.retired) + len(c.refused))
}

func (c *roomClients) refuse(client crdt.ClientID, from uint64) (refusedFrom uint64, added bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused == nil {
		c.refused = make(map[crdt.ClientID]uint64)
	}
	known, refused := c.refused[client]
	if !refused || from < known {
		c.refused[client] = from
	}
	return c.refused[client], !refused
}

func (c *roomClients) refusesNone() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.refused) == 0
}

func (c *roomClients) refusedIn(ranges []guardedRange) [][2]uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return refusedSuffixesIn(c.refused, ranges)
}

func (s *Service) refuseSuffix(instance *roomInstance, client crdt.ClientID, from uint64) {
	if clients := instance.clients.Value(); clients != nil {
		refusedFrom, added := clients.refuse(client, from)
		if added {
			s.raiseCharge(instance.resident, roomHeapPerClient)
		}
		from = refusedFrom
	}
	instance.refusedSuffix(client, from)
}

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

func (s *Service) refuseRefusedSuffixes(info websocket.PeerUpdateInfo) error {
	clients := s.clientsOf(info.Doc)
	if clients == nil || clients.refusesNone() {
		return nil
	}
	ranges, err := insertedRanges(info.Update)
	if err != nil {
		return nil
	}
	pairs := clients.refusedIn(ranges)
	if len(pairs) == 0 {
		return nil
	}
	return s.refusedSuffixClose(info.Room, pairs)
}

func (s *Service) refusedSuffixClose(room string, pairs [][2]uint64) *websocket.PeerClose {
	payload, _ := json.Marshal(pairs)
	s.log().Info("dispatch: refused a page's document update of a suffix the document refused",
		"room", room, "client", pairs[0][0], "from_clock", pairs[0][1])
	return &websocket.PeerClose{
		Code:      contracts.DocumentTooLargeCloseCode,
		Reason:    contracts.DocumentUpdateRefusedCloseReason,
		Stateless: contracts.DocumentUpdateRefusedMessagePrefix + string(payload),
	}
}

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

func unknownElementIn(err error) error {
	var refusal *pageUpdateRefusal
	if !errors.As(err, &refusal) {
		return nil
	}
	for _, failure := range refusal.failures {
		if errors.Is(failure.rule, pmdoc.ErrUnknownElement) {
			return failure.rule
		}
	}
	return nil
}

func insertedMembershipCheck(fragment *crdt.YXmlFragment, holds *heldSizes, hooks *serviceSeams) func(any, *crdt.ApplyView) error {
	return func(_ any, view *crdt.ApplyView) error {
		if view.Drained() {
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
				hooks.runPageCheckJudged(item)
				var rule error
				var inserted string
				switch node := parent.(type) {
				case *crdt.YXmlElement:
					if item.Key != "" {
						rule = pmdoc.CheckAttribute(node.NodeName, item.Key, item.Content)
						if count, outside := pmdoc.SetOutsideBound(node.NodeName, item.Key, item.Content); rule == nil && outside && !holds.holds(blockIDOf(view, node), node.NodeName, item.Key, count) {
							rule = pmdoc.SetOutsideBoundRefusal(node.NodeName, item.Key)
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
						continue
					}
					switch content := item.Content.(type) {
					case *crdt.ContentFormat:
						if content.Val == nil {
							continue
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
						continue
					}
				default:
					continue
				}
				if rule != nil {
					refusal.failures = append(refusal.failures, pageItemRefusal{
						id: item.ID, block: place.block, typ: place.typ, inserted: inserted, rule: rule,
					})
				}
				if item.Type != nil && item.Key == "" {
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
	if _, wrapped := item.Content.(crdt.Content); wrapped {
		return false
	}
	value, live := view.XMLAttribute(element, item.Key)
	return !live || !sameAttributeValue(value, item.Content)
}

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
	if err := pmdoc.ChildError(parent, child); err != nil {
		return fmt.Sprintf("child %q", child), err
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

var scratchSizes sync.Map

func restoreGuardedScratch(doc *crdt.Doc, guarded []byte) error {
	if len(guarded) == 0 {
		return nil
	}
	fragment := doc.GetXmlFragment(fragmentName)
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
	doc.SetApplyCheck(landedRootsCheck(doc, insertedMembershipCheck(fragment, holds, nil)))
	return doc.ApplyGuardedUpdateV1(guarded)
}
