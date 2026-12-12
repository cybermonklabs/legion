// Package senderbudget is the sender budget every path that sends for an agent session draws on:
// one record for each sending session in the bucket envoy_sender_budget
// (topology.SenderBudgetBucket), a listenerwire.CatchupBudgetRecord under the key <sid>, changed
// only by a write conditional on the key's last sequence. So the catch-up service's replicas, the
// role service and, once it moves onto the record, the listener count one budget for each sender
// on every path.
//
// The budget is today's limit (cmd/listener, sender_limit.go) kept in that record: a token bucket
// of Limit.Burst messages that gains one back every minute / Limit.PerMinute, the rate and burst
// that ENVOY_SENDER_MESSAGES_PER_MINUTE and ENVOY_SENDER_MESSAGE_BURST name today. Its scope is
// today's and is decided here, so every caller keeps it: a message with no sender, or whose source
// is not agent, is not counted, and a zero rate counts nothing and needs no reservation. A
// reservation is keyed by its sender and the logical publication's id, so a duplicate reservation
// reuses its charge while the record that holds it lives (Reserve). Settle takes today's three
// refunds and keeps the charge of a publish that may have stored the message. The balance and the
// time it is refilled to live in the record, so a replica that starts reads them and never refills
// a sender.
//
// Every write of a record carries a per-message TTL (Nats-TTL): the time an empty budget takes to
// refill to the burst, Limit.Burst × (1 minute / Limit.PerMinute), rounded up to whole seconds
// (recordTTL). So a key leaves the bucket one refill time after its sender's last write, and the
// bucket holds a key only for each sender that wrote within one refill time. A record expires only
// once its balance, refilled to then, would be the burst, and a refund is capped at the burst, so
// an expired record, which reads as a key never written, answers as the record would have; only a
// duplicate reservation tells them apart (Reserve). A restart still never refills a sender: a
// record whose budget is not full has not expired.
package senderbudget

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	// AgentSource is the one envelope source a reservation counts, as today's limit counts only
	// a message whose source is agent.
	AgentSource = "agent"
	// MaxOpenReservations is the most reservations one record holds: the count whose record,
	// with every other field at its longest encoding (a session id of native.SessionIDMaxBytes, a
	// balance of native.JSONSequenceMax and times with nine fractional digits) and each
	// reservation's charge of one, still encodes within listenerwire.CatchupBudgetRecordMaxBytes.
	// A reservation that would hold more drops the oldest open ones and reports how many
	// (Reserve).
	MaxOpenReservations = 9349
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
	// maxRecordTTL is the longest TTL a write of a record carries, 100 years. A NATS server keeps
	// a message's expiry as nanoseconds since 1970 in an int64, which ends in 2262 (nats-server
	// v2.15.1 filestore.go:5504), so a TTL that reaches past that end overflows it and expires the
	// record at the wrong time. New refuses a rate and burst whose refill time is longer.
	maxRecordTTL = 100 * 365 * 24 * time.Hour
)

// Limit is the budget each sender holds: PerMinute messages a minute, 0 for no limit, and Burst of
// them at once, which is 0 with no rate and at least 1 with one.
type Limit struct {
	PerMinute int
	Burst     int
}

// Budget is the sender budget of one Limit, read and written on one connection's JetStream.
type Budget struct {
	js    jetstream.JetStream
	limit Limit
	// every is how long the budget takes to gain one message back: a minute / Limit.PerMinute,
	// as today's limit refills, and 0 with no rate.
	every time.Duration
	// ttl is the per-message TTL every write of a record carries (recordTTL), and 0 with no rate.
	ttl time.Duration
	now func() time.Time
	// beforeWrite, nil but in a test of this package (export_test.go), is called before each
	// conditional write of a record, after the read the write is conditional on, with the
	// record's sender and the last sequence the write names: a test holds a write there to change
	// the key under it.
	beforeWrite func(ctx context.Context, sender string, last uint64)
}

