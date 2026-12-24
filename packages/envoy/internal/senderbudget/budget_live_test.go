//go:build natslive

package senderbudget_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
	"github.com/sjawhar/envoy/internal/cmdtest"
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
// refills between two reservations unless the test says so. A replica in a process of its own
// reads it from file (budgetRig.startProcess), which advance writes again once it is set.
type testClock struct {
	at   atomic.Pointer[time.Time]
	t    testing.TB
	file string
}

func (c *testClock) now() time.Time { return *c.at.Load() }

func (c *testClock) advance(d time.Duration) {
	at := c.now().Add(d)
	c.at.Store(&at)
	if c.file != "" {
		c.write()
	}
}

// write writes the clock's time to its file, through a rename, so a reader never reads half of it.
func (c *testClock) write() {
	c.t.Helper()
	next := c.file + ".next"
	if err := os.WriteFile(next, []byte(c.now().Format(time.RFC3339Nano)), 0o600); err != nil {
		c.t.Fatalf("write the clock's file: %v", err)
	}
	if err := os.Rename(next, c.file); err != nil {
		c.t.Fatalf("put the clock's file in place: %v", err)
	}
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
	clock := &testClock{t: t}
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	clock.at.Store(&at)
	r := &budgetRig{t: t, cluster: cluster, js: js, client: &bus.Client{Conn: operator}, clock: clock}
	if perMinute > 0 {
		r.env = []string{bus.SenderMessagesPerMinuteEnvVar + "=" + strconv.Itoa(perMinute), bus.SenderMessageBurstEnvVar + "=" + strconv.Itoa(burst)}
	}
	return r
}

