package delivery

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The gap and lag watch (D6, "Gaps and lag" and "The stream's epoch"), at each bind and after each
// fetch while the intake runs, and the intake's create of a durable the hub does not hold.

// recordingRegistry is a registry whose one handler of ciTestKind records each message.
func recordingRegistry(calls *recordingCI) *cievents.Registry {
	return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_recording", calls, nil))
}

// publishOutsideFilters publishes n messages on a CI-lane subject outside the durable's filters.
func (r *ciRig) publishOutsideFilters(n int) {
	r.t.Helper()
	for i := range n {
		item := ciEnvelope("merge_group", fmt.Sprintf("outside-%d-%d", time.Now().UnixNano(), i), `{}`)
		item.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.merge_group.checks_requested")
		r.publish(item)
	}
}

// purge removes every message of the stream below seq ($JS.API.STREAM.PURGE with seq: NATS purges up
// to and not including it).
func (r *ciRig) purge(seq uint64) {
	r.t.Helper()
	if err := r.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: seq}); err != nil {
		r.t.Fatalf("purge %s below %d: %v", bus.Stream, seq, err)
	}
}

// awaitGaps waits until the watch has recorded n gap rows, and answers them.
func (r *ciRig) awaitGaps(n int) []ciGap {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("%d gap rows", n), func() ([]ciGap, bool) {
		gaps := r.gapRows()
		return gaps, len(gaps) == n
	})
}

// awaitStreamFirst waits until the stream's first sequence reaches first: every message below it
// has left the stream (MaxAge or a purge).
func (r *ciRig) awaitStreamFirst(first uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the stream's first sequence to reach %d", first), func() (uint64, bool) {
		info, err := r.js.StreamInfo(bus.Stream)
		if err != nil {
			r.t.Fatal(err)
		}
		return info.State.FirstSeq, info.State.FirstSeq >= first
	})
}

// gapCounter is envoy_dispatch_ci_intake_gap_messages_total summed over every intake the rig started
// on its registry, each of which registers a counter of its own: 0 where none has a sample.
func (r *ciRig) gapCounter() int {
	total := 0
	for _, line := range strings.Split(r.metric("envoy_dispatch_ci_intake_gap_messages_total"), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "envoy_dispatch_ci_intake_gap_messages_total" {
			value, _ := strconv.Atoi(fields[1])
			total += value
		}
	}
	return total
}

// The first bind, with no stored position, records no gap and no ERROR (V8-2; W2-E1's code review):
// (a) the stream's first sequence 1,000 and the durable created after the purge: it stores the
// durable's delivered sequence with the stream's epoch; (b) the durable created long before, its
// delivered sequence below messages MaxAge has since removed (oldDurableFirstBind). Mutants: no
// position read as 0 (a gap of 999; fails on a); the delivered sequence stored alone (a gap of the
// expired messages; fails on b).
func TestTheFirstBindRecordsNoGap(t *testing.T) {
	t.Parallel()
	t.Run("a: the durable created after the purge", func(t *testing.T) {
		t.Parallel()
		newDurableFirstBind(t)
	})
	t.Run("b: a durable created before the messages left", func(t *testing.T) {
		t.Parallel()
		oldDurableFirstBind(t)
	})
}

// newDurableFirstBind is case (a) of TestTheFirstBindRecordsNoGap.
func newDurableFirstBind(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{noDurable: true})
	r.publishOutsideFilters(999)
	r.purge(1000)
	if info, err := r.js.StreamInfo(bus.Stream); err != nil || info.State.FirstSeq != 1000 {
		t.Fatalf("the stream after the purge = %+v, %v; want its first sequence 1,000", info, err)
	}
	r.makeDurable()
	r.start()
	r.awaitBound()
	r.awaitFetches(1)
	position, _ := r.position()
	delivered := r.consumer().Delivered.Stream
	if gaps := r.gapRows(); len(gaps) != 0 || len(r.logged(ciGapsLost)) != 0 {
		t.Errorf("the first bind recorded gaps %+v and %d ERROR lines, want none", gaps, len(r.logged(ciGapsLost)))
	}
	if position.fetched != int64(delivered) || position.lastApplied != int64(delivered) || position.epoch != r.streamEpoch() {
		t.Errorf("the first bind stored %+v, want the durable's delivered sequence %d with the stream's epoch %d", position, delivered, r.streamEpoch())
	}
}

