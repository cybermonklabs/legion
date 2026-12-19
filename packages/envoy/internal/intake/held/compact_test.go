package held_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const comparisonBytesPerRecord = 32

// Every count/shape uses a fresh component process. The identical-population
// baseline has warmed leader/client state but no held store, index or timer.
// Servers, stored bodies and dataset generation all live outside that process.
func TestTheCompactHeldIndexPreservesSchedulingAndFences(t *testing.T) {
	server := startHeldServer(t)
	var minimal [2]calibrationRead
	for _, shape := range []string{"minimal", "inline", "object", "long-sender"} {
		var reads [2]calibrationRead
		for i, count := range []int{1024, 2048} {
			fill := server.control(t, proofCommand{Operation: "fill", Shape: shape, Count: count})
			if fill.Count != count {
				t.Fatalf("external fill: %d records, want %d", fill.Count, count)
			}
			reads[i] = runCalibration(t, server.URL, shape, count, "measure")
			r := reads[i]
			if r.Count != count || r.ServerPID != server.PID || r.PID == server.PID {
				t.Fatalf("not an isolated measurement of the actual population: %+v", r)
			}
			assertRetainedCalibration(t, r)
			if len(r.Stages) != 3 {
				t.Errorf("%s at %d: measured %d refresh stages, want all three", shape, count, len(r.Stages))
			}
			for _, row := range r.Stages {
				for lane, route := range delivery.Routes() {
					if row.Peak[lane] > held.RefreshReadsPerRoute {
						t.Errorf("%s %s route=%s refresh occupancy-never-exceeds-limit: peak=%d limit=%d", shape, row.Stage, route, row.Peak[lane], held.RefreshReadsPerRoute)
					}
					if row.Peak[lane] != held.RefreshReadsPerRoute {
						t.Errorf("%s %s route=%s refresh occupancy-equals-limit: peak=%d limit=%d", shape, row.Stage, route, row.Peak[lane], held.RefreshReadsPerRoute)
					}
				}
				if row.ExecutorGoroutines > 2*(held.RefreshReadsPerRoute+1)+4 {
					t.Errorf("%s %s bounded-worker assertion: refresh executors=%d bound=%d", shape, row.Stage, row.ExecutorGoroutines, 2*(held.RefreshReadsPerRoute+1)+4)
				}
				if row.RequestGoroutines > 2*held.RefreshReadsPerRoute+4 || row.AddedGoroutines > 4*held.RefreshReadsPerRoute+12 {
					t.Errorf("%s %s bounded client-request/total goroutines: %+v", shape, row.Stage, row)
				}
				t.Logf("%s at %d refresh stage: %+v", shape, count, row)
			}
			// Check each decode's corresponding bound, not only a largest
			// measurement against a possibly different sample's largest bound.
			if r.RefreshExcess > 0 || r.Peak > r.RefreshBound {
				t.Errorf("%s at %d: paused refresh peak %d B, maximum derived %d B, worst corresponding-bound excess %d B", shape, count, r.Peak, r.RefreshBound, r.RefreshExcess)
			}
			if r.TransientExcess > 0 || r.TransientBaseline > r.TransientBound {
				t.Errorf("%s at %d: no-held page/decode peak %d B, maximum derived %d B, worst corresponding-bound excess %d B", shape, count, r.TransientBaseline, r.TransientBound, r.TransientExcess)
			}
			if r.IndexExcess > 0 || r.IndexPeak > r.IndexPeakBound {
				t.Errorf("%s at %d: paused refresh less same-population no-held decode peak retains %d B, single-index/growth bound %d B, worst corresponding-bound excess %d B", shape, count, r.IndexPeak, r.IndexPeakBound, r.IndexExcess)
			}
			if r.Decodes != count {
				t.Errorf("%s at %d: paused after %d decodes, want every one of %d", shape, count, r.Decodes, count)
			}
			t.Logf("%s: %+v", shape, r)
		}
		delta := (reads[1].Derived - reads[0].Derived) - (reads[1].Retained - reads[0].Retained)
		if abs64(delta) > comparisonBytesPerRecord*int64(reads[1].Count-reads[0].Count) {
			t.Errorf("%s: derived and observed growth differ by %d B, beyond 32 B per added record", shape, delta)
		}
		if shape == "minimal" {
			minimal = reads
		} else {
			for i, r := range reads {
				if difference := abs64(r.Retained - minimal[i].Retained); difference > comparisonBytesPerRecord*int64(r.Count) {
					t.Errorf("%s versus minimal at equal population %d: retained difference %d B exceeds 32 B per record", shape, r.Count, difference)
				}
			}
		}
	}
	t.Run("all due, exact times, leader rereads and prepublication fences", func(t *testing.T) {
		server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: 0})
		exerciseCompactScheduling(t, server)
	})
	t.Run("independent reads, admin walks and single-owner claims", func(t *testing.T) {
		exerciseIndependentHeldReads(t, server)
	})
}

