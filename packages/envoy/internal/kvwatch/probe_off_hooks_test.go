//go:build testhooks

package kvwatch_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

func TestAStaleEpisodeOutlastsFailedReadsUntilOneCompletes(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn, kv := bucket(t, uri)
	if _, err := kv.Put("kept", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	into := newSeen()
	now := newClock()
	arm := &armed{}
	w := kvwatch.New("test cache", kv, into, answeredRewatch(t), kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(arm.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(arm.idleFunc()), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)

	if err := kvwatch.WatchOn(w, scripted(kv, stallsAfter(0)).handle()); err != nil {
		t.Fatalf("the read that times out: %v", err)
	}
	now.advance(kvwatch.ScanIdleTimeout)
	arm.fireIdle(t)
	testwait.Until(t, "the timed-out read's re-read to be armed", func() (int, bool) {
		waits := arm.waits()
		return waits, waits == 1
	})
	now.advance(staleBound - 30*time.Second - kvwatch.ScanIdleTimeout)
	serves(t, w, "within the bound of the first failed read")

	if err := kvwatch.WatchOn(w, scripted(kv, endsEarly(0)).handle()); err != nil {
		t.Fatalf("the read that ends early: %v", err)
	}
	eventually(t, "the early end's error", func() bool { return w.Err() != nil })
	closed := testnats.Connect(t, uri)
	closed.Close()
	if err := w.Rewatch(context.Background(), closed); err == nil {
		t.Fatal("a Rewatch on a closed connection succeeded")
	}
	now.advance(31 * time.Second)
	refuses(t, w, "past the bound of the first failed read")
	if !w.NeedsRead() {
		t.Fatal("NeedsRead = false for a copy no read is under way to repair")
	}

	if err := w.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	eventually(t, "the complete read", w.Following)
	serves(t, w, "after one complete read")
	if done := len(into.completions()); done != 2 || !into.has("kept") {
		t.Fatalf("%d reads completed, kept %v; want the first and the last only, kept", done, into.has("kept"))
	}
}

func TestATimedOutReadIsReadAgainByTheWatcher(t *testing.T) {
	t.Parallel()
	timedOut := func(t *testing.T, steps ...watchStep) (*kvwatch.Watcher, *seen, *armed, *scriptedKV, *natsgo.Conn) {
		t.Helper()
		uri := testnats.URL(t)
		conn, kv := bucket(t, uri)
		for _, key := range []string{"one", "two", "three"} {
			if _, err := kv.Put(key, []byte("1")); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
		}
		into := newSeen()
		into.hold("gone-from-the-bucket")
		arm := &armed{}
		now := newClock()
		handle := scripted(kv, append([]watchStep{stallsAfter(1)}, steps...)...)
		w := kvwatch.New("test cache", handle.handle(), into, answeredRewatch(t), kvwatch.WithAfterFunc(arm.afterFunc()),
			kvwatch.WithScanIdleAfterFunc(arm.idleFunc()), kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0))
		t.Cleanup(w.Stop)
		w.Start()
		eventually(t, "the scan's one record", func() bool { return into.has("one") })
		now.advance(kvwatch.ScanIdleTimeout)
		arm.fireIdle(t)
		testwait.Until(t, "the re-read to be armed", func() (int, bool) {
			waits := arm.waits()
			return waits, waits == 1
		})
		if got := arm.asked(); got != 5*time.Second {
			t.Fatalf("the re-read waits %v, want 5s", got)
		}
		if len(into.completions()) != 0 || !into.has("gone-from-the-bucket") || w.Err() != nil || w.NeedsRead() {
			t.Fatalf("after the timed-out read: %d completed, kept %v, Err %v, NeedsRead %v; want none completed, the copy kept, no error, a re-read armed",
				len(into.completions()), into.has("gone-from-the-bucket"), w.Err(), w.NeedsRead())
		}
		refuses(t, w, "before any read completed")
		return w, into, arm, handle, conn
	}
	completed := func(t *testing.T, w *kvwatch.Watcher, into *seen) {
		t.Helper()
		eventually(t, "the re-read's completion", w.Following)
		serves(t, w, "after the re-read")
		if into.has("gone-from-the-bucket") || !into.has("one") || !into.has("three") || len(into.completions()) != 1 {
			t.Fatalf("after the re-read: gone %v, one %v, three %v, %d completed; want the bucket's keys only, one read completed",
				into.has("gone-from-the-bucket"), into.has("one"), into.has("three"), len(into.completions()))
		}
	}

	t.Run("it reads again", func(t *testing.T) {
		t.Parallel()
		w, into, arm, handle, _ := timedOut(t)
		arm.fireIt(t)
		completed(t, w, into)
		if got := handle.watches(); got != 2 {
			t.Fatalf("the handle was watched %d times, want the first read and the re-read", got)
		}
	})

	t.Run("a re-read whose setup fails is armed again", func(t *testing.T) {
		t.Parallel()
		w, into, arm, _, _ := timedOut(t, fails(errors.New("the watch was refused")))
		arm.fireIt(t)
		if got := arm.waits(); got != 2 || w.NeedsRead() {
			t.Fatalf("after the failed re-read: %d waits armed, NeedsRead %v; want the re-read armed again", got, w.NeedsRead())
		}
		arm.fireIt(t)
		completed(t, w, into)
	})

	t.Run("Stop disarms it", func(t *testing.T) {
		t.Parallel()
		w, _, arm, handle, _ := timedOut(t)
		w.Stop()
		arm.fireIt(t)
		if got := handle.watches(); got != 1 || w.NeedsRead() {
			t.Fatalf("after Stop: the handle was watched %d times, NeedsRead %v; want no re-read", got, w.NeedsRead())
		}
	})

	t.Run("a newer read disarms it", func(t *testing.T) {
		t.Parallel()
		w, into, arm, _, conn := timedOut(t)
		if err := w.Rewatch(context.Background(), conn); err != nil {
			t.Fatalf("rewatch: %v", err)
		}
		completed(t, w, into)
		arm.fireIt(t)
		if reads := len(into.reads()); reads != 2 {
			t.Fatalf("%d reads began, want the timed-out one and the Rewatch's only", reads)
		}
	})
}

// A run of reads whose newest record cannot be read is read again less and less often: 5, 10, 20
// and 40 s apart, then once a minute, so a bucket whose newest record no read can read is not read
// every 5 s for as long as that lasts. Nothing is removed and no read completes meanwhile. The
// watcher's scan idle waits are kept apart (idleFunc) and its stream probe is off, so every wait it
// arms through afterFunc is a re-read.
func TestReadsWhoseNewestRecordCannotBeReadAreReadAgainLessOften(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	putKeys(t, kv, "a.one", "b.unwatched")
	leader := newLeaderReads(kv)
	leader.fail.Store(true)
	into := newSeen()
	into.hold("a.gone")
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(leader, kv.WatchHandle(), kv.Streams()), into, kvwatch.WithKeys("a.*"),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(timers.idleFunc()))
	t.Cleanup(w.Stop)
	w.Start()

	wants := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}
	armed := 0
	for i, want := range wants {
		eventually(t, "the failed read to arm its re-read, or a read to complete", func() bool {
			return len(timers.all()) > armed || len(into.completions()) != 0
		})
		waits := timers.all()
		if done := len(into.completions()); done != 0 || len(waits) != armed+1 {
			t.Fatalf("after failed read %d: %d reads completed, %d re-reads armed; want none completed and one re-read more", i+1, done, len(waits)-armed)
		}
		next := waits[armed]
		if next.delay != want {
			t.Fatalf("re-read %d of the run waits %v, want %v", i+1, next.delay, want)
		}
		armed = len(waits)
		if i < len(wants)-1 {
			next.fire()
		}
	}
	if !into.has("a.gone") {
		t.Fatalf("after %d failed reads the copy holds %v; want a.gone kept", len(wants), into.keyList())
	}
}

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

