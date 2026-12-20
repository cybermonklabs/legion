package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The heads of the record watch's rows: whole commits, one per row that needs a record of its own.
var (
	watchH1 = sha("1")
	watchH2 = sha("2")
	watchH3 = sha("3")
	watchH4 = sha("4")
)

// The pull requests of the record watch's rows, all of acme/tools but the last: #70, open at
// watchH1, attributed to ACME-1 and linked by ACME-2; #77, open at watchH1 and attributed to
// ACME-1, which the write between a watch's start and its mark writes; #79, open and attributed to
// WATCH-SENTINEL, whose writes are the rows' barrier; and other/repo#80, open and held by no
// issue.
const (
	watchedPull   = 70
	betweenPull   = 77
	sentinelPull  = 79
	unheldPull    = 80
	watchSentinel = "WATCH-SENTINEL"
)

// recordWatchRig is a database of its own holding the issues and pull requests above, the
// listener's own CI store on a NATS server (an account of the package's shared one, or a server
// of the row's own), opened when the row makes the bucket (openBucket), and the count of the
// watch's attaches (recordWatchAttached).
type recordWatchRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	url      string
	listener *cistore.Store
	conn     *natsgo.Conn
	attaches atomic.Int64
	// barriers numbers the sentinel's runs, so each barrier writes a run of its own.
	barriers atomic.Uint64
	// between, when set, runs at the next attach, between the watch's start and its mark.
	between atomic.Pointer[func()]
}

