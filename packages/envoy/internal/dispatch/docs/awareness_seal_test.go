package docs

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func awarenessBody(t *testing.T, message awarenessMessage) string {
	t.Helper()
	body, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestPostgresAwarenessOpensOnlyUnderTheSealOfThisDeployment(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	update := awarenessStates(7, 1, 3, `{"user":{"name":"carol"}}`)
	state := awarenessBody(t, awarenessMessage{
		Sender: "process-a", Room: uuid.NewString(), Data: base64.StdEncoding.EncodeToString(update), Outage: true, Order: 12, Came: true,
	})
	query := awarenessBody(t, awarenessMessage{Sender: "process-a", Room: uuid.NewString(), Query: true})
	sealed := func(seal envoybus.RoomSeal, body string, at time.Time) string {
		t.Helper()
		notification, err := postgresAwareness(seal, body, at)
		if err != nil {
			t.Fatalf("seal %s: %v", body, err)
		}
		return notification
	}
	rotated, err := auth.ParseSigningKeys("next-signing-key-of-thirty-two-bytes signing-key")
	if err != nil {
		t.Fatalf("parse the rotated keys: %v", err)
	}
	later := roomSealOf(auth.SingleSigningKey("next-signing-key-of-thirty-two-bytes"))
	subject, err := envoybus.RoomSubject(uuid.NewString(), string(roombus.KindAwareness))
	if err != nil {
		t.Fatal(err)
	}
	onTheBus := base64.RawStdEncoding.EncodeToString(testRoomSeal.Seal(subject, []byte(query), now))
	for _, row := range []struct {
		name         string
		seal         envoybus.RoomSeal
		notification string
		want         string
	}{
		{"a state", testRoomSeal, sealed(testRoomSeal, state, now), state},
		{"a query", testRoomSeal, sealed(testRoomSeal, query, now), query},
		{"a state of the key before, on a process with both", roomSealOf(rotated), sealed(testRoomSeal, state, now), state},
		{"a state of a process with both keys, on one with the first", later, sealed(roomSealOf(rotated), state, now), state},
		{"a state of a minute ago", testRoomSeal, sealed(testRoomSeal, state, now.Add(-time.Minute)), state},
		{"a state of over a minute ago", testRoomSeal, sealed(testRoomSeal, state, now.Add(-time.Minute-time.Millisecond)), ""},
		{"a state of another key", testRoomSeal, sealed(later, state, now), ""},
		{"what the room bus carries", testRoomSeal, onTheBus, ""},
		{"a state without a seal", testRoomSeal, state, ""},
		{"nothing", testRoomSeal, "", ""},
		{"a process without a key", nil, sealed(testRoomSeal, state, now), ""},
	} {
		body, ok := openPostgresAwareness(row.seal, row.notification, now)
		if body != row.want || ok != (row.want != "") {
			t.Errorf("%s opens as %q, %t, want %q", row.name, body, ok, row.want)
		}
	}
}

func TestTheLongestAwarenessStateCrossesPostgres(t *testing.T) {
	t.Parallel()
	// beforeTheSeal is the longest update that fitted beside the members of an outage's message as base64
	// in the 7,900 bytes of an unsealed notification.
	const beforeTheSeal = 5_820
	service, _ := newTestServiceInstanceTo(t, storetest.Open(t), slog.New(slog.DiscardHandler))
	relay, room := service.awarenessRelay, uuid.NewString()
	members := len(awarenessBody(t, awarenessMessage{Sender: service.processID, Room: room, Outage: true, Order: math.MaxUint64, Came: true}))
	longest := postgresAwarenessBudget(members)
	if longest < beforeTheSeal {
		t.Errorf("an update of %d bytes fits in a sealed notification, want at least the %d that fitted in an unsealed one", longest, beforeTheSeal)
	}
	stateOf := func(size int) map[uint64]awarenessEntry {
		t.Helper()
		empty := len(relayStateEntry(1, 1, `{"name":""}`))
		entry := relayStateEntry(1, 1, `{"name":"`+strings.Repeat("x", size-1-empty-1)+`"}`)
		if got := len(encodeAwarenessEntries([][]byte{entry})); got != size {
			t.Fatalf("the update is %d bytes, want %d", got, size)
		}
		return map[uint64]awarenessEntry{1: {client: 1, clock: 1, raw: entry}}
	}
	if sent := relay.awarenessNotifications(room, stateOf(longest+1)); len(sent) != 0 {
		t.Errorf("an update of %d bytes went out in %d notifications, want it dropped", longest+1, len(sent))
	}
	relay.order.Store(math.MaxUint64 - 2)
	for _, came := range []bool{false, true} {
		if came {
			relay.mu.Lock()
			relay.ensureRoom(room).untold[1] = struct{}{}
			relay.mu.Unlock()
		}
		sent := relay.awarenessNotifications(room, stateOf(longest))
		if len(sent) != 1 {
			t.Fatalf("an update of %d bytes went out in %d notifications, want one", longest, len(sent))
		}
		sealed, err := postgresAwareness(service.roomSeal, sent[0], service.clock.Now())
		if err != nil || came && len(sealed) != roomSyncPayloadLimit {
			t.Errorf("the longest state is %d bytes under its seal (%v), want the limit of %d", len(sealed), err, roomSyncPayloadLimit)
		}
		if err := service.notifyPostgresAwareness(testwait.Context(t), sent[0]); err != nil {
			t.Errorf("Postgres refused the longest state: %v", err)
		}
	}
}

func TestAProcessWithoutAKeySendsNoAwarenessAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logs, logger := testLogger(slog.LevelWarn)
	deps := testServiceDeps(database)
	deps.Logger, deps.RoomSeal = logger, nil
	service := newSeamService(t, deps)
	login := listenWithNoRights(t, database, []string{documentAwarenessChannel, "test_awareness_ended"})
	query := awarenessBody(t, awarenessMessage{Sender: service.processID, Room: uuid.NewString(), Query: true, Outage: true})
	for range 3 {
		if err := service.notifyPostgresAwareness(testwait.Context(t), query); err != nil {
			t.Fatalf("send awareness without a key: %v", err)
		}
	}
	if _, err := database.Pool.Exec(testwait.Context(t), `select pg_notify('test_awareness_ended', '')`); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	notification, err := login.conn.WaitForNotification(testwait.Context(t))
	if err != nil || notification.Channel != "test_awareness_ended" {
		t.Errorf("a process without a key sent %+v (%v), want nothing before the marker", notification, err)
	}
	const said = "no key seals the document rooms' awareness"
	if lines := slices.DeleteFunc(strings.Split(logs.String(), "\n"), func(line string) bool { return !strings.Contains(line, said) }); len(lines) != 1 {
		t.Errorf("three sends without a key logged %q, want one line that says so", lines)
	}
}
