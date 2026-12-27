// Package senderbudget holds each agent session to one budget of messages, which every replica of
// every service that sends for the session charges. The budget is one stored record for each
// session, a native.CatchupBudgetRecord under the session's id in the bucket
// topology.SenderBudgetBucket, changed only by a write conditional on the key's last sequence. The
// listener's own limit (cmd/listener) counts apart from it.
//
// The budget is a token bucket: a balance of at most Limit.Burst messages that gains Limit.PerMinute
// a minute. A charge takes one message, and no outcome of the send gives it back.
//
// The refill time is how long an empty budget takes to refill to the burst (bus.SenderRefillTime).
// Each write of a record carries a per-message TTL of one refill time, after which the record would
// read as a full budget, so a key that expired reads as a full budget too and the bucket holds only
// the sessions that sent within one refill time. The TTL runs on the server's clock, so a service
// whose clock is behind the server's gains at most one burst by an expiry.
package senderbudget

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// AgentSource is the one envelope source whose messages a charge counts.
const AgentSource = "agent"

const (
	budgetStream = "KV_" + topology.SenderBudgetBucket
	keyPrefix    = "$KV." + topology.SenderBudgetBucket + "."
	attemptWait  = 3 * time.Second
)

// repeatPause is the pause before the second and each later repeat of a charge. While one write of a
// record replicates, the stream's leader refuses every other at once, so repeats without a pause would
// ask it as fast as it answers.
var repeatPause = retry.Backoff{Base: 5 * time.Millisecond, Cap: 250 * time.Millisecond, Jitter: retry.DrawBelowCeiling(rand.Float64)}

// Limit is the budget each sender holds: PerMinute messages a minute, 0 for no limit, and Burst of
// them at once, which is 0 with no rate and at least 1 with one.
type Limit struct {
	PerMinute int
	Burst     int
}

// Budget charges the stored budgets of one Limit.
type Budget struct {
	client      *bus.Client
	api         bus.JetStreamAPI
	limit       Limit
	every       time.Duration
	refill      time.Duration
	now         func() time.Time
	beforeWrite func(ctx context.Context, last uint64)
}

// CheckBurst refuses a burst that perMinute messages a minute refill in more than
// bus.MaxSenderRefillTime, naming the settings of both, so that a program can refuse them as it reads
// them. No value is clamped.
func CheckBurst(perMinute, burst int) error {
	if _, ok := bus.SenderRefillTime(perMinute, burst); ok {
		return nil
	}
	return fmt.Errorf("a sender rate of %d messages a minute (%s) refills an effective burst of %d messages at once (%s, which is the rate where it is unset) in more than %d seconds, the longest refill time: set a lower burst or a higher rate",
		perMinute, bus.SenderMessagesPerMinuteEnvVar, burst, bus.SenderMessageBurstEnvVar, bus.MaxSenderRefillTime/time.Second)
}

// New is the budget of limit on client, which reads the time from now, time.Now where nil. api is the
// JetStream API on client: before a sender's first record is written, the budget asks it whether the
// stream's leader lists a record that it does not return. New refuses a rate outside 0 to
// bus.MaxSenderMessagesPerMinute, a rate and a burst of which only one is set, and a burst that
// CheckBurst refuses.
func New(client *bus.Client, api bus.JetStreamAPI, limit Limit, now func() time.Time) (*Budget, error) {
	switch {
	case limit.PerMinute < 0 || limit.PerMinute > bus.MaxSenderMessagesPerMinute:
		return nil, fmt.Errorf("senderbudget: a rate of %d messages a minute, outside 0 to %d", limit.PerMinute, bus.MaxSenderMessagesPerMinute)
	case limit.PerMinute == 0 && limit.Burst != 0:
		return nil, fmt.Errorf("senderbudget: a burst of %d with no rate", limit.Burst)
	case limit.PerMinute > 0 && limit.Burst < 1:
		return nil, fmt.Errorf("senderbudget: a burst of %d beside a rate of %d, want at least 1", limit.Burst, limit.PerMinute)
	}
	if err := CheckBurst(limit.PerMinute, limit.Burst); err != nil {
		return nil, fmt.Errorf("senderbudget: %w", err)
	}
	if now == nil {
		now = time.Now
	}
	b := &Budget{client: client, api: api, limit: limit, now: now}
	if limit.PerMinute > 0 {
		b.every = time.Minute / time.Duration(limit.PerMinute)
		b.refill, _ = bus.SenderRefillTime(limit.PerMinute, limit.Burst)
	}
	return b, nil
}

// Charge is the answer to a charge: Counted where it took a message from the sender's budget, or
// Limited where the budget is empty, with the time until it holds a message again. That time is at most
// one refill time, after which the record has expired whatever clock wrote it. A message that is not
// counted against any budget is neither.
type Charge struct {
	Counted    bool
	Limited    bool
	RetryAfter time.Duration
}

