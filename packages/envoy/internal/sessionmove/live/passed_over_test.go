package live_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const pastTheClocks = 6 * time.Second

func TestThreeServersThatPassOverTheMailOfOthersKeepThePlace(t *testing.T) {
	t.Parallel()
	hub := livetest.StartThree(t)
	type reader struct {
		*livetest.Hub
		held *nats.Msg
	}
	readers := map[string]*reader{}
	for _, tc := range []struct {
		name          string
		gets, confirm bool
	}{
		{name: "confirmed at once", gets: true, confirm: true},
		{name: "confirmed late", gets: true},
		{name: "no mail yet"},
	} {
		r := &reader{Hub: hub.Of("ses_" + fmt.Sprint(len(readers)))}
		readers[tc.name] = r
		r.Put(t, bus.InterestBucket, store.Interest{SessionID: r.ID, MachineID: "machine", UpdatedAt: 1, Topics: []string{r.Follows}})
		r.Consumer(t, r.FixedName(t), 0, 0)
		if !tc.gets {
			continue
		}
		r.Mail(t, r.Follows)
		got, err := pullsOf(t, r.Hub, r.FixedName(t)).Fetch(1, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		if !tc.confirm {
			r.held = got[0]
		} else if err := got[0].AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(pastTheClocks)
	hub.Mail(t, other, other, other)
	log, err := hub.JS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range readers {
		t.Run(name, func(t *testing.T) {
			awaitPassedOver(t, r.Hub, r.FixedName(t), log.State.LastSeq)
			if r.held != nil {
				if err := r.held.AckSync(nats.Context(testwait.Context(t))); err != nil {
					t.Fatal(err)
				}
			}
			state, err := open(t, r.URL).OldSide().Look(testwait.Context(t), r.ID)
			if got, want := placeText(state), fmt.Sprintf("%d server", log.State.LastSeq); err != nil || got != want {
				t.Errorf("the look gave %q and %v, want %q", got, err, want)
			}
		})
	}
}

func pullsOf(t *testing.T, s *livetest.Hub, consumer string) *nats.Subscription {
	t.Helper()
	pulls, err := s.JS.PullSubscribe("", consumer, nats.Bind(bus.Stream, consumer))
	if err != nil {
		t.Fatal(err)
	}
	return pulls
}

func awaitPassedOver(t *testing.T, s *livetest.Hub, consumer string, last uint64) {
	t.Helper()
	pulls := pullsOf(t, s, consumer)
	testwait.Until(t, fmt.Sprintf("the server to pass over message %d without a delivery", last), func() (string, bool) {
		if got, _ := pulls.Fetch(1, nats.MaxWait(100*time.Millisecond)); len(got) > 0 {
			t.Fatalf("the consumer delivered a message on %s", got[0].Subject)
		}
		info, err := s.JS.ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d", info.Delivered.Stream), info.Delivered.Stream >= last
	})
}

func TestAMoveBringsMailThatTheServerPassedOver(t *testing.T) {
	t.Parallel()
	_, s := standOnThreeServers(t)
	m := s.mover(t, "adds a topic")
	m.isServed(t, listenertest.Done, m.Follows)
	confirmed := m.mail(t, m.Follows, "first")
	m.awaitConfirmed(t, confirmed)
	time.Sleep(pastTheClocks)
	added := "notifications.team.added"
	passed := m.mail(t, added, "passed over")
	last := m.mail(t, added, "passed over too")
	awaitPassedOver(t, m.Hub, m.consumer(t).Name, last)
	if answer := m.registers(t, m.Follows, added); answer.status != http.StatusOK {
		t.Fatalf("the registration with the added topic answered %d %s", answer.status, answer.body)
	}
	if info := m.consumer(t); info.NumPending != 0 || info.AckFloor.Stream < confirmed || info.Delivered.Stream < last {
		t.Fatalf("with the added topic the consumer has %d messages to come, confirmed %d and delivered %d", info.NumPending, info.AckFloor.Stream, info.Delivered.Stream)
	}
	stood := m.consumer(t)
	run := m.start(t)
	m.awaitPermission(t)
	m.hasTheListenerAsk(t)
	if result, code := run.end(t); code != sessionmove.ExitDone {
		t.Fatalf("the move ended with %d and\n%s", code, result)
	}
	m.requireStart(t, started{source: native.StartSourceServer, from: passed - 1, below: passed, topics: []string{m.Follows, added}})
	m.requireHandedOver(t, stood)
	record, _ := m.record(t)
	next, err := m.JS.SubscribeSync(added, nats.BindStream(bus.Stream), nats.OrderedConsumer(), nats.StartSequence(record.Change.Start.Seq+1))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []uint64{passed, last} {
		message, err := next.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if meta, err := message.Metadata(); err != nil || meta.Sequence.Stream != want {
			t.Errorf("the new side gets message %+v and %v, want message %d", meta, err, want)
		}
	}
}
