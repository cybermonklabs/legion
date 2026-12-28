package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stepFExpiredTTL = "3s"

// stepFPastReceiptWindow is an age an hour past the receipt window, so a position or recovery that
// old can no longer be proved from receipts.
const stepFPastReceiptWindow = contracts.GitHubCIReceiptTTL + time.Hour

type stepFRig struct {
	*repairRig
	sha    string
	origin time.Time
	floor  uint64
	epoch  int64
	lost   []uint64
}

func newStepFRig(t *testing.T, anchorTTL string, retainedPush ...bool) *stepFRig {
	t.Helper()
	r := &stepFRig{repairRig: newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true}), sha: repairSHA(121)}
	r.openHead(121, r.sha)
	if len(retainedPush) > 0 && retainedPush[0] {
		r.publish(stepFPush("step-f-retained-older-than-checkpoint"))
	}
	_, stop := r.start()
	r.awaitBound()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	anchor := ciEnvelope(contracts.GithubStatusKind, "step-f-checkpoint", receiptStatusBody(repairSHA(120), "anchor", "success", at))
	anchor.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.success")
	r.floor = publishTTLRaw(t, r.repairRig, anchor, anchorTTL)
	r.awaitAckFloor(r.floor)
	stream := r.stream()
	p, ok := r.ciRig.position()
	if !ok || p.epoch != stream.Epoch || p.lastApplied != int64(r.floor) {
		t.Fatalf("real committed checkpoint: got %+v, want epoch %d seq %d", p, stream.Epoch, r.floor)
	}
	r.epoch = p.epoch
	r.origin = at
	stop()
	return r
}

func (r *stepFRig) stream() bus.NotificationStreamState {
	r.t.Helper()
	state, err := r.publisher.Bus.NotificationStreamInfo(r.t.Context())
	if err != nil || state.Now.IsZero() || state.Epoch == 0 {
		r.t.Fatalf("read stock broker position: %+v, %v", state, err)
	}
	return state
}

