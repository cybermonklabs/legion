package roleservice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type retryFixture struct {
	mu      sync.Mutex
	clock   *clocktest.Fake
	retries *storeRetries
	cancel  context.CancelFunc
	room    map[string]int64
	unknown map[string]bool
	reads   map[string][]time.Time
	writes  []string
}

func newRetryFixture(t *testing.T) *retryFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	f := &retryFixture{clock: clocktest.New(time.Now()), cancel: cancel, room: map[string]int64{"a": 10, "b": 10}, unknown: map[string]bool{}, reads: map[string][]time.Time{}}
	f.retries = newStoreRetries(ctx, f.clock, time.Second, func(ctx context.Context, store string) (int64, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		f.reads[store] = append(f.reads[store], f.clock.Now())
		if f.unknown[store] {
			return 0, ErrUnavailable
		}
		return f.room[store], nil
	})
	go f.retries.run()
	t.Cleanup(cancel)
	return f
}

func (f *retryFixture) work(id, store string, refusal *bool) retryWork {
	return retryWork{id: id, run: func(ctx context.Context) error {
		if err := f.retries.allow(ctx, store, retryWork{}, false, time.Time{}); err != nil {
			return err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.writes = append(f.writes, id)
		if refusal != nil && *refusal {
			f.retries.refused(ctx, store, retryWork{}, time.Time{})
			return rolelease.ErrStoreFull
		}
		return nil
	}}
}

func (f *retryFixture) refuse(store string, work retryWork, stop time.Time) {
	f.retries.refused(context.Background(), store, work, stop)
	synctest.Wait()
}

func (f *retryFixture) advance(d time.Duration) {
	f.clock.Advance(d)
	synctest.Wait()
}

func TestStoreRetryScheduleAndRoomControls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		f.refuse("a", f.work("oldest", "a", nil), time.Time{})
		start := f.clock.Now()
		for i, row := range []struct {
			wait time.Duration
			room int64
		}{{time.Second, 10}, {2 * time.Second, 9}, {4 * time.Second, 0}, {8 * time.Second, -1}, {10 * time.Second, 10}, {10 * time.Second, 11}} {
			f.room["a"] = row.room
			f.advance(row.wait - time.Nanosecond)
			if len(f.reads["a"]) != i+1 || len(f.writes) != 0 {
				t.Fatalf("negative control: early probe/write at period %d: %v %v", i, f.reads, f.writes)
			}
			f.advance(time.Nanosecond)
			if i < 5 && len(f.writes) != 0 {
				t.Fatalf("negative control: unchanged/lower/nonpositive room released %v", f.writes)
			}
		}
		var elapsed []time.Duration
		for _, at := range f.reads["a"] {
			elapsed = append(elapsed, at.Sub(start))
		}
		if !slices.Equal(elapsed, []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, 25 * time.Second, 35 * time.Second}) || !slices.Equal(f.writes, []string{"oldest"}) {
			t.Fatalf("schedule=%v writes=%v", elapsed, f.writes)
		}
	})
}

func TestStoreRetryFIFORefusalMarkAndDeduplication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		refuse := true
		first, second := f.work("first", "a", &refuse), f.work("second", "a", nil)
		f.refuse("a", first, time.Time{})
		_ = f.retries.allow(context.Background(), "a", first, false, time.Time{})
		_ = f.retries.allow(context.Background(), "a", second, false, time.Time{})
		f.room["a"] = 20
		f.advance(time.Second)
		if !slices.Equal(f.writes, []string{"first"}) {
			t.Fatalf("negative control: release was not one oldest work: %v", f.writes)
		}
		refuse = false
		f.advance(2 * time.Second)
		if len(f.writes) != 1 {
			t.Fatalf("negative control: re-refusal did not raise mark: %v", f.writes)
		}
		f.room["a"] = 21
		f.advance(4 * time.Second)
		if !slices.Equal(f.writes, []string{"first", "first"}) {
			t.Fatalf("re-refused oldest lost FIFO: %v", f.writes)
		}
		f.advance(8 * time.Second)
		if !slices.Equal(f.writes, []string{"first", "first", "second"}) {
			t.Fatalf("deduplicated queue=%v", f.writes)
		}
	})
}

func TestStoreRetryIndependentStoresFirstAttemptAndUnknownControls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		f.refuse("a", f.work("held", "a", nil), time.Time{})
		f.refuse("b", f.work("independent", "b", nil), time.Time{})
		if err := f.retries.allow(context.Background(), "a", f.work("new", "a", nil), true, time.Time{}); err != nil {
			t.Fatalf("new first attempt held: %v", err)
		}
		f.unknown["a"], f.room["b"] = true, 11
		f.advance(time.Second)
		if !slices.Equal(f.writes, []string{"independent"}) {
			t.Fatalf("negative control: unknown store released or blocked independent store: %v", f.writes)
		}
		f.unknown["a"], f.room["a"] = false, 11
		f.advance(2 * time.Second)
		if !slices.Equal(f.writes, []string{"independent", "held"}) {
			t.Fatalf("recovery=%v", f.writes)
		}
	})
}

func TestStoreRetryCoalescesConcurrentPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		work := f.work("same", "a", nil)
		f.refuse("a", work, time.Time{})
		for range 12 {
			go func() { _ = f.retries.allow(context.Background(), "a", work, false, time.Time{}) }()
		}
		synctest.Wait()
		if len(f.reads["a"]) != 1 || len(f.writes) != 0 {
			t.Fatalf("negative control: waiting pass probed or wrote: %v %v", f.reads, f.writes)
		}
		f.room["a"] = 11
		f.advance(time.Second)
		if len(f.reads["a"]) != 2 || len(f.writes) != 1 {
			t.Fatalf("coalesced period=%v %v", f.reads, f.writes)
		}
	})
}

func TestStoreRetryQueuedStopAtAndAttemptCancellation(t *testing.T) {
	for _, cancelAttempt := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelAttempt), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newRetryFixture(t)
				f.refuse("a", f.work("late-copy", "a", nil), f.clock.Now().Add(time.Second))
				if cancelAttempt {
					f.cancel()
					synctest.Wait()
				}
				f.room["a"] = 100
				f.advance(time.Second)
				if len(f.writes) != 0 {
					t.Fatalf("negative control: canceled/expired queue wrote: %v", f.writes)
				}
				if cancelAttempt && len(f.reads["a"]) != 1 {
					t.Fatalf("late capacity request: %v", f.reads)
				}
			})
		})
	}
}

func retryEngine(t *testing.T, r *engineRig, rooms map[string]int64) *clocktest.Fake {
	t.Helper()
	clk := clocktest.New(r.clock.now)
	cfg := r.e.cfg
	cfg.Clock = clk
	cfg.RetryClock = clk
	cfg.Capacity = func(ctx context.Context, store string) (int64, error) { return rooms[store], ctx.Err() }
	var err error
	r.e, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	go r.e.RunRetries()
	return clk
}

func TestStoreRetryAcceptedSendSurvivesCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newEngineRig(t)
		putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}}}})
		rooms := map[string]int64{native.MailboxStream: 0, "KV_" + rolelease.LeaseBucket: 100000, bus.Stream: 100000}
		clk := retryEngine(t, r, rooms)
		r.mail.SetMaxBytes(1)
		caller, cancel := context.WithCancel(t.Context())
		answer, err := r.e.HandleSend(caller, r.caller, r.request)
		if err != nil || answer.Outcome != "unavailable" {
			t.Fatalf("refused copy=%+v %v", answer, err)
		}
		cancel()
		synctest.Wait()
		if len(r.mail.Stored()) != 0 {
			t.Fatal("negative control: refused operation was stored")
		}
		r.mail.SetMaxBytes(100000)
		rooms[native.MailboxStream] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		_, record := r.record(t)
		if record.State == rolelease.SendAccepting || record.WakePending || len(r.mail.Stored()) != 1 {
			t.Fatalf("accepted work lost with RPC: %+v copies=%d", record, len(r.mail.Stored()))
		}
		r.cancel()
		synctest.Wait()
	})
}

func TestStoreRetryOrdinaryMixedAndLostAnswerControls(t *testing.T) {
	for _, kind := range []string{"ordinary", "mixed", "unregistered", "lost-answer"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newEngineRig(t)
				rooms := map[string]int64{"KV_" + rolelease.LeaseBucket: 0}
				clk := retryEngine(t, r, rooms)
				kinds := []rolelease.WriteKind{rolelease.WriteClaim}
				if kind == "mixed" {
					kinds = append(kinds, rolelease.WriteAdmissionTransition)
				}
				if kind == "unregistered" {
					kinds = []rolelease.WriteKind{rolelease.WriteMarkerCheckpoint}
				}
				if kind == "lost-answer" {
					kinds = []rolelease.WriteKind{rolelease.WriteAdmissionTransition}
				}
				r.store.beforeApply = func(rolelease.Batch) error {
					if kind == "lost-answer" {
						return rolelease.ErrAnswerLost
					}
					return rolelease.ErrStoreFull
				}
				batch := rolelease.NewBatch(rolelease.LeaseBucket, kinds, rolelease.PutOp("not-admitted", []byte("value")))
				resumed := 0
				workCtx := r.e.retrying(t.Context(), retryWork{id: "class-control", run: func(context.Context) error {
					resumed++
					return nil
				}}, false)
				_ = r.e.apply(workCtx, r.gen.state, batch)
				synctest.Wait()
				r.store.beforeApply = nil
				rooms["KV_"+rolelease.LeaseBucket] = 100000
				clk.Advance(time.Second)
				synctest.Wait()
				if _, found := r.store.Peek("not-admitted"); found {
					t.Fatalf("negative control: %s operation was retained as settling work", kind)
				}
				if resumed != 0 {
					t.Fatalf("negative control: %s operation retained a continuation", kind)
				}
				r.cancel()
				synctest.Wait()
			})
		})
	}
}

