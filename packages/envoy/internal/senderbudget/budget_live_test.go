//go:build natslive

package senderbudget_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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
)

// budgetStream is the stream of envoy_sender_budget.
const budgetStream = "KV_" + topology.SenderBudgetBucket

// testClock is a clock every replica of a rig reads, which only the test moves, so no budget
// refills between two charges unless the test says so. A replica in a process of its own reads it
// from file (budgetRig.startProcess), which advance writes again once it is set.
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
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        []string{senderA, senderB},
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
	return r.budgetOn(limit, r.clock.now)
}

// budgetOn is budget on the clock now.
func (r *budgetRig) budgetOn(limit senderbudget.Limit, now func() time.Time) *senderbudget.Budget {
	r.t.Helper()
	budget, err := senderbudget.New(r.client, bus.JetStreamAPI{Requests: r.client.APIRequester()}, limit, now)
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
// when the key holds none, with the per-message TTL the message carries (ttlOf).
func (r *budgetRig) written(sid string) (*jetstream.RawStreamMsg, listenerwire.CatchupBudgetRecord, time.Duration) {
	r.t.Helper()
	msg, ok := r.stored(sid)
	if !ok {
		r.t.Fatalf("the bucket holds no budget record of %s", sid)
	}
	return msg, r.decode(sid, msg), ttlOf(r.t, msg.Header)
}

// ttlOf is the per-message TTL header carries, read as the stream reads Nats-TTL: a Go duration or a
// whole number of seconds (nats-server v2.15.4 stream.go, parseMessageTTL), and 0 for none.
func ttlOf(t *testing.T, header natsgo.Header) time.Duration {
	t.Helper()
	value := header.Get(jetstream.MsgTTLHeader)
	if value == "" {
		return 0
	}
	if ttl, err := time.ParseDuration(value); err == nil {
		return ttl
	}
	seconds, err := strconv.ParseUint(value, 10, 63)
	if err != nil {
		t.Fatalf("a write carries the TTL %q, which the stream does not read", value)
	}
	return time.Duration(seconds) * time.Second
}

// condition is the last sequence the write of msg was conditional on.
func condition(msg *jetstream.RawStreamMsg) string {
	return msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader)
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

// balance is the balance of sid's record, failing the test when the key holds no record.
func (r *budgetRig) balance(sid string) uint64 {
	r.t.Helper()
	record, ok := r.record(sid)
	if !ok {
		r.t.Fatalf("the bucket holds no budget record of %s", sid)
	}
	return record.Balance
}

// sender is one context of a sending session, connected through the session account as a native
// library connects, which sends its context's charge requests through the session account's import.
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

// subject is the context's charge subject.
func (s *sender) subject() string {
	s.t.Helper()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCharge), s.sid, s.ctx)
	if err != nil {
		s.t.Fatalf("the charge subject: %v", err)
	}
	return subject
}

// chargeBody sends body as a charge and returns the answer, which must name requestID.
func (s *sender) chargeBody(requestID string, body []byte) listenerwire.CatchupChargeAnswer {
	s.t.Helper()
	msg, err := s.conn.RequestWithContext(testnats.Context(s.t), s.subject(), body)
	if err != nil {
		s.t.Fatalf("send a charge request: %v", err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupChargeAnswer](msg.Data)
	if err != nil || answer.RequestID != requestID {
		s.t.Fatalf("the charge %s was answered %q (%v)", requestID, msg.Data, err)
	}
	return answer
}

// charge charges a message of source and returns the answer.
func (s *sender) charge(source string) listenerwire.CatchupChargeAnswer {
	s.t.Helper()
	request := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: source}
	return s.chargeBody(request.RequestID, encode(s.t, request))
}

// counted charges a message from an agent and fails the test unless the charge is counted.
func (s *sender) counted() {
	s.t.Helper()
	if answer := s.charge(senderbudget.AgentSource); answer.Result == nil || !answer.Result.Counted {
		s.t.Fatalf("the charge of %s was answered %s, want it counted", s.sid, encode(s.t, answer))
	}
}

