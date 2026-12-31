package docs

import (
	"context"
	"math"
	"slices"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

func (p *PgVersioned) publishRoomRelay(room string, generation int64, first, last persistence.Version, updates []BrowserUpdate) {
	if p.roomBus == nil {
		return
	}
	relay := roombus.Relay{Room: room, Generation: generation, Head: uint64(last)}
	if !slices.ContainsFunc(updates, func(update BrowserUpdate) bool {
		return len(update.guarded) > 0 || len(update.landed) > 0
	}) {
		relay.First = uint64(first)
		relay.Updates = make([][]byte, len(updates))
		for index, update := range updates {
			relay.Updates[index] = update.Update
		}
	}
	p.roomBus.PublishRelay(relay)
	p.roomBus.PublishSignal(headSignal(room, generation, int64(last)))
}

func (s *Service) Relayed(ctx context.Context, relay roombus.Relay) {
	defer s.catchUps.noteDecided(relay.Room)
	if relay.Head > math.MaxInt64 {
		s.catchUps.request(relay.Room, catchUpNotified)
		return
	}
	live := s.srv.GetDoc(relay.Room)
	if live == nil {
		if s.roomOwners.Owns(relay.Room) {
			s.noteStoredUpdates(relay.Room, int64(relay.Head))
		}
		return
	}
	instance := s.instanceOf(live)
	if instance == nil {
		return
	}
	if relay.Generation < instance.cursor.historyGeneration() {
		return
	}
	generation, head := instance.committed.read()
	instance.committed.raise(relay.Generation, int64(relay.Head))
	if s.roomOwners.Owns(relay.Room) && (relay.Generation > generation || (relay.Generation == generation && int64(relay.Head) > head)) {
		s.noteStoredUpdates(relay.Room, int64(relay.Head))
	}
	if !instance.catchUp.TryAcquire(1) {
		s.catchUps.request(relay.Room, catchUpNotified)
		return
	}
	defer instance.catchUp.Release(1)
	if s.srv.GetDoc(relay.Room) != live {
		return
	}
	generation = instance.cursor.historyGeneration()
	switch {
	case relay.Generation > generation:
		s.catchUps.request(relay.Room, catchUpNotified)
		return
	case relay.Generation < generation:
		return
	}
	through, above := instance.cursor.held()
	if relay.Head <= uint64(through) {
		return
	}
	if len(relay.Updates) == 0 || relay.First == 0 || relay.First > uint64(through)+1 ||
		relay.First > relay.Head || uint64(len(relay.Updates)) != relay.Head-relay.First+1 {
		s.catchUps.request(relay.Room, catchUpNotified)
		return
	}
	rows := make([]storedRow, 0, len(relay.Updates))
	for index, update := range relay.Updates {
		version := int64(relay.First) + int64(index)
		if version > through {
			rows = append(rows, storedRow{version: version, update: update})
		}
	}
	if _, err := s.applyStoredRows(ctx, relay.Room, live, instance, rows, above); err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: apply a document room's relayed stored updates", "room", relay.Room, "error", err)
	}
}

func (s *Service) RelayDropped(room string) {
	if s.currentLoad(room) == nil {
		return
	}
	s.catchUps.request(room, catchUpNotified)
}