// Two watches in a row of a stream that has not changed, whose created time has nanosecond digits,
// record no gap, write no ERROR and keep the stored position (the control of V9-1). Mutant: the epoch
// stored as a timestamptz or compared in nanoseconds (the second watch reads a re-creation; fails).
func TestTwoGapChecksOnAnUnchangedStreamRecordNoGap(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{noDurable: true})
	for range 10 {
		info, err := r.js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if info.Created.Nanosecond()%1000 != 0 {
			break
		}
		if err := r.js.DeleteStream(bus.Stream); err != nil {
			t.Fatal(err)
		}
		r.makeStream()
	}
	r.makeDurable()
	var last uint64
	for i := range 3 {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-%d", i), `{}`)
	}
	r.start()
	r.awaitApplied(last)
	watched := r.watches.Load()
	testwait.Until(t, "two more watches", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+2 })
	position, _ := r.position()
	if gaps := r.gapRows(); len(gaps) != 0 || len(r.logged(ciGapsLost)) != 0 {
		t.Errorf("watches of an unchanged stream recorded gaps %+v and %d ERROR lines, want none", gaps, len(r.logged(ciGapsLost)))
	}
	if position.epoch != r.streamEpoch() || position.lastApplied != int64(last) || position.fetched != int64(last) {
		t.Errorf("after the watches the position is %+v, want the stream's epoch %d and %d applied and fetched", position, r.streamEpoch(), last)
	}
}

// insertRunAt stores check run id completed with conclusion at (epoch, seq), as an earlier stream's
// delivery stored it.
func (r *ciRig) insertRunAt(id int64, conclusion string, epoch int64, seq uint64) {
	r.t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	if _, err := r.pool.Exec(context.Background(), `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name,
			app_id, app_slug, check_suite_id, status, conclusion, started_at, completed_at, html_url, output_title, output_summary,
			first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, 'octo-org/octo-repo', 'abc123', 'build', 15368, 'github-actions', 77, 'completed', $2,
			'2026-12-19T05:00:00Z', '2026-12-19T05:01:00Z', $6, 'done', 'all good',
			$3, $3, $3, $3, $4, $5, 'delivery-earlier-stream')`, id, conclusion, at, int64(seq), epoch,
		fmt.Sprintf("https://github.com/octo-org/octo-repo/runs/%d", id)); err != nil {
		r.t.Fatalf("store check run %d: %v", id, err)
	}
}