// limited charges a message from an agent, fails the test unless the charge is refused unavailable
// with the reason sender_rate_limited and a retry, and returns the retry.
func (s *sender) limited() uint64 {
	s.t.Helper()
	answer := s.charge(senderbudget.AgentSource)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		answer.Refusal.Reason != listenerwire.CatchupReasonSenderRateLimited || answer.Refusal.RetryAfterMs == nil {
		s.t.Fatalf("the charge of %s was answered %s, want unavailable, sender_rate_limited, with a retry", s.sid, encode(s.t, answer))
	}
	return *answer.Refusal.RetryAfterMs
}

func encode[T listenerwire.CatchupWireType](t *testing.T, v T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return body
}

// charged charges sid on budget for a message from an agent, failing the test on an error.
func charged(t *testing.T, budget *senderbudget.Budget, sid string) senderbudget.Charge {
	t.Helper()
	charge, err := budget.Charge(testnats.Context(t), sid, senderbudget.AgentSource)
	if err != nil {
		t.Fatalf("charge %s: %v", sid, err)
	}
	return charge
}

// counted charges sid on budget for a message from an agent and fails the test unless the charge
// is counted.
func counted(t *testing.T, budget *senderbudget.Budget, sid string) {
	t.Helper()
	if charge := charged(t, budget, sid); !charge.Counted {
		t.Fatalf("the charge of %s answered %+v, want it counted", sid, charge)
	}
}

// sharedBurst is the burst of TestChargesShareOneBudgetAcrossTwoReplicas: enough charges that the
// queue group, which hands each request to one replica of its choosing, hands some to each replica.
const sharedBurst = 24

// Charges through two catch-up replicas draw on one budget record of their sender: at a rate of
// one message a minute and a burst of sharedBurst, on a clock that does not move, that many charges
// sent alternately through clients on each replica's server are counted, both replicas writing the
// one record, and the next is refused unavailable, sender_rate_limited, through either, with the
// minute until the budget holds a message again. Two budgets of their own would count up to twice
// the burst.
func TestChargesShareOneBudgetAcrossTwoReplicas(t *testing.T) {
	r := newBudgetRig(t, 1, sharedBurst)
	replicas := []*replica{r.start(0), r.start(1)}
	senders := []*sender{r.sender(0, senderA), r.sender(1, senderA)}
	writes := make([]int, len(replicas))
	for i := range sharedBurst {
		senders[i%2].counted()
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
			if retry := s.limited(); retry != uint64(time.Minute/time.Millisecond) {
				t.Errorf("a charge past the burst retries after %d ms, want the minute until the budget holds a message again", retry)
			}
		}
	}
	if balance := r.balance(senderA); balance != 0 {
		t.Errorf("the budget record holds the balance %d, want 0", balance)
	}
}

// A restart reads the sender's balance and refill time and never refills: a replica spends a burst
// of three at one message a minute and is stopped; a replica started after it in a process of its
// own, which holds nothing the first held in memory, refuses the sender's next charge
// sender_rate_limited, and, a minute later on the clock, counts the one message the stored refill
// time owes, and no more.
func TestARestartDoesNotRefill(t *testing.T) {
	r := newBudgetRig(t, 1, 3)
	first := r.start(0)
	s := r.sender(0, senderA)
	for range 3 {
		s.counted()
	}
	stop, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := first.service.Stop(stop); err != nil {
		t.Fatalf("stop the first replica: %v", err)
	}
	r.startProcess(1)
	restarted := r.sender(1, senderA)
	restarted.limited()
	r.clock.advance(time.Minute)
	restarted.counted()
	restarted.limited()
}

