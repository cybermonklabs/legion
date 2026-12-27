package roleservice

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestStoreRetryStartMinuteAndFastShareOneHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newEngineRig(t)
		putEngineLease(t, r, rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 1}, Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{}}})
		rooms := map[string]int64{native.MailboxStream: 0, bus.Stream: 100000, "KV_" + rolelease.LeaseBucket: 100000}
		clk := retryEngine(t, r, rooms)
		reads, publishes := 0, 0
		r.e.retries.capacity = func(ctx context.Context, store string) (int64, error) { reads++; return rooms[store], ctx.Err() }
		r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, before: func(p rolelease.Publish) error { publishes++; return rolelease.ErrStoreFull }}
		_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
		synctest.Wait()
		clk.Advance(time.Second / 2)
		_ = r.e.Start(t.Context())
		_ = r.e.Pass(t.Context())
		synctest.Wait()
		if reads != 1 || publishes != 1 {
			t.Fatalf("negative control: passes bypassed/coarsened hold: reads=%d publishes=%d", reads, publishes)
		}
		clk.Advance(time.Second / 2)
		synctest.Wait()
		_ = r.e.Start(t.Context())
		_ = r.e.Pass(t.Context())
		if reads != 2 || publishes != 1 {
			t.Fatalf("negative control: period duplicated capacity/write: reads=%d publishes=%d", reads, publishes)
		}
		r.request.PublicationID = "new-first-attempt"
		_, _ = r.e.HandleSend(t.Context(), r.caller, r.request)
		if publishes != 2 {
			t.Fatalf("new admission's first copy did not bypass hold: %d", publishes)
		}
		r.cancel()
		synctest.Wait()
	})
}

func TestStoreRetryPassKeepsUnavailableNoActivePendingState(t *testing.T) {
	for _, missing := range []string{"admission", "copy", "active"} {
		t.Run(missing, func(t *testing.T) {
			r := newPendingTestRig(t, false)
			_, original := r.record(t)
			if missing == "admission" {
				r.store.Unreadable(r.key(t), true)
			}
			if missing == "copy" {
				r.e.cfg.Mailbox = pendingTestMailbox{Mailbox: r.mail, getErr: rolelease.ErrUnreadableSubject}
			}
			if missing == "active" {
				key, _ := rolelease.LeaseKey(1, testRole)
				r.store.Put(key, []byte(`{"unknown":true}`))
			}
			_ = r.e.Pass(t.Context())
			if len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
				t.Fatal("negative control: uncertain source invented sender notice")
			}
			_, after := r.record(t)
			if after.State != original.State || after.Copy.Sequence != original.Copy.Sequence {
				t.Fatalf("uncertain source settled/lost record: %+v", after)
			}
			if missing != "active" && pendingTestLease(t, r).Active.Projects["INFRA"].Pending == nil {
				t.Fatal("unavailable source cleared slot")
			}
		})
	}
}

func TestStoreRetryAttemptEndsBeforeReleasedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		work := retryWork{id: "read-then-cancel", run: func(ctx context.Context) error {
			f.cancel()
			return f.retries.allow(ctx, "a", retryWork{}, false, time.Time{})
		}}
		f.refuse("a", work, time.Time{})
		f.room["a"] = 11
		f.advance(time.Second)
		if len(f.writes) != 0 {
			t.Fatal("negative control: attempt ended between read and publish but wrote")
		}
		if err := f.retries.allow(context.Background(), "a", retryWork{}, true, time.Time{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("old first attempt allowed: %v", err)
		}
	})
}

func TestStoreRetryMarkerWaitsWithoutReplayingRawBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newPendingTestRig(t, false)
		rooms := map[string]int64{native.MailboxStream: 0, bus.Stream: 100000, "KV_" + rolelease.LeaseBucket: 100000}
		clk := retryEngine(t, r, rooms)
		r.mail.SetMaxBytes(r.mail.StoredBytes())
		_ = r.e.Pass(t.Context())
		synctest.Wait()
		lease := pendingTestLease(t, r)
		lease.Active.Projects["INFRA"].Pending.Notice.Nonce = strings.Repeat("f", 32)
		putEngineLease(t, r, lease)
		r.mail.SetMaxBytes(100000)
		rooms[native.MailboxStream] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		if len(r.journal.Markers()) != 1 {
			t.Fatalf("reread pending work markers=%v", r.journal.Markers())
		}
		for _, copy := range r.mail.Stored() {
			if pendingHeader(copy.Headers, native.HeaderMarker) == native.MarkerGap && !strings.Contains(string(copy.Body), strings.Repeat("f", 32)) {
				t.Fatalf("negative control: retry used stale raw marker: %s", copy.Body)
			}
		}
		r.cancel()
		synctest.Wait()
	})
}
