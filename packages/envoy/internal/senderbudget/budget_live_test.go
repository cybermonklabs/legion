//go:build natslive

package senderbudget_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Every sending session a budget rig gives a session user.
const (
	senderA = "ses_budget_a"
	senderB = "ses_budget_b"
	senderC = "ses_budget_c"
)

// budgetStream is the stream of envoy_sender_budget.
const budgetStream = "KV_" + topology.SenderBudgetBucket

// testClock is a clock every replica of a rig reads, which only the test moves, so no budget
// refills between two reservations unless the test says so.
type testClock struct{ at atomic.Pointer[time.Time] }

func (c *testClock) now() time.Time { return *c.at.Load() }

func (c *testClock) advance(d time.Duration) {
	at := c.now().Add(d)
	c.at.Store(&at)
}

// budgetRig is a catch-up cluster with every store the service reads, catch-up replicas that run
// under one sender rate and burst on one clock, and the operator's JetStream, on which the test
// reads the budget records, beside a bus client on the operator's connection, on which a test makes
// a budget of its own.
type budgetRig struct {
	t       *testing.T
	cluster *testnats.CatchupCluster
	js      jetstream.JetStream
	client  *bus.Client
	clock   *testClock
	// env is the sender rate and burst of the program's environment, empty for none.
	env []string
}

// newBudgetRig is a rig whose replicas hold each sender to perMinute messages a minute and burst
// at once, none where perMinute is 0, with its clock at a fixed moment.
func newBudgetRig(t *testing.T, perMinute, burst int) *budgetRig {
	t.Helper()
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        []string{senderA, senderB, senderC},
	})
	catchuptest.CreateStores(t, cluster)
	operator := cluster.Connect(t, 0, cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	clock := &testClock{}
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	clock.at.Store(&at)
	r := &budgetRig{t: t, cluster: cluster, js: js, client: &bus.Client{Conn: operator}, clock: clock}
	if perMinute > 0 {
		r.env = []string{bus.SenderMessagesPerMinuteEnvVar + "=" + strconv.Itoa(perMinute), bus.SenderMessageBurstEnvVar + "=" + strconv.Itoa(burst)}
	}
	return r
}

// replica is one catch-up replica of a rig, whose connections reach its member through a proxy of
// their own that records every subject they publish on.
type replica struct {
	proxy   *testnats.Proxy
	service *catchup.Service
}

// start starts a replica whose connections reach member.
func (r *budgetRig) start(member int) *replica {
	r.t.Helper()
	proxy := testnats.StartProxy(r.t, r.cluster.Servers[member].URL(), testnats.ProxyRecordSubjects())
	env := append([]string{catchup.NATSURLsSetting + "=" + proxy.URL()}, r.env...)
	service := catchuptest.StartWith(r.t, r.cluster, func(c *catchup.Config) { c.Now = r.clock.now }, env...)
	return &replica{proxy: proxy, service: service}
}

// writes counts the replica's publishes of sid's budget record so far.
func (p *replica) writes(t *testing.T, sid string) int {
	t.Helper()
	n := 0
	for _, subject := range p.proxy.TakeSubjects(t) {
		if subject == keySubject(sid) {
			n++
		}
	}
	return n
}

// keySubject is the subject of sid's key of envoy_sender_budget.
func keySubject(sid string) string { return "$KV." + topology.SenderBudgetBucket + "." + sid }

// stored is the message that holds sid's budget record, read at the leader of the bucket's stream
// with its headers, and false when the key holds none.
func (r *budgetRig) stored(sid string) (*jetstream.RawStreamMsg, bool) {
	r.t.Helper()
	msg, err := senderbudget.LastBySubject(testnats.Context(r.t), r.js, budgetStream, keySubject(sid))
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil, false
	}
	if err != nil {
		r.t.Fatalf("read the budget record of %s: %v", sid, err)
	}
	return msg, true
}

// record is sid's budget record, read at the leader of the bucket's stream, and false when the
// key holds none.
func (r *budgetRig) record(sid string) (listenerwire.CatchupBudgetRecord, bool) {
	r.t.Helper()
	msg, ok := r.stored(sid)
	if !ok {
		return listenerwire.CatchupBudgetRecord{}, false
	}
	return r.decode(sid, msg), true
}

