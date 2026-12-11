//go:build unix

package processor_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The barriers hold actual raw bodies and mapped envelopes, not a submitted-work
// counter. Each row owns its barriers and runs to completion before the next row.
func TestMaterializedWorkPreservesRouteIsolationAndHeldProgress(t *testing.T) {
	for _, size := range []string{"maximum object bodies", "512 KiB inline bodies"} {
		for _, busy := range delivery.Routes() {
			t.Run(size+"/"+string(busy)+" busy", func(t *testing.T) {
				materializationContention(t, size == "maximum object bodies", busy)
			})
		}
	}
	t.Run("all eight admission blocked beyond request timeout", func(t *testing.T) {
		materializationBlockedWorkers(t, false)
	})
	t.Run("all eight admission blocked report late", func(t *testing.T) {
		materializationBlockedWorkers(t, true)
	})
}

type materializationPoint struct {
	route delivery.Route
	stage admission.Stage
}

type materializationLatch struct {
	mu      sync.Mutex
	release chan struct{}
	inside  int
	seen    map[string]int
}

func newMaterializationLatch() *materializationLatch {
	return &materializationLatch{release: make(chan struct{}), seen: map[string]int{}}
}

func (b *materializationLatch) pass(ctx context.Context, id string) {
	b.mu.Lock()
	b.inside++
	b.seen[id]++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.inside--; b.mu.Unlock() }()
	select {
	case <-b.release:
	case <-ctx.Done():
	}
}

func (b *materializationLatch) open() {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b *materializationLatch) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inside
}

func (b *materializationLatch) visited(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seen[id] > 0
}

type materializationNetwork struct {
	under processor.Publisher
	gates map[delivery.Route]*materializationLatch
}

func (p materializationNetwork) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	if strings.HasPrefix(item.SourceEventID, "held-") {
		p.gates[delivery.Route(item.Source)].pass(ctx, item.SourceEventID)
	}
	return p.under.PublishEachWithin(ctx, item, published)
}

func runMaterializationProcessor(t *testing.T, p *proctest.Processor) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, testwait.Receive(t, "materialization processor stopped", done))
	})
	testwait.Receive(t, "materialization processor started", p.Started())
}

func materializationBody(t *testing.T, route delivery.Route, id string, size int) []byte {
	t.Helper()
	if route == delivery.GitHub {
		return sized(t, ciDelivery(t, id), size).body
	}
	return sized(t, githubDelivery{body: slackBody(t, id)}, size).body
}

func holdMaterialization(t *testing.T, rig *proctest.Rig, p *proctest.Processor, route delivery.Route, id string, body []byte, due time.Time) {
	t.Helper()
	d := intaketest.Delivery(route, id, body)
	d.Event = twoEnvelopesEvent
	if route == delivery.Slack {
		d.Event = "event_callback"
	}
	if d.Object != "" {
		objects, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
		require.NoError(t, err)
		require.NoError(t, objects.Put(t.Context(), d.Object, body))
	}
	store := processor.HeldStoreForTest(p.Processor)
	created, err := store.Hold(t.Context(), d, held.ReasonRefused)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, store.SetNextTry(t.Context(), intaketest.Identity(t, d.Route, d.SenderID, d.Digest), due))
}

func sendMaterialization(t *testing.T, at *intaketest.Receiver, route delivery.Route, id string, body []byte) {
	t.Helper()
	if route == delivery.GitHub {
		requireStored(t, send(t, at, githubDelivery{event: twoEnvelopesEvent, id: id, body: body}), id)
	} else {
		requireStored(t, sendSlack(t, at, body, time.Now()), id)
	}
}

func materializationLimits() map[materializationPoint]int {
	return map[materializationPoint]int{
		{delivery.GitHub, admission.Incoming}: admission.IncomingGitHubLimit,
		{delivery.Slack, admission.Incoming}:  admission.IncomingSlackLimit,
		{delivery.GitHub, admission.Held}:     admission.HeldGitHubLimit,
		{delivery.Slack, admission.Held}:      admission.HeldSlackLimit,
	}
}

