package unanswered

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestOnlyAMissingAnswerIsWaitedOut(t *testing.T) {
	for _, err := range []error{
		ErrLimit, nats.ErrNoResponders, jetstream.ErrNoStreamResponse, nats.ErrTimeout, nats.ErrDisconnected, nats.ErrReconnectBufExceeded, bus.ErrNotFromLeader, bus.ErrOtherAnswer,
		jetstream.ErrInvalidJSAck, jetstream.ErrInvalidJetStreamResponse, jetstream.ErrConsumerCreationResponseEmpty, jetstream.ErrConsumerResetResponseEmpty,
		&jetstream.APIError{Code: 503, ErrorCode: 10008}, &jetstream.APIError{Code: 500, ErrorCode: 10009},
		&nats.APIError{Code: 503, ErrorCode: 10008}, &nats.APIError{Code: 500, ErrorCode: 10009},
		&jetstream.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}, &nats.APIError{Code: 503, ErrorCode: 10077, Description: "raft: no leader"},
	} {
		if !Is(fmt.Errorf("wrapped: %w", err)) {
			t.Errorf("%v is not taken for a missing answer", err)
		}
	}
	for _, err := range []error{
		nil, context.DeadlineExceeded, context.Canceled, nats.ErrConnectionClosed, nats.ErrMsgNotFound, nats.ErrPermissionViolation, jetstream.ErrStreamNotFound,
		&jetstream.APIError{Code: 400, ErrorCode: 10071}, &nats.APIError{Code: 400, ErrorCode: 10071},
		&jetstream.APIError{Code: 500, ErrorCode: 10051}, &nats.APIError{Code: 500, ErrorCode: 10051},
		&jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}, &nats.APIError{Code: 503, ErrorCode: 10077, Description: "maximum messages exceeded"},
		&jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum messages per subject exceeded"}, &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "message too large"},
	} {
		if Is(err) {
			t.Errorf("%v is taken for a missing answer", err)
		}
	}
}

func TestAReadIsAskedAgainEachSecondUntilItsAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		leads, within time.Duration
		before, want  error
		answers       bool
	}{
		"no answer before a leader is there":   {leads: 2500 * time.Millisecond, within: 3 * time.Second, answers: true},
		"an answer of a server that leads not": {leads: 2500 * time.Millisecond, within: 3 * time.Second, before: bus.ErrNotFromLeader, answers: true},
		"an answer at once":                    {answers: true},
		"another error at once":                {leads: time.Hour, before: jetstream.ErrStreamNotFound, want: jetstream.ErrStreamNotFound},
		"a server that leads after 0.3 s":      {leads: 300 * time.Millisecond, within: 600 * time.Millisecond, before: bus.ErrNotFromLeader, answers: true},
		"no answer at all":                     {leads: time.Hour, within: 5 * time.Second, want: ErrLimit},
		"no answer of a server that leads":     {leads: time.Hour, within: 5 * time.Second, before: bus.ErrNotFromLeader, want: bus.ErrNotFromLeader},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				answer, err := Read(t.Context(), 5*time.Second, func(ctx context.Context) (string, error) {
					switch {
					case time.Since(began) >= c.leads:
						return "answer", nil
					case c.before != nil:
						return "", c.before
					}
					<-ctx.Done()
					return "", ctx.Err()
				})
				if took := time.Since(began); took > c.within || !errors.Is(err, c.want) || (answer != "") != c.answers {
					t.Errorf("after %s: %q, %v; want an answer %t, or %v, within %s", took, answer, err, c.answers, c.want, c.within)
				}
			})
		})
	}
}

type answering struct {
	ack *jetstream.PubAck
	err error
}

func (a answering) PublishMsg(context.Context, *nats.Msg, ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return a.ack, a.err
}

func TestAnAnswerToAnotherWriteIsAMissingAnswer(t *testing.T) {
	for _, tc := range []struct {
		stream string
		seq    uint64
		own    bool
	}{{"LOG", 8, true}, {"LOG", 7, false}, {"LOG", 6, false}, {"OTHER", 8, false}} {
		if _, err := Write(t.Context(), answering{ack: &jetstream.PubAck{Stream: tc.stream, Sequence: tc.seq}}, &nats.Msg{}, "LOG", 7, time.Hour); (err == nil) != tc.own || Is(err) == tc.own {
			t.Errorf("number %d of %s for a write to LOG above 7: %v, want its own answer %t", tc.seq, tc.stream, err, tc.own)
		}
	}
	if _, err := Write(t.Context(), answering{err: nats.ErrNoResponders}, &nats.Msg{}, "LOG", 7, time.Hour); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a write that nobody takes: %v", err)
	}
}

func TestARequestEndsAtItsLimitOrWithItsSender(t *testing.T) {
	silent := func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() }
	synctest.Test(t, func(t *testing.T) {
		long, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		began := time.Now()
		if _, err := Ask(long, time.Second, silent); !errors.Is(err, ErrLimit) || time.Since(began) != time.Second {
			t.Errorf("a silent request for a sender with an hour ended after %s with %v, want its limit after 1s", time.Since(began), err)
		}
		short, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if _, err := Ask(short, time.Hour, silent); errors.Is(err, ErrLimit) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a silent request for a sender with a second ended with %v, want the sender's own end", err)
		}
	})
	if got, err := Ask(t.Context(), time.Hour, func(context.Context) (int, error) { return 7, nil }); got != 7 || err != nil {
		t.Errorf("an answer: %d, %v", got, err)
	}
}

func TestAWaitPausesLongerEachTimeAndIsNotedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var notes []Note
		w := Wait{What: "row", Note: func(n Note) { notes = append(notes, n) }}
		w.End()
		began := time.Now()
		var pauses []time.Duration
		for range 7 {
			sent := time.Now()
			err := nats.ErrNoResponders
			if len(pauses) == 6 {
				time.Sleep(time.Second)
				err = fmt.Errorf("%w (1s)", ErrLimit)
			}
			asked := time.Now()
			if err := w.Again(t.Context(), sent, err); err != nil {
				t.Fatal(err)
			}
			pauses = append(pauses, time.Since(asked)/time.Millisecond)
		}
		if want := []time.Duration{10, 20, 40, 80, 160, 250, 250}; !slices.Equal(pauses, want) {
			t.Errorf("the pauses in ms: %d, want %d", pauses, want)
		}
		length := time.Since(began)
		w.End()
		w.End()
		if len(notes) != 2 || notes[0].Kind != Limit || notes[0].Took != time.Second || notes[1].Kind != Waited || notes[1].What != "row" ||
			!notes[1].At.Equal(began) || notes[1].Took != length || notes[1].Tries != 7 || !errors.Is(notes[1].Err, ErrLimit) {
			t.Errorf("the notes: %+v, want the one limit and the whole wait of %s from %s", notes, length, began)
		}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if err := w.Again(gone, time.Now(), nats.ErrNoResponders); !errors.Is(err, context.Canceled) {
			t.Errorf("a pause whose sender ends: %v", err)
		}
	})
}
