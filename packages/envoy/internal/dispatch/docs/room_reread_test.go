package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/poolguard"
)

const lostSignalBound = 15 * time.Second

func rereadRooms(t *testing.T, service *Service) {
	t.Helper()
	ctx, started := poolguard.WithTransactionTracking(context.Background()), time.Now()
	rooms, err := service.readCurrentRooms(ctx, service.store.Pool, service.currentRoomNames())
	if err != nil {
		t.Errorf("reread the process's rooms: %v", err)
	}
	for _, room := range rooms {
		if work, due := service.roomWorkOf(room, started); due {
			service.roomReread.perform(ctx, roomWorkKey{room: room.Room}, work)
		}
	}
}