// budget is a budget of the rig's own of limit, on the operator's connection and the rig's clock.
func (r *budgetRig) budget(limit senderbudget.Limit) *senderbudget.Budget {
	r.t.Helper()
	budget, err := senderbudget.New(r.client, bus.JetStreamAPI{Requests: r.client.APIRequester()}, limit, r.clock.now)
	if err != nil {
		r.t.Fatalf("make the budget of %+v: %v", limit, err)
	}
	return budget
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

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// replicaServing is what a replica process prints once it serves its endpoints (testdata/replica).
const replicaServing = "the replica process serves its endpoints"

// startProcess starts a replica whose connections reach member in a process of its own: the
// program of testdata/replica, on the rig's clock, sharing no memory with this process. It stores a
// fresh readiness entry of fan-out's first, and the environment names a fake Dispatch that reports
// the native removal step on (catchuptest.Environ), so the replica's start check passes. It returns
// once every member holds the interest of each of the replica's endpoints. The replica stops at
// the end of the test.
func (r *budgetRig) startProcess(member int) {
	r.t.Helper()
	catchuptest.FanoutOwned(r.t, r.cluster)
	r.clock.file = filepath.Join(r.t.TempDir(), "clock")
	r.clock.write()
	binary := cmdtest.BuildCommand(r.t, cmdtest.Command{Name: "senderbudget-replica", Target: "./testdata/replica"})
	cmd := exec.Command(binary, r.clock.file)
	settings := append([]string{catchup.NATSURLsSetting + "=" + r.cluster.Servers[member].URL()}, r.env...)
	cmd.Env = catchuptest.Environ(r.t, r.cluster, settings...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		r.t.Fatalf("make the replica process's standard input: %v", err)
	}
	process := cmdtest.Start(r.t, "the replica process", cmd)
	r.t.Cleanup(func() {
		_ = stdin.Close()
		process.WaitExit(r.t, "its standard input ended")
	})
	process.WaitForOutput(r.t, replicaServing)
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(r.t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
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

// keyOf is the digest a record's entry holds for sid's reservation of publicationID.
func keyOf(t *testing.T, sid, publicationID string) string {
	t.Helper()
	key, err := listenerwire.CatchupBudgetKeyDigest(sid, publicationID)
	if err != nil {
		t.Fatalf("the key digest of %s's %s: %v", sid, publicationID, err)
	}
	return key
}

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

// held is one entry of a record as a test compares it: its key digest, its instance, whether it
// is open, and whether it is open and marked reused by a duplicate.
type held struct {
	key, instance string
	open, reused  bool
}

// balance is sid's record's balance and its entries, failing the test when the key holds no
// record.
func (r *budgetRig) balance(sid string) (uint64, []held) {
	r.t.Helper()
	record, ok := r.record(sid)
	if !ok {
		r.t.Fatalf("the bucket holds no budget record of %s", sid)
	}
	var entries []held
	for _, e := range record.Entries {
		entries = append(entries, held{key: e.KeyDigest, instance: e.Instance, open: e.OpenMadeMicros != nil || e.ReusedMadeMicros != nil, reused: e.ReusedMadeMicros != nil})
	}
	return record.Balance, entries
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

// counted reserves publicationID, a message from an agent, fails the test unless the reservation
// is counted, and returns its instance.
func (s *sender) counted(publicationID string) string {
	s.t.Helper()
	answer := s.reserve(publicationID, senderbudget.AgentSource)
	if answer.Result == nil || !answer.Result.Counted {
		s.t.Fatalf("the reservation of %s by %s was answered %s, want it counted", publicationID, s.sid, encode(s.t, answer))
	}
	return answer.Result.Instance
}

// limited reserves publicationID, a message from an agent, fails the test unless the reservation
// is refused unavailable with the reason sender_rate_limited and a retry, and returns the retry.
func (s *sender) limited(publicationID string) uint64 {
	s.t.Helper()
	answer := s.reserve(publicationID, senderbudget.AgentSource)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		answer.Refusal.Reason != listenerwire.CatchupReasonSenderRateLimited || answer.Refusal.RetryAfterMs == nil {
		s.t.Fatalf("the reservation of %s by %s was answered %s, want unavailable, sender_rate_limited, with a retry", publicationID, s.sid, encode(s.t, answer))
	}
	return *answer.Refusal.RetryAfterMs
}

// settle settles publicationID's reservation under instance by outcome and returns whether the
// charge was given back.
func (s *sender) settle(publicationID, instance string, outcome listenerwire.CatchupSettleOutcome) bool {
	s.t.Helper()
	request := listenerwire.CatchupSettleRequest{RequestID: id.New(), PublicationID: publicationID, Instance: instance, Outcome: outcome}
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

// counted reserves publicationID for sid on budget, fails the test unless the reservation is
// counted with an instance, and returns the instance.
func counted(t *testing.T, budget *senderbudget.Budget, sid, publicationID string) string {
	t.Helper()
	reservation := reserved(t, budget, sid, publicationID)
	if !reservation.Counted || reservation.Instance == "" {
		t.Fatalf("the reservation of %s for %s answered %+v, want it counted with an instance", publicationID, sid, reservation)
	}
	return reservation.Instance
}

// settled settles sid's reservation of publicationID under instance on budget by outcome, failing
// the test on an error, and returns whether the charge was given back.
func settled(t *testing.T, budget *senderbudget.Budget, sid, publicationID, instance string, outcome listenerwire.CatchupSettleOutcome) bool {
	t.Helper()
	refunded, err := budget.Settle(testnats.Context(t), sid, publicationID, instance, outcome)
	if err != nil {
		t.Fatalf("settle %s for %s as %s: %v", publicationID, sid, outcome, err)
	}
	return refunded
}

// sharedBurst is the burst of TestReservationsShareOneBudgetAcrossTwoReplicas: enough
// reservations that the queue group, which hands each request to one replica of its choosing,
// hands some to each replica.
const sharedBurst = 24

// Reservations through two catch-up replicas draw on one budget record of their sender: at a rate
// of one message a minute and a burst of sharedBurst, on a clock that does not move, that many
// reservations sent alternately through clients on each replica's server are counted, both
// replicas writing the one record, and the next is refused unavailable, sender_rate_limited,
// through either, with the wait until the budget holds a message again: the counted reservations,
// all open, hold the whole burst until the oldest ages out at the refill time of sharedBurst
// minutes, and the rate refills one message a minute after. Two budgets of their own would count
// up to twice the burst.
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
			if retry := s.limited(id.New()); retry != uint64((sharedBurst+1)*time.Minute/time.Millisecond) {
				t.Errorf("a reservation past the burst retries after %d ms, want the %d minutes until the budget holds a message again", retry, sharedBurst+1)
			}
		}
	}
	if balance, entries := r.balance(senderA); balance != 0 || len(entries) != sharedBurst {
		t.Errorf("the budget record holds the balance %d and %d entries, want 0 and the %d counted", balance, len(entries), sharedBurst)
	}
}

// A reservation of a publication the sender's record already holds an entry for, as the library
// sends one again after a lost answer, is counted again with the same instance and no new charge,
// on either replica, and its write marks the entry reused: with a burst of two, the duplicate
// leaves one message, which a reservation of another publication takes, and a third publication
// is refused sender_rate_limited.
func TestADuplicateReservationReusesItsCharge(t *testing.T) {
	r := newBudgetRig(t, 1, 2)
	r.start(0)
	r.start(1)
	first, again := r.sender(0, senderA), r.sender(1, senderA)
	publication := id.New()
	instance := first.counted(publication)
	if duplicate := again.counted(publication); duplicate != instance {
		t.Errorf("the duplicate reservation answered the instance %s, want its reservation's %s", duplicate, instance)
	}
	want := []held{{key: keyOf(t, senderA, publication), instance: instance, open: true, reused: true}}
	if balance, entries := r.balance(senderA); balance != 1 || !slices.Equal(entries, want) {
		t.Fatalf("after a duplicate reservation the record holds the balance %d and the entries %+v, want 1 and %+v", balance, entries, want)
	}
	first.counted(id.New())
	again.limited(id.New())
}

// Each of today's three refunds gives its reservation's charge back: with a burst of one, the
// sender's next reservation is refused until the settle of the first as refused (a refusal before
// or at the server), not_captured (a subject the stream does not capture) or duplicate (a
// duplicate answer that does not answer the sender's own resend), which answers refunded, leaves
// the record with its balance back and no entry, and lets the next reservation be counted.
func TestEachOfTheThreeRefundsGivesTheChargeBack(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	for i, outcome := range []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleRefused, listenerwire.CatchupSettleNotCaptured, listenerwire.CatchupSettleDuplicate} {
		sid := []string{senderA, senderB, senderC}[i]
		s := r.sender(0, sid)
		publication, next := id.New(), id.New()
		instance := s.counted(publication)
		s.limited(next)
		if !s.settle(publication, instance, outcome) {
			t.Errorf("the settle as %s answered no refund", outcome)
		}
		if balance, entries := r.balance(sid); balance != 1 || len(entries) != 0 {
			t.Errorf("after the settle as %s the record holds the balance %d and the entries %+v, want 1 and none", outcome, balance, entries)
		}
		s.counted(next)
	}
}

// A reservation that a duplicate reused keeps its charge whichever of today's three refunds
// settles it (catchup-v-budget-deadletter), since the first send may have stored the message: with
// a burst of one, a second reservation call for the publication through the same catch-up replica
// answers the first's instance and leaves its entry open and marked reused; the settle of that
// instance as refused, not_captured or duplicate answers no refund, leaves the balance empty and
// the entry charged, and the sender's next reservation is refused sender_rate_limited.
func TestARefundOfAReusedReservationKeepsTheCharge(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	for i, outcome := range []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleRefused, listenerwire.CatchupSettleNotCaptured, listenerwire.CatchupSettleDuplicate} {
		sid := []string{senderA, senderB, senderC}[i]
		s := r.sender(0, sid)
		publication := id.New()
		instance := s.counted(publication)
		if duplicate := s.counted(publication); duplicate != instance {
			t.Fatalf("the duplicate reservation answered the instance %s, want its reservation's %s", duplicate, instance)
		}
		key := keyOf(t, sid, publication)
		if balance, entries := r.balance(sid); balance != 0 || !slices.Equal(entries, []held{{key: key, instance: instance, open: true, reused: true}}) {
			t.Fatalf("after the duplicate the record holds the balance %d and the entries %+v, want 0 and the entry open and marked reused", balance, entries)
		}
		if s.settle(publication, instance, outcome) {
			t.Errorf("the settle of the reused reservation as %s answered a refund", outcome)
		}
		if balance, entries := r.balance(sid); balance != 0 || !slices.Equal(entries, []held{{key: key, instance: instance}}) {
			t.Errorf("after the settle as %s the record holds the balance %d and the entries %+v, want 0 and the entry charged", outcome, balance, entries)
		}
		s.limited(id.New())
	}
}

