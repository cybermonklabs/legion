package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func failingCommits(r *ciRig) {
	outage := func() error { return errors.New("the injected outage") }
	setBeforeCommit(r.t, r.tuning, &outage)
}

func TestAProcessThatLosesTheCIHoldReportsNoLag(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
	own := metrics.New()
	r.startWith(r.registry, own)
	r.awaitBound()
	failingCommits(r)
	r.publishDelivery(ciTestKind, "behind", `{}`)
	gauge := func(name string) int64 {
		for _, line := range strings.Split(string(own.Text(name)), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == name {
				value, err := strconv.ParseInt(fields[1], 10, 64)
				if err != nil {
					t.Fatalf("%s reads %q: %v", name, fields[1], err)
				}
				return value
			}
		}
		t.Fatalf("no sample of %s in %s", name, own.Text(name))
		return 0
	}
	testwait.Until(t, "the holder to report its oldest pending message", func() (int64, bool) {
		v := gauge("envoy_dispatch_ci_intake_oldest_pending_seconds")
		return v, v > 0
	})
	if bound := gauge("envoy_dispatch_ci_intake_bound"); bound != 1 {
		t.Fatalf("the holder's envoy_dispatch_ci_intake_bound reads %d, want 1", bound)
	}
	tag, err := r.pool.Exec(t.Context(), `update duty_holds set holder = gen_random_uuid() where name = $1`, intakeHoldName(ciRigDurable))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hand the hold's row to another holder: %d rows, %v", tag.RowsAffected(), err)
	}
	testwait.Until(t, "the former holder's gauges to read 0", func() ([3]int64, bool) {
		v := [3]int64{gauge("envoy_dispatch_ci_intake_oldest_pending_seconds"), gauge("envoy_dispatch_ci_intake_lag_messages"),
			gauge("envoy_dispatch_ci_intake_bound")}
		return v, v == [3]int64{}
	})
	if len(r.logged("dispatch ci intake: the hold is lost; it stops delivering")) == 0 {
		t.Error("the holder never logged that it lost the hold")
	}
}

func TestTheIntakeExportsWhetherItHoldsABoundDurable(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{noDurable: true})
	holder, other := metrics.New(), metrics.New()
	bound := func(registry *metrics.Registry) string {
		for _, line := range strings.Split(string(registry.Text("envoy_dispatch_ci_intake_bound")), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "envoy_dispatch_ci_intake_bound" {
				return fields[1]
			}
		}
		return "none"
	}
	var refused atomic.Bool
	refused.Store(true)
	var tries atomic.Int32
	var atCreate sync.Map
	refuse := func() error {
		if refused.Load() {
			atCreate.Store(tries.Add(1), bound(holder))
			return errors.New("the test refuses the create: the server answered 503")
		}
		return nil
	}
	setBeforeCreate(t, r.tuning, &refuse)
	r.startWith(r.registry, holder)
	testwait.Until(t, "three refused creates", func() (int32, bool) { n := tries.Load(); return n, n >= 3 })
	atCreate.Range(func(try, got any) bool {
		if got != "0" {
			t.Errorf("at refused create %d the holder reads envoy_dispatch_ci_intake_bound %s, want 0", try, got)
		}
		return true
	})
	if got := bound(holder); got != "0" {
		t.Fatalf("the process whose create the server refuses reads envoy_dispatch_ci_intake_bound %s, want 0", got)
	}
	r.startWith(r.registry, other)
	refused.Store(false)
	r.awaitBound()
	testwait.Until(t, "the holder to read bound", func() (string, bool) {
		got := bound(holder) + "/" + bound(other)
		return got, got == "1/0" || got == "0/1"
	})
	if got := bound(holder) + "/" + bound(other); got != "1/0" && got != "0/1" {
		t.Fatalf("the two processes read bound %s, want one 1 and one 0", got)
	}
}

