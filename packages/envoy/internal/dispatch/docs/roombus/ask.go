package roombus

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
)

const probeWait = 500 * time.Millisecond

// Ask puts q to owner and to each other process that holds a room of q.Room, and gives each their
// answers until owner's has come. It calls each one answer at a time, and never after it returned.
//
// It returns nil once owner has answered, ErrOwnerGone when nothing subscribes for owner, and
// ErrRefused when owner refused, or when another process refused before owner's answer came. ctx
// must have a deadline. A request on a frozen socket waits for the connection's lock and does not
// see that deadline, so Ask leaves it behind and ends in time. A process that is itself the owner,
// or that reads no live owner, has nobody to wait for and does not Ask.
func (b *Bus) Ask(ctx context.Context, owner string, q Query, each func(Answer)) error {
	q.ID, q.Sender, q.Owner = uuid.NewString(), b.process, owner
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var mu sync.Mutex
	var ended, refused bool
	hear := func(answer wireAnswer) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case ended:
		case answer.Refused:
			refused = true
		default:
			each(answer.Answer)
		}
	}
	go func() {
		err := b.request(ctx, KindQuery, q.Room, q, func(answer wireAnswer) bool {
			hear(answer)
			return false
		})
		if ctx.Err() == nil && !errors.Is(err, envoybus.ErrNoResponders) {
			b.logger.Warn("dispatch: ask the other processes about a document's rooms; its owner alone answers",
				"room", q.Room, "kind", q.Kind, "error", err)
		}
	}()

	answer, err := b.askOwner(ctx, q)
	if err == nil {
		hear(answer)
	}
	mu.Lock()
	defer mu.Unlock()
	ended = true
	if err == nil && refused {
		return ErrRefused
	}
	return err
}

// Probe asks whether process is on the bus: nil says that it answered and ErrOwnerGone that nothing
// subscribes for it. Any other error, among them the end of the half second that Probe waits, leaves
// open that it lives.
func (b *Bus) Probe(ctx context.Context, process string) error {
	ctx, cancel := clock.WithShownTimeout(b.clock, ctx, probeWait)
	defer cancel()
	answer, err := b.askOwner(ctx, Query{ID: uuid.NewString(), Sender: b.process, Kind: queryProbe, Owner: process})
	if err == nil && answer.Refused {
		return ErrRefused
	}
	return err
}

func (b *Bus) askOwner(ctx context.Context, q Query) (wireAnswer, error) {
	type ending struct {
		answer wireAnswer
		err    error
	}
	ended := make(chan ending, 1)
	go func() {
		var end ending
		end.err = b.request(ctx, KindOwner, q.Owner, q, func(answer wireAnswer) bool {
			end.answer = answer
			return true
		})
		ended <- end
	}()
	select {
	case end := <-ended:
		if errors.Is(end.err, envoybus.ErrNoResponders) {
			return wireAnswer{}, ErrOwnerGone
		}
		return end.answer, end.err
	case <-ctx.Done():
		return wireAnswer{}, ctx.Err()
	}
}

func (b *Bus) request(ctx context.Context, kind Kind, document string, q Query, answered func(wireAnswer) (done bool)) error {
	if b.faults.dropsSent(kind) {
		<-ctx.Done()
		return ctx.Err()
	}
	subject, err := envoybus.RoomSubject(document, string(kind))
	if err != nil {
		return err
	}
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	_, err = b.transport.Request(ctx, subject, body, queryBound, func(m envoybus.RoomMessage) bool {
		var answer wireAnswer
		return json.Unmarshal(m.Data, &answer) == nil && answer.ID == q.ID && answered(answer)
	})
	return err
}