// Sequences of a stream created again compare by their epoch: a run stored at (A, 5,000) is settled
// by a repair answer whose boundary is (B, 10) in the new stream; a parked row and a gap row of
// epoch B take the same sequences as rows of epoch A beside them. Mutant: raw sequences compared
// (the answer leaves the run Unresolved, the parked insert collides; fails).
func TestSequencesFromARecreatedStreamCompareByEpoch(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	epochA := r.streamEpoch()
	r.insertRunAt(903, "failure", epochA, 5000)
	r.insertParked("check_suite", ciEnvelope("check_suite", "suite-a", `{}`), epochA, 5, time.Now())
	if _, err := r.pool.Exec(context.Background(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		values ($1, 5, 5, now(), now())`, epochA); err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(bus.Stream); err != nil {
		t.Fatal(err)
	}
	r.makeStream()
	r.makeDurable()
	epochB := r.streamEpoch()
	if epochB == epochA {
		t.Fatalf("the stream created again has the epoch %d of the one it replaced", epochA)
	}
	r.publishOutsideFilters(4)
	if seq := r.publishDelivery("check_suite", "suite-b", `{"action":"completed","check_suite":{"id":7}}`); seq != 5 {
		t.Fatalf("the new stream's check_suite landed at %d, want 5", seq)
	}
	r.publishOutsideFilters(5)
	answer := r.publish(runRepair(903, "success", time.Now().UTC(), epochB, 10))
	r.start()
	r.awaitAckFloor(answer)
	if run := r.readRun(903); run.unresolved || run.conclusion != "success" {
		t.Errorf("after the answer with boundary (B, 10) the run stored at (A, 5,000) is %+v, want it settled by the read: success", run)
	}
	for _, epoch := range []int64{epochA, epochB} {
		if row, ok := r.parked(epoch, 5); !ok || row.kind != "check_suite" {
			t.Errorf("the parked row at (%d, 5) is %+v (held %t), want a check_suite row of each epoch", epoch, row, ok)
		}
	}
	if _, err := r.pool.Exec(context.Background(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		values ($1, 5, 5, now(), now())`, epochB); err != nil {
		t.Errorf("a gap row of epoch B at the sequences of one of epoch A: %v", err)
	}
}

// Expiration while a batch is blocked is detected by the next fetch's check;
// a recreated stream is detected at the next bind.
func TestAGapIsRecordedWhileTheIntakeRuns(t *testing.T) {
	t.Parallel()
	t.Run("messages expire", func(t *testing.T) {
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: 2 * time.Second})
		r.start()
		r.awaitBound()
		release, reached := r.blockCommits(nil)
		t.Cleanup(release)
		r.publishDelivery(ciTestKind, "blocked", `{}`)
		testwait.Until(t, "blocked commit", func() (int64, bool) { return reached(), reached() > 0 })
		r.publishDelivery(ciTestKind, "waiting", `{}`)
		testwait.Span(t, 3*time.Second, "messages to expire")
		release()
		r.awaitGaps(1)
		r.awaitFetches(1)
		if r.gapCounter() != 1 || len(r.logged(ciGapsLost)) != 1 {
			t.Errorf("gap count %d, log count %d; want one each", r.gapCounter(), len(r.logged(ciGapsLost)))
		}
	})
	t.Run("stream recreated", func(t *testing.T) {
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
		_, stop := r.start()
		r.awaitBound()
		last := r.publishDelivery(ciTestKind, "old", `{}`)
		r.awaitAckFloor(last)
		oldEpoch := r.streamEpoch()
		stop()
		if err := r.js.DeleteStream(bus.Stream); err != nil {
			t.Fatal(err)
		}
		r.makeStream()
		r.makeDurable()
		r.start()
		gap := r.awaitGaps(1)[0]
		r.awaitFetches(1)
		if gap.epoch != oldEpoch || gap.firstSeq != last+1 || r.gapCounter() != 1 {
			t.Errorf("recreation gap %+v, count %d; want epoch %d at %d, count 1", gap, r.gapCounter(), oldEpoch, last+1)
		}
		next := r.publishDelivery(ciTestKind, "new", `{}`)
		r.awaitAckFloor(next)
	})
}

// The intake exports the durable's pending count as its lag and the age of the last applied
// message's publish while messages are pending, set by the check after each fetch, and both fall to
// 0 once it has caught up: a first batch held back 2 s while 50 messages wait, then the check after
// it commits, while the next batch is held back, reads 50 pending and an age of 2 s or more.
// Mutants: the lag gauge left unset; the oldest pending age left unset (either never reads its
// value; fails).
func TestTheIntakeExportsItsLagAndOldestPendingAge(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var commits atomic.Int64
	held := func() error {
		if n := commits.Add(1); n <= int64(len(gates)) {
			<-gates[n-1]
		}
		return nil
	}
	r.tuning.beforeCommit.Store(&held)
	r.start()
	t.Cleanup(func() {
		for _, gate := range gates {
			select {
			case <-gate:
			default:
				close(gate)
			}
		}
	})
	r.awaitBound()
	r.publishDelivery(ciTestKind, "delivery-blocked", `{}`)
	testwait.Until(t, "the first batch to block in its commit", func() (int64, bool) { return commits.Load(), commits.Load() == 1 })
	var last uint64
	for i := range 50 {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-pending-%d", i), `{}`)
	}
	testwait.Span(t, 2*time.Second, "the first message to grow 2 s old while the 50 wait")
	close(gates[0])
	testwait.Until(t, "the second batch to block in its commit", func() (int64, bool) { return commits.Load(), commits.Load() == 2 })
	lag, age := r.metricValue("envoy_dispatch_ci_intake_lag_messages"), r.metricValue("envoy_dispatch_ci_intake_oldest_pending_seconds")
	if seconds, _ := strconv.Atoi(age); lag != "50" || seconds < 2 {
		t.Errorf("the check after the first batch set lag %q and oldest pending age %q, want 50 and 2 s or more", lag, age)
	}
	close(gates[1])
	r.awaitApplied(last)
	testwait.Until(t, "the lag and the oldest pending age to fall to 0", func() (string, bool) {
		lag, age := r.metricValue("envoy_dispatch_ci_intake_lag_messages"), r.metricValue("envoy_dispatch_ci_intake_oldest_pending_seconds")
		return lag + " " + age, lag == "0" && age == "0"
	})
}