func (r *stepFRig) miss(kind, guid, body string) contracts.Envelope {
	r.t.Helper()
	raw := ciEnvelope(kind, guid, body)
	if kind == contracts.GithubStatusKind {
		raw.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.failure")
	}
	seq := publishTTLRaw(r.t, r.repairRig, raw, stepFExpiredTTL)
	r.lost = append(r.lost, seq)
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		r.t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptFor(contracts.GithubEnvelopeInput{
		Event: kind, Delivery: guid, Body: fields, EventID: raw.EventID, TraceID: raw.TraceID,
	}, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	return receipt
}

func (r *stepFRig) receipt(msg contracts.Envelope) uint64 {
	r.t.Helper()
	return publishTTLItem(r.t, r.repairRig, msg, msg.DedupeKey, contracts.GitHubCIReceiptTTL.String())
}

func (r *stepFRig) expire(prefix bool) bus.NotificationStreamState {
	r.t.Helper()
	r.waitExpired()
	state := r.stream()
	lastLost := r.lost[len(r.lost)-1]
	if state.Epoch != r.epoch || (prefix && state.FirstSeq <= lastLost) || (!prefix && state.FirstSeq > r.floor+1) {
		r.t.Fatalf("real prefix proof=%t: checkpoint %d/%d, last expired copy %d, stream %+v", prefix, r.epoch, r.floor, lastLost, state)
	}
	return state
}

func (r *stepFRig) waitExpired() {
	r.t.Helper()
	if len(r.lost) == 0 {
		r.t.Fatal("no missed copies published")
	}
	for _, seq := range r.lost {
		testwait.Until(r.t, fmt.Sprintf("stock NATS to expire copy %d", seq), func() (error, bool) {
			_, err := r.js.GetMsg(bus.Stream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
	}
}

func (r *stepFRig) debts() (held, answered int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `select count(*), count(*) filter (where answered_through >= raw_seq)
		from ci_receipt_debts where repo = $1 and head_sha = $2`, repairRepo, r.sha).Scan(&held, &answered); err != nil {
		r.t.Fatal(err)
	}
	return held, answered
}

func (r *stepFRig) unknown(reason string) bool {
	if reason == "receipt_window_incomplete" {
		return r.coverageAlarms() != 0
	}
	for _, line := range strings.Split(r.stepLogs.String()+r.logs.String(), "\n") {
		if strings.Contains(line, "dispatch ci loss recovery: unknown") && strings.Contains(line, reason) {
			return true
		}
	}
	return false
}

func (r *stepFRig) coverageAlarms() int {
	count := 0
	for _, line := range strings.Split(r.stepLogs.String()+r.logs.String(), "\n") {
		var entry struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Level == "ERROR" &&
			entry.Message == "dispatch ci intake: messages left the stream before Dispatch read them" &&
			entry.Reason == "receipt_window_incomplete" {
			count++
		}
	}
	return count
}

func (r *stepFRig) missedRun(id int64, guid string) contracts.Envelope {
	r.t.Helper()
	run := runSeed{id: id, suite: 70001, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	r.set(runRead(id), http.StatusOK, run.json())
	return r.miss(contracts.GithubCheckRun, guid, run.delivery("completed"))
}

func TestDedicatedCICopyOutageReadsEachMissedObjectOnce(t *testing.T) {
	t.Parallel()
	r := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour})
	if err := bustest.ProvisionCIEvidence(r.js, 1); err != nil {
		t.Fatal(err)
	}
	r.publisher.RawStream = cievidence.CopiesStream
	sha := repairSHA(121)
	r.openHead(121, sha)
	const prior, missed = 71000, 71001
	at := time.Now().UTC().Truncate(time.Second)
	connect := func(name string) (*bus.Client, error) { return bus.Connect([]string{r.url}, bus.WithName(name)) }
	start := func() func() {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		stop, err := StartDedicatedCIIntake(ctx, connect, r.pool, storetest.RawLeases(t, r.pool), nil, CIWindow{})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		shutdown := func() { cancel(); stop() }
		t.Cleanup(shutdown)
		return shutdown
	}
	put := func(item contracts.Envelope, expected string) *natsgo.PubAck {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := r.js.Publish(item.Topic, data)
		if err != nil || ack.Stream != expected {
			t.Fatalf("publish %s: %+v, %v", item.Topic, ack, err)
		}
		return ack
	}
	copies := func(eventID string, objectID int64) (contracts.GithubEnvelopeInput, contracts.Envelope, uint64) {
		t.Helper()
		seed := runSeed{id: objectID, suite: 70001, sha: sha, status: "completed", conclusion: "success", at: at}
		body := seed.delivery("completed")
		input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: eventID, EventID: eventID, TraceID: eventID}
		if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
			t.Fatal(err)
		}
		item, ok := contracts.GithubCICopy(input, []byte(body))
		if !ok {
			t.Fatal("reserve a copy: the signed event fixture did not yield one")
		}
		item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
		return input, item, put(item, cievidence.CopiesStream).Sequence
	}
	awaitFloor := func(stream, durable string, seq uint64) {
		t.Helper()
		if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
			info, err := r.js.ConsumerInfo(stream, durable)
			return err == nil && info.AckFloor.Stream >= seq
		}) {
			info, err := r.js.ConsumerInfo(stream, durable)
			t.Fatalf("%s.%s did not acknowledge %d: %+v, %v\n%s", stream, durable, seq, info, err, r.logs.String())
		}
	}
	stop := start()
	_, _, floor := copies("last-applied-before-outage", prior)
	awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	stop()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := bus.StreamEpoch(stream.Created)
	var lastCopy, lastReceipt uint64
	for _, delivery := range []string{"missed-before-reconnect", "missed-before-reconnect-redelivery"} {
		input, raw, seq := copies(delivery, missed)
		lastCopy = seq
		item, err := contracts.GitHubCIReceiptFirstForCopy(input, seq, epoch)
		if err != nil {
			t.Fatal(err)
		}
		lastReceipt = put(contracts.GitHubCIReceiptForDispatch(raw, item), cievidence.ReceiptsStream).Sequence
	}
	seed := runSeed{id: missed, suite: 70001, sha: sha, status: "completed", conclusion: "success", at: at}
	r.set(runRead(missed), http.StatusOK, seed.json())
	// Shorten the real broker's age limit rather than waiting twelve hours.
	config := stream.Config
	config.MaxAge, config.Duplicates = time.Second, time.Second
	if _, err := r.js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the real copy age limit to expire the unread prefix", func() bool {
		info, err := r.js.StreamInfo(cievidence.CopiesStream)
		return err == nil && info.State.FirstSeq > lastCopy && bus.StreamEpoch(info.Created) == epoch
	})
	config.MaxAge, config.Duplicates = 72*time.Hour, time.Minute
	if _, err := r.js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	// The copy lane proves the loss from its own durable: the copy after the outage is delivered
	// with the stream sequences of the expired copies passed over.
	_, _, after := copies("after-the-outage", prior+2)
	if got := r.paths(); len(got) != 0 {
		t.Fatalf("stopped intake spent a read: %v", got)
	}
	stop = start()
	defer stop()
	awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, lastReceipt)
	awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, after)
	runRepair := func() {
		r.clock.set(time.Now().UTC())
		r.step.Run(t.Context(), time.Now().Add(5*time.Second))
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		runRepair()
		return len(r.paths()) > 0
	}) {
		var receipts, ranges int
		err := r.pool.QueryRow(t.Context(), `select (select count(*) from ci_receipt_debts),
			(select count(*) from ci_loss_recovery)`).Scan(&receipts, &ranges)
		t.Fatalf("receipt-backed recovery read nothing: receipt rows=%d, loss ranges=%d, query=%v\n%s\n%s",
			receipts, ranges, err, r.logs.String(), r.stepLogs.String())
	}
	answer, err := r.js.GetLastMsg(bus.Stream, contracts.GithubCIRepairSubject("octo-org", "octo-repo"))
	if err != nil {
		t.Fatalf("repair must publish on the notification stream: %v", err)
	}
	awaitFloor(bus.Stream, bus.DispatchCINotificationsDurable, answer.Sequence)
	var answered int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where raw_stream=$1
		and stream_epoch=$2 and head_sha=$3 and answered_through >= raw_seq`, cievidence.CopiesStream, epoch, sha).Scan(&answered); err != nil || answered != 2 {
		t.Fatalf("the notification repair should settle both receipts: %d, %v", answered, err)
	}
	for range 3 {
		runRepair()
	}
	if got := r.paths(); !slices.Equal(got, []string{runRead(missed)}) {
		t.Fatalf("two retained receipts for the same lost object made reads %v, want one %s", got, runRead(missed))
	}
}

type copyRepairRig struct {
	*repairRig
	sha string
	at  time.Time
}

func newCopyRepairRig(t *testing.T, number int) *copyRepairRig {
	t.Helper()
	r := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour})
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)
	r.publisher.RawStream = cievidence.CopiesStream
	c := &copyRepairRig{repairRig: r, sha: repairSHA(number), at: time.Now().UTC().Truncate(time.Second)}
	r.openHead(number, c.sha)
	return c
}

func (c *copyRepairRig) start() func() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(c.t.Context())
	connect := func(name string) (*bus.Client, error) { return bus.Connect([]string{c.url}, bus.WithName(name)) }
	stop, err := StartDedicatedCIIntake(ctx, connect, c.pool, storetest.RawLeases(c.t, c.pool), nil, CIWindow{})
	if err != nil {
		cancel()
		c.t.Fatal(err)
	}
	shutdown := func() { cancel(); stop() }
	c.t.Cleanup(shutdown)
	return shutdown
}

func (c *copyRepairRig) seed(objectID int64) runSeed {
	return runSeed{id: objectID, suite: 70001, sha: c.sha, status: "completed", conclusion: "success", at: c.at}
}

func (c *copyRepairRig) copy(eventID string, objectID int64) (contracts.Envelope, uint64) {
	c.t.Helper()
	body := c.seed(objectID).delivery("completed")
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: eventID, EventID: eventID, TraceID: eventID}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		c.t.Fatal(err)
	}
	item, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		c.t.Fatal("reserve a copy: the signed event fixture did not yield one")
	}
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	data, err := json.Marshal(item)
	if err != nil {
		c.t.Fatal(err)
	}
	ack, err := c.js.Publish(item.Topic, data)
	if err != nil || ack.Stream != cievidence.CopiesStream {
		c.t.Fatalf("publish %s: %+v, %v", item.Topic, ack, err)
	}
	info, err := c.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		c.t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptForCopy(input, ack.Sequence, bus.StreamEpoch(info.Created))
	if err != nil {
		c.t.Fatal(err)
	}
	return contracts.GitHubCIReceiptForDispatch(item, receipt), ack.Sequence
}

func (c *copyRepairRig) publishReceipt(receipt contracts.Envelope) uint64 {
	c.t.Helper()
	data, err := json.Marshal(receipt)
	if err != nil {
		c.t.Fatal(err)
	}
	ack, err := c.js.Publish(receipt.Topic, data)
	if err != nil || ack.Stream != cievidence.ReceiptsStream {
		c.t.Fatalf("publish the receipt: %+v, %v", ack, err)
	}
	return ack.Sequence
}

func (c *copyRepairRig) remove(seqs ...uint64) {
	c.t.Helper()
	for _, seq := range seqs {
		if err := c.js.DeleteMsg(cievidence.CopiesStream, seq); err != nil {
			c.t.Fatalf("remove copy %d from the stream: %v", seq, err)
		}
	}
}

func (c *copyRepairRig) awaitFloor(stream, durable string, seq uint64) {
	c.t.Helper()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		info, err := c.js.ConsumerInfo(stream, durable)
		return err == nil && info.AckFloor.Stream >= seq
	}) {
		info, err := c.js.ConsumerInfo(stream, durable)
		c.t.Fatalf("%s.%s did not acknowledge %d: %+v, %v\n%s", stream, durable, seq, info, err, c.logs.String())
	}
}

func (c *copyRepairRig) repairUntilRead() bool {
	c.t.Helper()
	return testwait.Holds(time.Minute, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
		return len(c.paths()) > 0
	})
}

func (c *copyRepairRig) lossRanges() string {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), `select first_seq, last_seq, durable_proved, phase from ci_loss_recovery order by first_seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	ranges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var first, last int64
		var proved bool
		var phase string
		err := row.Scan(&first, &last, &proved, &phase)
		return fmt.Sprintf("%d..%d proved=%t %s", first, last, proved, phase), err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return fmt.Sprint(ranges)
}