func assertRetainedCalibration(t *testing.T, r calibrationRead) {
	t.Helper()
	if r.Retained > r.Derived || r.Derived-r.Retained > comparisonBytesPerRecord*int64(r.Count) {
		t.Errorf("%s at %d: total post-GC held state less identical-population no-held baseline = %d B; actual-layout sum %d B must cover it within 32 B per record; threads=%d->%d otherChange=%d B classes=%+v terms=%+v",
			r.Shape, r.Count, r.Retained, r.Derived, r.BaselineThreads, r.Threads, r.OtherChange, r.Classes, r.Terms)
	}
}

func TestTheHeldIndexBoundsFailedScanChurn(t *testing.T) {
	server := startHeldServer(t)
	r := runCalibration(t, server.URL, "minimal", 1000, "churn")
	if len(r.Rounds) != 10 {
		t.Fatalf("churn measured %d rounds, want ten", len(r.Rounds))
	}
	for i, round := range r.Rounds {
		if round.Live != 0 || round.Written != 1000 || !round.Failed || !round.Recovered {
			t.Errorf("round %d did not exercise writes, peer removal, failed scan and durable recovery: %+v", i+1, round)
		}
		children := round.Wire.RequestChildrenAfterJoin
		if round.Wire.Peak != [2]int64{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute} ||
			round.Wire.PendingReplies != 2*held.RefreshReadsPerRoute ||
			round.Wire.ExecutorsAfterJoin != 0 ||
			children.Unsubscribes > 2*held.RefreshReadsPerRoute ||
			children.Watchers > 2*held.RefreshReadsPerRoute ||
			children.Reads > 2*held.RefreshReadsPerRoute ||
			round.Wire.RequestChildrenAfterDrain != 0 {
			t.Errorf("round %d: outstanding leader requests/late children did not stay bounded and drain after cancellation (%d children at the join): %+v", i+1, children.total(), round.Wire)
		}
		// One-sided only. Zero live records does not require an empty cache.
		// The permitted changes are THIS round, never lifetime writes.
		if round.Retained > round.Bound {
			t.Errorf("round %d: retained %d B, above actual-layout upper bound %d B at externally observed live=%d plus this round's 1000 changes", i+1, round.Retained, round.Bound, round.Live)
		}
		if round.Entries > round.Live+1000 {
			t.Errorf("round %d: %d retained entries exceed independently observed live=%d plus only this round's 1000 changes", i+1, round.Entries, round.Live)
		}
	}
	t.Logf("failed-scan churn: %+v", r)
	exerciseAbandonedScanIsolation(t, server)
}

type failNthLeaderRead struct {
	nats.KeyValue
	kv       bus.KeyValue
	failOn   int64
	err      error
	reads    atomic.Int64
	failGate <-chan struct{}
}

func (b *failNthLeaderRead) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if err := b.fail(ctx); err != nil {
		return nil, err
	}
	return b.kv.NewestFromLeader(ctx, key)
}

func (b *failNthLeaderRead) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	if err := b.fail(ctx); err != nil {
		return nil, err
	}
	return b.kv.NextFromLeader(ctx, filter, seq)
}

