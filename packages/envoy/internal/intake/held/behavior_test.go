//go:build unix

package held_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/stretchr/testify/require"
)

func openHeld(t *testing.T, rig *proctest.Rig, clk *clocktest.Fake) *held.Store {
	t.Helper()
	kv, err := bus.OpenKeyValue(t.Context(), rig.Conn, rig.JS, bus.IntakeHeldBucket)
	require.NoError(t, err)
	s, err := held.Open(kv, clk)
	require.NoError(t, err)
	return s
}

func timerFor(t *testing.T, rig *proctest.Rig, store *held.Store, clk *clocktest.Fake, publish func(context.Context, delivery.Delivery) error) *held.Timer {
	t.Helper()
	timer, _ := timerWithMetrics(t, rig, store, clk, publish)
	return timer
}

func timerWithMetrics(t *testing.T, rig *proctest.Rig, store *held.Store, clk *clocktest.Fake, publish func(context.Context, delivery.Delivery) error) (*held.Timer, *metrics.Registry) {
	t.Helper()
	client, err := bus.Connect([]string{rig.URL}, bus.WithStreamMessageReads())
	require.NoError(t, err)
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeStateBucket)
	require.NoError(t, err)
	l, err := lease.New(lease.Config{State: kv.Legacy(), Name: held.LeaseName, Holder: t.Name(), Term: held.LeaseTerm, Clock: clk})
	require.NoError(t, err)
	reg := metrics.New()
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Publish: publish, Logger: slog.New(slog.NewJSONHandler(rig.Logs, nil)), Metrics: reg})
	require.NoError(t, err)
	return timer, reg
}

// grantedRig uses the rendered processor grant, including its lack of direct
// gets on the held bucket. Administrative setup never uses this connection.
type grantedRig struct {
	*heldRig
	server       *testnats.Granted
	public, seed string
	grant        natsgrant.Permissions
}

func newGrantedRig(t *testing.T) *grantedRig {
	t.Helper()
	seed, public := testnats.User(t)
	grant := natsgrant.IntakeProcessor()
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: renderGrant(grant)})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	intaketest.MakeStores(t, admin, intaketest.AckWait(time.Second))
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: 7 * 24 * time.Hour})
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.github.>", "notifications.slack.>"}, Storage: nats.FileStorage, Duplicates: contracts.DeliveryDuplicateWindow})
	require.NoError(t, err)
	rig := &proctest.Rig{Rig: &intaketest.Rig{URL: server.AdminURL, Conn: admin, JS: js, Logs: &logtest.Buffer{}}, CI: &proctest.CIRecords{}}
	h := &heldRig{Rig: rig, receiver: rig.StartReceiver(t, intaketest.ReceiverSetup{})}
	return &grantedRig{heldRig: h, server: server, public: public, seed: seed, grant: grant}
}

func renderGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{Publish: testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny}, Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny}}
}

func (r *grantedRig) newProcessor(t *testing.T, uri string, clk *clocktest.Fake, publisher func(processor.Publisher) processor.Publisher) (*processor.Processor, *bus.Client, *metrics.Registry) {
	t.Helper()
	c, err := bus.Connect([]string{uri}, bus.WithStreamMessageReads(), bus.WithInboxPrefix(bus.IntakeProcessorInbox), bus.WithName(t.Name()), bus.WithEnvironment(func(key string) (string, bool) { return r.seed, key == "NATS_NKEY_SEED" }), bus.WithLogger(slog.New(slog.NewJSONHandler(r.Logs, nil))))
	require.NoError(t, err)
	t.Cleanup(c.Close)
	var pub processor.Publisher = c
	if publisher != nil {
		pub = publisher(pub)
	}
	registry := metrics.New()
	p, err := processor.New(processor.Config{Bus: c, Publisher: pub, CI: r.CI, Holder: t.Name(), Clock: clk, Metrics: registry, Logger: logging.NewWithWriter(t.Name(), r.Logs)})
	require.NoError(t, err)
	return p, c, registry
}

func (r *grantedRig) running(t *testing.T, uri string, clk *clocktest.Fake, publisher func(processor.Publisher) processor.Publisher) (*processor.Processor, *bus.Client, *metrics.Registry, context.CancelFunc, <-chan error) {
	t.Helper()
	p, c, registry := r.newProcessor(t, uri, clk, publisher)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			c.Close()
			require.NoError(t, testwait.Receive(t, "processor stopped", done))
		})
	}
	t.Cleanup(stop)
	return p, c, registry, stop, done
}

func TestAHoldOfALiveRecordWritesNothingAndIsAcknowledged(t *testing.T) {
	t.Parallel()
	rig := newGrantedRig(t)
	const id = "live-copy"
	body := intaketest.GitHubFixture(t, heldFixture)
	store := openHeld(t, rig.Rig, clocktest.New(time.Now()))
	d := intaketest.Delivery(delivery.GitHub, id, body)
	d.Event = heldEvent
	written, err := store.Hold(t.Context(), d, "original")
	require.NoError(t, err)
	require.True(t, written)
	before := rig.revision(t, id)
	rig.send(t, id, body)
	_, _, registry, _, _ := rig.running(t, rig.server.URL(), clocktest.New(time.Now()), refused)
	rig.awaitHeld(t, 1)
	testwait.Until(t, "the copy of the live record counted held", func() (int64, bool) {
		n := intaketest.Count(registry, processor.ProcessedMetric, map[string]string{"outcome": processor.Held})
		return n, n == 1
	})
	require.Equal(t, before, rig.revision(t, id), "a live hold was written again")
}

func TestAHoldOfADeletedRecordWritesItAgain(t *testing.T) {
	t.Parallel()
	rig := newGrantedRig(t)
	const id = "deleted-copy"
	store := openHeld(t, rig.Rig, clocktest.New(time.Now()))
	body := intaketest.GitHubFixture(t, heldFixture)
	d := intaketest.Delivery(delivery.GitHub, id, body)
	_, err := store.Hold(t.Context(), d, "old")
	require.NoError(t, err)
	before := rig.revision(t, id)
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	require.NoError(t, kv.Delete(held.Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest))))
	rig.send(t, id, body)
	rig.running(t, rig.server.URL(), clocktest.New(time.Now()), refused)
	testwait.Until(t, "the deleted record's delivery acknowledged", func() (uint64, bool) {
		n := rig.Stored(t)
		return n, n == 0
	})
	require.Len(t, rig.records(t), 1, "the deleted hold was mistaken for a live one")
	require.Greater(t, rig.revision(t, id), before, "the deleted hold was mistaken for a live one")
	require.Equal(t, body, rig.records(t)[0].Delivery.Body)
}