// decode is the budget record msg holds under sid's key, failing the test when it does not decode.
func (r *budgetRig) decode(sid string, msg *jetstream.RawStreamMsg) listenerwire.CatchupBudgetRecord {
	r.t.Helper()
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
	if err != nil {
		r.t.Fatalf("the budget record of %s does not decode: %v", sid, err)
	}
	return record
}

// written is the message that holds sid's budget record and the record it holds, failing the test
// when the key holds none, with the per-message TTL the message carries, read as the stream reads
// Nats-TTL: a Go duration or a whole number of seconds (nats-server v2.15.1 stream.go,
// parseMessageTTL), and 0 for none.
func (r *budgetRig) written(sid string) (*jetstream.RawStreamMsg, listenerwire.CatchupBudgetRecord, time.Duration) {
	r.t.Helper()
	msg, ok := r.stored(sid)
	if !ok {
		r.t.Fatalf("the bucket holds no budget record of %s", sid)
	}
	record := r.decode(sid, msg)
	value := msg.Header.Get(jetstream.MsgTTLHeader)
	if value == "" {
		return msg, record, 0
	}
	if ttl, err := time.ParseDuration(value); err == nil {
		return msg, record, ttl
	}
	seconds, err := strconv.ParseUint(value, 10, 63)
	if err != nil {
		r.t.Fatalf("the budget record of %s carries the TTL %q, which the stream does not read", sid, value)
	}
	return msg, record, time.Duration(seconds) * time.Second
}

// expired waits until the stream no longer holds the message at seq under sid's key: the record
// it held expired at its TTL, and nothing took its place.
func (r *budgetRig) expired(sid string, seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the stream to drop the budget record of %s at %d once its TTL ran out", sid, seq), func() (uint64, bool) {
		msg, ok := r.stored(sid)
		if !ok {
			return 0, true
		}
		if msg.Sequence != seq {
			r.t.Fatalf("the budget record of %s at %d was replaced at %d while the test waited for it to expire", sid, seq, msg.Sequence)
		}
		return msg.Sequence, false
	})
}

// balance is sid's record's balance and its reservations' publication ids, failing the test when
// the key holds no record.
func (r *budgetRig) balance(sid string) (uint64, []string) {
	r.t.Helper()
	record, ok := r.record(sid)
	if !ok {
		r.t.Fatalf("the bucket holds no budget record of %s", sid)
	}
	var held []string
	for _, reservation := range record.Reservations {
		held = append(held, reservation.PublicationID)
	}
	return record.Balance, held
}

// sender is one context of a sending session, connected through the session account as a native
// library connects, which sends its context's reserve and settle requests through the session
// account's import.
type sender struct {
	t        *testing.T
	conn     *natsgo.Conn
	sid, ctx string
}

// sender connects a context of session sid to member.
func (r *budgetRig) sender(member int, sid string) *sender {
	r.t.Helper()
	ctx := id.New() + id.New()
	return &sender{t: r.t, conn: r.cluster.Connect(r.t, member, r.cluster.Session(r.t, sid, ctx)), sid: sid, ctx: ctx}
}

// ask sends body on the context's verb subject and returns the raw answer.
func (s *sender) ask(verb listenerwire.CatchupVerb, body []byte) []byte {
	s.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), s.sid, s.ctx)
	if err != nil {
		s.t.Fatalf("the %s subject: %v", verb, err)
	}
	msg, err := s.conn.RequestWithContext(testnats.Context(s.t), subject, body)
	if err != nil {
		s.t.Fatalf("send a %s request: %v", verb, err)
	}
	return msg.Data
}

// reserveBody sends body as a reservation and returns the answer, which must name requestID.
func (s *sender) reserveBody(requestID string, body []byte) listenerwire.CatchupReserveAnswer {
	s.t.Helper()
	raw := s.ask(listenerwire.CatchupVerbReserve, body)
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReserveAnswer](raw)
	if err != nil || answer.RequestID != requestID {
		s.t.Fatalf("the reservation %s was answered %q (%v)", requestID, raw, err)
	}
	return answer
}

// reserve reserves publicationID, a message of source, and returns the answer.
func (s *sender) reserve(publicationID, source string) listenerwire.CatchupReserveAnswer {
	s.t.Helper()
	request := listenerwire.CatchupReserveRequest{RequestID: id.New(), PublicationID: publicationID, Source: source}
	return s.reserveBody(request.RequestID, encode(s.t, request))
}

