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

const (
	maxSplits   = 1 << 21
	maxSearched = 1 << 20
)

func splitBudget(any) crdt.ApplyBudget {
	return crdt.ApplyBudget{Decoded: -1, Structs: -1, Bytes: -1, Split: maxSplits}
}

func searchBudget(any) int { return maxSearched }

func boundWork(doc *crdt.Doc) {
	doc.SetJudgedOrigins(isGuardedLanding)
	doc.SetApplyBudget(splitBudget)
	doc.SetIntegrateScanBudget(searchBudget)
}

func (r *roomRendering) splitBudget(givenUp func(map[crdt.ClientID][]crdt.ClockRange)) func(any) crdt.ApplyBudget {
	return func(origin any) crdt.ApplyBudget {
		budget := splitBudget(origin)
		budget.GivenUp = givenUp
		budget.HeldMessages = func() []crdt.GuardedMessage {
			r.messages.mu.Lock()
			defer r.messages.mu.Unlock()
			return guardedMessages(r.waitingInOrder())
		}
		return budget
	}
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
	judge := s.renderingOf(doc)
	if judge == nil {
		judge = measuredTextJudge(doc, fragment)
	}
	doc.SetJudgedOrigins(s.judgedOrigin)
	doc.SetGuardedParking(true)
	doc.SetAllowedRoots(s.allowedRoots)
	doc.SetIntegrateScanBudget(searchBudget)
	doc.SetApplyBudget(judge.splitBudget(func(clocks map[crdt.ClientID][]crdt.ClockRange) {
		ranges := 0
		for _, spans := range clocks {
			ranges += len(spans)
		}
		s.log().Warn("dispatch: a document gave up deletions that waited, since their cuts would pass the bound", "room", room, "ranges", ranges)
	}))
	doc.SetApplyCheck(s.refuseWholeMessage(room, judge, refusedSuffixCheck(judge,
		landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, &s.serviceSeams, judge), judge)))))
	if judge.recordsFacts && judge.instance != nil {
		judge.replayInStages(doc)
	}
	doc.SetGuardedRefusalNote(func(view *crdt.ApplyView, items []crdt.ID, cause error) {
		s.refuseMessages(room, judge, judge.refusedBy(items, nil),
			refusalDecision{items: items, cause: cause, alone: refusesOnlyItems(cause), applied: view.StateVector()})
		judge.messages.shrank = true
		judge.reportProgress()
	})
	return holds
}

func refusedSuffixCheck(judge *roomRendering, check func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		if view.Drained() {
			return check(origin, view)
		}
		err := judge.refusedAgain(origin, view)
		if err == nil {
			err = check(origin, view)
		}
		if landing, lands := origin.(*crdt.GuardedLanding); lands {
			judge.noteLosses(landing, err)
		}
		return err
	}
}

func refusesOnlyItems(cause error) bool {
	var again *refusedSuffixError
	return textLimitRefusalIn(cause) == nil && !errors.As(cause, &again)
}

type refusedSuffixError struct {
	pairs    [][2]uint64
	tooLarge bool
}

// Error starts with the close reason of a refusal for size, as textLimitRefusal's does:
// doc_refused_clients stores it, and storedForSize reads that first word.
func (r *refusedSuffixError) Error() string {
	text := fmt.Sprintf("the document refused an earlier part of this edit: %v", r.pairs)
	if r.tooLarge {
		return contracts.DocumentTooLargeCloseReason + ": " + text
	}
	return text
}

func (r *roomRendering) refusedAgain(origin any, view *crdt.ApplyView) error {
	landing, lands := origin.(*crdt.GuardedLanding)
	if losing := lands && r.messages.losses.landing == landing; !losing && !r.instance.refusesAny() {
		return nil
	}
	var ranges []guardedRange
	view.EachInserted(func(item crdt.InsertedItem) bool {
		ranges = append(ranges, guardedRange{client: item.ID.Client, clock: item.ID.Clock, length: insertedLength(item)})
		return true
	})
	if lands {
		if err := r.messageRefusedAgain(landing, ranges); err != nil {
			return err
		}
	}
	pairs := r.instance.refusedSuffixesOf(ranges)
	if len(pairs) == 0 {
		return nil
	}
	from := make(map[crdt.ClientID]uint64, len(pairs))
	for _, pair := range pairs {
		from[crdt.ClientID(pair[0])] = pair[1]
	}
	var items []crdt.ID
	for _, span := range ranges {
		if clock, refused := from[span.client]; refused && span.clock+span.length > clock {
			items = append(items, crdt.ID{Client: span.client, Clock: max(span.clock, clock)})
		}
	}
	return &crdt.RefusedItemsError{Items: items, Cause: &refusedSuffixError{pairs: pairs, tooLarge: r.refusedForSize(pairs)}}
}