func TestARereadBackoffDoublesToItsCapAndStartsAgainOnceAReadCompletes(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	if _, err := kv.Put("one", []byte("1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	whole := func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		return kv.WatchAll(ctx)
	}
	handle := scripted(kv, stallsAfter(0), stallsAfter(0), stallsAfter(0), stallsAfter(0), whole, stallsAfter(0))
	into := newSeen()
	arm := &armed{}
	now := newClock()
	w := kvwatch.New("test cache", handle.handle(), into, kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
		kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithRereadBackoff(kvwatch.Backoff{First: 3 * time.Second, Max: 12 * time.Second}))
	t.Cleanup(w.Stop)
	idles := func() int {
		arm.mu.Lock()
		defer arm.mu.Unlock()
		return len(arm.idles)
	}
	timesOut := func(read, reread int) time.Duration {
		t.Helper()
		eventually(t, fmt.Sprintf("read %d's idle wait", read), func() bool { return idles() >= read })
		eventually(t, fmt.Sprintf("re-read %d to be armed", reread), func() bool {
			now.advance(kvwatch.BackoffScanIdleTimeout)
			arm.fireIdle(t)
			return arm.waits() == reread
		})
		return arm.asked()
	}

	w.Start()
	var waits []time.Duration
	for n := 1; n <= 4; n++ {
		waits = append(waits, timesOut(n, n))
		arm.fireIt(t)
	}
	eventually(t, "the fifth read's completion", w.Following)
	if err := kvwatch.WatchOn(w, handle.handle()); err != nil {
		t.Fatalf("the sixth read's watch: %v", err)
	}
	waits = append(waits, timesOut(6, 5))

	if want := []time.Duration{3 * time.Second, 6 * time.Second, 12 * time.Second, 12 * time.Second, 3 * time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("the re-reads waited %v, want %v: doubling to the cap, and the first wait again after the read that completed", waits, want)
	}
	if got := handle.watches(); got != 6 {
		t.Fatalf("the handle was watched %d times, want 6", got)
	}
}

func TestARescanIsArmedAtEachCompletedReadAndNeverDuringOne(t *testing.T) {
	t.Parallel()
	t.Run("the default arms none", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		_, kv := bucket(t, uri)
		putKeys(t, kv, "one")
		arm := &armed{}
		w := kvwatch.New("test cache", kv, newSeen(), kvwatch.WithAfterFunc(arm.afterFunc()), kvwatch.WithScanIdleAfterFunc(arm.idleFunc()),
			kvwatch.WithStreamProbeInterval(0))
		t.Cleanup(w.Stop)
		w.Start()
		eventually(t, "the first read's completion", w.Following)
		if got := arm.waits(); got != 0 {
			t.Fatalf("a watcher with no scheduled read armed %d waits besides its scan's idle wait, want none", got)
		}
	})

	t.Run("each completed read arms it", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		conn, kv := bucket(t, uri)
		putKeys(t, kv, "one", "two")
		into := newSeen()
		timers := &pending{}
		first := newHeldEnd(t)
		w := kvwatch.New("test cache", scripted(kv, first.step()).handle(), into, answeredRewatch(t), kvwatch.WithAfterFunc(timers.afterFunc()),
			kvwatch.WithStreamProbeInterval(0), kvwatch.WithScheduledRead(scheduledEvery))
		t.Cleanup(w.Stop)
		w.Start()

		wait(t, first.reached, "the first read to deliver every record")
		scheduledReadsAre(t, timers, 0, false, "while the first read is under way")
		first.let()
		eventually(t, "the first read's completion", w.Following)
		scheduledReadsAre(t, timers, 1, true, "after the first read completed")

		rewatched, scheduled := newHeldEnd(t), newHeldEnd(t)
		if err := kvwatch.WatchOn(w, scripted(kv, rewatched.step(), scheduled.step()).handle()); err != nil {
			t.Fatalf("the rewatch: %v", err)
		}
		wait(t, rewatched.reached, "the rewatch's read to deliver every record")
		scheduledReadsAre(t, timers, 1, false, "while the rewatch's read is under way")
		rewatched.let()
		eventually(t, "the rewatch's read's completion", w.Following)
		scheduledReadsAre(t, timers, 2, true, "after the rewatch's read completed")

		timers.last(t, scheduledEvery).fire()
		wait(t, scheduled.reached, "the scheduled read to deliver every record")
		scheduledReadsAre(t, timers, 2, false, "while the scheduled read is under way")
		scheduled.let()
		eventually(t, "the scheduled read's completion", w.Following)
		scheduledReadsAre(t, timers, 3, true, "after the scheduled read completed")
		if reads := into.reads(); len(reads) != 3 || reads[2].Recreated || reads[2].Epoch != 0 {
			t.Fatalf("reads begun %+v; want the start's, the rewatch's and the scheduled one, none of a recreated bucket", reads)
		}

		w.Disconnected()
		scheduledReadsAre(t, timers, 3, false, "after a disconnect")
		endingClient, _ := clientBucket(t, uri)
		ending := endingClient.Connection()
		if err := w.Rewatch(context.Background(), ending); err != nil {
			t.Fatalf("the rewatch after the disconnect: %v", err)
		}
		eventually(t, "the read after the disconnect to complete", w.Following)
		scheduledReadsAre(t, timers, 4, true, "after the read that followed the disconnect completed")

		bustest.Close(t, endingClient)
		eventually(t, "the watcher's own end", func() bool { return w.Err() != nil })
		scheduledReadsAre(t, timers, 4, false, "after the watcher ended on its own")
		if err := w.Rewatch(context.Background(), conn); err != nil {
			t.Fatalf("the rewatch after the watcher's end: %v", err)
		}
		eventually(t, "the read after the watcher's end to complete", w.Following)
		scheduledReadsAre(t, timers, 5, true, "after the read that repaired the watcher's end completed")

		w.Stop()
		scheduledReadsAre(t, timers, 5, false, "after Stop")
	})
}

