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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile/checkstore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	watchH1 = sha("1")
	watchH2 = sha("2")
	watchH3 = sha("3")
	watchH4 = sha("4")
)

const (
	watchedPull   = 70
	betweenPull   = 77
	sentinelPull  = 79
	unheldPull    = 80
	watchSentinel = "WATCH-SENTINEL"
)

type recordWatchRig struct {
	t        *testing.T
	ctx      context.Context
	pool     *store.Pool
	url      string
	listener *cistore.Store
	conn     *natsgo.Conn
	attaches atomic.Int64
	barriers atomic.Uint64
	between  atomic.Pointer[func()]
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

func (r *recordWatchRig) openBucket(opts ...cistore.Option) {
	r.t.Helper()
	r.conn = testnats.Connect(r.t, r.url)
	r.t.Cleanup(r.conn.Close)
	opts = append([]cistore.Option{cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real()))}, opts...)
	listener, err := cistore.Open(r.ctx, bustest.Fixture(r.conn), logging.New("listener"), opts...)
	if err != nil {
		r.t.Fatalf("open the listener's CI store: %v", err)
	}
	r.t.Cleanup(listener.StopWatch)
	if err := listener.WaitForCacheReady(testnats.Context(r.t)); err != nil {
		r.t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	r.listener = listener
}

func (r *recordWatchRig) record(number int, sha, name string, id uint64, status, conclusion string) {
	r.t.Helper()
	observed := time.Now().UTC().Format(time.RFC3339)
	if err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number),
		SHA: sha, CheckName: name, CheckRunID: id, URL: fmt.Sprintf("https://github.com/acme/tools/runs/%d", id),
		Status: status, Conclusion: conclusion, ObservedAt: observed}); err != nil {
		r.t.Fatalf("record run %d of acme/tools#%d at %.7s: %v", id, number, sha, err)
	}
}

func (r *recordWatchRig) overflow(number int, sha string) {
	r.t.Helper()
	for i := range 200 {
		err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number), SHA: sha,
			CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
			Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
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

func (r *recordWatchRig) claim(number int, sha string) cistore.State {
	r.t.Helper()
	st := r.state(number, sha)
	claimed, ok, err := r.listener.ClaimSettlement(watchKey(number, sha), st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of acme/tools#%d at %.7s = %t, %v; want it claimed", number, sha, ok, err)
	}
	return claimed
}

func (r *recordWatchRig) settle(number int, sha string, claimed cistore.State) {
	r.t.Helper()
	if marked, err := r.listener.MarkSettled(watchKey(number, sha), claimed); err != nil || !marked {
		r.t.Fatalf("mark the settlement of acme/tools#%d at %.7s = %t, %v; want it marked", number, sha, marked, err)
	}
}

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

func (r *recordWatchRig) holders() (attributed, linked int) {
	r.t.Helper()
	r.barrier()
	marks := marksByIssue(r.t, r.ctx, r.pool)
	return marks[marksIssue], marks[marksLinked]
}

func (r *recordWatchRig) awaitAttaches(n int64) {
	r.t.Helper()
	waitFor(r.t, func() bool { return r.attaches.Load() >= n }, func() string {
		return fmt.Sprintf("the record watch attached %d times, want %d", r.attaches.Load(), n)
	})
	r.barrier()
}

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

func TestTheRecordWatchMarksAWriteThatBringsNoSettlement(t *testing.T) {
	t.Parallel()
	t.Run("with the App key, a write that brings no settlement marks", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		r.openBucket()
		between := func() { r.record(betweenPull, watchH1, "acme-unit", 770, "in_progress", "") }
		r.between.Store(&between)
		r.startKeyedIntake()
		r.awaitAttaches(1)
		if _, kept := r.expiresAt(betweenPull); !kept {
			t.Fatal("a write made after the watch started and before its mark was not applied: #77 keeps no expiry")
		}

		r.record(watchedPull, watchH1, "job-b", 902, "in_progress", "")
		r.barrier()
		r.row("job A ended while job B runs", true, func() {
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
			writer, err := cistore.OpenWriter(r.conn, js, logger, cistore.NewVerifyWatch(logger), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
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
			stopped := r.state(watchedPull, watchH3)
			stopped.VerifyStopped, stopped.VerifyStops = stopped.Hash(), 1
			r.put(watchedPull, watchH3, stopped)
		})
		r.row("a write of a pull request no issue holds", false, func() {
			if err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "other", Repo: "repo", Number: strconv.Itoa(unheldPull),
				SHA: watchH1, CheckName: "job-a", CheckRunID: 801, Status: "in_progress", ObservedAt: "2026-12-01T09:00:00Z"}); err != nil {
				t.Fatalf("record a run of other/repo#80: %v", err)
			}
		})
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
			if _, err := writer.RecordRuns(r.ctx, runs); !errors.Is(err, bus.ErrTooLarge) {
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

func (r *recordWatchRig) fold(attempt int, startedAt string) {
	r.t.Helper()
	if err := r.listener.RecordSuiteEvent(r.ctx, contracts.SuiteEventObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull),
		SHA: watchH1, SuiteID: "100", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "9001",
		Attempt: attempt, RunStartedAt: startedAt}); err != nil {
		r.t.Fatalf("fold attempt %d of suite 100 into acme/tools#%d: %v", attempt, watchedPull, err)
	}
}

func (r *recordWatchRig) writer(name string) *cistore.Writer {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatal(err)
	}
	logger := logging.New(name)
	writer, err := cistore.OpenWriter(r.conn, js, logger, cistore.NewVerifyWatch(logger), cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real())))
	if err != nil {
		r.t.Fatal(err)
	}
	return writer
}