func TestTheRepairReadsACopyTheDurableProvedLostWhileTheStreamKeepsItsPrefix(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 122)
	const kept, missed, after = 72000, 72001, 72002
	stop := c.start()
	_, floor := c.copy("kept-before-the-loss", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	stop()
	receipt, lost := c.copy("lost-while-the-prefix-stays", missed)
	receiptSeq := c.publishReceipt(receipt)
	// The copy leaves the stream in the middle, so the stream still reports a first sequence
	// below it: only the durable can prove the copy is gone.
	c.remove(lost)
	c.set(runRead(missed), http.StatusOK, c.seed(missed).json())
	_, latest := c.copy("after-the-loss", after)
	stop = c.start()
	defer stop()
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, latest)
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	info, err := c.js.StreamInfo(cievidence.CopiesStream)
	if err != nil || info.State.FirstSeq > lost {
		t.Fatalf("the copy stream reports first sequence %d (%v), want it still at or below the lost copy %d",
			info.State.FirstSeq, err, lost)
	}
	if !c.repairUntilRead() {
		t.Fatalf("the repair read nothing while the stream kept its prefix: loss ranges %s\n%s\n%s",
			c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	if got := c.paths(); !slices.Equal(got, []string{runRead(missed)}) {
		t.Fatalf("the repair read %v, want one %s", got, runRead(missed))
	}
}

// TestTheRepairReadsACopyAReplacedConsumerCannotProve pins the repair of a consumer replacement
// whose first delivery the lane cannot judge: another reader takes it and hands it back, so the
// lane sees it redelivered under the next consumer sequence. The lane records the span it cannot
// prove, from the sequence after the last fetched copy to the stream's last sequence when it saw
// the new consumer, as a loss range the durable did not prove. While a copy of that span is still
// in the stream the repair reads nothing; once the span has left, it reads the receipt whose copy
// was never applied, skips the copy the replacement delivered and applied late, and the head's
// receipt gap clears. Mutants: no range for the replacement (the repair reads nothing and the head
// keeps the unapplied receipt's gap; fails); the range marked as the durable's proof (it is not the
// unproved range, and the repair reads while the span is still in the stream; fails).
func TestTheRepairReadsACopyAReplacedConsumerCannotProve(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 123)
	const kept, missed, late, after = 73000, 73001, 73002, 73003
	stop := c.start()
	_, floor := c.copy("kept-before-the-replacement", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	stop()
	lostReceipt, lost := c.copy("lost-before-the-replacement-delivers", missed)
	lateReceipt, applied := c.copy("applied-late-by-the-replacement", late)
	c.remove(floor, lost)
	if err := c.js.DeleteConsumer(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		t.Fatalf("delete the copy durable: %v", err)
	}
	makeDedicatedTestConsumer(t, c.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	c.handBackFirstDelivery()
	c.publishReceipt(lostReceipt)
	receiptSeq := c.publishReceipt(lateReceipt)
	c.set(runRead(missed), http.StatusOK, c.seed(missed).json())
	c.set(runRead(late), http.StatusOK, c.seed(late).json())
	stop = c.start()
	defer stop()
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, applied)
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	span := fmt.Sprintf("%d..%d proved=false", lost, applied)
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return strings.Contains(c.lossRanges(), span) }) {
		t.Fatalf("the replacement recorded loss ranges %s, want %s\n%s", c.lossRanges(), span, c.logs.String())
	}
	for range 3 {
		c.clock.set(time.Now().UTC())
		c.step.Run(t.Context(), time.Now().Add(5*time.Second))
	}
	if got := c.paths(); len(got) != 0 {
		t.Fatalf("the repair read %v while copy %d of the span was still in the stream, want nothing: loss ranges %s",
			got, applied, c.lossRanges())
	}
	c.remove(applied)
	_, latest := c.copy("after-the-span-left", after)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, latest)
	if !hasReceiptGap(c.head(c.sha), "") {
		t.Fatalf("the lost copy's unapplied receipt leaves no gap at the head: %+v", c.head(c.sha))
	}
	if !c.repairUntilRead() {
		t.Fatalf("the repair read nothing for the copy the replaced consumer cannot prove: loss ranges %s\n%s\n%s",
			c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	if got := c.paths(); !slices.Equal(got, []string{runRead(missed)}) {
		t.Fatalf("the repair read %v, want one %s and no read of the copy applied late", got, runRead(missed))
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return !hasReceiptGap(c.head(c.sha), "") }) {
		t.Fatalf("after the repair's answer the head still reads %+v", c.head(c.sha))
	}
}

// TestAnUnprovedTailOverCopiesThatAppliedMakesNoGitHubRead pins how a false tail heals. The lane's
// saved position is put back below two copies it applied, and the stream then drops them, so a
// quiet durable sees the stream's first sequence past copies the lane does not hold: the lane
// cannot tell this from a leader that reports copies gone, and records the span as a tail the
// durable did not prove. Each copy of the span applied, so its receipt is covered, and the repair
// scans the span with no GitHub read. Mutant: no record of a quiet tail (no loss range; fails).
func TestAnUnprovedTailOverCopiesThatAppliedMakesNoGitHubRead(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 124)
	const kept, first, second = 74000, 74001, 74002
	stop := c.start()
	_, floor := c.copy("kept-before-the-tail", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	firstReceipt, a := c.copy("applied-in-the-tail-first", first)
	secondReceipt, b := c.copy("applied-in-the-tail-second", second)
	c.publishReceipt(firstReceipt)
	receiptSeq := c.publishReceipt(secondReceipt)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, b)
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	stop()
	if _, err := c.pool.Exec(t.Context(), `update ci_event_positions set fetched_seq = $2, last_applied_seq = $2,
		delivered_seq = $2, delivered_consumer_seq = 1 where durable = $1 and worker = 0`,
		bus.DispatchCICopiesPosition, int64(floor)); err != nil {
		t.Fatal(err)
	}
	c.remove(floor, a, b)
	c.set(runRead(first), http.StatusOK, c.seed(first).json())
	c.set(runRead(second), http.StatusOK, c.seed(second).json())
	stop = c.start()
	defer stop()
	span := fmt.Sprintf("%d..%d proved=false", a, b)
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return strings.Contains(c.lossRanges(), span) }) {
		t.Fatalf("the quiet tail recorded loss ranges %s, want %s\n%s", c.lossRanges(), span, c.logs.String())
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(t.Context(), time.Now().Add(5*time.Second))
		return strings.Contains(c.lossRanges(), span+" ready")
	}) {
		t.Fatalf("the repair never scanned the tail: loss ranges %s\n%s", c.lossRanges(), c.stepLogs.String())
	}
	if got := c.paths(); len(got) != 0 {
		t.Fatalf("the repair read %v for copies that applied, want nothing", got)
	}
}