func TestADeliveryRefusedForGoodIsHeldBeforeItsAcknowledgement(t *testing.T) {
	for _, kind := range []string{"too large", "invalid subject", "denied subject"} {
		t.Run(kind, func(t *testing.T) {
			rig := newGrantedRig(t)
			id := "refusal-" + strings.ReplaceAll(kind, " ", "-")
			body := intaketest.GitHubFixture(t, heldFixture)
			if kind == "denied subject" {
				// A real grant denial, not a double returning ErrPublishDenied.
				rig.grant.PublishDeny = append(rig.grant.PublishDeny, "notifications.github.>")
				rig.server.Regrant(t, testnats.GrantedUser{Public: rig.public, Grant: renderGrant(rig.grant)})
			}
			rig.send(t, id, body)
			proxy := testnats.StartProxy(t, rig.server.URL())
			write := proxy.Withhold("$KV."+bus.IntakeHeldBucket+".github."+bus.SenderToken(id), "")
			defer write.Release()
			var repaired atomic.Bool
			publisher := func(under processor.Publisher) processor.Publisher {
				return publisherFunc(func(ctx context.Context, item contracts.Envelope, done func(string, bool, bool)) error {
					if repaired.Load() || kind == "denied subject" {
						return under.PublishEachWithin(ctx, item, done)
					}
					if kind == "too large" {
						return bus.ErrTooLarge
					}
					return bus.ErrInvalidSubject
				})
			}
			clk := clocktest.New(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
			_, client, _, cancel, _ := rig.running(t, proxy.URL(), clk, publisher)
			testwait.Receive(t, "held write reached proxy", write.Held())
			require.Equal(t, uint64(1), rig.Stored(t), "delivery acknowledged before the held write reached NATS")
			require.Empty(t, rig.HeldKeys(t))
			proxy.FreezeServerReplies()
			write.Release()
			testwait.Until(t, "held record committed while its answer is withheld", func() (int, bool) { n := len(rig.HeldKeys(t)); return n, n == 1 })
			require.Equal(t, uint64(1), rig.Stored(t), "delivery acknowledged before the held bucket answered")
			cancel()
			client.Close()
			proxy.Restore()
			// The committed record survives the killed process. The redelivery writes nothing.
			before := rig.revision(t, id)
			beforeLogs := rig.Logs.String()
			_, _, registry, stop2, _ := rig.running(t, rig.server.URL(), clk, publisher)
			rig.awaitHeld(t, 1)
			testwait.Until(t, "the redelivered copy counted held", func() (int64, bool) {
				n := intaketest.Count(registry, processor.ProcessedMetric, map[string]string{"outcome": processor.Held})
				return n, n == 1
			})
			require.Equal(t, before, rig.revision(t, id))
			require.NotEmpty(t, rig.records(t)[0].Reason)
			afterLogs := strings.TrimPrefix(rig.Logs.String(), beforeLogs)
			require.Contains(t, afterLogs, `"msg":"github publish refused"`, "processor log must record the publish refusal")
			require.Contains(t, afterLogs, id, "processor refusal log must name the delivery sender id")
			require.Equal(t, int64(1), intaketest.Count(registry, held.HeldMetric, map[string]string{"route": "github"}))
			stop2()
			repaired.Store(true)
			if kind == "denied subject" {
				rig.grant.PublishDeny = nil
				rig.server.Regrant(t, testnats.GrantedUser{Public: rig.public, Grant: renderGrant(rig.grant)})
			}
			// Keep the same granted URL, seed, publisher wrapper and shared clock across repair.
			clk.Advance(rig.records(t)[0].NextTry.Sub(clk.Now()) + 2*held.LeaseTerm)
			repairedProcessor, _, _ := rig.newProcessor(t, rig.server.URL(), clk, publisher)
			report, err := repairedProcessor.TryHeld(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, report.Published)
			require.Empty(t, rig.HeldKeys(t))
			require.NotEmpty(t, rig.Published(t))
		})
	}
}

type publisherFunc func(context.Context, contracts.Envelope, func(string, bool, bool)) error

func (f publisherFunc) PublishEachWithin(ctx context.Context, item contracts.Envelope, done func(string, bool, bool)) error {
	return f(ctx, item, done)
}

func TestTheCapOfHeldDeliveriesThenAHealthyOneIsProcessed(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	healthy := make(chan string, 8)
	publisher := func(under processor.Publisher) processor.Publisher {
		return publisherFunc(func(ctx context.Context, item contracts.Envelope, done func(string, bool, bool)) error {
			if !strings.Contains(item.SourceEventID, "healthy") {
				return bus.ErrRefused
			}
			err := under.PublishEachWithin(ctx, item, done)
			if err == nil {
				select {
				case healthy <- item.SourceEventID:
				default:
				}
			}
			return err
		})
	}
	for _, route := range delivery.Routes() {
		count := 100
		if route == delivery.GitHub {
			count = 1000
		}
		for i := range count {
			sendRoute(t, rig, route, fmt.Sprintf("refused-%s-%d", route, i))
		}
		sendRoute(t, rig, route, "healthy-"+string(route))
	}
	running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: publisher, Clock: clocktest.New(time.Now())})
	// This is the load check's five-second completion guard, not a sleep
	// used to order operations. Each route must actually publish its healthy id.
	bound, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	seen := map[string]bool{}
	for len(seen) < len(delivery.Routes()) {
		select {
		case id := <-healthy:
			seen[id] = true
		case <-bound.Done():
			t.Fatalf("a route's bound blocked its healthy delivery; published healthy ids: %v", seen)
		}
	}
	rig.awaitHeld(t, 1100)
	for _, route := range delivery.Routes() {
		require.True(t, seen["healthy-"+string(route)])
		testwait.Until(t, fmt.Sprintf("the healthy %s delivery counted processed", route), func() (int64, bool) {
			n := intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed})
			return n, n == 1
		})
	}
}

func sendRoute(t *testing.T, rig *heldRig, route delivery.Route, id string) {
	t.Helper()
	if route == delivery.GitHub {
		rig.send(t, id, intaketest.GitHubFixture(t, heldFixture))
		return
	}
	body := []byte(fmt.Sprintf(`{"type":"event_callback","event_id":%q,"event":{"type":"app_mention","text":"hello","channel":"C1","user":"U1","ts":"1"}}`, id))
	require.Equal(t, 200, intaketest.Send(t, intaketest.SlackRequest(t, rig.receiver.URL(t, route), body, time.Now())))
}

