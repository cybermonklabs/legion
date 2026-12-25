// Package senderbudget is the sender budget every path that sends for an agent session draws on:
// one record for each sending session in the bucket envoy_sender_budget
// (topology.SenderBudgetBucket), a listenerwire.CatchupBudgetRecord under the key <sid>, changed
// only by a write conditional on the key's last sequence. So the catch-up service's replicas, the
// role service and, once it moves onto the record, the listener count one budget for each sender
// on every path.
//
// The budget is today's limit (cmd/listener, sender_limit.go) kept in that record: a token bucket
// of Limit.Burst messages that gains one back every minute / Limit.PerMinute, the rate and burst
// that ENVOY_SENDER_MESSAGES_PER_MINUTE and ENVOY_SENDER_MESSAGE_BURST name today, with a burst of
// at most MaxBurst. Its scope is today's and is decided here, so every caller keeps it: a message
// with no sender, or whose source is not agent, is not counted, and a zero rate counts nothing and
// needs no reservation.
//
// A reservation lends one message of the balance to an open entry of the record, and a message on
// loan still counts toward the burst: refill raises the balance only while the balance and the
// open entries are below it, so a sender never holds more open reservations than its burst. A
// settle by one of today's three refunds gives the message back and removes the entry; any other
// settle uses the message up and keeps the entry, charged. Each entry holds the digest of its
// reservation key (listenerwire.CatchupBudgetKeyDigest), so a long publication id cannot make the
// record larger, the instance its writer drew, which a settle names, and the time it was made on
// the balance's clock. An entry lives one refill time, the time an empty budget takes to refill to
// the burst rounded up to whole seconds (refillTime): within it a duplicate reservation reuses the
// entry and its instance, once a write of the record conditional on the sequence it read is stored
// with the entry still in it, and at its end an entry still open is settled as charged, since its
// publish may have stored the message, and every entry is dropped. So a record holds only the
// charges taken within the last refill time. The write that reuses an open entry marks it reused,
// unless the reservation that finds it is the one whose own write made it, and a settle of a
// reused entry by any outcome, a refund among them, keeps it charged and gives nothing back: the
// earlier send may have stored the message, and a sender that restarted cannot know that it did.
//
// Every write of a record carries a per-message TTL (Nats-TTL) of two refill times: its open
// entries age out within one refill time and its balance refills within the next, so a record
// expires only once it would read as a full budget, and an expired record, which reads as a key
// never written, answers as the record would have. A restart never refills a sender: the balance
// and the time it is refilled to live in the record.
package senderbudget

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	// AgentSource is the one envelope source a reservation counts, as today's limit counts only
	// a message whose source is agent.
	AgentSource = "agent"
	// MaxBurst is the largest effective burst, listenerwire.CatchupSenderBurstMax: the most open
	// entries and the largest balance a record holds, from which its encoded bound is stated.
	MaxBurst = listenerwire.CatchupSenderBurstMax
)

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
// them at once, which is 0 with no rate and from 1 to MaxBurst with one.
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
	// every is how long the budget takes to gain one message back: a minute / Limit.PerMinute,
	// as today's limit refills, and 0 with no rate.
	every time.Duration
	// refill is the refill time (refillTime), how long an entry lives, and ttl the per-message TTL
	// every write of a record carries, two refill times; both 0 with no rate.
	refill time.Duration
	ttl    time.Duration
	now    func() time.Time
	// beforeWrite, nil but in a test of this package (export_test.go), is called before each
	// conditional write of a record, after the read the write is conditional on, with the
	// record's sender and the last sequence the write names: a test holds a write there to change
	// the key under it.
	beforeWrite func(ctx context.Context, sender string, last uint64)
	// afterRead, nil but in a test of this package (export_test.go), is called after each read of
	// a record that a reservation decides on, before it decides, with the record's sender and the
	// last sequence the read found: a test changes the key there, so the decision rests on a read
	// the key has moved past.
	afterRead func(ctx context.Context, sender string, last uint64)
	writeHook func(ctx context.Context, empty bool, subject string, expected uint64) error
}