func TestAMessageLeftUnworkedIsRecordedAsAGap(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"commit", "handback", "held"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			calls := &heldCalls{}
			release := make(chan struct{})
			registry := recordingRegistry(&recordingCI{})
			if mode != "commit" {
				registry = holdingRegistry("unworked", calls, func(h cievents.HeldMessage) {
					if mode == "handback" {
						_ = h.NakWithDelay(time.Minute)
					} else {
						<-release
					}
				})
			}
			r := newCIRig(t, registry, ciRigOptions{maxAge: 2 * time.Second})
			if mode != "commit" {
				r.rowsTable()
			}
			r.start()
			if mode == "held" {
				t.Cleanup(func() { close(release) })
			}
			r.awaitBound()
			if mode == "commit" {
				failingCommits(r)
			}
			seq := r.publishDelivery(ciTestKind, "unworked", `{}`)
			stored, err := r.js.GetMsg(testnatsstream.NotificationsStream, seq)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "message fetched", func() (ciRigPosition, bool) {
				p, ok := r.position()
				return p, ok && p.fetched >= int64(seq) && p.behindSince != nil &&
					p.behindSince.Sub(stored.Time) < time.Millisecond && stored.Time.Sub(*p.behindSince) < time.Millisecond
			})
			gap := r.awaitGaps(1)[0]
			r.awaitFetches(3)
			if len(r.gapRows()) != 1 || r.gapCounter() != 0 || r.gapUnknownCounter() != 1 || len(r.logged(ciGapsLost)) != 1 ||
				gap.from.Sub(stored.Time) >= time.Millisecond || stored.Time.Sub(gap.from) >= time.Millisecond {
				t.Errorf("gap %+v, rows %+v, %d copies and %d unknown-extent events counted, logs %d; want one time-based gap, 0 copies and 1 event",
					gap, r.gapRows(), r.gapCounter(), r.gapUnknownCounter(), len(r.logged(ciGapsLost)))
			}
		})
	}
	t.Run("parked and caught up", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, cievents.NewRegistry(), ciRigOptions{maxAge: 2 * time.Second})
		r.start()
		r.awaitBound()
		seq := r.publishDelivery("check_suite", "parked", `{}`)
		r.awaitAckFloor(seq)
		if _, ok := r.parked(r.streamEpoch(), seq); !ok {
			t.Fatal("message not parked")
		}
		testwait.Span(t, 3*time.Second, "past MaxAge")
		r.awaitFetches(2)
		if gaps := r.gapRows(); len(gaps) != 0 {
			t.Errorf("parked message produced gaps %+v", gaps)
		}
	})
}