// A publish that may have stored the message keeps its charge: with a burst of one, the settle of
// a reservation as stored or as uncertain answers no refund, keeps its entry, charged, and leaves
// the balance empty, so the sender's next reservation is refused sender_rate_limited.
func TestAnUncertainStoreKeepsTheCharge(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	for i, outcome := range []listenerwire.CatchupSettleOutcome{listenerwire.CatchupSettleUncertain, listenerwire.CatchupSettleStored} {
		sid := []string{senderA, senderB}[i]
		s := r.sender(0, sid)
		publication := id.New()
		instance := s.counted(publication)
		if s.settle(publication, instance, outcome) {
			t.Errorf("the settle as %s answered a refund", outcome)
		}
		want := []held{{key: keyOf(t, sid, publication), instance: instance}}
		if balance, entries := r.balance(sid); balance != 0 || !slices.Equal(entries, want) {
			t.Errorf("after the settle as %s the record holds the balance %d and the entries %+v, want 0 and %+v", outcome, balance, entries, want)
		}
		s.limited(id.New())
	}
}

// A restart reads the sender's balance and refill time and never refills: a replica spends a burst
// of three at one message a minute, each publish stored, and is stopped; a replica started after it
// in a process of its own, which holds nothing the first held in memory, refuses the sender's next
// reservation sender_rate_limited, and, a minute later on the clock, counts the one message the
// stored refill time owes, and no more.
func TestARestartDoesNotRefill(t *testing.T) {
	r := newBudgetRig(t, 1, 3)
	first := r.start(0)
	s := r.sender(0, senderA)
	for range 3 {
		publication := id.New()
		s.settle(publication, s.counted(publication), listenerwire.CatchupSettleStored)
	}
	stop, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := first.service.Stop(stop); err != nil {
		t.Fatalf("stop the first replica: %v", err)
	}
	r.startProcess(1)
	restarted := r.sender(1, senderA)
	restarted.limited(id.New())
	r.clock.advance(time.Minute)
	restarted.counted(id.New())
	restarted.limited(id.New())
}