func newRecordWatchRig(t *testing.T, url string) *recordWatchRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedMarksIssues(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'ACME', 3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
	`, watchSentinel); err != nil {
		t.Fatalf("seed issue %s: %v", watchSentinel, err)
	}
	storeMarksHead(t, ctx, pool, marksRepo, watchedPull, watchH1, "open", marksIssue)
	linkPullRequest(t, ctx, pool, marksLinked, marksRepo, watchedPull)
	storeMarksHead(t, ctx, pool, marksRepo, betweenPull, watchH1, "open", marksIssue)
	storeMarksHead(t, ctx, pool, marksRepo, sentinelPull, watchH1, "open", watchSentinel)
	storeMarksHead(t, ctx, pool, marksOtherRepo, unheldPull, watchH1, "open", "")
	r := &recordWatchRig{t: t, ctx: ctx, pool: pool, url: url}
	hook := func() {
		r.attaches.Add(1)
		if between := r.between.Swap(nil); between != nil {
			(*between)()
		}
	}
	tuningFor(t).recordWatchAttached.Store(&hook)
	return r
}

// openBucket makes envoy_ci_state as a test fixture does, by opening the listener's store
// (cistore.Open) on a fixture's connection (bustest.Fixture), with an hour's MaxAge.
func (r *recordWatchRig) openBucket() {
	r.t.Helper()
	r.conn = testnats.Connect(r.t, r.url)
	r.t.Cleanup(r.conn.Close)
	listener, err := cistore.Open(r.ctx, bustest.Fixture(r.conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		r.t.Fatalf("open the listener's CI store: %v", err)
	}
	r.t.Cleanup(listener.StopWatch)
	if err := listener.WaitForCacheReady(testnats.Context(r.t)); err != nil {
		r.t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	r.listener = listener
}

// writeRecordWindow is how long writeRecord goes on writing a write the store keeps giving up on,
// from the first give-up: a stall of a few seconds is outlasted in a few attempts, and a store that
// answers no write at all fails the row within a minute rather than at the binary's deadline.
const writeRecordWindow = time.Minute

// writeRecord makes write, one write of the listener's store (cistore.Store.Record), again while
// the store gives it up at its own bound, until it is answered otherwise or writeRecordWindow has
// passed since the first give-up. A write the store gave up on answers context.DeadlineExceeded:
// its KV calls went unanswered for production's RecordWait (4 s), which a CI runner whose cores are
// all busy and whose disk is waited on can pass for one write (#10399's run 50368164618: the machine
// 4 of 4 cores busy, then 2.2 waiting on I/O, as two rows' writes went unanswered). The rows set
// records up through it and assert what the watch and the intake make of them, not that a write
// meets production's bound. Writing again is what a redelivery does: the write is a compare-and-swap
// of the record read afresh, so one that landed after it was given up is read back and adds nothing,
// as long as write sends the same observation each time
// (TestARecordWriteWhoseAnswerIsLostAfterItLandedIsWrittenOnce).
func writeRecord(t *testing.T, write func() error) error {
	t.Helper()
	var giveUpAt time.Time
	for {
		err := write()
		if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if giveUpAt.IsZero() {
			giveUpAt = time.Now().Add(writeRecordWindow)
		} else if time.Now().After(giveUpAt) {
			return err
		}
		t.Logf("the CI store gave up on a write at its own bound (%v); writing it again", err)
	}
}

// record writes a run of acme/tools' pull request number at sha as the listener's webhook route
// does (cistore.Store.Record).
func (r *recordWatchRig) record(number int, sha, name string, id uint64, status, conclusion string) {
	r.t.Helper()
	// Read once, so a write made again after one that landed is the same observation, which the
	// record already holds, not a later one that would replace it.
	observed := time.Now().UTC().Format(time.RFC3339)
	if err := writeRecord(r.t, func() error {
		return r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number),
			SHA: sha, CheckName: name, CheckRunID: id, URL: fmt.Sprintf("https://github.com/acme/tools/runs/%d", id),
			Status: status, Conclusion: conclusion, ObservedAt: observed})
	}); err != nil {
		r.t.Fatalf("record run %d of acme/tools#%d at %.7s: %v", id, number, sha, err)
	}
}

// overflow writes runs of acme/tools' pull request number at sha through the listener's store until
// the store refuses one past the record's bound and writes the record overflowed.
func (r *recordWatchRig) overflow(number int, sha string) {
	r.t.Helper()
	for i := range 200 {
		err := writeRecord(r.t, func() error {
			return r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number), SHA: sha,
				CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
				Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
		})
		if errors.Is(err, bus.ErrTooLarge) {
			if !r.state(number, sha).Overflowed {
				r.t.Fatalf("the record of acme/tools#%d at %.7s refused a run past its bound and is not marked overflowed", number, sha)
			}
			return
		}
		if err != nil {
			r.t.Fatalf("record a run of acme/tools#%d: %v", number, err)
		}
	}
	r.t.Fatalf("200 runs of acme/tools#%d fit the record, want one refused past its bound", number)
}

// bucket is the CI bucket through jetstream, for a read of a record and a put no writer of this
// module makes.
func (r *recordWatchRig) bucket() jetstream.KeyValue {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(r.t), bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func watchKey(number int, sha string) string {
	return cistore.Key("acme", "tools", strconv.Itoa(number), sha)
}

// state is the record of acme/tools' pull request number at sha as the bucket holds it.
func (r *recordWatchRig) state(number int, sha string) cistore.State {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), watchKey(number, sha))
	if err != nil {
		r.t.Fatalf("read the record of acme/tools#%d at %.7s: %v", number, sha, err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.t.Fatalf("decode the record of acme/tools#%d at %.7s: %v", number, sha, err)
	}
	return st
}

// put writes st as the record of acme/tools' pull request number at sha, for a write of the
// listener's that no exported call of its store makes.
func (r *recordWatchRig) put(number int, sha string, st cistore.State) {
	r.t.Helper()
	value, err := json.Marshal(st)
	if err != nil {
		r.t.Fatalf("encode the record of acme/tools#%d: %v", number, err)
	}
	if _, err := r.bucket().Put(testnats.Context(r.t), watchKey(number, sha), value); err != nil {
		r.t.Fatalf("put the record of acme/tools#%d: %v", number, err)
	}
}

// claim claims the settlement of the record of acme/tools' pull request number at sha as the
// summary loop does (cistore.Store.ClaimSettlement), for its current generation.
func (r *recordWatchRig) claim(number int, sha string) cistore.State {
	r.t.Helper()
	st := r.state(number, sha)
	claimed, ok, err := r.listener.ClaimSettlement(watchKey(number, sha), st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of acme/tools#%d at %.7s = %t, %v; want it claimed", number, sha, ok, err)
	}
	return claimed
}

// settle marks the record's claimed state settled, as the summary loop does once it has
// published the settlement (cistore.Store.MarkSettled).
func (r *recordWatchRig) settle(number int, sha string, claimed cistore.State) {
	r.t.Helper()
	if marked, err := r.listener.MarkSettled(watchKey(number, sha), claimed); err != nil || !marked {
		r.t.Fatalf("mark the settlement of acme/tools#%d at %.7s = %t, %v; want it marked", number, sha, marked, err)
	}
}

// barrier writes a run of #79 at its current head and waits until the watch has applied that put,
// which moves #79's expiry later: the watch applies puts in order, so every put before the barrier
// has been applied, and every mark it made is in, by then.
func (r *recordWatchRig) barrier() {
	r.t.Helper()
	before, _ := r.expiresAt(sentinelPull)
	r.record(sentinelPull, watchH1, "sentinel", 5000+r.barriers.Add(1), "in_progress", "")
	waitFor(r.t, func() bool {
		at, kept := r.expiresAt(sentinelPull)
		return kept && at.After(before)
	}, func() string {
		return fmt.Sprintf("the watch never applied the barrier's write: #79's expiry stays %s", before)
	})
}

// holders is the marks of the two issues holding #70, after a barrier.
func (r *recordWatchRig) holders() (attributed, linked int) {
	r.t.Helper()
	r.barrier()
	marks := marksByIssue(r.t, r.ctx, r.pool)
	return marks[marksIssue], marks[marksLinked]
}

// awaitAttaches waits until the watch has attached n times, and its mark of that attach is in:
// the barrier comes after it.
func (r *recordWatchRig) awaitAttaches(n int64) {
	r.t.Helper()
	waitFor(r.t, func() bool { return r.attaches.Load() >= n }, func() string {
		return fmt.Sprintf("the record watch attached %d times, want %d", r.attaches.Load(), n)
	})
	r.barrier()
}

// row runs what as one row: it clears the marks, runs write, and fails unless both issues holding
// #70 hold marks exactly when marked says so, and ACME-OTHER, which holds no pull request a row
// writes, holds none.
func (r *recordWatchRig) row(what string, marked bool, write func()) {
	r.t.Helper()
	clearMarks(r.t, r.ctx, r.pool)
	write()
	attributed, linked := r.holders()
	if (attributed > 0) != marked || (linked > 0) != marked {
		r.t.Fatalf("%s: ACME-1 holds %d marks and ACME-2 %d; want both marked = %t", what, attributed, linked, marked)
	}
	if other := marksByIssue(r.t, r.ctx, r.pool)[marksOther]; other != 0 {
		r.t.Fatalf("%s: ACME-OTHER holds %d marks, want none", what, other)
	}
}

// expiresAt is the ci_record_expires_at of acme/tools' pull request number, and false where it is
// null.
func (r *recordWatchRig) expiresAt(number int) (time.Time, bool) {
	r.t.Helper()
	var at *time.Time
	if err := r.pool.QueryRow(r.ctx, `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`, marksRepo, number).Scan(&at); err != nil {
		r.t.Fatalf("read the expiry of acme/tools#%d: %v", number, err)
	}
	if at == nil {
		return time.Time{}, false
	}
	return *at, true
}

// startKeyedIntake runs the delivery intake with the App key on the rig's database and NATS, its
// client named as StartIntakes names it.
func (r *recordWatchRig) startKeyedIntake() *bus.Client {
	r.t.Helper()
	client, err := bus.ConnectOwningStream([]string{r.url}, bus.WithName(intakeConnectionName))
	if err != nil {
		r.t.Fatalf("connect the intake: %v", err)
	}
	r.t.Cleanup(client.Close)
	startIntake(r.t, newIntake(tuningFor(r.t), client, r.pool, deliveryTestLeases(r.t, r.pool), newFakeGitHub(r.t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(r.t, r.ctx, r.pool), NewAttributor()))
	return client
}

// startWatchOnly runs StartIntakes with no GitHub App key on the rig's database, connecting to url,
// and answers the CI record watch's client.
func (r *recordWatchRig) startWatchOnly(pool *store.Pool, url string) *bus.Client {
	r.t.Helper()
	var client *bus.Client
	runCtx, cancel := context.WithCancel(r.ctx)
	stop, err := startIntakes(runCtx, tuningFor(r.t), func(name string) (*bus.Client, error) {
		var err error
		client, err = bus.Connect([]string{url}, bus.WithName(name))
		return client, err
	}, pool, deliveryTestIntakeLeases(r.t, pool), nil, events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
	if err != nil {
		cancel()
		r.t.Fatalf("start the intakes with no GitHub App: %v", err)
	}
	r.t.Cleanup(func() {
		cancel()
		stop()
	})
	return client
}

// TestTheRecordWatchMarksAWriteThatBringsNoSettlement: the CI record has no table, so its writes
// mark the issues holding a pull request through the settlement the intake reads
// (handleChecksEnvelope) and through the watch of the record's keys (recordWatch), with every
// record written by the listener's own store (cistore.Store) on a NATS server:
//
//   - With the App key (the keyed intake runs the watch, markAll false): a write that leaves a job
//     running beside one that ended, an overflowed write and a write of a verification the
//     listener gave up on this very snapshot mark the attributed and the linked holder of #70; the
//     write that makes the record ready, the listener's claim of it, MarkVerified's write and a
//     settled record's write mark nothing, since the settlement is the intake's to mark; a write of
//     a pull request no issue holds marks nothing; each put of the current head keeps its expiry;
//     the watch's filter leaves the read and verify request keys out; and a write made after the
//     watch started and before its mark is applied by the watch.
//   - With the App key and no envoy_ci_state at the start, so the watch never attaches: the
//     take-over alone marks each issue holding an open attributed or linked head once, before it
//     binds the durable; a `pull_request` envelope is handled at once while the watch waits for
//     the bucket; once the listener makes it and writes a record, the watch attaches first and
//     marks every issue with an open head second.
//   - With no App key (StartIntakes, markAll true): the write that makes the record ready, a
//     post-settlement overflow, an in-progress rerun while the claim of an older generation is
//     attached, and a completed rerun under such a claim all mark; the claim of the current
//     generation and the settled write do not.
//   - With no App key, a connection the client replaces while the watch's hold stays held: a
//     terminal success written in the gap, before the replacement watch starts, is marked by the
//     mark the watch makes once it attaches again, with no restart and no new take of the hold.
//
// It fails at main, which has no record watch.
func TestTheRecordWatchMarksAWriteThatBringsNoSettlement(t *testing.T) {
	t.Parallel()
	t.Run("with the App key, a write that brings no settlement marks", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		r.openBucket()
		// A write between the watch's start and its first mark: the watch, started first, applies
		// it, which the head's expiry it keeps shows.
		between := func() { r.record(betweenPull, watchH1, "acme-unit", 770, "in_progress", "") }
		r.between.Store(&between)
		r.startKeyedIntake()
		r.awaitAttaches(1)
		if _, kept := r.expiresAt(betweenPull); !kept {
			t.Fatal("a write made after the watch started and before its mark was not applied: #77 keeps no expiry")
		}
		// The between write marked ACME-1 through the watch, beside the take-over's and the
		// attach's own marks; its expiry above is what shows the watch applied it.

		r.record(watchedPull, watchH1, "job-b", 902, "in_progress", "")
		r.barrier()
		r.row("job A ended while job B runs", true, func() {
			// r.row cleared B's processed mark before A's completion is written.
			r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
		})
		r.row("job B ended, which makes the record ready", false, func() {
			r.record(watchedPull, watchH1, "job-b", 902, "completed", "success")
		})
		created, err := r.bucket().Get(testnats.Context(t), watchKey(watchedPull, watchH1))
		if err != nil {
			t.Fatalf("read the record of #70: %v", err)
		}
		if got, kept := r.expiresAt(watchedPull); !kept || !got.Equal(created.Created().Add(time.Hour).Truncate(time.Microsecond)) {
			t.Fatalf("#70's ci_record_expires_at is %s (kept %t), want its latest put plus the bucket's hour, %s", got, kept, created.Created().Add(time.Hour))
		}
		var claimed cistore.State
		r.row("the listener's claim of the settlement", false, func() { claimed = r.claim(watchedPull, watchH1) })
		r.row("MarkVerified's write of the claimed record", false, func() {
			js, err := r.conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			logger := logging.New("verify-writer")
			writer, err := cistore.OpenWriter(r.conn, js, logger, cistore.NewVerifyWatch(logger))
			if err != nil {
				t.Fatal(err)
			}
			head := contracts.CIHead{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1}
			if changed, err := writer.MarkVerified(r.ctx, head, 1, info.Created.UnixNano()); err != nil || !changed {
				t.Fatalf("mark the record verified: changed %t, %v", changed, err)
			}
		})
		r.row("the settled record", false, func() { r.settle(watchedPull, watchH1, claimed) })
		r.row("an overflowed write", true, func() { r.overflow(watchedPull, watchH2) })
		r.row("a write of a verification the listener gave up", true, func() {
			r.record(watchedPull, watchH3, "job-a", 931, "completed", "success")
			if attributed, _ := r.holders(); attributed != 0 {
				t.Fatalf("the ready write before the give-up marked ACME-1 %d times, want none", attributed)
			}
			// A consumer-boundary fixture, not a summary-loop run: no public Store/Writer
			// operation writes VerifyStopped. Only stopVerify, after five summary timeouts, does.
			// The API verification-exhaustion test drives that real producer path.
			stopped := r.state(watchedPull, watchH3)
			stopped.VerifyStopped, stopped.VerifyStops = stopped.Hash(), 1
			r.put(watchedPull, watchH3, stopped)
		})
		r.row("a write of a pull request no issue holds", false, func() {
			if err := writeRecord(t, func() error {
				return r.listener.Record(r.ctx, contracts.CIObservation{Owner: "other", Repo: "repo", Number: strconv.Itoa(unheldPull),
					SHA: watchH1, CheckName: "job-a", CheckRunID: 801, Status: "in_progress", ObservedAt: "2026-12-01T09:00:00Z"})
			}); err != nil {
				t.Fatalf("record a run of other/repo#80: %v", err)
			}
		})
		// The listener's own copy of the bucket watches every key; the record watch is the other
		// consumer, on the four-token record keys alone.
		consumers := r.bucketConsumers()
		slices.Sort(consumers)
		if want := []string{"$KV." + bus.CIStateBucket + ".*.*.*.*", "$KV." + bus.CIStateBucket + ".>"}; !slices.Equal(consumers, want) {
			t.Fatalf("the CI bucket's consumers filter %v, want the listener's copy's and the record watch's, %v: the watch's filter takes no read or verify request key", consumers, want)
		}
	})
	t.Run("with the App key and no bucket at the start", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		seedDeliverySettings(t, r.ctx, r.pool)
		clearMarks(t, r.ctx, r.pool)
		client := r.startKeyedIntake()
		awaitBoundDurable(t, client)
		// ACME-1 holds two open heads, #70 and #77, and is marked once all the same.
		if marks := marksByIssue(t, r.ctx, r.pool); len(marks) != 3 || marks[marksIssue] != 1 || marks[marksLinked] != 1 || marks[watchSentinel] != 1 {
			t.Fatalf("the take-over with no watch attached left the marks %v, want one of each issue holding an open head: ACME-1, ACME-2 and %s", marks, watchSentinel)
		}
		publishPullRequestEnvelope(t, client, "acme", "tools", 90, map[string]string{
			"kind": "pr", "action": "opened", "repo": marksRepo, "number": "90", "author": "octocat", "state": "open",
			"head_sha": watchH2, "head_ref": "topic", "base_ref": "main", "title": "ACME-1: a change",
			"url": "https://github.com/acme/tools/pull/90", "updated_at": "2026-12-01T09:00:00Z",
		})
		awaitAcknowledged(t, client)
		var stored int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from pull_request_heads where repo = $1 and number = 90`, marksRepo).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("acme/tools#90 has %d head rows (%v) once its envelope was acknowledged, want 1: the envelope waited for the bucket", stored, err)
		}
		if attached := r.attaches.Load(); attached != 0 {
			t.Fatalf("the watch attached %d times with no CI bucket, want none", attached)
		}
		clearMarks(t, r.ctx, r.pool)
		var atAttach sync.Once
		marksAtAttach := -1
		first := func() { atAttach.Do(func() { marksAtAttach = marksByIssue(t, r.ctx, r.pool)[marksIssue] }) }
		r.between.Store(&first)
		r.openBucket()
		r.record(watchedPull, watchH1, "job-a", 901, "in_progress", "")
		r.awaitAttaches(1)
		if marksAtAttach != 0 {
			t.Fatalf("ACME-1 held %d marks when the watch attached, want none: the watch attaches first and marks second", marksAtAttach)
		}
		if marks := marksByIssue(t, r.ctx, r.pool); marks[marksIssue] == 0 || marks[marksLinked] == 0 {
			t.Fatalf("after the watch attached the marks are %v, want ACME-1 and ACME-2 marked", marks)
		}
	})
	t.Run("with no App key, every write that can change a state marks", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		r.openBucket()
		r.startWatchOnly(r.pool, r.url)
		r.awaitAttaches(1)
		r.row("the write that makes the record ready", true, func() {
			r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
		})
		var claimed cistore.State
		r.row("the claim of the current generation", false, func() { claimed = r.claim(watchedPull, watchH1) })
		r.row("the settled record", false, func() { r.settle(watchedPull, watchH1, claimed) })
		r.row("an overflow after the settlement", true, func() {
			overflowed := r.state(watchedPull, watchH1)
			if !overflowed.SettledEmitted {
				t.Fatalf("the record of #70 is not settled before its overflow: %+v", overflowed)
			}
			writer := r.writer("overflow-writer")
			var runs []contracts.CIObservation
			longName := strings.Repeat("<", 2044)
			for i := range 60 {
				runs = append(runs, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1,
					CheckName: fmt.Sprintf("%s%04d", longName, i), CheckRunID: uint64(1000 + i), Status: "completed", Conclusion: "success"})
			}
			if err := writeRecord(t, func() error { _, err := writer.RecordRuns(r.ctx, runs); return err }); !errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("write an oversized batch: %v, want ErrTooLarge", err)
			}
			if st := r.state(watchedPull, watchH1); !st.Overflowed || !st.SettledEmitted {
				t.Fatalf("the refused batch left %+v, want the settled snapshot kept and marked overflowed", st)
			}
		})
		r.record(watchedPull, watchH4, "job-a", 941, "completed", "success")
		stale := r.claim(watchedPull, watchH4)
		r.row("an in-progress rerun while the claim of an older generation is attached", true, func() {
			r.record(watchedPull, watchH4, "job-a", 942, "in_progress", "")
			if st := r.state(watchedPull, watchH4); st.Claim == nil || st.Claim.Generation != stale.Generation || st.Generation == stale.Generation {
				t.Fatalf("the rerun left the record at generation %d with the claim %+v, want the claim of generation %d attached", st.Generation, st.Claim, stale.Generation)
			}
		})
		r.row("a completed rerun under the claim of an older generation", true, func() {
			r.record(watchedPull, watchH4, "job-a", 942, "completed", "success")
		})
	})
	t.Run("with no App key, a replaced connection attaches the watch again", func(t *testing.T) {
		t.Parallel()
		logs := captureIntakeLogs(t)
		_, uri := testnats.Start(t)
		proxy := testnats.StartProxy(t, uri)
		r := newRecordWatchRig(t, uri)
		r.openBucket()
		client := r.startWatchOnly(r.pool, proxy.URL())
		r.awaitAttaches(1)
		holder := r.watchHolder()
		clearMarks(t, r.ctx, r.pool)

		proxy.Cut()
		client.Connection().Close()
		r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
		proxy.Restore()
		r.awaitAttaches(2)
		if marks := marksByIssue(t, r.ctx, r.pool); marks[marksIssue] == 0 || marks[marksLinked] == 0 {
			t.Fatalf("after the watch attached again the marks are %v, want ACME-1 and ACME-2 marked for the write in the gap", marks)
		}
		if _, kept := r.expiresAt(watchedPull); kept {
			t.Fatal("#70 keeps an expiry: the replacement watch applied the write made in the gap, so the row did not write in a gap")
		}
		if again := r.watchHolder(); again != holder {
			t.Fatalf("the watch's hold is %q after the replaced connection, want %q still: no new take of the hold", again, holder)
		}
		takes := 0
		for _, line := range logs() {
			if line["msg"] == "dispatch delivery: took the CI record watch's hold" {
				takes++
			}
		}
		if takes != 1 {
			t.Fatalf("the watch took its hold %d times, want one across both attaches", takes)
		}
	})
}

