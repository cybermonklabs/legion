//go:build testhooks

package delivery

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// copyRepairRig is a repair rig on the dedicated copy and receipt streams, with pull request number
// open at sha, whose copies are check runs of that head completed at at.
type copyRepairRig struct {
	*repairRig
	sha string
	at  time.Time
}

func newCopyRepairRig(t *testing.T, number int) *copyRepairRig {
	t.Helper()
	r := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour})
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybustest.DispatchCIDurable, cievidence.CopiesSubjects)
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)
	r.publisher.RawStream = cievidence.CopiesStream
	c := &copyRepairRig{repairRig: r, sha: repairSHA(number), at: time.Now().UTC().Truncate(time.Second)}
	r.openHead(number, c.sha)
	return c
}

func (c *copyRepairRig) seed(objectID int64) runSeed {
	return runSeed{id: objectID, suite: 70001, sha: c.sha, status: "completed", conclusion: "success", at: c.at}
}

// copy publishes a copy of objectID's check run under the delivery eventID, and returns the receipt
// for it and its sequence.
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
	receipt, err := contracts.GitHubCIReceiptForCopy(input, ack.Sequence, envoybustest.StreamEpoch(info.Created))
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

// lossRanges is every work row, in order, with whether the durable's proofs contain it
// (ci_loss_proved) and its phase.
func (c *copyRepairRig) lossRanges() string {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), `select first_seq, last_seq, ci_loss_proved(stream_epoch, first_seq, last_seq), phase
		from ci_loss_recovery order by first_seq, last_seq`)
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

// startFast runs the copy, receipt and repair lanes as StartDedicatedCIIntake does, on the rig's
// tuning, whose short waits let a copy come round five times in well under a second.
func (c *copyRepairRig) startFast() func() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(c.t.Context())
	connect := func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{c.url}, envoybustest.WithName(name))
	}
	stop, err := startDedicatedCIIntake(ctx, func() *ciIntakeTuning { return c.tuning }, connect, c.pool, storetest.RawLeases(c.t, c.pool), nil, CIWindow{})
	if err != nil {
		cancel()
		c.t.Fatal(err)
	}
	shutdown := func() { cancel(); stop() }
	c.t.Cleanup(shutdown)
	return shutdown
}

// failCommitOf makes the commit of every transaction that claims delivery's apply fail, as a
// serialization failure at commit does: the apply itself succeeds, so the intake parks nothing,
// not even when the copy comes alone after its fifth delivery, and hands the copy back each time.
func (c *copyRepairRig) failCommitOf(delivery string) {
	c.t.Helper()
	for _, statement := range []string{
		`create or replace function ledger_test_refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'the commit of % is refused', new.delivery_id using errcode = '40001'; end $$`,
		fmt.Sprintf(`create constraint trigger ledger_test_refuse_commit after insert on applied_deliveries
			deferrable initially deferred for each row when (new.delivery_id = '%s')
			execute function ledger_test_refuse_commit()`, delivery),
	} {
		if _, err := c.pool.Exec(c.t.Context(), statement); err != nil {
			c.t.Fatalf("make the commit of %s fail: %v", delivery, err)
		}
	}
}

func (c *copyRepairRig) awaitApplied(delivery string) {
	c.t.Helper()
	testwait.Until(c.t, fmt.Sprintf("the apply of %s to commit", delivery), func() (string, bool) {
		var applied bool
		err := c.pool.QueryRow(c.t.Context(), `select exists (select 1 from applied_deliveries where delivery_id = $1)`,
			delivery).Scan(&applied)
		return fmt.Sprintf("applied %t (%v)", applied, err), err == nil && applied
	})
}

func (c *copyRepairRig) copyConsumer() *natsgo.ConsumerInfo {
	c.t.Helper()
	info, err := c.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
	if err != nil {
		c.t.Fatal(err)
	}
	return info
}

// awaitRedelivered waits until the copy durable has delivered seq again at least times times.
func (c *copyRepairRig) awaitRedelivered(seq uint64, times int) {
	c.t.Helper()
	testwait.Until(c.t, fmt.Sprintf("copy %d to come round %d times", seq, times), func() (string, bool) {
		info := c.copyConsumer()
		return fmt.Sprintf("ack floor %d, %d redelivered", info.AckFloor.Stream, info.NumRedelivered),
			info.AckFloor.Stream < seq && info.NumRedelivered > 0 && c.failedCommits() >= times
	})
}

func (c *copyRepairRig) failedCommits() int {
	return strings.Count(c.logs.String(), "the commit of")
}