// counted reserves publicationID, a message from an agent, and fails the test unless the
// reservation is counted.
func (s *sender) counted(publicationID string) {
	s.t.Helper()
	answer := s.reserve(publicationID, senderbudget.AgentSource)
	if answer.Result == nil || !answer.Result.Counted {
		s.t.Fatalf("the reservation of %s by %s was answered %s, want it counted", publicationID, s.sid, encode(s.t, answer))
	}
}

// limited reserves publicationID, a message from an agent, fails the test unless the reservation
// is refused rate_limited, and returns the refusal's retry.
func (s *sender) limited(publicationID string) uint64 {
	s.t.Helper()
	answer := s.reserve(publicationID, senderbudget.AgentSource)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalRateLimited || answer.Refusal.RetryAfterMs == nil {
		s.t.Fatalf("the reservation of %s by %s was answered %s, want rate_limited with a retry", publicationID, s.sid, encode(s.t, answer))
	}
	return *answer.Refusal.RetryAfterMs
}

// settle settles publicationID by outcome and returns whether the charge was given back.
func (s *sender) settle(publicationID string, outcome listenerwire.CatchupSettleOutcome) bool {
	s.t.Helper()
	request := listenerwire.CatchupSettleRequest{RequestID: id.New(), PublicationID: publicationID, Outcome: outcome}
	raw := s.ask(listenerwire.CatchupVerbSettle, encode(s.t, request))
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupSettleAnswer](raw)
	if err != nil || answer.RequestID != request.RequestID || answer.Result == nil {
		s.t.Fatalf("the settle of %s by %s as %s was answered %q (%v), want its result", publicationID, s.sid, outcome, raw, err)
	}
	return answer.Result.Refunded
}

func encode[T listenerwire.CatchupWireType](t *testing.T, v T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return body
}

// sharedBurst is the burst of TestReservationsShareOneBudgetAcrossTwoReplicas: enough
// reservations that the queue group, which hands each request to one replica of its choosing,
// hands some to each replica.
const sharedBurst = 24

// Reservations through two catch-up replicas draw on one budget record of their sender: at a rate
// of one message a minute and a burst of sharedBurst, on a clock that does not move, that many
// reservations sent alternately through clients on each replica's server are counted, both
// replicas writing the one record, and the next is refused rate_limited through either, with the
// minute until the budget holds a message again. Two budgets of their own would count up to twice
// the burst.
func TestReservationsShareOneBudgetAcrossTwoReplicas(t *testing.T) {
	r := newBudgetRig(t, 1, sharedBurst)
	replicas := []*replica{r.start(0), r.start(1)}
	senders := []*sender{r.sender(0, senderA), r.sender(1, senderA)}
	writes := make([]int, len(replicas))
	for i := range sharedBurst {
		senders[i%2].counted(id.New())
		for j, p := range replicas {
			writes[j] += p.writes(t, senderA)
		}
	}
	t.Logf("the replicas wrote the budget record %v times", writes)
	if writes[0] == 0 || writes[1] == 0 {
		t.Fatalf("the replicas wrote the budget record %v times, want both to write it", writes)
	}
	for range 2 {
		for _, s := range senders {
			if retry := s.limited(id.New()); retry != uint64(time.Minute/time.Millisecond) {
				t.Errorf("a reservation past the burst retries after %d ms, want the minute until the budget holds a message again", retry)
			}
		}
	}
	if balance, held := r.balance(senderA); balance != 0 || len(held) != sharedBurst {
		t.Errorf("the budget record holds the balance %d and %d reservations, want 0 and the %d counted", balance, len(held), sharedBurst)
	}
}

// A reservation of a publication the sender's record already holds a reservation for, as the
// library sends one again after a lost answer, is counted again with no new charge, on either
// replica: with a burst of two, the duplicate leaves one message, which a reservation of another
// publication takes, and a third publication is refused rate_limited.
func TestADuplicateReservationReusesItsCharge(t *testing.T) {
	r := newBudgetRig(t, 1, 2)
	r.start(0)
	r.start(1)
	first, again := r.sender(0, senderA), r.sender(1, senderA)
	publication := id.New()
	first.counted(publication)
	again.counted(publication)
	if balance, held := r.balance(senderA); balance != 1 || len(held) != 1 || held[0] != publication {
		t.Fatalf("after a duplicate reservation the record holds the balance %d and the reservations %v, want 1 and %s once", balance, held, publication)
	}
	first.counted(id.New())
	again.limited(id.New())
}