// fold writes what a workflow_run delivery of suite 100 says at attempt of acme/tools#70 at watchH1
// as the listener's webhook route does (cistore.Store.RecordSuiteEvent).
func (r *recordWatchRig) fold(attempt int, startedAt string) {
	r.t.Helper()
	if err := r.listener.RecordSuiteEvent(r.ctx, contracts.SuiteEventObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull),
		SHA: watchH1, SuiteID: "100", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "9001",
		Attempt: attempt, RunStartedAt: startedAt}); err != nil {
		r.t.Fatalf("fold attempt %d of suite 100 into acme/tools#%d: %v", attempt, watchedPull, err)
	}
}

// writer is a writer of the rig's CI record, as another process of the listener opens one, logging
// as name.
func (r *recordWatchRig) writer(name string) *cistore.Writer {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatal(err)
	}
	logger := logging.New(name)
	writer, err := cistore.OpenWriter(r.conn, js, logger, cistore.NewVerifyWatch(logger))
	if err != nil {
		r.t.Fatal(err)
	}
	return writer
}

// list writes what the CI reconcile's listing of the workflow runs of acme/tools#70 at watchH1 writes
// of suite where the listing gives no run of it (cistore.Writer.RecordWorkflowRuns): the suite held
// as listed, with no facts and no attempt.
func (r *recordWatchRig) list(suite string) {
	r.t.Helper()
	writer := r.writer("reconcile-writer")
	head := contracts.CIHead{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1}
	if changed, err := writer.RecordWorkflowRuns(r.ctx, head, nil, []string{suite}); err != nil || !changed {
		r.t.Fatalf("list suite %s of acme/tools#%d with no run of it: changed %t, %v", suite, watchedPull, changed, err)
	}
}

