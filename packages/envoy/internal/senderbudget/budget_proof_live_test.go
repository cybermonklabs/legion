//go:build natslive

package senderbudget_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The bounds of a trace's sender, a burst of 2 at 120 messages a minute (2 a second), whose refill
// time is 1 s: at most 2B + ⌈r·T⌉ = 6 entries, at most 6 × (137 + 1) + 50 = 878 encoded bytes, at
// most the burst's 2 open entries, and the balance and the open entries together at most the burst.
const (
	traceRate       = 120
	traceBurst      = 2
	traceMaxEntries = 6
	traceMaxBytes   = 878
	traceTTL        = 2 * time.Second
	traceHorizon    = 10 * time.Minute
)

// budgetTrace reads senderA's record after each operation of a trace, at the leader of the
// bucket's stream, and holds it to the trace's bounds. Every write of a record is conditional on
// the key's last sequence, so a record written conditional on the sequence read before it is the
// next write: no write of the trace goes unread.
type budgetTrace struct {
	r *budgetRig
	// start is the clock's moment at the trace's start, and began the wall clock's.
	start, began time.Time
	last         uint64
	writes       int
	// The most entries, open entries and encoded bytes any write of the trace held.
	peakEntries, peakOpen, peakBytes int
}

func (r *budgetRig) trace() *budgetTrace {
	return &budgetTrace{r: r, start: r.clock.now(), began: time.Now()}
}

// read reads the record after an operation that wrote it once, or, where wrote is false, wrote
// nothing, and returns it. A record outside a bound fails the test at the end of the round
// (failed), so one round reports every bound it broke.
func (tr *budgetTrace) read(what string, wrote bool) listenerwire.CatchupBudgetRecord {
	t := tr.r.t
	t.Helper()
	at := tr.r.clock.now().Sub(tr.start)
	msg, record, ttl := tr.r.written(senderA)
	condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader)
	switch {
	case wrote && (msg.Sequence == tr.last || condition != strconv.FormatUint(tr.last, 10)):
		t.Fatalf("at %v %s left the record at %d written conditional on %q, want the next write after %d: a write went unread or the record expired", at, what, msg.Sequence, condition, tr.last)
	case !wrote && msg.Sequence != tr.last:
		t.Fatalf("at %v %s wrote the record at %d, want it left at %d", at, what, msg.Sequence, tr.last)
	}
	if wrote {
		tr.last = msg.Sequence
		tr.writes++
	}
	open := 0
	for _, e := range record.Entries {
		if e.OpenMadeMicros != nil || e.ReusedMadeMicros != nil {
			open++
		}
	}
	tr.peakEntries, tr.peakOpen, tr.peakBytes = max(tr.peakEntries, len(record.Entries)), max(tr.peakOpen, open), max(tr.peakBytes, len(msg.Data))
	if len(record.Entries) > traceMaxEntries || open > traceBurst || record.Balance+uint64(open) > traceBurst || len(msg.Data) > traceMaxBytes || ttl != traceTTL {
		t.Errorf("at %v after %s the record holds %d entries, %d open, the balance %d, in %d bytes with the TTL %v; want at most %d entries, %d open, the balance and the open ones at most %d, at most %d bytes and the TTL %v",
			at, what, len(record.Entries), open, record.Balance, len(msg.Data), ttl, traceMaxEntries, traceBurst, traceBurst, traceMaxBytes, traceTTL)
	}
	return record
}

// failed ends the test at the end of a round in which a record broke a bound.
func (tr *budgetTrace) failed() {
	tr.r.t.Helper()
	if tr.r.t.Failed() {
		tr.r.t.FailNow()
	}
}

// done reports the trace's span on the clock, from its start to its last operation, beside the
// wall time it took.
func (tr *budgetTrace) done(reservations int, last time.Time) {
	tr.r.t.Logf("the trace's operations span %v of the clock's %v horizon in %v of wall time: %d reservations counted, %d writes read; at most %d entries, %d open and %d bytes",
		last.Sub(tr.start), traceHorizon, time.Since(tr.began).Round(time.Millisecond), reservations, tr.writes, tr.peakEntries, tr.peakOpen, tr.peakBytes)
}