func materializationContention(t *testing.T, maximum bool, busy delivery.Route) {
	rig := proctest.NewRig(t, intaketest.BodiesLimit(512<<20), intaketest.PendingBodiesLimit(256<<20),
		intaketest.HeldLimit(64<<20), intaketest.DeliveriesLimit(64<<20), intaketest.AckWait(5*time.Second),
		intaketest.Unacknowledged(delivery.GitHub, admission.IncomingGitHubLimit+1),
		intaketest.Unacknowledged(delivery.Slack, admission.IncomingSlackLimit+1))
	clk := clocktest.New(time.Now().UTC())
	base := clk.Now()
	// A real full ENVOY_CI_EVENTS keeps the CI lane failed throughout contention.
	fillCIEvents(t, rig)
	reads, mapped := map[materializationPoint]*materializationLatch{}, map[materializationPoint]*materializationLatch{}
	network := map[delivery.Route]*materializationLatch{}
	for point := range materializationLimits() {
		reads[point], mapped[point] = newMaterializationLatch(), newMaterializationLatch()
	}
	for _, route := range delivery.Routes() {
		network[route] = newMaterializationLatch()
	}
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, Publisher: func(under processor.Publisher) processor.Publisher {
		return materializationNetwork{under, network}
	}})
	limiter := processor.MaterializationAdmissionForTest(p.Processor)
	var orderMu sync.Mutex
	order := map[delivery.Route][]string{}
	for _, route := range delivery.Routes() {
		gate := limiter.Gate(route, admission.Held)
		gate.Pause()
		gate.SetObservers(nil, func(key string, _ int) {
			orderMu.Lock()
			order[route] = append(order[route], key)
			orderMu.Unlock()
		})
	}
	var incoming = map[delivery.Route][]string{}
	var heldIDs = map[delivery.Route][]string{}
	for _, route := range delivery.Routes() {
		size := delivery.InlineLimit
		if maximum {
			size = 25 << 20
			if route == delivery.Slack {
				size = 1 << 20
			}
		}
		for i := range held.ConcurrentTriesPerRoute {
			id := fmt.Sprintf("held-%s-%02d", route, i)
			heldIDs[route] = append(heldIDs[route], id)
			holdMaterialization(t, rig, p, route, id, materializationBody(t, route, id, size), base.Add(time.Duration(i)*time.Millisecond))
		}
	}
	// Make all eight due before starting; admission is paused, so no attempt
	// deadline or body read begins while their due-ordered claims queue.
	clk.Set(base.Add(time.Second))
	const ciSeed = "ci-materialization-pending-body"
	processor.SetMaterializationHooksForTest(p.Processor,
		func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
			if d.SenderID == ciSeed {
				return
			}
			reads[materializationPoint{d.Route, stage}].pass(ctx, d.SenderID)
		},
		func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
			if d.SenderID == ciSeed {
				return
			}
			mapped[materializationPoint{d.Route, stage}].pass(ctx, d.SenderID)
		})
	runMaterializationProcessor(t, p)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	sendMaterialization(t, at, delivery.GitHub, ciSeed, materializationBody(t, delivery.GitHub, ciSeed, delivery.InlineLimit+1))
	awaitAcknowledged(t, rig)
	awaitCopies(t, rig, 1)
	awaitPendingBodies(t, rig, 1)
	require.NotEmpty(t, intaketest.LinesOf(t, rig.Logs, pending.LaneFailedLine))
	for _, route := range delivery.Routes() {
		gate := limiter.Gate(route, admission.Held)
		testwait.Until(t, "eight held claims queued for "+string(route), func() (int, bool) { n := gate.Waiting(); return n, n == held.ConcurrentTriesPerRoute })
		gate.Resume()
		size := delivery.InlineLimit
		if maximum {
			size = 25 << 20
			if route == delivery.Slack {
				size = 1 << 20
			}
		}
		// Fill the configured durable bound and keep another stored arrival
		// behind it. The route cannot drain while the other route progresses.
		count := limiter.Gate(route, admission.Incoming).Limit() + 2
		for i := range count {
			id := fmt.Sprintf("incoming-%s-%02d", route, i)
			incoming[route] = append(incoming[route], id)
			sendMaterialization(t, at, route, id, materializationBody(t, route, id, size))
		}
	}
	for point, limit := range materializationLimits() {
		latch := reads[point]
		testwait.Until(t, fmt.Sprintf("real body reads at %v limit %d", point, limit), func() (int, bool) { n := latch.count(); return n, n == limit })
		require.Equal(t, limit, limiter.Gate(point.route, point.stage).Active())
		require.Positive(t, limiter.Gate(point.route, point.stage).Waiting())
	}
	// Release reads together; every slot must remain held inside real mapping.
	for _, latch := range reads {
		latch.open()
	}
	for point, limit := range materializationLimits() {
		latch := mapped[point]
		testwait.Until(t, fmt.Sprintf("real mapping at %v limit %d", point, limit), func() (int, bool) { n := latch.count(); return n, n == limit })
		require.Equal(t, limit, limiter.Gate(point.route, point.stage).Active())
		require.Equal(t, limit, limiter.Gate(point.route, point.stage).Peak())
		t.Logf("route=%s stage=%d observed read/mapping occupancy=%d declared=%d", point.route, point.stage, latch.count(), limit)
	}
	for _, route := range delivery.Routes() {
		require.Equal(t, limiter.Gate(route, admission.Incoming).Limit()+1, rig.Durable(t, route).NumAckPending,
			"admission waiting durable messages must remain unacknowledged")
		orderMu.Lock()
		first := order[route][0]
		orderMu.Unlock()
		require.Equal(t, string(route)+"."+bus.SenderToken(heldIDs[route][0]), first, "the maximum-size oldest-due record must be admitted first")
	}
	other := delivery.Slack
	if busy == delivery.Slack {
		other = delivery.GitHub
	}
	for _, stage := range []admission.Stage{admission.Incoming, admission.Held} {
		mapped[materializationPoint{other, stage}].open()
	}
	// Early release before PublishEachWithin lets all eight held workers
	// publish concurrently, even though materialization has only 2 or 4 slots.
	testwait.Until(t, "all eight "+string(other)+" held workers in network publication", func() (int, bool) { n := network[other].count(); return n, n == held.ConcurrentTriesPerRoute })
	require.Zero(t, limiter.Gate(other, admission.Held).Active(), "network publication retained materialization slots")
	network[other].open()
	otherProcessed := len(incoming[other]) + len(heldIDs[other])
	if other == delivery.GitHub {
		otherProcessed++ // The CI-lane failure was established before contention.
	}
	awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(other), "outcome": processor.Processed}, int64(otherProcessed))
	probe := "progress-" + string(other)
	start := time.Now()
	sendMaterialization(t, at, other, probe, materializationBody(t, other, probe, delivery.InlineLimit))
	awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(other), "outcome": processor.Processed}, int64(otherProcessed+1))
	if other == delivery.Slack {
		require.LessOrEqual(t, time.Since(start), 5*time.Second, "Slack processing delayed by continuously busy GitHub")
	}
	for _, stage := range []admission.Stage{admission.Incoming, admission.Held} {
		require.Equal(t, limiter.Gate(busy, stage).Limit(), mapped[materializationPoint{busy, stage}].count(), "busy route drained before opposite-route progress")
	}
	// A free opposite-route worker starts due work while the busy route
	// still saturates both its materialization stages.
	freeID := "held-free-worker-" + string(other)
	holdMaterialization(t, rig, p, other, freeID, materializationBody(t, other, freeID, delivery.InlineLimit), clk.Now())
	testwait.Until(t, "free opposite-route held worker starts within one minute", func() (bool, bool) {
		ok := reads[materializationPoint{other, admission.Held}].visited(freeID)
		return ok, ok
	})
	require.LessOrEqual(t, clk.Now().Sub(base), time.Minute)
	// Free same-route held workers, without freeing its incoming slots.
	mapped[materializationPoint{busy, admission.Held}].open()
	testwait.Until(t, "all eight busy-route held workers publish", func() (int, bool) { n := network[busy].count(); return n, n == held.ConcurrentTriesPerRoute })
	network[busy].open()
	testwait.Until(t, "old held records drained", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == 0 })
	sameID := "held-same-route-free-" + string(busy)
	due := clk.Now()
	holdMaterialization(t, rig, p, busy, sameID, materializationBody(t, busy, sameID, delivery.InlineLimit), due)
	testwait.Until(t, "same-route held work admitted under sustained incoming load", func() (bool, bool) {
		ok := reads[materializationPoint{busy, admission.Held}].visited(sameID)
		return ok, ok
	})
	require.LessOrEqual(t, clk.Now().Sub(due), time.Minute)
	require.Equal(t, limiter.Gate(busy, admission.Incoming).Limit(), mapped[materializationPoint{busy, admission.Incoming}].count())
	mapped[materializationPoint{busy, admission.Incoming}].open()
	awaitAcknowledged(t, rig)
	testwait.Until(t, "every held body processed", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == 0 })
	awaitObjects(t, rig, 0)
	// The failed CI lane has copied real object-backed bodies, not merely
	// counted a failure; the copies remain durable until the lane recovers.
	require.NotEmpty(t, intaketest.LinesOf(t, rig.Logs, pending.LaneFailedLine))
	pendingBodies := 1
	if maximum {
		pendingBodies += len(incoming[delivery.GitHub])
	}
	awaitPendingBodies(t, rig, pendingBodies)
	require.NotEmpty(t, pendingCopies(t, rig))
	// Every accepted and held delivery published exactly once; none was
	// silently dropped or acknowledged as malformed while waiting.
	incoming[delivery.GitHub] = append(incoming[delivery.GitHub], ciSeed)
	incoming[other] = append(incoming[other], probe)
	heldIDs[other] = append(heldIDs[other], freeID)
	heldIDs[busy] = append(heldIDs[busy], sameID)
	var publications []string
	for _, route := range delivery.Routes() {
		ids := append(slices.Clone(incoming[route]), heldIDs[route]...)
		for _, id := range ids {
			if route == delivery.GitHub {
				publications = append(publications, twoEnvelopes(t, id).publicationIDs(t)...)
			} else {
				publications = append(publications, listenerKey(route, id, slackTopic(t)))
			}
		}
		awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed}, int64(len(ids)))
	}
	awaitPublished(t, rig, publications)
	for _, outcome := range []string{processor.Malformed, processor.BodyAbsent, processor.Held} {
		require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": outcome}))
	}
	for point, limit := range materializationLimits() {
		require.Equal(t, limit, limiter.Gate(point.route, point.stage).Peak())
	}
}

