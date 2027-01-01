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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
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
	tag, err := r.pool.Exec(t.Context(), `update duty_holds set holder = gen_random_uuid() where name = $1`, intakeHoldName(ciRigPositionKey))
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

func TestTheIntakesLagHasNoValueWhileTheServerCounts(t *testing.T) {
	t.Parallel()
	const lag, counted = "envoy_dispatch_ci_intake_lag_messages", "answers.counted"
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.INFO."+ciRigStream+"."+ciRigDurable)
	r := newCIRigOn(t, relay.URL(), recordingRegistry(&recordingCI{}), ciRigOptions{})
	testnats.CountOn(t, testnats.Connect(t, url), counted, relay.Subject())
	r.start()
	for _, counting := range []bool{false, true, false} {
		want := "0"
		relay.Arm(0)
		if counting {
			want = ""
			relay.Misdirect(0, 1<<20, counted)
		}
		testwait.Until(t, fmt.Sprintf("the lag of the intake to read %q with the server counting %t", want, counting), func() (string, bool) {
			got := r.metricValue(lag)
			return got, got == want
		})
		if !strings.Contains(r.metric(lag), "# TYPE "+lag+" gauge") {
			t.Fatalf("with the server counting %t the intake exports no gauge %s:\n%s", counting, lag, r.metric(lag))
		}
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
	atTry := map[int]string{}
	r.startWith(r.registry, holder)
	testwait.Until(t, "three binds that found no durable", func() (int, bool) {
		n := len(r.logged("dispatch ci intake: bind the durable"))
		atTry[n] = bound(holder)
		return n, n >= 3
	})
	for try, got := range atTry {
		if got != "0" {
			t.Errorf("after %d binds that found no durable the holder reads envoy_dispatch_ci_intake_bound %s, want 0", try, got)
		}
	}
	if got := bound(holder); got != "0" {
		t.Fatalf("the process that finds no durable reads envoy_dispatch_ci_intake_bound %s, want 0", got)
	}
	r.startWith(r.registry, other)
	r.makeDurable()
	r.awaitBound()
	testwait.Until(t, "the holder to read bound", func() (string, bool) {
		got := bound(holder) + "/" + bound(other)
		return got, got == "1/0" || got == "0/1"
	})
	if got := bound(holder) + "/" + bound(other); got != "1/0" && got != "0/1" {
		t.Fatalf("the two processes read bound %s, want one 1 and one 0", got)
	}
}

func (r *ciRig) applyOne() (seq uint64, stored time.Time) {
	r.t.Helper()
	seq = r.publishDelivery(ciTestKind, "applied", `{}`)
	msg, err := r.js.GetMsg(ciRigStream, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	r.awaitAckFloor(seq)
	return seq, msg.Time.Truncate(time.Microsecond)
}

func (r *ciRig) gapPastExpiry(seq uint64) ciGap {
	r.t.Helper()
	r.awaitStreamFirst(seq + 1)
	r.awaitGaps(1)
	r.awaitFetches(3)
	return r.gapRows()[0]
}

func TestAMessageLeftUnworkedIsRecordedAsAGap(t *testing.T) {
	t.Parallel()
	t.Run("commit", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
		r.start()
		r.awaitBound()
		first, applied := r.applyOne()
		failingCommits(r)
		seq := r.publishDelivery(ciTestKind, "unworked", `{}`)
		stored, err := r.js.GetMsg(ciRigStream, seq)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "message fetched", func() (ciRigPosition, bool) {
			p, ok := r.position()
			return p, ok && p.fetched >= int64(seq) && p.behindSince != nil &&
				p.behindSince.Sub(stored.Time) < time.Millisecond && stored.Time.Sub(*p.behindSince) < time.Millisecond
		})
		r.setMaxAge(2 * time.Second)
		gap := r.gapPastExpiry(seq)
		if len(r.gapRows()) != 1 || r.gapCounter() != 1 || len(r.logged(ciGapsLost)) != 1 ||
			gap.firstSeq != first+1 || gap.lastSeq < seq || !gap.from.Equal(applied) {
			t.Errorf("gap %+v, rows %+v, count %d, logs %d; want one gap from %d past %d, from the time %s of the last message applied",
				gap, r.gapRows(), r.gapCounter(), len(r.logged(ciGapsLost)), first+1, seq, applied)
		}
	})
	t.Run("parked and caught up", func(t *testing.T) {
		t.Parallel()
		r := newCIRig(t, cievents.NewRegistry(), ciRigOptions{maxAge: time.Hour})
		r.start()
		r.awaitBound()
		seq := r.publishDelivery("check_suite", "parked", `{}`)
		r.awaitAckFloor(seq)
		if _, ok := r.parked(r.streamEpoch(), seq); !ok {
			t.Fatal("message not parked")
		}
		r.setMaxAge(2 * time.Second)
		r.awaitExpired(seq)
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
		lost := r.publishDelivery(ciTestKind, "first-loss", `{}`)
		r.awaitGaps(1)
		r.awaitFetches(3)
		if r.gapCounter() != 1 {
			t.Fatalf("first gap count %d, want 1", r.gapCounter())
		}
		r.awaitStreamFirst(lost + 1)
		r.setMaxAge(time.Hour)
		setBeforeCommit(t, r.tuning, nil)
		r.awaitAckFloor(r.publishDelivery(ciTestKind, "applied-after-the-loss", `{}`))
		testwait.Until(t, "the first gap to close when caught up", func() (int, bool) {
			var closed int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps where closed_at is not null`).Scan(&closed); err != nil {
				t.Fatal(err)
			}
			return closed, closed == 1
		})
		failingCommits(r)
		r.publishDelivery(ciTestKind, "second-loss", `{}`)
		r.setMaxAge(2 * time.Second)
		r.awaitGaps(2)
		if r.gapCounter() != 2 {
			t.Errorf("two separate gaps counted %d, want 2", r.gapCounter())
		}
	})
	t.Run("a changed durable while the row is open counts again", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		reading := ciStreamReading{epoch: 1, lastSeq: 5, consumerCreated: 7, now: base, maxAge: time.Hour, quiet: true}
		check := func(at time.Time, quiet bool, created int64) []ciGap {
			t.Helper()
			reading.now, reading.quiet, reading.consumerCreated = at, quiet, created
			_, counted, err := watchCIPosition(t.Context(), pool, ciRigPositionKey, func(context.Context, ciPosition) (ciStreamReading, error) {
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
		var rows, open int
		if err := pool.QueryRow(t.Context(), `select count(*), count(*) filter (where closed_at is null) from ci_event_gaps`).Scan(&rows, &open); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || open != 1 {
			t.Fatalf("gap rows = %d, open = %d; want the one open row extended", rows, open)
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
		if _, _, err := watchCIPosition(ctx, pool, ciRigPositionKey, func(context.Context, ciPosition) (ciStreamReading, error) {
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

const outlastsAStall = time.Minute

// The first two messages stand in the stream before the intake starts, so one fetch brings both, and
// its check dates behind_since from the one that is then applied. From then on it has to be the other.
//
// A pull whose end the process sleeps through can drop a message, and NATS sends it again only after
// the durable's ack wait. So a pull is long here, and each check comes from one more message.
//
// Mutant: behind_since advances only when quiet (it reads the time of the bind; fails).
func TestAHandedBackMessageDatesBehindSinceWhileNewerOnesAreApplied(t *testing.T) {
	t.Parallel()
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_traffic", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if strings.HasPrefix(msg.ID, "later-") {
				return fmt.Errorf("%w: for the whole test", cievents.RetryLater)
			}
			return nil
		}))
	r := newCIRig(t, registry, ciRigOptions{maxAge: time.Hour})
	r.tuning.retryLaterDelay, r.tuning.fetchWait = time.Hour, outlastsAStall
	r.publishDelivery(ciTestKind, "traffic-0", `{}`)
	oldest := r.publishDelivery(ciTestKind, "later-0", `{}`)
	msg, err := r.js.GetMsg(ciRigStream, oldest)
	if err != nil {
		t.Fatal(err)
	}
	stored := msg.Time.Truncate(time.Microsecond)
	r.start()
	for i := 1; i <= 3; i++ {
		r.publishDelivery(ciTestKind, fmt.Sprintf("later-%d", i), `{}`)
		r.awaitApplied(r.publishDelivery(ciTestKind, fmt.Sprintf("traffic-%d", i), `{}`))
		testwait.Until(t, fmt.Sprintf("the %d overlapping hand-backs alone to stay unacknowledged", i+1), func() (string, bool) {
			info := r.consumer()
			return fmt.Sprintf("floor %d, ack pending %d", info.AckFloor.Stream, info.NumAckPending),
				info.AckFloor.Stream == oldest-1 && info.NumAckPending == i+1
		})
		r.awaitApplied(r.publishDelivery(ciTestKind, fmt.Sprintf("checked-%d", i), `{}`))
		if p, _ := r.position(); p.behindSince == nil || !p.behindSince.Equal(stored) {
			t.Fatalf("with %d newer messages applied behind_since is %v, want %s, when the stream stored the oldest handed-back message", i, p.behindSince, stored)
		}
	}
	if gaps := r.gapRows(); len(gaps) != 0 {
		t.Errorf("continuous traffic produced gaps %+v", gaps)
	}
}

// The intake hands three messages back again and again, and the test lets one after the other be
// applied. Each time the next one is the oldest.
//
// Mutant: behind_since advances only when quiet (it keeps the time of the bind; fails).
func TestBehindSinceStepsToTheNextHandBackOnceTheOldestIsApplied(t *testing.T) {
	t.Parallel()
	var released atomic.Uint64
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_steps", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if msg.StreamSeq > released.Load() {
				return fmt.Errorf("%w: until the test releases it", cievents.RetryLater)
			}
			return nil
		}))
	r := newCIRig(t, registry, ciRigOptions{maxAge: time.Hour})
	r.tuning.retryLaterDelay, r.tuning.fetchWait = 50*time.Millisecond, outlastsAStall
	last := r.publishDeliveries(ciTestKind, 3)
	r.start()
	for seq := uint64(1); seq <= last; seq++ {
		msg, err := r.js.GetMsg(ciRigStream, seq)
		if err != nil {
			t.Fatal(err)
		}
		stored := msg.Time.Truncate(time.Microsecond)
		testwait.Until(t, fmt.Sprintf("behind_since to be %s, when the stream stored message %d, the oldest one handed back", stored, seq), func() (*time.Time, bool) {
			p, _ := r.position()
			return p.behindSince, p.behindSince != nil && p.behindSince.Equal(stored)
		})
		released.Store(seq)
	}
	r.awaitAckFloor(last)
	if gaps := r.gapRows(); len(gaps) != 0 {
		t.Errorf("hand-backs that were all applied produced gaps %+v", gaps)
	}
}

// The newer message is fetched before the hand-back expires and applied after it, so the next check
// finds the applied position at the stream's end and past the loss: neither a lost prefix nor a
// message waiting to be applied shows it.
//
// Mutants: a check only forgets a hand-back that left the stream (no row; fails); it neither records
// nor forgets one (no row; fails).
//
// The ack wait is short, so that a message which a pull drops while the process stands still comes again.
func TestAHandBackThatExpiresWhileANewerMessageIsAppliedIsOneGap(t *testing.T) {
	t.Parallel()
	registry := cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_lost_hand_back", &recordingCI{},
		func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if msg.ID == "later" {
				return fmt.Errorf("%w: for the whole test", cievents.RetryLater)
			}
			return nil
		}))
	r := newCIRig(t, registry, ciRigOptions{maxAge: time.Hour, ackWait: time.Second})
	r.tuning.retryLaterDelay = time.Hour
	r.start()
	r.awaitBound()
	later := r.publishDelivery(ciTestKind, "later", `{}`)
	r.awaitApplied(later)
	release, reached := r.blockCommits(nil)
	t.Cleanup(release)
	newer := r.publishDelivery(ciTestKind, "newer", `{}`)
	testwait.Until(t, "the newer message's commit to be held", func() (int64, bool) { return reached(), reached() > 0 })
	r.setMaxAge(2 * time.Second)
	r.awaitExpired(later)
	release()
	r.awaitApplied(newer)
	testwait.Until(t, "the durable to hold nothing", func() (string, bool) {
		info := r.consumer()
		return fmt.Sprintf("ack pending %d, pending %d", info.NumAckPending, info.NumPending), info.NumAckPending == 0 && info.NumPending == 0
	})
	r.awaitWatches(3)
	var rows, closed int
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(closed_at) from ci_event_gaps`).Scan(&rows, &closed); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || closed != 1 || r.gapCounter() != 1 {
		t.Errorf("after the hand-back expired: %d gap rows, %d of them closed, counted %d; want one row, which the next quiet check closed, counted once",
			rows, closed, r.gapCounter())
	}
}

// NATS delivers the second message to the test between the intake's fetch and its check, as it does
// with one that a pull drops at its end: the durable waits for it, and the intake never read it. Both
// messages are older than the commit of the first by more than the last MaxAge, and the commit is not.
//
// Mutant: the commit takes the present (no row; fails).
func TestAMessageThatNATSDeliveredAndTheIntakeNeverReadIsOneGap(t *testing.T) {
	t.Parallel()
	const maxAge = 2 * time.Second
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
	r.tuning.fetchWait = outlastsAStall
	fetched, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var once sync.Once
	hold := func(_ context.Context, n int, _ error) {
		if n > 0 {
			once.Do(func() {
				close(fetched)
				<-resume
			})
		}
	}
	setAfterFetch(t, r.tuning, &hold)
	r.start()
	t.Cleanup(release)
	r.awaitBound()
	first := r.publishDelivery(ciTestKind, "applied-before", `{}`)
	testwait.Receive(t, "the fetch of the first message to end", fetched)
	unread := r.publishDelivery(ciTestKind, "unread", `{}`)
	if _, err := r.admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+ciRigStream+"."+ciRigDurable, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("take message %d from the durable: %v", unread, err)
	}
	testwait.Span(t, 2*maxAge, "both messages to grow older than the commit by more than the last MaxAge")
	release()
	testwait.Until(t, "the durable to wait for the unread message alone", func() (string, bool) {
		info := r.consumer()
		return fmt.Sprintf("floor %d, ack pending %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream == first && info.NumAckPending == 1
	})
	r.awaitApplied(r.publishDelivery(ciTestKind, "applied-after", `{}`))
	r.setMaxAge(maxAge)
	r.awaitExpired(unread)
	last := r.publishDelivery(ciTestKind, "checked", `{}`)
	testwait.Until(t, "one more message to be applied", func() (ciRigPosition, bool) {
		if _, err := r.js.GetMsg(ciRigStream, last); errors.Is(err, natsgo.ErrMsgNotFound) {
			last = r.publishDelivery(ciTestKind, fmt.Sprintf("checked-after-%d", last), `{}`)
		}
		p, _ := r.position()
		return p, p.lastApplied >= int64(last)
	})
	if gaps := r.gapRows(); len(gaps) != 1 || r.gapCounter() != 1 {
		t.Errorf("after the unread message expired: gaps %+v, counted %d; want one", gaps, r.gapCounter())
	}
}

// One fetch takes at most ciFetchMax messages, so a longer backlog leaves one in the stream. A pull that
// nobody reads then takes it, and a newer message is applied, so its loss shows in behind_since alone.
//
// Mutant: the commit takes the time of the check although NATS has a message that it has not delivered
// (the loss counts as none; fails).
func TestAMessageDeliveredAfterAFullFetchAndNeverReadIsOneGap(t *testing.T) {
	t.Parallel()
	const maxAge = 2 * time.Second
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
	r.tuning.fetchWait = outlastsAStall
	applied, resume := make(chan int, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var once sync.Once
	fetched := func(n int) {
		r.fetches.Add(1)
		if n > 0 {
			once.Do(func() {
				applied <- n
				<-resume
			})
		}
	}
	setFetched(t, r.tuning, &fetched)
	unread := r.publishDeliveries(ciTestKind, ciFetchMax+1)
	testwait.Span(t, 2*maxAge, "the messages to grow older than the commit of the full fetch by more than the last MaxAge")
	r.start()
	t.Cleanup(release)
	if n := testwait.Receive(t, "the first fetch to be applied", applied); n != ciFetchMax {
		t.Fatalf("the first fetch brought %d messages, want %d", n, ciFetchMax)
	}
	before, _ := r.position()
	reply, err := r.admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+ciRigStream+"."+ciRigDurable, []byte(`{"batch":1}`))
	if err != nil {
		t.Fatalf("take message %d from the durable: %v", unread, err)
	}
	if meta, err := reply.Metadata(); err != nil || meta.Sequence.Stream != unread {
		t.Fatalf("the test took %+v (%v), want message %d", meta, err, unread)
	}
	release()
	testwait.Until(t, "the durable to wait for the unread message alone", func() (string, bool) {
		info := r.consumer()
		return fmt.Sprintf("floor %d, ack pending %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream == unread-1 && info.NumAckPending == 1
	})
	r.awaitApplied(r.publishDelivery(ciTestKind, "applied-after", `{}`))
	stored, err := r.js.GetMsg(ciRigStream, unread)
	if err != nil {
		t.Fatal(err)
	}
	r.setMaxAge(maxAge)
	r.awaitExpired(unread)
	last := r.publishDelivery(ciTestKind, "checked", `{}`)
	testwait.Until(t, "one more message to be applied", func() (ciRigPosition, bool) {
		if _, err := r.js.GetMsg(ciRigStream, last); errors.Is(err, natsgo.ErrMsgNotFound) {
			last = r.publishDelivery(ciTestKind, fmt.Sprintf("checked-after-%d", last), `{}`)
		}
		p, _ := r.position()
		return p, p.lastApplied >= int64(last)
	})
	t.Logf("message %d stored at %s; behind_since after the full fetch's commit %s", unread, stored.Time, before.behindSince)
	if gaps := r.gapRows(); len(gaps) != 1 || r.gapCounter() != 1 {
		t.Errorf("after the unread message expired: gaps %+v, counted %d; want one", gaps, r.gapCounter())
	}
}

func TestAStopLongerThanMaxAgeRecordsOneGap(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
	_, stop := r.start()
	r.awaitBound()
	first, applied := r.applyOne()
	failingCommits(r)
	seq := r.publishDelivery(ciTestKind, "pending", `{}`)
	testwait.Until(t, "pending message fetched", func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.fetched >= int64(seq) && p.behindSince != nil
	})
	stop()
	r.setMaxAge(2 * time.Second)
	r.awaitExpired(seq)
	r.start()
	gap := r.gapPastExpiry(seq)
	if gap.firstSeq != first+1 || gap.lastSeq < seq || !gap.from.Equal(applied) || r.gapCounter() != 1 {
		t.Errorf("gap %+v, count %d; want one gap from %d past %d, from the time %s of the last message applied", gap, r.gapCounter(), first+1, seq, applied)
	}
}

func TestTheGapCheckRunsAtBindAndAfterEachFetchNotOnATimer(t *testing.T) {
	t.Parallel()
	const seesTimersWithin = 2 * time.Second
	r := newCIRig(t, recordingRegistry(&recordingCI{}), ciRigOptions{maxAge: time.Hour})
	const label = "test"
	pprof.Do(t.Context(), pprof.Labels(label, t.Name()), func(context.Context) { r.start() })
	r.awaitBound()
	release, reached := r.blockCommits(nil)
	t.Cleanup(release)
	r.publishDelivery(ciTestKind, "blocked", `{}`)
	testwait.Until(t, "blocked commit", func() (int64, bool) { return reached(), reached() > 0 })
	waiting := r.publishDelivery(ciTestKind, "waiting", `{}`)
	watched := r.watches.Load()
	r.setMaxAge(seesTimersWithin)
	r.awaitExpired(waiting)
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

func TestALostCIDurableIsCreatedAgainAtItsPosition(t *testing.T) {
	t.Parallel()
	for _, truncate := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-sequence-advanced=%t", truncate), func(t *testing.T) {
			calls := &recordingCI{}
			r := newCIRig(t, recordingRegistry(calls), ciRigOptions{})
			r.standIn()
			repair := func(delivery string) uint64 {
				return r.publishDelivery(contracts.GithubCIRepair, delivery,
					`{"repair":true,"kind":"check_run","repo":"octo-org/octo-repo","reason":"read_failed","status":502}`)
			}
			stop := r.startRepairLane()
			first := repair("already-applied")
			r.awaitRepairFloor(first)
			stop()
			for i := range 2 {
				repair(fmt.Sprintf("before-loss-%d", i))
			}
			if err := r.js.DeleteConsumer(testnatsstream.NotificationsStream, cievidence.NotificationsDurable); err != nil {
				t.Fatal(err)
			}
			var last uint64
			for i := range 3 {
				last = repair(fmt.Sprintf("after-loss-%d", i))
			}
			start, want := first+1, 6
			if truncate {
				if err := r.js.PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: first + 2}); err != nil {
					t.Fatal(err)
				}
				start, want = first+2, 5
			}
			r.startRepairLane()
			r.awaitRepairFloor(last)
			info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
			if err != nil {
				t.Fatal(err)
			}
			if info.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || info.Config.OptStartSeq != start {
				t.Errorf("recreated durable starts as %+v, want sequence %d", info.Config, start)
			}
			if calls.count() != want {
				t.Errorf("applied %d messages, want %d", calls.count(), want)
			}
		})
	}
}