// A zero rate needs no reservation: with no rate set, every reservation is answered uncounted with
// no instance, a settle gives nothing back, and the budget bucket holds no record of the sender.
func TestAZeroRateNeedsNoReservation(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	r.start(0)
	s := r.sender(0, senderA)
	for range 3 {
		publication := id.New()
		answer := s.reserve(publication, senderbudget.AgentSource)
		if answer.Result == nil || answer.Result.Counted || answer.Result.Instance != "" {
			t.Fatalf("a reservation with no rate set was answered %s, want it uncounted", encode(t, answer))
		}
		if s.settle(publication, id.New(), listenerwire.CatchupSettleRefused) {
			t.Errorf("a settle with no rate set answered a refund")
		}
	}
	if record, ok := r.record(senderA); ok {
		t.Errorf("with no rate set the bucket holds the budget record %+v, want none", record)
	}
}

// The burst bounds back-to-back reservations, and the rate refills them: at sixty messages a
// minute and a burst of five, five reservations at one moment, each publish stored, are counted
// and a sixth is refused sender_rate_limited with the second until the budget holds a message
// again; a second later one more is counted; ten minutes later the budget holds the burst and no
// more.
func TestTheBurstBoundsBackToBackReservations(t *testing.T) {
	r := newBudgetRig(t, 60, 5)
	r.start(0)
	s := r.sender(0, senderA)
	send := func() {
		t.Helper()
		publication := id.New()
		s.settle(publication, s.counted(publication), listenerwire.CatchupSettleStored)
	}
	for range 5 {
		send()
	}
	if retry := s.limited(id.New()); retry != 1000 {
		t.Errorf("the sixth reservation retries after %d ms, want 1000", retry)
	}
	r.clock.advance(time.Second)
	send()
	s.limited(id.New())
	r.clock.advance(10 * time.Minute)
	for range 5 {
		send()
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
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 1})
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
	answer := s.reserveBody(request.RequestID, raw)
	if answer.Result == nil || !answer.Result.Counted {
		t.Fatalf("the reservation naming another session in its body was answered %s, want it counted", encode(t, answer))
	}
	want := []held{{key: keyOf(t, senderA, request.PublicationID), instance: answer.Result.Instance, open: true}}
	if balance, entries := r.balance(senderA); balance != 1 || !slices.Equal(entries, want) {
		t.Errorf("the subject's session holds the balance %d and the entries %+v, want 1 and %+v", balance, entries, want)
	}
	if record, ok := r.record(senderB); ok {
		t.Errorf("the session the body names holds the budget record %+v, want none", record)
	}
}

// Every write of a sender's record carries a per-message TTL of two refill times, the refill time
// being the time an empty budget takes to refill to the burst, rounded up to whole seconds: at 7
// messages a minute and a burst of 2, 120/7 seconds, about 17.14, so 18, and a TTL of 36 seconds;
// at 120 messages a minute and a burst of 1, half a second, so the least refill time, 1 second, and
// a TTL of 2. A reservation's write carries it, and so does a settle's, which gives the charge back
// and removes the entry.
func TestEveryWriteOfARecordCarriesTheTTLOfTwoRefillTimes(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	for _, row := range []struct {
		sid   string
		limit senderbudget.Limit
		ttl   time.Duration
	}{
		{senderA, senderbudget.Limit{PerMinute: 7, Burst: 2}, 36 * time.Second},
		{senderB, senderbudget.Limit{PerMinute: 120, Burst: 1}, 2 * time.Second},
	} {
		budget := r.budget(row.limit)
		publication := id.New()
		instance := counted(t, budget, row.sid, publication)
		if _, _, ttl := r.written(row.sid); ttl != row.ttl {
			t.Errorf("under %+v the reservation's write carries the TTL %v, want %v", row.limit, ttl, row.ttl)
		}
		if row.ttl < 3*time.Second {
			// A settle after the record's two seconds could find it expired, with nothing to write.
			continue
		}
		if !settled(t, budget, row.sid, publication, instance, listenerwire.CatchupSettleRefused) {
			t.Fatalf("the settle under %+v as refused answered no refund", row.limit)
		}
		_, record, ttl := r.written(row.sid)
		if record.Balance != uint64(row.limit.Burst) || len(record.Entries) != 0 || ttl != row.ttl {
			t.Errorf("under %+v the settle wrote the balance %d and %d entries with the TTL %v, want %d, none and %v",
				row.limit, record.Balance, len(record.Entries), ttl, row.limit.Burst, row.ttl)
		}
	}
}