// SetWriteHook makes hook answer each write of a budget record before it is sent, in the place of
// the stream's answer where hook answers an error: hook is told whether the key held no value, so
// the write goes through the guard, the record's subject and the last sequence the write expects.
// Production sets none; a test of catch-up refuses a budget write through it.
func (b *Budget) SetWriteHook(hook func(ctx context.Context, empty bool, subject string, expected uint64) error) {
	b.writeHook = hook
}

// CheckBurst refuses a sender rate of perMinute messages a minute whose effective burst, burst
// (the rate where ENVOY_SENDER_MESSAGE_BURST is unset), is above MaxBurst, naming both settings
// and saying to set a burst of MaxBurst or less; it answers nil for any other burst. New refuses
// such a limit with it, and every program that reads the two settings refuses them at start with
// it, so no value is clamped in silence.
func CheckBurst(perMinute, burst int) error {
	if burst <= MaxBurst {
		return nil
	}
	return fmt.Errorf("a sender rate of %d messages a minute (%s) with an effective burst of %d messages at once (%s, which is the rate where it is unset) is above the largest burst, %d: set a burst of %d or less",
		perMinute, bus.SenderMessagesPerMinuteEnvVar, burst, bus.SenderMessageBurstEnvVar, MaxBurst, MaxBurst)
}

// New is the budget of limit on client, which reads the service's clock now, time.Now where nil. It
// refuses a limit outside today's bounds: a rate from 0 to bus.MaxSenderMessagesPerMinute, a burst
// of at least 1 beside a rate, and none beside no rate; and a burst above MaxBurst (CheckBurst).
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
		b.every, b.refill = time.Minute/time.Duration(limit.PerMinute), refillTime(limit)
		b.ttl = 2 * b.refill
	}
	return b, nil
}

// refillTime is the time an empty budget of limit takes to refill to its burst,
// Burst × (1 minute / PerMinute), rounded up to whole seconds, for a rate above 0 and a burst of 1
// to MaxBurst: at least 1 second, since a burst of at least 1 refills in more than no time.
func refillTime(limit Limit) time.Duration {
	return time.Duration((60*limit.Burst+limit.PerMinute-1)/limit.PerMinute) * time.Second
}

// Reservation is what Reserve answers: whether the reservation charges its sender and, for one
// that does, its Instance, which its settle names; and for a reservation the sender's empty budget
// refuses (Limited), which records nothing, how long until the budget holds one message again.
type Reservation struct {
	Counted    bool
	Instance   string
	Limited    bool
	RetryAfter time.Duration
}

// Reserve reserves one message of sender's budget for the logical publication publicationID,
// whose envelope source is source. A zero rate, a message with no sender and one whose source is
// not AgentSource are not counted, read nothing and write nothing. A publication the sender's
// record holds an entry for, made within one refill time, is counted again with that entry's
// instance and no new charge; the horizon runs from the entry's making, and no later write
// extends it. It is counted again only once the record as read, brought to now with that entry
// marked reused while it is open and otherwise unchanged, is written conditional on the sequence
// read and stored, since the entry read can be one a refund has removed since: a write refused or
// unconfirmed reads the record again and decides on it, so an entry a refund removed is charged
// anew under a new instance. Otherwise the record's balance, brought to now (advance), lends one
// message to a new open entry under a new instance of 128 random bits, or, empty, refuses it
// Limited with no write, with the wait until the budget holds one message again (retryAfter).
//
// The record is read at the leader of the bucket's stream and written conditional on the key's
// last sequence (write), so reservations on two replicas at once cannot both spend one message: a
// write that loses to another reads the record again and decides on it. So does a write
// conditional on a record that expired after it was read, which the stream refuses as it refuses
// one that lost: the read after it finds no record and writes conditional on 0. A write whose
// acknowledgement did not come is resolved by reading the record: an entry the read finds for the
// publication, the one that write stored among them, is reused as any found entry is, only once a
// write on that read is stored, but an entry under an instance this reservation drew is its own
// and is not marked reused, so its refund still gives the message back. ctx bounds every read and
// write.
func (b *Budget) Reserve(ctx context.Context, sender, publicationID, source string) (Reservation, error) {
	if b.limit.PerMinute == 0 || sender == "" || source != AgentSource {
		return Reservation{}, nil
	}
	key, err := listenerwire.CatchupBudgetKeyDigest(sender, publicationID)
	if err != nil {
		return Reservation{}, fmt.Errorf("senderbudget: %w", err)
	}
	var drawn []string
	for {
		now := b.now().Truncate(time.Microsecond)
		r, last, empty, err := b.read(ctx, sender, now)
		if err != nil {
			return Reservation{}, err
		}
		if b.afterRead != nil {
			b.afterRead(ctx, sender, last)
		}
		b.advance(&r, now)
		var reserved string
		if i := slices.IndexFunc(r.entries, func(e entry) bool { return e.key == key }); i >= 0 {
			found := &r.entries[i]
			reserved = found.instance
			if found.open && !slices.Contains(drawn, found.instance) {
				found.reused = true
			}
		} else if r.balance < 1 {
			return Reservation{Limited: true, RetryAfter: b.retryAfter(r, now)}, nil
		} else {
			reserved = id.New()
			drawn = append(drawn, reserved)
			r.balance--
			r.entries = append(r.entries, entry{key: key, instance: reserved, made: now, open: true})
		}
		written, err := b.write(ctx, sender, r, last, empty)
		if err != nil {
			return Reservation{}, err
		}
		if written == writeStored {
			return Reservation{Counted: true, Instance: reserved}, nil
		}
	}
}