// A zero rate needs no charge: under a rate of 0 with no burst set, each of a sender's 9 sends is
// answered uncounted, and the budget bucket holds no record of the sender.
func TestAZeroRateNeedsNoCharge(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	r.env = []string{bus.SenderMessagesPerMinuteEnvVar + "=0"}
	r.start(0)
	s := r.sender(0, senderA)
	for n := range 9 {
		if answer := s.charge(senderbudget.AgentSource); answer.Result == nil || answer.Result.Counted {
			t.Fatalf("send %d under a rate of 0 was answered %s, want it uncounted", n+1, encode(t, answer))
		}
	}
	if record, ok := r.record(senderA); ok {
		t.Errorf("under a rate of 0 the bucket holds the budget record %+v, want none", record)
	}
}

// The burst bounds back-to-back charges, and the rate refills them: at sixty messages a minute and
// a burst of five, five charges at one moment are counted and a sixth is refused
// sender_rate_limited with the second until the budget holds a message again; a second later one
// more is counted. A refill keeps the part of an interval it leaves over: a second and a half after
// that one more is counted and the next waits the other half second, and a second and a half later
// again two are counted and the next waits a whole second. Ten minutes later the budget holds the
// burst and no more.
func TestTheBurstBoundsBackToBackCharges(t *testing.T) {
	r := newBudgetRig(t, 60, 5)
	r.start(0)
	s := r.sender(0, senderA)
	for range 5 {
		s.counted()
	}
	if retry := s.limited(); retry != 1000 {
		t.Errorf("the sixth charge retries after %d ms, want 1000", retry)
	}
	r.clock.advance(time.Second)
	s.counted()
	s.limited()
	r.clock.advance(1500 * time.Millisecond)
	s.counted()
	if retry := s.limited(); retry != 500 {
		t.Errorf("once a second and a half refilled one message, the charge after it retries after %d ms, want the other 500", retry)
	}
	r.clock.advance(1500 * time.Millisecond)
	s.counted()
	s.counted()
	if retry := s.limited(); retry != 1000 {
		t.Errorf("once another second and a half refilled two messages, the charge after them retries after %d ms, want 1000", retry)
	}
	r.clock.advance(10 * time.Minute)
	for range 5 {
		s.counted()
	}
	s.limited()
}

// The scope is the package's: a message with no sender, and one whose source is not agent, is not
// counted and charges nothing, both through the package and through catch-up's charge endpoint,
// which takes the source from the request. With a burst of one, those charges leave no key in the
// bucket, and the sender's next charge from an agent is still counted.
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
		charge, err := budget.Charge(testnats.Context(t), row.sender, row.source)
		if err != nil || charge.Counted || charge.Limited {
			t.Errorf("the package's charge of %s answered %+v (%v), want it uncounted", row.what, charge, err)
		}
	}
	s := r.sender(0, senderA)
	for _, source := range []string{"dispatch", "envoy", "human"} {
		if answer := s.charge(source); answer.Result == nil || answer.Result.Counted {
			t.Errorf("the endpoint's charge of a message from %s was answered %s, want it uncounted", source, encode(t, answer))
		}
	}
	if keys := r.keys(); len(keys) != 0 {
		t.Errorf("the uncounted charges left the keys %v, want none", keys)
	}
	s.counted()
}

// The endpoint charges the session its request subject names, never one the body names: a charge
// through session A's context whose body names session B in fields no request has charges A's
// record and leaves B with none.
func TestAChargeChargesTheSessionOfItsSubject(t *testing.T) {
	r := newBudgetRig(t, 1, 2)
	r.start(0)
	s := r.sender(0, senderA)
	request := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: senderbudget.AgentSource}
	var body map[string]any
	if err := json.Unmarshal(encode(t, request), &body); err != nil {
		t.Fatalf("read the charge as an object: %v", err)
	}
	body["session_id"], body["sender"], body["source_session"] = senderB, senderB, senderB
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the charge naming another session: %v", err)
	}
	answer := s.chargeBody(request.RequestID, raw)
	if answer.Result == nil || !answer.Result.Counted {
		t.Fatalf("the charge naming another session in its body was answered %s, want it counted", encode(t, answer))
	}
	if balance := r.balance(senderA); balance != 1 {
		t.Errorf("the subject's session holds the balance %d, want 1", balance)
	}
	if record, ok := r.record(senderB); ok {
		t.Errorf("the session the body names holds the budget record %+v, want none", record)
	}
}

