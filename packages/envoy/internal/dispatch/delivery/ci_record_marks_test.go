package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	listener *cirecordtest.Store
	conn     *natsgo.Conn
	attaches atomic.Int64
	between  atomic.Pointer[func()]
	keyed    *Intake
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
		if between := r.between.Swap(nil); between != nil {
			(*between)()
		}
		r.attaches.Add(1)
	}
	setRecordWatchAttached(t, tuningFor(t), &hook)
	return r
}

func (r *recordWatchRig) openBucket(opts ...cirecordtest.Option) {
	r.t.Helper()
	r.conn = testnats.Connect(r.t, r.url)
	r.t.Cleanup(r.conn.Close)
	opts = append([]cirecordtest.Option{cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real()))}, opts...)
	listener, err := cirecordtest.Open(r.ctx, envoybustest.Fixture(r.conn), logging.New("listener"), opts...)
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
	if _, err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number),
		SHA: sha, CheckName: name, CheckRunID: id, URL: fmt.Sprintf("https://github.com/acme/tools/runs/%d", id),
		Status: status, Conclusion: conclusion, ObservedAt: observed}); err != nil {
		r.t.Fatalf("record run %d of acme/tools#%d at %.7s: %v", id, number, sha, err)
	}
}

func (r *recordWatchRig) overflow(number int, sha string) {
	r.t.Helper()
	for i := range 200 {
		_, err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number), SHA: sha,
			CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
			Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
		if errors.Is(err, envoybustest.ErrTooLarge) {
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
	kv, err := js.KeyValue(testnats.Context(r.t), cievidence.BucketName)
	if err != nil {
		r.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func watchKey(number int, sha string) string {
	return cirecord.Key("acme", "tools", strconv.Itoa(number), sha)
}

func (r *recordWatchRig) state(number int, sha string) cirecord.State {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), watchKey(number, sha))
	if err != nil {
		r.t.Fatalf("read the record of acme/tools#%d at %.7s: %v", number, sha, err)
	}
	var st cirecord.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.t.Fatalf("decode the record of acme/tools#%d at %.7s: %v", number, sha, err)
	}
	return st
}

func (r *recordWatchRig) put(number int, sha string, st cirecord.State) {
	r.t.Helper()
	value, err := json.Marshal(st)
	if err != nil {
		r.t.Fatalf("encode the record of acme/tools#%d: %v", number, err)
	}
	if _, err := r.bucket().Put(testnats.Context(r.t), watchKey(number, sha), value); err != nil {
		r.t.Fatalf("put the record of acme/tools#%d: %v", number, err)
	}
}

func (r *recordWatchRig) claim(number int, sha string) cirecord.State {
	r.t.Helper()
	st := r.state(number, sha)
	claimed, ok, err := r.listener.ClaimSettlement(watchKey(number, sha), st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of acme/tools#%d at %.7s = %t, %v; want it claimed", number, sha, ok, err)
	}
	return claimed
}

func (r *recordWatchRig) settle(number int, sha string, claimed cirecord.State) {
	r.t.Helper()
	if marked, err := r.listener.MarkSettled(watchKey(number, sha), claimed); err != nil || !marked {
		r.t.Fatalf("mark the settlement of acme/tools#%d at %.7s = %t, %v; want it marked", number, sha, marked, err)
	}
}