// A sender at its rate for ten minutes keeps its record within its bounds: with a burst of 2 at 2
// messages a second, a sender reserves a new publication every half second on the clock, through
// either of two catch-up replicas, and settles each as stored at its acknowledgement. Each of the
// 1,200 reservations, at 0 to 599.5 s, is counted, since the sender sends at the rate, and the
// record read after each of the 2,400 writes stays within the trace's bounds (budgetTrace). The
// clock moves only between reservations, so the ten minutes are the clock's, not the wall's.
func TestATenMinuteSenderAtItsRateKeepsItsRecordWithinItsBounds(t *testing.T) {
	r := newBudgetRig(t, traceRate, traceBurst)
	r.start(0)
	r.start(1)
	senders := []*sender{r.sender(0, senderA), r.sender(1, senderA)}
	tr := r.trace()
	reservations := 0
	var last time.Time
	for i := 0; time.Duration(i)*500*time.Millisecond < traceHorizon; i++ {
		last = r.clock.now()
		s := senders[i%2]
		publication := id.New()
		instance := s.counted(publication)
		reservations++
		tr.read("a reservation", true)
		if s.settle(publication, instance, listenerwire.CatchupSettleStored) {
			t.Errorf("at %v the settle as stored answered a refund", last.Sub(tr.start))
		}
		tr.read("a settle as stored", true)
		tr.failed()
		r.clock.advance(500 * time.Millisecond)
	}
	if reservations != 1200 {
		t.Errorf("the trace counted %d reservations, want 1,200", reservations)
	}
	tr.done(reservations, last)
}

// A sender that keeps each reservation open for 0.9 of a refill time, has it refunded and reserves
// again at each refund keeps its record within its bounds for ten minutes: with a burst of 2 at 2
// messages a second, refill time 1 s, it holds two reservations open, made together, and every
// 0.9 s on the clock settles each by one of today's three refunds in turn, and after each refund
// reserves until it is refused: one reservation is counted, and the next is refused unavailable,
// sender_rate_limited, since the reservation still open counts toward the burst. Over 666 rounds,
// at 0.9 to 599.4 s, the record read after each write stays within the trace's bounds
// (budgetTrace), a refunded reservation leaves no entry, and a refused one writes nothing.
func TestATenMinuteSenderThatRefundsAndReservesAgainKeepsItsRecordWithinItsBounds(t *testing.T) {
	r := newBudgetRig(t, traceRate, traceBurst)
	r.start(0)
	r.start(1)
	senders := []*sender{r.sender(0, senderA), r.sender(1, senderA)}
	tr := r.trace()
	type loan struct {
		publication, instance string
		made                  time.Time
	}
	var loans []loan
	reservations, requests := 0, 0
	// reserveUntilRefused reserves new publications, each through the next replica's sender,
	// until one is refused.
	reserveUntilRefused := func() {
		t.Helper()
		for {
			publication := id.New()
			requests++
			answer := senders[requests%2].reserve(publication, senderbudget.AgentSource)
			counted := answer.Result != nil && answer.Result.Counted
			record := tr.read("a reservation", counted)
			if counted {
				reservations++
				loans = append(loans, loan{publication: publication, instance: answer.Result.Instance, made: r.clock.now()})
				continue
			}
			if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.Reason != listenerwire.CatchupReasonSenderRateLimited {
				t.Fatalf("a reservation was answered %s, want it counted or refused unavailable, sender_rate_limited", encode(t, answer))
			}
			if key := keyOf(t, senderA, publication); slices.ContainsFunc(record.Entries, func(e listenerwire.CatchupBudgetEntry) bool { return e.KeyDigest == key }) {
				t.Errorf("at %v a refused reservation left an entry", r.clock.now().Sub(tr.start))
			}
			return
		}
	}
	outcomes := []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleRefused, listenerwire.CatchupSettleNotCaptured, listenerwire.CatchupSettleDuplicate}
	reserveUntilRefused()
	last, rounds, refunds := r.clock.now(), 0, 0
	for {
		if len(loans) == 0 {
			t.Fatalf("at %v the sender holds no open reservation to refund", r.clock.now().Sub(tr.start))
		}
		due := loans[0].made.Add(900 * time.Millisecond)
		if due.Sub(tr.start) >= traceHorizon {
			break
		}
		r.clock.advance(due.Sub(r.clock.now()))
		last = due
		rounds++
		for len(loans) > 0 && !loans[0].made.Add(900*time.Millisecond).After(due) {
			refund := loans[0]
			loans = loans[1:]
			outcome := outcomes[refunds%len(outcomes)]
			refunds++
			if !senders[refunds%2].settle(refund.publication, refund.instance, outcome) {
				t.Errorf("at %v the settle as %s answered no refund", due.Sub(tr.start), outcome)
			}
			record := tr.read("a refund", true)
			if key := keyOf(t, senderA, refund.publication); slices.ContainsFunc(record.Entries, func(e listenerwire.CatchupBudgetEntry) bool { return e.KeyDigest == key }) {
				t.Errorf("at %v the reservation refunded as %s left its entry", due.Sub(tr.start), outcome)
			}
			reserveUntilRefused()
		}
		tr.failed()
	}
	if rounds != 666 || refunds != 1332 || reservations != 1334 {
		t.Errorf("the trace ran %d rounds, %d refunds and %d counted reservations, want 666, 1,332 and 1,334", rounds, refunds, reservations)
	}
	tr.done(reservations, last)
}

