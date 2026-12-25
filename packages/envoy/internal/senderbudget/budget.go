// Package senderbudget is the sender budget every native path that sends for an agent session draws
// on: one record for each sending session in the bucket envoy_sender_budget
// (topology.SenderBudgetBucket), a listenerwire.CatchupBudgetRecord under the key <sid>, changed
// only by a write conditional on the key's last sequence. So the catch-up service's replicas and
// the role service count one budget for each sender. The listener's limit (cmd/listener,
// sender_limit.go) is its own and counts the sends through the listener alone.
//
// The budget is a token bucket: a balance of at most Limit.Burst messages that gains one every
// minute / Limit.PerMinute, the burst and rate that ENVOY_SENDER_MESSAGE_BURST and
// ENVOY_SENDER_MESSAGES_PER_MINUTE name. Each charge takes one message from the balance, and no
// outcome of the send gives it back: a retry is charged again, and so is a charge whose write's
// acknowledgement was lost and that decides again on a new read. Its scope is the listener's and is
// decided here, so every caller keeps it: a message with no sender, or whose source is not agent,
// is not counted, and a zero rate counts nothing.
//
// The refill time is how long an empty budget takes to refill to the burst, rounded up to whole
// seconds (bus.SenderRefillTime). A limit whose refill time is above bus.MaxSenderRefillTime is
// refused, never clamped (CheckBurst). Every write of a record carries a per-message TTL (Nats-TTL)
// of one refill time, by whose end the record would read as a full budget, and an expired record
// reads as a key never written, which is a full budget too. The TTL runs on the server's clock, so a
// reader whose clock is behind it gains at most one burst by an expiry. A restart never refills a
// sender: the balance and the time it is refilled to live in the record.
package senderbudget

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// AgentSource is the one envelope source a charge counts, as the listener's limit counts only a
// message whose source is agent.
const AgentSource = "agent"

const (
	// budgetStream is the stream of envoy_sender_budget, whose leader answers the read of a
	// sender's key and judges its conditional write.
	budgetStream = "KV_" + topology.SenderBudgetBucket
	// keyPrefix begins the subject of every key of envoy_sender_budget, $KV.<bucket>.<sid>.
	keyPrefix = "$KV." + topology.SenderBudgetBucket + "."
	// attemptWait is how long one conditional write waits for the stream's acknowledgement; a
	// write not acknowledged by then is resolved by reading the key again.
	attemptWait = 3 * time.Second
	// retryPause is the pause after a write that failed at once, as one does while the
	// connection reconnects or the stream elects its leader.
	retryPause = 100 * time.Millisecond
	// kvOperationHeader marks a delete or a purge of a key in a bucket's stream, with kvDeleted
	// or kvPurged as its value (nats.go@v1.55.0 kv.go).
	kvOperationHeader = "KV-Operation"
	kvDeleted         = "DEL"
	kvPurged          = "PURGE"
)

// Limit is the budget each sender holds: PerMinute messages a minute, 0 for no limit, and Burst of
// them at once, which is 0 with no rate and at least 1 with one (CheckBurst).
type Limit struct {
	PerMinute int
	Burst     int
}

// Budget is the sender budget of one Limit, read and written through one bus client.
type Budget struct {
	client *bus.Client
	// api is the JetStream API on client that the guard of a write over a key holding no value
	// reads the key through (bus.CreateIfAbsent).
	api   bus.JetStreamAPI
	limit Limit
	// every is how long the budget takes to gain one message: a minute / Limit.PerMinute, and 0
	// with no rate.
	every time.Duration
	// refill is the refill time (bus.SenderRefillTime), which every write of a record carries as
	// its per-message TTL, and 0 with no rate.
	refill time.Duration
	now    func() time.Time
	// beforeWrite, nil but in a test of this package (export_test.go), is called before each
	// conditional write of a record, after the read the write is conditional on, with the
	// record's sender and the last sequence the write names: a test holds a write there to change
	// the key under it.
	beforeWrite func(ctx context.Context, sender string, last uint64)
	writeHook   func(ctx context.Context, empty bool, subject string, expected uint64) error
}

// SetWriteHook makes hook answer each write of a budget record before it is sent, in the place of
// the stream's answer where hook answers an error: hook is told whether the key held no value, so
// the write goes through the guard, the record's subject and the last sequence the write expects.
// Production sets none; a test of catch-up refuses a budget write through it.
func (b *Budget) SetWriteHook(hook func(ctx context.Context, empty bool, subject string, expected uint64) error) {
	b.writeHook = hook
}

