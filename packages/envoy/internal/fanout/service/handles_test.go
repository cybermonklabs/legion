package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	fanoutmetrics "github.com/sjawhar/envoy/internal/fanout/metrics"
	"github.com/sjawhar/envoy/internal/fanout/owner"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type server struct {
	jetstream.JetStream
	took []string
	err  error
}

func (s *server) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.took = append(s.took, msg.Subject)
	return &jetstream.PubAck{}, s.err
}

func TestACopyGoesOverThePresentConnectionOfTheOwnerAlone(t *testing.T) {
	clock := clocktest.New(time.Unix(0, 0))
	held := map[int]bool{}
	c := &copying{}
	c.copies = copyHandle{writeHandle: writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Write }}}, owned: c.owned}
	for slice := range native.FanoutSlices {
		c.slices[slice].Store(&copier{taken: Taken{Claim: func() (state.Owner, bool) { return state.Owner{}, held[slice] }}})
		held[slice] = true
	}
	next := func(err error) *server {
		s := &server{err: err}
		c.on.Store(&Stores{Life: &Life{ctx: t.Context(), clock: clock, until: clock.Now().Add(time.Minute)}, Mailboxes: Servers{Write: s}})
		return s
	}
	send := func() error {
		_, err := c.copies.PublishMsg(t.Context(), &nats.Msg{Subject: native.SessionMailboxPrefix + "ses_a.context"})
		return err
	}
	first := next(nil)
	if err := send(); err != nil {
		t.Fatal(err)
	}
	second := next(nil)
	if err := send(); err != nil || len(first.took) != 1 || len(second.took) != 1 {
		t.Fatalf("after the next connections came: %v, with %v on the old one and %v on the new one, want one copy on each", err, first.took, second.took)
	}
	clock.Advance(time.Minute)
	if err := send(); !unanswered.Is(err) || len(second.took) != 1 {
		t.Errorf("past the end of the connections: %v with %v, want no write and an error that is asked again", err, second.took)
	}
	next(nats.ErrConnectionClosed)
	if err := send(); !unanswered.Is(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("on a connection that has closed: %v, want an error that is asked again", err)
	}
	last := next(nil)
	for slice := range held {
		held[slice] = false
	}
	if err := send(); !errors.Is(err, owner.ErrNotHeld) || len(last.took) != 0 {
		t.Errorf("without the claim: %v with %v, want no write", err, last.took)
	}
}

type blocked struct {
	jetstream.JetStream
	opened chan string
}

func (blocked) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: time.Minute}
}

func (blocked) Conn() *nats.Conn { return &nats.Conn{} }

func (b blocked) PublishMsg(ctx context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	b.opened <- msg.Subject
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTheNextConnectionsBringTheirLimitOfQuietCopies(t *testing.T) {
	c := &copying{writers: map[string]*copywrite.Writer{}}
	c.copies = copyHandle{writeHandle: writeHandle{handle{on: &c.on, of: func(on *Stores) jetstream.JetStream { return on.Mailboxes.Write }}}, owned: func(string) error { return nil }}
	js := blocked{opened: make(chan string, 4)}
	on := func(quiet int) *Stores {
		return &Stores{Life: &Life{ctx: t.Context(), clock: clock.Real(), until: time.Now().Add(time.Minute)}, Mailboxes: Servers{Write: js}, QuietCopies: quiet}
	}
	c.goOnWith(on(1))
	writer := c.writer("mailbox")
	t.Cleanup(func() {
		ended, end := context.WithCancel(t.Context())
		end()
		_ = writer.Close(ended)
	})
	for i := range 4 {
		writer.Send(route.Copy{Session: fmt.Sprintf("ses_%d", i), Context: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, ListSeq: 1, Change: 1, MessageID: strings.Repeat("b", 64)},
			route.Message{LogID: "log", Seq: 1, StoredAt: 1}, func(copywrite.Result) {})
	}
	testwait.Receive(t, "the one copy that the first connections allow", js.opened)
	c.goOnWith(on(3))
	for range 2 {
		testwait.Receive(t, "a further copy under the limit of the next connections", js.opened)
	}
	select {
	case more := <-js.opened:
		t.Errorf("a fourth copy is open on %s under a limit of three", more)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestABucketIsAskedForAgainUntilItsNextLeaderAnswers(t *testing.T) {
	missing := errors.New("no such bucket")
	for name, c := range map[string]struct {
		leads, takes time.Duration
		answer       error
		within       time.Duration
	}{
		"a leader after 6.5 seconds":        {leads: 6500 * time.Millisecond, within: 7500 * time.Millisecond},
		"an answer that takes three":        {takes: 3 * time.Second, within: 3 * time.Second},
		"the answer that there is no such":  {answer: missing},
		"no leader at all":                  {leads: time.Hour, answer: unanswered.ErrLimit, within: bucketLimit},
		"an answer after that, which is no": {leads: 2500 * time.Millisecond, answer: missing, within: 3500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				_, err := answeredAt(t.Context(), func(ctx context.Context) (struct{}, error) {
					var answers <-chan time.Time
					if time.Since(began) >= c.leads {
						answers = time.After(c.takes)
					}
					select {
					case <-answers:
						return struct{}{}, c.answer
					case <-ctx.Done():
						return struct{}{}, ctx.Err()
					}
				})
				if took := time.Since(began); !errors.Is(err, c.answer) || took > c.within {
					t.Errorf("the bucket came after %s with %v, want %v within %s", took, err, c.answer, c.within)
				}
			})
		})
	}
}

type laterLed struct {
	jetstream.JetStream
	leads time.Time
}

func (laterLed) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: 5 * time.Second}
}

func (l laterLed) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if time.Now().Before(l.leads) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return ledStream{name: name}, nil
}

type ledStream struct {
	jetstream.Stream
	name string
}

func (s ledStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: s.name, Metadata: map[string]string{bus.StreamIDMetadataKey: "id"}}, Cluster: &jetstream.ClusterInfo{Leader: "one"}}
}

func TestAStartWaitsUntilTheSessionRecordsHaveALeader(t *testing.T) {
	claimed := errors.New("the start asked for its claim")
	for name, c := range map[string]struct {
		leads, within time.Duration
		want          error
		says          string
	}{
		"two seconds after the first question": {2 * time.Second, 2 * time.Second, claimed, ""},
		"not within one request's time":        {time.Hour, 5 * time.Second, unanswered.ErrLimit, "KV_" + topology.SessionRecordsBucket},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				of := newCopying(Values{}, clock.Real())
				of.goOnWith(&Stores{Life: &Life{ctx: t.Context(), clock: clock.Real(), until: began.Add(time.Hour)}, Records: laterLed{leads: began.Add(c.leads)}})
				s := &copier{of: of, ctx: t.Context(), values: fanoutmetrics.New(metrics.New(), clock.Real()).Slice(0, nil)}
				err := s.copy(func(context.Context) (state.Owner, error) { return state.Owner{}, claimed })
				if took := time.Since(began); took > c.within || !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
					t.Errorf("the start ended after %s with %v, want %v with %q within %s", took, err, c.want, c.says, c.within)
				}
			})
		})
	}
}