// TestTheRecordWatchMarksAWriteThatAddsASuitesFactsOrARun: a workflow_run delivery often lands
// after the check runs of its suite, and a check_run delivery of a run older than the one Checks
// holds after the newer one, each on a record the listener settles as it stands, so the record
// watch marks the issues holding the pull request at a write that adds a suite, also one the CI
// reconcile's listing holds as listed with no facts and no attempt, an attempt or an attempt's
// start to what it saw of the record, or a run to the record's other runs (Runs), and at no other
// write of a settlement-ready record. What it saw it reads again from the bucket at each attach,
// before it marks every open head, so a write after an attach that adds nothing marks nothing.
func TestTheRecordWatchMarksAWriteThatAddsASuitesFactsOrARun(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	r.openBucket()
	client := r.startKeyedIntake()
	r.awaitAttaches(1)
	r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
	r.barrier()
	r.row("a delivery that adds a suite", true, func() { r.fold(1, "2026-12-10T23:00:35Z") })
	var claimed cistore.State
	r.row("the listener's claim, which adds nothing", false, func() { claimed = r.claim(watchedPull, watchH1) })
	r.row("a delivery that adds a second attempt with no start", true, func() { r.fold(2, "") })
	r.row("a delivery that gives the second attempt its start", true, func() { r.fold(2, "2026-12-10T23:21:56Z") })
	r.row("a late run older than the one Checks holds", true, func() { r.record(watchedPull, watchH1, "job-a", 900, "completed", "success") })
	r.row("a listing that adds a suite held as listed, with no facts and no attempt", true, func() { r.list("200") })

	client.Connection().Close()
	r.awaitAttaches(2)
	r.row("the settled record, whose facts the watch read again at its attach", false, func() { r.settle(watchedPull, watchH1, claimed) })
}