// writeRecord writes record under sid's key as the test writer, a writer of the shared format of
// its own with the store account's writer credential: the record encoded by listenerwire's
// encoder, written by the bus's conditional stream write on the key's subject, conditional on
// last, with the per-message TTL ttl, as the listener and the role service write it. It returns
// the sequence the stream stored it at.
func (r *budgetRig) writeRecord(sid string, record listenerwire.CatchupBudgetRecord, last uint64, ttl time.Duration) uint64 {
	r.t.Helper()
	writer := &bus.Client{Conn: r.cluster.Connect(r.t, 2, r.cluster.Writer)}
	sequence, err := writer.PublishIfLastSubjectSequence(testnats.Context(r.t), budgetStream, bus.SubjectWrite{
		Subject: keySubject(sid),
		Header:  map[string][]string{jetstream.MsgTTLHeader: {ttl.String()}},
		Data:    encode(r.t, record),
	}, "", last)
	if err != nil {
		r.t.Fatalf("write the record of %s as the test writer: %v", sid, err)
	}
	return sequence
}

// The largest record the bound admits stores through the budget's own writes: at a burst of 2,000
// at 60,000 messages a minute, refill time 2 s and TTL 4 s, the test writer stores a record of the
// most entries a record holds, 7,000, each of the widest encoding, a 64-character digest, a
// 32-character instance and a 16-digit time, one of them open and the rest charged, beside a
// balance of 1,999, with which the open entry fills the burst. A catch-up replica's duplicate
// reservation of the open entry's publication answers its instance and writes the record back with
// that entry marked reused and its made time kept, and the settle of that instance as refused
// answers no refund and writes it back with the entry charged. Each stored record is exactly that,
// every entry kept, in at most 966,050 bytes, with the TTL of two refill times, conditional on the
// write before it and with no Nats-Msg-Id.
func TestTheLargestRecordStoresThroughTheBudgetsWrite(t *testing.T) {
	r := newBudgetRig(t, 60000, 2000)
	r.start(0)
	s := r.sender(0, senderA)
	made := uint64(r.clock.now().UnixMicro())
	publication, instance := id.New(), id.New()
	record := listenerwire.CatchupBudgetRecord{Balance: 1999, RefilledMicros: made, Entries: make([]listenerwire.CatchupBudgetEntry, 7000)}
	record.Entries[0] = listenerwire.CatchupBudgetEntry{KeyDigest: keyOf(t, senderA, publication), Instance: instance, OpenMadeMicros: &made}
	for i := 1; i < len(record.Entries); i++ {
		record.Entries[i] = listenerwire.CatchupBudgetEntry{KeyDigest: fmt.Sprintf("%064x", i), Instance: id.New(), ChargedMadeMicros: &made}
	}
	written := r.writeRecord(senderA, record, 0, 4*time.Second)
	// storedAs fails t unless the budget's write after the one at last stored want, and returns the
	// sequence it stored at.
	storedAs := func(what string, last uint64, want listenerwire.CatchupBudgetRecord) uint64 {
		t.Helper()
		msg, stored, ttl := r.written(senderA)
		if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); msg.Sequence <= last || condition != strconv.FormatUint(last, 10) {
			t.Fatalf("the budget's write of %s is at %d conditional on %q, want a write after %d conditional on it", what, msg.Sequence, condition, last)
		}
		if !bytes.Equal(msg.Data, encode(t, want)) {
			t.Errorf("the budget stored a record of %d bytes other than the largest record with %s", len(msg.Data), what)
		}
		if len(msg.Data) > 966050 || ttl != 4*time.Second || msg.Header.Get(jetstream.MsgIDHeader) != "" {
			t.Errorf("the largest record with %s stored in %d bytes with the TTL %v and the Nats-Msg-Id %q, want at most 966,050 bytes, 4s and none", what, len(msg.Data), ttl, msg.Header.Get(jetstream.MsgIDHeader))
		}
		t.Logf("the budget stored %d entries in %d bytes with %s", len(stored.Entries), len(msg.Data), what)
		return msg.Sequence
	}
	if again := s.counted(publication); again != instance {
		t.Fatalf("the duplicate reservation answered the instance %s, want the open entry's %s", again, instance)
	}
	want := record
	want.Entries = slices.Clone(record.Entries)
	want.Entries[0] = listenerwire.CatchupBudgetEntry{KeyDigest: record.Entries[0].KeyDigest, Instance: instance, ReusedMadeMicros: &made}
	written = storedAs("its open entry marked reused", written, want)
	if s.settle(publication, instance, listenerwire.CatchupSettleRefused) {
		t.Fatal("the settle of the reused entry as refused answered a refund")
	}
	want.Entries[0] = listenerwire.CatchupBudgetEntry{KeyDigest: record.Entries[0].KeyDigest, Instance: instance, ChargedMadeMicros: &made}
	storedAs("its reused entry charged", written, want)
}