// DeliverNew must skip copies already present before the first bind.
func TestDispatchCreatesItsCIDurableOnTheNotificationsStream(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, recordingRegistry(calls), ciRigOptions{noDurable: true})
	r.standIn()
	r.publishDelivery(ciTestKind, "before-bind", `{}`)
	r.start()
	r.awaitBound()
	info := r.consumer()
	if info.Config.DeliverPolicy != natsgo.DeliverNewPolicy || info.Config.AckPolicy != natsgo.AckExplicitPolicy ||
		info.Config.AckWait != 2*time.Minute || info.Config.MaxAckPending != 1000 ||
		info.Config.MaxDeliver != -1 || info.Config.InactiveThreshold != 0 {
		t.Errorf("durable config %+v", info.Config)
	}
	if fmt.Sprint(info.Config.FilterSubjects) != fmt.Sprint(ciDurableFilters) {
		t.Errorf("filters %v, want %v", info.Config.FilterSubjects, ciDurableFilters)
	}
	last := r.publishDelivery(ciTestKind, "after-bind", `{}`)
	statusItem := ciEnvelope("status", "status", `{}`)
	statusItem.Topic = "notifications.github.octo-org.octo-repo.ci.status.success"
	status := r.publish(statusItem)
	r.publishDelivery("merge_group", "merge-group", `{}`)
	r.publishDelivery("pull_request", "pull-request", `{}`)
	r.awaitAckFloor(status)
	if calls.count() != 1 || calls.all()[0].ID != "after-bind" {
		t.Errorf("applied %+v, want only after-bind at %d", calls.all(), last)
	}
	if row, ok := r.parked(r.streamEpoch(), status); !ok || row.kind != "status" || row.reason != "no_handler" {
		t.Errorf("status parked as %+v (present %t), want no_handler", row, ok)
	}
}

// A fetch the intake records while a watch runs, of messages published after the watch read the
// stream, is no re-creation: the watch reads the stream only once the position is locked, so the
// fetch's record waits for the watch, and the reading's last sequence is never below a fetched
// sequence it does not hold. The race MeasureW2E1's 10x load found (one false gap row, a stream
// read as created again at its first sequence 1, the position moved back). Mutant: the stream read
// before the lock (the record goes through between the reading and the position's read, and the
// last sequence 12 below the fetched 15 reads as a stream created again; fails).
func TestAFetchRecordedDuringAWatchIsNoRecreation(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const durable = "dispatch-ci-watch-race"
	const epoch int64 = 1_797_000_000_000_001
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch)
		values ($1, 0, 10, $2, now(), 10, $3)`, durable, at, epoch); err != nil {
		t.Fatal(err)
	}
	recorded := make(chan error, 1)
	read := func(context.Context) (ciStreamReading, error) {
		// The stream as it answered: its last sequence 12. A fetch of sequences up to 15, published
		// after that answer, then records them; the watch is given the record's time to land.
		reading := ciStreamReading{firstSeq: 1, lastSeq: 12, firstTime: at, lastTime: at, epoch: epoch, delivered: 12}
		go func() { recorded <- recordCIFetch(context.Background(), pool, durable, epoch, 15, at, at) }()
		select {
		case err := <-recorded:
			recorded <- err
		case <-time.After(300 * time.Millisecond):
		}
		return reading, nil
	}
	finding, _, err := watchCIPosition(t.Context(), pool, durable, read, time.Now())
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	if err := testwait.Receive(t, "the fetch's record", recorded); err != nil {
		t.Fatalf("the fetch's record: %v", err)
	}
	var gaps int
	var fetched, applied, storedEpoch int64
	if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_event_gaps), fetched_seq, last_applied_seq, stream_epoch
		from ci_event_positions where durable = $1 and worker = 0`, durable).Scan(&gaps, &fetched, &applied, &storedEpoch); err != nil {
		t.Fatal(err)
	}
	if finding.recreated || len(finding.gaps) != 0 || gaps != 0 || fetched != 15 || applied != 10 || storedEpoch != epoch {
		t.Errorf("a fetch recorded during the watch left gaps %+v (re-creation %t), %d gap rows, fetched %d, applied %d, epoch %d; "+
			"want no gap, fetched 15, applied 10 and epoch %d", finding.gaps, finding.recreated, gaps, fetched, applied, storedEpoch, epoch)
	}
}