// A put the record watch applies at or after the expiry a head's row holds may have made the
// record again after the bucket dropped the one before, so the watch leaves that passed expiry as
// it was, for the CI reconcile to find and read the head whole; a put before the expiry moves it
// later, and a head's first put sets it: #70's row held an expiry a minute past, #77's one half an
// hour on, which the put's expiry, an hour on, replaces, and #79's, the barrier's, none before its
// first put. #70's row then holds -infinity and no stamp, as the CI reconcile leaves a head it
// left unread with its record gone (cireconcile's clearExpiry), and a put of a running job keeps
// both and still marks the issues that hold #70. The controls are a watch that moves the expiry
// at every put, under which #70's moves an hour on, and a guard that takes -infinity as one with
// no expiry, under which the last put moves #70's an hour on.
func TestTheRecordWatchLeavesAnExpiryThatPassedBeforeThePut(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	r.openBucket()
	held := map[int]time.Time{}
	for number, from := range map[int]string{watchedPull: "-1 minute", betweenPull: "30 minutes"} {
		var at time.Time
		if err := r.pool.QueryRow(r.ctx, `update pull_request_heads set ci_record_expires_at = now() + $3::interval where repo = $1 and number = $2 returning ci_record_expires_at`,
			marksRepo, number, from).Scan(&at); err != nil {
			t.Fatalf("set the expiry of acme/tools#%d: %v", number, err)
		}
		held[number] = at
	}
	if at, kept := r.expiresAt(sentinelPull); kept {
		t.Fatalf("#79 keeps the expiry %s before its first put, want none", at)
	}
	r.startKeyedIntake()
	r.awaitAttaches(1)
	r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
	r.record(betweenPull, watchH1, "job-a", 771, "completed", "success")
	r.barrier()
	if at, kept := r.expiresAt(watchedPull); !kept || !at.Equal(held[watchedPull]) {
		t.Errorf("#70's expiry is %s (kept %t), want the passed one it held, %s: a put after it leaves it", at, kept, held[watchedPull])
	}
	for _, number := range []int{betweenPull, sentinelPull} {
		put, err := r.bucket().Get(testnats.Context(t), watchKey(number, watchH1))
		if err != nil {
			t.Fatalf("read the record of acme/tools#%d: %v", number, err)
		}
		want := put.Created().Add(time.Hour).Truncate(time.Microsecond)
		if at, kept := r.expiresAt(number); !kept || !at.Equal(want) {
			t.Errorf("#%d's expiry is %s (kept %t), want its latest put plus the bucket's hour, %s", number, at, kept, want)
		}
	}

	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set ci_record_expires_at = '-infinity', ci_read_sha = null where repo = $1 and number = $2`,
		marksRepo, watchedPull); err != nil {
		t.Fatalf("leave acme/tools#%d unread at -infinity: %v", watchedPull, err)
	}
	r.row("a put of a running job at #70, unread at -infinity", true, func() {
		r.record(watchedPull, watchH1, "job-b", 902, "in_progress", "")
	})
	var passed, unread bool
	if err := r.pool.QueryRow(r.ctx, `select ci_record_expires_at = '-infinity', ci_read_sha is null from pull_request_heads where repo = $1 and number = $2`,
		marksRepo, watchedPull).Scan(&passed, &unread); err != nil {
		t.Fatalf("read the expiry of acme/tools#%d: %v", watchedPull, err)
	}
	if !passed || !unread {
		t.Errorf("#70 after the put holds -infinity %t and no stamp %t, want both: a put leaves the -infinity the CI reconcile left", passed, unread)
	}
}

// The record watch forgets what it saw of a record once the bucket's age limit has expired it, so
// what it keeps follows the bucket, and a record written again after it expired is new to it.
func TestTheRecordWatchForgetsTheFactsOfAnExpiredRecord(t *testing.T) {
	t.Parallel()
	st := cistore.State{
		Checks:     map[string]cistore.Check{"job-a": {Name: "job-a", CheckRunID: 901, Status: "completed", Conclusion: "success"}},
		Runs:       map[string][]cistore.Check{"job-a": {{Name: "job-a", CheckRunID: 900, Status: "completed", Conclusion: "success"}}},
		SuiteFacts: map[string]cistore.SuiteFacts{"100": {Event: "push", Attempts: []cistore.Attempt{{Number: 1}}}},
	}
	put := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	seen := recordFacts{}
	if !seen.see("acme.tools.pr70.h1", st, put) {
		t.Fatal("the first put of a suite's facts adds nothing")
	}
	seen.forget(put.Add(time.Hour-time.Second), time.Hour)
	if seen.see("acme.tools.pr70.h1", st, put) {
		t.Fatal("a put of the facts the watch saw before the record expired adds something")
	}
	seen.forget(put.Add(time.Hour), time.Hour)
	if _, kept := seen["acme.tools.pr70.h1"]; kept {
		t.Fatal("the watch keeps what it saw of a record the bucket's age limit expired")
	}
}

// bucketConsumers is the filter subject of each consumer of the CI bucket's stream, each consumer
// once: bus.ListConsumers lists it so, where nats.go's lister answers a consumer twice when another
// closes while the server reads the page, as a watch's consumer does when a replaced connection
// attaches the watch again.
func (r *recordWatchRig) bucketConsumers() []string {
	r.t.Helper()
	infos, err := bus.ListConsumers(testnats.Context(r.t), r.conn, "KV_"+bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("list the CI bucket's consumers: %v", err)
	}
	var filters []string
	for _, info := range infos {
		filter := info.Config.FilterSubject
		if filter == "" && len(info.Config.FilterSubjects) > 0 {
			filter = strings.Join(info.Config.FilterSubjects, ",")
		}
		filters = append(filters, filter)
	}
	return filters
}

// watchHolder is the holder of the CI record watch's hold, "" while none holds it.
func (r *recordWatchRig) watchHolder() string {
	r.t.Helper()
	var holder string
	err := r.pool.QueryRow(r.ctx, `select holder::text from duty_holds where name = $1 and expires_at > now()`, ciRecordWatchHoldName).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		r.t.Fatalf("read the CI record watch's hold: %v", err)
	}
	return holder
}

// TestAWatchOnlyReplicaDoesNotBlockAKeyedReplicaFromDelivery: a process with no GitHub App key
// runs the CI record watch under a hold of its own (ciRecordWatchHoldName). Started first, it takes
// that hold; a process with the key, started after it on the same database and NATS, still takes
// the delivery durable's hold and delivers a `synchronize` and a `closed` envelope at once. It
// fails where the watch-only process holds the delivery durable's hold.
func TestAWatchOnlyReplicaDoesNotBlockAKeyedReplicaFromDelivery(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	seedDeliverySettings(t, r.ctx, r.pool)
	r.openBucket()
	r.startWatchOnly(r.pool, r.url)
	r.awaitAttaches(1)
	if holder := r.watchHolder(); holder == "" {
		t.Fatal("the watch-only process holds no CI record watch's hold")
	}

	keyed := storetest.SecondProcess(t, &store.Store{Pool: r.pool})
	client := intakeTestClient(t)
	runCtx, cancel := context.WithCancel(r.ctx)
	stop, err := StartIntakes(runCtx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{r.url}, bus.WithName(name))
	}, keyed.Pool, deliveryTestIntakeLeases(t, keyed.Pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil,
		NewAttributor(), nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with the App key: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	waitFor(t, func() bool {
		info, err := client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	}, func() string {
		return "the keyed process never bound the delivery durable beside the watch-only process"
	})

	for _, event := range []map[string]string{
		{"action": "synchronize", "state": "open", "before": watchH1, "head_sha": watchH2, "updated_at": "2026-12-01T09:01:00Z"},
		{"action": "closed", "state": "closed", "merged": "false", "head_sha": watchH2, "updated_at": "2026-12-01T09:02:00Z"},
	} {
		event["kind"], event["repo"], event["number"], event["author"] = "pr", marksRepo, "91", "octocat"
		event["head_ref"], event["base_ref"], event["title"], event["url"] = "topic", "main", "ACME-1: a change", "https://github.com/acme/tools/pull/91"
		publishPullRequestEnvelope(t, client, "acme", "tools", 91, event)
		awaitAcknowledged(t, client)
		var head, state string
		if err := r.pool.QueryRow(r.ctx, `select head_sha, state from pull_request_heads where repo = $1 and number = 91`, marksRepo).Scan(&head, &state); err != nil {
			t.Fatalf("the %s envelope of acme/tools#91 stored no head row: %v", event["action"], err)
		}
		if head != watchH2 || state != event["state"] {
			t.Fatalf("after the %s envelope acme/tools#91 is %s at %.7s, want %s at %.7s", event["action"], state, head, event["state"], watchH2)
		}
	}
}

// A record write whose answer is lost after it landed is written again by writeRecord and adds
// nothing: the write made again reads back the record the first one wrote, which holds the same
// observation, so the record is written once. The rig reaches the server through a hold
// (testnats.ReplyHold) that keeps the answer to the first put on the record's key from the store,
// as a stalled server answers a compare-and-swap that landed past the store's RecordWait (CI's two
// give-ups in #10399's run 50368164618 each name 9 checks, so each had read the record and was at
// its compare-and-swap). The store gives the write up at its own bound and writeRecord writes it
// again. A write made again with a later observation, as record made one when it read the time
// inside the write it retries, replaces the stored one and writes the record a second time.
func TestARecordWriteWhoseAnswerIsLostAfterItLandedIsWrittenOnce(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	r := newRecordWatchRig(t, hold.URL())
	r.openBucket()
	key := watchKey(watchedPull, watchH1)
	ctx := testnats.Context(t)
	watcher, err := r.bucket().Watch(ctx, key, jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch the record's key: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	held := hold.Hold("$KV." + bus.CIStateBucket + "." + key)
	released := make(chan struct{})
	go func() {
		defer close(released)
		select {
		case <-held.Withheld():
			hold.Release()
		case <-ctx.Done():
		}
	}()
	r.record(watchedPull, watchH1, "job-a", 901, "in_progress", "")
	select {
	case <-released:
	default:
		t.Fatal("the hold kept no answer to a put on the record's key: the write was never given up, so nothing was written again")
	}
	final, err := r.bucket().Get(ctx, key)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	writes := 0
	for entry := range watcher.Updates() {
		if entry == nil {
			continue
		}
		writes++
		if entry.Revision() >= final.Revision() {
			break
		}
	}
	if writes != 1 {
		t.Fatalf("the record of acme/tools#%d was written %d times, want once: the write made again after the one whose answer was lost replaced it", watchedPull, writes)
	}
}