// A record lives two refill times past its last write, and once the stream no longer holds it the
// sender's budget reads full, whatever the service's clock says: at 60 messages a minute and a
// burst of 1, whose record lives 2 seconds, on a clock that does not move, a reservation spends the
// burst and the next is refused; once the record has expired, a reservation is counted from a full
// budget and written conditional on 0, the last sequence of a key that holds nothing. The
// reservation counted after the expiry is the first one's duplicate, and with its entry gone it is
// charged again, under a new instance.
func TestAnExpiredRecordReadsAsAFullBudget(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 60, Burst: 1})
	first := id.New()
	instance := counted(t, budget, senderA, first)
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Fatalf("a reservation past the burst answered %+v, want it limited", reservation)
	}
	spent, _, _ := r.written(senderA)
	r.expired(senderA, spent.Sequence)
	again := counted(t, budget, senderA, first)
	if again == instance {
		t.Errorf("the first reservation's duplicate after its record expired answered the instance %s again, want a new one", again)
	}
	msg, _, _ := r.written(senderA)
	if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); condition != "0" {
		t.Errorf("the reservation after the expiry was written conditional on the last sequence %q, want 0", condition)
	}
	want := []held{{key: keyOf(t, senderA, first), instance: again, open: true}}
	if balance, entries := r.balance(senderA); balance != 0 || !slices.Equal(entries, want) {
		t.Errorf("after the expiry the record holds the balance %d and the entries %+v, want 0 and %+v", balance, entries, want)
	}
}

// A write conditional on a record that expires before it lands is refused, and the writer reads
// the key again, finds no record and writes conditional on 0: at 120 messages a minute and a burst
// of 2, whose record lives 2 seconds, a reservation leaves one message; the next reads that record
// and is held before its write until the stream no longer holds the record, so its write,
// conditional on the record's sequence, is refused; it then reads a full budget and is written
// conditional on 0, the record holding the burst less its one charge and its one entry.
func TestAWriteOnARecordThatExpiresUnderItRetriesOnZero(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 120, Burst: 2})
	counted(t, budget, senderA, id.New())
	expiring, _, _ := r.written(senderA)
	var conditions []uint64
	senderbudget.SetBeforeWrite(budget, func(_ context.Context, sid string, last uint64) {
		conditions = append(conditions, last)
		if sid == senderA && last == expiring.Sequence {
			r.expired(senderA, expiring.Sequence)
		}
	})
	second := id.New()
	instance := counted(t, budget, senderA, second)
	if !slices.Equal(conditions, []uint64{expiring.Sequence, 0}) {
		t.Errorf("the reservation's writes were conditional on the last sequences %v, want %d, refused once that record expired, then 0", conditions, expiring.Sequence)
	}
	msg, _, _ := r.written(senderA)
	if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); condition != "0" {
		t.Errorf("the stored record was written conditional on the last sequence %q, want 0, so the write on %d did not land", condition, expiring.Sequence)
	}
	want := []held{{key: keyOf(t, senderA, second), instance: instance, open: true}}
	if balance, entries := r.balance(senderA); balance != 1 || !slices.Equal(entries, want) {
		t.Errorf("the record holds the balance %d and the entries %+v, want 1 and %+v alone", balance, entries, want)
	}
}

// Open reservations count toward the burst: at one message a minute and a burst of 2, whose refill
// time is two minutes, two reservations left open hold the whole burst, so ninety seconds later,
// when the rate would have refilled one message, a third is still refused, with the wait until the
// oldest open one ages out and the rate refills one message after it: 120 + 60 - 90 seconds.
func TestOpenReservationsCountTowardTheBurst(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 2})
	counted(t, budget, senderA, id.New())
	counted(t, budget, senderA, id.New())
	r.clock.advance(90 * time.Second)
	reservation := reserved(t, budget, senderA, id.New())
	if !reservation.Limited || reservation.RetryAfter != 90*time.Second {
		t.Errorf("a third reservation while two open ones hold the burst answered %+v, want it limited with a retry of 1m30s", reservation)
	}
}

// Refill stops at the burst less the open reservations: at one message a minute and a burst of 3,
// two reservations at one moment leave one message, and the publish of the second is stored, so
// one stays open; two and a half minutes later, before the open one ages out, the rate would refill
// two messages, but the balance fills only to the burst less the one open: two reservations are
// counted and a third is refused.
func TestRefillStopsAtTheBurstLessTheOpenReservations(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 3})
	counted(t, budget, senderA, id.New())
	stored := id.New()
	settled(t, budget, senderA, stored, counted(t, budget, senderA, stored), listenerwire.CatchupSettleStored)
	r.clock.advance(150 * time.Second)
	counted(t, budget, senderA, id.New())
	counted(t, budget, senderA, id.New())
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Errorf("a reservation past the burst less the open ones answered %+v, want it limited", reservation)
	}
	if balance, entries := r.balance(senderA); balance != 0 || len(entries) != 4 {
		t.Errorf("the record holds the balance %d and the entries %+v, want 0 and the four reservations", balance, entries)
	}
}