// A failed fetch on a recreated stream causes a bind and refreshes the epoch.
func recreatedWhileRunning(t *testing.T) {
	r := newCIRig(t, writingRegistry(&recordingCI{}, nil), ciRigOptions{})
	r.rowsTable()
	r.start()
	var last uint64
	for i := range 3 {
		last = r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-old-%d", i), `{}`)
	}
	r.awaitApplied(last)
	oldEpoch := r.streamEpoch()
	if err := r.js.DeleteStream(bus.Stream); err != nil {
		t.Fatal(err)
	}
	r.makeStream()
	newEpoch := r.streamEpoch()
	if newEpoch == oldEpoch {
		t.Fatalf("the stream created again has the old epoch %d", oldEpoch)
	}
	testwait.Until(t, "the recreated stream to bind", func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.epoch == newEpoch
	})
	r.publishDelivery(ciTestKind, "delivery-new-0", `{}`)
	r.publishDelivery(ciTestKind, "delivery-new-1", `{}`)
	testwait.Until(t, "the new stream's two messages to be applied", func() (int, bool) {
		n := 0
		for _, row := range r.rows() {
			if strings.HasPrefix(row.delivery, "delivery-new-") {
				n++
			}
		}
		return n, n == 2
	})
	for _, row := range r.rows() {
		if strings.HasPrefix(row.delivery, "delivery-new-") && row.epoch != newEpoch {
			t.Errorf("%s was applied under epoch %d, want the new stream's %d", row.delivery, row.epoch, newEpoch)
		}
	}
	gaps := r.awaitGaps(1)
	if gaps[0].epoch != oldEpoch || gaps[0].firstSeq != last+1 || gaps[0].lastSeq != last+1 {
		t.Errorf("the re-creation wrote %+v, want one row of the old epoch %d at %d", gaps[0], oldEpoch, last+1)
	}
	if position, _ := r.position(); position.epoch != newEpoch {
		t.Errorf("the position is %+v, want the new epoch %d", position, newEpoch)
	}
}

// oldDurableFirstBind is case (b) of TestTheFirstBindRecordsNoGap: the first bind of a durable created
// long before, whose delivered sequence still points below messages MaxAge has since removed, stores
// max(delivered, first - 1), so with its first batch handed back the checks after it find nothing
// lost.
func oldDurableFirstBind(t *testing.T) {
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
	for i := range 5 {
		r.publishDelivery(ciTestKind, fmt.Sprintf("delivery-expired-%d", i), `{}`)
	}
	r.awaitStreamFirst(6)
	if delivered := r.consumer().Delivered.Stream; delivered != 0 {
		t.Fatalf("the durable's delivered sequence is %d, want 0: the control that it trails the stream's first", delivered)
	}
	info, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxAge = 0
	if _, err := r.js.UpdateStream(&config); err != nil {
		t.Fatalf("stop the expiry, so the message the first batch hands back stays: %v", err)
	}
	failingCommits(r)
	r.publishDelivery(ciTestKind, "delivery-handed-back", `{}`)
	r.start()
	r.awaitBound()
	watched := r.watches.Load()
	testwait.Until(t, "five checks after the bind", func() (int64, bool) { return r.watches.Load(), r.watches.Load() >= watched+5 })
	if gaps := r.gapRows(); len(gaps) != 0 || r.gapCounter() != 0 || len(r.logged(ciGapsLost)) != 0 {
		t.Errorf("the first bind of the old durable wrote gaps %+v, counted %d, with %d ERROR lines; want none", gaps,
			r.gapCounter(), len(r.logged(ciGapsLost)))
	}
	if position, _ := r.position(); position.lastApplied != 5 || position.fetched < 5 {
		t.Errorf("the first bind stored %+v, want the stream's first sequence less one, 5", position)
	}
}
