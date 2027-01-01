//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}

func awaitHeldRoomPersistence(t *testing.T, service *Service, artifactID string) <-chan struct{} {
	t.Helper()
	asked := make(chan struct{})
	waiter := testwait.WaitedOn(t.Context(), func() { close(asked) })
	returned := make(chan struct{}, 1)
	go func() {
		service.hooks.awaitPersistenceHold(waiter, artifactID)
		returned <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the persistence waiter to snapshot its hold", "persistence", returned, func() (bool, bool) {
		select {
		case <-asked:
			return true, true
		default:
			return false, false
		}
	})
	return returned
}

func TestExplicitReleaseEndsRoomPersistenceHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		beforeWaiting bool
	}{
		{"before waiting", true},
		{"after waiting", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			service := &Service{hooks: newTestHooks()}
			const artifactID = "held-document"
			if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
				t.Fatal(err)
			}
			if row.beforeWaiting {
				if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "persistence to pass a hold released before its snapshot", func() {
					service.hooks.awaitPersistenceHold(t.Context(), artifactID)
				})
			} else {
				returned := awaitHeldRoomPersistence(t, service, artifactID)
				if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the parked persistence waiter to pass its released hold", returned)
			}
			if err := service.ReleaseRoomPersistenceHold(artifactID); err != nil {
				t.Fatalf("release the hold again: %v", err)
			}
		})
	}
}

func TestRoomPersistenceHoldHooksAreOffWithoutTestHooks(t *testing.T) {
	t.Parallel()
	service := &Service{}
	if err := service.HoldRoomPersistence("document", time.Hour); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("hold without test hooks: %v, want ErrTestHooksOff", err)
	}
	if err := service.ReleaseRoomPersistenceHold("document"); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("release without test hooks: %v, want ErrTestHooksOff", err)
	}
	testwait.Returns(t, "persistence without test hooks to pass", func() {
		service.hooks.awaitPersistenceHold(context.Background(), "document")
	})
}

func TestAShorterAwarenessOutageRenewalShortensTheAnswerAlike(t *testing.T) {
	t.Parallel()
	if err := (&Service{}).SetAwarenessOutageRenewalForTest(time.Second); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("shorten outage renewal without test hooks: %v, want ErrTestHooksOff", err)
	}
	testwait.Bubble(t, func(t testing.TB) {
		now := clocktest.New(time.Unix(1_800_000_000, 0))
		relay := newAwarenessRelay(&hearingRelayHost{clock: now})
		defer relay.Close()
		transport := &switchedTransport{Transport: roombus.None(), changed: make(chan struct{})}
		service := &Service{
			clock: now, roomBus: roombus.New(transport, "cut-off-process", roombus.Options{}),
			awarenessRelay: relay, hooks: newTestHooks(),
		}
		if err := service.SetAwarenessOutageRenewalForTest(3 * time.Second); err != nil {
			t.Fatal(err)
		}
		relay.hearOutage(outageRoom)
		now.Advance(5*time.Second - 1)
		if !relay.answersOutage() {
			t.Fatal("with marks every 3s, the process stopped answering before 5s")
		}
		now.Advance(1)
		if relay.answersOutage() {
			t.Fatal("with marks every 3s, the process still answers after 5s")
		}
		ctx, stop := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			newRoomSync(service).watchRoomBus(ctx)
		}()
		synctest.Wait()
		if armed := now.Armed(); len(armed) != 1 || armed[0].Sub(now.Now()) != 3*time.Second {
			t.Fatalf("with its bus down, the process armed timers at %v, want one 3s after %v", armed, now.Now())
		}
		stop()
		<-stopped
	})
}

func TestDisablingAwarenessOutageRenewalKeepsConnectionChangeAnnouncements(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		now := clocktest.New(time.Unix(1_800_000_000, 0))
		peer := newAwarenessRelay(&hearingRelayHost{clock: now})
		host := &outageRelayHost{
			hearingRelayHost:  hearingRelayHost{clock: now},
			switchedTransport: &switchedTransport{Transport: roombus.None(), up: true, changed: make(chan struct{})},
			sent:              make(chan string, 16),
			peer:              newRoomSync(&Service{awarenessRelay: peer}),
		}
		host.readers.Store(true)
		relay := newAwarenessRelay(host)
		defer relay.Close()
		service := &Service{
			clock: now, roomBus: roombus.New(host.switchedTransport, "cut-off-process", roombus.Options{}),
			awarenessRelay: relay, hooks: newTestHooks(),
		}
		if err := (&Service{}).DisableAwarenessOutageRenewalForTest(); !errors.Is(err, ErrTestHooksOff) {
			t.Fatalf("disable outage renewal without test hooks: %v, want ErrTestHooksOff", err)
		}
		if err := service.DisableAwarenessOutageRenewalForTest(); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			newRoomSync(service).watchRoomBus(ctx)
		}()
		requireQuery := func(outage bool, when string) {
			t.Helper()
			synctest.Wait()
			payload := testwait.Receive(t, "the process's query "+when, host.sent)
			var message awarenessMessage
			if err := json.Unmarshal([]byte(payload), &message); err != nil {
				t.Fatal(err)
			}
			if !message.Query || message.Room != outageRoom || message.Outage != outage {
				t.Fatalf("%s, the process sent %s, want a query for the room with the outage mark %t", when, payload, outage)
			}
		}
		synctest.Wait()
		host.setConnected(false)
		requireQuery(true, "as its bus went down with renewal disabled")
		if armed := now.Armed(); len(armed) != 0 {
			t.Fatalf("with renewal disabled, the outage armed timers at %v", armed)
		}
		now.Advance(time.Minute)
		synctest.Wait()
		if len(host.sent) != 0 {
			t.Fatalf("with renewal disabled, the process sent %s during the outage", <-host.sent)
		}
		relay.ask(outageRoom)
		requireQuery(true, "for a direct awareness query during the outage")
		host.setConnected(true)
		requireQuery(false, "as its bus reconnected with renewal disabled")
		stop()
		<-stopped
	})
}