// Each charge call takes one token, a retry among them: at a burst of 4, a charge whose answer
// reaches nobody leaves 3 messages; the same request sent again is counted and leaves 2, and a
// retry under a request id of its own is counted and leaves 1, each by one write of the record.
func TestARetryAfterALostAnswerTakesASecondToken(t *testing.T) {
	r := newBudgetRig(t, 1, 4)
	r.start(0)
	s := r.sender(0, senderA)
	lost := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: senderbudget.AgentSource}
	if err := s.conn.PublishRequest(s.subject(), s.conn.NewInbox(), encode(t, lost)); err != nil {
		t.Fatalf("send the charge whose answer is lost: %v", err)
	}
	testwait.Until(t, "the charge whose answer is lost to be written", func() (listenerwire.CatchupBudgetRecord, bool) { return r.record(senderA) })
	if balance := r.balance(senderA); balance != 3 {
		t.Fatalf("the charge whose answer is lost left the balance %d, want 3", balance)
	}
	again := lost
	again.RequestID = id.New()
	for i, retry := range []listenerwire.CatchupChargeRequest{lost, again} {
		if answer := s.chargeBody(retry.RequestID, encode(t, retry)); answer.Result == nil || !answer.Result.Counted {
			t.Fatalf("retry %d of the charge was answered %s, want it counted", i+1, encode(t, answer))
		}
		msg, record, _ := r.written(senderA)
		if want := uint64(2 - i); record.Balance != want || msg.Sequence != uint64(i+2) {
			t.Fatalf("retry %d of the charge left the balance %d at %d, want %d at %d", i+1, record.Balance, msg.Sequence, want, i+2)
		}
	}
}

// Every write of a sender's record carries a per-message TTL of one refill time, the time an empty
// budget takes to refill to the burst, rounded up to whole seconds and at least 1: at 7 messages a
// minute and a burst of 2, 120/7 seconds, about 17.14, so 18, on the write of a key that holds no
// record and on the one after it; at 120 messages a minute and a burst of 1, half a second, so 1.
func TestEveryWriteOfARecordCarriesTheTTLOfOneRefillTime(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	operator := r.cluster.Connect(t, 0, r.cluster.Operator)
	for _, row := range []struct {
		sid   string
		limit senderbudget.Limit
		ttl   time.Duration
	}{
		{senderA, senderbudget.Limit{PerMinute: 7, Burst: 2}, 18 * time.Second},
		{senderB, senderbudget.Limit{PerMinute: 120, Burst: 1}, time.Second},
	} {
		writes, err := operator.SubscribeSync(keySubject(row.sid))
		if err != nil {
			t.Fatalf("subscribe to the budget key of %s: %v", row.sid, err)
		}
		if err := operator.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the operator's subscription: %v", err)
		}
		budget := r.budget(row.limit)
		for n := range row.limit.Burst {
			counted(t, budget, row.sid)
			write, err := writes.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatalf("read write %d of the budget of %s: %v", n+1, row.sid, err)
			}
			if ttl := ttlOf(t, write.Header); ttl != row.ttl {
				t.Errorf("under %+v write %d carries the TTL %v, want %v", row.limit, n+1, ttl, row.ttl)
			}
		}
	}
}

// A record lives one refill time past its last write, and once the stream no longer holds it the
// sender's budget reads full, whatever the service's clock says: at 15 messages a minute and a
// burst of 1, whose record lives 4 seconds, on a clock that does not move, a charge spends the
// burst and the next is refused; once the record has expired, a charge is counted from a full
// budget and written conditional on 0, the last sequence of a key that holds nothing.
func TestAnExpiredRecordReadsAsAFullBudget(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 15, Burst: 1})
	counted(t, budget, senderA)
	if charge := charged(t, budget, senderA); !charge.Limited {
		t.Fatalf("a charge past the burst answered %+v, want it limited", charge)
	}
	spent, _, _ := r.written(senderA)
	r.expired(senderA, spent.Sequence)
	counted(t, budget, senderA)
	msg, record, _ := r.written(senderA)
	if condition(msg) != "0" || record.Balance != 0 {
		t.Errorf("the charge after the expiry was written conditional on %q with the balance %d, want 0 and 0", condition(msg), record.Balance)
	}
}