func (r *recordWatchRig) list(suite string) {
	r.t.Helper()
	writer := r.writer("reconcile-writer")
	head := contracts.CIHead{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1}
	if changed, err := writer.RecordWorkflowRuns(r.ctx, head, nil, []string{suite}); err != nil || !changed {
		r.t.Fatalf("list suite %s of acme/tools#%d with no run of it: changed %t, %v", suite, watchedPull, changed, err)
	}
}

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
		NewAttributor(), nil, nil, nil, WithCheckDebt(checkstore.Debt{}))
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

type recordWaitOn struct {
	clock.Clock
	waits *clocktest.Fake
	armed atomic.Bool
}

func (c *recordWaitOn) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == cistore.RecordWait && c.armed.CompareAndSwap(false, true) {
		return c.waits.WithTimeout(ctx, d)
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestARecordWriteWhoseAnswerIsLostAfterItLandedIsWrittenOnce(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	r := newRecordWatchRig(t, hold.URL())
	start := time.Now()
	waits := clocktest.New(start)
	r.openBucket(cistore.WithClock(&recordWaitOn{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), waits: waits}))
	key := watchKey(watchedPull, watchH1)
	ctx := testnats.Context(t)
	watcher, err := r.bucket().Watch(ctx, key, jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch the record's key: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	held := hold.Hold("$KV." + bus.CIStateBucket + "." + key)
	run := contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1, CheckName: "job-a",
		CheckRunID: 901, URL: "https://github.com/acme/tools/runs/901", Status: "in_progress", ObservedAt: start.UTC().Format(time.RFC3339)}
	lost := make(chan error, 1)
	go func() { lost <- r.listener.Record(ctx, run) }()
	select {
	case <-held.Withheld():
	case err := <-lost:
		t.Fatalf("the write ended (%v) before the hold kept an answer to a put on the record's key, so nothing was given up and written again", err)
	case <-ctx.Done():
		t.Fatalf("the hold kept no answer to a put on the record's key before the test gave up: %v", ctx.Err())
	}
	hold.Release()
	waits.AwaitArmedAt(t, "the record wait of the write whose answer is withheld", start.Add(cistore.RecordWait))
	waits.Advance(cistore.RecordWait)
	if err := testwait.Receive(t, "the write whose answer is withheld to give up at its record wait", lost); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the write whose answer is withheld ended with %v, want it given up at the record wait", err)
	}
	if err := r.listener.Record(ctx, run); err != nil {
		t.Fatalf("write run 901 of acme/tools#%d again: %v", watchedPull, err)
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

func TestTheRecordWatchWriteRollsBackExpiryAndDebtTogether(t *testing.T) {
	t.Parallel()
	for _, failure := range []struct {
		name, constraint, wantError string
	}{
		{"debt", `
			create function reject_watch_debt_after_expiry() returns trigger language plpgsql as $$
			begin
				if not exists (select from pull_request_heads
					where repo = 'acme/tools' and number = 70 and ci_record_expires_at is not null) then
					raise exception 'debt preceded expiry';
				end if;
				raise exception 'debt refused after expiry';
			end $$;
			create trigger reject_watch_debt before insert on check_states_owed
				for each row execute function reject_watch_debt_after_expiry()`, "debt refused after expiry"},
		{"expiry", `alter table pull_request_heads add constraint reject_watch_expiry check (ci_record_expires_at is null) not valid`, "reject_watch_expiry"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedMarksIssues(t, ctx, pool)
			storeMarksHead(t, ctx, pool, marksRepo, watchedPull, watchH1, "open", marksIssue)
			linkPullRequest(t, ctx, pool, marksLinked, marksRepo, watchedPull)
			clearMarks(t, ctx, pool)
			if _, err := pool.Exec(ctx, failure.constraint); err != nil {
				t.Fatal(err)
			}
			if err := deliverystore.RecordCIRecordWrite(ctx, pool, checkstore.Debt{}, marksRepo, watchedPull, watchH1, time.Now(), time.Hour, true); err == nil || !strings.Contains(err.Error(), failure.wantError) {
				t.Fatalf("the refused %s write = %v, want %q", failure.name, err, failure.wantError)
			}
			requireWatchWriteRolledBack(t, ctx, pool)
		})
	}
}

