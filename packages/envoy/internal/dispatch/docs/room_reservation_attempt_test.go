package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/reearth/ygo/persistence"
)

func TestAnEarlierAttemptCannotReleaseALaterRoomReservation(t *testing.T) {
	t.Parallel()
	for _, loading := range []bool{false, true} {
		name := "resident"
		if loading {
			name = "load becomes resident"
		}
		t.Run(name, func(t *testing.T) {
			service, room := lostEditService(t)
			live := service.srv.GetDoc(room)
			cursor := service.cursorOf(live)
			original := cursor
			versions := []persistence.Version{persistence.Version(cursor.heldThrough() + 1)}
			var load *roomLoad
			if loading {
				load = &roomLoad{head: cursor.heldThrough(), generation: cursor.historyGeneration()}
				service.roomLoads.Store(room, load)
			}
			ledger := &Ledger{service: service}
			ledger.addLiveWrite(&liveWrite{artifactID: room, generation: cursor.historyGeneration(), point: roomPoint{cursor: cursor}, versions: versions})
			ledger.takeRoomCursors()
			runs := ledger.inFlight
			if len(runs) == 0 {
				t.Fatal("the committing attempt reserved no room versions")
			}
			if loading {
				instance, _, _ := load.start(nil, nil, 0)
				cursor = &instance.cursor
			}
			remaining := runs
			later := false
			defer func() {
				resolveInFlightRuns(remaining, false)
				if later {
					dropInFlight(cursor, versions)
				}
			}()
			resolveInFlightRuns(remaining[:1], false)
			remaining = remaining[1:]
			recordInFlight(cursor, versions)
			later = true
			resolveInFlightRuns(remaining, false)
			remaining = nil
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := cursor.resolved(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("the earlier attempt released the later attempt's version %d: resolved = %v, want the later attempt still in flight", versions[0], err)
			}
			dropInFlight(cursor, versions)
			later = false
			for _, ended := range []*roomCursor{original, cursor} {
				if waiting := inFlightVersions(ended); len(waiting) != 0 {
					t.Fatalf("the completed attempts left versions %v in flight", waiting)
				}
			}
		})
	}
}

func TestALoadResolvesOnlyReservationsItInherited(t *testing.T) {
	t.Parallel()
	load := &roomLoad{head: 4, generation: 1}
	stale := load.took(nil, 0, []persistence.Version{5})
	kept := load.took(nil, 1, []persistence.Version{5})
	instance, _, _ := load.start(nil, nil, 0)
	later := load.took(nil, 1, []persistence.Version{5})
	resolveInFlightRuns(stale, false)
	resolveInFlightRuns(kept, false)
	if waiting := inFlightVersions(&instance.cursor); len(waiting) != 1 || waiting[0] != 5 {
		t.Fatalf("resolving the inherited attempts left %v in flight, want the later attempt's version 5", waiting)
	}
	resolveInFlightRuns(later, false)
	if waiting := inFlightVersions(&instance.cursor); len(waiting) != 0 {
		t.Fatalf("the completed attempts left versions %v in flight", waiting)
	}
	if through := instance.cursor.heldThrough(); through != 4 {
		t.Fatalf("failed reservations advanced the room to %d, want its loaded head 4", through)
	}
}