func (r *recordWatchRig) barrier() {
	r.t.Helper()
	before, _ := r.expiresAt(sentinelPull)
	r.put(sentinelPull, watchH1, cirecord.State{Owner: "acme", Repo: "tools", Number: strconv.Itoa(sentinelPull), SHA: watchH1,
		Checks: map[string]cirecord.Check{"sentinel": {Name: "sentinel", CheckRunID: 5000, Status: "in_progress"}}})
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
	if r.keyed != nil {
		r.keyed.openHeads.running.Wait()
	}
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

func (r *recordWatchRig) startKeyedIntake() *envoybustest.Client {
	r.t.Helper()
	client, err := envoybustest.ConnectOwningStream([]string{r.url}, envoybustest.WithName(intakeConnectionName))
	if err != nil {
		r.t.Fatalf("connect the intake: %v", err)
	}
	r.t.Cleanup(client.Close)
	r.keyed = newIntake(tuningFor(r.t), client, r.pool, deliveryTestLeases(r.t, r.pool), newFakeGitHub(r.t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(r.t, r.ctx, r.pool), NewAttributor())
	startIntake(r.t, r.keyed)
	return client
}

func (r *recordWatchRig) startWatchOnly(pool *store.Pool, url string) *envoybustest.Client {
	r.t.Helper()
	var client *envoybustest.Client
	runCtx, cancel := context.WithCancel(r.ctx)
	stop, err := startIntakes(runCtx, tuningFor(r.t), IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			connected, err := envoybustest.Connect([]string{url}, envoybustest.WithName(name))
			if name == ciRecordWatchConnectionName {
				client = connected
			}
			return connected, err
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(r.t, pool),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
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
		wantLatestExpiry := func(after string) {
			t.Helper()
			latest, err := r.bucket().Get(testnats.Context(t), watchKey(watchedPull, watchH1))
			if err != nil {
				t.Fatalf("read the record of #70: %v", err)
			}
			if got, kept := r.expiresAt(watchedPull); !kept || !got.Equal(latest.Created().Add(time.Hour).Truncate(time.Microsecond)) {
				t.Fatalf("after %s #70's ci_record_expires_at is %s (kept %t), want its latest put plus the bucket's hour, %s", after, got, kept, latest.Created().Add(time.Hour))
			}
		}
		wantLatestExpiry("the write that makes the record ready")
		var claimed cirecord.State
		r.row("the listener's claim of the settlement", false, func() { claimed = r.claim(watchedPull, watchH1) })
		r.row("MarkVerified's write of the claimed record", false, func() {
			js, err := r.conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			info, err := js.StreamInfo("KV_" + cievidence.BucketName)
			if err != nil {
				t.Fatal(err)
			}
			logger := logging.New("verify-writer")
			writer, err := cirecord.OpenWriter(r.conn, js, logger, cirecord.NewVerifyWatch(logger), cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
			if err != nil {
				t.Fatal(err)
			}
			head := contracts.CIHead{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1}
			if changed, err := writer.MarkVerified(r.ctx, head, 1, info.Created.UnixNano()); err != nil || !changed {
				t.Fatalf("mark the record verified: changed %t, %v", changed, err)
			}
		})
		r.row("the settled record", false, func() { r.settle(watchedPull, watchH1, claimed) })
		wantLatestExpiry("the settled record's write")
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
		r.row("a write of an event the listener refused", true, func() {
			refused := r.state(watchedPull, watchH3)
			refused.VerifyStopped, refused.VerifyStops, refused.RefusedHash = "", 0, refused.Hash()
			r.put(watchedPull, watchH3, refused)
		})
		r.row("a write of a pull request no issue holds", false, func() {
			if _, err := r.listener.Record(r.ctx, contracts.CIObservation{Owner: "other", Repo: "repo", Number: strconv.Itoa(unheldPull),
				SHA: watchH1, CheckName: "job-a", CheckRunID: 801, Status: "in_progress", ObservedAt: "2026-12-01T09:00:00Z"}); err != nil {
				t.Fatalf("record a run of other/repo#80: %v", err)
			}
		})
		consumers := r.bucketConsumers()
		slices.Sort(consumers)
		if want := []string{"$KV." + cievidence.BucketName + ".*.*.*.*", "$KV." + cievidence.BucketName + ".>"}; !slices.Equal(consumers, want) {
			t.Fatalf("the CI bucket's consumers filter %v, want the listener's copy's and the record watch's, %v: the watch's filter takes no read or verify request key", consumers, want)
		}
	})
	t.Run("with the App key and no bucket at the start", func(t *testing.T) {
		t.Parallel()
		r := newRecordWatchRig(t, testnats.URL(t))
		seedDeliverySettings(t, r.ctx, r.pool)
		clearMarks(t, r.ctx, r.pool)
		logs := captureIntakeLogs(t)
		client := r.startKeyedIntake()
		awaitOpenHeadsMarked(t, logs, deliveryLines, 1)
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
		var claimed cirecord.State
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
			if _, err := writer.RecordRuns(r.ctx, runs); !errors.Is(err, envoybustest.ErrTooLarge) {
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
	if _, err := r.listener.RecordSuiteEvent(r.ctx, contracts.SuiteEventObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull),
		SHA: watchH1, SuiteID: "100", Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "9001",
		Attempt: attempt, RunStartedAt: startedAt, RunEndedAt: "2026-12-10T23:30:00Z"}); err != nil {
		r.t.Fatalf("fold attempt %d of suite 100 into acme/tools#%d: %v", attempt, watchedPull, err)
	}
}

func (r *recordWatchRig) writer(name string) *cirecord.Writer {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatal(err)
	}
	logger := logging.New(name)
	writer, err := cirecord.OpenWriter(r.conn, js, logger, cirecord.NewVerifyWatch(logger), cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real())))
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
	var claimed cirecord.State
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
	st := cirecord.State{
		Checks:     map[string]cirecord.Check{"job-a": {Name: "job-a", CheckRunID: 901, Status: "completed", Conclusion: "success"}},
		Runs:       map[string][]cirecord.Check{"job-a": {{Name: "job-a", CheckRunID: 900, Status: "completed", Conclusion: "success"}}},
		SuiteFacts: map[string]cirecord.SuiteFacts{"100": {Event: "push", Attempts: []cirecord.Attempt{{Number: 1}}}},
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

func TestTheRecordWatchStartsAgainOnceItsReadOfTheRecordsFallsSilent(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	r.openBucket()
	r.record(watchedPull, watchH1, "job-a", 901, "in_progress", "")
	r.record(betweenPull, watchH1, "acme-unit", 770, "in_progress", "")
	creates := testnats.FollowConsumerCreates(t, r.conn, "KV_"+cievidence.BucketName)
	relay := testnats.StartUnansweredRelayOn(t, r.url, "")
	relay.OvercountPending(true)
	logs := captureIntakeLogs(t)
	timers := fakeIntakeClock()
	tuningFor(t).clock = timers
	r.startWatchOnly(r.pool, relay.URL())
	reads := func() (made int) {
		for _, create := range creates.Take(t) {
			if create.DeliverPolicy == "last_per_subject" {
				made++
			}
		}
		return made
	}
	silences := func() (logged int) {
		for _, record := range logs() {
			if strings.Contains(fmt.Sprint(record["error"]), "delivered nothing for "+envoybustest.BackoffScanIdleTimeout.String()) {
				logged++
			}
		}
		return logged
	}
	testwait.Until(t, "the watch to read both records (its limit on silence armed 3 times)", func() (int, bool) {
		arms := timers.Arms()
		return arms, arms >= 3
	})

	for _, entry := range []struct {
		what  string
		write func()
	}{
		{"a deleted record", func() {
			if err := r.bucket().Delete(testnats.Context(t), watchKey(betweenPull, watchH1)); err != nil {
				t.Fatalf("delete the record of acme/tools#%d: %v", betweenPull, err)
			}
		}},
		{"a written record", func() { r.record(watchedPull, watchH1, "job-b", 902, "in_progress", "") }},
	} {
		timers.Advance(envoybustest.BackoffScanIdleTimeout - 3*time.Second)
		entry.write()
		timers.AwaitArmedAt(t, "the limit on the read's silence, begun again at "+entry.what+",", timers.Now().Add(envoybustest.BackoffScanIdleTimeout))
	}
	if made, attached, logged := reads(), r.attaches.Load(), silences(); made != 1 || attached != 0 || logged != 0 {
		t.Fatalf("while entries kept coming the watch read the records %d times, attached %d times and logged %d silences; want one read alone", made, attached, logged)
	}

	relay.OvercountPending(false)
	timers.Advance(envoybustest.BackoffScanIdleTimeout)
	r.awaitAttaches(1)
	if made, logged := reads(), silences(); made != 1 || logged != 1 {
		t.Fatalf("after its silence the watch read the records %d times more and logged %d silences, want one of each", made, logged)
	}
}

func TestTheRecordWatchAttachesBesideADamagedRecord(t *testing.T) {
	t.Parallel()
	for name, newest := range map[string]bool{"the newest record": true, "an older record": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.Start(t)
			r := newRecordWatchRig(t, url)
			r.openBucket()
			recordDamaged := func() { r.record(betweenPull, watchH1, "acme-unit", 770, "in_progress", "") }
			if !newest {
				recordDamaged()
			}
			r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
			r.fold(1, "2026-12-10T23:00:35Z")
			r.settle(watchedPull, watchH1, r.claim(watchedPull, watchH1))
			if newest {
				recordDamaged()
			}
			settled := r.state(watchedPull, watchH1)
			stored, err := r.bucket().Get(testnats.Context(t), watchKey(betweenPull, watchH1))
			if err != nil {
				t.Fatalf("read the record of acme/tools#%d: %v", betweenPull, err)
			}
			server.FlipStored(t, "KV_"+cievidence.BucketName, stored.Value())
			r.conn = testnats.Connect(t, server.URL())

			timers := fakeIntakeClock()
			tuningFor(t).clock = timers
			r.startWatchOnly(r.pool, server.URL())
			testwait.Until(t, "the watch to read the whole record (its limit on silence armed twice)", func() (int, bool) {
				arms := timers.Arms()
				return arms, arms >= 2
			})
			timers.Advance(envoybustest.BackoffScanIdleTimeout)
			r.awaitAttaches(1)

			r.row("a write that adds nothing to the record that the watch read at its attach", false, func() { r.put(watchedPull, watchH1, settled) })
			r.row("a write that starts a run", true, func() {
				settled.Checks = map[string]cirecord.Check{"job-b": {Name: "job-b", CheckRunID: 902, Status: "in_progress"}}
				r.put(watchedPull, watchH1, settled)
			})
		})
	}
}