func (c *copyRepairRig) handBackFirstDelivery() {
	c.t.Helper()
	sub, err := c.js.PullSubscribe(cievidence.CopiesSubjects, bus.DispatchCIDurable, natsgo.Bind(cievidence.CopiesStream, bus.DispatchCIDurable))
	if err != nil {
		c.t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, natsgo.MaxWait(10*time.Second))
	if err != nil || len(msgs) != 1 {
		c.t.Fatalf("take the replacement's first delivery: %d, %v", len(msgs), err)
	}
	if err := msgs[0].Nak(); err != nil {
		c.t.Fatal(err)
	}
	if err := sub.Unsubscribe(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *copyRepairRig) consumerSeen() int64 {
	c.t.Helper()
	var created int64
	if err := c.pool.QueryRow(c.t.Context(), `select consumer_created from ci_event_positions where durable=$1 and worker=0`,
		bus.DispatchCICopiesPosition).Scan(&created); err != nil {
		c.t.Fatal(err)
	}
	return created
}

// TestTheRepairReadsACopyLostBeforeAReplacedConsumersFirstDelivery pins the copies after the watch
// that saw a replacement: a copy published after that watch and gone before the new consumer's
// first delivery lies past the span that watch recorded. The lane saves the replacement's start,
// the last fetched copy and consumer sequence 0, as the delivery it judges the next one against,
// so the new consumer's first delivery proves the copy lost even across a restart, and the repair
// reads it. Mutant: the replacement clears the saved delivery (the copy is in no range and the
// repair reads nothing; fails).
func TestTheRepairReadsACopyLostBeforeAReplacedConsumersFirstDelivery(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 124)
	const kept, missed, first = 74000, 74001, 74002
	stop := c.start()
	_, floor := c.copy("kept-before-the-replacement", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	stop()
	old := c.consumerSeen()
	c.remove(floor)
	if err := c.js.DeleteConsumer(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		t.Fatalf("delete the copy durable: %v", err)
	}
	makeDedicatedTestConsumer(t, c.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	stop = c.start()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return c.consumerSeen() != old }) {
		t.Fatalf("the lane did not record the replacement consumer\n%s", c.logs.String())
	}
	stop()
	receipt, lost := c.copy("lost-before-the-first-delivery", missed)
	receiptSeq := c.publishReceipt(receipt)
	c.remove(lost)
	c.set(runRead(missed), http.StatusOK, c.seed(missed).json())
	_, delivered := c.copy("the-replacements-first-delivery", first)
	stop = c.start()
	defer stop()
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, delivered)
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	if !c.repairUntilRead() {
		t.Fatalf("the repair read nothing for copy %d, lost before the replacement's first delivery: loss ranges %s\n%s\n%s",
			lost, c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	if got := c.paths(); !slices.Equal(got, []string{runRead(missed)}) {
		t.Fatalf("the repair read %v, want one %s", got, runRead(missed))
	}
}

func (c *copyRepairRig) replaceConsumer() {
	c.t.Helper()
	if err := c.js.DeleteConsumer(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		c.t.Fatalf("delete the copy durable: %v", err)
	}
	makeDedicatedTestConsumer(c.t, c.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
}

// TestAFreshProofReopensALossRangeTheReceiptWindowClosed pins a loss range recorded again from a
// later bound. The copy durable is replaced after the lane fetched a copy it never applied, while
// the last copy it applied is older than the 72-hour receipt window, so the replacement's span,
// dated from that copy, is unknown. The new consumer applies the fetched copy and nothing past it.
// A second replacement then records the same span, and its first delivery proves that span lost,
// both dated from the copy applied since, inside the window. The fresh bound must reopen the range
// for the repair, which then reads each lost copy once. Mutant: the range keeps its old bound and
// stays unknown (the repair reads nothing; fails).
func TestAFreshProofReopensALossRangeTheReceiptWindowClosed(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 125)
	const kept, unapplied, missedA, missedB, first = 75000, 75001, 75002, 75003, 75004
	stop := c.start()
	_, floor := c.copy("kept-before-the-replacements", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)
	stop()
	_, fetched := c.copy("fetched-and-never-applied", unapplied)
	old := time.Now().Add(-stepFPastReceiptWindow)
	if _, err := c.pool.Exec(t.Context(), `update ci_event_positions set fetched_seq = $2, last_applied_published_at = $3,
		behind_since = $3 where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition, int64(fetched), old); err != nil {
		t.Fatal(err)
	}
	var lost []uint64
	var receiptSeq uint64
	for _, id := range []int64{missedA, missedB} {
		receipt, seq := c.copy(fmt.Sprintf("lost-between-the-replacements-%d", id), id)
		receiptSeq = c.publishReceipt(receipt)
		lost = append(lost, seq)
		c.set(runRead(id), http.StatusOK, c.seed(id).json())
	}
	c.remove(lost...)
	c.replaceConsumer()
	stop = c.start()
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, fetched)
	span := fmt.Sprintf("%d..%d proved=false unknown", lost[0], lost[1])
	if ranges := c.lossRanges(); !strings.Contains(ranges, span) {
		t.Fatalf("the first replacement recorded loss ranges %s, want %s: its bound is older than the receipt window", ranges, span)
	}
	stop()
	c.remove(floor, fetched)
	second := c.consumerSeen()
	c.replaceConsumer()
	stop = c.start()
	defer stop()
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return c.consumerSeen() != second }) {
		t.Fatalf("the lane did not record the second replacement\n%s", c.logs.String())
	}
	_, delivered := c.copy("the-second-replacements-first-delivery", first)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, delivered)
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	span = fmt.Sprintf("%d..%d proved=true", lost[0], lost[1])
	if ranges := c.lossRanges(); !strings.Contains(ranges, span+" waiting") && !strings.Contains(ranges, span+" ready") {
		t.Fatalf("the second replacement left loss ranges %s, want %s and open: its bound is inside the receipt window", ranges, span)
	}
	want := []string{runRead(missedA), runRead(missedB)}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(t.Context(), time.Now().Add(5*time.Second))
		return len(c.paths()) >= len(want)
	}) {
		t.Fatalf("the repair read %v for the copies the second replacement proved lost, want %v: loss ranges %s\n%s\n%s",
			c.paths(), want, c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	if got := slices.Sorted(slices.Values(c.paths())); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("the repair read %v, want each of %v once", got, want)
	}
}

func TestStepFPrefixRecoveryReadsCanonicalObjectsOnce(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	a := r.missedRun(71001, "step-f-first-copy")
	dup := r.missedRun(71001, "step-f-another-delivery")
	lateDup := r.missedRun(71001, "step-f-late-duplicate-receipt")
	var receipts []contracts.Envelope
	receipts = append(receipts, a, dup)
	var want []string
	want = append(want, runRead(71001))
	for _, attempt := range []int{1, 2} {
		w := attemptSeed{run: 71002, suite: 70002, attempt: attempt, sha: r.sha, status: "completed",
			conclusion: "success", started: r.origin, updated: r.origin}
		path := fmt.Sprintf("GET /repos/%s/actions/runs/71002/attempts/%d", repairRepo, attempt)
		r.set(path, http.StatusOK, w.json())
		want = append(want, path)
		receipts = append(receipts, r.miss(contracts.GithubWorkflowRun, fmt.Sprintf("step-f-attempt-%d", attempt), w.delivery("completed")))
	}
	// Each status receipt names its status's version, so the repair reads it from the first page of
	// the commit's REST status list, one request for each context, and sends no GraphQL query.
	statusPage := fmt.Sprintf("GET /repos/%s/commits/%s/statuses", repairRepo, r.sha)
	var listed []string
	for i, name := range []string{"ci/step-f-first", "ci/step-f-second"} {
		listed = append(listed, fmt.Sprintf(`{"id":%d,"context":%q,"state":"failure","created_at":%q,"description":null,"target_url":null}`,
			77002+i, name, githubTime(r.origin)))
		want = append(want, statusPage+"?per_page=100")
		receipts = append(receipts, r.miss(contracts.GithubStatusKind, "step-f-missing-"+name, receiptStatusBody(r.sha, name, "failure", r.origin)))
	}
	r.set(statusPage, http.StatusOK, "["+strings.Join(listed, ",")+"]")
	late := r.missedRun(71003, "step-f-late-new-receipt")
	var tail uint64
	for _, receipt := range receipts {
		tail = r.receipt(receipt)
	}
	r.expire(true)
	if held, _ := r.debts(); held != 0 {
		t.Fatalf("stopped receipt intake must be empty, found %d rows", held)
	}
	r.step.Run(t.Context(), time.Now().Add(20*time.Second))
	if got := r.paths(); len(got) != 0 {
		t.Errorf("lagging receipt intake cannot authorize reads: got %v", got)
	}
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, answered := r.debts(); held != len(receipts) || answered != 0 {
		t.Fatalf("retained broker receipts must be committed and initially unread: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("proved prefix reads each canonical object, attempt and context exactly once: got %v, want %v", got, want)
	}
	if reads := r.readStatuses(); len(reads) != 0 {
		t.Errorf("versioned status receipts sent GraphQL status reads %v; want the REST status list alone", reads)
	}
	if _, answered := r.debts(); answered != len(receipts) {
		var trace string
		if err := r.pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object(
			'delivery',delivery_guid,'kind',kind,'object',object_id,'attempt',attempt,'context',context,
			'raw_seq',raw_seq,'claimed_through',claimed_through,'answered_through',answered_through)
			order by raw_seq),'[]'::jsonb)::text from ci_receipt_debts where repo=$1 and head_sha=$2`,
			repairRepo, r.sha).Scan(&trace); err != nil {
			trace = err.Error()
		}
		pos, _ := r.ciRig.position()
		t.Errorf("exact read answers must apply through the receipt arbiter: answered %d of %d; committed seq %d; receipts %s",
			answered, len(receipts), pos.lastApplied, trace)
	}
	stop()
	r.receipt(lateDup)
	tail = r.receipt(late)
	_, stop = r.start()
	defer stop()
	r.awaitAckFloor(tail)
	r.step = r.newStep()
	r.pass(r.stream().Now)
	r.pass(r.stream().Now)
	want = append(want, runRead(71003))
	slices.Sort(want)
	got = r.paths()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("late receipts: recover the new object, never repeat the earlier send across restart: got %v, want %v", got, want)
	}
}