func requireWatchWriteRolledBack(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var expires *time.Time
	if err := pool.QueryRow(ctx, `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`, marksRepo, watchedPull).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if expires != nil {
		t.Errorf("the failed write kept expiry %s", expires)
	}
	if marks := marksByIssue(t, ctx, pool); len(marks) != 0 {
		t.Errorf("the failed write kept debt %v", marks)
	}
}

func TestTheRecordWatchWriteCancellationRollsBackExpiryAndDebt(t *testing.T) {
	t.Parallel()
	for _, blocked := range []struct {
		name, lock string
	}{
		{"expiry", `select 1 from pull_request_heads where repo = 'acme/tools' and number = 70 for update`},
		{"debt", `lock table check_states_owed in share mode`},
	} {
		t.Run(blocked.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedMarksIssues(t, ctx, pool)
			storeMarksHead(t, ctx, pool, marksRepo, watchedPull, watchH1, "open", marksIssue)
			clearMarks(t, ctx, pool)
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, blocked.lock); err != nil {
				t.Fatal(err)
			}
			writing, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- deliverystore.RecordCIRecordWrite(writing, pool, checkstore.Debt{}, marksRepo, watchedPull, watchH1, time.Now(), time.Hour, true)
			}()
			storetest.WaitForLockWaiters(t, holder, 1)
			cancel()
			if err := testwait.Receive(t, "the cancelled record write", done); err == nil {
				t.Fatal("the cancelled record write succeeded")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			requireWatchWriteRolledBack(t, ctx, pool)
		})
	}
}

