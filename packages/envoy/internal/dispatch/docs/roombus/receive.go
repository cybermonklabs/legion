package roombus

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/poolguard"
)

const dropCountPeriod = 3 * time.Second

var queryBound = envoybus.QueueBound{Messages: 256, Bytes: 4 << 20}

var receiveBounds = map[Kind]envoybus.QueueBound{
	KindRelay:     {Messages: 1024, Bytes: 16 << 20},
	KindSignal:    {Messages: 1024, Bytes: 1 << 20},
	KindAwareness: {Messages: 1024, Bytes: 4 << 20},
	KindQuery:     queryBound,
	KindOwner:     queryBound,
}

// Receiver applies what the other processes say. RelayDropped holds up the relays behind it,
// QueryRefused the owner's queries behind it and Reread the losses behind it, so each only records
// the work. Each other method has one goroutine for its kind; Queried has two, one for the
// document's queries and one for the owner's.
//
// Queried reports false when this process holds no room of the document, and then nothing is
// answered. A process that the query names as Owner reports true always: its asker waits for it.
//
// QueryRefused gets each query but a probe to this process as the owner that came past the bound of
// waiting queries, before its asker hears of the refusal. It can run beside Queried, and the bus can
// bring the same query again, to Queried, once there is room.
//
// Reread says that messages may have been lost: the connection is back, or a queue was past its
// bound. One loss can call it more than once.
type Receiver interface {
	Relayed(ctx context.Context, relay Relay)
	RelayDropped(room string)
	Signalled(ctx context.Context, signal Signal)
	AwarenessHeard(ctx context.Context, room string, body []byte)
	Queried(ctx context.Context, query Query) (Answer, bool)
	QueryRefused(query Query)
	Reread()
}

type reception struct {
	*Bus
	receiver Receiver
	lost     chan struct{}
	open     map[Kind]*openSubscription
	watches  sync.WaitGroup
}

type openSubscription struct {
	Subscription
	counted uint64
}

// Run gives receiver what the other processes send, until ctx ends.
func (b *Bus) Run(ctx context.Context, receiver Receiver) error {
	r := &reception{Bus: b, receiver: receiver, lost: make(chan struct{}, 1), open: make(map[Kind]*openSubscription)}
	defer r.end()
	for _, kind := range everyKind {
		if err := r.subscribe(ctx, kind); err != nil {
			return err
		}
	}
	counts := clock.NewTicker(b.clock, dropCountPeriod, false)
	defer counts.Stop()
	for {
		if err := r.applyOwnerFault(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-b.faulted:
		case <-r.lost:
			r.countLosses()
			receiver.Reread()
		case <-counts.C():
			counts.Took()
			r.countLosses()
			counts.Next()
		}
	}
}

func (r *reception) subscribe(ctx context.Context, kind Kind) error {
	document := "*"
	if kind == KindOwner {
		document = r.process
	}
	pattern, err := envoybus.RoomPattern(document, string(kind))
	if err != nil {
		return err
	}
	handle, dropped := r.handlers(poolguard.ForConcurrentWorker(ctx), kind)
	sub, err := r.transport.Subscribe(pattern, receiveBounds[kind], handle, dropped)
	if err != nil {
		return fmt.Errorf("subscribe to the room bus's %s messages: %w", kind, err)
	}
	r.open[kind] = &openSubscription{Subscription: sub}
	r.watches.Go(func() {
		for {
			select {
			case <-sub.Lost():
				signal(r.lost)
			case <-sub.Done():
				return
			}
		}
	})
	return nil
}