// An open reservation one refill time old is settled as charged and dropped at the next write: at
// one message a minute and a burst of 2, whose refill time is two minutes, a reservation is left
// open; two minutes later the next reservation's write holds that one alone, with the balance its
// charge left spent; a settle of the aged reservation as refused gives nothing back and writes
// nothing; and the next reservation is refused.
func TestAnOpenReservationOneRefillTimeOldIsChargedAndDropped(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 2})
	aged := id.New()
	agedInstance := counted(t, budget, senderA, aged)
	r.clock.advance(2 * time.Minute)
	next := id.New()
	nextInstance := counted(t, budget, senderA, next)
	want := []held{{key: keyOf(t, senderA, next), instance: nextInstance, open: true}}
	if balance, entries := r.balance(senderA); balance != 0 || !slices.Equal(entries, want) {
		t.Fatalf("the write one refill time after an open reservation holds the balance %d and the entries %+v, want 0 and %+v alone", balance, entries, want)
	}
	before, _, _ := r.written(senderA)
	if settled(t, budget, senderA, aged, agedInstance, listenerwire.CatchupSettleRefused) {
		t.Errorf("the settle of the aged reservation as refused answered a refund")
	}
	if after, _, _ := r.written(senderA); after.Sequence != before.Sequence {
		t.Errorf("the settle of the aged reservation wrote the record at %d, want it left at %d", after.Sequence, before.Sequence)
	}
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Errorf("a reservation after the aged one's charge stayed spent answered %+v, want it limited", reservation)
	}
}

// A duplicate reservation reuses its reservation and instance only within one refill time after
// the reservation was made, and no later write extends that horizon: at one message a minute and a
// burst of 3, whose refill time is three minutes, the reservation of a publication at 0 is reused,
// with its instance and no new charge, at 2m59s, after another publication's write at 2m59s; at 3m
// it is charged again under a new instance.
func TestADuplicateReusesItsInstanceOnlyWithinOneRefillTime(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 3})
	publication := id.New()
	first := counted(t, budget, senderA, publication)
	r.clock.advance(3*time.Minute - time.Second)
	counted(t, budget, senderA, id.New())
	balance, _ := r.balance(senderA)
	if again := counted(t, budget, senderA, publication); again != first {
		t.Errorf("the duplicate within one refill time answered the instance %s, want its reservation's %s", again, first)
	}
	if after, _ := r.balance(senderA); after != balance {
		t.Errorf("the duplicate within one refill time left the balance %d, want it unchanged at %d", after, balance)
	}
	r.clock.advance(time.Second)
	later := counted(t, budget, senderA, publication)
	if later == first {
		t.Errorf("the resend one refill time after the reservation answered its instance %s again, want a new one", first)
	}
	_, entries := r.balance(senderA)
	if !slices.Contains(entries, held{key: keyOf(t, senderA, publication), instance: later, open: true}) || len(entries) != 2 {
		t.Errorf("after the resend the record holds the entries %+v, want the other publication's and the resend's under %s", entries, later)
	}
}

