package kvwatch_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type armed struct {
	mu     sync.Mutex
	delays []time.Duration
	fires  []func()
	idles  []func()
}

func (a *armed) afterFunc() kvwatch.AfterFunc {
	return func(d time.Duration, f func()) kvwatch.Timer {
		a.mu.Lock()
		defer a.mu.Unlock()
		if d == bus.AbandonedWatcherDrain {
			return (*armedTimer)(a)
		}
		a.delays = append(a.delays, d)
		a.fires = append(a.fires, f)
		return (*armedTimer)(a)
	}
}

func (a *armed) idleFunc() kvwatch.AfterFunc {
	return func(_ time.Duration, f func()) kvwatch.Timer {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.idles = append(a.idles, f)
		return (*armedTimer)(a)
	}
}

func (a *armed) waits() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.fires)
}

func (a *armed) asked() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.delays) == 0 {
		return 0
	}
	return a.delays[len(a.delays)-1]
}

func (a *armed) askedDelays() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.delays)
}

func (a *armed) fireIdle(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	if len(a.idles) == 0 {
		a.mu.Unlock()
		t.Fatal("the watcher armed no scan idle wait")
	}
	fire := a.idles[len(a.idles)-1]
	a.mu.Unlock()
	fire()
}

func (a *armed) fireIt(t *testing.T) {
	t.Helper()
	a.fireAt(t, a.waits()-1)
}

func (a *armed) fireAt(t *testing.T, i int) {
	t.Helper()
	a.mu.Lock()
	if i < 0 || i >= len(a.fires) {
		count := len(a.fires)
		a.mu.Unlock()
		t.Fatalf("the watcher armed %d waits, so no wait %d to fire", count, i)
	}
	fire := a.fires[i]
	a.mu.Unlock()
	fire()
}

type armedTimer armed

func (t *armedTimer) Stop() bool { return true }

func matching(records []map[string]any, level, msg string) []map[string]any {
	var found []map[string]any
	for _, record := range records {
		if haveLevel, _ := record["level"].(string); haveLevel != level {
			continue
		}
		if haveMsg, _ := record["msg"].(string); haveMsg == msg {
			found = append(found, record)
		}
	}
	return found
}

const (
	stoppedWarn    = "test cache watcher stopped"
	unrepairedErr  = "test cache watcher was not repaired"
	testBucketName = "kvwatch-test"
)

func jetStream(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

type ending chan context.CancelFunc

func (e ending) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		ctx, cancel := context.WithCancel(ctx)
		watcher, err := kv.WatchAll(ctx)
		if err != nil {
			cancel()
			return nil, err
		}
		e <- cancel
		return watcher, nil
	}
}

func (e ending) end(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the subscription to start", e)()
}

func deleteTestBucket(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	if err := js.DeleteKeyValue(testBucketName); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
}

func waitForStopWarns(t *testing.T, records func() []map[string]any, want int) {
	t.Helper()
	testwait.Until(t, "the stopped watchers' WARNs", func() (int, bool) {
		got := len(matching(records(), "WARN", stoppedWarn))
		return got, got == want
	})
}

// A stop a Rewatch repairs a moment later is a WARN and nothing more. The repair disarms the wait,
// so even firing it afterwards writes no ERROR. Without that, every reconnect and every
// self-health rebuild would leave an ERROR an operator has to learn to ignore.
func TestAWatcherRepairedAfterItsConsumerWentLogsOneWarn(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	into := newSeen()
	arm := &armed{}
	logger, records := jsonLogger(t)
	end := make(ending, 1)
	w := kvwatch.New("test cache", scripted(kv, end.step()).handle(), into, answeredRewatch(t),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("the first scan: %v", err)
	}

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	end.end(t)
	waitForStopWarns(t, records, 1)

	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err := w.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	arm.fireIt(t)

	if warns := matching(records(), "WARN", stoppedWarn); len(warns) != 1 {
		t.Fatalf("WARN %q logged %d times, want once", stoppedWarn, len(warns))
	}
	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("a repaired watcher logged %d %q errors, want none: %v", len(errs), unrepairedErr, errs)
	}
}

// A repair that fails is no report of its own: it is not the end of the attempt, because the bus
// arms another repair within seconds (internal/bus/recovery.go, recoverUntilHealthy), so one
// Rewatch that failed says only that the outage is still running. The wait the stop armed stays
// armed and makes the one report when its minute passes, and a second failed Rewatch adds no
// second ERROR.
func TestAWatcherWhoseBucketIsGoneReportsOnlyWhenItsWaitPasses(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	arm := &armed{}
	logger, records := jsonLogger(t)
	end := make(ending, 1)
	w := kvwatch.New("test cache", scripted(kv, end.step()).handle(), newSeen(), answeredRewatch(t),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("the first scan: %v", err)
	}

	deleteTestBucket(t, jetStream(t, conn))
	end.end(t)
	waitForStopWarns(t, records, 1)

	if err := w.Rewatch(testwait.Context(t), conn); err == nil {
		t.Fatal("a rewatch onto a deleted bucket succeeded")
	}
	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("a failed repair logged %d %q errors, want none: %v", len(errs), unrepairedErr, errs)
	}
	if got := arm.waits(); got != 1 {
		t.Fatalf("the stop armed %d repair waits after a failed repair, want one", got)
	}

	if err := w.Rewatch(testwait.Context(t), conn); err == nil {
		t.Fatal("a second rewatch onto a deleted bucket succeeded")
	}
	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("a second failed repair logged %d %q errors, want none: %v", len(errs), unrepairedErr, errs)
	}

	arm.fireIt(t)
	errs := matching(records(), "ERROR", unrepairedErr)
	if len(errs) != 1 {
		t.Fatalf("the passed wait logged %d %q errors, want one: %v", len(errs), unrepairedErr, errs)
	}
	want := "no repair within " + time.Minute.String()
	if reason, _ := errs[0]["reason"].(string); reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
}