func TestAGapRowStaysOpenUntilAQuietCheckAndCountsOnce(t *testing.T) {
	t.Parallel()
	t.Run("a stall, a quiet check, then a second stall", func(t *testing.T) {
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: 2 * time.Second})
		r.start()
		r.awaitBound()
		failingCommits(r)
		r.publishDelivery(ciTestKind, "first-loss", `{}`)
		r.awaitGaps(1)
		r.awaitFetches(3)
		if r.gapCounter() != 0 || r.gapUnknownCounter() != 1 {
			t.Fatalf("the first gap counted %d copies and %d unknown-extent events, want 0 and 1", r.gapCounter(), r.gapUnknownCounter())
		}
		testwait.Until(t, "the first gap to close when caught up", func() (int, bool) {
			var closed int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps where closed_at is not null`).Scan(&closed); err != nil {
				t.Fatal(err)
			}
			return closed, closed == 1
		})
		r.publishDelivery(ciTestKind, "second-loss", `{}`)
		r.awaitGaps(2)
		if r.gapCounter() != 0 || r.gapUnknownCounter() != 2 {
			t.Errorf("two separate gaps counted %d copies and %d unknown-extent events, want 0 and 2", r.gapCounter(), r.gapUnknownCounter())
		}
	})
	t.Run("a changed durable while the row is open counts again", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
		check := func(at time.Time, quiet bool, created int64) []ciGap {
			t.Helper()
			reading.now, reading.quiet, reading.consumerCreated = at, quiet, created
			_, counted, err := watchCIPosition(t.Context(), pool, "dispatch-ci", func(context.Context, ciPosition) (ciStreamReading, error) {
				return reading, nil
			}, at)
			if err != nil {
				t.Fatal(err)
			}
			return counted
		}
		check(base, true, 7)
		stall := base.Add(2 * time.Hour)
		if counted := check(stall, false, 7); len(counted) != 1 || counted[0].reason != ciGapOldestUncommitted {
			t.Fatalf("the stall counted %+v, want one time-rule gap", counted)
		}
		if counted := check(stall.Add(time.Minute), false, 7); len(counted) != 0 {
			t.Fatalf("the stall's second check counted %+v, want nothing", counted)
		}
		if counted := check(stall.Add(2*time.Minute), false, 8); len(counted) != 1 || counted[0].reason != ciGapConsumerRecreated {
			t.Fatalf("the changed durable counted %+v, want one gap", counted)
		}
		var rows, open, unmeasured int
		if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where closed_at is null), count(*) filter (where unmeasured)
			from ci_event_gaps`).Scan(&rows, &open, &unmeasured); err != nil {
			t.Fatal(err)
		}
		// Each observation is its own row (insert only, design r8 2.3): the stall's alarm stays as it
		// was, and the changed durable adds a consumer_recreated_unguarded row (2.9).
		if rows != 2 || open != 2 || unmeasured != 2 {
			t.Fatalf("gap rows = %d, open = %d, unmeasured = %d; want the stall's open unmeasured row and the changed durable's own",
				rows, open, unmeasured)
		}
	})
}

// A gap of the CI lane the watch records changes what an open head reads with no fact of the head:
// a status the record holds from before the gap's end reads status_before_lane_gap, so its name
// reads unread. So the watch marks owed every issue with an open head in the transaction that
// stores the gap, and the settler reads those heads again; a check that records no gap, or only
// closes a row, marks nothing.
//
// Mutant: the watch marks nothing (the issue is unmarked after the stall's gap; fails).
func TestAGapTheWatchRecordsMarksEveryOpenHeadOwed(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	issue := seedHeadIssue(t, ctx, pool, 44)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 44, HeadSHA: strings.Repeat("cd", 20), HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/44", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store octo-org/octo-repo#44: %v", err)
	}
	marks := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
	check := func(at time.Time, quiet bool) {
		t.Helper()
		reading.now, reading.quiet = at, quiet
		if _, _, err := watchCIPosition(ctx, pool, "dispatch-ci", func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at); err != nil {
			t.Fatal(err)
		}
	}
	check(base, true)
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	check(base.Add(time.Minute), true)
	if got := marks(); got != 0 {
		t.Fatalf("a quiet check that recorded no gap left %s %d marks, want none", issue, got)
	}
	check(base.Add(2*time.Hour), false)
	if got := marks(); got == 0 {
		t.Errorf("the stall's gap left %s unmarked, want its open head marked owed", issue)
	}
}

// A continuous stream of committed work does not become behind merely because
// the intake never becomes quiet. Mutant: advance behind_since only when quiet.
func TestConstantTrafficWithHoldsLongerThanMaxAgeRecordsNoGap(t *testing.T) {
	// Not parallel: its holds of a second under a 2-second MaxAge are a bound a busy process can pass, which records a gap the row does not make.
	counts := &heldCalls{}
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_traffic", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if !strings.HasPrefix(msg.ID, "held-") {
				return nil
			}
			msg.AfterCommit(func(h cievents.HeldMessage) {
				counts.started.Add(1)
				testwait.Span(t, time.Second, "each hold must outlast the gaps between deliveries so holds overlap; no state of the intake shows held work running")
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge held traffic: %v", err)
				}
			})
			return cievents.Held
		}))
	r := newCIRig(t, registry, ciRigOptions{maxAge: 2 * time.Second})
	r.start()
	r.awaitBound()
	end := time.Now().Add(6 * time.Second)
	var last uint64
	for i := 0; time.Now().Before(end); i++ {
		id := fmt.Sprintf("traffic-%d", i)
		if i%10 == 0 {
			id = fmt.Sprintf("held-%d", i)
		}
		last = r.publishDelivery(ciTestKind, id, `{}`)
		if i > 50 && i%10 == 0 && r.consumer().NumAckPending == 0 {
			t.Error("the durable became quiet during overlapping holds")
		}
		testwait.Span(t, 20*time.Millisecond, "the traffic's pace is the fact under test: a steady stream of deliveries that never lets the durable go quiet")
	}
	r.awaitAckFloor(last)
	if counts.started.Load() < 2 {
		t.Errorf("held work started %d times, want overlapping holds", counts.started.Load())
	}
	if gaps := r.gapRows(); len(gaps) != 0 {
		t.Errorf("continuous traffic produced gaps %+v", gaps)
	}
}

