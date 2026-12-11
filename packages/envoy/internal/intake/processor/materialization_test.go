//go:build unix

package processor_test

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The barriers hold actual raw bodies and mapped envelopes, not a submitted-work
// counter. Each row owns its barriers and runs to completion before the next row.
// Retry leader reads use held materialization admission (GitHub 2, Slack 4
// inside eight attempt workers per route), NOT the 16-read refresh limiter.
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

// Only the serving runRoute refresher's direct Sleep is permit-driven. All
// lease, retry, request, dispatcher and late-report clock operations retain the
// original fake clock. Checking the caller as well as the interval prevents a
// future thirty-second duty from silently inheriting this test's faster cadence.
// The cadence creates load; it is not evidence for a production timing target.
type materializationRefreshClock struct {
	*clocktest.Fake
	permits chan struct{}
	waits   atomic.Int64
}

func newMaterializationRefreshClock(fake *clocktest.Fake) *materializationRefreshClock {
	return &materializationRefreshClock{Fake: fake, permits: make(chan struct{}, 2)}
}

func (c *materializationRefreshClock) Sleep(ctx context.Context, delay time.Duration) error {
	pc, _, _, ok := runtime.Caller(1)
	if ok && delay >= 0 && delay <= time.Minute/2 {
		fn := runtime.FuncForPC(pc)
		if fn != nil && strings.Contains(fn.Name(), "held.(*Timer).runRoute.func") {
			c.waits.Add(1)
			select {
			case <-c.permits:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return c.Fake.Sleep(ctx, delay)
}

type materializationRefreshLoad struct {
	proxy                   *testnats.Proxy
	clock                   *materializationRefreshClock
	keys                    map[string]bool
	mu                      sync.Mutex
	active, peak, completed [2]int
	stop, done              chan struct{}
	closeOnce               sync.Once
}

func newMaterializationRefreshLoad(t *testing.T, rig *proctest.Rig, p *proctest.Processor, proxy *testnats.Proxy, clk *materializationRefreshClock) *materializationRefreshLoad {
	t.Helper()
	load := &materializationRefreshLoad{proxy: proxy, clock: clk, keys: map[string]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	for _, route := range delivery.Routes() {
		for i := range 4 * held.RefreshReadsPerRoute {
			id := fmt.Sprintf("refresh-background-%s-%03d", route, i)
			body := []byte(`{"future":true}`)
			holdMaterialization(t, rig, p, route, id, body, clk.Now().Add(24*time.Hour))
			load.keys[held.Key(intaketest.Identity(t, route, id, intaketest.Delivery(route, id, body).Digest))] = true
		}
	}
	return load
}

func (load *materializationRefreshLoad) start(t *testing.T) {
	t.Helper()
	testwait.Until(t, "both serving refreshers finished their initial scan", func() (int64, bool) {
		n := load.clock.waits.Load()
		return n, n >= 2
	})
	type heldRequest struct {
		key   string
		lane  int
		gate  *testnats.Withheld
		since time.Time
	}
	requests := make([]heldRequest, 0, len(load.keys))
	subject := "$JS.API.STREAM.MSG.GET.KV_" + bus.IntakeHeldBucket
	for key := range load.keys {
		lane := 0
		if strings.HasPrefix(key, "slack.") {
			lane = 1
		}
		requests = append(requests, heldRequest{key: key, lane: lane, gate: load.proxy.Withhold(subject, "$KV."+bus.IntakeHeldBucket+"."+key+`"`)})
	}
	go func() {
		defer close(load.done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		defer func() {
			for _, request := range requests {
				request.gate.Release()
			}
		}()
		for {
			for range 2 {
				select {
				case load.clock.permits <- struct{}{}:
				default:
				}
			}
			select {
			case <-load.stop:
				return
			case now := <-tick.C:
				load.mu.Lock()
				for i := range requests {
					request := &requests[i]
					if request.since.IsZero() {
						select {
						case <-request.gate.Held():
							request.since = now
							load.active[request.lane]++
							load.peak[request.lane] = max(load.peak[request.lane], load.active[request.lane])
						default:
						}
					}
					// Every request completes after a bounded 100 ms dwell,
					// well inside the real client's ten-second request limit.
					// Arm its next gate before releasing this one: no pass
					// can escape the background-key pacing between gates.
					if !request.since.IsZero() && now.Sub(request.since) >= 100*time.Millisecond {
						next := load.proxy.Withhold(subject, "$KV."+bus.IntakeHeldBucket+"."+request.key+`"`)
						request.gate.Release()
						request.gate, request.since = next, time.Time{}
						load.active[request.lane]--
						load.completed[request.lane]++
					}
				}
				load.mu.Unlock()
			}
		}
	}()
	t.Cleanup(load.close)
	load.check(t)
}

func (load *materializationRefreshLoad) check(t *testing.T) {
	t.Helper()
	testwait.Until(t, "both real serving refresh pools are full", func() ([2]int, bool) {
		load.mu.Lock()
		defer load.mu.Unlock()
		return load.active, load.active == [2]int{held.RefreshReadsPerRoute, held.RefreshReadsPerRoute}
	})
	load.mu.Lock()
	defer load.mu.Unlock()
	for lane, route := range delivery.Routes() {
		require.Equal(t, held.RefreshReadsPerRoute, load.peak[lane], "%s refresh occupancy must reach and never exceed its declared limit", route)
	}
}

func (load *materializationRefreshLoad) finish(t *testing.T) {
	t.Helper()
	load.check(t)
	load.close()
	load.mu.Lock()
	defer load.mu.Unlock()
	for lane, route := range delivery.Routes() {
		require.Positive(t, load.completed[lane], "%s refresh work must complete while materialization progresses", route)
		t.Logf("route=%s refresh peak=%d declared=%d completed=%d serving refresher waits=%d", route, load.peak[lane], held.RefreshReadsPerRoute, load.completed[lane], load.clock.waits.Load())
	}
}

func (load *materializationRefreshLoad) foregroundCount(t *testing.T, rig *proctest.Rig) int {
	t.Helper()
	n := 0
	for _, key := range rig.HeldKeys(t) {
		if !load.keys[key] {
			n++
		}
	}
	return n
}

func (load *materializationRefreshLoad) close() {
	load.closeOnce.Do(func() {
		close(load.stop)
		<-load.done
	})
}

func (load *materializationRefreshLoad) records(t *testing.T, rig *proctest.Rig) ([]held.Record, error) {
	t.Helper()
	// An admin reader is not a refresh worker. Read the same real bucket on
	// the driver's independent client so that the refresh-only proxy count
	// cannot include the listing's own background-key leader requests.
	client, err := bus.Connect([]string{rig.URL}, bus.WithStreamMessageReads())
	if err != nil {
		return nil, err
	}
	defer client.Close()
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return nil, err
	}
	store, err := held.Open(kv, load.clock.Fake)
	if err != nil {
		return nil, err
	}
	records, err := store.List(t.Context())
	return slices.DeleteFunc(records, func(record held.Record) bool {
		key := held.Key(intaketest.Identity(t, record.Delivery.Route, record.Delivery.SenderID, record.Delivery.Digest))
		return load.keys[key]
	}), err
}

func materializationContention(t *testing.T, maximum bool, busy delivery.Route) {
	rig := proctest.NewRig(t, intaketest.BodiesLimit(512<<20), intaketest.PendingBodiesLimit(256<<20),
		intaketest.HeldLimit(64<<20), intaketest.DeliveriesLimit(64<<20), intaketest.AckWait(5*time.Second),
		intaketest.Unacknowledged(delivery.GitHub, admission.IncomingGitHubLimit+1),
		intaketest.Unacknowledged(delivery.Slack, admission.IncomingSlackLimit+1))
	clk := clocktest.New(time.Now().UTC())
	refreshClock := newMaterializationRefreshClock(clk)
	proxy := testnats.StartProxy(t, rig.URL)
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
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: refreshClock, URL: proxy.URL(), Publisher: func(under processor.Publisher) processor.Publisher {
		return materializationNetwork{under, network}
	}})
	refresh := newMaterializationRefreshLoad(t, rig, p, proxy, refreshClock)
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
	refresh.start(t)
	defer refresh.finish(t)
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
	refresh.check(t)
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
	refresh.check(t)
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
	refresh.check(t)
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
	testwait.Until(t, "old held records drained", func() (int, bool) { n := refresh.foregroundCount(t, rig); return n, n == 0 })
	sameID := "held-same-route-free-" + string(busy)
	due := clk.Now()
	holdMaterialization(t, rig, p, busy, sameID, materializationBody(t, busy, sameID, delivery.InlineLimit), due)
	testwait.Until(t, "same-route held work admitted under sustained incoming load", func() (bool, bool) {
		ok := reads[materializationPoint{busy, admission.Held}].visited(sameID)
		return ok, ok
	})
	require.LessOrEqual(t, clk.Now().Sub(due), time.Minute)
	require.Equal(t, limiter.Gate(busy, admission.Incoming).Limit(), mapped[materializationPoint{busy, admission.Incoming}].count())
	refresh.check(t)
	mapped[materializationPoint{busy, admission.Incoming}].open()
	awaitAcknowledged(t, rig)
	testwait.Until(t, "every held body processed", func() (int, bool) { n := refresh.foregroundCount(t, rig); return n, n == 0 })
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
	refreshClock := newMaterializationRefreshClock(clk)
	proxy := testnats.StartProxy(t, rig.URL)
	incoming := newMaterializationLatch()
	network := map[delivery.Route]*materializationLatch{delivery.GitHub: newMaterializationLatch(), delivery.Slack: newMaterializationLatch()}
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: refreshClock, URL: proxy.URL(), Publisher: func(under processor.Publisher) processor.Publisher { return materializationNetwork{under, network} }})
	refresh := newMaterializationRefreshLoad(t, rig, p, proxy, refreshClock)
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
	refresh.start(t)
	defer refresh.finish(t)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	for i := range admission.IncomingGitHubLimit + 2 {
		id := fmt.Sprintf("incoming-blocked-%d", i)
		sendMaterialization(t, at, delivery.GitHub, id, materializationBody(t, delivery.GitHub, id, delivery.InlineLimit))
	}
	testwait.Until(t, "incoming GitHub stays saturated", func() (int, bool) { n := incoming.count(); return n, n == admission.IncomingGitHubLimit })
	testwait.Until(t, "all eight route workers blocked at admission", func() (int, bool) { n := gate.Waiting(); return n, n == held.ConcurrentTriesPerRoute })
	refresh.check(t)
	blockedAt := clk.Now()
	clk.Set(blockedAt.Add(bus.RequestTimeout + 5*time.Second))
	require.Less(t, clk.Now().Sub(base), time.Minute)
	require.Len(t, processor.HeldTimerForTest(p.Processor).Waiting(delivery.GitHub), held.ConcurrentTriesPerRoute)
	require.Equal(t, int64(clk.Now().Sub(base)/time.Second), intaketest.Count(p.Metrics, held.RetryLagMetric, map[string]string{"route": "github"}))
	records, err := refresh.records(t, rig)
	require.NoError(t, err)
	require.Len(t, records, held.ConcurrentTriesPerRoute)
	for _, r := range records {
		require.Zero(t, r.Tries)
		require.Equal(t, due[r.Delivery.SenderID], r.NextTry)
	}
	require.Empty(t, intaketest.LinesOf(t, rig.Logs, "intake held try"), "attempt logging began before admission")
	require.Zero(t, gate.Active())
	refresh.check(t)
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
	refresh.check(t)
	require.Equal(t, admission.IncomingGitHubLimit+1, rig.Durable(t, delivery.GitHub).NumAckPending)
	network[delivery.GitHub].open()
	incoming.open()
	awaitAcknowledged(t, rig)
	testwait.Until(t, "admitted held records deleted", func() (int, bool) { n := refresh.foregroundCount(t, rig); return n, n == 0 })
	awaitObjects(t, rig, 0)
}