func TestTheTimerReadsEachHeldRecordFromTheLeader(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	clk := clocktest.New(time.Now())
	store := openHeld(t, rig.Rig, clk)
	for _, route := range delivery.Routes() {
		_, err := store.Hold(t.Context(), intaketest.Delivery(route, string(route), nil), "refused")
		require.NoError(t, err)
	}
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	_, err = kv.Put(bus.IntakeHeldFenceKey, []byte("not a record"))
	require.NoError(t, err)
	calls, err := rig.Conn.SubscribeSync("$JS.API.>")
	require.NoError(t, err)
	defer calls.Unsubscribe()
	var publishedMu sync.Mutex
	published := map[delivery.Route]int{}
	timer := timerFor(t, rig.Rig, store, clk, func(_ context.Context, d delivery.Delivery) error {
		publishedMu.Lock()
		published[d.Route]++
		publishedMu.Unlock()
		require.Equal(t, string(d.Route), d.SenderID, "the publisher received a different durable record")
		return bus.ErrRefused
	})
	for range 2 {
		clear(published)
		report, err := timer.Pass(t.Context())
		require.NoError(t, err)
		require.NoError(t, rig.Conn.Flush())
		scanned := map[string]int{}
		read := map[string]int{}
		pending, _, err := calls.Pending()
		require.NoError(t, err)
		for range pending {
			msg, err := calls.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			if strings.Contains(msg.Subject, "DIRECT.GET") {
				t.Fatalf("direct get: %s", msg.Subject)
			}
			if msg.Subject == "$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket {
				var request struct {
					Subject string `json:"last_by_subj"`
					Filter  string `json:"next_by_subj"`
				}
				require.NoError(t, json.Unmarshal(msg.Data, &request))
				if request.Filter != "" {
					require.Empty(t, request.Subject, "a scan read names the route's keys, not one key")
					require.Contains(t, []string{"$KV." + bus.IntakeHeldBucket + ".github.>", "$KV." + bus.IntakeHeldBucket + ".slack.>"}, request.Filter,
						"every scan read names one route's keys, never the reclaim fence")
					scanned[request.Filter]++
					continue
				}
				require.Contains(t, []string{
					"$KV." + bus.IntakeHeldBucket + ".github." + bus.SenderToken(string(delivery.GitHub)),
					"$KV." + bus.IntakeHeldBucket + ".slack." + bus.SenderToken(string(delivery.Slack)),
				}, request.Subject, "every get names exactly one held record, never the reclaim fence")
				read[request.Subject]++
			}
			if msg.Subject == "$JS.API.STREAM.INFO.KV_"+bus.IntakeHeldBucket && strings.Contains(string(msg.Data), "subjects_filter") {
				t.Fatalf("the timer listed the held bucket's subjects: %s", msg.Data)
			}
			require.NotContains(t, msg.Subject, "CONSUMER.CREATE.KV_"+bus.IntakeHeldBucket)
			require.NotContains(t, msg.Subject, "CONSUMER.CREATE.KV_"+bus.IntakeStateBucket)
		}
		actualTries := 0
		for _, route := range delivery.Routes() {
			require.Positive(t, scanned["$KV."+bus.IntakeHeldBucket+"."+string(route)+".>"], "the scan reads each route from the leader")
			subject := "$KV." + bus.IntakeHeldBucket + "." + string(route) + "." + bus.SenderToken(string(route))
			require.Equal(t, published[route], read[subject], "a fresh leader read of the record before each actual publication, and none by the scan")
			actualTries += published[route]
		}
		require.Equal(t, actualTries, report.Tried)
		clk.Advance(time.Minute)
	}
}