// Each of today's three refunds gives its reservation's charge back: with a burst of one, the
// sender's next reservation is refused until the settle of the first as refused (a refusal before
// or at the server), not_captured (a subject the stream does not capture) or duplicate (a
// duplicate answer that does not answer the sender's own resend), which answers refunded, leaves
// the record with its balance back and no reservation, and lets the next reservation be counted.
func TestEachOfTheThreeRefundsGivesTheChargeBack(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	for i, outcome := range []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleRefused, listenerwire.CatchupSettleNotCaptured, listenerwire.CatchupSettleDuplicate} {
		sid := []string{senderA, senderB, senderC}[i]
		s := r.sender(0, sid)
		publication, next := id.New(), id.New()
		s.counted(publication)
		s.limited(next)
		if !s.settle(publication, outcome) {
			t.Errorf("the settle as %s answered no refund", outcome)
		}
		if balance, held := r.balance(sid); balance != 1 || len(held) != 0 {
			t.Errorf("after the settle as %s the record holds the balance %d and the reservations %v, want 1 and none", outcome, balance, held)
		}
		s.counted(next)
	}
}

// A publish that may have stored the message keeps its charge: with a burst of one, the settle of
// a reservation as stored or as uncertain answers no refund, takes the reservation out of the
// record and leaves its balance empty, so the sender's next reservation is refused rate_limited.
func TestAnUncertainStoreKeepsTheCharge(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	for i, outcome := range []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleUncertain, listenerwire.CatchupSettleStored} {
		sid := []string{senderA, senderB}[i]
		s := r.sender(0, sid)
		publication := id.New()
		s.counted(publication)
		if s.settle(publication, outcome) {
			t.Errorf("the settle as %s answered a refund", outcome)
		}
		if balance, held := r.balance(sid); balance != 0 || len(held) != 0 {
			t.Errorf("after the settle as %s the record holds the balance %d and the reservations %v, want 0 and none", outcome, balance, held)
		}
		s.limited(id.New())
	}
}

// A restart reads the sender's balance and refill time and never refills: a replica spends a burst
// of three at one message a minute, and is stopped; a replica started after it refuses the
// sender's next reservation rate_limited, and, a minute later on the clock, counts the one message
// the stored refill time owes, and no more.
func TestARestartDoesNotRefill(t *testing.T) {
	r := newBudgetRig(t, 1, 3)
	first := r.start(0)
	s := r.sender(0, senderA)
	for range 3 {
		s.counted(id.New())
	}
	stop, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := first.service.Stop(stop); err != nil {
		t.Fatalf("stop the first replica: %v", err)
	}
	r.start(1)
	restarted := r.sender(1, senderA)
	restarted.limited(id.New())
	r.clock.advance(time.Minute)
	restarted.counted(id.New())
	restarted.limited(id.New())
}

// A zero rate needs no reservation: with no rate set, every reservation is answered uncounted, a
// settle gives nothing back, and the budget bucket holds no record of the sender.
func TestAZeroRateNeedsNoReservation(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	r.start(0)
	s := r.sender(0, senderA)
	for range 3 {
		publication := id.New()
		answer := s.reserve(publication, senderbudget.AgentSource)
		if answer.Result == nil || answer.Result.Counted {
			t.Fatalf("a reservation with no rate set was answered %s, want it uncounted", encode(t, answer))
		}
		if s.settle(publication, listenerwire.CatchupSettleRefused) {
			t.Errorf("a settle with no rate set answered a refund")
		}
	}
	if record, ok := r.record(senderA); ok {
		t.Errorf("with no rate set the bucket holds the budget record %+v, want none", record)
	}
}

// The burst bounds back-to-back reservations, and the rate refills them: at sixty messages a
// minute and a burst of five, five reservations at one moment are counted and a sixth is refused
// rate_limited with the second until the budget holds a message again; a second later one more
// is counted; ten minutes later the budget holds the burst and no more.
func TestTheBurstBoundsBackToBackReservations(t *testing.T) {
	r := newBudgetRig(t, 60, 5)
	r.start(0)
	s := r.sender(0, senderA)
	for range 5 {
		s.counted(id.New())
	}
	if retry := s.limited(id.New()); retry != 1000 {
		t.Errorf("the sixth reservation retries after %d ms, want 1000", retry)
	}
	r.clock.advance(time.Second)
	s.counted(id.New())
	s.limited(id.New())
	r.clock.advance(10 * time.Minute)
	for range 5 {
		s.counted(id.New())
	}
	s.limited(id.New())
}