// New is the budget of limit on js, which reads the service's clock now, time.Now where nil. It
// refuses a limit outside today's bounds: a rate from 0 to bus.MaxSenderMessagesPerMinute, a burst
// of at least 1 beside a rate, and none beside no rate; and a rate and burst whose refill time,
// the TTL of every write of a record (recordTTL), is longer than maxRecordTTL.
func New(js jetstream.JetStream, limit Limit, now func() time.Time) (*Budget, error) {
	switch {
	case limit.PerMinute < 0 || limit.PerMinute > bus.MaxSenderMessagesPerMinute:
		return nil, fmt.Errorf("senderbudget: a rate of %d messages a minute, outside 0 to %d", limit.PerMinute, bus.MaxSenderMessagesPerMinute)
	case limit.PerMinute == 0 && limit.Burst != 0:
		return nil, fmt.Errorf("senderbudget: a burst of %d with no rate", limit.Burst)
	case limit.PerMinute > 0 && limit.Burst < 1:
		return nil, fmt.Errorf("senderbudget: a burst of %d beside a rate of %d, want at least 1", limit.Burst, limit.PerMinute)
	}
	if now == nil {
		now = time.Now
	}
	b := &Budget{js: js, limit: limit, now: now}
	if limit.PerMinute > 0 {
		ttl, ok := recordTTL(limit)
		if !ok {
			return nil, fmt.Errorf("senderbudget: a burst of %d at %d messages a minute refills in more than 100 years, the longest TTL a budget record carries", limit.Burst, limit.PerMinute)
		}
		b.every, b.ttl = time.Minute/time.Duration(limit.PerMinute), ttl
	}
	return b, nil
}

// recordTTL is the per-message TTL every write of a record under limit carries, for a rate above
// 0 and a burst of at least 1: the time an empty budget takes to refill to the burst,
// Burst × (1 minute / PerMinute), rounded up to whole seconds, so a record expires only once its
// budget would read full. A burst of at least 1 refills in more than no time, so the TTL is at
// least 1 second, the least the stream takes. It is false where that time is longer than
// maxRecordTTL, counted without multiplying a burst too large to multiply.
func recordTTL(limit Limit) (time.Duration, bool) {
	whole, part := limit.Burst/limit.PerMinute, limit.Burst%limit.PerMinute
	if whole > int(maxRecordTTL/time.Minute) {
		return 0, false
	}
	seconds := whole*60 + (part*60+limit.PerMinute-1)/limit.PerMinute
	ttl := time.Duration(seconds) * time.Second
	return ttl, ttl <= maxRecordTTL
}

// Reservation is what Reserve answers: whether the reservation charges its sender, and for one the
// sender's empty budget refuses (Limited), which charges nothing, how long until the budget holds
// one message again. Dropped is how many of the sender's oldest open reservations the record
// dropped to stay within MaxOpenReservations, each of whose charges stays spent: 0 but at that
// bound.
type Reservation struct {
	Counted    bool
	Limited    bool
	RetryAfter time.Duration
	Dropped    int
}

// Reserve reserves one message of sender's budget for the logical publication publicationID,
// whose envelope source is source. A zero rate, a message with no sender and one whose source is
// not AgentSource are not counted, read nothing and write nothing. A publication the sender's
// record already holds a reservation for is counted again with no new charge, so a duplicate
// reservation reuses its charge while the record lives. Otherwise the record's balance, refilled
// to now (refill), gives one message to a reservation the record then holds, or, empty, refuses it
// Limited with no write. A record that would hold more than MaxOpenReservations drops its oldest
// reservations, whose charges stay spent, and reports how many it dropped (Reservation.Dropped),
// so a reservation never settled cannot make the record past its bound and no drop goes
// unreported.
//
// A record expires one refill time after its last write (recordTTL) and then reads as a full
// budget (read), as its own balance refilled to then would. So a reservation after the expiry is
// counted from the burst, and a duplicate of a reservation the expired record held is charged
// again: it comes more than one refill time after the sender's last write.
//
// The record is read at the leader of the bucket's stream and written conditional on the key's
// last sequence (write), so reservations on two replicas at once cannot both spend one message: a
// write that loses to another reads the record again and decides on it. So does a write
// conditional on a record that expired after it was read, which the stream refuses as it refuses
// one that lost: the read after it finds no record and writes conditional on 0. A write whose
// acknowledgement did not come is resolved by reading the record: one that holds the publication
// is reserved, with the drops of that write. ctx bounds every read and write.
func (b *Budget) Reserve(ctx context.Context, sender, publicationID, source string) (Reservation, error) {
	if b.limit.PerMinute == 0 || sender == "" || source != AgentSource {
		return Reservation{}, nil
	}
	if err := checkKey(sender, publicationID); err != nil {
		return Reservation{}, err
	}
	// unconfirmedDrops is what the last write whose acknowledgement did not come dropped: a read
	// that then finds the publication reserved found that write landed.
	unconfirmedDrops := 0
	for {
		now := b.now()
		state, err := b.read(ctx, sender, now)
		if err != nil {
			return Reservation{}, err
		}
		record := state.record
		if slices.ContainsFunc(record.Reservations, reserves(publicationID)) {
			return Reservation{Counted: true, Dropped: unconfirmedDrops}, nil
		}
		b.refill(&record, now)
		if record.Balance < 1 {
			return Reservation{Limited: true, RetryAfter: record.RefilledAt.Add(b.every).Sub(now)}, nil
		}
		record.Balance--
		record.Reservations = append(slices.Clone(record.Reservations), listenerwire.CatchupBudgetReservation{PublicationID: publicationID, Charge: 1, ReservedAt: now})
		dropped := max(len(record.Reservations)-MaxOpenReservations, 0)
		record.Reservations = record.Reservations[dropped:]
		written, err := b.write(ctx, record, state.last)
		if err != nil {
			return Reservation{}, err
		}
		switch written {
		case writeStored:
			return Reservation{Counted: true, Dropped: dropped}, nil
		case writeUnconfirmed:
			unconfirmedDrops = dropped
		}
	}
}