func stepFPush(guid string) contracts.Envelope {
	push := ciEnvelope("push", guid, `{}`)
	push.Topic = contracts.GithubSubject("octo-org", "octo-repo", "push.branch.unrelated")
	return push
}

func TestStepFInteriorExpiryRecoversOneCanonicalObjectAcrossRestart(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m", true)
	receipt := r.missedRun(72001, "step-f-interior")
	tail := publishTTLItem(t, r.repairRig, receipt, receipt.DedupeKey, "6s")
	state := r.expire(false)
	older, err := r.js.GetMsg(bus.Stream, state.FirstSeq)
	if err != nil || state.FirstSeq >= r.floor || state.MaxAge != 72*time.Hour ||
		older.Subject != stepFPush("unused").Topic {
		t.Fatalf("first retained message must be the non-CI push older than checkpoint %d: state=%+v message=%+v err=%v",
			r.floor, state, older, err)
	}
	if _, err := r.js.GetMsg(bus.Stream, tail); err != nil {
		t.Fatalf("the 24h-scaled receipt must outlive the 12h-scaled raw copy: %v", err)
	}
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, answered := r.debts(); held != 1 || answered != 0 {
		t.Fatalf("real surviving receipt must be committed but never applied: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now)
	stop()
	_, stop = r.start()
	defer stop()
	r.step = r.newStep()
	r.pass(r.stream().Now)
	if got := r.paths(); !slices.Equal(got, []string{runRead(72001)}) {
		t.Errorf("expired interior copy must cause exactly one canonical read across restart: got %v", got)
	}
	if _, answered := r.debts(); answered != 1 {
		t.Errorf("canonical response must durably answer the surviving receipt: got %d", answered)
	}
}

func TestStepFRetainedUnappliedCopyDoesNotSendHTTP(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m", true)
	run := runSeed{id: 72002, suite: 70002, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	raw := publishTTLCheck(t, r.repairRig, run, "step-f-retained-unapplied", "2m")
	tail := publishTTLReceipt(t, r.repairRig, contracts.GithubCheckRun, raw)
	sub, err := r.js.PullSubscribe("", "", natsgo.Bind(bus.Stream, bus.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := batch[0].Metadata()
	if err != nil || meta.Sequence.Stream != raw {
		t.Fatalf("skip only the retained raw sequence %d: metadata=%+v err=%v", raw, meta, err)
	}
	if err := batch[0].AckSync(natsgo.Context(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	if held, answered := r.debts(); held != 1 || answered != 0 {
		t.Fatalf("retained raw copy must have a committed but unanswered receipt: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now.Add(13 * time.Hour))
	if _, err := r.js.GetMsg(bus.Stream, raw); err != nil {
		t.Fatalf("the exact unapplied raw sequence must still be retained: %v", err)
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("retained copy must not send any HTTP request, even with scheduler time advanced: got %v", got)
	}
}

func TestStepFUnansweredExactBrokerReadCannotAuthorizeHTTP(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m", true)
	tail := r.receipt(r.missedRun(72004, "step-f-unanswered-exact-get"))
	r.expire(false)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	relay := testnats.StartUnansweredRelayOn(t, r.url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	r.publisher.Bus = client
	relay.Arm(10)
	// The repair pass's deadline, not the client's default, bounds a broker read with no reply.
	r.clock.set(r.stream().Now)
	r.step.Run(t.Context(), time.Now().Add(5*time.Second))
	r.settle()
	if relay.Sent() == 0 {
		t.Error("the exact broker read did not reach the failure control")
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("an unanswered broker read is not evidence of expiry: got %v", got)
	}
	relay.Arm(0)
	r.step = r.newStep()
	r.pass(r.stream().Now)
	if got := r.paths(); !slices.Equal(got, []string{runRead(72004)}) {
		t.Errorf("once the real broker confirms exact absence, the receipt must remain eligible: got %v", got)
	}
}

func TestStepFInteriorReceiptBehindCursorIsRecoveredAfterRestart(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m", true)
	late := r.missedRun(72005, "step-f-interior-late")
	r.receipt(r.missedRun(72006, "step-f-interior-first"))
	tail := r.receipt(r.missedRun(72007, "step-f-interior-second"))
	r.expire(false)
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if _, err := r.publisher.GitHub.RepositoryToken(t.Context(), "octo-org", "octo-repo"); err != nil {
		t.Fatal(err)
	}
	r.step.ReadsPerPass = 1
	r.pass(r.stream().Now)
	if got := r.paths(); !slices.Equal(got, []string{runRead(72006)}) {
		t.Errorf("first pass must consume its one-read budget in raw sequence order: got %v", got)
	}
	stop()
	tail = r.receipt(late)
	_, stop = r.start()
	defer stop()
	r.awaitAckFloor(tail)
	r.step = r.newStep()
	r.step.ReadsPerPass = 1
	for range 4 {
		before := len(r.paths())
		r.pass(r.stream().Now)
		if after := len(r.paths()); after-before > 1 {
			t.Errorf("restart sent %d reads in a pass with a one-read budget", after-before)
		}
	}
	if got := r.paths(); !slices.Equal(got, []string{runRead(72006), runRead(72007), runRead(72005)}) {
		t.Errorf("finish the old page and wrap to the late receipt without repeating a claim: got %v", got)
	}
}

func TestStepFOldReceiptCannotUseReplacementStreamAbsence(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m", true)
	tail := r.receipt(r.missedRun(72008, "step-f-old-epoch-receipt"))
	r.expire(false)
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, answered := r.debts(); held != 1 || answered != 0 {
		t.Fatalf("the original epoch must leave a usable unapplied receipt: got %d/%d", held, answered)
	}
	stop()
	if err := r.js.DeleteStream(bus.Stream); err != nil {
		t.Fatal(err)
	}
	r.makeStream()
	r.makeDurable()
	var reused uint64
	for i := uint64(1); i <= tail; i++ {
		if seq := r.publish(stepFPush(fmt.Sprintf("step-f-reused-sequence-%d", i))); seq == r.lost[0] {
			reused = seq
		}
	}
	if reused == 0 {
		t.Fatal("replacement stream did not reuse the old raw copy's sequence")
	}
	if err := r.js.DeleteMsg(bus.Stream, reused); err != nil {
		t.Fatal(err)
	}
	state := r.stream()
	if _, err := r.js.GetMsg(bus.Stream, reused); !errors.Is(err, natsgo.ErrMsgNotFound) ||
		state.FirstSeq >= reused || state.LastSeq < tail || state.Epoch == r.epoch {
		t.Fatalf("need exact absence at the same interior sequence in a different broker epoch: state=%+v err=%v", state, err)
	}
	_, stop = r.start()
	defer stop()
	r.awaitFetches(2)
	r.step.Run(t.Context(), time.Now().Add(10*time.Second))
	if p, ok := r.ciRig.position(); !ok || p.epoch != state.Epoch || !strings.Contains(r.logs.String(), ciGapStreamRecreated) {
		t.Fatalf("the intake must record and report replacement before attempting recovery: %+v", p)
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("absence at a reused number in another stream must not send HTTP: got %v", got)
	}
}

func TestStepFStatusReceiptDoesNotHoldASameNameCheckRun(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m")
	run := runSeed{id: 72003, suite: 70003, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	check := r.publishDelivery(contracts.GithubCheckRun, "step-f-same-name-check", run.delivery("completed"))
	const name = "job-72003"
	tail := r.receipt(r.miss(contracts.GithubStatusKind, "step-f-same-name-status",
		receiptStatusBody(r.sha, name, "failure", r.origin)))
	r.expire(false)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	head := r.head(r.sha)
	if !hasReceiptGap(head, name) || len(head.Runs) != 1 || head.Runs[0].Name != name || head.Runs[0].Conclusion != "success" {
		t.Fatalf("need a real successful check after sequence %d and an unapplied status receipt of %q: %+v", check, name, head)
	}
	if hasReceiptGap(head.Checks(), name) {
		t.Errorf("the status receipt must remain a gap only in the full record, not in check selection for %q", name)
	}
}

func TestStepFStaleUnrelatedPrefixDoesNotPageOnEveryWatch(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	if _, err := r.pool.Exec(t.Context(), `update ci_event_positions set last_applied_published_at = $1
		where durable = $2 and worker = 0`, r.stream().Now.Add(-stepFPastReceiptWindow), bus.DispatchCIDurable); err != nil {
		t.Fatal(err)
	}
	var unrelated []uint64
	for i := range 4 {
		unrelated = append(unrelated, r.publish(stepFPush(fmt.Sprintf("step-f-stale-unrelated-%d", i))))
	}
	testwait.Until(t, "broker to expire the saved checkpoint", func() (error, bool) {
		_, err := r.js.GetMsg(bus.Stream, r.floor)
		return err, errors.Is(err, natsgo.ErrMsgNotFound)
	})
	_, stop := r.start()
	defer stop()
	r.awaitBound()
	for _, seq := range unrelated[:3] {
		if state := r.stream(); state.FirstSeq != seq {
			t.Fatalf("only unrelated traffic has advanced FirstSeq: got %d, want %d", state.FirstSeq, seq)
		}
		if err := r.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatal(err)
		}
		r.awaitFetches(2)
	}
	if count := r.coverageAlarms(); count > 1 {
		t.Errorf("a stale position with only unrelated traffic must not page on each advancing FirstSeq: got %d coverage alarms", count)
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("unrelated traffic must not name a CI recovery request: got %v", got)
	}
}

func TestStepFUnrelatedPrefixDoesNotInventCIWork(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	push := ciEnvelope("push", "step-f-unrelated-expired", `{}`)
	push.Topic = contracts.GithubSubject("octo-org", "octo-repo", "push.branch.unrelated")
	r.lost = append(r.lost, publishTTLRaw(t, r.repairRig, push, stepFExpiredTTL))
	anchor := ciEnvelope(contracts.GithubStatusKind, "step-f-unrelated-retained", receiptStatusBody(repairSHA(120), "anchor", "success", r.origin))
	anchor.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.success")
	tail := r.publish(anchor)
	r.expire(true)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	r.pass(r.stream().Now)
	logs := r.logs.String() + r.stepLogs.String()
	if got := r.paths(); len(got) != 0 || strings.Contains(logs, ciGapsLost) ||
		strings.Contains(logs, "dispatch ci loss recovery: unknown") {
		t.Errorf("a covered mixed-stream prefix with no CI receipt invents neither requests nor unknown: got %v", got)
	}
}

func TestStepFUnprovablePrefixReportsUnknown(t *testing.T) {
	for _, mode := range []string{"receipt_window_incomplete", "stream_identity_changed"} {
		t.Run(mode, func(t *testing.T) {
			r := newStepFRig(t, stepFExpiredTTL)
			if mode == "receipt_window_incomplete" {
				_, err := r.pool.Exec(t.Context(), `update ci_event_positions set last_applied_published_at = $1
					where durable = $2 and worker = 0`, r.stream().Now.Add(-stepFPastReceiptWindow), bus.DispatchCIDurable)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err := r.js.DeleteStream(bus.Stream); err != nil {
					t.Fatal(err)
				}
				r.makeStream()
				r.makeDurable()
				if state := r.stream(); state.Epoch == r.epoch {
					t.Fatal("expected a real replacement stream identity")
				}
			}
			tail := r.receipt(r.missedRun(73001, "step-f-unprovable-"+mode))
			if mode == "receipt_window_incomplete" {
				r.expire(true)
			} else {
				r.waitExpired()
			}
			_, stop := r.start()
			defer stop()
			r.awaitAckFloor(tail)
			r.pass(r.stream().Now)
			if got := r.paths(); len(got) != 0 {
				t.Errorf("unprovable %s cannot guess a GitHub read: got %v", mode, got)
			}
			if !r.unknown(mode) {
				t.Errorf("unprovable prefix must report explicit unknown: %s", mode)
			}
			if mode == "receipt_window_incomplete" {
				r.pass(r.stream().Now)
				if count := r.coverageAlarms(); count != 1 {
					t.Errorf("receipt-window-only unknown must page the existing gap alarm once: got %d", count)
				}
			}
		})
	}
}

func TestStepFReceiptCoverageLostWhileWaitingPagesOnce(t *testing.T) {
	r := newStepFRig(t, stepFExpiredTTL)
	tail := r.receipt(r.missedRun(73002, "step-f-coverage-lost-while-waiting"))
	state := r.expire(true)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	tag, err := r.pool.Exec(t.Context(), `update ci_loss_recovery set earliest_at=$1
		where stream_epoch=$2 and phase='waiting'`, state.Now.Add(-stepFPastReceiptWindow), state.Epoch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected one proved range still waiting for receipt coverage: %v (%v)", tag, err)
	}
	r.pass(r.stream().Now)
	r.step = r.newStep()
	r.pass(r.stream().Now)
	if got, count := r.paths(), r.coverageAlarms(); len(got) != 0 || count != 1 {
		t.Errorf("coverage lost after proof must page once across restart and never read: alarms=%d, reads=%v", count, got)
	}
}

func TestStepFLargePrefixResumesWithoutRetryingAClaim(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	const distinct, duplicates, budget = 44, 90, 6
	var receipts []contracts.Envelope
	var want []string
	for i := range duplicates {
		receipts = append(receipts, r.missedRun(74000, fmt.Sprintf("step-f-large-dup-%d", i)))
	}
	for i := range distinct {
		id := int64(74000 + i)
		receipts = append(receipts, r.missedRun(id, fmt.Sprintf("step-f-large-%d", i)))
		want = append(want, runRead(id))
	}
	var tail uint64
	for _, receipt := range receipts {
		tail = r.receipt(receipt)
	}
	r.expire(true)
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, _ := r.debts(); held != len(receipts) {
		t.Fatalf("large receipt intake checkpoint: got %d debts, want %d", held, len(receipts))
	}
	if _, err := r.publisher.GitHub.RepositoryToken(t.Context(), "octo-org", "octo-repo"); err != nil {
		t.Fatal(err)
	}
	var inFlight, peak atomic.Int32
	r.beforeAnswer = func(string) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); p < n && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		release := time.NewTimer(10 * time.Millisecond)
		defer release.Stop()
		select {
		case <-release.C:
		case <-t.Context().Done():
		}
	}
	r.step.ReadsPerPass = budget
	r.pass(r.stream().Now)
	first := len(r.paths())
	if first < 1 || first > budget {
		t.Errorf("large prefix must make nonempty progress within request cap: first pass sent %d, want 1..%d", first, budget)
	}
	stop()
	_, stop = r.start()
	defer stop()
	r.step = r.newStep()
	r.step.ReadsPerPass = budget
	for range 2*distinct/budget + 5 {
		before := len(r.paths())
		r.pass(r.stream().Now)
		after := len(r.paths())
		if after-before > budget {
			t.Errorf("restarted pass sent %d reads, above budget %d", after-before, budget)
		}
		if after >= distinct {
			break
		}
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) || peak.Load() != 1 {
		t.Errorf("bounded recovery must resume durably and send each identity once, one at a time: reads %v, peak %d", got, peak.Load())
	}
	var nonemptyBoundedScan bool
	for _, line := range strings.Split(r.stepLogs.String(), "\n") {
		var entry struct {
			Message string `json:"msg"`
			Scanned int    `json:"scanned"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Message != "dispatch ci loss recovery: scan" {
			continue
		}
		if entry.Scanned > 128 {
			t.Errorf("receipt scan exceeded the 128-row cap: %d", entry.Scanned)
		}
		nonemptyBoundedScan = nonemptyBoundedScan || entry.Scanned > 0 && entry.Scanned < len(receipts)
	}
	if !nonemptyBoundedScan {
		t.Error("large prefix did not report a nonempty bounded receipt scan")
	}
}

func TestStepFUnusableObjectAnswersRemainUnread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"denied", http.StatusForbidden, `{"message":"not authorized"}`},
		{"rate_limited", http.StatusTooManyRequests, `{"message":"rate limit exceeded"}`},
		{"ambiguous_200", http.StatusOK, `{"id":99999,"status":"completed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStepFRig(t, stepFExpiredTTL)
			tail := r.receipt(r.missedRun(75001, "step-f-unread-"+tc.name))
			r.set(runRead(75001), tc.status, tc.body)
			r.expire(true)
			_, stop := r.start()
			defer stop()
			r.awaitAckFloor(tail)
			r.pass(r.stream().Now)
			r.step = r.newStep()
			r.pass(r.stream().Now)
			if got := r.paths(); !slices.Equal(got, []string{runRead(75001)}) {
				t.Errorf("unusable %s answer needs exactly one actual object send, without replay on ambiguity: got %v", tc.name, got)
			}
			if held, answered := r.debts(); held != 1 || answered != 0 || !hasReceiptGap(r.head(r.sha), "") {
				t.Errorf("unusable %s must stay explicitly unread: held=%d answered=%d", tc.name, held, answered)
			}
		})
	}
}

// startTuned starts the copy and receipt lanes as StartDedicatedCIIntake does, but the copy lane
// with the rig's tuning, so a test can set its hooks.
func (c *copyRepairRig) startTuned() func() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(c.t.Context())
	client, err := bus.Connect([]string{c.url}, bus.WithName(ciIntakeConnectionName))
	if err != nil {
		cancel()
		c.t.Fatal(err)
	}
	leases := storetest.RawLeases(c.t, c.pool)
	var intakes []*CIIntake
	for i, lane := range dedicatedCILanes[:2] {
		tuning := newCIIntakeTuning()
		if i == 0 {
			tuning = c.tuning
		}
		intakes = append(intakes, newCILane(tuning, client, c.pool, leases, c.registry, lane.stream, lane.durable, lane.positionKey))
	}
	meters := metrics.New()
	counters := registerCIIntakeMetrics(meters, func() int { return 0 }, intakes[0].replayer.Attempts)
	failures := ciIntakeWindowFailures(meters)
	var running sync.WaitGroup
	for _, intake := range intakes {
		intake.metrics, intake.windowFailures = counters, failures
		running.Go(func() { intake.Run(ctx) })
	}
	stop := sync.OnceFunc(func() {
		cancel()
		running.Wait()
		client.Close()
	})
	c.t.Cleanup(stop)
	return stop
}

// copyEnvelope is the copy c.copy stores, built but not published, with the signed input its
// receipt is made from.
func (c *copyRepairRig) copyEnvelope(eventID string, objectID int64) (contracts.GithubEnvelopeInput, contracts.Envelope, []byte) {
	c.t.Helper()
	body := c.seed(objectID).delivery("completed")
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: eventID, EventID: eventID, TraceID: eventID}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		c.t.Fatal(err)
	}
	item, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		c.t.Fatal("reserve a copy: the signed event fixture did not yield one")
	}
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	data, err := json.Marshal(item)
	if err != nil {
		c.t.Fatal(err)
	}
	return input, item, data
}

// TestAFalseHighFirstSequenceHealsWithNoGitHubRead pins a tail that was not lost, end to end. The
// copy lane is caught up and quiet when two copies are stored while the leader reports the copy
// stream's first sequence past them: the lane records an unproved tail, and the lane gap holds
// statuses stored before it. The durable then delivers both copies late. While their apply is
// held, repair passes read nothing; once both apply and leave the stream, the repair covers the
// range, the lane gap holds nothing, and nothing has read GitHub.
// Mutant: the unproved tail's gap row stored as of unknown extent (the lane gap never lifts; fails).
func TestAFalseHighFirstSequenceHealsWithNoGitHubRead(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 126)
	cieventstest.ActivateLongAgo(t, c.pool)
	const kept, first, second = 76000, 76001, 76002
	c.startTuned()
	_, floor := c.copy("kept-before-the-false-tail", kept)
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, floor)

	firstInput, firstItem, firstData := c.copyEnvelope("late-in-the-false-tail-first", first)
	secondInput, secondItem, secondData := c.copyEnvelope("late-in-the-false-tail-second", second)
	var a, b atomic.Uint64
	var once atomic.Bool
	published := make(chan error, 1)
	// The copies land between the watch's read of the durable, which then has nothing to deliver,
	// and its read of the stream's clock, and the leader reports the first sequence past both.
	store := func(int64) error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		ackA, err := c.js.Publish(firstItem.Topic, firstData)
		if err == nil {
			var ackB *natsgo.PubAck
			if ackB, err = c.js.Publish(secondItem.Topic, secondData); err == nil {
				a.Store(ackA.Sequence)
				b.Store(ackB.Sequence)
			}
		}
		published <- err
		return nil
	}
	c.tuning.beforeClock.Store(&store)
	report := func(first uint64) uint64 {
		if last := b.Load(); last != 0 {
			return max(first, last+1)
		}
		return first
	}
	c.tuning.streamFirst.Store(&report)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	hold := func() error {
		if b.Load() != 0 {
			<-release
		}
		return nil
	}
	c.tuning.beforeCommit.Store(&hold)
	if err := testwait.Receive(t, "an idle watch to store the two copies", published); err != nil {
		t.Fatalf("store the late copies: %v", err)
	}
	info, err := c.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	for i, input := range []contracts.GithubEnvelopeInput{firstInput, secondInput} {
		item, seq := firstItem, a.Load()
		if i == 1 {
			item, seq = secondItem, b.Load()
		}
		receipt, err := contracts.GitHubCIReceiptFirstForCopy(input, seq, bus.StreamEpoch(info.Created))
		if err != nil {
			t.Fatal(err)
		}
		c.publishReceipt(contracts.GitHubCIReceiptForDispatch(item, receipt))
	}
	span := fmt.Sprintf("%d..%d proved=false", a.Load(), b.Load())
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return strings.Contains(c.lossRanges(), span) }) {
		t.Fatalf("the false tail recorded loss ranges %s, want %s\n%s", c.lossRanges(), span, c.logs.String())
	}
	laneGap := func() *time.Time {
		t.Helper()
		var end *time.Time
		if err := c.pool.QueryRow(t.Context(), `select ci_lane_gap_to()`).Scan(&end); err != nil {
			t.Fatal(err)
		}
		return end
	}
	if laneGap() == nil {
		t.Fatal("the unproved tail left no lane gap, so statuses stored before it would read whole")
	}
	for range 3 {
		c.clock.set(time.Now().UTC())
		c.step.Run(t.Context(), time.Now().Add(5*time.Second))
	}
	if got := c.paths(); len(got) != 0 {
		t.Fatalf("the repair read %v while the late copies' apply was held, want nothing", got)
	}
	releaseOnce()
	c.awaitFloor(cievidence.CopiesStream, bus.DispatchCIDurable, b.Load())
	c.remove(floor, a.Load(), b.Load())
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(t.Context(), time.Now().Add(5*time.Second))
		return laneGap() == nil
	}) {
		t.Fatalf("the lane gap still ends at %v after both late copies applied and left the stream: loss ranges %s\n%s",
			laneGap(), c.lossRanges(), c.stepLogs.String())
	}
	if got := c.paths(); len(got) != 0 {
		t.Fatalf("the repair read %v for a tail whose copies all applied, want nothing", got)
	}
}