func TestTheRecordWatchWriteKeepsDebtAcrossConcurrentHeadChanges(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name, repo, state, head, nextRepo, nextState, nextHead string
		unchangedExpiry, locksExpiry                           bool
		headFirstMarks, expiryFirstMarks                       [3]int
	}{
		{"head", marksRepo, "open", watchH1, marksRepo, "open", watchH2, false, true, [3]int{1, 2, 2}, [3]int{2, 1, 2}},
		{"repository", marksRepo, "open", watchH1, "acme/moved", "open", watchH2, false, true, [3]int{1, 1, 1}, [3]int{2, 1, 2}},
		{"stale record", marksRepo, "open", watchH2, marksRepo, "open", watchH3, false, false, [3]int{1, 2, 2}, [3]int{1, 2, 2}},
		{"unchanged expiry", marksRepo, "open", watchH1, marksRepo, "open", watchH1, true, false, [3]int{1, 2, 2}, [3]int{1, 2, 2}},
		{"parent", parentRepo, "open", watchH1, parentRepo, "open", watchH2, false, false, [3]int{1, 2, 2}, [3]int{1, 2, 2}},
		{"reopened", marksRepo, "closed", watchH1, marksRepo, "open", watchH1, false, false, [3]int{1, 2, 2}, [3]int{1, 2, 2}},
	} {
		for _, headFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/head_first=%t", change.name, headFirst), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedMarksIssues(t, ctx, pool)
				storeMarksHead(t, ctx, pool, change.repo, watchedPull, change.head, change.state, marksIssue)
				if change.repo == parentRepo {
					if _, err := pool.Exec(ctx, `update pull_request_heads set read_via = $1 where repo = $2 and number = $3`, marksRepo, parentRepo, watchedPull); err != nil {
						t.Fatal(err)
					}
				}
				linkPullRequest(t, ctx, pool, marksLinked, change.repo, watchedPull)
				created := time.Now().UTC().Truncate(time.Microsecond)
				priorExpiry := created.Add(2 * time.Hour)
				if change.unchangedExpiry {
					if _, err := pool.Exec(ctx, `update pull_request_heads set ci_record_expires_at = $1 where repo = $2 and number = $3`, priorExpiry, change.repo, watchedPull); err != nil {
						t.Fatal(err)
					}
				}
				clearMarks(t, ctx, pool)
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				var running sync.WaitGroup
				gate, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = gate.Rollback(context.WithoutCancel(ctx)) }()
				if _, err := gate.Exec(ctx, `lock table check_states_owed in share mode`); err != nil {
					t.Fatal(err)
				}
				headPool, headPID := oneConnectionPool(t, pool)
				headTx, err := headPool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = headTx.Rollback(context.WithoutCancel(ctx)) }()
				headDone := make(chan error, 1)
				startHead := func() {
					running.Go(func() {
						if _, err := headTx.Exec(ctx, `update pull_request_heads
							set repo = $3, head_sha = $4, state = $5, issue_key = $6
							where repo = $1 and number = $2`,
							change.repo, watchedPull, change.nextRepo, change.nextHead, change.nextState, marksOther); err != nil {
							headDone <- err
							return
						}
						headDone <- headTx.Commit(ctx)
					})
				}
				beforeDebt, allowDebt := make(chan struct{}), make(chan struct{})
				releaseDebt := sync.OnceFunc(func() { close(allowDebt) })
				defer releaseDebt()
				watching := store.ObserveStatements(ctx, func(statement store.RanStatement) {
					if statement.Name == "checks.oweRecordedPullRequest" {
						close(beforeDebt)
						<-allowDebt
					}
				})
				watchPool, watchPID := oneConnectionPool(t, pool)
				watchTx, err := watchPool.Begin(watching)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = watchTx.Rollback(context.WithoutCancel(ctx)) }()
				watchDone := make(chan error, 1)
				startWatch := func() {
					running.Go(func() {
						if err := deliverystore.RecordCIRecordWrite(watching, watchTx, checkstore.Debt{}, marksRepo, watchedPull, watchH1, created, time.Hour, true); err != nil {
							watchDone <- err
							return
						}
						watchDone <- watchTx.Commit(watching)
					})
				}
				debtBoundary := func() {
					t.Helper()
					testwait.UntilBeforeAnswer(t, "the record write to reach debt marking", "the record write", watchDone, func() (bool, bool) {
						select {
						case <-beforeDebt:
							return true, true
						default:
							return false, false
						}
					})
				}
				defer func() {
					cancel()
					releaseDebt()
					_ = gate.Rollback(context.WithoutCancel(ctx))
					testwait.Returns(t, "the concurrent head and record writes to stop", running.Wait)
				}()
				database := &store.Store{Pool: pool}
				if headFirst {
					startHead()
					if err, early := storetest.WaitForQueuedBehind(t, gate, headPID, headDone); early {
						t.Fatalf("the head update answered before its trigger waited for the debt gate: %v", err)
					}
					startWatch()
					if change.locksExpiry {
						testwait.Until(t, "expiry to wait for the concurrent head update", func() (bool, bool) {
							select {
							case <-beforeDebt:
								t.Fatal("the record write reached debt before waiting for the head update")
							case err := <-watchDone:
								t.Fatalf("the record write answered before waiting for the head update: %v", err)
							default:
							}
							queued, err := storetest.QueuedBehindBackend(ctx, database, headPID, watchPID)
							if err != nil {
								t.Fatal(err)
							}
							return queued, queued
						})
					} else {
						debtBoundary()
					}
					if err := gate.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the concurrent head update", headDone); err != nil {
						t.Fatal(err)
					}
					debtBoundary()
					releaseDebt()
				} else {
					startWatch()
					debtBoundary()
					startHead()
					blocker := testwait.Until(t, "the concurrent head update to wait on expiry or its debt trigger", func() (string, bool) {
						select {
						case err := <-headDone:
							t.Fatalf("the head update answered before taking its expected lock: %v", err)
						default:
						}
						if queued, err := storetest.QueuedBehindBackend(ctx, database, watchPID, headPID); err != nil {
							t.Fatal(err)
						} else if queued {
							return "expiry", true
						}
						if queued, err := storetest.QueuedBehind(ctx, gate, headPID); err != nil {
							t.Fatal(err)
						} else if queued {
							return "debt trigger", true
						}
						return "", false
					})
					if change.locksExpiry {
						if blocker != "expiry" {
							t.Fatalf("the head update waits on %s, want the expiry's head-row lock", blocker)
						}
						releaseDebt()
						if _, early := storetest.WaitForQueuedBehind(t, gate, watchPID, watchDone); early {
							t.Fatal("the record write answered before debt waited on the gate")
						}
						if err := gate.Commit(ctx); err != nil {
							t.Fatal(err)
						}
					} else {
						if blocker != "debt trigger" {
							t.Fatalf("an unchanged or nonmatching expiry held the head row: %s", blocker)
						}
						if err := gate.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						if err := testwait.Receive(t, "the head update between expiry and debt", headDone); err != nil {
							t.Fatal(err)
						}
						releaseDebt()
					}
				}
				if err := testwait.Receive(t, "the record write and its commit", watchDone); err != nil {
					t.Fatal(err)
				}
				if !headFirst && change.locksExpiry {
					if err := testwait.Receive(t, "the head update after the expiry transaction committed", headDone); err != nil {
						t.Fatal(err)
					}
				}
				var expires *time.Time
				if err := pool.QueryRow(ctx, `select ci_record_expires_at from pull_request_heads where number = $1`, watchedPull).Scan(&expires); err != nil {
					t.Fatal(err)
				}
				if change.unchangedExpiry {
					if expires == nil || !expires.Equal(priorExpiry) {
						t.Errorf("the unchanged expiry = %v, want %s", expires, priorExpiry)
					}
				} else if expires != nil {
					t.Errorf("the moved, stale, parent or reopened head kept expiry %s", expires)
				}
				marks := marksByIssue(t, ctx, pool)
				want := change.expiryFirstMarks
				if headFirst {
					want = change.headFirstMarks
				}
				if got := [3]int{marks[marksIssue], marks[marksOther], marks[marksLinked]}; got != want {
					t.Fatalf("former, new and linked holder debt = %v, want %v (all marks %v)", got, want, marks)
				}
			})
		}
	}
}