// A stop nothing repairs is the outage an operator has to see, so it becomes an ERROR once the
// minute the watcher waits for a repair has passed, and not before: an ERROR at the stop itself
// could not tell this apart from a stop a rebuild repairs a moment later.
func TestAWatcherNothingRepairsLogsWhenItsMinutePasses(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	arm := &armed{}
	logger, records := jsonLogger(t)
	end := make(ending, 1)
	w := kvwatch.New("test cache", scripted(kv, end.step()).handle(), newSeen(),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("the first scan: %v", err)
	}

	deleteTestBucket(t, jetStream(t, conn))
	end.end(t)
	waitForStopWarns(t, records, 1)

	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("the stop logged %d %q errors before its wait passed, want none: %v", len(errs), unrepairedErr, errs)
	}
	if got := arm.asked(); got != time.Minute {
		t.Fatalf("the watcher waited %v for a repair, want %v", got, time.Minute)
	}

	arm.fireIt(t)
	errs := matching(records(), "ERROR", unrepairedErr)
	if len(errs) != 1 {
		t.Fatalf("the passed wait logged %d %q errors, want one: %v", len(errs), unrepairedErr, errs)
	}
	want := "no repair within " + time.Minute.String()
	if reason, _ := errs[0]["reason"].(string); reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
}

// A wait reports only the stop that armed it. A repair clears the wait, but time.Timer.Stop does
// not wait for a callback already started, so the callback can still run once the replacement
// has stopped too and armed a wait of its own. Without knowing its stop, that late callback took
// the second stop's report: an ERROR saying no repair came within a minute of a stop moments
// old, and the second wait, finding the stop reported, then said nothing when its minute passed.
func TestAWaitARepairClearedReportsNotTheNextStop(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	arm := &armed{}
	logger, records := jsonLogger(t)
	end := make(ending, 1)
	w := kvwatch.New("test cache", scripted(kv, end.step()).handle(), newSeen(), answeredRewatch(t),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("the first scan: %v", err)
	}

	js := jetStream(t, conn)
	deleteTestBucket(t, js)
	end.end(t)
	waitForStopWarns(t, records, 1)
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: testBucketName})
	liveClient := bustest.HeldClient(t, uri)
	live := liveClient.Connection()
	if err := w.Rewatch(testwait.Context(t), live); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	eventually(t, "the replacement's read to complete", w.Following)
	deleteTestBucket(t, js)
	bustest.Close(t, liveClient)
	waitForStopWarns(t, records, 2)
	if got := arm.waits(); got != 2 {
		t.Fatalf("two stops armed %d waits (%v), want two repair waits", got, arm.askedDelays())
	}

	arm.fireAt(t, 0)
	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("the repaired stop's wait logged %d %q errors, want none: %v", len(errs), unrepairedErr, errs)
	}

	arm.fireAt(t, 1)
	errs := matching(records(), "ERROR", unrepairedErr)
	if len(errs) != 1 {
		t.Fatalf("the second stop's passed wait logged %d %q errors, want one: %v", len(errs), unrepairedErr, errs)
	}
	want := "no repair within " + time.Minute.String()
	if reason, _ := errs[0]["reason"].(string); reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
}

// A shutdown's own stop is neither a stop to report nor a repair to wait for: End retires the
// watcher first, so it writes no WARN, arms no wait and can leave no ERROR behind. The listener's
// shutdown test greps its whole output for ERROR across ten runs
// (cmd/listener/shutdown_test.go), so an arm left by an ordered stop would fail it.
func TestAWatcherStoppedOnPurposeLogsNeither(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	arm := &armed{}
	logger, records := jsonLogger(t)
	w := kvwatch.New("test cache", kv, newSeen(),
		kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithStreamProbeInterval(0))
	w.Start()
	eventually(t, "the first scan", w.Ready)

	w.End(testwait.Context(t))

	if warns := matching(records(), "WARN", stoppedWarn); len(warns) != 0 {
		t.Fatalf("an ordered stop logged %d %q warnings, want none: %v", len(warns), stoppedWarn, warns)
	}
	if errs := matching(records(), "ERROR", unrepairedErr); len(errs) != 0 {
		t.Fatalf("an ordered stop logged %d %q errors, want none: %v", len(errs), unrepairedErr, errs)
	}
	if arm.waits() != 0 {
		t.Fatalf("an ordered stop armed %d repair waits, want none", arm.waits())
	}
}