// Today's scope is the package's: a message with no sender, and one whose source is not agent, is
// not counted and charges nothing, both through the package and through catch-up's reserve
// endpoint, which takes the source from the request. With a burst of one, those reservations
// leave the sender no record, and its next reservation from an agent is still counted.
func TestASendWithNoSenderOrANonAgentSourceIsNotCharged(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	budget, err := senderbudget.New(r.client, senderbudget.Limit{PerMinute: 1, Burst: 1}, r.clock.now)
	if err != nil {
		t.Fatalf("make the budget: %v", err)
	}
	for _, row := range []struct {
		what, sender, source string
	}{
		{"a message with no sender", "", senderbudget.AgentSource},
		{"a message from Dispatch", senderA, "dispatch"},
		{"a message from Envoy", senderA, "envoy"},
	} {
		reservation, err := budget.Reserve(testnats.Context(t), row.sender, id.New(), row.source)
		if err != nil || reservation.Counted || reservation.Limited {
			t.Errorf("the package's reservation of %s answered %+v (%v), want it uncounted", row.what, reservation, err)
		}
	}
	s := r.sender(0, senderA)
	for _, source := range []string{"dispatch", "envoy", "human"} {
		answer := s.reserve(id.New(), source)
		if answer.Result == nil || answer.Result.Counted {
			t.Errorf("the endpoint's reservation of a message from %s was answered %s, want it uncounted", source, encode(t, answer))
		}
	}
	if record, ok := r.record(senderA); ok {
		t.Errorf("the uncounted reservations left the budget record %+v, want none", record)
	}
	s.counted(id.New())
}

// The endpoint charges the session its request subject names, never one the body names: a
// reservation through session A's context whose body names session B in fields no request has
// charges A's record and leaves B with none.
func TestAReservationChargesTheSessionOfItsSubject(t *testing.T) {
	r := newBudgetRig(t, 1, 2)
	r.start(0)
	s := r.sender(0, senderA)
	request := listenerwire.CatchupReserveRequest{RequestID: id.New(), PublicationID: id.New(), Source: senderbudget.AgentSource}
	var body map[string]any
	if err := json.Unmarshal(encode(t, request), &body); err != nil {
		t.Fatalf("read the reservation as an object: %v", err)
	}
	body["session_id"], body["sender"], body["source_session"] = senderB, senderB, senderB
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the reservation naming another session: %v", err)
	}
	if answer := s.reserveBody(request.RequestID, raw); answer.Result == nil || !answer.Result.Counted {
		t.Fatalf("the reservation naming another session in its body was answered %s, want it counted", encode(t, answer))
	}
	if balance, held := r.balance(senderA); balance != 1 || len(held) != 1 || held[0] != request.PublicationID {
		t.Errorf("the subject's session holds the balance %d and the reservations %v, want 1 and %s", balance, held, request.PublicationID)
	}
	if record, ok := r.record(senderB); ok {
		t.Errorf("the session the body names holds the budget record %+v, want none", record)
	}
}