func materializationBlockedWorkers(t *testing.T, late bool) {
	rig := proctest.NewRig(t, intaketest.BodiesLimit(64<<20), intaketest.HeldLimit(32<<20),
		intaketest.Unacknowledged(delivery.GitHub, admission.IncomingGitHubLimit+1))
	base := time.Now().UTC()
	clk := clocktest.New(base)
	incoming := newMaterializationLatch()
	network := map[delivery.Route]*materializationLatch{delivery.GitHub: newMaterializationLatch(), delivery.Slack: newMaterializationLatch()}
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk, Publisher: func(under processor.Publisher) processor.Publisher { return materializationNetwork{under, network} }})
	processor.SetMaterializationHooksForTest(p.Processor, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		if stage == admission.Incoming {
			incoming.pass(ctx, d.SenderID)
		}
	}, nil)
	limiter := processor.MaterializationAdmissionForTest(p.Processor)
	gate := limiter.Gate(delivery.GitHub, admission.Held)
	gate.Pause()
	var mu sync.Mutex
	var admitted []string
	var admittedAt []time.Time
	gate.SetObservers(nil, func(key string, _ int) {
		mu.Lock()
		defer mu.Unlock()
		admitted = append(admitted, key)
		admittedAt = append(admittedAt, clk.Now())
	})
	ids, due := make([]string, held.ConcurrentTriesPerRoute), map[string]time.Time{}
	for i := range held.ConcurrentTriesPerRoute {
		id := fmt.Sprintf("held-blocked-%02d", i)
		ids[i], due[id] = id, base.Add(time.Duration(i)*time.Millisecond)
		size := delivery.InlineLimit
		if i == 0 {
			size = 25 << 20
		}
		holdMaterialization(t, rig, p, delivery.GitHub, id, materializationBody(t, delivery.GitHub, id, size), due[id])
	}
	clk.Set(base.Add(time.Second))
	runMaterializationProcessor(t, p)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	for i := range admission.IncomingGitHubLimit + 2 {
		id := fmt.Sprintf("incoming-blocked-%d", i)
		sendMaterialization(t, at, delivery.GitHub, id, materializationBody(t, delivery.GitHub, id, delivery.InlineLimit))
	}
	testwait.Until(t, "incoming GitHub stays saturated", func() (int, bool) { n := incoming.count(); return n, n == admission.IncomingGitHubLimit })
	testwait.Until(t, "all eight route workers blocked at admission", func() (int, bool) { n := gate.Waiting(); return n, n == held.ConcurrentTriesPerRoute })
	blockedAt := clk.Now()
	clk.Set(blockedAt.Add(bus.RequestTimeout + 5*time.Second))
	require.Less(t, clk.Now().Sub(base), time.Minute)
	require.Len(t, processor.HeldTimerForTest(p.Processor).Waiting(delivery.GitHub), held.ConcurrentTriesPerRoute)
	require.Equal(t, int64(clk.Now().Sub(base)/time.Second), intaketest.Count(p.Metrics, held.RetryLagMetric, map[string]string{"route": "github"}))
	records, err := p.HeldRecords(t.Context())
	require.NoError(t, err)
	require.Len(t, records, held.ConcurrentTriesPerRoute)
	for _, r := range records {
		require.Zero(t, r.Tries)
		require.Equal(t, due[r.Delivery.SenderID], r.NextTry)
	}
	require.Empty(t, intaketest.LinesOf(t, rig.Logs, "intake held try"), "attempt logging began before admission")
	require.Zero(t, gate.Active())
	if late {
		// Step through renewals rather than jumping past the one-minute lease.
		clk.Set(base.Add(21 * time.Second))
		clk.AwaitArmedAt(t, "held lease renewed", base.Add(41*time.Second))
		clk.Set(base.Add(31 * time.Second))
		lateAt := base.Add(held.RetryLateThreshold + time.Nanosecond)
		clk.AwaitArmedAt(t, "late wake includes all eight admission waiters", lateAt)
		clk.Set(base.Add(41 * time.Second))
		clk.AwaitArmedAt(t, "held lease renewed again", base.Add(61*time.Second))
		clk.Set(lateAt)
		lines := testwait.Until(t, "admission-only wait emits RetryLateLine", func() ([]map[string]any, bool) {
			lines := intaketest.LinesOf(t, rig.Logs, held.RetryLateLine)
			return lines, len(lines) != 0
		})
		require.Equal(t, float64(held.ConcurrentTriesPerRoute), lines[0]["waiting"])
		require.Len(t, processor.HeldTimerForTest(p.Processor).Waiting(delivery.GitHub), held.ConcurrentTriesPerRoute)
	}
	gate.Resume()
	testwait.Until(t, "all eight held workers publishing after admission", func() (int, bool) { n := network[delivery.GitHub].count(); return n, n == held.ConcurrentTriesPerRoute })
	mu.Lock()
	got, times := slices.Clone(admitted), slices.Clone(admittedAt)
	mu.Unlock()
	require.Len(t, got, held.ConcurrentTriesPerRoute)
	require.Equal(t, "github."+bus.SenderToken(ids[0]), got[0], "large oldest-due record must precede smaller later records")
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "github." + bus.SenderToken(id)
	}
	require.Equal(t, want, got, "actual admission must be oldest-due-first")
	if !late {
		for i, at := range times {
			require.LessOrEqual(t, at.Sub(due[ids[i]]), time.Minute)
		}
	}
	require.Zero(t, gate.Active(), "all eight publishers must have released materialization")
	require.Equal(t, admission.IncomingGitHubLimit, incoming.count(), "incoming load ended before held admission")
	require.Equal(t, admission.IncomingGitHubLimit+1, rig.Durable(t, delivery.GitHub).NumAckPending)
	network[delivery.GitHub].open()
	incoming.open()
	awaitAcknowledged(t, rig)
	testwait.Until(t, "admitted held records deleted", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == 0 })
	awaitObjects(t, rig, 0)
}