func TestAStopLongerThanMaxAgeRecordsOneGap(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: 2 * time.Second})
	_, stop := r.start()
	r.awaitBound()
	failingCommits(r)
	seq := r.publishDelivery(ciTestKind, "pending", `{}`)
	testwait.Until(t, "pending message fetched", func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.fetched >= int64(seq) && p.behindSince != nil
	})
	stop()
	p, _ := r.position()
	testwait.Span(t, 3*time.Second, "pending message to expire")
	r.start()
	gap := r.awaitGaps(1)[0]
	if p.behindSince == nil || !gap.from.Equal(*p.behindSince) || r.gapCounter() != 0 || r.gapUnknownCounter() != 1 {
		t.Errorf("gap %+v, stored %+v, %d copies and %d unknown-extent events counted; want 0 copies and 1 event", gap, p,
			r.gapCounter(), r.gapUnknownCounter())
	}
}

func TestOtherSubjectsOfTheSharedStreamNeverReadAsAGap(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{})
	_, stop := r.start()
	r.awaitBound()
	stop()
	r.awaitNoPull(testnatsstream.NotificationsStream, ciRigDurable)
	const otherCI = "notifications.github.*.*.ci.merge_group.>"
	if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: "other-ci", AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: otherCI,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := r.js.PullSubscribe(otherCI, "other-ci", natsgo.Bind(testnatsstream.NotificationsStream, "other-ci"))
	if err != nil {
		t.Fatal(err)
	}
	r.publishOutsideFilters(5)
	seq := r.publishDelivery(ciTestKind, "pending-ci", `{}`)
	msgs, err := sub.Fetch(5, natsgo.MaxWait(time.Second))
	if err != nil || len(msgs) != 5 {
		t.Fatalf("other CI reader fetched %d: %v", len(msgs), err)
	}
	for _, msg := range msgs {
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		if err := msg.AckSync(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, meta.Sequence.Stream); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("acknowledged CI message %d is retained: %v", meta.Sequence.Stream, err)
		}
	}
	kept := ciEnvelope("check_run", "kept-non-ci", `{}`)
	kept.Topic = "notifications.github.octo-org.octo-repo.pr.7.opened"
	keptSeq := r.publish(kept)
	if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, keptSeq); err != nil {
		t.Fatalf("retention keeper did not retain a non-CI message: %v", err)
	}
	r.start()
	r.awaitAckFloor(seq)
	r.awaitFetches(2)
	if gaps := r.gapRows(); len(gaps) != 0 || r.gapCounter() != 0 || r.gapUnknownCounter() != 0 {
		t.Errorf("non-CI removals produced gaps %+v", gaps)
	}
}