// Settle settles sender's reservation of publicationID under instance, the one its counted
// reservation answered, by outcome, what the publish's acknowledgement said, and reports whether
// it gave the message back. Today's three refunds give it back to the balance and remove the
// entry: refused (a refusal before or at the server), not_captured (a subject the stream does not
// capture) and duplicate (a duplicate answer that does not answer the sender's own resend). stored
// and uncertain use it up and keep the entry, charged, so a publish that may have stored the
// message stays charged. An entry a duplicate reused (Reserve) stays charged by every outcome: its
// refund gives nothing back. A settle whose instance the record does not hold open refunds nothing
// and writes nothing, whichever writer made either: the reservation is already settled, it aged
// out, the record expired, or a later reservation of the publication was made. So does a zero rate
// or no sender. A settle after its own write whose acknowledgement did not come reports the refund
// that write gave. Its reads and writes are Reserve's.
func (b *Budget) Settle(ctx context.Context, sender, publicationID, instance string, outcome listenerwire.CatchupSettleOutcome) (bool, error) {
	refund, err := refunds(outcome)
	if err != nil {
		return false, err
	}
	if b.limit.PerMinute == 0 || sender == "" {
		return false, nil
	}
	key, err := listenerwire.CatchupBudgetKeyDigest(sender, publicationID)
	if err != nil {
		return false, fmt.Errorf("senderbudget: %w", err)
	}
	if !isRandomID(instance) {
		return false, fmt.Errorf("senderbudget: %q is not a reservation instance of 32 lowercase hexadecimal characters", instance)
	}
	unconfirmedRefund := false
	for {
		now := b.now().Truncate(time.Microsecond)
		r, last, empty, err := b.read(ctx, sender, now)
		if err != nil {
			return false, err
		}
		b.advance(&r, now)
		i := slices.IndexFunc(r.entries, func(e entry) bool { return e.key == key && e.instance == instance && e.open })
		if i < 0 {
			// A write of this settle that may have landed settled the entry; any other settle, an
			// age-out or a later reservation took it before this one read the record.
			return unconfirmedRefund, nil
		}
		gives := refund && !r.entries[i].reused
		if gives {
			r.entries = slices.Delete(r.entries, i, i+1)
			r.balance = min(r.balance+1, r.room(b.limit.Burst))
		} else {
			r.entries[i].charge()
		}
		written, err := b.write(ctx, sender, r, last, empty)
		if err != nil {
			return false, err
		}
		switch written {
		case writeStored:
			return gives, nil
		case writeUnconfirmed:
			unconfirmedRefund = gives
		}
	}
}