// A settle that comes after its reservation's record expired and the publication was reserved
// again refunds nothing, whichever writer made the second reservation: with a burst of 1 at 30
// messages a minute, refill time 2 s and TTL 4 s, a sender reserves publication X through catch-up
// and holds the settle of its refused publish. Once the stream has dropped the record at its TTL,
// X is reserved again under a new instance, through catch-up or by the test writer (writeRecord),
// and that publish's settle is held open. The first settle then names an instance the record does
// not hold: it answers no refund and writes nothing, the record holds the second reservation alone,
// open, and the sender's next reservation is refused for the 4 s until the second ages out and the
// rate refills one message (2 s + 2 s): still refused a millisecond before, and counted then.
func TestALateSettleAfterExpiryRefundsNothingOfTheReservationAgain(t *testing.T) {
	for _, row := range []struct {
		name string
		// byCatchup is whether catch-up makes the second reservation, so its instance and the
		// condition of its write are catch-up's to assert.
		byCatchup bool
		again     func(r *budgetRig, s *sender, publication string) string
	}{
		{"catch-up reserves again", true, func(_ *budgetRig, s *sender, publication string) string { return s.counted(publication) }},
		{"the test writer reserves again", false, func(r *budgetRig, _ *sender, publication string) string {
			instance, made := id.New(), uint64(r.clock.now().UnixMicro())
			r.writeRecord(senderA, listenerwire.CatchupBudgetRecord{RefilledMicros: made, Entries: []listenerwire.CatchupBudgetEntry{
				{KeyDigest: keyOf(r.t, senderA, publication), Instance: instance, OpenMadeMicros: &made},
			}}, 0, 4*time.Second)
			return instance
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBudgetRig(t, 30, 1)
			r.start(0)
			r.start(1)
			s := r.sender(0, senderA)
			publication := id.New()
			first := s.counted(publication)
			expiring, _, _ := r.written(senderA)
			r.expired(senderA, expiring.Sequence)
			second := row.again(r, s, publication)
			if row.byCatchup && second == first {
				t.Fatalf("the reservation again after the record expired answered the first instance %s, want a new one", first)
			}
			before, _, _ := r.written(senderA)
			if condition := before.Header.Get(jetstream.ExpectedLastSubjSeqHeader); row.byCatchup && condition != "0" {
				t.Errorf("the reservation again was written conditional on %q, want 0, the key holding no record", condition)
			}
			if s.settle(publication, first, listenerwire.CatchupSettleRefused) {
				t.Errorf("the late settle of the first instance answered a refund")
			}
			if after, _, _ := r.written(senderA); after.Sequence != before.Sequence || !bytes.Equal(after.Data, before.Data) {
				t.Errorf("the late settle wrote the record at %d, want it left at %d", after.Sequence, before.Sequence)
			}
			want := []held{{key: keyOf(t, senderA, publication), instance: second, open: true}}
			if balance, entries := r.balance(senderA); balance != 0 || !slices.Equal(entries, want) {
				t.Errorf("after the late settle the record holds the balance %d and the entries %+v, want 0 and %+v", balance, entries, want)
			}
			if retry := s.limited(id.New()); retry != 4000 {
				t.Errorf("the reservation after the late settle retries after %d ms, want 4000", retry)
			}
			r.clock.advance(4*time.Second - time.Millisecond)
			s.limited(id.New())
			r.clock.advance(time.Millisecond)
			s.counted(id.New())
		})
	}
}

