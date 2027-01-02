// Package unanswered says which ends of a request to a NATS server are a missing answer, and waits them
// out. A write without an answer can stand all the same, so its sender asks before it goes on.
// A request that did not fit the client's buffer while it had no connection counts as unanswered too, though
// it was never sent.
package unanswered

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
)

// ErrLimit means that no server answered a request within the time that one request has.
var ErrLimit = errors.New("no server answered within the limit of one request")

var full = []string{"maximum bytes exceeded", "maximum messages exceeded", "maximum messages per subject exceeded", "message too large"}

var missing = []error{
	ErrLimit, nats.ErrNoResponders, jetstream.ErrNoStreamResponse, nats.ErrTimeout, nats.ErrDisconnected, nats.ErrReconnectBufExceeded,
	bus.ErrNotFromLeader, bus.ErrOtherAnswer,
	jetstream.ErrInvalidJSAck, jetstream.ErrInvalidJetStreamResponse, jetstream.ErrConsumerCreationResponseEmpty, jetstream.ErrConsumerResetResponseEmpty,
}

// Is reports whether err is a missing answer, an answer that only the stream's leader could have given and
// another server gave, the answer to another request, or an answer that the server could not take the
// request for now (kvpublish.Unavailable). A full stream and a message too large for it come under one of
// those codes too, and are answers: asking again changes nothing. That the leader holds no such message, or
// that its store cannot read it (bus.LeaderReturnedNoMessage), is an answer as well. The end of the sender's
// own context is no missing answer.
func Is(err error) bool {
	for _, answerless := range missing {
		if errors.Is(err, answerless) {
			return true
		}
	}
	var code uint16
	var text string
	var answer *jetstream.APIError
	var legacy *nats.APIError
	if errors.As(err, &answer) {
		code, text = uint16(answer.ErrorCode), answer.Description
	} else if errors.As(err, &legacy) {
		code, text = uint16(legacy.ErrorCode), legacy.Description
	}
	return kvpublish.Unavailable(code) && !slices.Contains(full, text)
}

// Ask sends one request, which ends at limit however long ctx still lives. The client takes a limit of its
// own only for a context without a deadline.
func Ask[T any](ctx context.Context, limit time.Duration, request func(context.Context) (T, error)) (T, error) {
	limited, stop := context.WithTimeout(ctx, limit)
	defer stop()
	answer, err := request(limited)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("%w (%s): %w", ErrLimit, limit, err)
	}
	return answer, err
}

const askAgain = time.Second

// Read is Ask for a request that changes nothing. It sends it again each second within limit until one gets its
// answer, and gives that: a server that began to lead only after a request came never answers that request. Where
// each request has ended with a missing answer, the next one goes after the pauses of a Wait.
func Read[T any](ctx context.Context, limit time.Duration, request func(context.Context) (T, error)) (T, error) {
	var last error
	answer, err := Ask(ctx, limit, func(ctx context.Context) (T, error) {
		type result struct {
			answer T
			err    error
		}
		results := make(chan result)
		ask := func() {
			answer, err := request(ctx)
			select {
			case results <- result{answer, err}:
			case <-ctx.Done():
			}
		}
		again := time.NewTimer(askAgain)
		defer again.Stop()
		open, pause := 1, time.Duration(0)
		go ask()
		for {
			select {
			case got := <-results:
				if !Is(got.err) {
					return got.answer, got.err
				}
				last = got.err
				if open--; open == 0 {
					pause = longer(pause)
					again.Reset(pause)
				}
			case <-again.C:
				open++
				again.Reset(askAgain)
				go ask()
			case <-ctx.Done():
				var none T
				return none, ctx.Err()
			}
		}
	})
	if last != nil && errors.Is(err, ErrLimit) {
		err = fmt.Errorf("%w, after %w", err, last)
	}
	return answer, err
}

// Publisher sends a message to a stream and gives the stream's answer; jetstream.JetStream is one.
type Publisher interface {
	PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

// Write sends msg to stream once, as Ask does, for a sender that knows of number known there. An answer that
// names another stream, or no higher number, wraps bus.ErrOtherAnswer. The answer to another write to the same
// stream passes where its number is higher: nothing in it shows whose it is.
func Write(ctx context.Context, js Publisher, msg *nats.Msg, stream string, known uint64, limit time.Duration) (*jetstream.PubAck, error) {
	ack, err := Ask(ctx, limit, func(ctx context.Context) (*jetstream.PubAck, error) {
		return js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
	})
	if err == nil {
		err = bus.RefuseCrossedAck(ack, stream, known)
	}
	return ack, err
}

// Kind is what a Note is about.
type Kind string

const (
	// Limit is a request that ended at its limit.
	Limit Kind = "limit"
	// Waited is a whole stretch without an answer.
	Waited Kind = "wait"
	// Restarted is a new start of a log reader.
	Restarted Kind = "restart"
	// Unknown is an error that the program does not know and reads on after.
	Unknown Kind = "unknown"
)

// Note is one thing that a sender of requests noted: at what time, how long it took, after how many
// requests, and with which error.
type Note struct {
	Kind  Kind
	What  string
	At    time.Time
	Took  time.Duration
	Tries int
	Err   error
}

const (
	firstPause   = 10 * time.Millisecond
	longestPause = 250 * time.Millisecond
)

func longer(pause time.Duration) time.Duration { return min(max(2*pause, firstPause), longestPause) }

// Wait is a stretch in which What gets no answer. It tells Note, where there is one, of each request that
// ended at its limit and of the whole stretch.
type Wait struct {
	What string
	Note func(Note)

	began time.Time
	pause time.Duration
	tries int
	last  error
}

func (w *Wait) note(n Note) {
	if w.Note != nil {
		n.What = w.What
		w.Note(n)
	}
}

// Missed takes a request, sent at sent, that ended with the missing answer err.
func (w *Wait) Missed(sent time.Time, err error) {
	if w.tries == 0 {
		w.began = sent
	}
	w.tries++
	w.last = err
	if errors.Is(err, ErrLimit) {
		w.note(Note{Kind: Limit, At: sent, Took: time.Since(sent), Err: err})
	}
}

// Pause returns when the next request may go: after 10 ms at first and twice as long each time, up to
// 250 ms, so that a sender goes on soon after a leader is there. It returns early with ctx's error.
func (w *Wait) Pause(ctx context.Context) error {
	w.pause = longer(w.pause)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(w.pause):
		return nil
	}
}

// Again is Missed and then Pause.
func (w *Wait) Again(ctx context.Context, sent time.Time, err error) error {
	w.Missed(sent, err)
	return w.Pause(ctx)
}

// End ends the stretch, if there was one: an answer came, or the sender gives up.
func (w *Wait) End() {
	if w.tries != 0 {
		w.note(Note{Kind: Waited, At: w.began, Took: time.Since(w.began), Tries: w.tries, Err: w.last})
	}
	w.pause, w.tries, w.last = 0, 0, nil
}