// A duplicate reuses its reservation only once a write of the sender's record, conditional on the
// sequence it read, is stored with the reservation still in it, since the entry it read can be one
// a refund has since removed: at one message a minute and a burst of 1, X is reserved, and between
// the duplicate's read of the record and its decision a test writer settles X as refused, which
// removes X's entry. The duplicate's write on what it read is refused, and it reads again and
// charges X anew: it answers a new instance, the record holds X's entry open under that instance
// alone, and a third publication's reservation is refused. With no writer in between, half a
// refill time after Y is reserved, Y's duplicate answers Y's instance after one write of the
// record, conditional on the sequence it read, which leaves the balance as it was and Y's entry
// marked reused, with the time it was made kept.
func TestADuplicateReusesItsReservationOnlyAfterARewriteCommits(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	limit := senderbudget.Limit{PerMinute: 1, Burst: 1}
	budget, writer := r.budget(limit), r.budget(limit)
	x := id.New()
	removed := counted(t, budget, senderA, x)
	refunds := 0
	senderbudget.SetAfterRead(budget, func(context.Context, string, uint64) {
		if refunds > 0 {
			return
		}
		refunds++
		if !settled(t, writer, senderA, x, removed, listenerwire.CatchupSettleRefused) {
			t.Fatalf("the test writer's settle of X as refused answered no refund")
		}
	})
	again := counted(t, budget, senderA, x)
	if refunds != 1 {
		t.Fatalf("the test writer refunded X %d times before its duplicate answered, want once", refunds)
	}
	if again == removed {
		t.Errorf("the duplicate whose entry a refund removed answered the refunded instance %s, want a new one", removed)
	}
	want := []held{{key: keyOf(t, senderA, x), instance: again, open: true}}
	if balance, entries := r.balance(senderA); balance != 0 || !slices.Equal(entries, want) {
		t.Errorf("after the duplicate the record holds the balance %d and the entries %+v, want 0 and %+v", balance, entries, want)
	}
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Errorf("a third publication's reservation answered %+v, want it limited", reservation)
	}

	senderbudget.SetAfterRead(budget, nil)
	y := id.New()
	instance := counted(t, budget, senderB, y)
	read, before, _ := r.written(senderB)
	r.clock.advance(30 * time.Second)
	if again := counted(t, budget, senderB, y); again != instance {
		t.Errorf("the duplicate with no writer in between answered the instance %s, want its reservation's %s", again, instance)
	}
	msg, after, _ := r.written(senderB)
	if msg.Sequence != read.Sequence+1 {
		t.Errorf("the duplicate left the record at %d, want one write after the %d it read", msg.Sequence, read.Sequence)
	}
	if condition := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); condition != strconv.FormatUint(read.Sequence, 10) {
		t.Errorf("the duplicate's write was conditional on the last sequence %q, want %d, the one it read", condition, read.Sequence)
	}
	marked := slices.Clone(before.Entries)
	marked[0].ReusedMadeMicros, marked[0].OpenMadeMicros = marked[0].OpenMadeMicros, nil
	if after.Balance != before.Balance || !reflect.DeepEqual(after.Entries, marked) {
		t.Errorf("the duplicate's write holds %s, want the balance and the entries of %s with Y's entry marked reused and its made time kept", msg.Data, read.Data)
	}
}

// A reservation whose own write's acknowledgement was lost reuses the entry it then reads only
// after a rewrite on that read commits, as any duplicate does, and once a duplicate has reused
// that entry, its charge stays: at one message a minute and a burst of 1, reservation A of X writes
// the record through a proxy that withholds the stream's acknowledgement, so the write lands at 1
// unconfirmed and A reads the record again. Between that read and A's decision, B, a duplicate of
// X on a budget of its own, reuses the entry A's write stored, which B's write marks reused, and a
// test writer's settle of the instance B answered as refused answers no refund and leaves the entry
// charged. A's rewrite on its read is then refused, and A reads the record again and reuses its
// own entry: it answers its own instance, the one B answered, the record holds X's entry charged
// under it with the balance empty, and a third publication's reservation is refused.
func TestAReservationWhoseOwnEntryADuplicateReusedStaysCharged(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	limit := senderbudget.Limit{PerMinute: 1, Burst: 1}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	conn, err := testnats.AwaitConnectSeed(t, proxy.URL(), "", r.cluster.Operator.Options(t)...)
	if err != nil {
		t.Fatalf("connect the operator through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	through := &bus.Client{Conn: conn}
	budget, err := senderbudget.New(through, bus.JetStreamAPI{Requests: through.APIRequester()}, limit, r.clock.now)
	if err != nil {
		t.Fatalf("make the budget of %+v through the proxy: %v", limit, err)
	}
	duplicate := r.budget(limit)
	lost := proxy.WithholdPublishAck(budgetStream, 1)
	t.Cleanup(lost.Release)
	x := id.New()
	reused := ""
	senderbudget.SetAfterRead(budget, func(_ context.Context, _ string, last uint64) {
		if last != 1 || reused != "" {
			return
		}
		reused = counted(t, duplicate, senderA, x)
		if settled(t, duplicate, senderA, x, reused, listenerwire.CatchupSettleRefused) {
			t.Errorf("the test writer's settle of the reused instance %s as refused answered a refund", reused)
		}
	})
	instance := counted(t, budget, senderA, x)
	if reused == "" {
		t.Fatalf("the reservation never read the record its unconfirmed write stored at 1")
	}
	if instance != reused {
		t.Errorf("the reservation answered the instance %s, want its own %s, which its duplicate reused", instance, reused)
	}
	want := []held{{key: keyOf(t, senderA, x), instance: reused}}
	if balance, entries := r.balance(senderA); balance != 0 || !slices.Equal(entries, want) {
		t.Errorf("after the reservation the record holds the balance %d and the entries %+v, want 0 and %+v", balance, entries, want)
	}
	if reservation := reserved(t, duplicate, senderA, id.New()); !reservation.Limited {
		t.Errorf("a third publication's reservation answered %+v, want it limited", reservation)
	}
}

// A settle whose instance the record does not hold open refunds nothing and writes nothing: at one
// message a minute and a burst of 2, the settle as refused of an open reservation's publication
// under another instance, and of a publication never reserved, each answer no refund and leave
// the record as it was; two minutes later, once the reservation aged out, its own instance's settle
// as refused answers no refund either, its charge stays spent, and of two later reservations the
// second is refused.
func TestASettleOfAnUnknownOrAgedInstanceRefundsNothing(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 2})
	publication := id.New()
	instance := counted(t, budget, senderA, publication)
	before, _, _ := r.written(senderA)
	for _, row := range []struct{ what, publication, instance string }{
		{"its publication under another instance", publication, id.New()},
		{"a publication never reserved", id.New(), instance},
	} {
		if settled(t, budget, senderA, row.publication, row.instance, listenerwire.CatchupSettleRefused) {
			t.Errorf("the settle of %s answered a refund", row.what)
		}
		if after, _, _ := r.written(senderA); after.Sequence != before.Sequence {
			t.Errorf("the settle of %s wrote the record at %d, want it left at %d", row.what, after.Sequence, before.Sequence)
		}
	}
	r.clock.advance(2 * time.Minute)
	if settled(t, budget, senderA, publication, instance, listenerwire.CatchupSettleRefused) {
		t.Errorf("the settle of the reservation one refill time after it was made answered a refund")
	}
	counted(t, budget, senderA, id.New())
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited {
		t.Errorf("the second reservation after the aged one answered %+v, want it limited", reservation)
	}
}