func (r *roomRendering) messageRefusedAgain(landing *crdt.GuardedLanding, ranges []guardedRange) error {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	if landing.Message == nil {
		for _, message := range r.messages.waiting {
			if r.refusalOf(landing, message) != nil && rangesMeet(message.ranges, ranges) {
				return holdMessages(r.waitingInOrder())
			}
		}
		return nil
	}
	message := landingMessage(landing)
	if message == nil {
		return nil
	}
	cause := r.refusalOf(landing, message)
	if cause == nil {
		return nil
	}
	return &crdt.RefusedItemsError{Items: firstClocks(message.ranges), Cause: cause}
}

func (r *roomRendering) refusalOf(landing *crdt.GuardedLanding, message *waitingMessage) *refusedSuffixError {
	if pairs := r.instance.refusedSuffixesOf(message.ranges); len(pairs) > 0 {
		return &refusedSuffixError{pairs: pairs, tooLarge: r.refusedForSize(pairs)}
	}
	if r.messages.losses.landing != landing {
		return nil
	}
	return r.messages.losses.messages[message]
}

func (r *roomRendering) knowRefused(items []crdt.ID, cause error) {
	clocks := refusedClocks(items)
	var again *refusedSuffixError
	switch {
	case textLimitRefusalIn(cause) != nil:
		r.noteRefusedForSize(slices.Collect(maps.Keys(clocks)))
	case errors.As(cause, &again) && again.tooLarge:
		others := maps.Clone(clocks)
		for _, pair := range again.pairs {
			delete(others, crdt.ClientID(pair[0]))
		}
		r.noteRefusedForSize(slices.Collect(maps.Keys(others)))
	}
	if r.instance == nil {
		return
	}
	for client, from := range clocks {
		r.instance.knowRefused(client, from)
	}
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
	if err := s.applyStoredGuarded(doc, value.(*roomLoad).takeGuarded()); err != nil {
		s.failRoom(room, fmt.Errorf("restore the document's guarded part: %w", err))
	}
}

func (s *Service) applyStoredGuarded(live *crdt.Doc, guarded guardedPart) error {
	if len(guarded.update) == 0 && len(guarded.messages) == 0 {
		return nil
	}
	if rendering := s.renderingOf(live); rendering != nil {
		rendering.awaitMessages(guarded.messages)
		if slices.ContainsFunc(guarded.messages, waitingMessage.unfinished) {
			rendering.replayInStages(live)
		}
	}
	if err := restoreHeldDeletions(live, guarded.messages); err != nil || len(guarded.update) == 0 {
		return err
	}
	return live.ApplyGuardedUpdateV1(guarded.update)
}

