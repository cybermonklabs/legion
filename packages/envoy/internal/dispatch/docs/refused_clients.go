package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func (write *refusalWrite) previous() *refusalWrite {
	write.instance.refusingMu.Lock()
	defer write.instance.refusingMu.Unlock()
	if at := slices.Index(write.instance.refusing, write); at > 0 {
		return write.instance.refusing[at-1]
	}
	return nil
}

func (s *Service) awaitCause(write *refusalWrite, decision refusalDecision) error {
	if write.instance == nil {
		return nil
	}
	if decision.follows > 0 {
		ctx, cancel := s.clock.WithDeadline(context.Background(), s.clock.Now().Add(s.storeDelivery))
		defer cancel()
		if _, err := s.awaitStored(ctx, write.instance, decision.follows); err != nil {
			return err
		}
	}
	var again *refusedSuffixError
	if !errors.As(decision.cause, &again) {
		return nil
	}
	for earlier := write.previous(); earlier != nil; earlier = write.previous() {
		<-earlier.ended
	}
	return write.instance.deliveryFailure()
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
		if err := s.awaitCause(write, decision); err != nil {
			s.log().Info("dispatch: stored no refusal, since the document did not store what it follows from", "room", room, "error", LoggedFault(err))
			if write.instance.deliveryFailure() == nil {
				s.failRefusal(room, write.instance, err)
			}
			write.end()
			done <- err
			s.serviceSeams.runAfterGuardedRefusal(room, nil, err)
			return
		}
		s.serviceSeams.runBeforeGuardedRefusal(room, decision.items)
		stored, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision)
		switch {
		case errors.Is(err, errSocketProjectAccess):
			s.closeRefusedAppend(room, write.instance, appendCloseAccess, err, time.Time{})
			s.log().Info("dispatch: stored no refusal for a page that no longer has the document's project", "room", room, "error", LoggedFault(err))
		case err != nil:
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

func rangesBefore(from map[crdt.ClientID]uint64, ranges []guardedRange) []guardedRange {
	var left []guardedRange
	for _, span := range ranges {
		if clock, refused := from[span.client]; refused {
			if clock <= span.clock {
				continue
			}
			span.length = min(span.length, clock-span.clock)
		}
		left = append(left, span)
	}
	return left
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