func (c *copyRepairRig) setCopyMaxAge(age time.Duration) {
	c.t.Helper()
	info, err := c.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		c.t.Fatal(err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = age, min(age, time.Minute)
	if _, err := c.js.UpdateStream(&config); err != nil {
		c.t.Fatalf("set the copy stream's age limit to %s: %v", age, err)
	}
}

func (c *copyRepairRig) setCopyMaxDeliver(limit int) {
	c.t.Helper()
	config := c.copyConsumer().Config
	config.MaxDeliver = limit
	if _, err := c.js.UpdateConsumer(cievidence.CopiesStream, &config); err != nil {
		c.t.Fatalf("set the copy durable's delivery limit to %d: %v", limit, err)
	}
}

// lostLogged reports whether the intake logged the lost-messages alert line for exactly first..last.
func (c *copyRepairRig) lostLogged(first, last uint64) bool {
	scanner := bufio.NewScanner(strings.NewReader(c.logs.String()))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var line struct {
			Msg   string `json:"msg"`
			First uint64 `json:"first_seq"`
			Last  uint64 `json:"last_seq"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == ciGapsLost && line.First == first && line.Last == last {
			return true
		}
	}
	return false
}

// repairReadWait bounds requireOneReadOf's wait for the repair's first read. A run that reads
// nothing then fails with its loss ranges, inside delivery_test's 60 s Bazel timeout, of which
// the TestMain's template can take 25 s; a run that reads does so within 2 s.
const repairReadWait = 15 * time.Second

// requireOneReadOf runs the repair until it reads, then runs it three times more, and requires one
// read in all, of object's check run, and the head whole again once the answer is applied. A work
// row of exactly the lost copy is contained in the durable's proofs (ci_loss_proved).
func (c *copyRepairRig) requireOneReadOf(object int64, lost uint64) {
	c.t.Helper()
	if !testwait.Holds(repairReadWait, testwait.Poll, func() bool {
		c.clock.set(time.Now().UTC())
		c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
		return len(c.paths()) > 0
	}) {
		c.t.Fatalf("the repair read nothing for copy %d, fetched and never applied: loss ranges %s\n%s\n%s",
			lost, c.lossRanges(), c.logs.String(), c.stepLogs.String())
	}
	for range 3 {
		c.clock.set(time.Now().UTC())
		c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
	}
	if got := c.paths(); !slices.Equal(got, []string{runRead(object)}) {
		c.t.Fatalf("the repair read %v, want one %s", got, runRead(object))
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return !hasReceiptGap(c.head(c.sha), "") }) {
		c.t.Fatalf("after the repair's answer the head still reads %+v", c.head(c.sha))
	}
	if want := fmt.Sprintf("%d..%d proved=true", lost, lost); !strings.Contains(c.lossRanges(), want) {
		c.t.Fatalf("loss ranges %s, want %s", c.lossRanges(), want)
	}
	if !c.lostLogged(lost, lost) {
		c.t.Fatalf("no %q line names copy %d\n%s", ciGapsLost, lost, c.logs.String())
	}
}

func (c *copyRepairRig) requireProofWithoutRead(lost uint64) {
	c.t.Helper()
	want := fmt.Sprintf("%d..%d proved=true", lost, lost)
	testwait.Until(c.t, fmt.Sprintf("the ledger to prove copy %d lost", lost), func() (string, bool) {
		ranges := c.lossRanges()
		return ranges, strings.Contains(ranges, want)
	})
	c.requireRetainedCopyIsNotRead(lost)
}

func (c *copyRepairRig) requireRetainedCopyIsNotRead(seq uint64) {
	c.t.Helper()
	if _, err := c.js.GetMsg(cievidence.CopiesStream, seq); err != nil {
		c.t.Fatalf("the copy stream no longer holds copy %d: %v", seq, err)
	}
	c.clock.set(time.Now().UTC())
	c.step.Run(c.t.Context(), time.Now().Add(5*time.Second))
	var authorized bool
	err := c.pool.QueryRow(c.t.Context(), `select exists (
		select 1 from ci_loss_recovery where first_seq=$1 and last_seq=$1
			and request_retained_through is not null and request_earliest_at is not null)`, int64(seq)).Scan(&authorized)
	if err != nil || authorized {
		c.t.Fatalf("request authority while copy %d remained = %t (%v), want false", seq, authorized, err)
	}
	if got := c.gh.Requests(); len(got) != 0 {
		c.t.Fatalf("repair while copy %d remained sent %v, want zero HTTP requests", seq, got)
	}
	c.t.Log("LEDGER RETAINED: 0 HTTP requests")
}

func (c *copyRepairRig) requireRetainedCopyIsNotReadAfterOneOldAnswer(seq uint64) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 5*time.Second)
	defer cancel()
	subject := "$JS.API.STREAM.INFO." + cievidence.CopiesStream
	relay := testnats.StartUnansweredRelayOn(c.t, c.url, subject)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		c.t.Fatal(err)
	}
	defer client.Close()
	control := testnats.Connect(c.t, c.url)
	defer control.Close()
	inbox := control.NewInbox()
	var sent atomic.Bool
	answer, err := control.Subscribe(inbox, func(msg *natsgo.Msg) {
		existing, err := control.RequestWithContext(ctx, subject, msg.Data)
		if err != nil {
			c.t.Error(err)
			return
		}
		var info struct {
			natsgo.StreamInfo
			Now time.Time `json:"ts"`
		}
		if err := json.Unmarshal(existing.Data, &info); err != nil {
			c.t.Error(err)
			return
		}
		if info.Now.IsZero() || info.State.FirstSeq > seq || info.State.LastSeq < seq {
			c.t.Errorf("the broker reported %+v at %v, want it to report retained copy %d", info.State, info.Now, seq)
			return
		}
		info.State.FirstSeq, info.State.Msgs = info.State.LastSeq+1, 0
		data, err := json.Marshal(info)
		if err != nil {
			c.t.Error(err)
			return
		}
		sent.Store(true)
		if err := msg.Respond(data); err != nil {
			c.t.Error(err)
		}
	})
	if err != nil {
		c.t.Fatal(err)
	}
	defer answer.Unsubscribe()
	if err := control.FlushWithContext(ctx); err != nil {
		c.t.Fatal(err)
	}
	relay.Misdirect(0, 1, inbox)
	original := c.publisher.Bus
	c.publisher.Bus = client
	defer func() { c.publisher.Bus = original }()
	c.requireRetainedCopyIsNotRead(seq)
	if !sent.Load() {
		c.t.Fatal("control: repair did not read the substituted first stream reply")
	}
}

func TestAnOlderUnappliedCopyCanReadOnlyAfterItLeavesTheStream(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 125)
	const object = 75001
	c.failCommitOf("the-older-copy")
	olderReceipt, older := c.copy("the-older-copy", object)
	newerReceipt, newer := c.copy("the-newer-copy", object)
	c.publishReceipt(olderReceipt)
	receiptSeq := c.publishReceipt(newerReceipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-newer-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(older, 7)
	if ranges := c.lossRanges(); ranges != "[]" {
		t.Fatalf("loss ranges %s while the durable still holds copy %d, want none", ranges, older)
	}
	c.requireRetainedCopyIsNotRead(older)
	c.remove(older)
	c.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, newer)
	c.requireOneReadOf(object, older)
}

func TestACopyADeliveryLimitPassedCanReadOnlyAfterItLeavesTheStream(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 126)
	const object, later, last = 76001, 76002, 76003
	c.failCommitOf("the-copy-past-the-limit")
	receipt, held := c.copy("the-copy-past-the-limit", object)
	c.copy("the-later-copy", later)
	receiptSeq := c.publishReceipt(receipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-later-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(held, 7)
	c.setCopyMaxDeliver(2)
	testwait.Until(t, fmt.Sprintf("the copy durable to drop copy %d at its delivery limit", held), func() (string, bool) {
		info := c.copyConsumer()
		return fmt.Sprintf("%d awaiting acknowledgement, ack floor %d", info.NumAckPending, info.AckFloor.Stream),
			info.NumAckPending == 0
	})
	c.setCopyMaxDeliver(-1)
	_, after := c.copy("the-copy-after-the-limit", last)
	c.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, after)
	if info := c.copyConsumer(); info.Config.MaxDeliver != -1 {
		t.Fatalf("the copy durable keeps a delivery limit of %d, want none", info.Config.MaxDeliver)
	}
	c.requireProofWithoutRead(held)
	c.requireRetainedCopyIsNotReadAfterOneOldAnswer(held)
	if _, err := c.pool.Exec(t.Context(), `update ci_loss_recovery
		set phase='unknown', unknown_reason='receipt_window_incomplete'
		where first_seq=$1 and last_seq=$1`, int64(held)); err != nil {
		t.Fatal(err)
	}
	c.remove(held)
	c.requireOneReadOf(object, held)
}

func TestAnExpiredFetchedCopyWaitsForARetainedRedelivery(t *testing.T) {
	t.Parallel()
	const wantGrant = true
	const object = 79001
	const deliveryID = "needs-repair-with-a-retained-redelivery"
	c := newCopyRepairRig(t, 129)
	c.failCommitOf(deliveryID)
	receipt, expired := c.copy(deliveryID, object)
	_, applied := c.copy("the-later-committed-copy", object+1)
	receiptSeq := c.publishReceipt(receipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-later-committed-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(expired, 3)
	_, retained := c.copy(deliveryID, object)
	c.remove(expired)
	c.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, applied)
	wantWatermark := int64(0)
	wantGets := 0
	if wantGrant {
		wantWatermark, wantGets = int64(retained), 1
	}
	testwait.Until(t, "the watcher to record the exact removed range and its request watermark", func() (string, bool) {
		var proved bool
		var watermark int64
		err := c.pool.QueryRow(t.Context(), `select ci_loss_proved(stream_epoch, first_seq, last_seq), coalesce(request_retained_through, 0)
			from ci_loss_recovery where first_seq=$1 and last_seq=$1`, int64(expired)).Scan(&proved, &watermark)
		return fmt.Sprintf("proved %t, watermark %d: %v", proved, watermark, err), err == nil && proved && watermark == wantWatermark
	})
	position, err := readCIPosition(t.Context(), c.pool, envoybustest.DispatchCICopiesPosition, false)
	if err != nil || !position.stored || position.lastAppliedSeq != applied || position.lastAppliedSeq >= retained {
		t.Fatalf("the applied position = %d (%v), want %d, short of retained redelivery %d", position.lastAppliedSeq, err, applied, retained)
	}
	if floor := c.copyConsumer().AckFloor.Stream; floor != applied {
		t.Fatalf("the durable's acknowledgement floor = %d, want %d before redelivery %d", floor, applied, retained)
	}
	if _, err := c.js.GetMsg(cievidence.CopiesStream, retained); err != nil {
		t.Fatalf("the redelivery %d is not retained: %v", retained, err)
	}
	proxy := testnats.StartProxy(t, c.url)
	client, err := bus.Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c.publisher.Bus = client
	c.clock.set(time.Now().UTC())
	c.step.Run(t.Context(), time.Now().Add(5*time.Second))
	gets, info := 0, 0
	for _, request := range proxy.Traffic().APIRequests {
		switch request.Subject {
		case "$JS.API.STREAM.MSG.GET." + cievidence.CopiesStream:
			gets++
		case "$JS.API.STREAM.INFO." + cievidence.CopiesStream:
			info++
		}
	}
	charged, total := len(c.callers()), len(c.gh.Requests())
	if gets != wantGets || charged != 0 || total != 0 {
		t.Fatalf("retained redelivery sent %d copy GETs, %d charged / %d total GitHub requests, want %d copy GETs and no HTTP", gets, charged, total, wantGets)
	}
	t.Logf("LEDGER WIRE retained_redelivery grant=%t nats_copy_get=%d nats_copy_info=%d github_charged=%d github_total=%d", wantGrant, gets, info, charged, total)
}

func TestACopyExpiresAfterADifferentObjectIsApplied(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 128)
	const object, later = 78001, 78002
	c.failCommitOf("the-copy-that-expires")
	receipt, lost := c.copy("the-copy-that-expires", object)
	laterReceipt, applied := c.copy("the-different-copy", later)
	c.publishReceipt(receipt)
	receiptSeq := c.publishReceipt(laterReceipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	stop := c.startFast()
	defer stop()
	c.awaitApplied("the-different-copy")
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(lost, 3)
	position, err := readCIPosition(t.Context(), c.pool, envoybustest.DispatchCICopiesPosition, false)
	if err != nil || !position.stored || position.lastAppliedSeq != applied {
		t.Fatalf("before expiry the durable's applied position is %d (%v), want %d", position.lastAppliedSeq, err, applied)
	}
	c.requireRetainedCopyIsNotRead(lost)
	c.setCopyMaxAge(time.Second)
	testwait.Until(t, fmt.Sprintf("copy %d to expire from the stream", lost), func() (string, bool) {
		info, err := c.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("first %d, last %d", info.State.FirstSeq, info.State.LastSeq), info.State.FirstSeq > lost
	})
	c.setCopyMaxAge(0)
	c.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, applied)
	c.requireOneReadOf(object, lost)
	if charged, total := len(c.callers()), len(c.gh.Requests()); charged != 3 || total != 3 {
		t.Fatalf("expiry repair sent %d charged / %d total HTTP requests, want one object read and two credential requests", charged, total)
	}
	t.Logf("LEDGER EXPIRED: one object read for %d, none for %d, 3 charged / 3 total including credentials", object, later)
}

// TestTheRepairReadsACopyFetchedAndNeverAppliedThatExpires pins the plain case: the lane fetches a
// copy whose commit fails each time, and the copy reaches the stream's age limit before any apply
// of it commits. No copy follows it, so the durable's acknowledgement floor stops at the lost copy
// itself. The lane proves it lost from its fetch record, and the repair reads its check run once.
// Mutants: no fetch record (the work row is not proved; fails); the floor read as passing only the
// sequences below it (the copy at the floor is never judged; fails).
func TestTheRepairReadsACopyFetchedAndNeverAppliedThatExpires(t *testing.T) {
	t.Parallel()
	c := newCopyRepairRig(t, 127)
	const object = 77001
	stop := c.startFast()
	defer stop()
	c.copy("the-copy-before-expiry", object+1)
	c.awaitApplied("the-copy-before-expiry")
	c.failCommitOf("the-copy-that-expires")
	receipt, lost := c.copy("the-copy-that-expires", object)
	receiptSeq := c.publishReceipt(receipt)
	c.set(runRead(object), http.StatusOK, c.seed(object).json())
	c.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, receiptSeq)
	c.awaitRedelivered(lost, 3)
	c.setCopyMaxAge(time.Second)
	testwait.Until(t, fmt.Sprintf("copy %d to leave the stream", lost), func() (string, bool) {
		info, err := c.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("first %d, last %d", info.State.FirstSeq, info.State.LastSeq), info.State.FirstSeq > lost
	})
	c.setCopyMaxAge(0)
	c.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, lost)
	if info, err := c.js.StreamInfo(cievidence.CopiesStream); err != nil || info.State.LastSeq != lost {
		t.Fatalf("the copy stream's last sequence is %d (%v), want the lost copy %d", info.State.LastSeq, err, lost)
	}
	c.requireOneReadOf(object, lost)
}

// noFetchRows makes the copy lane's fetch record write nothing, as a build before ci_copy_fetches
// does.
func (r *durableGapRig) noFetchRows() {
	r.t.Helper()
	for _, statement := range []string{
		`create or replace function ledger_test_no_fetch_rows() returns trigger language plpgsql as $$
		begin return null; end $$`,
		`create trigger ledger_test_no_fetch_rows before insert on ci_copy_fetches
			for each row execute function ledger_test_no_fetch_rows()`,
	} {
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("make the fetch record write nothing: %v", err)
		}
	}
}

// handBackAndExpire runs the lane until it applies floorID's copy, then publishes firstID's and
// lastID's copies with every commit failing, so the lane fetches both and hands them back, and lets
// the stream drop them with nothing after them. It returns their sequences.
func (r *durableGapRig) handBackAndExpire(floorID, firstID, lastID int64) (first, last uint64) {
	r.t.Helper()
	r.run()
	r.awaitFloor(r.copy(floorID))
	failingCommits(r.ciRig)
	first = r.copy(firstID)
	last = r.copy(lastID)
	testwait.Until(r.t, "the lane to fetch both copies and hand them back", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d, %d redelivered", info.Delivered.Stream, info.NumRedelivered),
			info.Delivered.Stream >= last && info.NumRedelivered > 0
	})
	r.expire(last)
	return first, last
}

// unionOf is the copies ranges name, in order, as a list of disjoint, non-adjacent ranges.
func unionOf(ranges []durableGapRange) []durableGapRange {
	sorted := slices.Clone(ranges)
	slices.SortFunc(sorted, func(a, b durableGapRange) int { return int(a.first - b.first) })
	var union []durableGapRange
	for _, g := range sorted {
		if n := len(union); n > 0 && g.first <= union[n-1].last+1 {
			union[n-1].last = max(union[n-1].last, g.last)
			continue
		}
		union = append(union, g)
	}
	return union
}

// TestAHandedBackCopyThatExpiresIsProvedLostOnce pins the fetch record beside the tail that a
// hand-back starts (TestAHandedBackCopyThatExpiresWithNothingAfterItIsAnUnprovedTail): the lane's
// last copies are handed back and expire with nothing after them, so the tail runs from the first
// of them, and their fetch rows prove the same copies lost once the floor passes them. Rows may
// overlap (design r8 §6.3): the gap rows name exactly first..last, the durable's proofs hold all of
// it, every work row is contained in those proofs (ci_loss_proved), and the gap counter counts each
// copy once, whether the floor passes both copies in one watch or in two.
// Mutant: no fetch record (the span stays unproved; fails).
func TestAHandedBackCopyThatExpiresIsProvedLostOnce(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	first, last := r.handBackAndExpire(91251, 91252, 91253)
	span := []durableGapRange{{int64(first), int64(last)}}
	copies := int64(last - first + 1)
	testwait.Until(t, "the fetch rows to prove the handed-back copies lost", func() (string, bool) {
		gaps, proved, loss := r.ranges("ci_event_gaps"), r.proved("ci_event_gaps"), r.ranges("ci_loss_recovery")
		unproved := r.ranges("ci_loss_recovery where not ci_loss_proved(stream_epoch, first_seq, last_seq)")
		counted := ciMetricValue(t, r.meters, "envoy_dispatch_ci_intake_gap_copies_total")
		return fmt.Sprintf("gaps %v (proved %v), work rows %v (unproved %v), %d copies counted", gaps, proved, loss, unproved, counted),
			slices.Equal(unionOf(gaps), span) && slices.Equal(unionOf(proved), span) && slices.Equal(unionOf(loss), span) &&
				len(unproved) == 0 && counted == copies
	})
}

// TestACopyTheStreamDropsWhileTheLaneHoldsItIsAppliedNotLost pins the batch in hand: the lane
// fetches a copy, and the stream drops it before the watch reads the durable's floor, so the floor
// has passed the copy's fetch row when the watch judges it. The lane still applies the copy it
// holds, so no gap row or loss range names the copy, and the commit clears its row. Mutant: the
// watch judges the batch it holds (a proved gap row over the copy; fails).
func TestACopyTheStreamDropsWhileTheLaneHoldsItIsAppliedNotLost(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	r.run()
	floor := r.copy(91261)
	r.awaitFloor(floor)
	held := floor + 1
	var dropped, passed atomic.Bool
	r.onceBeforeRead(true, func() {
		if err := r.js.DeleteMsg(cievidence.CopiesStream, held); err != nil {
			return
		}
		dropped.Store(true)
		passed.Store(testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			info, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
			return err == nil && info.AckFloor.Stream >= held
		}))
	})
	if seq := r.copy(91262); seq != held {
		t.Fatalf("the copy took sequence %d, want %d", seq, held)
	}
	r.requireRecorded(91262)
	if !dropped.Load() || !passed.Load() {
		t.Fatalf("control: the stream dropped copy %d %t, the floor passed it before the watch read it %t; want both", held, dropped.Load(), passed.Load())
	}
	testwait.Until(t, "the commit to clear the held copy's fetch row", func() (string, bool) {
		var rows int
		err := r.pool.QueryRow(t.Context(), `select count(*) from ci_copy_fetches`).Scan(&rows)
		return fmt.Sprintf("%d fetch rows (%v)", rows, err), err == nil && rows == 0
	})
	if gaps, loss := r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Fatalf("the lane recorded gap rows %v and loss ranges %v for a copy it applied, want none", gaps, loss)
	}
}

// ledgerEpochState is one stream epoch's gap rows read as the lane evidence model reads them: L,
// the union of its measured rows; P, the union of its durable proofs (ci_lane_proved); and U, the
// part of L outside P.
func ledgerEpochState(t *testing.T, ctx context.Context, q store.Queryer, epoch int64) string {
	t.Helper()
	var state string
	if err := q.QueryRow(ctx, `with s as (
			select coalesce(range_agg(int8range(first_seq, last_seq, '[]')) filter (where not unmeasured and first_seq <= last_seq),
				'{}'::int8multirange) as l, ci_lane_proved($1) as p
			from ci_event_gaps where stream_epoch = $1
		)
		select 'L=' || l::text || ' P=' || p::text || ' U=' || (l - p)::text from s`, epoch).Scan(&state); err != nil {
		t.Fatalf("read the evidence of epoch %d: %v", epoch, err)
	}
	return state
}

// TestAFetchedRunOverlappingAnotherGapRowCountsEachCopyOnce pins a fetched_not_applied run beside
// the other rows of its stream epoch that name copies (design r8 §6.3 item 3). Each observation is
// its own row, and rows may overlap: the union of the epoch's measured rows (L), the durable's
// proofs (P) and the part outside them (U) are what the lane reads, and the counter counts the
// growth of the union, so each copy is counted once. The cases are a handed-back tail of another
// extent in the same watch and in an earlier one, a held jump of another extent, and a ci-purge
// row the run holds whole or that reaches past the run.
// Mutants: a run stored unmeasured or unproved (P loses the run; fails); a run counted by its own
// extent rather than by the union's growth (the count is too high; fails).
func TestAFetchedRunOverlappingAnotherGapRowCountsEachCopyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	at := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	gap := func(epoch int64, first, last uint64, reason string) ciGap {
		return ciGap{epoch: epoch, firstSeq: first, lastSeq: last, count: last - first + 1, from: at, to: at.Add(time.Minute),
			reason: reason, proved: reason == ciGapFetchedNotApplied}
	}
	save := func(epoch int64, gaps ...ciGap) uint64 {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		inserted, _, _, err := storeCIGaps(ctx, tx, ciGapFinding{gaps: gaps})
		if err != nil {
			t.Fatal(err)
		}
		counted, err := countCIGaps(ctx, tx, at, inserted, []int64{epoch})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		var copies uint64
		for _, g := range counted {
			copies += g.count
		}
		return copies
	}
	purge := func(epoch, first, last int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured, reason)
			values ($1, $2, $3, $4, $4, $4, true, false, 'operator_purge')`, epoch, first, last, at); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		name   string
		write  func(epoch int64) uint64
		state  string
		copies uint64
	}{
		{"a tail of another extent in the same watch", func(e int64) uint64 {
			return save(e, gap(e, 11, 12, ciGapFetchedNotApplied), gap(e, 11, 13, ciGapRetentionTail))
		}, "L={[11,14)} P={[11,13)} U={[13,14)}", 3},
		{"a tail an earlier watch recorded", func(e int64) uint64 {
			return save(e, gap(e, 11, 13, ciGapRetentionTail)) + save(e, gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "L={[11,14)} P={[11,13)} U={[13,14)}", 3},
		{"a held jump of another extent in the same watch", func(e int64) uint64 {
			return save(e, gap(e, 11, 11, ciGapFetchedNotApplied), gap(e, 11, 12, ciGapUnattributedJump))
		}, "L={[11,13)} P={[11,12)} U={[12,13)}", 2},
		{"a purge row the run holds whole", func(e int64) uint64 {
			purge(e, 11, 11)
			return save(e, gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "L={[11,13)} P={[11,13)} U={}", 2},
		{"a purge row that reaches past the run", func(e int64) uint64 {
			purge(e, 10, 11)
			return save(e, gap(e, 11, 12, ciGapFetchedNotApplied))
		}, "L={[10,13)} P={[11,13)} U={[10,11)}", 3},
	} {
		epoch := 1_797_000_000_100_000 + int64(i)
		copies := tc.write(epoch)
		if got := ledgerEpochState(t, ctx, pool, epoch); got != tc.state {
			t.Errorf("%s: the epoch reads %s, want %s", tc.name, got, tc.state)
		}
		if copies != tc.copies {
			t.Errorf("%s: the counter counted %d copies, want %d", tc.name, copies, tc.copies)
		}
	}
}

// TestTheJudgeReportsEachFetchedCopyTheFloorPassedUnappliedOnce pins judgeCopyFetches on one
// stream epoch's rows at the floor 8. Two consecutive copies with no claim of their own kind are
// one run of two copies, though the first one's delivery has a claim of another effect. A copy
// whose claim stands with no hold pending is applied, and a parked copy is not lost. A copy whose
// claim still waits on a hold is lost, so the repair reads its object once though the hold may yet
// finish. The floor passed the copy at the floor itself. A copy above the floor keeps its row
// unjudged, and a row of an older epoch is deleted unjudged. A copy in the batch the watch judges
// keeps its row, since the lane may still apply it, and is reported once a later judgement no
// longer holds it. A third judgement at the same floor reports nothing. Each run is the durable's
// proof, timed by its copies' publish times. Mutants: a merged run counted as one message; a claim
// of any effect read as the copy's apply; a pending hold read as applied; a parked copy reported
// lost; the copy at the floor left unjudged; the batch in hand judged; a run not marked proved
// (each fails).
func TestTheJudgeReportsEachFetchedCopyTheFloorPassedUnappliedOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	const epoch, older int64 = 1_797_000_000_000_002, 1_797_000_000_000_001
	at := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		epoch, seq int64
		guid, kind string
	}{
		{epoch, 1, "in-hand", "check_run"},
		{older, 2, "older-epoch", "check_run"},
		{epoch, 3, "lost-first", "check_run"},
		{epoch, 4, "lost-second", "check_run"},
		{epoch, 5, "applied", "check_run"},
		{epoch, 6, "held", "status"},
		{epoch, 7, "parked", "check_suite"},
		{epoch, 8, "at-the-floor", "workflow_run"},
		{epoch, 9, "above-the-floor", "check_run"},
	} {
		if _, err := pool.Exec(ctx, `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
			values ($1, $2, $3, $4, $5)`, row.epoch, row.seq, row.guid, row.kind, at.Add(time.Duration(row.seq)*time.Minute)); err != nil {
			t.Fatalf("record copy %d: %v", row.seq, err)
		}
	}
	for _, statement := range []string{
		`insert into applied_deliveries (delivery_id, effect) values ('applied', 'ci_check_run'), ('held', 'ci_status'), ('lost-first', 'ci_status')`,
		`insert into ci_event_held (delivery_id, effect) values ('held', 'ci_status')`,
		fmt.Sprintf(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
			values (%d, 7, 'check_suite', 'envoy.ci.copies.check_suite', 'parked', 'poison', '{}', now())`, epoch),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the claims: %v", err)
		}
	}
	judge := func(inHand ...uint64) string {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		gaps, err := judgeCopyFetches(ctx, tx, epoch, 8, inHand)
		if err != nil {
			t.Fatalf("judge the fetched copies: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		lines := make([]string, len(gaps))
		for i, gap := range gaps {
			lines[i] = fmt.Sprintf("%d %d..%d count=%d %s..%s %s proved=%t", gap.epoch, gap.firstSeq, gap.lastSeq, gap.count,
				gap.from.UTC().Format("15:04"), gap.to.UTC().Format("15:04"), gap.reason, gap.proved)
		}
		return strings.Join(lines, "; ")
	}
	want := fmt.Sprintf("%d 3..4 count=2 20:03..20:04 fetched_not_applied proved=true; %d 6..6 count=1 20:06..20:06 fetched_not_applied proved=true; "+
		"%d 8..8 count=1 20:08..20:08 fetched_not_applied proved=true", epoch, epoch, epoch)
	if got := judge(1); got != want {
		t.Fatalf("the judgement at floor 8 with copy 1 in hand reported %q, want %q", got, want)
	}
	if got, want := judge(), fmt.Sprintf("%d 1..1 count=1 20:01..20:01 fetched_not_applied proved=true", epoch); got != want {
		t.Fatalf("the second judgement at floor 8, with copy 1 no longer in hand, reported %q, want %q", got, want)
	}
	if got := judge(); got != "" {
		t.Fatalf("the third judgement at floor 8 reported %q, want nothing", got)
	}
	var kept string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(stream_epoch || ':' || stream_seq, ','), '') from ci_copy_fetches`).Scan(&kept); err != nil ||
		kept != fmt.Sprintf("%d:9", epoch) {
		t.Fatalf("the rows after the judgement are %q (%v), want only %d:9", kept, err, epoch)
	}
}

// ledgerOlderWriter is the copy lane's writer of the release before this one, which keeps no fetch
// record: an image rollback runs it.
var ledgerOlderWriter = cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration - 1}

// ledgerStore opens a store whose copy lane this release bound on epoch 1 at copy 5
// (laneWriterBound) an hour before the now it returns.
func ledgerStore(t *testing.T) (*store.Pool, time.Time) {
	t.Helper()
	pool, now := storetest.Open(t).Pool, time.Now().UTC().Truncate(time.Microsecond)
	laneWriterBound(t, t.Context(), pool, now.Add(-time.Hour))
	return pool, now
}

// ledgerFetch records the fetch of copy seq of epoch, a check run of the delivery guid published at
// published, as the copy lane's fetch record writes it.
func ledgerFetch(t *testing.T, pool *store.Pool, epoch, seq int64, guid string, published time.Time) {
	t.Helper()
	laneWriterExec(t, t.Context(), pool, `insert into ci_copy_fetches (stream_epoch, stream_seq, delivery_guid, kind, published_at)
		values ($1, $2, $3, 'check_run', $4)`, epoch, seq, guid, published)
}

// ledgerReading is a reading of epoch 1 whose copy durable acknowledged through floor, taken at now,
// with the copies inHand in the batch the watch judges.
func ledgerReading(floor uint64, now time.Time, inHand ...uint64) ciStreamReading {
	reading := ciStreamReading{epoch: 1, consumerCreated: 7, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: max(floor, 5),
		ackFloor: floor, now: now}
	for _, seq := range inHand {
		reading.deliveries = append(reading.deliveries, ciDelivery{seq: seq, published: now})
	}
	return reading
}

// ledgerWatch runs this release's watch of the copy lane over reading, with memory.
func ledgerWatch(ctx context.Context, pool *store.Pool, memory ciLaneMemory, reading ciStreamReading) (ciGapFinding, []ciGap, error) {
	return watchCIPositionAs(ctx, pool, envoybustest.DispatchCICopiesPosition, laneWriterLockOnly, memory,
		func(context.Context, ciPosition) (ciStreamReading, error) { return reading, nil }, reading.now)
}

// ledgerGaps is every gap row, in order, as epoch:first..last reason, with proved and unmeasured
// when they hold, and the row's gap_from and gap_to.
func ledgerGaps(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select stream_epoch, first_seq, last_seq, coalesce(reason, ''), durable_proved, unmeasured, gap_from, gap_to
		from ci_event_gaps order by stream_epoch, first_seq, last_seq, id`)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var epoch, first, last int64
		var reason string
		var proved, unmeasured bool
		var from, to time.Time
		if err := row.Scan(&epoch, &first, &last, &reason, &proved, &unmeasured, &from, &to); err != nil {
			return "", err
		}
		line := fmt.Sprintf("%d:%d..%d %s", epoch, first, last, reason)
		if proved {
			line += " proved"
		}
		if unmeasured {
			line += " unmeasured"
		}
		return line + fmt.Sprintf(" %s..%s", from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return gaps
}

func ledgerSpan(epoch, first, last int64, reason string, from, to time.Time, marks ...string) string {
	line := fmt.Sprintf("%d:%d..%d %s", epoch, first, last, reason)
	for _, mark := range marks {
		line += " " + mark
	}
	return line + fmt.Sprintf(" %s..%s", from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano))
}

// ledgerFetchRows is every fetch row as epoch:seq, in order.
func ledgerFetchRows(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var rows string
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(stream_epoch || ':' || stream_seq, ',' order by stream_epoch, stream_seq), '')
		from ci_copy_fetches`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// ledgerHold is the lane hold (ci_lane_gap_to), or the zero time when nothing holds.
func ledgerHold(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var hold *time.Time
	if err := pool.QueryRow(t.Context(), `select ci_lane_gap_to()`).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	if hold == nil {
		return time.Time{}
	}
	return hold.UTC()
}

// ledgerCounted is what the rows a watch counted added: copies newly named, and rows of unknown
// extent, as the intake's counters add them; and the reason each logs.
func ledgerCounted(recorded []ciGap) (copies, unknown uint64, reasons []string) {
	for _, gap := range recorded {
		copies += gap.count
		if gap.unknownExtent {
			unknown++
		}
		reasons = append(reasons, gap.reason)
	}
	return copies, unknown, reasons
}

// TestTheFirstWatchAfterAnOlderWriterRecordsItsFetchRowsAsAnUnverifiedSpan pins POLL ruling C for
// the fetch record (design r8 §6.3, N8): after an image rollback, the older release fetches and
// applies copies without fetch rows and never clears the rows this release left, and
// PruneAppliedDeliveries can then remove an applied copy's claim. So the first watch of this
// release after an older writer took the lane (cievents.TakeCILane reports a lower generation)
// deletes every fetch row unjudged and records, for each stream epoch they named, one
// fetch_ledger_unverified row over their span: unmeasured, not a proof, from the epoch's start to
// the watch's time. It counts as one row of unknown extent and no copy, writes no work row, and
// holds the lane to its gap_to. The copy's claim is (1) retained or (2) pruned before the roll
// forward: the same outcome.
// Red at #14165′: no fetch record. Mutants: no fence (the pruned claim gives a fetched_not_applied
// proof, the retained one no row; fails); the resolution after the judge (the judge deletes the
// rows first and proves copy 7 lost; fails).
func TestTheFirstWatchAfterAnOlderWriterRecordsItsFetchRowsAsAnUnverifiedSpan(t *testing.T) {
	t.Parallel()
	for _, claim := range []string{"retained", "pruned"} {
		t.Run(claim, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, now := ledgerStore(t)
			ledgerFetch(t, pool, 1, 7, "copy-7", now.Add(-50*time.Minute))
			if claim == "retained" {
				laneWriterExec(t, ctx, pool, `insert into applied_deliveries (delivery_id, effect) values ('copy-7', 'ci_check_run')`)
			}
			if prior, err := laneWriterTake(ctx, pool, ledgerOlderWriter); err != nil || prior != cievents.CILaneGeneration {
				t.Fatalf("the older writer's take: prior %d, %v; want this release's generation %d", prior, err, cievents.CILaneGeneration)
			}
			_, recorded, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(10, now))
			if err != nil {
				t.Fatalf("the first watch after the older writer: %v", err)
			}
			want := []string{ledgerSpan(1, 7, 7, "fetch_ledger_unverified", time.UnixMicro(1), now, "unmeasured")}
			if got := ledgerGaps(t, pool); !slices.Equal(got, want) {
				t.Errorf("the gap rows are %q, want %q", got, want)
			}
			if copies, unknown, reasons := ledgerCounted(recorded); copies != 0 || unknown != 1 ||
				!slices.Equal(reasons, []string{"fetch_ledger_unverified"}) {
				t.Errorf("the watch counted %d copies and %d rows of unknown extent, logging %q; want 0, 1 and fetch_ledger_unverified", copies, unknown, reasons)
			}
			if rows := ledgerFetchRows(t, pool); rows != "" {
				t.Errorf("the fetch rows after the watch are %q, want none", rows)
			}
			if _, work := laneWriterRows(t, ctx, pool); work != 0 {
				t.Errorf("the watch wrote %d work rows, want none", work)
			}
			if hold := ledgerHold(t, pool); !hold.Equal(now) {
				t.Errorf("the lane hold reads %s, want the unverified span's gap_to %s", hold, now)
			}
		})
	}
}

// TestASecondRollbackInOneEpochKeepsItsOwnUnverifiedSpan pins InsertCIGap's identity for a
// fetch_ledger_unverified row (POLL ruling of 02:35Z, option a): a second rollback and roll forward
// in the same epoch, whose fetch rows name the same copy, records a row of its own with its own
// gap_to, and the hold moves to the later cutoff. Mutant: a constant gap_to (the second row is the
// first one's duplicate, and the hold stays at the first cutoff; fails).
func TestASecondRollbackInOneEpochKeepsItsOwnUnverifiedSpan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, now := ledgerStore(t)
	first, second := now.Add(-10*time.Minute), now
	for _, at := range []time.Time{first, second} {
		ledgerFetch(t, pool, 1, 7, "copy-7", now.Add(-50*time.Minute))
		if _, err := laneWriterTake(ctx, pool, ledgerOlderWriter); err != nil {
			t.Fatalf("the older writer's take: %v", err)
		}
		if _, _, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(10, at)); err != nil {
			t.Fatalf("the watch at %s: %v", at, err)
		}
	}
	want := []string{
		ledgerSpan(1, 7, 7, "fetch_ledger_unverified", time.UnixMicro(1), first, "unmeasured"),
		ledgerSpan(1, 7, 7, "fetch_ledger_unverified", time.UnixMicro(1), second, "unmeasured"),
	}
	if got := ledgerGaps(t, pool); !slices.Equal(got, want) {
		t.Errorf("the gap rows are %q, want %q", got, want)
	}
	if hold := ledgerHold(t, pool); !hold.Equal(second) {
		t.Errorf("the lane hold reads %s, want the second cutoff %s", hold, second)
	}
}

