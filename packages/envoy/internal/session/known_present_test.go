package session

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const presentStoreRetry = 30 * time.Minute

func presentStore(t *testing.T, uri string, extra ...KnownSessionsOption) *KnownSessions {
	t.Helper()
	conn := bustest.HeldClient(t, uri).Connection()
	return openKnownOn(t, conn, time.Now, append([]KnownSessionsOption{withKnownSessionRetry(presentStoreRetry, presentStoreRetry)}, extra...)...)
}

// If this test fails because it is brittle, delete it.
func TestAStoreWhoseBucketWasMissingOpensWhenToldItIsThere(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	timers := clocktest.New(time.Now())
	known := presentStore(t, uri, WithKnownSessionTimers(timers))
	if known.Opened() || !known.bucketMissing.Load() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so this test says nothing", known.Opened(), known.bucketMissing.Load())
	}
	bustest.ProvisionURL(t, uri, 1)
	timers.AwaitArmedAt(t, "the store's own retry", timers.Now().Add(presentStoreRetry))
	timers.Advance(presentStoreRetry - time.Nanosecond)
	if testwait.Holds(2*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatal("control: the store opened the created bucket on its own, before its retry was due, so this test says nothing about BucketPresent")
	}
	ctx := testwait.Context(t)
	if err := known.ReconcileTopicsWithin(ctx, "ses_before_present", SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil); err != nil {
		t.Fatalf("a write before the store opened its bucket = %v, want nil: the store writes nothing and its caller is answered", err)
	}

	known.BucketPresent(ctx)
	testwait.Eventually(t, "the store to open the bucket after BucketPresent", known.Opened)
	if _, ok := known.Get("ses_before_present"); ok {
		t.Fatal("the write made before the store opened its bucket is in the bucket, want nothing written")
	}
	if err := register(t, known, KnownSession{SessionID: "ses_after_present"}); err != nil {
		t.Fatalf("a record after the store opened its bucket: %v", err)
	}
	if _, ok := known.Get("ses_after_present"); !ok {
		t.Fatal("control: the write after the store opened its bucket is not there, so the check above says nothing")
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOpenStoreFollowsItsBucketCreatedAgainWithNoWord(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	known := presentStore(t, uri)
	testwait.Eventually(t, "the store to open its provisioned bucket", known.Opened)
	ended := func() bool { w := known.watch(); return w != nil && w.Err() != nil }
	operator := testnats.Connect(t, uri)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	testwait.Eventually(t, "the store's watcher to end after the bucket was deleted", ended)
	config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket, as `envoy-infra buckets` would: %v", err)
	}
	testwait.Eventually(t, "the open store to follow its recreated bucket", func() bool { return !ended() })
	record := `{"session_id":"ses_written_elsewhere","last_seen":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	if _, err := kv.Put("ses_written_elsewhere", []byte(record)); err != nil {
		t.Fatalf("write a record through another connection: %v", err)
	}
	testwait.Eventually(t, "the store to cache the record written to the recreated bucket", func() bool {
		_, ok := known.cached("ses_written_elsewhere")
		return ok
	})
	if err := register(t, known, KnownSession{SessionID: "ses_own_write"}); err != nil {
		t.Fatalf("the store's own write to the bucket created again: %v", err)
	}
}

func TestAStoreWhoseBucketWasDeletedUnderItAnswersAsNotOpen(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	fake := clocktest.New(time.Now())
	const probeInterval = time.Second
	known := presentStore(t, uri,
		withKnownSessionWatch(kvwatch.WithNow(fake.Now), kvwatch.WithStreamProbeEvery(probeInterval),
			kvwatch.WithAfterFunc(func(delay time.Duration, f func()) kvwatch.Timer {
				return fake.AfterFunc(delay, f)
			})))
	testwait.Until(t, "the store to open its provisioned bucket", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	fake.AwaitArmedAt(t, "the stream probe to be armed", fake.Now().Add(probeInterval))
	ctx := testwait.Context(t)
	admission, err := known.AdmitRegistration(ctx, "ses_before_delete", "principal-a", nil, nil)
	if err != nil {
		t.Fatalf("control: a registration's admission with the bucket there = %v, want nil", err)
	}
	if err := known.RecordRegistrationWithin(ctx, admission, KnownSession{SessionID: "ses_before_delete", Principal: "principal-a"}, nil); err != nil {
		t.Fatalf("control: a registration's write with the bucket there = %v, want nil", err)
	}
	if _, found, err := known.Read(ctx, "ses_before_delete"); err != nil || !found {
		t.Fatalf("control: the leader read with the bucket there = found %t, %v; want the record", found, err)
	}
	beforeDelete, err := known.AdmitRegistration(ctx, "ses_after_delete", "principal-a", nil, nil)
	if err != nil {
		t.Fatalf("control: the admission for the write after the delete = %v, want nil before the delete", err)
	}

	operator := testnats.Connect(t, uri)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	fake.Advance(probeInterval)
	testwait.Eventually(t, "the probe to stop following the deleted stream", func() bool {
		return !known.watch().Following()
	})
	admission, err = known.AdmitRegistration(ctx, "ses_after_delete", "principal-a", nil, nil)
	if !errors.Is(err, ErrKnownSessionsUnavailable) || !admission.notOpen {
		t.Fatalf("a registration's admission over the deleted bucket = %+v, %v; want a not-open admission and %v", admission, err, ErrKnownSessionsUnavailable)
	}
	if err := known.RecordRegistrationWithin(ctx, beforeDelete, KnownSession{SessionID: "ses_after_delete", Principal: "principal-a"}, nil); !errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Fatalf("a registration's write admitted before the delete, over the deleted bucket = %v, want %v", err, ErrKnownSessionsUnavailable)
	}
	if err := known.ReconcileTopicsWithin(ctx, "ses_after_delete", SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil); err != nil {
		t.Fatalf("a write that keeps the stored principal, over the deleted bucket = %v, want nil: the store writes nothing and its caller is answered", err)
	}
	if err := known.TouchWithin(ctx, "ses_before_delete", registrationNaming(), nil); err != nil {
		t.Fatalf("a clean stop's write over the deleted bucket = %v, want nil", err)
	}
	if _, _, err := known.Read(ctx, "ses_before_delete"); !errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Fatalf("the leader read over the deleted bucket = %v, want %v", err, ErrKnownSessionsUnavailable)
	}
}