// keys are the subjects of the keys the bucket holds, sorted, read from its stream's leader.
func (r *budgetRig) keys() []string {
	r.t.Helper()
	stream, err := r.js.Stream(testnats.Context(r.t), budgetStream)
	if err != nil {
		r.t.Fatalf("open the budget stream: %v", err)
	}
	info, err := stream.Info(testnats.Context(r.t), jetstream.WithSubjectFilter(keySubject(">")))
	if err != nil {
		r.t.Fatalf("read the budget stream's keys: %v", err)
	}
	var keys []string
	for subject := range info.State.Subjects {
		keys = append(keys, subject)
	}
	slices.Sort(keys)
	return keys
}

// A stopped sender's record stays two refill times after its last write and no longer, on the
// server's own TTL: at 24 messages a minute and a burst of 2, refill time 5 s and TTL 10 s, sender
// A stops with its whole burst in open reservations and sender B with an empty budget, each of its
// publishes stored. A second past one refill time on the wall clock, which the server's TTL runs
// on, and one refill time on the service's clock, both records are still held: A's reservation
// reads an empty budget, its open reservations aged out as charged, is refused for the 2.5 s until
// the rate refills one message, and writes nothing. Sender C writes then. Once the server has
// dropped both stopped senders' records at their TTL, the bucket holds C's key alone, since only C
// wrote within two refill times; and one refill time later on the clock A and B each read a full
// budget, written conditional on 0: two reservations are counted and a third refused.
func TestAStoppedSendersRecordStaysTwoRefillTimes(t *testing.T) {
	r := newBudgetRig(t, 24, 2)
	r.start(0)
	r.start(1)
	open, spent, late := r.sender(0, senderA), r.sender(1, senderB), r.sender(2, senderC)
	for range 2 {
		open.counted(id.New())
		publication := id.New()
		spent.settle(publication, spent.counted(publication), listenerwire.CatchupSettleStored)
	}
	openMsg, openRecord, _ := r.written(senderA)
	spentMsg, spentRecord, _ := r.written(senderB)
	if len(openRecord.Entries) != 2 || openRecord.Entries[0].OpenMadeMicros == nil || openRecord.Entries[1].OpenMadeMicros == nil || openRecord.Balance != 0 {
		t.Fatalf("the sender stopped with its burst open holds %+v, want two open entries and no balance", openRecord)
	}
	if len(spentRecord.Entries) != 2 || spentRecord.Entries[0].ChargedMadeMicros == nil || spentRecord.Entries[1].ChargedMadeMicros == nil || spentRecord.Balance != 0 {
		t.Fatalf("the sender stopped with an empty budget holds %+v, want two charged entries and no balance", spentRecord)
	}
	if keys := r.keys(); !slices.Equal(keys, []string{keySubject(senderA), keySubject(senderB)}) {
		t.Fatalf("the bucket holds the keys %v, want the two stopped senders'", keys)
	}
	earliest, latest := openMsg.Time, spentMsg.Time
	if latest.Before(earliest) {
		earliest, latest = latest, earliest
	}
	testwait.Span(t, time.Until(latest.Add(6*time.Second)), "the server drops a record at its Nats-TTL on its own wall clock, which no test clock moves: a second past one refill time a TTL of one refill time has dropped both records, and the TTL of two refill times holds them")
	r.clock.advance(5 * time.Second)
	if retry := open.limited(id.New()); retry != 2500 {
		t.Errorf("one refill time after the sender stopped with its burst open, its reservation retries after %d ms, want 2500", retry)
	}
	for _, stopped := range []struct {
		sid string
		msg *jetstream.RawStreamMsg
	}{{senderA, openMsg}, {senderB, spentMsg}} {
		if msg, ok := r.stored(stopped.sid); !ok || msg.Sequence != stopped.msg.Sequence {
			t.Fatalf("one refill time after its last write the bucket holds the record of %s %t, want the one at %d", stopped.sid, ok, stopped.msg.Sequence)
		}
	}
	if since := time.Since(earliest); since >= 10*time.Second {
		t.Fatalf("the reads at one refill time ended %v after a stopped sender's last write, past its TTL of 10s", since)
	}
	late.counted(id.New())
	deadline := latest.Add(13 * time.Second)
	keys := testwait.Until(t, "the server to drop the stopped senders' records at their TTL, or 3s past it", func() ([]string, bool) {
		keys := r.keys()
		gone := !slices.Contains(keys, keySubject(senderA)) && !slices.Contains(keys, keySubject(senderB))
		return keys, gone || time.Now().After(deadline)
	})
	if !slices.Equal(keys, []string{keySubject(senderC)}) {
		t.Fatalf("two refill times after the stopped senders' last writes the bucket holds the keys %v, want only %s, the one sender that wrote within two refill times", keys, keySubject(senderC))
	}
	r.clock.advance(5 * time.Second)
	for _, s := range []*sender{open, spent} {
		s.counted(id.New())
		if msg, _, _ := r.written(s.sid); msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" {
			t.Errorf("the first reservation of %s after its record expired was written conditional on %q, want 0", s.sid, msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader))
		}
		s.counted(id.New())
		s.limited(id.New())
	}
}

