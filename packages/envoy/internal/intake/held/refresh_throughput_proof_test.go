//go:build intake_memory_proof && unix

package held

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
)

type countingLeaderKV struct {
	nats.KeyValue
	kv        bus.KeyValue
	active    atomic.Int64
	peak      atomic.Int64
	completed atomic.Int64
}

func (c *countingLeaderKV) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return c.count(func() (nats.KeyValueEntry, error) { return c.kv.NewestFromLeader(ctx, key) })
}

func (c *countingLeaderKV) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	return c.count(func() (nats.KeyValueEntry, error) { return c.kv.NextFromLeader(ctx, filter, seq) })
}

// count counts read as in flight while it runs, and as completed when it
// answers a message.
func (c *countingLeaderKV) count(read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, error) {
	cur := c.active.Add(1)
	for {
		prev := c.peak.Load()
		if cur <= prev || c.peak.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer c.active.Add(-1)
	entry, err := read()
	if err == nil {
		c.completed.Add(1)
	}
	return entry, err
}

func (c *countingLeaderKV) reset() {
	c.active.Store(0)
	c.peak.Store(0)
	c.completed.Store(0)
}

func rusageSeconds(u syscall.Rusage) (user, sys float64) {
	user = float64(u.Utime.Sec) + float64(u.Utime.Usec)/1e6
	sys = float64(u.Stime.Sec) + float64(u.Stime.Usec)/1e6
	return user, sys
}

func realistic1KiBRecord(route delivery.Route, idx int, nextTry time.Time) (Record, string, error) {
	prefix := fmt.Sprintf(`{"route":%q,"index":%d,"event":"delivery","padding":"`, route, idx)
	const targetBodyBytes = 740
	padLen := max(targetBodyBytes-len(prefix)-2, 0)
	body := []byte(prefix + strings.Repeat("x", padLen) + `"}`)
	sum := sha256.Sum256(body)
	sender := fmt.Sprintf("throughput-%s-%08d", route, idx)
	event := "push"
	if route == delivery.Slack {
		event = "event_callback"
	}
	d := delivery.Delivery{
		Route:    route,
		SenderID: sender,
		Attempt:  "a",
		Event:    event,
		Received: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Digest:   hex.EncodeToString(sum[:]),
		Size:     int64(len(body)),
		Body:     body,
	}
	receipt, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		return Record{}, "", err
	}
	return Record{
		Delivery: d,
		Reason:   ReasonRefused,
		NextTry:  nextTry,
	}, Key(receipt), nil
}