func TestARepairedHeldRecordWaitsBehindNoUnrepairedOne(t *testing.T) {
	t.Run("each route and record has its own next try", func(t *testing.T) {
		rig := newHeldRig(t)
		clk := clocktest.New(time.Now())
		store := openHeld(t, rig.Rig, clk)
		var mu sync.Mutex
		var tried []string
		repaired := map[string]bool{}
		timer := timerFor(t, rig.Rig, store, clk, func(_ context.Context, d delivery.Delivery) error {
			mu.Lock()
			defer mu.Unlock()
			tried = append(tried, d.SenderID)
			if repaired[d.SenderID] {
				return nil
			}
			return bus.ErrRefused
		})
		for _, route := range delivery.Routes() {
			n := 100
			if route == delivery.GitHub {
				n = 1000
			}
			for i := range n {
				_, err := store.Hold(t.Context(), intaketest.Delivery(route, fmt.Sprintf("%s-%04d", route, i), nil), "refused")
				require.NoError(t, err)
				clk.Advance(time.Nanosecond)
			}
		}
		clk.Advance(held.Backoff(0))
		first, err := timer.Pass(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1100, first.Tried)
		for _, route := range delivery.Routes() {
			var got, want []string
			for _, id := range tried {
				if strings.HasPrefix(id, string(route)+"-") {
					got = append(got, id)
				}
			}
			n := 100
			if route == delivery.GitHub {
				n = 1000
			}
			for i := range n {
				want = append(want, fmt.Sprintf("%s-%04d", route, i))
			}
			require.Equal(t, want, got, "the route did not try records in next-try order")
		}
		repaired["github-0999"], repaired["slack-0099"] = true, true
		records, err := store.List(t.Context())
		require.NoError(t, err)
		clk.Set(records[0].NextTry)
		report, err := timer.Pass(t.Context())
		require.NoError(t, err)
		require.Equal(t, 2, report.Published)
		require.Equal(t, 1100, report.Tried)
		require.Len(t, tried, 2200)
	})
	t.Run("another process's record", func(t *testing.T) {
		rig := newHeldRig(t)
		clk := clocktest.New(time.Now())
		store := openHeld(t, rig.Rig, clk)
		timer := timerFor(t, rig.Rig, store, clk, func(context.Context, delivery.Delivery) error { return nil })
		report, err := timer.Pass(t.Context())
		require.NoError(t, err)
		require.True(t, report.Leased)
		sendRoute(t, rig, delivery.Slack, "from-another-process")
		other := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "another-process", Publisher: refused, Clock: clk})
		rig.awaitHeld(t, 1)
		other.Kill(t)
		records := rig.records(t)
		clk.Advance(time.Minute)
		report, err = timer.Pass(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, report.Published)
		require.WithinDuration(t, records[0].NextTry, clk.Now(), time.Minute)
	})
	t.Run("one slow route does not hold the other", func(t *testing.T) {
		rig := newHeldRig(t)
		clk := clocktest.New(time.Now())
		store := openHeld(t, rig.Rig, clk)
		for _, route := range delivery.Routes() {
			_, err := store.Hold(t.Context(), intaketest.Delivery(route, string(route), nil), "refused")
			require.NoError(t, err)
		}
		blocked, slack, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		timer := timerFor(t, rig.Rig, store, clk, func(ctx context.Context, d delivery.Delivery) error {
			if d.Route == delivery.Slack {
				close(slack)
				return nil
			}
			close(blocked)
			select {
			case <-release:
				return bus.ErrRefused
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		clk.Advance(held.Backoff(0))
		done := make(chan error, 1)
		go func() { _, err := timer.Pass(t.Context()); done <- err }()
		testwait.Receive(t, "GitHub try blocked", blocked)
		testwait.Receive(t, "Slack published while GitHub is blocked", slack)
		close(release)
		require.NoError(t, testwait.Receive(t, "held pass stopped", done))
	})
	t.Run("another process's record while same-route attempts are running", func(t *testing.T) {
		rig := newHeldRig(t)
		clk := clocktest.New(time.Now().UTC())
		store := openHeld(t, rig.Rig, clk)
		for i := range 2 * held.ConcurrentTriesPerRoute {
			_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, fmt.Sprintf("slow-%02d", i), nil), "refused")
			require.NoError(t, err)
		}
		started := make(chan struct{}, 2*held.ConcurrentTriesPerRoute)
		published := make(chan time.Time, 1)
		var active, peak atomic.Int64
		timer := timerFor(t, rig.Rig, store, clk, func(ctx context.Context, d delivery.Delivery) error {
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			if d.SenderID == "healthy-during-slow-tries" {
				published <- clk.Now()
				return nil
			}
			select {
			case started <- struct{}{}:
			default:
			}
			// Every attempt has a finite nine-second delay. A serial pass
			// over the initial set lasts longer than the discovery bound.
			if err := clk.Sleep(ctx, 9*time.Second); err != nil {
				return err
			}
			return bus.ErrRefused
		})
		clk.Advance(held.Backoff(0))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- timer.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, testwait.Receive(t, "running timer stopped", done))
		}()
		testwait.Receive(t, "a slow GitHub attempt started", started)
		require.Positive(t, active.Load())

		// This is a different processor and store handle, not the holder's
		// local wake channel. Its new record must be found by a complete read.
		sendRoute(t, rig, delivery.GitHub, "healthy-during-slow-tries")
		other := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "holding-during-slow-tries", Publisher: refused, Clock: clk})
		rig.awaitHeld(t, 2*held.ConcurrentTriesPerRoute+1)
		other.Kill(t)
		var due time.Time
		for _, r := range rig.records(t) {
			if r.Delivery.SenderID == "healthy-during-slow-tries" {
				due = r.NextTry
			}
		}
		require.False(t, due.IsZero())
		deadline := due.Add(time.Minute)
		var triedAt time.Time
		for clk.Now().Before(deadline) {
			select {
			case triedAt = <-published:
			default:
			}
			if !triedAt.IsZero() {
				break
			}
			before := clk.Arms()
			_, moved := clk.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return time.Time{}, false
				}
				if armed[0].After(deadline) {
					return deadline, true
				}
				return armed[0], true
			})
			require.True(t, moved, "the timer has neither work nor a scheduled wake")
			if !clk.Now().Before(deadline) {
				break
			}
			// Service each fired publication, refresh or renewal before
			// moving again; a jump over a renewal would test lease expiry.
			testwait.Until(t, "the fired timer continued", func() (int, bool) {
				select {
				case triedAt = <-published:
				default:
				}
				return clk.Arms(), !triedAt.IsZero() || clk.Arms() > before
			})
		}
		if triedAt.IsZero() {
			select {
			case triedAt = <-published:
			default:
			}
		}
		require.False(t, triedAt.IsZero(), "the healthy GitHub record was not tried within one minute of its due time while same-route attempts were running")
		require.False(t, triedAt.After(deadline))
		require.LessOrEqual(t, peak.Load(), int64(held.ConcurrentTriesPerRoute), "publication concurrency was not bounded")
		t.Logf("healthy same-route record tried %s after due; peak running publications: %d (limit %d)", triedAt.Sub(due), peak.Load(), held.ConcurrentTriesPerRoute)
		testwait.Until(t, "healthy held record removed", func() (bool, bool) {
			for _, r := range rig.records(t) {
				if r.Delivery.SenderID == "healthy-during-slow-tries" {
					return true, false
				}
			}
			return false, true
		})
	})
}

func TestAFullHeldBucketStopsTheRouteAndDropsNothing(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, intaketest.HeldLimit(1<<10), intaketest.Unacknowledged(delivery.GitHub, 2))
	for i := range 3 {
		rig.send(t, fmt.Sprintf("full-%d", i), intaketest.GitHubFixture(t, heldFixture))
	}
	clk := clocktest.New(time.Now())
	running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refused, Clock: clk})
	testwait.Until(t, "route stopped at its full bound", func() (string, bool) {
		text := rig.Logs.String()
		return text, strings.Contains(text, "intake route stopped: held bucket full")
	})
	require.Equal(t, uint64(3), rig.Stored(t))
	require.Empty(t, rig.HeldKeys(t))
	require.Len(t, rig.errorLines(), 1)
	require.GreaterOrEqual(t, intaketest.Count(running.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeHeldBucket}), int64(2))
	rig.freeHeldBucket(t)
	clk.Advance(processor.MaxRetryBackoff)
	rig.awaitHeld(t, 3)
}

func TestAHeldRecordReadsTheSameInTheTimerAndTheAdminPortAsItWasWritten(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t)
	clk := clocktest.New(time.Now().UTC())
	store := openHeld(t, rig.Rig, clk)
	original := intaketest.Delivery(delivery.GitHub, "every field \x00\xff", []byte{0, 1, 2, 255})
	original.Attempt, original.Hook, original.Event, original.Received = "attempt", "hook", heldEvent, clk.Now()
	_, err := store.Hold(t.Context(), original, "the whole reason")
	require.NoError(t, err)
	adminReader := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
	admin, err := adminReader.HeldRecords(t.Context())
	require.NoError(t, err)
	require.Len(t, admin, 1)
	require.Equal(t, original, admin[0].Delivery)
	require.Equal(t, "the whole reason", admin[0].Reason)
	require.Zero(t, admin[0].Tries)
	require.Equal(t, clk.Now().Add(held.Backoff(0)), admin[0].NextTry)
	var read delivery.Delivery
	timer := timerFor(t, rig.Rig, store, clk, func(_ context.Context, d delivery.Delivery) error { read = d; return bus.ErrRefused })
	clk.Set(admin[0].NextTry)
	_, err = timer.Pass(t.Context())
	require.NoError(t, err)
	require.Equal(t, original, read)
	after, err := adminReader.HeldRecords(t.Context())
	require.NoError(t, err)
	require.Equal(t, original, after[0].Delivery)
	require.Equal(t, 1, after[0].Tries)
	require.Equal(t, "the whole reason", after[0].Reason)
	require.Equal(t, clk.Now().Add(held.Backoff(1)), after[0].NextTry)
	// The admin's HTTP adapter can encode the public record without decoding KV bytes.
	require.NoError(t, json.NewEncoder(io.Discard).Encode(after))
}