// TestTheUnverifiedSpansOfTwoEpochsAreTwoObservations pins the resolution per stream epoch: fetch
// rows of epochs 1 and 2 left before a rollback give one fetch_ledger_unverified row each, from
// each epoch's own start, and the watch counts both. Mutant: one row for all epochs (fails).
func TestTheUnverifiedSpansOfTwoEpochsAreTwoObservations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, now := ledgerStore(t)
	ledgerFetch(t, pool, 1, 7, "copy-7", now.Add(-50*time.Minute))
	ledgerFetch(t, pool, 1, 8, "copy-8", now.Add(-49*time.Minute))
	ledgerFetch(t, pool, 2, 3, "copy-2-3", now.Add(-40*time.Minute))
	if _, err := laneWriterTake(ctx, pool, ledgerOlderWriter); err != nil {
		t.Fatalf("the older writer's take: %v", err)
	}
	_, recorded, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(10, now))
	if err != nil {
		t.Fatalf("the first watch after the older writer: %v", err)
	}
	want := []string{
		ledgerSpan(1, 7, 8, "fetch_ledger_unverified", time.UnixMicro(1), now, "unmeasured"),
		ledgerSpan(2, 3, 3, "fetch_ledger_unverified", time.UnixMicro(2), now, "unmeasured"),
	}
	if got := ledgerGaps(t, pool); !slices.Equal(got, want) {
		t.Errorf("the gap rows are %q, want %q", got, want)
	}
	if copies, unknown, _ := ledgerCounted(recorded); copies != 0 || unknown != 2 {
		t.Errorf("the watch counted %d copies and %d rows of unknown extent, want 0 and 2", copies, unknown)
	}
}

