package live_test

import (
	"fmt"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (m *mover) killedAtWrite(t *testing.T, at func(number int, record native.Transfer) bool, after bool, args ...string) {
	t.Helper()
	m.actionKilledAtWrite(t, "move", at, after, append([]string{"--to", "native"}, args...)...)
}

func (m *mover) actionKilledAtWrite(t *testing.T, action string, at func(number int, record native.Transfer) bool, after bool, args ...string) {
	t.Helper()
	number, killed := 0, make(chan struct{})
	server, _, _ := strings.Cut(m.servers, ",")
	relay := testnats.StartPublishRewriteRelayOn(t, server, recordSubject+m.ID, func(data []byte) ([]byte, error) {
		if len(data) == 0 {
			return data, nil
		}
		number++
		record, err := native.DecodeTransfer(data)
		if err != nil || !at(number, record) {
			return data, err
		}
		if after {
			_, err = m.JS.Publish(recordSubject+m.ID, data)
		}
		m.kill()
		close(killed)
		<-t.Context().Done()
		return data, err
	})
	straight := m.servers
	m.servers = relay.URL()
	run := m.starts(t, action, args...)
	testwait.Receive(t, "the command to be killed at its write", killed)
	if result, _ := run.end(t); result != "" {
		t.Errorf("the killed command said\n%s", result)
	}
	m.servers = straight
}

func (m *mover) stopsAtThePermission(t *testing.T, after bool) {
	t.Helper()
	m.killedAtWrite(t, func(_ int, record native.Transfer) bool { return record.Delete }, after)
}

func (m *mover) killedAtRequest(t *testing.T, number int, after bool) {
	t.Helper()
	m.atSignIn(func() { m.cutAt, m.cutAfter = number, after })
	if result, _ := m.start(t).end(t); result != "" {
		t.Errorf("the killed command said\n%s", result)
	}
}

func (m *mover) owesOneToItsClient(t *testing.T) started {
	t.Helper()
	m.isServed(t, func(frame listenertest.Frame) []string {
		if strings.Contains(string(frame.Msg.Data), "unread") {
			return []string{bus.RelayReplyReceived}
		}
		return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
	}, m.Follows)
	first := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, first)
	unread := m.mail(t, m.Follows, "unread")
	m.hears(t, "unread")
	return started{source: native.StartSourceServer, from: first, below: unread, topics: []string{m.Follows}}
}