func TestAHeldBacklogPastTheTimersCapacityKeepsDueOrderAndReportsItsLag(t *testing.T) {
	t.Run("two backlogs past the timer's capacity", func(t *testing.T) {
		rig := newHeldRig(t)
		base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		clk := clocktest.New(base)
		store := openHeld(t, rig.Rig, clk)
		// The second process: a store of its own on a connection of its own, which the
		// timer's store hears nothing from. Only a complete read finds its writes.
		otherClient, err := bus.Connect([]string{rig.URL}, bus.WithStreamMessageReads())
		require.NoError(t, err)
		t.Cleanup(otherClient.Close)
		otherKV, err := bus.OpenKeyValue(t.Context(), otherClient.Connection(), otherClient.JS(), bus.IntakeHeldBucket)
		require.NoError(t, err)
		otherStore, err := held.Open(otherKV, clk)
		require.NoError(t, err)

		const wave = held.ConcurrentTriesPerRoute
		// 64 tries of 9 seconds on 8 workers take 72 seconds: more than the workers start in a minute.
		const backlog = 8 * wave
		due := map[string]time.Time{}
		var failing []string
		for i := range backlog {
			id := fmt.Sprintf("backlog1-%02d", i)
			due[id] = base.Add(time.Duration(i) * time.Millisecond)
			clk.Set(due[id].Add(-held.Backoff(0)))
			_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, id, nil), "refused")
			require.NoError(t, err)
			failing = append(failing, id)
		}
		// A record due in half an hour, whose next try the second process moves earlier.
		clk.Set(base)
		moved := intaketest.Delivery(delivery.GitHub, "moved-earlier", nil)
		_, err = store.Hold(t.Context(), moved, "refused")
		require.NoError(t, err)
		require.NoError(t, store.SetNextTry(t.Context(), intaketest.Identity(t, moved.Route, moved.SenderID, moved.Digest), base.Add(30*time.Minute)))
		failing = append(failing, "moved-earlier")
		// The repaired record, due after the backlog and after both of the second process's records.
		due["repaired"] = base.Add(5 * time.Second)
		clk.Set(due["repaired"].Add(-held.Backoff(0)))
		_, err = store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, "repaired", nil), "refused")
		require.NoError(t, err)

		pub := newSlowPublisher(clk, func(id string) bool { return id == "repaired" })
		timer, reg := timerWithMetrics(t, rig.Rig, store, clk, pub.publish)
		lag := func(route delivery.Route) int64 {
			return intaketest.Count(reg, held.RetryLagMetric, map[string]string{"route": string(route)})
		}
		lateLines := func() []map[string]any { return intaketest.LinesOf(t, rig.Logs, held.RetryLateLine) }
		waits := func(id string) bool {
			for _, r := range timer.Waiting(delivery.GitHub) {
				if r.Key == "github."+bus.SenderToken(id) {
					return true
				}
			}
			return false
		}
		// The admin port's reader, on a clock of its own: it arms nothing on the timer's.
		admin := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clocktest.New(base)})
		requireKept := func(what string) {
			t.Helper()
			records, err := admin.HeldRecords(t.Context())
			require.NoError(t, err)
			var listed []string
			for _, r := range records {
				listed = append(listed, r.Delivery.SenderID)
			}
			require.ElementsMatch(t, failing, listed, "%s: the admin port's list is not every record whose tries still fail", what)
			require.Len(t, rig.HeldKeys(t), len(failing), "%s: the held bucket is not every record whose tries still fail", what)
		}
		// drain lets the backlog's tries fail at once, as the records still fail but NATS no
		// longer holds each try, and moves the clock until no due record waits.
		drain := func(what string) {
			t.Helper()
			pub.hold.Store(0)
			for range 100 {
				pub.settle(t, timer)
				if pub.idle() && len(timer.Waiting(delivery.GitHub)) == 0 && lag(delivery.GitHub) == 0 {
					return
				}
				pub.step(t, time.Time{})
			}
			t.Fatalf("%s: the held queue did not drain", what)
		}

		startAt := base.Add(time.Second)
		clk.Set(startAt)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- timer.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, testwait.Receive(t, "running timer stopped", done))
		}()

		// Wave 0: backlog1-00..07 hold every worker until startAt+9s.
		clk.AwaitArmedCountAt(t, "wave 0's tries", startAt.Add(9*time.Second), wave)
		require.Equal(t, wave, pub.running(), "every worker must be busy")

		// While every worker is busy, the second process holds a record, due at base+2s, and
		// moves the waiting record's next try to base+3s.
		_, err = otherStore.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, "added-by-other", nil), "refused")
		require.NoError(t, err)
		due["added-by-other"] = startAt.Add(held.Backoff(0))
		failing = append(failing, "added-by-other")
		due["moved-earlier"] = base.Add(3 * time.Second)
		require.NoError(t, otherStore.SetNextTry(t.Context(), intaketest.Identity(t, moved.Route, moved.SenderID, moved.Digest), due["moved-earlier"]))

		// Wave 0 ends at base+10s; wave 1 holds until base+19s.
		clk.Set(base.Add(10 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 1's tries", base.Add(19*time.Second), wave)
		// A failure moved only its own next try: backlog1-00 to base+12s, backlog1-16 not at all.
		byID := map[string]held.Record{}
		for _, r := range rig.records(t) {
			byID[r.Delivery.SenderID] = r
		}
		require.Equal(t, 1, byID["backlog1-00"].Tries)
		require.Equal(t, base.Add(12*time.Second), byID["backlog1-00"].NextTry)
		require.Zero(t, byID["backlog1-16"].Tries)
		require.Equal(t, due["backlog1-16"], byID["backlog1-16"].NextTry)

		// Wave 1 ends at base+19s; wave 2 holds until base+28s. The lease renews at base+21s.
		clk.Set(base.Add(19 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 2's tries", base.Add(28*time.Second), wave)
		clk.AwaitArmedAt(t, "the first renewal", base.Add(21*time.Second))
		clk.Set(base.Add(21 * time.Second))
		clk.AwaitArmedAt(t, "the second renewal", base.Add(41*time.Second))
		clk.Set(base.Add(28 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 3's tries", base.Add(37*time.Second), wave)

		// The complete read at base+31s runs while wave 3 holds every worker until base+37s.
		clk.AwaitArmedAt(t, "the complete read during wave 3", base.Add(31*time.Second))
		clk.Set(base.Add(31 * time.Second))
		testwait.Until(t, "both of the second process's records among the waiting records while every worker is busy", func() (string, bool) {
			added, moved := waits("added-by-other"), waits("moved-earlier")
			return fmt.Sprintf("added %t, moved %t, %d tries running", added, moved, pub.running()), added && moved
		})
		require.Equal(t, wave, pub.running(), "every worker must still be busy during the read")
		require.LessOrEqual(t, clk.Now().Sub(due["added-by-other"]), time.Minute)
		require.LessOrEqual(t, clk.Now().Sub(due["moved-earlier"]), time.Minute)

		// Waves 4, 5 and 6, and the renewal at base+41s.
		clk.Set(base.Add(37 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 4's tries", base.Add(46*time.Second), wave)
		at61 := base.Add(61 * time.Second)
		before61 := 0
		for _, at := range clk.Armed() {
			if at.Equal(at61) {
				before61++
			}
		}
		clk.Set(base.Add(41 * time.Second))
		clk.AwaitArmedAt(t, "the second renewal's deadline", base.Add(101*time.Second))
		clk.AwaitArmedCountAt(t, "the third renewal", at61, before61+1)
		clk.Set(base.Add(46 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 5's tries", base.Add(55*time.Second), wave)
		clk.Set(base.Add(55 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 6's tries", base.Add(64*time.Second), wave)
		require.Empty(t, lateLines(), "a late line before the lag passed 1 minute")

		// The oldest waiting record is backlog1-56; its lag passes 1 minute 1ns after base+60.056s,
		// while every worker is busy.
		lateAt := due["backlog1-56"].Add(held.RetryLateThreshold + time.Nanosecond)
		clk.AwaitArmedAt(t, "the wake for the late line", lateAt)
		clk.Set(lateAt)
		lines := testwait.Until(t, "the first held retry late line", func() ([]map[string]any, bool) {
			lines := lateLines()
			return lines, len(lines) > 0
		})
		require.Len(t, lines, 1, "the lag's first pass past 1 minute logged other than one late line")
		first := lines[0]
		require.Equal(t, "ERROR", first["level"])
		require.Equal(t, string(delivery.GitHub), first["route"])
		lagSeconds, ok := first["lag_seconds"].(float64)
		require.True(t, ok, "the line's lag is not a number of seconds: %v", first)
		require.InDelta(t, 60, lagSeconds, 0.001, "the line's lag is not in seconds: %v", first)
		count, ok := first["waiting"].(float64)
		require.True(t, ok, "the line has no count of waiting records: %v", first)
		require.Equal(t, len(timer.Waiting(delivery.GitHub)), int(count), "the line's count is not the waiting records'")
		require.Equal(t, int64(60), lag(delivery.GitHub), "the gauge is not the oldest waiting record's lag")
		require.Len(t, rig.HeldKeys(t), len(failing)+1, "a record left the held bucket during the backlog")

		// The complete read and the renewal at base+61s pass with the lag still past 1 minute.
		clk.Set(base.Add(61 * time.Second))
		clk.AwaitArmedAt(t, "the fourth renewal", base.Add(81*time.Second))
		clk.AwaitArmedAt(t, "the next complete read", base.Add(91*time.Second))
		require.Len(t, lateLines(), 1, "the late line was logged again at a later pass")

		// Wave 6 ends at base+64s and wave 7 starts backlog1-56..63: the oldest waiting record
		// is now added-by-other, due at base+2s, 62 seconds ago.
		clk.Set(base.Add(64 * time.Second))
		clk.AwaitArmedCountAt(t, "wave 7's tries", base.Add(73*time.Second), wave)
		testwait.Until(t, "added-by-other at the head of the waiting records", func() ([]held.WaitingRecord, bool) {
			waiting := timer.Waiting(delivery.GitHub)
			return waiting, len(waiting) > 0 && waiting[0].Key == "github."+bus.SenderToken("added-by-other")
		})
		require.Equal(t, int64(62), lag(delivery.GitHub), "the gauge is not the oldest waiting record's lag")
		require.Zero(t, lag(delivery.Slack))
		require.Len(t, lateLines(), 1, "the late line was logged again at a later pass")

		// Wave 7 ends at base+73s: added-by-other, moved-earlier and then the repaired record start.
		clk.Set(base.Add(73 * time.Second))
		require.Equal(t, "repaired", testwait.Receive(t, "the repaired record published", pub.published))
		var order []string
		seen := map[string]bool{}
		for _, line := range intaketest.LinesOf(t, rig.Logs, "intake held try") {
			id, _ := line["delivery"].(string)
			if !seen[id] {
				seen[id] = true
				order = append(order, id)
			}
		}
		// The first try of each record, in the order the timer started them, is the due order:
		// the repaired record after every record due before it.
		want := slices.SortedFunc(maps.Keys(due), func(a, b string) int { return due[a].Compare(due[b]) })
		require.Equal(t, want, order, "the records did not start in due order")
		repairedAt, _ := pub.started("repaired")
		require.Equal(t, base.Add(73*time.Second), repairedAt, "the repaired record did not start once the tries before it let a worker go")
		testwait.Until(t, "only the repaired record deleted", func() (int, bool) {
			n := len(rig.HeldKeys(t))
			return n, n == len(failing)
		})
		requireKept("the first backlog")

		drain("the first backlog")
		require.Zero(t, lag(delivery.GitHub), "the gauge did not go back to 0 once the queue drained")
		require.Len(t, lateLines(), 1, "the first backlog logged the late line other than once")
		requireKept("after the first backlog")

		// The second backlog: the second process holds 64 more records, each try held 9 seconds again.
		pub.hold.Store(int64(9 * time.Second))
		for i := range backlog {
			id := fmt.Sprintf("backlog2-%02d", i)
			_, err := otherStore.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, id, nil), "refused")
			require.NoError(t, err)
			failing = append(failing, id)
		}
		var second map[string]any
		for range 200 {
			pub.settle(t, timer)
			if lines := lateLines(); len(lines) > 1 {
				second = lines[1]
				break
			}
			pub.step(t, time.Time{})
		}
		require.NotNil(t, second, "the second backlog logged no new late line")
		require.Len(t, lateLines(), 2, "the second backlog logged more than one new late line")
		require.Equal(t, "ERROR", second["level"])
		require.Equal(t, string(delivery.GitHub), second["route"])
		lagSeconds, ok = second["lag_seconds"].(float64)
		require.True(t, ok, "the line's lag is not a number of seconds: %v", second)
		require.Greater(t, lagSeconds, 60.0)
		require.Less(t, lagSeconds, 120.0, "the line's lag is not in seconds: %v", second)
		count, ok = second["waiting"].(float64)
		require.True(t, ok, "the line has no count of waiting records: %v", second)
		require.Positive(t, int(count))
		t.Logf("late lines: the first at a lag of %.9fs, the second at %.9fs with %d records waiting", first["lag_seconds"], lagSeconds, int(count))
		require.Len(t, rig.HeldKeys(t), len(failing), "a record left the held bucket during the second backlog")

		drain("the second backlog")
		require.Zero(t, lag(delivery.GitHub), "the gauge did not go back to 0 once the queue drained")
		require.Len(t, lateLines(), 2, "the second backlog logged other than one new late line")
		requireKept("after the second backlog")
	})

	t.Run("equal due times", func(t *testing.T) {
		rig := newHeldRig(t)
		base := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
		clk := clocktest.New(base)
		store := openHeld(t, rig.Rig, clk)

		const waveSize = held.ConcurrentTriesPerRoute
		// Pick 8 failing IDs and 1 repaired ID whose held.Key sorts after all 8 failing keys
		// so all 8 workers deterministically start the failing records while repaired waits at the same due time.
		var failing []string
		var maxKey string
		for i := range waveSize {
			id := fmt.Sprintf("eq-fail-%d", i)
			failing = append(failing, id)
			if k := "github." + bus.SenderToken(id); k > maxKey {
				maxKey = k
			}
		}
		var repairedID string
		for i := 0; ; i++ {
			cand := fmt.Sprintf("eq-repaired-%d", i)
			if "github."+bus.SenderToken(cand) > maxKey {
				repairedID = cand
				break
			}
		}

		due := base.Add(held.Backoff(0))
		for _, id := range failing {
			_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, id, nil), "refused")
			require.NoError(t, err)
		}
		_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, repairedID, nil), "refused")
		require.NoError(t, err)

		// One record due after the equal-due group, but already due before the first worker frees at +6s.
		afterDue := due.Add(time.Second)
		after := intaketest.Delivery(delivery.GitHub, "eq-after", nil)
		_, err = store.Hold(t.Context(), after, "refused")
		require.NoError(t, err)
		require.NoError(t, store.SetNextTry(t.Context(), intaketest.Identity(t, after.Route, after.SenderID, after.Digest), afterDue))

		var completedFails atomic.Int64
		var mu sync.Mutex
		startedAt := make(map[string]time.Time)
		repairedPublished := make(chan time.Time, 1)
		afterStarted := make(chan time.Time, 1)
		timer := timerFor(t, rig.Rig, store, clk, func(ctx context.Context, d delivery.Delivery) error {
			now := clk.Now()
			mu.Lock()
			if _, ok := startedAt[d.SenderID]; !ok {
				startedAt[d.SenderID] = now
			}
			mu.Unlock()
			if d.SenderID == repairedID {
				repairedPublished <- now
				return nil
			}
			if d.SenderID == "eq-after" {
				select {
				case afterStarted <- now:
				default:
				}
				return bus.ErrRefused
			}
			// First failing record takes 6s so exactly one worker frees first; the other 7 take 9s and must not be stopped.
			dur := 9 * time.Second
			if d.SenderID == failing[0] {
				dur = 6 * time.Second
			}
			if err := clk.Sleep(ctx, dur); err != nil {
				return err
			}
			completedFails.Add(1)
			return bus.ErrRefused
		})

		clk.Set(due)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- timer.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, testwait.Receive(t, "equal due times timer stopped", done))
		}()

		// All 8 failing records start at due; 1 sleeps to due+6s and 7 sleep to due+9s.
		clk.AwaitArmedCountAt(t, "first failing worker sleeping 6s", due.Add(6*time.Second), 1)
		clk.AwaitArmedCountAt(t, "remaining failing workers sleeping 9s", due.Add(9*time.Second), waveSize-1)
		// Advance past eq-after's due time (due+1s); both repairedID (due) and eq-after (due+1s) are waiting.
		clk.Set(afterDue)
		// At due+6s, the 6s worker finishes and frees a slot: repairedID must start before eq-after!
		clk.Set(due.Add(6 * time.Second))
		repTime := testwait.Receive(t, "repaired record started when worker freed", repairedPublished)
		require.Equal(t, due.Add(6*time.Second), repTime)
		// eq-after starts only after repairedID has finished (same tick or later, strictly after repairedID in dispatch order).
		afterTime := testwait.Receive(t, "eq-after started", afterStarted)
		require.False(t, afterTime.Before(repTime))

		// Advance to due+9s so the other 7 running tries finish untouched (never stopped).
		clk.Set(due.Add(9 * time.Second))
		testwait.Until(t, "all 8 running failing tries completed untouched", func() (int64, bool) {
			n := completedFails.Load()
			return n, n == waveSize
		})

		// Check dispatch order: repairedID strictly before eq-after.
		var repIdx, afterIdx = -1, -1
		for i, line := range intaketest.LinesOf(t, rig.Logs, "intake held try") {
			switch line["delivery"] {
			case repairedID:
				if repIdx < 0 {
					repIdx = i
				}
			case "eq-after":
				if afterIdx < 0 {
					afterIdx = i
				}
			}
		}
		require.GreaterOrEqual(t, repIdx, 0)
		require.Greater(t, afterIdx, repIdx, "repaired record must start before a record due after it")
		// Only repairedID was deleted; all 8 failing records and eq-after remain.
		testwait.Until(t, "repairedID deleted", func() (int, bool) {
			keys := rig.HeldKeys(t)
			return len(keys), len(keys) == waveSize+1
		})
	})

	t.Run("other route", func(t *testing.T) {
		rig := newHeldRig(t)
		base := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
		clk := clocktest.New(base.Add(-held.Backoff(0)))
		store := openHeld(t, rig.Rig, clk)
		// Twelve waves of GitHub tries due at base: 108 seconds of work for 8 workers. Through
		// one pool for both routes, the Slack record due after them would start that late.
		const github = 12 * held.ConcurrentTriesPerRoute
		for i := range github {
			_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.GitHub, fmt.Sprintf("github-%02d", i), nil), "refused")
			require.NoError(t, err)
		}
		const slack = "slack-during-the-github-backlog"
		// Due between two GitHub waves and apart from the lease's renewals at each 20 seconds.
		slackDue := base.Add(25 * time.Second)
		clk.Set(slackDue.Add(-held.Backoff(0)))
		_, err := store.Hold(t.Context(), intaketest.Delivery(delivery.Slack, slack, nil), "refused")
		require.NoError(t, err)

		pub := newSlowPublisher(clk, func(id string) bool { return id == slack })
		timer, reg := timerWithMetrics(t, rig.Rig, store, clk, pub.publish)
		clk.Set(base)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- timer.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, testwait.Receive(t, "running timer stopped", done))
		}()
		clk.AwaitArmedCountAt(t, "the GitHub backlog's first tries", base.Add(9*time.Second), held.ConcurrentTriesPerRoute)

		deadline := slackDue.Add(time.Minute)
		for {
			pub.settle(t, timer)
			if !clk.Now().Before(slackDue) && !slices.ContainsFunc(timer.Waiting(delivery.Slack), func(r held.WaitingRecord) bool { return r.Key == "slack."+bus.SenderToken(slack) }) {
				// Due and no longer waiting: the timer started it, so its try begins.
				testwait.Until(t, "the Slack record's try to begin", func() (bool, bool) {
					_, ok := pub.started(slack)
					return ok, ok
				})
			}
			if _, ok := pub.started(slack); ok || !clk.Now().Before(deadline) {
				break
			}
			pub.step(t, deadline)
		}
		startedAt, ok := pub.started(slack)
		require.True(t, ok, "the Slack record due at %s did not start within 1 minute while the GitHub backlog held every GitHub worker", slackDue)
		require.False(t, startedAt.After(deadline))
		var githubAfter int
		for i := range github {
			if at, ok := pub.started(fmt.Sprintf("github-%02d", i)); !ok || at.After(startedAt) {
				githubAfter++
			}
		}
		t.Logf("the Slack record started %s after its due time, with %d GitHub records waiting", startedAt.Sub(slackDue), githubAfter)
		require.Positive(t, githubAfter, "the GitHub backlog had drained before the Slack record started")
		require.Positive(t, intaketest.Count(reg, held.RetryLagMetric, map[string]string{"route": string(delivery.GitHub)}))
		testwait.Until(t, "the Slack lag back at 0 while GitHub's backlog waits", func() (int64, bool) {
			n := intaketest.Count(reg, held.RetryLagMetric, map[string]string{"route": string(delivery.Slack)})
			return n, n == 0
		})
	})
}