// Ordered admission is not an actual start. Hold the oldest leader read on the
// wire while younger admitted workers are otherwise free to read/map, then
// inspect the real post-prepare try log and the actual materialization hooks.
func TestHeldDueStartsStayOrderedBehindAPausedOldestLeaderReply(t *testing.T) {
	for _, route := range delivery.Routes() {
		t.Run(string(route), func(t *testing.T) {
			rig := proctest.NewRig(t, intaketest.HeldLimit(32<<20))
			clk := clocktest.New(time.Now().UTC())
			refreshClock := newMaterializationRefreshClock(clk)
			proxy := testnats.StartProxy(t, rig.URL)
			p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: refreshClock, URL: proxy.URL()})
			refresh := newMaterializationRefreshLoad(t, rig, p, proxy, refreshClock)
			limiter := processor.MaterializationAdmissionForTest(p.Processor)
			gate := limiter.Gate(route, admission.Held)
			gate.Pause()
			reads, mapped := newMaterializationLatch(), newMaterializationLatch()
			started := make(chan string, held.ConcurrentTriesPerRoute)
			processor.SetMaterializationHooksForTest(p.Processor,
				func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
					if stage == admission.Held {
						started <- d.SenderID
						reads.pass(ctx, d.SenderID)
					}
				},
				func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
					if stage == admission.Held {
						mapped.pass(ctx, d.SenderID)
					}
				})
			var ids []string
			base := clk.Now()
			for i := range held.ConcurrentTriesPerRoute {
				id := fmt.Sprintf("held-order-%s-%02d", route, i)
				ids = append(ids, id)
				holdMaterialization(t, rig, p, route, id, materializationBody(t, route, id, delivery.InlineLimit), base.Add(time.Duration(i)*time.Millisecond))
			}
			clk.Set(base.Add(time.Second))
			runMaterializationProcessor(t, p)
			refresh.start(t)
			defer refresh.finish(t)
			testwait.Until(t, "all ordered claims wait at admission", func() (int, bool) {
				n := gate.Waiting()
				return n, n == held.ConcurrentTriesPerRoute
			})
			oldest := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket,
				"$KV."+bus.IntakeHeldBucket+"."+string(route)+"."+bus.SenderToken(ids[0])+`"`)
			defer oldest.Release()
			gate.Resume()
			testwait.Receive(t, "oldest due leader request outstanding", oldest.Held())
			// The pause is finite, not a permanent network outage. A younger
			// start is a positive event at a real body-read hook; admission
			// order alone cannot make this assertion pass.
			observe := time.NewTimer(100 * time.Millisecond)
			select {
			case id := <-started:
				observe.Stop()
				t.Errorf("actual due-start order violated: %s reached real reading/mapping before oldest %s's held leader reply was released", id, ids[0])
			case <-observe.C:
			}
			oldest.Release()
			testwait.Until(t, "real held reading reaches admission limit", func() (int, bool) {
				n := reads.count()
				return n, n == gate.Limit()
			})
			refresh.check(t)
			reads.open()
			testwait.Until(t, "real held mapping reaches admission limit", func() (int, bool) {
				n := mapped.count()
				return n, n == gate.Limit()
			})
			refresh.check(t)
			mapped.open()
			awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed}, held.ConcurrentTriesPerRoute)
			var actual []string
			for _, line := range intaketest.LinesOf(t, rig.Logs, "intake held try") {
				if line["route"] == string(route) {
					actual = append(actual, line["delivery"].(string))
				}
			}
			t.Logf("route=%s actual post-leader-read start sequence=%v", route, actual)
			require.Equal(t, ids, actual, "actual post-leader-read starts, not gate admission, must preserve exact due order")
			require.LessOrEqual(t, clk.Now().Sub(base), time.Minute)
			require.Equal(t, gate.Limit(), gate.Peak())
			require.Zero(t, refresh.foregroundCount(t, rig))
		})
	}
}