func TestAKilledMoveGoesOn(t *testing.T) {
	t.Parallel()
	s := newStand(t, consumernames.ModeFixed, nil)
	stays := s.mover(t, "stays")
	stays.isServed(t, listenertest.Done, stays.Follows)

	const writes, requests = 5, 4
	t.Run("killed", func(t *testing.T) {
		t.Run("not at all", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "is not killed")
			want := m.owesOneToItsClient(t)
			stood := m.consumer(t)
			m.moves(t)
			m.requireStart(t, want)
			m.requireHandedOver(t, stood)
			heard, asked := len(m.awaitClosed(t)), 0
			m.atSignIn(func() { asked = m.requests })
			if heard != writes || asked != requests {
				t.Errorf("a move has %d writes and %d requests, and the cases below kill it at %d and at %d", heard, asked, writes, requests)
			}
		})
		for _, after := range []bool{false, true} {
			when := map[bool]string{false: "before", true: "after"}[after]
			for number := range writes {
				t.Run(fmt.Sprintf("%s write %d", when, number+1), func(t *testing.T) {
					t.Parallel()
					m := s.mover(t, t.Name())
					want := m.owesOneToItsClient(t)
					stood := m.consumer(t)
					m.killedAtWrite(t, func(n int, _ native.Transfer) bool { return n == number+1 }, after)
					m.moves(t)
					m.requireStart(t, want)
					m.requireHandedOver(t, stood)
				})
			}
			for number := range requests {
				t.Run(fmt.Sprintf("%s request %d", when, number+1), func(t *testing.T) {
					t.Parallel()
					m := s.mover(t, t.Name())
					want := m.owesOneToItsClient(t)
					stood := m.consumer(t)
					m.killedAtRequest(t, number+1, after)
					m.moves(t)
					m.requireStart(t, want)
					m.requireHandedOver(t, stood)
				})
			}
		}
		t.Run("and not started again", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "is not started again")
			m.owesOneToItsClient(t)
			m.killedAtRequest(t, 1, false)
			record, _ := m.record(t)
			if record.State != native.TransferOpen || m.consumer(t) == nil {
				t.Errorf("the record is %+v, and the consumer %v", record, m.consumer(t))
			}
			m.awaitRefused(t, "the listener to refuse the session while its move is open")
			testwait.Until(t, "the listener to measure since when the move is open", func() (int, bool) {
				oldest := s.count(t, "envoy_session_moves_oldest_unfinished_timestamp_seconds")
				return oldest, int64(oldest) == record.OpenedAt.Unix()
			})
		})
		t.Run("stopped while the old logins live", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "is stopped while the old logins live")
			want := m.owesOneToItsClient(t)
			stood := m.consumer(t)
			m.atSignIn(func() { m.service.OldLogins = 12 * time.Minute })
			run := m.start(t)
			testwait.Until(t, "the record to wait for the old logins", func() (int, bool) {
				writes := m.writes()
				return len(writes), len(writes) > 0 && writes[len(writes)-1].Step == native.TransferStepLogins
			})
			if err := run.command.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			result, code := run.end(t)
			if code != sessionmove.ExitOpen || !strings.HasPrefix(result, "still open: stopped while move ID waited for the old logins to end, since TIME.\n") || !strings.Contains(result, "Nobody serves "+m.ID+" now.") {
				t.Errorf("the stopped run ended with %d and\n%s", code, result)
			}
			m.hasTheListenerAsk(t)
			m.atSignIn(func() { m.service.OldLogins = 0 })
			m.moves(t)
			m.requireStart(t, want)
			m.requireHandedOver(t, stood)
		})
		t.Run("two runs", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "has two runs")
			want := m.owesOneToItsClient(t)
			stood := m.consumer(t)
			asked, goOn := make(chan struct{}), make(chan struct{})
			m.atFirst = func() { close(asked); <-goOn }
			first := m.start(t)
			testwait.Receive(t, "the first run's request", asked)
			if err := first.command.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			<-m.running
			close(goOn)
			m.moves(t)
			_, revision := m.record(t)
			if err := first.command.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			result, code := first.end(t)
			if want := "taken over: run ID has ended move ID. The record says that native serves " + m.ID + ".\n"; result != want || code != sessionmove.ExitOpen {
				t.Errorf("the run that was taken over ended with %d and\n%s", code, result)
			}
			if _, now := m.record(t); now != revision {
				t.Errorf("the run that was taken over changed the record from revision %d to %d", revision, now)
			}
			m.requireStart(t, want)
			m.requireHandedOver(t, stood)
		})
		t.Run("back with its consumer", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "goes back with its consumer")
			unread := m.owesOneToItsClient(t).below
			stood := m.consumer(t)
			m.killedAtRequest(t, 1, true)
			m.hasTheListenerAsk(t)
			m.mail(t, m.Follows, "while the move was open")
			m.FollowsToo(t, m.consumer(t), "notifications.github.example.app.ci.>")
			result, code := m.start(t).end(t)
			if !strings.HasPrefix(result, "went back: legacy serves "+m.ID+", change 2\n  reason: only_old_path: ") || code != sessionmove.ExitRefused {
				t.Fatalf("the move ended with %d and\n%s", code, result)
			}
			record, _ := m.record(t)
			if record.State != native.TransferClosed || record.Change.Side != native.SideLegacy || !record.Kept || m.signedInPath() != string(native.SideLegacy) {
				t.Errorf("the record is %+v, and the sign-in says %s", record, m.signedInPath())
			}
			if now := m.consumer(t); now == nil || !now.Created.Equal(stood.Created) || now.AckFloor.Stream >= unread {
				t.Errorf("the consumer was %+v and is %+v", stood, now)
			}
			if answer := m.registers(t, m.Follows); answer.status != http.StatusOK || answer.Delivery == nil || answer.Delivery.Gap != nil && *answer.Delivery.Gap {
				t.Errorf("the registration after the way back answered %d %s", answer.status, answer.body)
			}
			m.hears(t, "while the move was open")
			m.mail(t, m.Follows, "after the way back")
			m.hears(t, "after the way back")
		})
		t.Run("given up without a place", func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, "is given up without a place")
			m.stores(t, m.Follows)
			kept := m.mail(t, m.Follows, "kept")
			m.killedAtWrite(t, func(n int, _ native.Transfer) bool { return n == 1 }, true)
			m.atSignIn(func() { m.service.Offered = false })
			result, code := m.start(t).end(t)
			if !strings.HasPrefix(result, "given up: legacy serves "+m.ID+". ") || !strings.Contains(result, "place: unknown") || code != sessionmove.ExitRefused {
				t.Errorf("the move ended with %d and\n%s", code, result)
			}
			if record, _ := m.record(t); record.State != native.TransferClosed || record.Kept {
				t.Errorf("the record is %+v", record)
			}
			m.client = listenertest.StartStandIn(t, m.Admin, m.ID, listenertest.Done)
			first, _ := m.lastNumber(t)
			answer := m.registers(t, m.Follows)
			if answer.status != http.StatusOK || answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap || answer.Delivery.ConsumerStart != first {
				t.Fatalf("the registration answered %d %s, want a gap and the start %d", answer.status, answer.body, first)
			}
			m.hears(t, "kept")
			m.awaitConfirmed(t, kept)
		})
	})

	s.requireSilence(t, stays)
}