// A record holds at most senderbudget.MaxOpenReservations reservations: when the sender's record
// holds that many open reservations, never settled, a new reservation is counted and takes the
// place of the oldest, whose charge stays spent, so the record stays within its encoded bound; and
// the drop is reported, never silent. The package's reservation reports the one reservation it
// dropped; a reservation through catch-up's reserve endpoint drops the next oldest, and the
// service counts it on envoy_catchup_sender_reservations_dropped_total.
func TestAReservationPastTheRecordsCapDropsTheOldestOpenReservation(t *testing.T) {
	r := newBudgetRig(t, 1, 3)
	p := r.start(0)
	at := r.clock.now()
	record := listenerwire.CatchupBudgetRecord{SessionID: senderA, Balance: 3, RefilledAt: at}
	for i := range senderbudget.MaxOpenReservations {
		record.Reservations = append(record.Reservations, listenerwire.CatchupBudgetReservation{PublicationID: fmt.Sprintf("%032x", i), Charge: 1, ReservedAt: at})
	}
	budgets, err := r.js.KeyValue(testnats.Context(t), topology.SenderBudgetBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.SenderBudgetBucket, err)
	}
	if _, err := budgets.Put(testnats.Context(t), senderA, encode(t, record)); err != nil {
		t.Fatalf("put a budget record of %d open reservations: %v", senderbudget.MaxOpenReservations, err)
	}
	capped := func(what string, balance uint64, oldest int, newest string) {
		t.Helper()
		got, held := r.balance(senderA)
		if got != balance || len(held) != senderbudget.MaxOpenReservations || held[0] != fmt.Sprintf("%032x", oldest) || held[len(held)-1] != newest {
			t.Errorf("%s: the record past its cap holds the balance %d and %d reservations from %s to %s; want %d and %d, from %032x to %s",
				what, got, len(held), held[0], held[len(held)-1], balance, senderbudget.MaxOpenReservations, oldest, newest)
		}
	}

	budget, err := senderbudget.New(r.client, senderbudget.Limit{PerMinute: 1, Burst: 3}, r.clock.now)
	if err != nil {
		t.Fatalf("make the budget: %v", err)
	}
	first := id.New()
	reservation, err := budget.Reserve(testnats.Context(t), senderA, first, senderbudget.AgentSource)
	if err != nil || !reservation.Counted || reservation.Dropped != 1 {
		t.Errorf("the package's reservation past the cap answered %+v (%v), want it counted with 1 reservation dropped", reservation, err)
	}
	capped("after the package's reservation", 2, 1, first)

	second := id.New()
	r.sender(0, senderA).counted(second)
	capped("after the endpoint's reservation", 1, 2, second)
	if n := counter(t, p.service, "envoy_catchup_sender_reservations_dropped_total"); n != 1 {
		t.Errorf("the service counted %d dropped reservations, want the 1 its reservation dropped", n)
	}
}

// reserved reserves publicationID for sid on budget, a message from an agent, failing the test on
// an error.
func reserved(t *testing.T, budget *senderbudget.Budget, sid, publicationID string) senderbudget.Reservation {
	t.Helper()
	reservation, err := budget.Reserve(testnats.Context(t), sid, publicationID, senderbudget.AgentSource)
	if err != nil {
		t.Fatalf("reserve %s for %s: %v", publicationID, sid, err)
	}
	return reservation
}

// Every write of a sender's record carries a per-message TTL of the time an empty budget takes to
// refill to the burst, rounded up to whole seconds: at 7 messages a minute and a burst of 2, 120/7
// seconds, about 17.14, so 18; at 120 messages a minute and a burst of 1, half a second, so the
// least TTL, 1 second. A reservation's write carries it, and so does a settle's, which gives the
// charge back and takes the reservation out of the record.
func TestEveryWriteOfARecordCarriesTheTTLOfOneRefill(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	for _, row := range []struct {
		sid   string
		limit senderbudget.Limit
		ttl   time.Duration
	}{
		{senderA, senderbudget.Limit{PerMinute: 7, Burst: 2}, 18 * time.Second},
		{senderB, senderbudget.Limit{PerMinute: 120, Burst: 1}, time.Second},
	} {
		budget, err := senderbudget.New(r.client, row.limit, r.clock.now)
		if err != nil {
			t.Fatalf("make the budget of %+v: %v", row.limit, err)
		}
		publication := id.New()
		if reservation := reserved(t, budget, row.sid, publication); !reservation.Counted {
			t.Fatalf("the first reservation under %+v answered %+v, want it counted", row.limit, reservation)
		}
		if _, _, ttl := r.written(row.sid); ttl != row.ttl {
			t.Errorf("under %+v the reservation's write carries the TTL %v, want %v", row.limit, ttl, row.ttl)
		}
		if row.ttl < 2*time.Second {
			// A settle after the record's one second could find it expired, with nothing to write.
			continue
		}
		refunded, err := budget.Settle(testnats.Context(t), row.sid, publication, listenerwire.CatchupSettleRefused)
		if err != nil || !refunded {
			t.Fatalf("the settle under %+v as refused answered %t (%v), want a refund", row.limit, refunded, err)
		}
		_, record, ttl := r.written(row.sid)
		if record.Balance != uint64(row.limit.Burst) || len(record.Reservations) != 0 || ttl != row.ttl {
			t.Errorf("under %+v the settle wrote the balance %d and %d reservations with the TTL %v, want %d, none and %v",
				row.limit, record.Balance, len(record.Reservations), ttl, row.limit.Burst, row.ttl)
		}
	}
}