// TestAnotherWriterThatTakesTheLaneFirstAfterAnOlderWriterFencesTheFetchRows pins POLL ruling C for
// every writer of the copy lane (design r8 §6.3, N8): the repair pass of each delivery reconcile and
// ci-purge take the lane too, and after a rollback either may take it before the intake's first
// watch. The writer that first finds a generation below the fetch record's turns the rows the older
// release left into an unverified span, by the database's clock; the intake's next watch then
// finds this release's generation, judges none of those rows, and counts the span once under its
// own reason. Copy 7 has no claim, so a watch that judged its row would prove it lost.
func TestAnotherWriterThatTakesTheLaneFirstAfterAnOlderWriterFencesTheFetchRows(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{cievents.CILaneRepair, cievents.CILanePurge} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, now := ledgerStore(t)
			ledgerFetch(t, pool, 1, 7, "copy-7", now.Add(-50*time.Minute))
			if _, err := laneWriterTake(ctx, pool, ledgerOlderWriter); err != nil {
				t.Fatalf("the older writer's take: %v", err)
			}
			before := ledgerClock(t, pool)
			first := cievents.CILaneWriter{Writer: writer, Generation: cievents.CILaneGeneration}
			if prior, err := laneWriterTake(ctx, pool, first); err != nil || prior != ledgerOlderWriter.Generation {
				t.Fatalf("the %s take: prior %d, %v; want the older generation %d", writer, prior, err, ledgerOlderWriter.Generation)
			}
			after := ledgerClock(t, pool)
			_, recorded, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(10, now))
			if err != nil {
				t.Fatalf("the intake's watch after the %s take: %v", writer, err)
			}
			rows, err := pool.Query(ctx, `select stream_epoch, first_seq, last_seq, coalesce(reason, ''), unmeasured, durable_proved,
				gap_from, gap_to from ci_event_gaps order by id`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []string
			var cutoff time.Time
			for rows.Next() {
				var epoch, firstSeq, lastSeq int64
				var reason string
				var unmeasured, proved bool
				var from time.Time
				if err := rows.Scan(&epoch, &firstSeq, &lastSeq, &reason, &unmeasured, &proved, &from, &cutoff); err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%d:%d..%d %s unmeasured=%t proved=%t from=%s", epoch, firstSeq, lastSeq, reason,
					unmeasured, proved, from.UTC().Format(time.RFC3339Nano)))
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			want := []string{fmt.Sprintf("1:7..7 fetch_ledger_unverified unmeasured=true proved=false from=%s",
				time.UnixMicro(1).UTC().Format(time.RFC3339Nano))}
			if !slices.Equal(got, want) {
				t.Fatalf("the gap rows are %q, want %q: the %s take must fence the fetch rows the older release left", got, want, writer)
			}
			if cutoff.Before(before) || cutoff.After(after) {
				t.Errorf("the unverified span's gap_to is %s, want the %s take's clock, within %s..%s", cutoff, writer, before, after)
			}
			if copies, unknown, reasons := ledgerCounted(recorded); copies != 0 || unknown != 1 ||
				!slices.Equal(reasons, []string{"fetch_ledger_unverified"}) {
				t.Errorf("the watch counted %d copies and %d rows of unknown extent, logging %q; want 0, 1 and fetch_ledger_unverified", copies, unknown, reasons)
			}
			if fetched := ledgerFetchRows(t, pool); fetched != "" {
				t.Errorf("the fetch rows after the watch are %q, want none", fetched)
			}
			if _, work := laneWriterRows(t, ctx, pool); work != 0 {
				t.Errorf("the lane wrote %d work rows, want none", work)
			}
		})
	}
}