// refunds reports whether outcome gives a reservation's charge back: refused, not_captured and
// duplicate do, stored and uncertain keep it, and any other text is no outcome.
func refunds(outcome listenerwire.CatchupSettleOutcome) (bool, error) {
	switch outcome {
	case listenerwire.CatchupSettleRefused, listenerwire.CatchupSettleNotCaptured, listenerwire.CatchupSettleDuplicate:
		return true, nil
	case listenerwire.CatchupSettleStored, listenerwire.CatchupSettleUncertain:
		return false, nil
	}
	return false, fmt.Errorf("senderbudget: %q is not a settle outcome", outcome)
}

// isRandomID reports whether value is 128 random bits as 32 lowercase hexadecimal characters.
func isRandomID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for i := range len(value) {
		if c := value[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// entry is one entry of a record (listenerwire.CatchupBudgetEntry) as the budget reads it: its
// reservation key's digest, its instance, when it was made, and whether it is open.
type entry struct {
	key, instance string
	made          time.Time
	open, reused  bool
}

func (e *entry) charge() {
	e.open, e.reused = false, false
}

// record is a sender's record as the budget reads it: its balance, the time the balance is
// refilled to, and its entries.
type record struct {
	balance    uint64
	refilledAt time.Time
	entries    []entry
}

// room is the most the balance of r may hold under burst: the burst less the messages its open
// entries hold on loan, and 0 for open entries a larger burst wrote that hold all of it.
func (r *record) room(burst int) uint64 {
	open := 0
	for _, e := range r.entries {
		if e.open {
			open++
		}
	}
	return uint64(max(burst-open, 0))
}

// advance brings r to now, as each read of a record does before it decides: each open entry made
// one refill time or more before now is settled as charged at the moment it turned one refill time
// old, the balance refilled up to that moment with the entries then open, so a message on loan
// counted toward the burst exactly until then; then every entry made one refill time or more
// before now is dropped, and the balance is refilled to now.
func (b *Budget) advance(r *record, now time.Time) {
	aged := func(e entry) bool { return !e.made.Add(b.refill).After(now) }
	var ageing []int
	for i, e := range r.entries {
		if e.open && aged(e) {
			ageing = append(ageing, i)
		}
	}
	slices.SortFunc(ageing, func(x, y int) int { return r.entries[x].made.Compare(r.entries[y].made) })
	for _, i := range ageing {
		b.refillTo(r, r.entries[i].made.Add(b.refill))
		r.entries[i].charge()
	}
	r.entries = slices.DeleteFunc(r.entries, aged)
	b.refillTo(r, now)
}

// refillTo brings r's balance up to at: one message for each whole interval of the rate since its
// refill time, up to its room (record.room), with the refill time moved on by the intervals it
// counted, so the part of an interval not yet whole stays owed; a balance that reaches its room is
// refilled to at, so no message is owed for the time it spent there. A refill time at or after at,
// read on a clock behind the one that wrote it, counts as no time passed, as today's bucket counts
// it. A balance above its room, written under a larger burst, comes down to it.
func (b *Budget) refillTo(r *record, at time.Time) {
	room := r.room(b.limit.Burst)
	if !at.After(r.refilledAt) {
		r.balance = min(r.balance, room)
		return
	}
	gained := uint64(at.Sub(r.refilledAt) / b.every)
	if r.balance >= room || gained >= room-r.balance {
		r.balance, r.refilledAt = room, at
		return
	}
	r.balance += gained
	r.refilledAt = r.refilledAt.Add(time.Duration(gained) * b.every)
}

// retryAfter is how long until r, brought to now with an empty balance, holds one message again if
// no other write changes it: one interval of the rate after its refill time or, while its open
// entries hold the whole burst, one interval after enough of them age out to leave room for one.
func (b *Budget) retryAfter(r record, now time.Time) time.Duration {
	from := r.refilledAt
	var open []time.Time
	for _, e := range r.entries {
		if e.open {
			open = append(open, e.made)
		}
	}
	if over := len(open) - b.limit.Burst; over >= 0 {
		slices.SortFunc(open, time.Time.Compare)
		if aged := open[over].Add(b.refill); aged.After(from) {
			from = aged
		}
	}
	return from.Add(b.every).Sub(now)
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
	r := record{balance: stored.Balance, refilledAt: time.UnixMicro(int64(stored.RefilledMicros)).UTC(), entries: make([]entry, 0, len(stored.Entries)+1)}
	for _, e := range stored.Entries {
		made, open, reused := e.ChargedMadeMicros, false, false
		switch {
		case e.OpenMadeMicros != nil:
			made, open = e.OpenMadeMicros, true
		case e.ReusedMadeMicros != nil:
			made, open, reused = e.ReusedMadeMicros, true, true
		}
		r.entries = append(r.entries, entry{key: e.KeyDigest, instance: e.Instance, made: time.UnixMicro(int64(*made)).UTC(), open: open, reused: reused})
	}
	return r, msg.Sequence, false, nil
}

// written is what one write of a record came to.
type written int

const (
	// writeStored is a write the stream acknowledged.
	writeStored written = iota
	// writeRefused is a write the stream refused because the key changed after the read it is
	// conditional on, by another write or by its record's expiry: it did not land.
	writeRefused
	// writeUnconfirmed is a write whose acknowledgement did not come: it may have landed.
	writeUnconfirmed
)

// write stores r under sender's key, as a listenerwire.CatchupBudgetRecord whose times are
// microseconds since 1970 (its refill time rounded up, so a sender never gains a message it has
// not earned), with no Nats-Msg-Id and with the per-message TTL every write of a record carries
// (Budget.ttl, as Nats-TTL), conditional on last, the key's last sequence the caller read
// (bus.Client.PublishIfLastSubjectSequence), within attemptWait. A key that holds no value (empty)
// is written through the guard (bus.CreateIfAbsent), which reads it at the leader first, at 0 or at
// a delete marker's revision: a value it finds is writeRefused, and a record the leader cannot
// read is an error. On any answer but writeStored the caller reads the record again and decides on
// what it holds; a late landing of an unconfirmed write is refused, since the caller's next write
// is conditional on the same sequence or a later one. A refusal of the stream other than the
// condition's (bus.ErrStreamRefused), such as a stream that does not allow per-message TTLs, a
// guard's read that failed before any write, a record the codec refuses and the end of ctx are
// errors.
func (b *Budget) write(ctx context.Context, sender string, r record, last uint64, empty bool) (written, error) {
	if b.beforeWrite != nil {
		b.beforeWrite(ctx, sender, last)
	}
	refilled := r.refilledAt.UnixMicro()
	if r.refilledAt.Nanosecond()%int(time.Microsecond) != 0 {
		refilled++
	}
	stored := listenerwire.CatchupBudgetRecord{Balance: r.balance, RefilledMicros: uint64(refilled), Entries: make([]listenerwire.CatchupBudgetEntry, len(r.entries))}
	for i, e := range r.entries {
		made := uint64(e.made.UnixMicro())
		stored.Entries[i] = listenerwire.CatchupBudgetEntry{KeyDigest: e.key, Instance: e.instance}
		switch {
		case e.reused:
			stored.Entries[i].ReusedMadeMicros = &made
		case e.open:
			stored.Entries[i].OpenMadeMicros = &made
		default:
			stored.Entries[i].ChargedMadeMicros = &made
		}
	}
	data, err := listenerwire.EncodeCatchup(stored)
	if err != nil {
		return writeRefused, fmt.Errorf("senderbudget: encode the budget record of %s: %w", sender, err)
	}
	msg := bus.SubjectWrite{Subject: keyPrefix + sender, Header: map[string][]string{native.HeaderNatsTTL: {b.ttl.String()}}, Data: data}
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
		return writeStored, nil
	case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
		return writeRefused, nil
	case ctx.Err() != nil:
		return writeUnconfirmed, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, ctx.Err())
	case !sent, errors.Is(err, bus.ErrUnreadableSubject), errors.Is(err, bus.ErrStreamRefused):
		return writeRefused, fmt.Errorf("senderbudget: write the budget of %s: %w", sender, err)
	}
	if failedAtOnce {
		pause := time.NewTimer(retryPause)
		select {
		case <-pause.C:
		case <-ctx.Done():
			pause.Stop()
		}
	}
	return writeUnconfirmed, nil
}

// headerValue is the first value header holds under name, exactly as named, and "" for none.
func headerValue(header map[string][]string, name string) string {
	if values := header[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}
