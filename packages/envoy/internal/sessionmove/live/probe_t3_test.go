package live_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestProbeNothingIsServedWhileTheMoveIsOpen(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(names), func(t *testing.T) {
			t.Parallel()
			s := newStand(t, names, nil)
			stays, m := s.mover(t, "stays"), s.mover(t, "is open for long")
			stays.isServed(t, listenertest.Done, stays.Follows)
			m.isServed(t, listenertest.Done, m.Follows)
			first := m.mail(t, m.Follows, "first")
			m.awaitConfirmed(t, first)
			m.service.OldLogins = 12 * time.Minute
			run := m.start(t)
			testwait.Until(t, "the record to wait for the old logins", func() (int, bool) {
				writes := m.writes()
				return len(writes), len(writes) > 0 && writes[len(writes)-1].Step == native.TransferStepLogins
			})
			m.hasTheListenerAsk(t)
			heard := m.client.Frames()
			during := m.mail(t, m.Follows, "while the move is open")
			stays.awaitConfirmed(t, stays.mail(t, stays.Follows, "while the other one moves"))
			for range 5 {
				m.isRefused(t, "while the move is open")
				time.Sleep(time.Second)
			}
			if now := m.client.Frames(); now != heard {
				t.Errorf("the old side delivered %d messages while the move was open", now-heard)
			}
			m.service.Lock()
			m.service.OldLogins = 0
			m.service.Unlock()
			if result, code := run.end(t); code != sessionmove.ExitDone {
				t.Fatalf("the move ended with %d and\n%s", code, result)
			}
			m.requireStart(t, started{source: native.StartSourceServer, from: first, below: during, topics: []string{m.Follows}})
			if now := m.client.Frames(); now != heard {
				t.Errorf("the old side delivered %d messages in all", now-heard)
			}
		})
	}
}

func TestProbeTheAnswerToTheDeleteIsLostWithFreshNames(t *testing.T) {
	t.Parallel()
	var proxy *testnats.Proxy
	s := newStand(t, consumernames.ModeFresh, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	m := s.mover(t, "loses the answer")
	want := m.owesOneToItsClient(t)
	stood := m.consumer(t)
	answer := proxy.WithholdDelivery("", "consumer_delete_response")
	run := m.start(t)
	testwait.Receive(t, "the answer to the delete", answer.Held())
	answer.Drop()
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	m.requireStart(t, want)
	m.awaitRefused(t, "the listener to end the delete whose answer was lost")
	m.requireHandedOver(t, stood)
}

func TestProbeTheListenerWritesItsNoteItself(t *testing.T) {
	t.Parallel()
	s := newStand(t, consumernames.ModeFixed, nil)
	m := s.mover(t, "has a note of the listener")
	m.isServed(t, listenertest.Done, m.Follows)
	first := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, first)
	request, err := http.NewRequest(http.MethodDelete, m.listener.URL+"/v1/sessions/"+m.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+clientToken)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	t.Logf("the session stopped: %s", answer.Status)
	testwait.Until(t, "the listener to have noted the place and deleted the consumer", func() (error, bool) {
		_, err := m.JS.GetLastMsg(bus.Stream, bus.SessionResumeSubject(m.ID))
		return err, err == nil && m.consumer(t) == nil
	})
	note, err := m.JS.GetLastMsg(bus.Stream, bus.SessionResumeSubject(m.ID))
	t.Logf("consumer %v, note %v %v", m.consumer(t), note, err)
	later := m.mail(t, m.Follows, "while nobody serves it")
	state, err := open(t, m.URL).OldSide().Look(testwait.Context(t), m.ID)
	t.Logf("first %d, later %d: the look gave %s, lost %q, place error %v, list error %v, %v", first, later, placeText(state), state.Lost, state.PlaceErr, state.ListErr, err)
	if state.Place == nil || state.Place.Seq < first || state.Place.Seq >= later {
		t.Error("the place is not between the two messages")
	}
}

func TestProbeMailPassedOverSoonAfterTheLastDelivery(t *testing.T) {
	t.Parallel()
	hub := livetest.StartThree(t)
	for i, after := range []time.Duration{0, 2 * time.Second, 4 * time.Second, 6 * time.Second} {
		t.Run(after.String(), func(t *testing.T) {
			r := hub.Of(fmt.Sprintf("ses_soon_%d", i))
			added := r.Follows + "_added"
			r.Put(t, bus.InterestBucket, store.Interest{SessionID: r.ID, MachineID: "machine", UpdatedAt: 1, Topics: []string{r.Follows, added}})
			r.Consumer(t, r.FixedName(t), 0, 0)
			r.Seen(t, time.Hour)
			first := storedAt(t, hub, r.Follows)
			got, err := pullsOf(t, r, r.FixedName(t)).Fetch(1, nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			if err := got[0].AckSync(nats.Context(testwait.Context(t))); err != nil {
				t.Fatal(err)
			}
			time.Sleep(after)
			later := storedAt(t, hub, added)
			hub.Mail(t, other, other)
			last := storedAt(t, hub, other)
			awaitPassedOver(t, r, r.FixedName(t), last)
			state, err := open(t, r.URL).OldSide().Look(testwait.Context(t), r.ID)
			t.Logf("confirmed %d, passed over %d, last %d: %s %v, skipped %t", first, later, last, placeText(state), err, state.Place != nil && state.Place.Seq >= later)
		})
	}
}

func TestProbeAnUnknownPlaceInALogThatLostItsBeginning(t *testing.T) {
	t.Parallel()
	s := newStand(t, consumernames.ModeFixed, nil)
	m := s.mover(t, "nobody noted its place")
	m.requireMoved(t, moveCase{set: func(t *testing.T, m *mover) started {
		m.stores(t, m.Follows)
		for range 4 {
			m.mail(t, m.Follows, "lost")
		}
		kept := m.mail(t, m.Follows, "kept")
		m.mail(t, m.Follows, "kept too")
		if err := m.JS.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: kept}); err != nil {
			t.Fatal(err)
		}
		first, last := m.lastNumber(t)
		t.Logf("the log holds %d to %d, the oldest kept message is %d", first, last, kept)
		if first != kept || first < 4 {
			t.Fatal("precondition: the log begins where it should not")
		}
		return started{source: native.StartSourceNone, reason: native.FloorUnknownConsumerMissing, topics: []string{m.Follows}}
	}})
	record, _ := m.record(t)
	t.Logf("the new side starts at %+v", record.Change.Start)
}