// fail is the injected error of the failOn-th leader read, of either kind,
// once failGate opens, and nil for every other read.
func (b *failNthLeaderRead) fail(ctx context.Context) error {
	if b.failOn <= 0 || b.reads.Add(1) != b.failOn {
		return nil
	}
	if b.failGate != nil {
		select {
		case <-b.failGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.err
}

func exerciseAbandonedScanIsolation(t *testing.T, server *heldServer) {
	for _, mode := range []string{"cancelled while decoded workers outstanding", "worker error while decoded workers outstanding"} {
		t.Run(mode, func(t *testing.T) {
			server.control(t, proofCommand{Operation: "fill", Shape: "minimal", Count: 0})
			client, kv := proofClient(t, server.URL)
			base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			clk := clocktest.New(base)
			peer, err := held.Open(kv, clk)
			if err != nil {
				t.Fatal(err)
			}
			survivor := intaketest.Delivery(delivery.GitHub, "abandoned-survivor", nil)
			survivorKey := held.Key(intaketest.Identity(t, survivor.Route, survivor.SenderID, survivor.Digest))
			if written, err := peer.Hold(t.Context(), survivor, held.ReasonRefused); err != nil || !written {
				t.Fatalf("hold survivor: written=%v, %v", written, err)
			}
			abandonedCount := 2 * held.RefreshReadsPerRoute
			abandonedKeys := make([]string, 0, abandonedCount)
			for i := range abandonedCount {
				d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("abandoned-%s-%04d", mode, i), nil)
				key := held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))
				if written, err := peer.Hold(t.Context(), d, held.ReasonRefused); err != nil || !written {
					t.Fatalf("hold abandoned %d: written=%v, %v", i, written, err)
				}
				abandonedKeys = append(abandonedKeys, key)
			}

			errInjected := errors.New("injected refresh leader read failure")
			failGate := make(chan struct{})
			wantDecoded := held.RefreshReadsPerRoute
			wrappedKV := kv
			if mode == "worker error while decoded workers outstanding" {
				wantDecoded = max(held.RefreshReadsPerRoute-1, 1)
				wrapper := &failNthLeaderRead{
					KeyValue: kv.Legacy(),
					kv:       kv,
					failOn:   int64(wantDecoded + 1),
					err:      errInjected,
					failGate: failGate,
				}
				wrappedKV = bus.NewKeyValue(wrapper, kv.WatchHandle(), kv.Streams())
			}
			store, err := held.Open(wrappedKV, clk)
			if err != nil {
				t.Fatal(err)
			}
			state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			l, err := lease.New(lease.Config{State: state, Name: held.LeaseName + "." + bus.SenderToken(t.Name()), Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
			if err != nil {
				t.Fatal(err)
			}

			var (
				inHook     atomic.Int64
				arrived    atomic.Int64
				allArrived = make(chan struct{})
				release    = make(chan struct{})
			)
			releaseWorkers := sync.OnceFunc(func() { close(release) })
			openFailGate := sync.OnceFunc(func() { close(failGate) })
			held.ProofAfterDecode(store, func(uint64, uint64) {
				inHook.Add(1)
				defer inHook.Add(-1)
				n := arrived.Add(1)
				if n == int64(wantDecoded) {
					close(allArrived)
				}
				if n <= int64(wantDecoded) {
					<-release
				}
			})
			scanCtx, cancelScan := context.WithCancel(t.Context())
			refreshDone := make(chan error, 1)
			defer func() {
				cancelScan()
				openFailGate()
				releaseWorkers()
				held.ProofAfterDecode(store, nil)
			}()
			go func() { refreshDone <- held.ProofRefresh(scanCtx, store) }()
			testwait.Receive(t, "decoded refresh workers paused", allArrived)
			// Peer deletes all abandoned keys while decoded workers hold them.
			for _, key := range abandonedKeys {
				entry, err := kv.GetFromLeader(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				if err := kv.DeleteExact(key, entry.Revision()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cancelled while decoded workers outstanding" {
				cancelScan()
			} else {
				openFailGate()
			}
			// The failed refresh must NOT return before every decoded worker joins.
			earlyTimer := time.NewTimer(20 * time.Millisecond)
			select {
			case earlyErr := <-refreshDone:
				earlyTimer.Stop()
				t.Fatalf("failed refresh returned (%v) before %d decoded workers joined", earlyErr, inHook.Load())
			case <-earlyTimer.C:
			}
			releaseWorkers()
			err = testwait.Receive(t, "failed refresh joined all workers and returned", refreshDone)
			held.ProofAfterDecode(store, nil)
			if remaining := inHook.Load(); remaining != 0 {
				t.Fatalf("%d workers still inside afterDecode after refresh returned", remaining)
			}
			if mode == "cancelled while decoded workers outstanding" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled scan returned %v, want context.Canceled", err)
				}
			} else if !errors.Is(err, errInjected) {
				t.Fatalf("errored scan returned %v, want %v", err, errInjected)
			}
			if entries := held.ProofIndexEntries(store); entries != 0 {
				t.Fatalf("abandoned scan left %d entries in index after join and discard", entries)
			}

			// Reuse the same store; the injected one-shot read error has passed.
			if err := held.ProofRefresh(t.Context(), store); err != nil {
				t.Fatalf("following scan failed: %v", err)
			}
			if entries := held.ProofIndexEntries(store); entries != 1 {
				t.Fatalf("following scan indexed %d entries, want only the 1 survivor", entries)
			}
			// Confirm via Waiting that the sole indexed key is the survivor, not an abandoned record.
			clk.Advance(held.Backoff(0) + time.Nanosecond)
			published := make(chan string, 4)
			checkTimer, err := held.NewTimer(held.TimerConfig{
				Store:  store,
				Lease:  l,
				Clock:  clk,
				Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
				Publish: func(_ context.Context, d delivery.Delivery) error {
					published <- d.SenderID
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			held.ProofMarkRefreshed(checkTimer, clk.Now())
			report, err := checkTimer.Pass(t.Context())
			if err != nil || report.Tried != 1 || report.Published != 1 {
				t.Fatalf("following scan pass: report=%+v, err=%v (want 1 survivor tried & published)", report, err)
			}
			if got := testwait.Receive(t, "survivor published", published); got != survivor.SenderID {
				t.Fatalf("following scan scheduled %q (survivor key %s), want %q", got, survivorKey, survivor.SenderID)
			}
		})
	}
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func runCalibration(t *testing.T, url, shape string, count int, role string) calibrationRead {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), heldCopy(t))
	// Calibration owns a declared two-P process on every CI host. The layout
	// still reads the actual GOMAXPROCS; no runtime cache term assumes this.
	cmd.Env = append(os.Environ(), heldHelperRole+"="+role, "ENVOY_HELD_TEST_URL="+url,
		"ENVOY_HELD_TEST_SHAPE="+shape, fmt.Sprintf("ENVOY_HELD_TEST_COUNT=%d", count), "GOMAXPROCS=2")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated %s: %v\n%s", role, err, out)
	}
	var r calibrationRead
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("isolated %s answer: %v\n%s", role, err, out)
	}
	return r
}

func proofClient(t *testing.T, url string) (*bus.Client, bus.KeyValue) {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()), bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	return client, kv
}

