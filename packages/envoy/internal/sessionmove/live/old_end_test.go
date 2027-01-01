package live_test

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/live/livetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPlaceAtAnOldEndOfTheLog(t *testing.T) {
	t.Parallel()
	const place, old, unknown, lost = 3, 2, "nobody can tell yet", "stream_replaced"
	delivered := func(t *testing.T, s *livetest.Hub) {
		s.Mail(t, slices.Repeat([]string{topic}, 4)...)
		s.Consumer(t, livetest.FixedName(t), 4, 3)
	}
	undelivered := func(t *testing.T, s *livetest.Hub) {
		s.Mail(t, topic, topic, topic, topic)
		if _, err := s.JS.AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Durable: livetest.FixedName(t), FilterSubjects: []string{topic}, AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true,
			DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: 4,
		}); err != nil {
			t.Fatal(err)
		}
	}
	noted := func(t *testing.T, s *livetest.Hub) {
		s.Mail(t, topic, topic, topic)
		s.Note(t, bus.SessionResumeRecord{Floor: 3, StreamID: "log-one", Since: time.Now().Add(-time.Minute)})
	}
	type answers func(t *testing.T, copies *testnats.ThreeCopies, s *livetest.Hub)
	oldEndAt := func(last uint64, after time.Duration) answers {
		return func(_ *testing.T, copies *testnats.ThreeCopies, _ *livetest.Hub) { copies.NameEnd(last, after) }
	}
	oldEnd := func(after time.Duration) answers { return oldEndAt(old, after) }
	trueEnd := func(_ *testing.T, copies *testnats.ThreeCopies, _ *livetest.Hub) { copies.NameTrueEnd() }
	grew := func(from uint64) answers {
		return func(_ *testing.T, copies *testnats.ThreeCopies, _ *livetest.Hub) {
			copies.StoreLaterFrom(from)
			copies.NameTrueEnd()
		}
	}
	placeIsGone := func(t *testing.T, _ *testnats.ThreeCopies, s *livetest.Hub) {
		if err := s.JS.DeleteMsg(bus.Stream, place); err != nil {
			t.Fatal(err)
		}
	}
	type look struct {
		answers answers
		want    string
	}
	for _, position := range []struct {
		name             string
		set              func(t *testing.T, s *livetest.Hub)
		kept             string
		grown, grownGone string
	}{
		{"a consumer that delivered", delivered, "3 server", "2 server", "1 server"},
		{"a consumer that delivered nothing yet", undelivered, "3 server", "2 server", "1 server"},
		{"a note", noted, "3 note", lost, "3 note"},
	} {
		for _, tc := range []struct {
			name  string
			looks []look
		}{
			{"an old end, then the true one", []look{{oldEnd(0), unknown}, {trueEnd, position.kept}}},
			{"an old end at the place", []look{{oldEndAt(place, 0), position.kept}}},
			{"a log that lost the messages", []look{{oldEnd(0), unknown}, {oldEnd(119 * time.Second), unknown}, {oldEnd(121 * time.Second), lost}, {oldEnd(130 * time.Second), lost}}},
			{"a log that lost them and grows past the place during the wait", []look{{oldEnd(0), unknown}, {grew(place), lost}, {grew(place), lost}}},
			{"a log that lost them and grew past the place before the first question", []look{{grew(place), position.grown}, {grew(place), position.grown}}},
			{"such a log without the message at the place", []look{{func(t *testing.T, copies *testnats.ThreeCopies, s *livetest.Hub) {
				placeIsGone(t, copies, s)
				grew(place-1)(t, copies, s)
			}, position.grownGone}}},
			{"a later message is stored after the place", []look{{grew(place + 1), position.kept}}},
			{"the message at the place is gone", []look{{placeIsGone, position.kept}}},
		} {
			t.Run(position.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				s := livetest.Start(t, "", "_INBOX.>")
				s.Put(t, bus.InterestBucket, store.Interest{SessionID: moved, MachineID: "machine", UpdatedAt: 1, Topics: []string{topic}})
				position.set(t, s)
				copies := testnats.StartThreeCopies(t, as(t, s.URL, url.UserPassword("admin", "admin")), bus.Stream)
				side := open(t, as(t, copies.URL(), nil)).OldSide()
				for i, look := range tc.looks {
					look.answers(t, copies, s)
					state, err := side.Look(testwait.Context(t), moved)
					if err != nil || state.ListErr != nil {
						t.Fatalf("look %d gave %v and %v", i+1, err, state.ListErr)
					}
					if got := placeText(state); got != look.want {
						t.Fatalf("look %d gave %q, want %q", i+1, got, look.want)
					}
				}
			})
		}
	}
}

func TestAConsumerWithoutTheTimeOfItsLastDeliveryKeepsItsPlace(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "", "_INBOX.>")
	s.Mail(t, topic, topic)
	s.Consumer(t, livetest.FixedName(t), 2, 1)
	admin := as(t, s.URL, url.UserPassword("admin", "admin"))
	copies := testnats.StartThreeCopies(t, admin, bus.Stream)
	copies.StoreLaterFrom(1)
	restarted := testnats.ChangeAnswersOn(t, copies.URL(), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+livetest.FixedName(t), func(_ []byte, answer map[string]any) error {
		delivered, held := answer["delivered"].(map[string]any)
		if _, timed := delivered["last_active"]; !held || !timed {
			return errors.New("the answer holds no time of the last delivery to take away")
		}
		delete(delivered, "last_active")
		return nil
	})
	state, err := open(t, as(t, restarted, nil)).OldSide().Look(testwait.Context(t), moved)
	if got := placeText(state); err != nil || got != "1 server" {
		t.Errorf("the look gave %q and %v", got, err)
	}
}

func as(t *testing.T, at string, user *url.Userinfo) string {
	t.Helper()
	parsed, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = user
	return parsed.String()
}

func placeText(state sessionmove.OldState) string {
	switch {
	case errors.Is(state.PlaceErr, sessionmove.ErrOldEnd):
		return "nobody can tell yet"
	case state.PlaceErr != nil:
		return state.PlaceErr.Error()
	case state.Place == nil:
		return string(state.Lost)
	}
	return fmt.Sprintf("%d %s", state.Place.Seq, state.Place.Source)
}