func (r *reception) handlers(ctx context.Context, kind Kind) (handle, dropped func(envoybus.RoomMessage)) {
	switch kind {
	case KindRelay:
		handle = func(m envoybus.RoomMessage) {
			var relay Relay
			if r.decode(kind, m, &relay) && relay.Sender != r.process {
				relay.Room = documentOf(m)
				r.receiver.Relayed(ctx, relay)
			}
		}
		dropped = func(m envoybus.RoomMessage) { r.receiver.RelayDropped(documentOf(m)) }
	case KindSignal:
		handle = func(m envoybus.RoomMessage) {
			var signalled Signal
			if r.decode(kind, m, &signalled) && signalled.Sender != r.process {
				if signalled.Change != ChangeIssue {
					signalled.Room = documentOf(m)
				}
				r.receiver.Signalled(ctx, signalled)
			}
		}
		dropped = func(envoybus.RoomMessage) { signal(r.lost) }
	case KindAwareness:
		handle = func(m envoybus.RoomMessage) {
			var from struct {
				Sender string `json:"s"`
			}
			if r.decode(kind, m, &from) && from.Sender != r.process {
				r.receiver.AwarenessHeard(ctx, documentOf(m), m.Data)
			}
		}
	default:
		handle = func(m envoybus.RoomMessage) { r.answer(ctx, kind, m) }
		dropped = func(m envoybus.RoomMessage) { r.refuse(kind, m) }
	}
	return handle, dropped
}

func (b *Bus) decode(kind Kind, m envoybus.RoomMessage, into any) bool {
	if b.faults.dropsReceived(kind) {
		return false
	}
	if err := json.Unmarshal(m.Data, into); err != nil {
		b.logger.Debug("dispatch: ignore a room bus message that does not parse", "kind", kind, "error", err)
		return false
	}
	return true
}

func documentOf(m envoybus.RoomMessage) string {
	document, _, _ := strings.Cut(strings.TrimPrefix(m.Subject, envoybus.RoomSubjectPrefix), ".")
	return document
}

func (r *reception) asked(kind Kind, m envoybus.RoomMessage) (Query, bool) {
	var query Query
	if !r.decode(kind, m, &query) || query.Sender == r.process {
		return Query{}, false
	}
	return query, kind == KindOwner || query.Owner != r.process
}

func (r *reception) answer(ctx context.Context, kind Kind, m envoybus.RoomMessage) {
	if r.clock.Now().Sub(m.Sent) > SealWindow {
		return
	}
	query, ok := r.asked(kind, m)
	if !ok {
		return
	}
	var answer Answer
	if query.Kind != queryProbe {
		if answer, ok = r.receiver.Queried(ctx, query); !ok {
			return
		}
	}
	r.reply(m, query, wireAnswer{Answer: answer})
}

func (r *reception) refuse(kind Kind, m envoybus.RoomMessage) {
	query, ok := r.asked(kind, m)
	if !ok {
		return
	}
	if kind == KindOwner && query.Kind != queryProbe {
		r.receiver.QueryRefused(query)
	}
	r.reply(m, query, wireAnswer{Refused: true})
}

func (r *reception) reply(m envoybus.RoomMessage, query Query, answer wireAnswer) {
	answer.ID, answer.Process = query.ID, r.process
	body, err := json.Marshal(answer)
	if err == nil {
		err = r.transport.Reply(m, body)
	}
	if err != nil {
		r.logger.Warn("dispatch: answer another process's room query; its asker waits until its deadline",
			"room", query.Room, "kind", query.Kind, "asker", query.Sender, "error", err)
	}
}

func (r *reception) applyOwnerFault(ctx context.Context) error {
	owner := r.open[KindOwner]
	closed := r.faults.read().OwnerClosed
	switch {
	case closed && owner != nil:
		delete(r.open, KindOwner)
		return owner.Close()
	case !closed && owner == nil:
		return r.subscribe(ctx, KindOwner)
	}
	return nil
}

func (r *reception) countLosses() {
	for kind, sub := range r.open {
		drops := sub.Dropped()
		total := drops.Queue + drops.Channel + drops.Unverified
		r.countDrops(kind, total-sub.counted)
		sub.counted = total
	}
}

func (r *reception) end() {
	for kind, sub := range r.open {
		if err := sub.Close(); err != nil {
			r.logger.Warn("dispatch: close a room bus subscription", "kind", kind, "error", err)
		}
	}
	r.watches.Wait()
	r.countLosses()
}