// A write conditional on a record that expires before it lands is refused, and the writer reads
// the key again, finds no record and writes conditional on 0: at 30 messages a minute and a burst
// of 2, whose record lives 4 seconds, a charge leaves one message; the next reads that record and
// is held before its write until the stream no longer holds the record, so its write, conditional
// on the record's sequence, is refused; it then reads a full budget and is written conditional on
// 0, the record holding the burst less that one charge.
func TestAWriteOnARecordThatExpiresUnderItRetriesOnZero(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	budget := r.budget(senderbudget.Limit{PerMinute: 30, Burst: 2})
	counted(t, budget, senderA)
	expiring, _, _ := r.written(senderA)
	var conditions []uint64
	senderbudget.SetBeforeWrite(budget, func(_ context.Context, sid string, last uint64) {
		conditions = append(conditions, last)
		if sid == senderA && last == expiring.Sequence {
			r.expired(senderA, expiring.Sequence)
		}
	})
	counted(t, budget, senderA)
	if !slices.Equal(conditions, []uint64{expiring.Sequence, 0}) {
		t.Errorf("the charge's writes were conditional on the last sequences %v, want %d, refused once that record expired, then 0", conditions, expiring.Sequence)
	}
	msg, record, _ := r.written(senderA)
	if condition(msg) != "0" || record.Balance != 1 {
		t.Errorf("the stored record was written conditional on %q with the balance %d, want 0 and 1, so the write on %d did not land", condition(msg), record.Balance, expiring.Sequence)
	}
}

// An empty budget answers unavailable with the reason sender_rate_limited and the wait until it
// holds one message again, in milliseconds rounded up, and writes nothing: at 7 messages a minute
// and a burst of 2, which gain a message every 60/7 seconds, about 8,571.43 ms, two charges spend the
// burst; at that moment on the clock the endpoint answers the next that, with 8,572 ms, and the
// package answers it Limited with the interval itself. A millisecond before the answered wait ends
// the endpoint still answers that, with the 1 ms left, and the stored record is the one written
// before the refusals, message and sequence alike. At the wait's end the next charge is counted,
// written on that record.
func TestAnEmptyBudgetAnswersUnavailableAndRecordsNothing(t *testing.T) {
	const interval = time.Minute / 7
	r := newBudgetRig(t, 7, 2)
	r.start(0)
	s := r.sender(0, senderA)
	s.counted()
	s.counted()
	before, _, _ := r.written(senderA)
	retry := s.limited()
	if retry != 8572 {
		t.Errorf("the charge of an empty budget retries after %d ms, want 8572, the %v until it holds a message again rounded up", retry, interval)
	}
	budget := r.budget(senderbudget.Limit{PerMinute: 7, Burst: 2})
	if charge := charged(t, budget, senderA); !charge.Limited || charge.RetryAfter != interval || charge.Counted {
		t.Errorf("the package's charge of an empty budget answered %+v, want it limited with a retry of %v", charge, interval)
	}
	r.clock.advance(time.Duration(retry-1) * time.Millisecond)
	if left := s.limited(); left != 1 {
		t.Errorf("a charge 1 ms before the answered wait ends retries after %d ms, want 1", left)
	}
	after, _, _ := r.written(senderA)
	if after.Sequence != before.Sequence || !bytes.Equal(after.Data, before.Data) {
		t.Errorf("the refused charges left the record %s at %d, want %s at %d", after.Data, after.Sequence, before.Data, before.Sequence)
	}
	r.clock.advance(time.Millisecond)
	s.counted()
	if msg, _, _ := r.written(senderA); condition(msg) != strconv.FormatUint(before.Sequence, 10) {
		t.Errorf("the charge after the answered wait was written conditional on %q, want %d, the record the refused charges left", condition(msg), before.Sequence)
	}
}