// CheckBurst refuses a sender rate of perMinute messages a minute whose effective burst, burst
// (the rate where ENVOY_SENDER_MESSAGE_BURST is unset), refills in more than
// bus.MaxSenderRefillTime, naming both settings; it answers nil for any other burst, and for a rate
// of 0. New refuses such a limit with it, and every program that reads the two settings refuses
// them at start with it, so no value is clamped in silence.
func CheckBurst(perMinute, burst int) error {
	if _, ok := bus.SenderRefillTime(perMinute, burst); ok {
		return nil
	}
	return fmt.Errorf("a sender rate of %d messages a minute (%s) refills an effective burst of %d messages at once (%s, which is the rate where it is unset) in more than %d seconds, the longest refill time: set a lower burst or a higher rate",
		perMinute, bus.SenderMessagesPerMinuteEnvVar, burst, bus.SenderMessageBurstEnvVar, bus.MaxSenderRefillTime/time.Second)
}

// New is the budget of limit on client, which reads the service's clock now, time.Now where nil. It
// refuses a rate outside 0 to bus.MaxSenderMessagesPerMinute, a burst below 1 beside a rate, a
// burst beside no rate, and a burst CheckBurst refuses.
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

// Charge is what Budget.Charge answers: whether the charge took a message from its sender's budget
// (Counted); and for one the sender's empty budget refuses (Limited), which writes nothing, how
// long until the budget holds one message again.
type Charge struct {
	Counted    bool
	Limited    bool
	RetryAfter time.Duration
}

// Charge takes one message from sender's budget for a message whose envelope source is source. A
// zero rate, a message with no sender and one whose source is not AgentSource are not counted, read
// nothing and write nothing. Otherwise the record's balance, refilled to now (refillTo), gives one
// message and the record is written, or, empty, the charge is refused Limited with no write and
// the wait until the budget holds one message again (retryAfter).
//
// The record is read at the leader of the bucket's stream and written conditional on the key's
// last sequence (write), so charges on two replicas at once cannot both spend one message: a write
// that loses to another reads the record again and decides on it. So does a write conditional on a
// record that expired after it was read, which the stream refuses as it refuses one that lost: the
// read after it finds no record and writes conditional on 0. A write whose acknowledgement did not
// come is decided again on a new read too, so where that write landed, this charge takes a second
// message. ctx bounds every read and write.
func (b *Budget) Charge(ctx context.Context, sender, source string) (Charge, error) {
	if b.limit.PerMinute == 0 || sender == "" || source != AgentSource {
		return Charge{}, nil
	}
	for {
		now := b.now().Truncate(time.Microsecond)
		r, last, empty, err := b.read(ctx, sender, now)
		if err != nil {
			return Charge{}, err
		}
		b.refillTo(&r, now)
		if r.balance < 1 {
			return Charge{Limited: true, RetryAfter: b.retryAfter(r, now)}, nil
		}
		r.balance--
		stored, err := b.write(ctx, sender, r, last, empty)
		if err != nil {
			return Charge{}, err
		}
		if stored {
			return Charge{Counted: true}, nil
		}
	}
}

// record is a sender's record as the budget reads it: its balance, and the time the balance is
// refilled to.
type record struct {
	balance    uint64
	refilledAt time.Time
}

// refillTo brings r's balance up to now: one message for each whole interval of the rate since its
// refill time, up to the burst, with the refill time moved on by the intervals it counted, so the
// part of an interval not yet whole stays owed; a balance that reaches the burst is refilled to
// now, so no message is owed for the time it spent there. A refill time at or after now, read on a
// clock behind the one that wrote it, counts as no time passed and stays, so no write moves it
// back. A balance above the burst, written under a larger one, comes down to it.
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

// retryAfter is how long until r, brought to now with an empty balance, holds one message again if
// no other write changes it: until one interval of the rate after its refill time.
func (b *Budget) retryAfter(r record, now time.Time) time.Duration {
	return r.refilledAt.Add(b.every).Sub(now)
}