// An empty budget answers unavailable with the reason sender_rate_limited and the wait until it
// holds one message again, and records nothing for the publication: at one message a minute and a
// burst of 1, once a reservation is stored, the endpoint answers the next that, with 60,000 ms, and
// the package answers it Limited with a minute; the stored record is the one written before,
// message and sequence alike.
func TestAnEmptyBudgetAnswersUnavailableAndRecordsNothing(t *testing.T) {
	r := newBudgetRig(t, 1, 1)
	r.start(0)
	s := r.sender(0, senderA)
	publication := id.New()
	s.settle(publication, s.counted(publication), listenerwire.CatchupSettleStored)
	before, _, _ := r.written(senderA)
	if retry := s.limited(id.New()); retry != uint64(time.Minute/time.Millisecond) {
		t.Errorf("the reservation of an empty budget retries after %d ms, want the minute until it holds a message again", retry)
	}
	budget := r.budget(senderbudget.Limit{PerMinute: 1, Burst: 1})
	if reservation := reserved(t, budget, senderA, id.New()); !reservation.Limited || reservation.RetryAfter != time.Minute || reservation.Counted || reservation.Instance != "" {
		t.Errorf("the package's reservation of an empty budget answered %+v, want it limited with a retry of 1m0s and no instance", reservation)
	}
	after, _, _ := r.written(senderA)
	if after.Sequence != before.Sequence || !bytes.Equal(after.Data, before.Data) {
		t.Errorf("the refused reservations left the record %s at %d, want %s at %d", after.Data, after.Sequence, before.Data, before.Sequence)
	}
}

// A record's entry holds the digest of its reservation key, never the publication id: the record
// a reservation writes holds the digest listenerwire.CatchupBudgetKeyDigest builds of the sender
// and the publication id, and its bytes do not hold the publication id.
func TestARecordEntryHoldsTheKeyDigestAndNoPublicationID(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 60, Burst: 2})
	publication := id.New()
	instance := counted(t, budget, senderA, publication)
	msg, record, _ := r.written(senderA)
	if bytes.Contains(msg.Data, []byte(publication)) {
		t.Errorf("the budget record %s holds the publication id %s", msg.Data, publication)
	}
	key := keyOf(t, senderA, publication)
	if len(record.Entries) != 1 || record.Entries[0].KeyDigest != key || record.Entries[0].Instance != instance {
		t.Errorf("the budget record holds the entries %+v, want the key digest %s under %s", record.Entries, key, instance)
	}
}

// The effective burst is at most 2,000: New refuses a burst of 2,001, and a rate of 2,001 a minute
// with its burst 2,001, naming both settings and saying to set a burst of 2,000 or less; it takes
// a burst of 2,000 at the rate's largest, 60,000 a minute.
func TestNewRefusesAnEffectiveBurstAbove2000(t *testing.T) {
	for _, limit := range []senderbudget.Limit{{PerMinute: 60, Burst: 2001}, {PerMinute: 2001, Burst: 2001}} {
		_, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil)
		if err == nil {
			t.Errorf("New(%+v) made a budget, want a refusal", limit)
			continue
		}
		for _, named := range []string{bus.SenderMessagesPerMinuteEnvVar, bus.SenderMessageBurstEnvVar, "set a burst of 2000 or less"} {
			if !strings.Contains(err.Error(), named) {
				t.Errorf("New(%+v) refused with %q, which does not say %q", limit, err, named)
			}
		}
	}
	for _, limit := range []senderbudget.Limit{{PerMinute: 60000, Burst: 2000}, {PerMinute: 2000, Burst: 2000}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err != nil {
			t.Errorf("New(%+v): %v, want a budget", limit, err)
		}
	}
}