// A balance above the burst, written under a larger one, comes down to the burst: at one message a
// minute, a charge under a burst of 6 leaves 5 messages; one under a burst of 4 at the same moment
// leaves 3; and one under a burst of 2 half an interval later, when no message has refilled, leaves 1.
func TestABalanceAboveALoweredBurstComesDownToIt(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	for _, step := range []struct {
		later time.Duration
		burst int
		left  uint64
	}{{0, 6, 5}, {0, 4, 3}, {30 * time.Second, 2, 1}} {
		r.clock.advance(step.later)
		counted(t, r.budget(senderbudget.Limit{PerMinute: 1, Burst: step.burst}), senderA)
		if balance := r.balance(senderA); balance != step.left {
			t.Fatalf("a charge under a burst of %d, %v after the last, left the balance %d, want %d", step.burst, step.later, balance, step.left)
		}
	}
}

// A charge on a clock behind the record's time takes its message and leaves that time as it is:
// at one message a minute and a burst of 3, a replica's charge writes the record at t with 2
// messages; a charge on a replica whose clock is 5 minutes behind t is counted and leaves 1 at the
// same t; and the first replica's next charge, half an interval after t, finds no refill: it leaves
// 0 at t, and the charge after it is refused for the other half. Each of the three writes, made at,
// before and after t on its own clock, carries a TTL of one refill time, 3 minutes.
func TestAChargeOnAClockBehindKeepsTheRecordsTime(t *testing.T) {
	r := newBudgetRig(t, 0, 0)
	limit := senderbudget.Limit{PerMinute: 1, Burst: 3}
	first := r.budget(limit)
	behind := r.budgetOn(limit, func() time.Time { return r.clock.now().Add(-5 * time.Minute) })
	at := uint64(r.clock.now().UnixMicro())
	requireRecord := func(what string, balance uint64) {
		t.Helper()
		if _, record, ttl := r.written(senderA); record != (listenerwire.CatchupBudgetRecord{Balance: balance, RefilledMicros: at}) || ttl != 3*time.Minute {
			t.Fatalf("%s left the record %+v with the TTL %v, want the balance %d at %d with 3m0s", what, record, ttl, balance, at)
		}
	}
	counted(t, first, senderA)
	requireRecord("the first replica's charge", 2)
	counted(t, behind, senderA)
	requireRecord("the charge on the clock 5 minutes behind", 1)
	r.clock.advance(30 * time.Second)
	counted(t, first, senderA)
	requireRecord("the first replica's charge half an interval after the record's time", 0)
	if charge := charged(t, first, senderA); !charge.Limited || charge.RetryAfter != 30*time.Second {
		t.Errorf("the charge of the empty budget answered %+v, want it limited with a retry of 30s", charge)
	}
}

// A refill time is at most 1,000,000,000 seconds, and nothing is clamped: at 4 messages a minute New
// takes a burst of 66,666,666, which refills in 999,999,990 seconds, and refuses one of 66,666,667,
// which takes 1,000,000,005, naming ENVOY_SENDER_MESSAGE_BURST, as it refuses a burst whose refill
// time passes an int64 of seconds. A burst of 2,001 is no bound at any rate.
func TestNewRefusesARefillTimeAboveABillionSeconds(t *testing.T) {
	for _, limit := range []senderbudget.Limit{{PerMinute: 4, Burst: 66666667}, {PerMinute: 1, Burst: math.MaxInt}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err == nil || !strings.Contains(err.Error(), bus.SenderMessageBurstEnvVar) {
			t.Errorf("New(%+v) answered %v, want a refusal naming %s", limit, err, bus.SenderMessageBurstEnvVar)
		}
	}
	for _, limit := range []senderbudget.Limit{{PerMinute: 4, Burst: 66666666}, {PerMinute: 4, Burst: 2001}, {PerMinute: 2001, Burst: 2001}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err != nil {
			t.Errorf("New(%+v): %v, want a budget", limit, err)
		}
	}
}