func exerciseCompactScheduling(t *testing.T, server *heldServer) {
	client, kv := proofClient(t, server.URL)
	base := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := clocktest.New(base)
	store, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := held.Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	state, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	l, err := lease.New(lease.Config{State: state, Name: held.LeaseName, Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	// More than a pool on each route, all due together. Distinct nanoseconds
	// outside UnixNano's range must not collapse; include zero and year 1000.
	var expected [2][]string
	identities := make(map[string]delivery.Identity)
	for lane, route := range delivery.Routes() {
		for i := range 3 * held.ConcurrentTriesPerRoute {
			id := fmt.Sprintf("%s-all-due-%03d", route, i)
			due := base.Add(time.Duration(i) * time.Nanosecond)
			if i == 0 {
				due = time.Time{}
			}
			if i == 1 {
				due = time.Date(1000, 1, 1, 0, 0, 0, 1, time.UTC)
			}
			d := intaketest.Delivery(route, id, []byte("original"))
			identities[id] = intaketest.Identity(t, d.Route, d.SenderID, d.Digest)
			if _, err := store.Hold(t.Context(), d, "original reason \xff"); err != nil {
				t.Fatal(err)
			}
			if err := store.SetNextTry(t.Context(), identities[id], due); err != nil {
				t.Fatal(err)
			}
			expected[lane] = append(expected[lane], held.Key(identities[id]))
		}
	}
	clk.Set(base.Add(time.Second))
	var mu sync.Mutex
	var starts [2][]string
	var changed bool
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Logger: logger, Metrics: metrics.New(),
		Publish: func(ctx context.Context, d delivery.Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			lane := 0
			if d.Route == delivery.Slack {
				lane = 1
			}
			identity := identities[d.SenderID]
			starts[lane] = append(starts[lane], held.Key(identity))
			wantBody := "original"
			if d.SenderID == "github-all-due-022" {
				wantBody = "leader successor"
			}
			if string(d.Body) != wantBody {
				return fmt.Errorf("publication did not reread the complete durable record: %q, want %q", d.Body, wantBody)
			}
			// Mutate AFTER the publication captured its revision. Neither an
			// old successful publication nor an old retry owns the successor.
			if d.SenderID == "github-all-due-000" {
				changed = true
				if err := peer.SetNextTry(ctx, identity, base.Add(time.Hour)); err != nil {
					return err
				}
				return nil
			}
			if d.SenderID == "slack-all-due-000" {
				if err := kv.Delete(held.Key(identity)); err != nil {
					return err
				}
				_, err := peer.Hold(ctx, intaketest.Delivery(d.Route, d.SenderID, []byte("successor")), "successor reason")
				if err != nil {
					return err
				}
			}
			return bus.ErrRefused
		}})
	if err != nil {
		t.Fatal(err)
	}
	// Then mutate without touching this store's index. Publication must see
	// the actual current record, not the value the complete scan decoded.
	if err := held.ProofRefresh(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	const postponed = "github-all-due-023"
	if err := peer.SetNextTry(t.Context(), identities[postponed], base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	const missing = "github-all-due-021"
	if err := kv.Delete(held.Key(identities[missing])); err != nil {
		t.Fatal(err)
	}
	const replaced = "github-all-due-022"
	entry, err := kv.GetFromLeader(t.Context(), held.Key(identities[replaced]))
	if err != nil {
		t.Fatal(err)
	}
	var replacement held.Record
	if err := gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&replacement); err != nil {
		t.Fatal(err)
	}
	successor := intaketest.Delivery(replacement.Delivery.Route, replacement.Delivery.SenderID, []byte("leader successor"))
	replacement.Delivery.Body, replacement.Delivery.Digest, replacement.Delivery.Size = successor.Body, successor.Digest, successor.Size
	replacement.Reason = "leader reason \xff"
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Update(held.Key(identities[replaced]), encoded.Bytes(), entry.Revision()); err != nil {
		t.Fatal(err)
	}
	held.ProofMarkRefreshed(timer, clk.Now())
	report, err := timer.Pass(t.Context())
	// Two CAS conflicts are expected; every other due record must still run.
	if err == nil || !changed || report.Tried != 6*held.ConcurrentTriesPerRoute-2 {
		t.Fatalf("all-due pass: report %+v, changed %t, error %v", report, changed, err)
	}
	for lane := range expected {
		want := expected[lane]
		if lane == 0 {
			want = slices.DeleteFunc(slices.Clone(want), func(key string) bool {
				return key == held.Key(identities[postponed]) || key == held.Key(identities[missing])
			})
		}
		if !slices.Equal(starts[lane], want) {
			t.Errorf("route %d starts %v, want exact oldest-due order %v", lane, starts[lane], want)
		}
	}
	records, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 6*held.ConcurrentTriesPerRoute-1 {
		t.Fatalf("a CAS successor or a failing retry was lost: %d", len(records))
	}
	for _, r := range records {
		switch r.Delivery.SenderID {
		case "github-all-due-000", postponed:
			if !r.NextTry.Equal(base.Add(time.Hour)) || r.Tries != 0 {
				t.Errorf("postponed successor changed: %+v", r)
			}
		case "slack-all-due-000":
			if string(r.Delivery.Body) != "successor" || r.Reason != "successor reason" || r.Tries != 0 {
				t.Errorf("old retry overwrote successor: %+v", r)
			}
		case replaced:
			if string(r.Delivery.Body) != "leader successor" || r.Reason != "leader reason \xff" || r.Tries != 1 {
				t.Errorf("retry lost the reread successor: %+v", r)
			}
		default:
			if r.Tries != 1 || r.Reason != "original reason \xff" {
				t.Errorf("durable retry fields changed: %+v", r)
			}
		}
	}
}