func TestTheRecordWatchWriteRequiresChecksDebt(t *testing.T) {
	t.Parallel()
	for _, owe := range []bool{true, false} {
		t.Run(fmt.Sprintf("owe=%t", owe), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedMarksIssues(t, ctx, pool)
			storeMarksHead(t, ctx, pool, marksRepo, watchedPull, watchH1, "open", marksIssue)
			clearMarks(t, ctx, pool)
			if err := deliverystore.RecordCIRecordWrite(ctx, pool, nil, marksRepo, watchedPull, watchH1, time.Now(), time.Hour, owe); !errors.Is(err, deliverystore.ErrCheckDebtNotConfigured) {
				t.Fatalf("record write with no checks capability (owe=%t) = %v", owe, err)
			}
			requireWatchWriteRolledBack(t, ctx, pool)
		})
	}
}

func TestStartIntakesRequiresChecksDebt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	connect := func(string) (*bus.Client, error) {
		t.Fatal("connect ran without checks debt capability")
		return nil, nil
	}
	if _, err := StartIntakes(ctx, connect, pool, IntakeLeases{}, nil, nil, nil, nil, NewAttributor(), nil, nil, nil); !errors.Is(err, deliverystore.ErrCheckDebtNotConfigured) {
		t.Fatalf("watch-only StartIntakes with no checks capability = %v", err)
	}
	if _, err := StartIntakes(ctx, connect, pool, IntakeLeases{}, newFakeGitHub(t).newTestClient(), nil, nil, nil, NewAttributor(), nil, nil, nil); !errors.Is(err, deliverystore.ErrCheckDebtNotConfigured) {
		t.Fatalf("keyed StartIntakes with no checks capability = %v", err)
	}
}