func TestAMoveGoesOnThoughTheFirstDeleteFails(t *testing.T) {
	t.Parallel()
	var relay *testnats.UnansweredRelay
	s := newStand(t, consumernames.ModeFixed, func(url string) string {
		relay = testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+(&livetest.Hub{ID: "ses_has_a_delete_that_fails"}).FixedName(t))
		return relay.URL()
	})
	m := s.mover(t, "has a delete that fails")
	want := m.owesOneToItsClient(t)
	stood := m.consumer(t)
	const refusesDeletes = "test.refuses-deletes"
	testnats.RespondOn(t, m.Admin, refusesDeletes, `{"type":"io.nats.jetstream.api.v1.consumer_delete_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	relay.Misdirect(0, 1, refusesDeletes)
	run := m.start(t)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%sstderr:\n%s", code, result, run.errout.String())
	}
	if relay.Sent() < 2 {
		t.Errorf("the listener asked for the delete %d times", relay.Sent())
	}
	m.requireStart(t, want)
	m.requireHandedOver(t, stood)
}

func TestAMoveGoesBackThoughNobodyFinishesACreate(t *testing.T) {
	t.Parallel()
	s := newStand(t, consumernames.ModeFresh, nil)
	for _, tc := range []struct {
		name     string
		replaced bool
	}{
		{"has a create that nobody finishes", false},
		{"has such a create in a log that was replaced", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := s.mover(t, tc.name)
			m.stores(t, m.Follows)
			first := m.mail(t, m.Follows, "before the place")
			kept := m.mail(t, m.Follows, "kept")
			m.killedAtWrite(t, func(n int, _ native.Transfer) bool { return n == 1 }, true)
			m.Put(t, consumernames.SessionBucket, consumernames.Record{Key: m.ID, Start: kept, Op: &consumernames.Op{
				Kind: consumernames.OpCreate, Owner: "a listener that died", Candidate: consumernames.FreshName(consumernames.SessionPrefix),
				CreateWithin: 5 * time.Second, ReservedAt: time.Now().Add(-time.Hour),
			}})
			if tc.replaced {
				m.openedInAnotherLog(t)
			}
			m.atSignIn(func() { m.service.Offered = false })
			result, code := m.start(t).end(t)
			if !strings.HasPrefix(result, "given up: legacy serves "+m.ID+". ") || strings.Contains(result, "place: unknown") != tc.replaced || code != sessionmove.ExitRefused {
				t.Errorf("the move ended with %d and\n%s", code, result)
			}
			if record, _ := m.record(t); record.State != native.TransferClosed || record.Kept == tc.replaced {
				t.Errorf("the record is %+v", record)
			}
			m.client = listenertest.StartStandIn(t, m.Admin, m.ID, listenertest.Done)
			answer := m.registers(t, m.Follows)
			if answer.status != http.StatusOK || answer.Delivery == nil {
				t.Fatalf("the registration answered %d %s", answer.status, answer.body)
			}
			gap := answer.Delivery.Gap != nil && *answer.Delivery.Gap
			if gap != tc.replaced || answer.Delivery.ConsumerStart > kept || !gap && answer.Delivery.ConsumerStart != kept || gap && answer.Delivery.ConsumerStart > first {
				t.Fatalf("the registration answered %s, want the gap %t; the place is %d, and the first message %d", answer.body, tc.replaced, kept, first)
			}
			m.hears(t, "kept")
			m.awaitConfirmed(t, kept)
		})
	}
}

func (m *mover) openedInAnotherLog(t *testing.T) {
	t.Helper()
	record, _ := m.record(t)
	record.Log = "a-log-that-was-replaced"
	raw, err := native.EncodeTransfer(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.JS.Publish("$KV."+native.TransfersBucket+"."+m.ID, raw); err != nil {
		t.Fatal(err)
	}
}

func (s *stand) requireSilence(t *testing.T, stays *mover) {
	t.Helper()
	s.mu.Lock()
	var moved []*mover
	for _, m := range s.movers {
		if m.client != nil && m.signedInPath() == string(native.SideNative) {
			moved = append(moved, m)
		}
	}
	s.mu.Unlock()
	if len(moved) == 0 {
		t.Fatal("no session with a client moved")
	}
	heard := make([]int, len(moved))
	for i, m := range moved {
		heard[i] = m.client.Frames()
		m.mail(t, m.Follows, "after the move")
	}
	stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "after the moves"))
	for i, m := range moved {
		if now := m.client.Frames(); now != heard[i] {
			t.Errorf("the old side delivered %d messages to %s after its move", now-heard[i], m.ID)
		}
	}
}