func TestTheGapCheckRunsAtBindAndAfterEachFetchNotOnATimer(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Second})
	const label = "test"
	pprof.Do(t.Context(), pprof.Labels(label, t.Name()), func(context.Context) { r.start() })
	r.awaitBound()
	release, reached := r.blockCommits(nil)
	t.Cleanup(release)
	blocked := r.publishDelivery(ciTestKind, "blocked", `{}`)
	testwait.Until(t, "blocked commit", func() (int64, bool) { return reached(), reached() > 0 })
	watched := r.watches.Load()
	testwait.Until(t, "the blocked message to expire", func() (error, bool) {
		_, err := r.js.GetMsg(testnatsstream.NotificationsStream, blocked)
		return err, errors.Is(err, natsgo.ErrMsgNotFound)
	})
	running := goroutinetest.Labelled(label, t.Name(), "delivery.(*CIIntake).")
	held := slices.ContainsFunc(running, func(trace string) bool { return strings.Contains(trace, "delivery.(*CIIntake).commit(") })
	watching := slices.ContainsFunc(running, func(trace string) bool { return strings.Contains(trace, "delivery.(*CIIntake).deliver.func") })
	if len(running) != 2 || !held || !watching {
		t.Fatalf("while its commit is held the intake runs %d goroutines, want two, its delivery loop in the commit and the watch on its hold: a gap check on a timer would be one more\n%s",
			len(running), strings.Join(running, "\n\n"))
	}
	if gaps := r.gapRows(); len(gaps) != 0 || r.watches.Load() != watched {
		t.Fatalf("checks while blocked: %d; gaps %+v", r.watches.Load()-watched, gaps)
	}
	release()
	r.awaitGaps(1)
	t.Run("failed fetch rebind", recreatedWhileRunning)
}