// slowPublisher is the backlog rows' publisher. A refused try holds its worker for hold on the
// fake clock, as a slow NATS would; a record that publishes says yes to publishes at once. It
// counts the tries running and those in their hold, so a row moves the clock only once the timer
// has acted on its last move (settle).
type slowPublisher struct {
	clk       *clocktest.Fake
	publishes func(senderID string) bool
	hold      atomic.Int64 // a time.Duration; 0 refuses each try at once
	published chan string
	// armsBefore is the fake's count of arms before step's last move fired a timer. Whatever a
	// fired timer wakes (the scheduler, a held worker, the lease's renewal) arms another once it
	// has acted, so settle waits for the count to pass it.
	armsBefore int

	mu      sync.Mutex
	active  int
	holding int
	first   map[string]time.Time // each sender id's first start, on the fake clock
}

func newSlowPublisher(clk *clocktest.Fake, publishes func(string) bool) *slowPublisher {
	p := &slowPublisher{clk: clk, publishes: publishes, published: make(chan string, 8), first: map[string]time.Time{}}
	p.hold.Store(int64(9 * time.Second))
	return p
}

func (p *slowPublisher) publish(ctx context.Context, d delivery.Delivery) error {
	hold := time.Duration(p.hold.Load())
	p.mu.Lock()
	p.active++
	if _, seen := p.first[d.SenderID]; !seen {
		p.first[d.SenderID] = p.clk.Now()
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	if p.publishes(d.SenderID) {
		select {
		case p.published <- d.SenderID:
		default:
		}
		return nil
	}
	if hold > 0 {
		if err := p.wait(ctx, hold); err != nil {
			return err
		}
	}
	return bus.ErrRefused
}

// wait holds a try for d. The hold's end is counted in its timer's function, which a move of the
// fake waits for, so once a move has returned no hold it ended still counts as running.
func (p *slowPublisher) wait(ctx context.Context, d time.Duration) error {
	ended := make(chan struct{})
	p.mu.Lock()
	p.holding++
	p.mu.Unlock()
	timer := p.clk.AfterFunc(d, func() {
		p.mu.Lock()
		p.holding--
		p.mu.Unlock()
		close(ended)
	})
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		if timer.Stop() {
			p.mu.Lock()
			p.holding--
			p.mu.Unlock()
		} else {
			<-ended
		}
		return ctx.Err()
	}
}