// read is sender's record, read at the leader of the bucket's stream (bus.Client.LastBySubject),
// the key's last sequence, which a write of the record is conditional on, and whether the key holds
// no value. A key never written, deleted or purged holds a full budget refilled at now: a sender's
// first record. So does a key whose record expired at its TTL (write), which holds no message,
// since the stream places no marker there (topology.SenderBudgetFixedSettings), and whose last
// sequence is then 0. A record that does not decode is an error, never a fresh budget, since a
// budget read as fresh refills its sender.
func (b *Budget) read(ctx context.Context, sender string, now time.Time) (record, uint64, bool, error) {
	fresh := record{balance: uint64(b.limit.Burst), refilledAt: now}
	msg, err := b.client.LastBySubject(ctx, budgetStream, keyPrefix+sender)
	if errors.Is(err, bus.ErrNoMessage) {
		return fresh, 0, true, nil
	}
	if err != nil {
		return record{}, 0, false, fmt.Errorf("senderbudget: read the budget of %s: %w", sender, err)
	}
	if op := headerValue(msg.Header, kvOperationHeader); op == kvDeleted || op == kvPurged {
		return fresh, msg.Sequence, true, nil
	}
	stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
	if err != nil {
		return record{}, 0, false, fmt.Errorf("senderbudget: the budget record of %s at %d: %w", sender, msg.Sequence, err)
	}
	return record{balance: stored.Balance, refilledAt: time.UnixMicro(int64(stored.RefilledMicros)).UTC()}, msg.Sequence, false, nil
}

// write stores r under sender's key, as a listenerwire.CatchupBudgetRecord whose time is
// microseconds since 1970 (its refill time rounded up, so a sender never gains a message it has
// not earned), with no Nats-Msg-Id and with the per-message TTL every write of a record carries
// (Budget.refill, as Nats-TTL), conditional on last, the key's last sequence the caller read
// (bus.Client.PublishIfLastSubjectSequence), within attemptWait. A key that holds no value (empty)
// is written through the guard (bus.CreateIfAbsent), which reads it at the leader first, at 0 or at
// a delete marker's revision: a value it finds refuses the write, and a record the leader cannot
// read is an error. It answers whether the stream acknowledged the write. Where the stream refused
// it, because the key changed after the read by another write or by its record's expiry, or its
// acknowledgement did not come, so that it may have landed, the caller reads the record again and
// decides on what it holds; a late landing of such a write is refused, since the caller's next
// write is conditional on the same sequence or a later one. A refusal of the stream other than the
// condition's (bus.ErrStreamRefused), such as a stream that does not allow per-message TTLs, a
// guard's read that failed before any write, a record the codec refuses and the end of ctx are
// errors.
func (b *Budget) write(ctx context.Context, sender string, r record, last uint64, empty bool) (bool, error) {
	if b.beforeWrite != nil {
		b.beforeWrite(ctx, sender, last)
	}
	refilled := r.refilledAt.UnixMicro()
	if r.refilledAt.Nanosecond()%int(time.Microsecond) != 0 {
		refilled++
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupBudgetRecord{Balance: r.balance, RefilledMicros: uint64(refilled)})
	if err != nil {
		return false, fmt.Errorf("senderbudget: encode the budget record of %s: %w", sender, err)
	}
	msg := bus.SubjectWrite{Subject: keyPrefix + sender, Header: map[string][]string{native.HeaderNatsTTL: {b.refill.String()}}, Data: data}
	sent, failedAtOnce := false, false
	send := func(ctx context.Context, expected uint64) (uint64, error) {
		sent = true
		attempt, cancel := context.WithTimeout(ctx, attemptWait)
		defer cancel()
		if b.writeHook != nil {
			if err := b.writeHook(attempt, empty, msg.Subject, expected); err != nil {
				failedAtOnce = true
				return 0, err
			}
		}
		seq, err := b.client.PublishIfLastSubjectSequence(attempt, budgetStream, msg, "", expected)
		failedAtOnce = attempt.Err() == nil
		return seq, err
	}
	if empty {
		_, err = bus.CreateIfAbsent(ctx, b.api, budgetStream, msg.Subject, bus.CatchupWriter, send)
	} else {
		_, err = send(ctx, last)
	}
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
		return false, nil
	case ctx.Err() != nil:
		return false, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, ctx.Err())
	case !sent, errors.Is(err, bus.ErrUnreadableSubject), errors.Is(err, bus.ErrStreamRefused):
		return false, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, err)
	}
	if failedAtOnce {
		pause := time.NewTimer(retryPause)
		select {
		case <-pause.C:
		case <-ctx.Done():
			pause.Stop()
		}
	}
	return false, nil
}

// headerValue is the first value header holds under name, exactly as named, and "" for none.
func headerValue(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}