// A lost CI durable is created again at its position, and the gap it leaves is the replacement's
// row (design r8 2.9): a durable that does not deliver from the stream's first copy guards nothing,
// so its row is consumer_recreated_unguarded at the first copy after the position, unmeasured and
// opaque, counted as one unknown-extent event and no copy.
// Mutant: the unguarded replacement stored as a guarded one (no consumer_recreated_unguarded row;
// fails).
func TestALostCIDurableIsCreatedAgainAtItsPositionAndRecordsAGap(t *testing.T) {
	t.Parallel()
	for _, truncate := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-sequence-advanced=%t", truncate), func(t *testing.T) {
			calls := &recordingCI{}
			r := newCIRig(t, recordingRegistry(calls), ciRigOptions{})
			r.standIn()
			_, stop := r.start()
			r.awaitBound()
			first := r.publishDelivery(ciTestKind, "already-applied", `{}`)
			r.awaitAckFloor(first)
			stop()
			for i := range 2 {
				r.publishDelivery(ciTestKind, fmt.Sprintf("before-loss-%d", i), `{}`)
			}
			if err := r.js.DeleteConsumer(testnatsstream.NotificationsStream, ciRigDurable); err != nil {
				t.Fatal(err)
			}
			var last uint64
			for i := range 3 {
				last = r.publishDelivery(ciTestKind, fmt.Sprintf("after-loss-%d", i), `{}`)
			}
			start, want := first+1, 6
			if truncate {
				r.purge(first + 2)
				start, want = first+2, 5
			}
			r.start()
			r.awaitAckFloor(last)
			info := r.consumer()
			if info.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || info.Config.OptStartSeq != start {
				t.Errorf("recreated durable starts as %+v, want sequence %d", info.Config, start)
			}
			if calls.count() != want {
				t.Errorf("applied %d messages, want %d", calls.count(), want)
			}
			gap := r.awaitGaps(1)[0]
			if gap.firstSeq != first+1 || gap.lastSeq != first+1 || r.gapCounter() != 0 || r.gapUnknownCounter() != 1 {
				t.Errorf("recreation gap %+v, %d copies and %d unknown-extent events counted; want unknown size at %d, 0 copies and 1 event",
					gap, r.gapCounter(), r.gapUnknownCounter(), first+1)
			}
			var unguarded int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps
				where unmeasured and reason = 'consumer_recreated_unguarded' and first_seq = $1 and last_seq = $1`,
				int64(first+1)).Scan(&unguarded); err != nil {
				t.Fatal(err)
			}
			if unguarded != 1 {
				t.Errorf("the replaced durable wrote %d unmeasured consumer_recreated_unguarded rows at %d, want one", unguarded, first+1)
			}
		})
	}
}

func TestAChangeOfHolderBindsTheCIDurableAndNeverDeletesIt(t *testing.T) {
	t.Parallel()
	for _, mutant := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete-and-recreate=%t", mutant), func(t *testing.T) {
			counts := &heldCalls{}
			release := make(chan struct{})
			r := newCIRig(t, holdingRegistry("pending", counts, func(h cievents.HeldMessage) {
				<-release
			}), ciRigOptions{ackWait: time.Second})
			r.rowsTable()
			r.standIn()
			_, stop := r.start()
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			r.awaitBound()
			seq := r.publishDelivery(ciTestKind, "pending", `{}`)
			sub, err := r.js.PullSubscribe(standInFilter, "stand-in", natsgo.Bind(testnatsstream.NotificationsStream, "stand-in"))
			if err != nil {
				t.Fatal(err)
			}
			msgs, err := sub.Fetch(1, natsgo.MaxWait(time.Second))
			if err != nil || len(msgs) != 1 {
				t.Fatalf("stand-in fetched %d: %v", len(msgs), err)
			}
			if err := msgs[0].AckSync(); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "first holder starts", func() (int64, bool) { return counts.started.Load(), counts.started.Load() == 1 })
			floor := r.consumer().AckFloor.Stream
			created := r.consumer().Created
			close(release)
			stop()
			if mutant {
				if err := r.js.DeleteConsumer(testnatsstream.NotificationsStream, ciRigDurable); err != nil {
					t.Fatal(err)
				}
				if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
					Durable: ciRigDurable, AckPolicy: natsgo.AckExplicitPolicy,
					DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: floor + 1,
					FilterSubjects: ciDurableFilters, MaxDeliver: -1,
				}); err != nil {
					t.Fatal(err)
				}
			}
			r.startWith(holdingRegistry("pending", counts, func(h cievents.HeldMessage) {
				if err := h.Ack(); err != nil {
					t.Errorf("acknowledge after handover: %v", err)
				}
			}), r.metrics)
			if mutant {
				r.awaitGaps(1)
				r.awaitFetches(2)
				if counts.started.Load() != 1 || r.gapCounter() != 0 || r.gapUnknownCounter() != 1 {
					t.Errorf("mutant holder starts %d, gaps %+v, %d copies and %d unknown-extent events counted; want lost copy and one gap of unknown extent",
						counts.started.Load(), r.gapRows(), r.gapCounter(), r.gapUnknownCounter())
				}
			} else {
				r.awaitAckFloor(seq)
				if counts.started.Load() != 2 || len(r.gapRows()) != 0 {
					t.Errorf("after handover holder starts %d, gaps %+v", counts.started.Load(), r.gapRows())
				}
				if got := r.consumer().Created; !got.Equal(created) {
					t.Errorf("the durable's created moved from %s to %s across the change of holder", created, got)
				}
			}
		})
	}
}

// The receipts lane binds the durable the hub provisions and never creates or changes it. A change
// of holder binds that durable: the next holder applies what it kept while no process held the
// lane, and it keeps its creation and its configuration.
func TestAChangeOfHolderBindsTheReceiptsDurableAndNeverDeletesIt(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	if _, err := r.js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy, ReplayPolicy: natsgo.ReplayInstantPolicy, MaxDeliver: -1, MaxAckPending: 1000,
		AckWait: 2 * time.Minute,
	}); err != nil {
		t.Fatal(err)
	}
	provisioned, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	first, stop := r.startLane(cievidence.ReceiptsDurable)
	before := r.publish(laneReceipt("receipt-before-handover", 3421, 42))
	r.awaitLane(first, before, provisioned.Created)
	stop()
	r.awaitNoPull(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	after := r.publish(laneReceipt("receipt-after-handover", 3422, 43))
	second, _ := r.startLane(cievidence.ReceiptsDurable)
	r.awaitLane(second, after, provisioned.Created)
	r.requireHeldBy(second)
	info, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(info.Config, provisioned.Config) {
		t.Errorf("after the change of holder %s is configured %+v, want as provisioned %+v", cievidence.ReceiptsDurable, info.Config, provisioned.Config)
	}
	rows, err := r.pool.Query(t.Context(), `select delivery_guid || '@' || receipt_seq from ci_receipt_debts order by receipt_seq`)
	if err != nil {
		t.Fatal(err)
	}
	debts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{fmt.Sprintf("receipt-before-handover@%d", before), fmt.Sprintf("receipt-after-handover@%d", after)}; err != nil || !slices.Equal(debts, want) {
		t.Errorf("receipt debts %v (%v), want %v: each receipt applied once, from the sequence it was published at", debts, err, want)
	}
}

// The notifications lane creates its durable with its own configuration, the repair filter from the
// stream's start, where the hub holds none, and binds the one the hub holds as it stands. A change
// of holder binds the durable the first holder created: the next holder applies what it kept while
// no process held the lane, and it keeps its creation and its configuration.
func TestAChangeOfHolderBindsTheNotificationsDurableAndNeverDeletesIt(t *testing.T) {
	t.Parallel()
	calls := &recordingCI{}
	r := newCIRig(t, recordingRegistry(calls), ciRigOptions{noDurable: true})
	r.standIn()
	const repair = `{"repair":true,"kind":"check_run","repo":"octo-org/octo-repo","reason":"read_failed","status":502}`
	before := r.publishDelivery(contracts.GithubCIRepair, "repair-before-handover", repair)
	first, stop := r.startLane(cievidence.NotificationsDurable)
	created := testwait.Until(t, "the first holder to create "+cievidence.NotificationsDurable, func() (*natsgo.ConsumerInfo, bool) {
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return nil, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return info, true
	})
	if got := created.Config; got.FilterSubject != "notifications.github.*.*.ci.repair" || len(got.FilterSubjects) != 0 || got.DeliverPolicy != natsgo.DeliverAllPolicy {
		t.Fatalf("the first holder created %s filtering %q and %v by deliver policy %d; want only notifications.github.*.*.ci.repair by %d, from the stream's start",
			cievidence.NotificationsDurable, got.FilterSubject, got.FilterSubjects, got.DeliverPolicy, natsgo.DeliverAllPolicy)
	}
	r.awaitLane(first, before, created.Created)
	stop()
	r.awaitNoPull(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
	after := r.publishDelivery(contracts.GithubCIRepair, "repair-after-handover", repair)
	second, _ := r.startLane(cievidence.NotificationsDurable)
	r.awaitLane(second, after, created.Created)
	r.requireHeldBy(second)
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(info.Config, created.Config) {
		t.Errorf("after the change of holder %s is configured %+v, want as the first holder created it %+v", cievidence.NotificationsDurable, info.Config, created.Config)
	}
	var applied []string
	for _, msg := range calls.all() {
		applied = append(applied, fmt.Sprintf("%s@%d", msg.ID, msg.StreamSeq))
	}
	if want := []string{fmt.Sprintf("repair-before-handover@%d", before), fmt.Sprintf("repair-after-handover@%d", after)}; !slices.Equal(applied, want) {
		t.Errorf("applied %v, want %v: each repair applied once, from the sequence it was published at", applied, want)
	}
}

func laneReceipt(delivery string, object, rawSeq int) contracts.Envelope {
	receipt := ciEnvelope(contracts.GitHubCIReceiptKind, delivery, fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},`+
		`"head_sha":"%s","kind":"check_run","object_id":%d,"raw_stream":"ENVOY_CI_COPIES","raw_epoch":123456,"raw_sequence":%d}`,
		strings.Repeat("a", 40), object, rawSeq))
	receipt.Source = "envoy"
	receipt.DedupeKey = contracts.GitHubCIReceiptDedupeKey(delivery)
	receipt.Topic = cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	return receipt
}
