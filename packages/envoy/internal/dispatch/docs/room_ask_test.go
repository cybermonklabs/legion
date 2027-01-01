package docs

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func takeQueryOwner(t *testing.T, service *Service, room string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(testwait.Context(t), `update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1 and owner is distinct from $2::uuid`, room, service.processID); err != nil {
		t.Fatal(err)
	}
	claim, err := service.roomOwners.Judge(testwait.Context(t), service.store.Pool, room)
	if err != nil {
		t.Fatalf("judge the test owner: %v", err)
	}
	if _, err := service.roomOwners.Take(testwait.Context(t), service.store.Pool, claim); err != nil {
		t.Fatalf("take the test ownership: %v", err)
	}
}

func editRequestLine(t *testing.T, timed clock.Clock, edit func(context.Context) error) string {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	accesslog.HandlerOn("/edits", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		accesslog.StartEdit(r.Context())
		if err := edit(r.Context()); err != nil {
			t.Errorf("the step of the edit: %v", err)
		}
	}), timed, logger, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edits", nil))
	return logs.Lines(accesslog.Message)
}

func TestAnEditsRequestLineCountsItsProbeOfAnotherOwner(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	service, _ := newTestServiceInstanceOnClock(t, database, nil, fake)
	service.settle = time.Hour
	room := createDocument(t, database, "Text.\n")
	seedServiceText(t, service, room, "Text.\n")
	if _, err := service.store.Pool.Exec(testwait.Context(t), `update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1`, room, uuid.NewString()); err != nil {
		t.Fatalf("make another process the document's owner: %v", err)
	}
	gone := rebuildQueryTransport{Transport: roombus.None()}
	gone.request = func(context.Context, string, []byte, envoybus.QueueBound, func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
		fake.Advance(100 * time.Millisecond)
		return envoybus.Replies{}, envoybus.ErrNoResponders
	}
	service.roomBus = roombus.New(gone, service.processID, roombus.Options{Clock: fake})
	line := editRequestLine(t, fake, func(ctx context.Context) error {
		_, err := service.roomOwners.Judge(ctx, service.store.Pool, room)
		return err
	})
	if !slices.Contains(strings.Fields(line), "edit_servers_wait_ms=100") {
		t.Errorf("the request line of an edit that asked for 100 ms whether the owner still runs has no edit_servers_wait_ms=100:\n%s", line)
	}
}