func TestStoreRetryPassSnapshotKeepsWakeNoticeBarrier(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed-start=%t", failed), func(t *testing.T) {
			r := newPendingTestRig(t, false)
			_, record := r.record(t)
			record.WakePending, record.WakeID = true, strings.Repeat("d", 32)
			pendingTestPutRecord(t, r, record)
			if failed {
				r.e.cfg.Store = &retryStartFailure{Bucket: r.store, key: r.key(t)}
			}
			_ = r.e.Pass(t.Context())
			if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
				t.Fatal("negative control: failed/pending start snapshot released notice")
			}
			r.e.cfg.Store = r.store
			if err := r.e.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			pendingTestNotice(t, r)
		})
	}
}

type retryStartFailure struct {
	rolelease.Bucket
	key    string
	failed bool
}

func (s *retryStartFailure) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	if key == s.key && !s.failed {
		s.failed = true
		return rolelease.Entry{}, errors.New("start read unavailable")
	}
	return s.Bucket.Get(ctx, key)
}

func TestStoreRetryCompletionSurvivesCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newEngineRig(t)
		rooms := map[string]int64{"KV_" + rolelease.LeaseBucket: 0, native.MailboxStream: 100000, bus.Stream: 100000}
		clk := retryEngine(t, r, rooms)
		_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
		action := r.calls[0]
		copy := r.storeActionCopy(t, action)
		r.store.beforeApply = func(rolelease.Batch) error { return rolelease.ErrStoreFull }
		caller, cancel := context.WithCancel(t.Context())
		ans, err := r.e.HandleCompletion(caller, r.listener(), native.RoleCompletionRequest{Action: action, Outcome: "own_copy", Copy: &copy, Authority: completionAuthority()})
		if err != nil || ans.Outcome != "unavailable" {
			t.Fatalf("refused completion=%+v %v", ans, err)
		}
		cancel()
		synctest.Wait()
		if _, rec := r.record(t); rec.State != rolelease.SendAccepting {
			t.Fatal("negative control: refused completion mutated admission")
		}
		r.store.beforeApply = nil
		rooms["KV_"+rolelease.LeaseBucket] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		if _, rec := r.record(t); rec.State != rolelease.SendStored || rec.Copy == nil || rec.Copy.Sequence != copy.Sequence {
			t.Fatalf("accepted completion lost with RPC: %+v", rec)
		}
		r.cancel()
		synctest.Wait()
	})
}

func TestStoreRetryFastWakeDoesNotReleaseHeldNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newPendingTestRig(t, false)
		_, record := r.record(t)
		record.WakePending, record.WakeID = true, strings.Repeat("d", 32)
		pendingTestPutRecord(t, r, record)
		rooms := map[string]int64{bus.Stream: 0, native.MailboxStream: 100000, "KV_" + rolelease.LeaseBucket: 100000}
		clk := retryEngine(t, r, rooms)
		r.notes.SetMaxBytes(1)
		_ = r.e.Pass(t.Context())
		synctest.Wait()
		r.notes.SetMaxBytes(100000)
		rooms[bus.Stream] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		_, after := r.record(t)
		if after.WakePending {
			t.Fatal("fast wake retry did not clear wake")
		}
		if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 || pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
			t.Fatal("negative control: fast wake retry published held sender notice")
		}
		if err := r.e.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		pendingTestNotice(t, r)
		r.cancel()
		synctest.Wait()
	})
}

func TestStoreRetryQueuedCopyStopsAtOriginalCreationWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newEngineRig(t)
		putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}}}})
		rooms := map[string]int64{native.MailboxStream: 0, "KV_" + rolelease.LeaseBucket: 100000, bus.Stream: 100000}
		clk := retryEngine(t, r, rooms)
		r.mail.SetMaxBytes(1)
		_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
		synctest.Wait()
		clk.Advance(rolelease.CopyWindow)
		synctest.Wait()
		r.mail.SetMaxBytes(100000)
		rooms[native.MailboxStream] = 100000
		clk.Advance(10 * time.Second)
		synctest.Wait()
		if len(r.mail.Stored()) != 0 {
			t.Fatal("negative control: queued copy stored at or past 72h StopAt")
		}
		r.cancel()
		synctest.Wait()
	})
}