// Charge takes one message from sender's budget for a message whose envelope source is source. With no
// rate, no sender or a source other than AgentSource it reads and writes nothing.
//
// Charges on two replicas at once never spend one message twice: the write that loses is decided
// again on a new read. So is an attempt that the stream did not answer within 3 seconds, or within one
// refill time where that is shorter. Its write may have landed, so such a charge can take a second
// message and is still counted once. The first repeat follows at once, and each later one after a
// random pause of at most 250 ms. An empty budget writes nothing.
//
// A charge that answers an error is not admitted, though its write may have landed. A record that does
// not decode, or that the stream's leader lists and does not return, is an error and stays as it is,
// since a budget read as new would refill its sender. ctx bounds the charge, its pauses included.
func (b *Budget) Charge(ctx context.Context, sender, source string) (Charge, error) {
	if b.limit.PerMinute == 0 || sender == "" || source != AgentSource {
		return Charge{}, nil
	}
	for repeat := 0; ; repeat++ {
		if repeat > 1 {
			if err := clock.Real().Sleep(ctx, repeatPause.Wait(repeat-1)); err != nil {
				return Charge{}, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, err)
			}
		}
		answer, again, err := b.attempt(ctx, sender)
		if !again {
			return answer, err
		}
	}
}

// attempt decides a charge on one read and at most one write. It answers again where another write came
// first, where its time ran out and where its write was not acknowledged.
//
// Its time is at most one refill time from before the read. A first write is conditional on a key that
// holds nothing, so one that arrives after another replica's record was spent and has expired is stored
// too, and counting it would admit one message more than the budget holds.
func (b *Budget) attempt(ctx context.Context, sender string) (answer Charge, again bool, err error) {
	timed, cancel := context.WithTimeout(ctx, min(attemptWait, b.refill))
	defer cancel()
	ranOut := func() bool { return timed.Err() != nil && ctx.Err() == nil }
	now := b.now().Truncate(time.Microsecond)
	r, err := b.read(timed, sender, now)
	switch {
	case err != nil && ranOut():
		return Charge{}, true, nil
	case err != nil:
		return Charge{}, false, fmt.Errorf("senderbudget: read the budget of %s: %w", sender, err)
	}
	b.refillTo(&r, now)
	if r.balance < 1 {
		return Charge{Limited: true, RetryAfter: min(r.refilledAt.Add(b.every).Sub(now), b.refill)}, false, nil
	}
	r.balance--
	err = b.write(timed, sender, r)
	switch {
	case ranOut(), errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
		return Charge{}, true, nil
	case err == nil:
		return Charge{Counted: true}, false, nil
	case ctx.Err() == nil && errors.Is(err, bus.ErrUnacknowledged):
		return Charge{}, true, nil
	}
	return Charge{}, false, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, err)
}

type record struct {
	balance    uint64
	refilledAt time.Time
	last       uint64
	held       bool
}

func (b *Budget) refillTo(r *record, now time.Time) {
	burst := uint64(b.limit.Burst)
	if !now.After(r.refilledAt) {
		r.balance = min(r.balance, burst)
		return
	}
	gained := uint64(now.Sub(r.refilledAt) / b.every)
	if r.balance >= burst || gained >= burst-r.balance {
		r.balance, r.refilledAt = burst, now
		return
	}
	r.balance += gained
	r.refilledAt = r.refilledAt.Add(time.Duration(gained) * b.every)
}

func (b *Budget) read(ctx context.Context, sender string, now time.Time) (record, error) {
	full := record{balance: uint64(b.limit.Burst), refilledAt: now}
	message, err := b.client.LastBySubject(ctx, budgetStream, keyPrefix+sender)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return full, nil
	case err != nil:
		return record{}, err
	case message.IsMarker():
		return full, nil
	}
	stored, err := native.DecodeCatchupBudgetRecord(message.Data)
	if err != nil {
		return record{}, fmt.Errorf("the record at %d: %w", message.Sequence, err)
	}
	return record{balance: stored.Balance, refilledAt: time.UnixMicro(int64(stored.RefilledMicros)), last: message.Sequence, held: true}, nil
}

func (b *Budget) write(ctx context.Context, sender string, r record) error {
	if b.beforeWrite != nil {
		b.beforeWrite(ctx, r.last)
	}
	refilledUp := r.refilledAt.Add(time.Microsecond - time.Nanosecond).UnixMicro()
	data, err := native.EncodeCatchupBudgetRecord(native.CatchupBudgetRecord{Balance: r.balance, RefilledMicros: uint64(refilledUp)})
	if err != nil {
		return err
	}
	message := bus.SubjectWrite{Subject: keyPrefix + sender, Header: map[string][]string{native.HeaderNatsTTL: {b.refill.String()}}, Data: data}
	send := func(ctx context.Context, last uint64) (uint64, error) {
		return b.client.PublishIfLastSubjectSequence(ctx, budgetStream, message, last)
	}
	if r.held {
		_, err = send(ctx, r.last)
	} else {
		_, err = bus.CreateIfAbsent(ctx, b.api, budgetStream, message.Subject, bus.SenderBudgetWriter, send)
	}
	return err
}