// ledgerClock reads the database's clock.
func ledgerClock(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// TestAWatchWithNoOlderWriterJudgesItsFetchRows pins the no-rollback control and BND-5 for a
// ledger verdict (design r8 §4.8, N2): with no older writer since this release's last watch, a
// fetch row the floor passed unapplied is judged, a fetched_not_applied proof from its publish time
// P to the same, and its work row is observed at the watch's time J, not P. A second run in the
// same epoch, adjacent to the first, makes a work row spanning both proved by containment (R-7),
// while one copy past them is not. A work row already stored with the first run's key and a larger
// watermark keeps it: the run's insert writes nothing (I7).
// Red at #14165′: no fetch record. Mutants: the fence applied on every watch (an unverified span;
// fails); observed_at from the publish time (fails); a run not proved (ci_loss_proved false; fails).
func TestAWatchWithNoOlderWriterJudgesItsFetchRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, now := ledgerStore(t)
	p11, p12 := now.Add(-50*time.Minute), now.Add(-49*time.Minute)
	laneWriterExec(t, ctx, pool, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		values (1, 11, 12, 30, $1, $2, 'waiting')`, p11, now.Add(-time.Hour))
	ledgerFetch(t, pool, 1, 11, "copy-11", p11)
	ledgerFetch(t, pool, 1, 12, "copy-12", p12)
	_, recorded, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(12, now))
	if err != nil {
		t.Fatalf("the watch: %v", err)
	}
	if got, want := ledgerGaps(t, pool), []string{ledgerSpan(1, 11, 12, ciGapFetchedNotApplied, p11, p12, "proved")}; !slices.Equal(got, want) {
		t.Fatalf("the gap rows are %q, want %q", got, want)
	}
	if copies, unknown, reasons := ledgerCounted(recorded); copies != 2 || unknown != 0 || !slices.Equal(reasons, []string{ciGapFetchedNotApplied}) {
		t.Errorf("the watch counted %d copies and %d rows of unknown extent, logging %q; want 2, 0 and %q", copies, unknown, reasons,
			ciGapFetchedNotApplied)
	}
	var retained, works int64
	if err := pool.QueryRow(ctx, `select max(retained_through), count(*) from ci_loss_recovery where stream_epoch = 1 and first_seq = 11 and last_seq = 12`).
		Scan(&retained, &works); err != nil || retained != 30 || works != 1 {
		t.Errorf("the work row 11..12 is retained through %d in %d rows (%v), want one row through 30", retained, works, err)
	}

	p13, p14 := now.Add(-48*time.Minute), now.Add(-47*time.Minute)
	ledgerFetch(t, pool, 1, 13, "copy-13", p13)
	ledgerFetch(t, pool, 1, 14, "copy-14", p14)
	later := now.Add(time.Minute)
	if _, _, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(14, later)); err != nil {
		t.Fatalf("the second watch: %v", err)
	}
	var observed, earliest time.Time
	if err := pool.QueryRow(ctx, `select observed_at, earliest_at from ci_loss_recovery where stream_epoch = 1 and first_seq = 13 and last_seq = 14`).
		Scan(&observed, &earliest); err != nil {
		t.Fatalf("read the work row 13..14: %v", err)
	}
	if !observed.Equal(later) || earliest.After(p13) {
		t.Errorf("the work row 13..14 is observed at %s from %s, want observed at the watch's time %s and from no later than %s",
			observed.UTC(), earliest.UTC(), later, p13)
	}
	var spanning, past bool
	if err := pool.QueryRow(ctx, `select ci_loss_proved(1, 11, 14), ci_loss_proved(1, 11, 15)`).Scan(&spanning, &past); err != nil {
		t.Fatal(err)
	}
	if !spanning || past {
		t.Errorf("ci_loss_proved reads 11..14 %t and 11..15 %t, want true and false", spanning, past)
	}
	if rows := ledgerFetchRows(t, pool); rows != "" {
		t.Errorf("the fetch rows after both watches are %q, want none", rows)
	}
}

// TestAWatchRolledBackAfterTheJudgeWritesTheRunOnceLater pins design r8 §6.3 items 4a and 4b. A
// watch judges fetch rows 7 and 8, the floor past both, with copy 9 in hand, and its commit fails
// after the judge (a deferred trigger refuses the run's insert at commit, once). Then the fetch
// rows are all back, no gap row is stored, the position is unchanged, and nothing is counted. The
// next watch, carrying the failed watch's proofs as the intake carries them (ciProvedGaps), writes
// the run 7..8 once and counts its two copies once. A replay of the same run after that commit
// stores nothing and counts nothing. Copy 9's fetch row stays through all three watches.
// Red at #14165′: no fetch record. Mutants: the judge's deletes outside the watch's transaction
// (the rows are gone after the failure; fails); a carried run stored beside the judged one (two
// rows; fails).
func TestAWatchRolledBackAfterTheJudgeWritesTheRunOnceLater(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, now := ledgerStore(t)
	p7, p8 := now.Add(-50*time.Minute), now.Add(-49*time.Minute)
	ledgerFetch(t, pool, 1, 7, "copy-7", p7)
	ledgerFetch(t, pool, 1, 8, "copy-8", p8)
	ledgerFetch(t, pool, 1, 9, "copy-9", now.Add(-48*time.Minute))
	for _, statement := range []string{
		`create sequence ledger_test_fail_once`,
		`create function ledger_test_fail_once() returns trigger language plpgsql as $$
		begin
			if nextval('ledger_test_fail_once') = 1 then
				raise exception 'the commit of the run %..% is refused', new.first_seq, new.last_seq using errcode = '40001';
			end if;
			return null;
		end $$`,
		`create constraint trigger ledger_test_fail_once after insert on ci_event_gaps deferrable initially deferred
			for each row when (new.reason = 'fetched_not_applied') execute function ledger_test_fail_once()`,
	} {
		laneWriterExec(t, ctx, pool, statement)
	}
	position := func() string {
		t.Helper()
		var row string
		if err := pool.QueryRow(ctx, `select to_jsonb(p)::text from ci_event_positions p where durable = $1 and worker = 0`,
			envoybustest.DispatchCICopiesPosition).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := position()
	failed, recorded, err := ledgerWatch(ctx, pool, ciLaneMemory{}, ledgerReading(10, now.Add(-time.Minute), 9))
	if err == nil {
		t.Fatalf("control: the watch whose commit the trigger refuses succeeded, recording %+v", recorded)
	}
	if rows := ledgerFetchRows(t, pool); rows != "1:7,1:8,1:9" {
		t.Errorf("after the failed watch the fetch rows are %q, want 1:7,1:8,1:9", rows)
	}
	if got := ledgerGaps(t, pool); len(got) != 0 {
		t.Errorf("after the failed watch the gap rows are %q, want none", got)
	}
	if after := position(); after != before {
		t.Errorf("the failed watch changed the position:\nbefore %s\nafter  %s", before, after)
	}
	if len(recorded) != 0 {
		t.Errorf("the failed watch counted %+v, want nothing", recorded)
	}
	carry := ciProvedGaps(failed.gaps)
	if len(carry) != 1 {
		t.Fatalf("the failed watch's proofs are %+v, want the one run 7..8", carry)
	}

	_, recorded, err = ledgerWatch(ctx, pool, ciLaneMemory{carry: carry}, ledgerReading(10, now, 9))
	if err != nil {
		t.Fatalf("the watch after the failure: %v", err)
	}
	run := []string{ledgerSpan(1, 7, 8, ciGapFetchedNotApplied, p7, p8, "proved")}
	if got := ledgerGaps(t, pool); !slices.Equal(got, run) {
		t.Errorf("after the next watch the gap rows are %q, want %q", got, run)
	}
	if copies, unknown, reasons := ledgerCounted(recorded); copies != 2 || unknown != 0 || len(reasons) != 1 {
		t.Errorf("the next watch counted %d copies and %d rows of unknown extent in %d rows, want 2, 0 and one row", copies, unknown, len(reasons))
	}
	if rows := ledgerFetchRows(t, pool); rows != "1:9" {
		t.Errorf("after the next watch the fetch rows are %q, want 1:9, the copy in hand", rows)
	}

	_, recorded, err = ledgerWatch(ctx, pool, ciLaneMemory{carry: carry}, ledgerReading(10, now.Add(time.Minute), 9))
	if err != nil {
		t.Fatalf("the replay: %v", err)
	}
	if got := ledgerGaps(t, pool); !slices.Equal(got, run) {
		t.Errorf("after the replay the gap rows are %q, want %q", got, run)
	}
	if len(recorded) != 0 {
		t.Errorf("the replay counted %+v, want nothing", recorded)
	}
	if rows := ledgerFetchRows(t, pool); rows != "1:9" {
		t.Errorf("after the replay the fetch rows are %q, want 1:9", rows)
	}
}

func newLedgerIntake(r *durableGapRig) *CIIntake {
	lane := dedicatedCILanes[0]
	intake := newCILane(r.tuning, r.client, r.pool, r.leases, r.registry, lane.stream, lane.durable, lane.positionKey)
	meters := metrics.New()
	intake.metrics = registerCIIntakeMetrics(meters, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(meters)
	return intake
}

func bindLedgerIntake(t *testing.T, r *durableGapRig) (*CIIntake, *duty.Hold) {
	t.Helper()
	intake := newLedgerIntake(r)
	hold := intake.tryBind(t.Context())
	if hold == nil {
		t.Fatalf("bind the copy intake:\n%s", r.logs.String())
	}
	t.Cleanup(func() {
		intake.releaseNow(hold)
		intake.openHeads.running.Wait()
	})
	return intake, hold
}

func pullLedgerCopy(t *testing.T, intake *CIIntake, seq uint64) cievents.Raw {
	t.Helper()
	messages, err := intake.nats.FetchCIFrom(t.Context(), intake.stream, intake.durable, 1, time.Second)
	if err != nil || len(messages) != 1 || messages[0].StreamSeq != seq {
		t.Fatalf("pull copy %d: got %d deliveries, error %v", seq, len(messages), err)
	}
	msg := messages[0]
	return cievents.Raw{Stream: intake.stream, Subject: msg.Subject, Data: msg.Data,
		StreamEpoch: intake.epoch.Load(), StreamSeq: msg.StreamSeq, PublishedAt: msg.Published}
}

func deliverLedgerCopy(ctx context.Context, intake *CIIntake, hold *duty.Hold, cancelAfterFetch bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	delivered := false
	finish := func(n int) {
		if n > 0 {
			delivered = true
			cancel()
		}
	}
	if cancelAfterFetch {
		afterFetch := func(_ context.Context, n int, err error) {
			if err == nil {
				finish(n)
			}
		}
		old := intake.tuning.afterFetch.Swap(&afterFetch)
		defer intake.tuning.afterFetch.Store(old)
	} else {
		old := intake.tuning.fetched.Swap(&finish)
		defer intake.tuning.fetched.Store(old)
	}
	intake.deliver(ctx, hold)
	if !delivered {
		return fmt.Errorf("the intake stopped without fetching a copy")
	}
	return nil
}

func ledgerCopyVerdict(t *testing.T, r *durableGapRig, epoch int64, seq uint64, id int64) (applied, proved bool) {
	t.Helper()
	if err := r.pool.QueryRow(t.Context(), `select exists (select from applied_deliveries where delivery_id = $1 and effect = 'ci_check_run'),
		ci_loss_proved($2, $3, $3)`, fmt.Sprintf("durable-gap-%d", id), epoch, int64(seq)).Scan(&applied, &proved); err != nil {
		t.Fatal(err)
	}
	return applied, proved
}

func TestACopyProvedLostAtHandoverCannotBeAppliedByTheOldHolder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newDurableGapRig(t, time.Minute)
	old, oldHold := bindLedgerIntake(t, r)
	const lostID, liveID = 91271, 91272
	lost := r.copy(lostID)
	raw := pullLedgerCopy(t, old, lost)
	ledgerFetch(t, r.pool, raw.StreamEpoch, int64(lost), "durable-gap-91271", raw.PublishedAt)
	next := newLedgerIntake(r)
	var nextHold *duty.Hold
	handover := func() error {
		handoverCtx, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		defer cancel()
		if err := oldHold.Lapse(handoverCtx); err != nil {
			t.Fatalf("lapse the old hold while its apply is at beforeCommit: %v", err)
		}
		var err error
		nextHold, err = duty.TryHold(handoverCtx, r.leases, intakeHoldName(next.positionKey), next.holder, duty.HoldOptions{
			TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Logger: r.tuning.log,
		})
		if err != nil || nextHold == nil {
			t.Fatalf("take the duty while the old apply holds the lane lock: hold=%t, error %v", nextHold != nil, err)
		}
		t.Cleanup(func() { next.releaseNow(nextHold) })
		r.requireHeldBy(next)
		return nil
	}
	priorHook := old.tuning.beforeCommit.Swap(&handover)
	_, applyErr := old.commit(ctx, raw.StreamEpoch, []cievents.Raw{raw}, false, lost, raw.PublishedAt)
	old.tuning.beforeCommit.Store(priorHook)
	if nextHold == nil {
		t.Fatalf("the old apply returned %v before the successor took the duty at beforeCommit", applyErr)
	}
	if !errors.Is(applyErr, errCIHoldLost) {
		t.Errorf("the old apply returned %v after the duty changed hands, want %v", applyErr, errCIHoldLost)
	}
	if applied, proved := ledgerCopyVerdict(t, r, raw.StreamEpoch, lost, lostID); applied || proved {
		t.Errorf("after the in-flight apply rolled back, copy %d is applied=%t proved lost=%t, want false and false", lost, applied, proved)
	}
	if got, want := ledgerFetchRows(t, r.pool), fmt.Sprintf("%d:%d", raw.StreamEpoch, lost); got != want {
		t.Errorf("after the in-flight apply rolled back, the fetch rows are %q, want %q", got, want)
	}
	r.expire(lost)
	r.awaitFloor(lost)

	if err := next.watch(ctx, next.seen); err != nil {
		t.Fatalf("watch as the successor: %v\n%s", err, r.logs.String())
	}
	if epoch := next.epoch.Load(); epoch != raw.StreamEpoch {
		t.Fatalf("the successor's watch saw epoch %d, want the old holder's epoch %d", epoch, raw.StreamEpoch)
	}
	r.requireHeldBy(next)
	if applied, proved := ledgerCopyVerdict(t, r, raw.StreamEpoch, lost, lostID); applied || !proved {
		t.Fatalf("the successor's watch sees copy %d applied=%t proved lost=%t, want false and true", lost, applied, proved)
	}
	// The old worker still has the pulled copy. Give its transaction a live context so the
	// database fence, rather than process cancellation, has to refuse the apply.
	_, applyErr = old.commit(ctx, raw.StreamEpoch, []cievents.Raw{raw}, false, lost, raw.PublishedAt)
	if applied, proved := ledgerCopyVerdict(t, r, raw.StreamEpoch, lost, lostID); !errors.Is(applyErr, errCIHoldLost) || applied || !proved {
		t.Errorf("the old holder's apply returned %v, copy %d applied=%t proved lost=%t, want %v, false and true",
			applyErr, lost, applied, proved, errCIHoldLost)
	}

	live := r.copy(liveID)
	if err := deliverLedgerCopy(ctx, next, nextHold, false); err != nil {
		t.Fatalf("deliver the live holder's copy: %v\n%s", err, r.logs.String())
	}
	r.awaitFloor(live)
	if applied, proved := ledgerCopyVerdict(t, r, raw.StreamEpoch, live, liveID); !applied || proved {
		t.Errorf("the live holder's copy %d is applied=%t proved lost=%t, want true and false", live, applied, proved)
	}
	if rows := ledgerFetchRows(t, r.pool); rows != "" {
		t.Errorf("after the live holder committed, the fetch rows are %q, want none", rows)
	}
}

func TestACanceledFetchKeepsTheReplacementStreamsCopyThroughRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newDurableGapRig(t, time.Minute)
	old, oldHold := bindLedgerIntake(t, r)
	oldEpoch := old.epoch.Load()
	oldSeq := r.copy(91273)
	if err := deliverLedgerCopy(ctx, old, oldHold, false); err != nil {
		t.Fatalf("deliver the original stream's copy: %v\n%s", err, r.logs.String())
	}
	r.awaitFloor(oldSeq)
	if err := r.js.DeleteStream(cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, old.durable, cievidence.CopiesSubjects)
	const replacementID = 91274
	seq := r.copy(replacementID)
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := envoybustest.StreamEpoch(stream.Created)
	if seq != oldSeq || epoch == oldEpoch || old.epoch.Load() != oldEpoch {
		t.Fatalf("control: original sequence and epoch %d:%d, cached epoch %d, replacement %d:%d",
			oldEpoch, oldSeq, old.epoch.Load(), epoch, seq)
	}
	if err := deliverLedgerCopy(ctx, old, oldHold, true); err != nil {
		t.Fatalf("cancel after the replacement copy was fetched: %v\n%s", err, r.logs.String())
	}
	if err := oldHold.Release(ctx); err != nil {
		t.Fatal(err)
	}
	var rows string
	if err := r.pool.QueryRow(ctx, `select coalesce(string_agg(stream_epoch || ':' || stream_seq || ':' || delivery_guid, ','
		order by stream_epoch, stream_seq), '') from ci_copy_fetches`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d:%d:durable-gap-%d", epoch, seq, replacementID); rows != want {
		t.Errorf("the canceled fetch left %q, want %q", rows, want)
	}

	r.expire(seq)
	r.awaitFloor(seq)
	restarted, _ := bindLedgerIntake(t, r)
	if restarted.epoch.Load() != epoch {
		t.Fatalf("the restarted intake bound epoch %d, want %d", restarted.epoch.Load(), epoch)
	}
	if applied, proved := ledgerCopyVerdict(t, r, epoch, seq, replacementID); applied || !proved {
		t.Errorf("after restart the replacement copy %d:%d is applied=%t proved lost=%t, want false and true",
			epoch, seq, applied, proved)
	}
}

func TestAChangedOrMissingPostFetchEpochRecordsUnverifiedCopyEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replace bool
	}{
		{name: "different epoch", replace: true},
		{name: "missing stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDurableGapRig(t, time.Minute)
			intake, hold := bindLedgerIntake(t, r)
			epoch := intake.epoch.Load()
			seq := r.copy(91276)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			fetched := false
			afterFetch := func(_ context.Context, n int, err error) {
				if n == 0 || err != nil {
					return
				}
				if err := r.js.DeleteStream(cievidence.CopiesStream); err != nil {
					t.Fatal(err)
				}
				if tc.replace {
					makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
					makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, intake.durable, cievidence.CopiesSubjects)
					if next := r.copy(91277); next != seq {
						t.Fatalf("control: the replacement copy took sequence %d, want the same sequence %d", next, seq)
					}
					stream, err := r.js.StreamInfo(cievidence.CopiesStream)
					if err != nil || envoybustest.StreamEpoch(stream.Created) == epoch {
						t.Fatalf("control: got replacement stream %+v (%v), want a new epoch", stream, err)
					}
					epoch = envoybustest.StreamEpoch(stream.Created)
				}
				fetched = true
				cancel()
			}
			intake.tuning.afterFetch.Store(&afterFetch)
			defer intake.tuning.afterFetch.Store(nil)
			intake.deliver(ctx, hold)
			if !fetched {
				t.Fatalf("the first stream did not deliver the copy before deletion:\n%s", r.logs.String())
			}
			requireUnverifiedLedgerFetch(t, r.pool, epoch, seq)
		})
	}
}

func requireUnverifiedLedgerFetch(t *testing.T, pool *store.Pool, epoch int64, seq uint64) {
	t.Helper()
	var unverified bool
	if err := pool.QueryRow(t.Context(), `select exists (select from ci_event_gaps where stream_epoch = $1
		and first_seq = $2 and last_seq = $2 and reason = 'fetch_ledger_unverified' and unmeasured and not durable_proved)`,
		epoch, int64(seq)).Scan(&unverified); err != nil {
		t.Fatal(err)
	}
	if rows := ledgerFetchRows(t, pool); rows != "" || !unverified {
		t.Errorf("the unbound fetch has exact ledger rows %q and unverified evidence=%t, want none and true", rows, unverified)
	}
}

func TestAnUnavailablePostFetchEpochHandsBackTheCopy(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	broker := testnats.StartGranted(t, user)
	rig := newCIRigOn(t, broker.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, rig.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	durable := envoybustest.DispatchCIDurable
	original, err := rig.js.AddConsumer(cievidence.CopiesStream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: cievidence.CopiesSubjects, AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := envoybustest.Connect([]string{broker.URL()}, envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	r := &durableGapRig{ciRig: rig, client: client, leases: storetest.RawLeases(t, rig.pool)}
	intake, hold := bindLedgerIntake(t, r)
	epoch, conn, watches := intake.epoch.Load(), client.ConnectedConn(), r.watches.Load()
	const id = 91278
	seq := r.copy(id)
	ctx := testwait.Context(t)
	fetched := false
	afterFetch := func(fetchCtx context.Context, n int, err error) {
		if n == 0 && err == nil {
			return
		}
		if n != 1 || err != nil || fetchCtx.Err() != nil {
			t.Fatalf("fetch before revoking the epoch read: got %d deliveries, error %v, context %v", n, err, fetchCtx.Err())
		}
		fetched = true
		user.Grant.Publish.Deny = []string{"$JS.API.STREAM.INFO." + intake.stream}
		broker.Regrant(t, user)
		if got, err := intake.readCopyFetchEpoch(fetchCtx); got != 0 || !errors.Is(err, envoybustest.ErrPublishDenied) || fetchCtx.Err() != nil {
			t.Fatalf("the revoked epoch read returned %d, error %v, context %v, want no epoch and a publish refusal", got, err, fetchCtx.Err())
		}
	}
	intake.tuning.afterFetch.Store(&afterFetch)
	defer intake.tuning.afterFetch.Store(nil)
	intake.deliver(ctx, hold)
	if !fetched || ctx.Err() != nil {
		t.Fatalf("the intake fetched=%t with context %v, want a fetch with a live context\n%s", fetched, ctx.Err(), r.logs.String())
	}
	if conn == nil || client.ConnectedConn() != conn || !conn.IsConnected() {
		t.Fatal("the intake lost its original broker connection")
	}
	stream, err := r.js.StreamInfo(intake.stream)
	if err != nil || stream.Created.UnixMicro() != epoch {
		t.Fatalf("read the original stream at epoch %d: got %+v, error %v", epoch, stream, err)
	}
	consumer, err := r.js.ConsumerInfo(intake.stream, durable)
	if err != nil || !consumer.Created.Equal(original.Created) {
		t.Fatalf("read the original durable created at %s: got %+v, error %v", original.Created, consumer, err)
	}
	redelivered, err := client.FetchCIFrom(ctx, intake.stream, durable, 1, 2*time.Second)
	if err != nil || len(redelivered) != 1 || redelivered[0].StreamSeq != seq || redelivered[0].NumDelivered != 2 {
		t.Fatalf("the original durable returned %+v, error %v, want delivery 2 of copy %d\n%s", redelivered, err, seq, r.logs.String())
	}
	requireUnverifiedLedgerFetch(t, r.pool, epoch, seq)
	if applied, proved := ledgerCopyVerdict(t, r, epoch, seq, id); applied || proved {
		t.Errorf("after the unavailable epoch read, copy %d is applied=%t proved lost=%t, want false and false", seq, applied, proved)
	}
	if gaps, work := laneWriterRows(t, ctx, r.pool); gaps != 1 || work != 0 {
		t.Errorf("after the unavailable epoch read, there are %d gap rows and %d repair rows, want 1 and 0", gaps, work)
	}
	if got := r.watches.Load(); got != watches {
		t.Errorf("the intake watched the lane %d times after binding, want zero watches after the unavailable epoch read", got-watches)
	}
}

func whileCopyLaneIsLocked(t *testing.T, pool *store.Pool, operation string, run func() error, check func()) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var holder int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if err := cievents.LockCILane(ctx, tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- run() }()
	var early bool
	var result error
	testwait.Until(t, operation+" to reach the lane lock or finish", func() (string, bool) {
		select {
		case result = <-done:
			early = true
			return fmt.Sprint(result), true
		default:
		}
		var waiting bool
		err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and wait_event = 'advisory' and $1 = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting)
		return fmt.Sprintf("waiting on the lane lock=%t (%v)", waiting, err), err == nil && waiting
	})
	if early {
		t.Errorf("%s finished under the held lane advisory lock: %v", operation, result)
	}
	check()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		result = testwait.Receive(t, operation+" after releasing the lane lock", done)
	}
	if result != nil {
		t.Fatalf("%s: %v", operation, result)
	}
}

func TestCopyFetchInsertAndApplyDeleteWaitForTheLaneAdvisoryLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newDurableGapRig(t, time.Minute)
	intake, hold := bindLedgerIntake(t, r)
	const id = 91275
	seq := r.copy(id)
	epoch := intake.epoch.Load()
	want := fmt.Sprintf("%d:%d", epoch, seq)
	whileCopyLaneIsLocked(t, r.pool, "the canceled fetch's INSERT",
		func() error { return deliverLedgerCopy(ctx, intake, hold, true) },
		func() {
			if rows := ledgerFetchRows(t, r.pool); rows != "" {
				t.Errorf("the ledger contains %q under the lock, want it empty", rows)
			}
		})
	if rows := ledgerFetchRows(t, r.pool); rows != want {
		t.Fatalf("the fetch rows after release are %q, want %q", rows, want)
	}
	raw := pullLedgerCopy(t, intake, seq)
	whileCopyLaneIsLocked(t, r.pool, "the apply-time DELETE",
		func() error {
			_, err := intake.commit(ctx, epoch, []cievents.Raw{raw}, false, seq, raw.PublishedAt)
			return err
		},
		func() {
			if rows := ledgerFetchRows(t, r.pool); rows != want {
				t.Errorf("the ledger contains %q under the lock, want %q", rows, want)
			}
			if applied, _ := ledgerCopyVerdict(t, r, epoch, seq, id); applied {
				t.Errorf("the apply of copy %d committed under the lock", seq)
			}
		})
	if rows := ledgerFetchRows(t, r.pool); rows != "" {
		t.Errorf("the fetch rows after apply are %q, want none", rows)
	}
	if applied, proved := ledgerCopyVerdict(t, r, epoch, seq, id); !applied || proved {
		t.Errorf("after apply the copy %d is applied=%t proved lost=%t, want true and false", seq, applied, proved)
	}
}