func TestAChangeOfHolderBindsTheCIDurableAndNeverDeletesIt(t *testing.T) {
	t.Parallel()
	for _, mutant := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete-and-recreate=%t", mutant), func(t *testing.T) {
			var started atomic.Int64
			applying := func(answer func(context.Context) error) *cievents.Registry {
				return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_handover", &recordingCI{}, func(ctx context.Context, _ pgx.Tx, _ cievents.Message) error {
					started.Add(1)
					return answer(ctx)
				}))
			}
			untilTheStop := func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}
			r := newCIRig(t, applying(untilTheStop), ciRigOptions{ackWait: time.Second})
			_, stop := r.start()
			r.awaitBound()
			seq := r.publishDelivery(ciTestKind, "pending", `{}`)
			testwait.Until(t, "first holder starts", func() (int64, bool) { return started.Load(), started.Load() == 1 })
			created := r.consumer().Created
			stop()
			if mutant {
				if err := r.js.DeleteConsumer(ciRigStream, ciRigDurable); err != nil {
					t.Fatal(err)
				}
				if _, err := r.js.AddConsumer(ciRigStream, &natsgo.ConsumerConfig{
					Durable: ciRigDurable, AckPolicy: natsgo.AckExplicitPolicy,
					DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: seq + 1,
					FilterSubject: cievidence.CopiesSubjects, MaxDeliver: -1,
				}); err != nil {
					t.Fatal(err)
				}
			}
			r.startWith(applying(func(context.Context) error { return nil }), r.metrics)
			if mutant {
				r.awaitGaps(1)
				r.awaitFetches(2)
				if started.Load() != 1 || r.gapCounter() != 1 {
					t.Errorf("mutant holder starts %d, gaps %+v, count %d; want lost copy and one gap", started.Load(), r.gapRows(), r.gapCounter())
				}
				if gap := r.gapRows()[0]; gap.firstSeq != seq+1 || gap.lastSeq != seq+1 {
					t.Errorf("the changed durable's gap is %+v, want unknown size at %d, the sequence after the last one fetched", gap, seq+1)
				}
			} else {
				r.awaitAckFloor(seq)
				if started.Load() != 2 || len(r.gapRows()) != 0 {
					t.Errorf("after handover holder starts %d, gaps %+v", started.Load(), r.gapRows())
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