func TestTheRecordWatchWarnsOnceOfARecordThatItCannotRead(t *testing.T) {
	t.Parallel()
	value := func(number int) string {
		encoded, err := json.Marshal(cirecord.State{Owner: "acme", Repo: "tools", Number: strconv.Itoa(number), SHA: watchH1,
			Runs: map[string][]cirecord.Check{"job-a": {{Name: "job-a", CheckRunID: 901, Status: "completed", Conclusion: "success"}}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	first, damaged, last := watchKey(watchedPull, watchH1), watchKey(betweenPull, watchH1), watchKey(sentinelPull, watchH1)
	server, _ := testnats.Start(t)
	open := func() bus.KeyValue {
		t.Helper()
		conn := testnats.Connect(t, server.URL())
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage}); err != nil {
			t.Fatal(err)
		}
		kv, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.CIStateBucket)
		if err != nil {
			t.Fatal(err)
		}
		return kv
	}
	kv := open()
	for _, number := range []int{watchedPull, betweenPull, sentinelPull} {
		if _, err := kv.Put(watchKey(number, watchH1), []byte(value(number))); err != nil {
			t.Fatal(err)
		}
	}
	changeDamage := func() {
		t.Helper()
		server.FlipStored(t, "KV_"+bus.CIStateBucket, []byte(value(betweenPull)))
		kv = open()
	}
	changeDamage()
	logs, watch, unread := captureIntakeLogs(t), &recordWatch{tuning: tuningFor(t)}, map[string]bool{}
	read := func(silent bool, want ...string) {
		t.Helper()
		timers, done := fakeIntakeClock(), make(chan error, 1)
		watch.tuning.clock = timers
		var facts recordFacts
		go func() {
			var err error
			facts, err = watch.refillRecordFacts(testwait.Context(t), kv, unread)
			done <- err
		}()
		if silent {
			testwait.Until(t, "the read to take each whole record", func() (int, bool) {
				arms := timers.Arms()
				return arms, arms > len(want)
			})
			timers.Advance(envoybustest.BackoffScanIdleTimeout)
		}
		if err := testwait.Receive(t, "the read of the CI records to end", done); err != nil {
			t.Fatalf("read the CI records: %v", err)
		}
		if got := slices.Sorted(maps.Keys(facts)); !slices.Equal(got, want) {
			t.Errorf("the read holds the facts of %v, want %v", got, want)
		}
		warned := slices.DeleteFunc(logs(), func(line map[string]any) bool { return line["level"] != "WARN" })
		if len(warned) != 1 || warned[0]["bucket"] != bus.CIStateBucket || warned[0]["key"] != damaged {
			t.Errorf("the reads so far warned %v, want one line that names %s and %s", warned, bus.CIStateBucket, damaged)
		}
	}
	read(true, first, last)
	read(true, first, last)
	changeDamage()
	read(false, first, damaged, last)
	if len(unread) != 0 {
		t.Errorf("the watch counts %v as unread once the bucket holds them whole, want none", unread)
	}
}

func (r *recordWatchRig) bucketConsumers() []string {
	r.t.Helper()
	infos, err := envoybustest.ListConsumers(testnats.Context(r.t), r.conn, "KV_"+cievidence.BucketName)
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
	stop, err := StartIntakes(runCtx, IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
		},
		Pool:       keyed.Pool,
		Leases:     deliveryTestIntakeLeases(t, keyed.Pool),
		GitHub:     newFakeGitHub(t).newTestClient(),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with the App key: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	waitFor(t, func() bool {
		info, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
	if d == cirecord.RecordWait && c.armed.CompareAndSwap(false, true) {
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
	r.openBucket(cirecordtest.WithClock(&recordWaitOn{Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()), waits: waits}))
	key := watchKey(watchedPull, watchH1)
	ctx := testnats.Context(t)
	watcher, err := r.bucket().Watch(ctx, key, jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch the record's key: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	held := hold.Hold("$KV." + cievidence.BucketName + "." + key)
	run := contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1, CheckName: "job-a",
		CheckRunID: 901, URL: "https://github.com/acme/tools/runs/901", Status: "in_progress", ObservedAt: start.UTC().Format(time.RFC3339)}
	lost := make(chan error, 1)
	go func() {
		_, err := r.listener.Record(ctx, run)
		lost <- err
	}()
	select {
	case <-held.Withheld():
	case err := <-lost:
		t.Fatalf("the write ended (%v) before the hold kept an answer to a put on the record's key, so nothing was given up and written again", err)
	case <-ctx.Done():
		t.Fatalf("the hold kept no answer to a put on the record's key before the test gave up: %v", ctx.Err())
	}
	hold.Release()
	waits.AwaitArmedAt(t, "the record wait of the write whose answer is withheld", start.Add(cirecord.RecordWait))
	waits.Advance(cirecord.RecordWait)
	if err := testwait.Receive(t, "the write whose answer is withheld to give up at its record wait", lost); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the write whose answer is withheld ended with %v, want it given up at the record wait", err)
	}
	if _, err := r.listener.Record(ctx, run); err != nil {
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

func TestTheRecordWatchMarksAJobsEndThatBringsNoSettlement(t *testing.T) {
	t.Parallel()
	const suite, elsewhere = "300", "57789"
	hidden := func(r *recordWatchRig) {
		r.job(elsewhere, "", "scan", 301, "in_progress", "", "2026-12-01T09:00:01Z")
		r.job("271000", "", "scan", 302, "completed", "success", "2026-12-01T09:00:02Z")
	}
	jobless := func(r *recordWatchRig) { r.started("400") }
	for _, row := range []struct {
		name, conclusion string
		counted          int
		beside           func(*recordWatchRig)
		marked           bool
	}{
		{"a failure beside another App's older run that goes on", "failure", 1, hidden, true},
		{"a pass beside another App's older run that goes on", "success", 1, hidden, true},
		{"a pass beside a workflow that has started and has no job", "success", 1, jobless, true},
		{"a pass in a suite whose run count GitHub did not give", "success", 0, func(*recordWatchRig) {}, true},
		{"a pass that settles", "success", 1, func(*recordWatchRig) {}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRecordWatchRig(t, testnats.URL(t))
			r.openBucket()
			r.startKeyedIntake()
			r.awaitAttaches(1)
			row.beside(r)
			r.started(suite)
			r.job(contracts.GithubActionsAppID, suite, "build", 300, "in_progress", "", "2026-12-01T09:00:03Z")
			if _, err := r.listener.RecordSuite(r.ctx, contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1,
				SuiteID: suite, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: row.conclusion, ObservedAt: "2026-12-01T09:00:09Z", SuiteLatestRuns: row.counted}); err != nil {
				t.Fatal(err)
			}
			r.barrier()
			r.row("the end of the last job", row.marked, func() {
				r.job(contracts.GithubActionsAppID, suite, "build", 300, "completed", row.conclusion, "2026-12-01T09:00:08Z")
			})
			st := r.state(watchedPull, watchH1)
			_, settles, err := r.listener.ClaimSettlement(watchKey(watchedPull, watchH1), st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
			if err != nil || settles == row.marked {
				t.Fatalf("the listener settles the head: %t (%v), and the watch marked its issues: %t; want one of the two", settles, err, row.marked)
			}
		})
	}
}

func (r *recordWatchRig) started(suite string) {
	r.t.Helper()
	if _, err := r.listener.RecordSuiteEvent(r.ctx, contracts.SuiteEventObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1,
		SuiteID: suite, Event: "pull_request", Path: ".github/workflows/" + suite + ".yaml", RunID: "9" + suite, Attempt: 1, RunStartedAt: "2026-12-01T09:00:00Z"}); err != nil {
		r.t.Fatalf("record the start of the workflow of suite %s: %v", suite, err)
	}
}

func (r *recordWatchRig) job(app, suite, name string, id uint64, status, conclusion, at string) {
	r.t.Helper()
	run := contracts.CIObservation{Owner: "acme", Repo: "tools", Number: strconv.Itoa(watchedPull), SHA: watchH1, CheckName: name, CheckRunID: id,
		AppID: app, SuiteID: suite, URL: fmt.Sprintf("https://github.com/acme/tools/actions/runs/9001/job/%d", id),
		Status: status, Conclusion: conclusion, StartedAt: "2026-12-01T09:00:01Z", ObservedAt: at}
	if status == "completed" {
		run.CompletedAt = at
	}
	if _, err := r.listener.Record(r.ctx, run); err != nil {
		r.t.Fatalf("record run %d of acme/tools#%d: %v", id, watchedPull, err)
	}
}