// running is how many tries are in progress.
func (p *slowPublisher) running() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// idle reports whether no try is in progress.
func (p *slowPublisher) idle() bool { return p.running() == 0 }

// started is when the try of id first started, on the fake clock.
func (p *slowPublisher) started(id string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.first[id]
	return at, ok
}

// settle waits until timer has acted on the fake clock's last move: whatever the move woke has
// armed another timer, every try in progress is in its hold, and a due record waits only while a
// whole pool of workers is held.
func (p *slowPublisher) settle(t *testing.T, timer *held.Timer) {
	t.Helper()
	testwait.Until(t, "the timer to act on the fake clock's move", func() (string, bool) {
		arms := p.clk.Arms()
		p.mu.Lock()
		active, holding := p.active, p.holding
		p.mu.Unlock()
		var waiting int
		for _, route := range delivery.Routes() {
			waiting += len(timer.Waiting(route))
		}
		return fmt.Sprintf("%d arms (%d before the move), %d tries running, %d of them held, %d due records waiting", arms, p.armsBefore, active, holding, waiting),
			arms > p.armsBefore && active == holding && (waiting == 0 || holding >= held.ConcurrentTriesPerRoute)
	})
}

// step moves the fake clock to its earliest armed deadline, or to until where that comes first.
func (p *slowPublisher) step(t *testing.T, until time.Time) {
	t.Helper()
	before, fired := p.clk.Arms(), false
	_, moved := p.clk.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		if !until.IsZero() && armed[0].After(until) {
			return until, true
		}
		fired = true
		return armed[0], true
	})
	require.True(t, moved, "the timer has neither a try nor a wake armed on the fake clock")
	p.armsBefore = 0
	if fired {
		p.armsBefore = before
	}
}