// A budget write whose acknowledgement is lost cannot store twice: catch-up writes a reservation
// conditional on the key's last sequence, and resends it under the same sequence once the first
// attempt goes unacknowledged, so whichever of the two reaches the stream second is refused, and
// the attempt stored at 1 is the reservation the answer names. The replica's proxy holds the first
// attempt back. In one row it holds the resend too and releases both in the order sent, so the
// first lands at 1, its acknowledgement coming after catch-up stopped waiting for it, and the
// resend is refused; the read after that refusal finds the entry the first attempt stored and
// reuses it as it reuses any entry it finds, only once a write conditional on 1 commits with the
// entry still in it, so the record ends at 2, and leaves that entry, its own, open and not marked
// reused. In the other only the first is held, so the resend lands at 1 and is the record, and the
// first, released after the answer, is refused. The operator's subscriptions see each attempt and
// the stream's answer to the second, which no caller waits for, so the test reads the record once
// that refusal has come. In each row the reservation's settle as refused then gives the message
// back.
func TestALostBudgetWriteAcknowledgementStoresOneWrite(t *testing.T) {
	for _, row := range []struct {
		name        string
		resendFirst bool
		// at is the sequence the record ends at, and condition the last sequence its write names.
		at        uint64
		condition string
	}{
		{"the first attempt lands and the resend is refused", false, 2, "1"},
		{"the resend lands and the first attempt is refused after it", true, 1, "0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBudgetRig(t, 60, 2)
			p := r.start(0)
			s := r.sender(0, senderA)
			ctx := testnats.Context(t)
			operator := r.js.Conn()
			attempts, err := operator.SubscribeSync(keySubject(senderA))
			if err != nil {
				t.Fatalf("subscribe to the budget key's subject: %v", err)
			}
			answers, err := operator.SubscribeSync("_INBOX.>")
			if err != nil {
				t.Fatalf("subscribe to the store account's inboxes: %v", err)
			}
			if err := operator.FlushWithContext(ctx); err != nil {
				t.Fatalf("flush the operator's subscriptions: %v", err)
			}
			contains := ""
			if row.resendFirst {
				// The resend is made after the clock moves, so only the first attempt's record is
				// refilled to this moment.
				contains = fmt.Sprintf(`"t":%d`, r.clock.now().UnixMicro())
			}
			withheld := p.proxy.Withhold(keySubject(senderA), contains)
			t.Cleanup(withheld.Release)
			request := listenerwire.CatchupReserveRequest{RequestID: id.New(), PublicationID: id.New(), Source: senderbudget.AgentSource}
			subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbReserve), s.sid, s.ctx)
			if err != nil {
				t.Fatalf("the reserve subject: %v", err)
			}
			body := encode(t, request)
			type reply struct {
				msg *natsgo.Msg
				err error
			}
			replies := make(chan reply, 1)
			go func() {
				msg, err := s.conn.RequestWithContext(ctx, subject, body)
				replies <- reply{msg, err}
			}()
			testwait.Receive(t, "catch-up's first write of the reservation to be held back", withheld.Held())
			if row.resendFirst {
				r.clock.advance(time.Microsecond)
			} else {
				sent := 0
				testwait.Until(t, "catch-up to resend its unacknowledged write", func() (int, bool) {
					sent += p.writes(t, senderA)
					return sent, sent >= 2
				})
				withheld.Release()
			}
			got := testwait.Receive(t, "the reservation's answer", replies)
			if got.err != nil {
				t.Fatalf("send the reservation: %v", got.err)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReserveAnswer](got.msg.Data)
			if err != nil || answer.RequestID != request.RequestID || answer.Result == nil || !answer.Result.Counted {
				t.Fatalf("the reservation whose write was resent was answered %s (%v), want it counted", got.msg.Data, err)
			}
			withheld.Release()
			first, err := attempts.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read the attempt that reached the stream first: %v", err)
			}
			second, err := attempts.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read the attempt that reached the stream second: %v", err)
			}
			for _, msg := range []*natsgo.Msg{first, second} {
				if msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" || msg.Header.Get(jetstream.MsgTTLHeader) != "4s" || msg.Header.Get(jetstream.MsgIDHeader) != "" {
					t.Errorf("an attempt of the budget write carries the headers %v, want the condition 0, the TTL 4s and no Nats-Msg-Id", msg.Header)
				}
			}
			var stored, refused struct {
				Sequence uint64              `json:"seq"`
				Error    *jetstream.APIError `json:"error"`
			}
			for found := 0; found < 2; {
				msg, err := answers.NextMsgWithContext(ctx)
				if err != nil {
					t.Fatalf("read the stream's answers to the two attempts: %v", err)
				}
				var into any
				switch msg.Subject {
				case first.Reply:
					into = &stored
				case second.Reply:
					into = &refused
				default:
					continue
				}
				if err := json.Unmarshal(msg.Data, into); err != nil {
					t.Fatalf("decode the stream's answer %q: %v", msg.Data, err)
				}
				found++
			}
			if stored.Error != nil || stored.Sequence != 1 {
				t.Errorf("the stream answered the attempt that reached it first %+v at %d, want it stored at 1", stored.Error, stored.Sequence)
			}
			if refused.Error == nil || (refused.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence && refused.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
				t.Errorf("the stream answered the attempt that reached it second %+v at %d, want it refused as a write after the sequence it names", refused.Error, refused.Sequence)
			}
			atOne, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](first.Data)
			if err != nil || len(atOne.Entries) != 1 || atOne.Entries[0].Instance != answer.Result.Instance {
				t.Errorf("the attempt stored at 1 holds %s (%v), want the one entry of the answered instance %s", first.Data, err, answer.Result.Instance)
			}
			msg, record, _ := r.written(senderA)
			want := []listenerwire.CatchupBudgetEntry{{KeyDigest: keyOf(t, senderA, request.PublicationID), Instance: answer.Result.Instance}}
			condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader)
			if msg.Sequence != row.at || condition != row.condition || record.Balance != 1 || len(record.Entries) != 1 || record.Entries[0].KeyDigest != want[0].KeyDigest || record.Entries[0].Instance != want[0].Instance || record.Entries[0].OpenMadeMicros == nil {
				t.Errorf("the record is at %d, written conditional on %q, with the balance %d and the entries %+v, want it at %d, conditional on %s, with the balance 1 and the answered reservation open and not marked reused", msg.Sequence, condition, record.Balance, record.Entries, row.at, row.condition)
			}
			if !s.settle(request.PublicationID, answer.Result.Instance, listenerwire.CatchupSettleRefused) {
				t.Errorf("the settle as refused of the reservation whose own entry it found answered no refund")
			}
			if balance, entries := r.balance(senderA); balance != 2 || len(entries) != 0 {
				t.Errorf("after the settle as refused the record holds the balance %d and the entries %+v, want 2 and none", balance, entries)
			}
		})
	}
}