// A record lives one refill time past its last write, and once the stream no longer holds it the
// sender's budget reads full, whatever the service's clock says: at 60 messages a minute and a
// burst of 1, whose record lives 1 second, on a clock that does not move, a reservation spends the
// burst and the next is refused; once the record has expired, a reservation is counted from a full
// budget and written conditional on 0, the last sequence of a key that holds nothing. A duplicate
// reservation reuses its charge only while the record that holds its reservation lives: the
// reservation counted after the expiry is the first one's duplicate, and it is charged again.
func TestAnExpiredRecordReadsAsAFullBudget(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget, err := senderbudget.New(r.client, senderbudget.Limit{PerMinute: 60, Burst: 1}, r.clock.now)
	if err != nil {
		t.Fatalf("make the budget: %v", err)
	}
	first := id.New()
	if reservation := reserved(t, budget, senderA, first); !reservation.Counted {
		t.Fatalf("the first reservation answered %+v, want it counted", reservation)
	}
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Fatalf("a reservation past the burst answered %+v, want it limited", reservation)
	}
	spent, _, _ := r.written(senderA)
	r.expired(senderA, spent.Sequence)
	if reservation := reserved(t, budget, senderA, first); !reservation.Counted {
		t.Fatalf("the first reservation's duplicate after its record expired answered %+v, want it counted", reservation)
	}
	msg, record, _ := r.written(senderA)
	if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); condition != "0" {
		t.Errorf("the reservation after the expiry was written conditional on the last sequence %q, want 0", condition)
	}
	if record.Balance != 0 || len(record.Reservations) != 1 || record.Reservations[0].PublicationID != first {
		t.Errorf("after the expiry the record holds the balance %d and the reservations %+v, want 0 and %s charged again", record.Balance, record.Reservations, first)
	}
}

// A write conditional on a record that expires before it lands is refused, and the writer reads
// the key again, finds no record and writes conditional on 0: at 120 messages a minute and a burst
// of 2, whose record lives 1 second, a reservation leaves one message; the next reads that record
// and is held before its write until the stream no longer holds the record, so its write,
// conditional on the record's sequence, is refused; it then reads a full budget and is written
// conditional on 0, the record holding the burst less its one charge and its one reservation.
func TestAWriteOnARecordThatExpiresUnderItRetriesOnZero(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget, err := senderbudget.New(r.client, senderbudget.Limit{PerMinute: 120, Burst: 2}, r.clock.now)
	if err != nil {
		t.Fatalf("make the budget: %v", err)
	}
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Counted {
		t.Fatalf("the first reservation answered %+v, want it counted", reservation)
	}
	expiring, _, _ := r.written(senderA)
	var conditions []uint64
	senderbudget.SetBeforeWrite(budget, func(_ context.Context, sid string, last uint64) {
		conditions = append(conditions, last)
		if sid == senderA && last == expiring.Sequence {
			r.expired(senderA, expiring.Sequence)
		}
	})
	second := id.New()
	if reservation := reserved(t, budget, senderA, second); !reservation.Counted || reservation.Dropped != 0 {
		t.Fatalf("the reservation held until its record expired answered %+v, want it counted with nothing dropped", reservation)
	}
	if !slices.Equal(conditions, []uint64{expiring.Sequence, 0}) {
		t.Errorf("the reservation's writes were conditional on the last sequences %v, want %d, refused once that record expired, then 0", conditions, expiring.Sequence)
	}
	msg, record, _ := r.written(senderA)
	if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); condition != "0" {
		t.Errorf("the stored record was written conditional on the last sequence %q, want 0, so the write on %d did not land", condition, expiring.Sequence)
	}
	if record.Balance != 1 || len(record.Reservations) != 1 || record.Reservations[0].PublicationID != second {
		t.Errorf("the record holds the balance %d and the reservations %+v, want 1 and %s alone", record.Balance, record.Reservations, second)
	}
}

// counter is the value the service's /metrics serves for the counter name, 0 before its first
// count.
func counter(t *testing.T, service *catchup.Service, name string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the counter %s reads %q: %v", name, value, err)
			}
			return n
		}
	}
	return 0
}