// Settle settles sender's reservation for publicationID by outcome, what the publish's
// acknowledgement said, and reports whether it gave the charge back. The reservation leaves the
// record whatever the outcome, so the record holds only the reservations open now. Today's three
// refunds give the charge back to the balance, refilled to now and up to the burst: refused (a
// refusal before or at the server), not_captured (a subject the stream does not capture) and
// duplicate (a duplicate answer that does not answer the sender's own resend). stored and
// uncertain keep it, so a publish that may have stored the message stays charged. A zero rate, no
// sender, or a publication the record holds no reservation for settles nothing and writes
// nothing; a settle after its own write whose acknowledgement did not come reports the refund that
// write gave. Its reads and writes are Reserve's.
func (b *Budget) Settle(ctx context.Context, sender, publicationID string, outcome listenerwire.CatchupSettleOutcome) (bool, error) {
	refund, err := refunds(outcome)
	if err != nil {
		return false, err
	}
	if b.limit.PerMinute == 0 || sender == "" {
		return false, nil
	}
	if err := checkKey(sender, publicationID); err != nil {
		return false, err
	}
	unconfirmed := false
	for {
		now := b.now()
		state, err := b.read(ctx, sender, now)
		if err != nil {
			return false, err
		}
		record := state.record
		i := slices.IndexFunc(record.Reservations, reserves(publicationID))
		if i < 0 {
			// A write of this settle that may have landed took the reservation out; any other
			// settle took it before this one read the record.
			return refund && unconfirmed, nil
		}
		charge := record.Reservations[i].Charge
		record.Reservations = slices.Delete(slices.Clone(record.Reservations), i, i+1)
		if refund {
			b.refill(&record, now)
			record.Balance = min(record.Balance+charge, uint64(b.limit.Burst))
		}
		written, err := b.write(ctx, record, state.last)
		if err != nil {
			return false, err
		}
		switch written {
		case writeStored:
			return refund, nil
		case writeUnconfirmed:
			unconfirmed = true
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

// reserves is the test of a reservation for publicationID.
func reserves(publicationID string) func(listenerwire.CatchupBudgetReservation) bool {
	return func(r listenerwire.CatchupBudgetReservation) bool { return r.PublicationID == publicationID }
}

// checkKey refuses a sender that is no session id of the native path, which names a key of the
// bucket, and a publication id that is not 128 random bits as 32 lowercase hexadecimal characters,
// the form a reservation holds.
func checkKey(sender, publicationID string) error {
	if !native.ValidSessionID(sender) {
		return fmt.Errorf("senderbudget: %q is not a session id of the native path", sender)
	}
	if !isRandomID(publicationID) {
		return fmt.Errorf("senderbudget: %q is not a publication id of 32 lowercase hexadecimal characters", publicationID)
	}
	return nil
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

// refill brings record's balance up to now: one message for each whole interval of the rate since
// its refill time, up to the burst, with the refill time moved on by the intervals it counted, so
// the part of an interval not yet whole stays owed; a full balance's refill time is now. A refill
// time after now, read on a clock behind the one that wrote it, counts as no time passed, as
// today's bucket counts it. A balance above the burst, written under a larger one, comes down to
// it.
func (b *Budget) refill(record *listenerwire.CatchupBudgetRecord, now time.Time) {
	burst := uint64(b.limit.Burst)
	if !now.After(record.RefilledAt) {
		record.Balance = min(record.Balance, burst)
		return
	}
	gained := uint64(now.Sub(record.RefilledAt) / b.every)
	if record.Balance >= burst || gained >= burst-record.Balance {
		record.Balance, record.RefilledAt = burst, now
		return
	}
	record.Balance += gained
	record.RefilledAt = record.RefilledAt.Add(time.Duration(gained) * b.every)
}

// state is a sender's record as the leader of the bucket's stream holds it, and the key's last
// sequence, which a write of the record is conditional on: 0 for a key that holds no message,
// never written or whose record expired.
type state struct {
	record listenerwire.CatchupBudgetRecord
	last   uint64
}

// read is sender's record, read at the leader of the bucket's stream (bus.Client.LastBySubject). A key
// never written, deleted or purged holds a full budget refilled at now: a sender's first record.
// So does a key whose record expired at its TTL (write), which holds no message, since the stream
// places no marker there (topology.SenderBudgetFixedSettings). A record that does not decode, or
// names another session, is an error, never a fresh budget, since a budget read as fresh refills
// its sender.
func (b *Budget) read(ctx context.Context, sender string, now time.Time) (state, error) {
	fresh := listenerwire.CatchupBudgetRecord{SessionID: sender, Balance: uint64(b.limit.Burst), RefilledAt: now}
	msg, err := lastBySubject(ctx, b.js, budgetStream, keyPrefix+sender)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return state{record: fresh}, nil
	}
	if err != nil {
		return state{}, fmt.Errorf("senderbudget: read the budget of %s: %w", sender, err)
	}
	if op := msg.Header.Get(kvOperationHeader); op == kvDeleted || op == kvPurged {
		return state{record: fresh, last: msg.Sequence}, nil
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
	if err != nil {
		return state{}, fmt.Errorf("senderbudget: the budget record of %s at %d: %w", sender, msg.Sequence, err)
	}
	if record.SessionID != sender {
		return state{}, fmt.Errorf("senderbudget: the budget record under the key %s at %d names the session %s", sender, msg.Sequence, record.SessionID)
	}
	return state{record: record, last: msg.Sequence}, nil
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

// write stores record under its sender's key with no Nats-Msg-Id and with the per-message TTL
// every write of a record carries (Budget.ttl, as Nats-TTL), conditional on last, the key's last
// sequence the caller read (bus.Client.PublishIfLastSubjectSequence), within attemptWait. On any answer
// but writeStored the caller reads the record again and decides on what it holds; a late landing
// of an unconfirmed write is refused, since the caller's next write is conditional on the same
// sequence or a later one. A refusal of the stream other than the condition's, such as a stream
// that does not allow per-message TTLs, a record the codec refuses and the end of ctx are errors.
func (b *Budget) write(ctx context.Context, record listenerwire.CatchupBudgetRecord, last uint64) (written, error) {
	if b.beforeWrite != nil {
		b.beforeWrite(ctx, record.SessionID, last)
	}
	data, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		return writeRefused, fmt.Errorf("senderbudget: encode the budget record of %s: %w", record.SessionID, err)
	}
	msg := &nats.Msg{Subject: keyPrefix + record.SessionID, Header: nats.Header{}, Data: data}
	msg.Header.Set(jetstream.MsgTTLHeader, b.ttl.String())
	attempt, cancel := context.WithTimeout(ctx, attemptWait)
	_, err = publishIfLastSubjectSequence(attempt, b.js, budgetStream, msg, "", last)
	failedAtOnce := attempt.Err() == nil
	cancel()
	var refusal *jetstream.APIError
	switch {
	case err == nil:
		return writeStored, nil
	case errors.Is(err, bus.ErrWrongLastSequence):
		return writeRefused, nil
	case ctx.Err() != nil:
		return writeUnconfirmed, fmt.Errorf("senderbudget: write the budget of %s: %w", record.SessionID, ctx.Err())
	case errors.As(err, &refusal):
		return writeRefused, fmt.Errorf("senderbudget: write the budget of %s: %w", record.SessionID, err)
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

// lastBySubject and publishIfLastSubjectSequence are the bus's leader read and conditional write of
// one subject (bus.Client.LastBySubject and PublishIfLastSubjectSequence), made on the connection
// of js, the JetStream handle the budget holds, and answered in the forms the budget reads. A
// bus.Client that holds only that connection makes them on it, as each method of the two does.
// Their wire requests, their answers and their errors are the bus's: a key that holds no message is
// bus.ErrNoMessage beside the stream's own *jetstream.APIError, which jetstream.ErrMsgNotFound
// matches, and a refusal of the stream other than the condition's is bus.ErrStreamRefused beside
// the stream's *jetstream.APIError (write).
func lastBySubject(ctx context.Context, js jetstream.JetStream, stream, subject string) (*jetstream.RawStreamMsg, error) {
	msg, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(ctx, stream, subject)
	if err != nil {
		return nil, err
	}
	return &jetstream.RawStreamMsg{Subject: msg.Subject, Sequence: msg.Sequence, Header: msg.Header, Data: msg.Data, Time: msg.Time}, nil
}

func publishIfLastSubjectSequence(ctx context.Context, js jetstream.JetStream, stream string, msg *nats.Msg, filter string, last uint64) (uint64, error) {
	write := bus.SubjectWrite{Subject: msg.Subject, Header: msg.Header, Data: msg.Data}
	return (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(ctx, stream, write, filter, last)
}