// TestHeldRefreshThroughputAtCandidateLimits measures per-route leader
// reads/sec, observed concurrency, scan duration, and process CPU across
// candidate refresh concurrency limits L in {1, 8, 16, 32, 64} on a real
// 3-server FileStorage JetStream cluster populated with 100,000 GitHub and
// 1,000 Slack (~1 KiB) records. Projections to full-bucket populations are
// explicitly labelled projection_not_a_pass. Builds-Job only; do not run on
// small pods.
func TestHeldRefreshThroughputAtCandidateLimits(t *testing.T) {
	const (
		githubCount           = 100_000
		slackCount            = 1_000
		totalRecords          = githubCount + slackCount
		holdSamplePerRoute    = 10
		maxFillInFlight       = 1024
		heldStreamName        = "KV_" + bus.IntakeHeldBucket
		subjectPrefix         = "$KV." + bus.IntakeHeldBucket + "."
		projObservedBaseline  = 2_413_815
		projHoldCreateFloor   = 8_402_051
		projReaderWideFloor   = 10_240_000
		clusterFileStoreBytes = 4 << 30
	)
	candidateLimits := []int{1, 8, 16, 32, 64}

	// Pre-compute the exact 512 KiB inline record encoded and materialized
	// sizes so each candidate L reports the exact shared RefreshBound memory
	// derivation at worst-case inline record size.
	inlineBody := make([]byte, delivery.InlineLimit)
	inlineSum := sha256.Sum256(inlineBody)
	inlineRec := Record{
		Delivery: delivery.Delivery{
			Route:    delivery.GitHub,
			SenderID: "00000000-0000-4000-8000-000000000000",
			Attempt:  "a",
			Event:    "push",
			Received: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Digest:   hex.EncodeToString(inlineSum[:]),
			Size:     int64(len(inlineBody)),
			Body:     inlineBody,
		},
		Reason:  ReasonRefused,
		NextTry: time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	encoded512KBytes, err := encode(inlineRec)
	if err != nil {
		t.Fatal(err)
	}
	encoded512K := uint64(len(encoded512KBytes))
	materialized512K := materializedBytes(inlineRec)
	emptyLayout := DeriveIndexMemory(nil, [2]int{}, true)
	defaultRefreshTransient := emptyLayout.RefreshBound(encoded512K, materialized512K) - emptyLayout.UpperBound()
	if got := 2 * refreshRouteBytesAt(uint64(RefreshReadsPerRoute), encoded512K, materialized512K); got != defaultRefreshTransient {
		t.Fatalf("refreshRouteBytesAt(%d) = %d, want RefreshBound transient %d", RefreshReadsPerRoute, got, defaultRefreshTransient)
	}

	cluster := testnats.FileStoreLimit(clusterFileStoreBytes).StartCluster(t, stores.Copies)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	declared := stores.Declared(stores.Copies)
	heldIndex := slices.IndexFunc(declared, func(store stores.Store) bool {
		return store.Name == bus.IntakeHeldBucket && store.KeyValue != nil
	})
	if heldIndex < 0 {
		t.Fatal("stores.Declared does not declare the held bucket")
	}
	cluster.CreateKeyValue(t, admin, declared[heldIndex].KeyValue)

	ctx := testnats.Context(t)
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	nextTry := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)

	// Write a sample of records per route through real Store.Hold to validate
	// the production writer path, then stream the remaining realistic ~1 KiB
	// records with bounded async JetStream publishes.
	seedClient, err := bus.Connect(cluster.URLs(),
		bus.WithName("refresh-throughput-seed"),
		bus.WithStreamMessageReads(),
		bus.WithBucketReadTimeout(2*time.Minute),
		bus.WithLogger(logger),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }),
	)
	if err != nil {
		t.Fatal(err)
	}
	seedKV, err := bus.OpenKeyValue(ctx, seedClient.Connection(), seedClient.JS(), bus.IntakeHeldBucket)
	if err != nil {
		seedClient.Close()
		t.Fatal(err)
	}
	seedStore, err := Open(seedKV, clk, WithLogger(logger))
	if err != nil {
		seedClient.Close()
		t.Fatal(err)
	}

	fillStart := time.Now()
	routePlans := []struct {
		route delivery.Route
		count int
	}{
		{delivery.GitHub, githubCount},
		{delivery.Slack, slackCount},
	}
	for _, plan := range routePlans {
		for i := range holdSamplePerRoute {
			rec, _, err := realistic1KiBRecord(plan.route, i, nextTry)
			if err != nil {
				seedClient.Close()
				t.Fatal(err)
			}
			written, err := seedStore.Hold(ctx, rec.Delivery, rec.Reason)
			if err != nil || !written {
				seedClient.Close()
				t.Fatalf("seed Hold %s[%d]: written=%v err=%v", plan.route, i, written, err)
			}
		}
	}
	seedClient.Close()

	js, err := admin.JetStream(testnats.MaxWait(t), nats.PublishAsyncMaxPending(maxFillInFlight))
	if err != nil {
		t.Fatal(err)
	}
	pending := make(chan nats.PubAckFuture, maxFillInFlight/2)
	var (
		fillErrMu sync.Mutex
		fillErr   error
		fillWG    sync.WaitGroup
	)
	setFillErr := func(e error) {
		if e == nil {
			return
		}
		fillErrMu.Lock()
		if fillErr == nil {
			fillErr = e
		}
		fillErrMu.Unlock()
	}
	fillWG.Add(1)
	go func() {
		defer fillWG.Done()
		for paf := range pending {
			select {
			case <-paf.Ok():
			case err := <-paf.Err():
				setFillErr(err)
			}
		}
	}()

	var sampleEncodedBytes int
	for _, plan := range routePlans {
		for i := holdSamplePerRoute; i < plan.count; i++ {
			fillErrMu.Lock()
			failed := fillErr != nil
			fillErrMu.Unlock()
			if failed {
				break
			}
			rec, key, err := realistic1KiBRecord(plan.route, i, nextTry)
			if err != nil {
				setFillErr(err)
				break
			}
			data, err := encode(rec)
			if err != nil {
				setFillErr(err)
				break
			}
			if sampleEncodedBytes == 0 {
				sampleEncodedBytes = len(data)
			}
			paf, err := js.PublishAsync(subjectPrefix+key, data, nats.StallWait(30*time.Second))
			if err != nil {
				setFillErr(err)
				break
			}
			pending <- paf
		}
	}
	close(pending)
	fillWG.Wait()
	if fillErr != nil {
		t.Fatalf("seed fill failed: %v", fillErr)
	}
	fillDuration := time.Since(fillStart)

	info, err := js.StreamInfo(heldStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != totalRecords {
		t.Fatalf("seeded StreamInfo.State.Msgs = %d, want %d", info.State.Msgs, totalRecords)
	}

	type routeMetrics struct {
		Route                   string  `json:"route"`
		Records                 int     `json:"records"`
		LeaderReadsCompleted    int64   `json:"leader_reads_completed"`
		WallSeconds             float64 `json:"wall_seconds"`
		ReadsPerSec             float64 `json:"reads_per_sec"`
		PeakObservedConcurrency int64   `json:"peak_observed_concurrency"`
		ProcessCPUUserSeconds   float64 `json:"process_cpu_user_seconds"`
		ProcessCPUSysSeconds    float64 `json:"process_cpu_sys_seconds"`
		ProcessCPUTotalSeconds  float64 `json:"process_cpu_total_seconds"`
		ProcessEffectiveCores   float64 `json:"process_effective_cores"`
	}
	type populationProjection struct {
		Label                 string  `json:"label"`
		Records               int     `json:"records"`
		ProjectedSeconds      float64 `json:"projected_seconds"`
		ProjectionNotAPass    bool    `json:"projection_not_a_pass"`
		BasisRoute            string  `json:"basis_route"`
		BasisObservedReadsSec float64 `json:"basis_observed_reads_per_sec"`
	}
	type candidateResult struct {
		Limit                   int                    `json:"limit"`
		RefreshBound512KiBBytes uint64                 `json:"refresh_bound_512kib_bytes"`
		IndexedTotal            int                    `json:"indexed_total"`
		GitHub                  routeMetrics           `json:"github"`
		Slack                   routeMetrics           `json:"slack"`
		ProjectionsNotAPass     []populationProjection `json:"projections_not_a_pass"`
		CPUNote                 string                 `json:"cpu_note"`
	}

	results := make([]candidateResult, 0, len(candidateLimits))
	for _, limit := range candidateLimits {
		client, err := bus.Connect(cluster.URLs(),
			bus.WithName(fmt.Sprintf("refresh-throughput-L%d", limit)),
			bus.WithStreamMessageReads(),
			bus.WithBucketReadTimeout(2*time.Minute),
			bus.WithLogger(logger),
			bus.WithEnvironment(func(string) (string, bool) { return "", false }),
		)
		if err != nil {
			t.Fatalf("L=%d connect: %v", limit, err)
		}
		rawKV, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeHeldBucket)
		if err != nil {
			client.Close()
			t.Fatalf("L=%d open held bucket: %v", limit, err)
		}
		counter := &countingLeaderKV{KeyValue: rawKV.Legacy(), kv: rawKV}
		wrappedKV := bus.NewKeyValue(counter, rawKV.WatchHandle(), rawKV.Streams())
		store, err := Open(wrappedKV, clk, WithLogger(logger))
		if err != nil {
			client.Close()
			t.Fatalf("L=%d open store: %v", limit, err)
		}
		ProofRefreshReads(store, limit)

		measureRoute := func(route delivery.Route, wantCount int) routeMetrics {
			counter.reset()
			var ruBefore, ruAfter syscall.Rusage
			if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ruBefore); err != nil {
				t.Fatalf("L=%d %s Getrusage before: %v", limit, route, err)
			}
			start := time.Now()
			err := store.refreshRoute(ctx, routeNumber(route))
			wall := time.Since(start)
			if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ruAfter); err != nil {
				t.Fatalf("L=%d %s Getrusage after: %v", limit, route, err)
			}
			if err != nil {
				t.Fatalf("L=%d %s refreshRoute: %v", limit, route, err)
			}
			completed := counter.completed.Load()
			peak := counter.peak.Load()
			// Each record is answered once, beside the probe of the route's
			// first message and at most one read past each chunk's end.
			if most := int64(wantCount + 1 + 4*limit); completed < int64(wantCount) || completed > most {
				t.Fatalf("L=%d %s leader reads completed = %d, want %d to %d", limit, route, completed, wantCount, most)
			}
			if peak < 1 || peak > int64(limit) {
				t.Fatalf("L=%d %s peak observed concurrency = %d, want in [1, %d]", limit, route, peak, limit)
			}
			if active := counter.active.Load(); active != 0 {
				t.Fatalf("L=%d %s active reads after scan = %d, want 0", limit, route, active)
			}
			uBefore, sBefore := rusageSeconds(ruBefore)
			uAfter, sAfter := rusageSeconds(ruAfter)
			cpuUser := max(uAfter-uBefore, 0)
			cpuSys := max(sAfter-sBefore, 0)
			cpuTotal := cpuUser + cpuSys
			wallSec := wall.Seconds()
			return routeMetrics{
				Route:                   string(route),
				Records:                 wantCount,
				LeaderReadsCompleted:    completed,
				WallSeconds:             wallSec,
				ReadsPerSec:             float64(completed) / wallSec,
				PeakObservedConcurrency: peak,
				ProcessCPUUserSeconds:   cpuUser,
				ProcessCPUSysSeconds:    cpuSys,
				ProcessCPUTotalSeconds:  cpuTotal,
				ProcessEffectiveCores:   cpuTotal / wallSec,
			}
		}

		gh := measureRoute(delivery.GitHub, githubCount)
		sl := measureRoute(delivery.Slack, slackCount)
		indexed := ProofIndexEntries(store)
		client.Close()

		if indexed != totalRecords {
			t.Fatalf("L=%d indexed entries = %d, want %d", limit, indexed, totalRecords)
		}

		refreshMem := 2 * refreshRouteBytesAt(uint64(limit), encoded512K, materialized512K)
		projs := []populationProjection{
			{
				Label:                 "observed_baseline",
				Records:               projObservedBaseline,
				ProjectedSeconds:      float64(projObservedBaseline) / gh.ReadsPerSec,
				ProjectionNotAPass:    true,
				BasisRoute:            string(delivery.GitHub),
				BasisObservedReadsSec: gh.ReadsPerSec,
			},
			{
				Label:                 "hold_create_floor",
				Records:               projHoldCreateFloor,
				ProjectedSeconds:      float64(projHoldCreateFloor) / gh.ReadsPerSec,
				ProjectionNotAPass:    true,
				BasisRoute:            string(delivery.GitHub),
				BasisObservedReadsSec: gh.ReadsPerSec,
			},
			{
				Label:                 "reader_wide_floor",
				Records:               projReaderWideFloor,
				ProjectedSeconds:      float64(projReaderWideFloor) / gh.ReadsPerSec,
				ProjectionNotAPass:    true,
				BasisRoute:            string(delivery.GitHub),
				BasisObservedReadsSec: gh.ReadsPerSec,
			},
		}
		results = append(results, candidateResult{
			Limit:                   limit,
			RefreshBound512KiBBytes: refreshMem,
			IndexedTotal:            indexed,
			GitHub:                  gh,
			Slack:                   sl,
			ProjectionsNotAPass:     projs,
			CPUNote:                 "syscall.Getrusage(RUSAGE_SELF) measures the whole test process (client + in-process 3-server cluster)",
		})
	}

	var table strings.Builder
	fmt.Fprintf(&table, "\nHeld Refresh Throughput (3-server FileStorage cluster, replicas=%d, seeded=%d GitHub + %d Slack, ~%d B encoded, stream=%d B, seed=%.2fs)\n",
		stores.Copies, githubCount, slackCount, sampleEncodedBytes, info.State.Bytes, fillDuration.Seconds())
	fmt.Fprintf(&table, "NOTE: Projected scan times below are linear extrapolations (projection_not_a_pass), NOT pass criteria.\n")
	fmt.Fprintf(&table, "%-4s | %-10s | %-9s | %-8s | %-6s | %-9s | %-10s | %-11s | %-13s | %-13s | %-13s | %-14s\n",
		"L", "GH_wall_s", "GH_r/s", "GH_peak", "GH_cpu", "SL_wall_s", "SL_r/s", "SL_peak",
		"proj_2.41M_s", "proj_8.40M_s", "proj_10.24M_s", "RefBound512K_B")
	for _, r := range results {
		fmt.Fprintf(&table, "%-4d | %10.3f | %9.1f | %8d | %6.2fc | %9.3f | %10.1f | %11d | %13.1f | %13.1f | %13.1f | %14d\n",
			r.Limit,
			r.GitHub.WallSeconds, r.GitHub.ReadsPerSec, r.GitHub.PeakObservedConcurrency, r.GitHub.ProcessEffectiveCores,
			r.Slack.WallSeconds, r.Slack.ReadsPerSec, r.Slack.PeakObservedConcurrency,
			r.ProjectionsNotAPass[0].ProjectedSeconds,
			r.ProjectionsNotAPass[1].ProjectedSeconds,
			r.ProjectionsNotAPass[2].ProjectedSeconds,
			r.RefreshBound512KiBBytes,
		)
	}
	t.Log(table.String())

	payload := struct {
		ClusterReplicas    int               `json:"cluster_replicas"`
		SeededGitHub       int               `json:"seeded_github"`
		SeededSlack        int               `json:"seeded_slack"`
		SampleEncodedBytes int               `json:"sample_encoded_bytes"`
		StreamStateBytes   uint64            `json:"stream_state_bytes"`
		SeedDurationSec    float64           `json:"seed_duration_sec"`
		Inline512KEncoded  uint64            `json:"inline_512k_encoded_bytes"`
		Inline512KMaterial uint64            `json:"inline_512k_materialized_bytes"`
		Results            []candidateResult `json:"results"`
	}{
		ClusterReplicas:    stores.Copies,
		SeededGitHub:       githubCount,
		SeededSlack:        slackCount,
		SampleEncodedBytes: sampleEncodedBytes,
		StreamStateBytes:   info.State.Bytes,
		SeedDurationSec:    fillDuration.Seconds(),
		Inline512KEncoded:  encoded512K,
		Inline512KMaterial: materialized512K,
		Results:            results,
	}
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("refresh throughput proof report: %s", encodedPayload)
}