// If this test fails because it is brittle, delete it.
func TestATimedOutWarmUpSaysSoAndIsReadAgainByTheWatcher(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	for _, key := range []string{"one", "two", "three"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	logger, records := jsonLogger(t)
	into := newSeen()
	arm := &armed{}
	now := newClock()
	handle := scripted(kv, stallsAfter(1))
	w := kvwatch.New("interest registry", handle.handle(), into, kvwatch.WithLogger(logger), kvwatch.WithAfterFunc(arm.afterFunc()),
		kvwatch.WithScanIdleAfterFunc(arm.idleFunc()), kvwatch.WithNow(now.Now), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the scan's one record", func() bool { return into.has("one") })
	if w.Ready() {
		t.Fatal("ready while the scan was still under way")
	}
	now.advance(kvwatch.ScanIdleTimeout)
	arm.fireIdle(t)
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const warmUp = "interest registry cache warm-up"
	if timedOut := matching(records(), "WARN", warmUp); len(timedOut) != 1 || timedOut[0]["outcome"] != "timed out" {
		t.Fatalf("a timed-out warm-up logged %v, want one WARN line with outcome \"timed out\"", timedOut)
	}
	if err := w.Err(); err != nil {
		t.Fatalf("Err() = %v after a timed-out warm-up; a live watcher's cache must not read as dead", err)
	}
	if err := w.Servable(); !errors.Is(err, kvwatch.ErrRefilling) || len(into.completions()) != 0 {
		t.Fatalf("after the timed-out warm-up: Servable %v, %d reads completed; want %v and none", err, len(into.completions()), kvwatch.ErrRefilling)
	}
	if _, err := kv.Put("after-the-timeout", []byte("1")); err != nil {
		t.Fatalf("put after-the-timeout: %v", err)
	}
	eventually(t, "a key written after the timed-out scan", func() bool { return into.has("after-the-timeout") })

	testwait.Until(t, "the re-read to be armed", func() (int, bool) {
		waits := arm.waits()
		return waits, waits == 1
	})
	if got := arm.asked(); got != 5*time.Second {
		t.Fatalf("the re-read waits %v, want 5s", got)
	}
	arm.fireIt(t)
	eventually(t, "the re-read's completion", w.Following)
	if completed := matching(records(), "INFO", warmUp); len(completed) != 1 || completed[0]["outcome"] != "completed" || completed[0]["entries"] != float64(4) {
		t.Fatalf("the re-read logged %v, want one INFO warm-up line with outcome completed and all 4 entries", completed)
	}
	if err := w.Err(); err != nil || w.Servable() != nil || handle.watches() != 2 {
		t.Fatalf("after the re-read: Err %v, Servable %v, %d watches; want no error, served, the re-read the watcher started itself",
			err, w.Servable(), handle.watches())
	}
}