func (s *Service) refusePageUpdate(info websocket.PeerUpdateInfo, answer error) error {
	var partial *crdt.PartialApplyError
	if errors.As(answer, &partial) && partial.Panic != nil {
		s.log().Error("dispatch: a part of a page's document update is saved and the check of the rest failed", "room", info.Room, "panic", partial.Panic)
	}
	err := s.refusePastWork(info, frameRefusal(answer))
	var decided *decidedRefusal
	if errors.As(err, &decided) {
		if err := <-decided.stored; err != nil {
			return fmt.Errorf("store the refusal of a page's document update: %w", err)
		}
	}
	var again *refusedSuffixError
	if errors.As(err, &again) {
		return s.refusedSuffixClose(info, again.pairs)
	}
	var refused *crdt.RefusedItemsError
	if !errors.As(err, &refused) || len(refused.Items) == 0 {
		return answer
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
	tooLarge := textLimitRefusalIn(err)
	if tooLarge != nil {
		s.log().Warn("dispatch: refuse a page's document update that takes the document past its size limit",
			"room", info.Room, "connection", connection, "actor", actor, "client", pairs[0][0], "error", tooLarge)
	} else if pastWork(err) {
		s.log().Warn("dispatch: refuse a page's document update whose work passes the bound on one message",
			"room", info.Room, "connection", connection, "actor", actor, "client", pairs[0][0], "error", LoggedError(err))
	} else {
		block, typ, inserted, rule := refusalLogFields(err, pairs[0][0])
		s.log().Warn("dispatch: refuse a page's document update that inserts what the Proof schema never admits",
			"room", info.Room, "connection", connection, "actor", actor, "client", pairs[0][0],
			"block", block, "type", typ, "inserted", inserted, "rule", rule, "error", LoggedError(err))
	}
	return &websocket.PeerClose{
		Code:      contracts.DocumentTooLargeCloseCode,
		Reason:    refusalReason(socketAdmissionOf(info.Context), tooLarge != nil),
		Stateless: contracts.DocumentUpdateRefusedMessagePrefix + string(payload),
	}
}

func pastWork(err error) bool {
	return errors.Is(err, crdt.ErrApplyBudget) || errors.Is(err, crdt.ErrIntegrateScanBudget)
}

func (s *Service) refusePastWork(info websocket.PeerUpdateInfo, err error) error {
	judge := s.renderingOf(info.Doc)
	if !pastWork(err) || judge == nil {
		return err
	}
	ranges, unread := insertedRanges(info.Update)
	if unread != nil {
		return err
	}
	var holds crdt.StateVector
	info.Doc.View(func(view *crdt.ApplyView) { holds = view.StateVector() })
	items := firstClocks(rangesFrom(ranges, holds))
	if len(items) == 0 {
		return err
	}
	stored := s.refuseMessages(info.Room, judge, judge.refusedBy(items, nil),
		refusalDecision{items: items, cause: err, alone: true, applied: holds})
	return &crdt.RefusedItemsError{Items: items, Cause: &decidedRefusal{error: err, stored: stored}}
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

type refusalWrite struct {
	instance *roomInstance
	clients  map[crdt.ClientID]uint64
	ended    chan struct{}
}

func (instance *roomInstance) beginRefusal(items []crdt.ID) *refusalWrite {
	write := &refusalWrite{instance: instance, clients: refusedClocks(items), ended: make(chan struct{})}
	if instance != nil {
		instance.refusingMu.Lock()
		defer instance.refusingMu.Unlock()
		instance.refusing = append(instance.refusing, write)
	}
	return write
}

func (write *refusalWrite) end() {
	if instance := write.instance; instance != nil {
		instance.refusingMu.Lock()
		instance.refusing = slices.DeleteFunc(instance.refusing, func(other *refusalWrite) bool { return other == write })
		instance.refusingMu.Unlock()
	}
	close(write.ended)
}

func (instance *roomInstance) awaitRefusals(pairs [][2]uint64) error {
	if instance == nil {
		return nil
	}
	instance.refusingMu.Lock()
	writes := slices.Clone(instance.refusing)
	instance.refusingMu.Unlock()
	for _, write := range writes {
		if slices.ContainsFunc(pairs, func(pair [2]uint64) bool {
			_, refuses := write.clients[crdt.ClientID(pair[0])]
			return refuses
		}) {
			<-write.ended
		}
	}
	return instance.deliveryFailure()
}

func (s *Service) failRefusal(room string, instance *roomInstance, cause error) {
	if instance == nil {
		return
	}
	_ = s.srv.LookupRoom(room).WithHold(context.Background(), func(*websocket.RoomHold) error { return nil })
	s.failInstance(room, instance, cause)
}

func (s *Service) storeRefusal(room string, write *refusalWrite, decision refusalDecision) <-chan error {
	done := make(chan error, 1)
	if !s.admit(&s.refusals) {
		err := fmt.Errorf("%w: the document service is closing", ErrServiceUnavailable)
		write.instance.failDelivery(err)
		write.end()
		done <- err
		return done
	}
	go func() {
		defer s.refusals.Done()
		s.serviceSeams.runBeforeGuardedRefusal(room, decision.items)
		stored, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision)
		if err != nil {
			s.failRefusal(room, write.instance, err)
			s.log().Error("dispatch: store the refusal of a parked part of a page's document update", "room", room, "error", LoggedFault(err))
		}
		write.end()
		done <- err
		cause, direct := decision.cause, refusedClocks(decision.items)
		var again *refusedSuffixError
		withAnother := errors.As(cause, &again)
		tooLarge := textLimitRefusalIn(cause)
		for _, id := range stored.won {
			_, listed := direct[id.Client]
			switch {
			case listed && tooLarge != nil:
				s.log().Warn("dispatch: refuse a parked part of a page's document update that takes the document past its size limit",
					"room", room, "client", uint64(id.Client), "clock", id.Clock, "error", tooLarge)
				continue
			case listed && pastWork(cause):
				s.log().Warn("dispatch: stored the refusal of a page's document update whose work passes the bound on one message",
					"room", room, "client", uint64(id.Client), "clock", id.Clock, "error", LoggedError(cause))
				continue
			case !listed || withAnother:
				s.log().Warn("dispatch: refuse a parked part of a page's document update whose earlier part the document refused",
					"room", room, "client", uint64(id.Client), "clock", id.Clock)
				continue
			}
			block, typ, inserted, rule := refusalLogFields(cause, uint64(id.Client))
			s.log().Warn("dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits",
				"room", room, "client", uint64(id.Client), "clock", id.Clock, "block", block, "type", typ,
				"inserted", inserted, "rule", rule, "error", LoggedError(cause))
		}
		instance := s.liveInstance(room)
		if load := s.currentLoad(room); instance == nil && load != nil {
			instance = load.refuse(stored.refused, stored.tooLarge)
		}
		if instance != nil {
			if rendering := instance.rendering.Value(); rendering != nil {
				rendering.noteRefusedForSize(stored.tooLarge)
			}
			for _, id := range stored.refused {
				instance.refuseSuffix(id.Client, id.Clock)
			}
		}
		s.serviceSeams.runAfterGuardedRefusal(room, stored.won, err)
	}()
	return done
}

func readRefusedSuffixes(ctx context.Context, q store.Queryer, room string) (refused map[crdt.ClientID]uint64, tooLarge []crdt.ClientID, err error) {
	rows, err := q.Query(ctx, `select client, from_clock, cause from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var client, from int64
		var cause string
		if err := rows.Scan(&client, &from, &cause); err != nil {
			return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		if refused == nil {
			refused = make(map[crdt.ClientID]uint64)
		}
		id := crdt.ClientID(uint64(client))
		if known, ok := refused[id]; !ok || uint64(from) < known {
			refused[id] = uint64(from)
		}
		if storedForSize(cause) {
			tooLarge = append(tooLarge, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return refused, tooLarge, nil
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

func (instance *roomInstance) refusesAny() bool {
	if instance == nil {
		return false
	}
	clients := instance.clients.Value()
	return clients != nil && !clients.refusesNone()
}

func (instance *roomInstance) knowRefused(client crdt.ClientID, from uint64) uint64 {
	clients := instance.clients.Value()
	if clients == nil {
		return from
	}
	refusedFrom, added := clients.refuse(client, from)
	if added && instance.raiseCharge != nil {
		instance.raiseCharge(roomHeapPerClient)
	}
	return refusedFrom
}

func (instance *roomInstance) refuseSuffix(client crdt.ClientID, from uint64) {
	instance.refusedSuffix(client, instance.knowRefused(client, from))
}

func (instance *roomInstance) refusedSuffixesOf(ranges []guardedRange) [][2]uint64 {
	if instance == nil {
		return nil
	}
	clients := instance.clients.Value()
	if clients == nil {
		return nil
	}
	return clients.refusedIn(ranges)
}

func anyRefused(from map[crdt.ClientID]uint64, ranges []guardedRange) bool {
	return slices.ContainsFunc(ranges, func(span guardedRange) bool {
		clock, refused := from[span.client]
		return refused && span.clock+span.length > clock
	})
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
	return s.refusedSuffixClose(info, pairs)
}

func (s *Service) refusedSuffixClose(info websocket.PeerUpdateInfo, pairs [][2]uint64) *websocket.PeerClose {
	if s.instanceOf(info.Doc).awaitRefusals(pairs) != nil {
		code, reason := storeHoldClose{}.CloseCode()
		return &websocket.PeerClose{Code: code, Reason: reason}
	}
	payload, _ := json.Marshal(pairs)
	s.log().Info("dispatch: refused a page's document update of a suffix the document refused",
		"room", info.Room, "client", pairs[0][0], "from_clock", pairs[0][1])
	return &websocket.PeerClose{
		Code:      contracts.DocumentTooLargeCloseCode,
		Reason:    refusalReason(socketAdmissionOf(info.Context), s.renderingOf(info.Doc).refusedForSize(pairs)),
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

func insertedMembershipCheck(fragment *crdt.YXmlFragment, holds *heldSizes, hooks *serviceSeams, judge *roomRendering) func(any, *crdt.ApplyView) error {
	return func(_ any, view *crdt.ApplyView) error {
		if view.Drained() {
			return nil
		}
		locations := membershipLocations{view: view, root: fragment, memo: make(map[crdt.SharedType]membershipLocation)}
		var refusal pageUpdateRefusal
		shown := 0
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
			for item := range view.InsertedUnder(parent) {
				if arrivesDeleted(view, parent, item) {
					continue
				}
				shown += shownBytes(parent, item.Key, item.Content, item.Type)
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
		if judge != nil {
			judge.messages.shown = shown
		}
		refusal.failures = append(refusal.failures, namelessFields(view)...)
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

func namelessFields(view *crdt.ApplyView) []pageItemRefusal {
	var brought []crdt.InsertedItem
	view.EachInserted(func(item crdt.InsertedItem) bool {
		if bringsNamelessField(item) {
			brought = append(brought, item)
		}
		return true
	})
	if len(brought) == 0 {
		return nil
	}
	ids := crdt.NewIDSet()
	view.EachDeleted(func(item crdt.DeletedItem) bool {
		if item.Inserted {
			ids.Add(item.ID.Client, item.ID.Clock, item.Len)
		}
		return true
	})
	deleted := guardedRangesOf(ids)
	var failures []pageItemRefusal
	for _, item := range brought {
		if _, all := rangesIn(deleted, []guardedRange{{client: item.ID.Client, clock: item.ID.Clock, length: insertedLength(item)}}); !all {
			failures = append(failures, pageItemRefusal{
				id: item.ID, inserted: fmt.Sprintf("value %q", item.Key),
				rule: fmt.Errorf("%w: an object has a field whose name is empty", pmdoc.ErrSchema),
			})
		}
	}
	return failures
}

func bringsNamelessField(item crdt.InsertedItem) bool {
	switch content := item.Content.(type) {
	case *crdt.ContentAny:
		return slices.ContainsFunc(content.Vals, pmdoc.HasNamelessField)
	case *crdt.ContentJSON:
		return slices.ContainsFunc(content.Vals, pmdoc.HasNamelessField)
	case *crdt.ContentEmbed:
		return pmdoc.HasNamelessField(content.Val)
	case *crdt.ContentFormat:
		return pmdoc.HasNamelessField(content.Val)
	case crdt.Content:
		return false
	}
	return pmdoc.HasNamelessField(item.Content) || slices.ContainsFunc(item.Values, pmdoc.HasNamelessField)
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

type scratchJudge struct {
	holds *heldSizes
	text  weak.Pointer[roomRendering]
}

func restoreGuardedScratch(doc *crdt.Doc, guarded guardedPart) error {
	if !guarded.restores() {
		return nil
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var holds *heldSizes
	var text *roomRendering
	if listed, ok := scratchSizes.Load(weak.Make(doc)); ok {
		holds, text = listed.(scratchJudge).holds, listed.(scratchJudge).text.Value()
	} else {
		holds, text = heldSizesOf(doc, fragment), measuredTextJudge(doc, fragment)
		doc.SetCommitNote(func(txn *crdt.Transaction, view *crdt.ApplyView) any {
			holds.noteCommit(view, fragment)
			text.messages.origin = txn.Origin
			text.noteText(view)
			return nil
		})
		listResident(&scratchSizes, doc, scratchJudge{holds: holds, text: weak.Make(text)})
	}
	doc.SetApplyBudget(text.splitBudget(nil))
	doc.SetApplyCheck(landedRootsCheck(doc, pageUpdateCheck(insertedMembershipCheck(fragment, holds, nil, text), text)))
	text.awaitMessages(guarded.messages)
	if err := restoreHeldDeletions(doc, guarded.messages); err != nil || len(guarded.update) == 0 {
		return err
	}
	return doc.ApplyGuardedUpdateV1(guarded.update)
}
