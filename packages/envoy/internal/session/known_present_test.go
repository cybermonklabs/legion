package session

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAStoreWhoseBucketWasMissingOpensWhenToldItIsThere(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	known, err := OpenKnownSessions(t.Context(), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(time.Hour, time.Hour))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() || !known.bucketMissing.Load() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so this test says nothing", known.Opened(), known.bucketMissing.Load())
	}
	bustest.ProvisionURL(t, uri, 1)
	if testwait.Holds(2*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatal("control: the store opened the created bucket on its own, inside its retry's hour, so this test says nothing about BucketPresent")
	}
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_before_present"}, nil); err != nil {
		t.Fatalf("a write before the store opened its bucket = %v, want nil: the store writes nothing and its caller is answered", err)
	}

	known.BucketPresent(context.Background())
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatal("the store did not open its bucket within 10 s of BucketPresent, with the bucket there")
	}
	if _, ok := known.Get("ses_before_present"); ok {
		t.Fatal("the write made before the store opened its bucket is in the bucket, want nothing written")
	}
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_after_present"}, nil); err != nil {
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
	conn := testnats.Connect(t, uri)
	known, err := OpenKnownSessions(t.Context(), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(time.Hour, time.Hour))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatal("the store never opened its provisioned bucket")
	}
	ended := func() bool { w := known.watch(); return w != nil && w.Err() != nil }
	operator := testnats.Connect(t, uri)
	js, err := operator.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, ended) {
		t.Fatal("the store's watcher never ended after its bucket was deleted")
	}
	config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket, as `envoy-infra buckets` would: %v", err)
	}
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool { return !ended() }) {
		t.Fatal("the open store's watcher did not follow its bucket created again, with no word from the listener")
	}
	record := `{"session_id":"ses_written_elsewhere","last_seen":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	if _, err := kv.Put("ses_written_elsewhere", []byte(record)); err != nil {
		t.Fatalf("write a record through another connection: %v", err)
	}
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool { _, ok := known.cached("ses_written_elsewhere"); return ok }) {
		t.Fatal("the store's copy did not take a record written to the bucket created again")
	}
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_own_write"}, nil); err != nil {
		t.Fatalf("the store's own write to the bucket created again: %v", err)
	}
}

func TestAStoreWhoseBucketWasDeletedUnderItAnswersAsNotOpen(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	conn := testnats.Connect(t, uri)
	fake := clocktest.New(time.Now())
	const probeInterval = time.Second
	known, err := OpenKnownSessions(t.Context(), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(time.Hour, time.Hour),
		withKnownSessionWatch(kvwatch.WithNow(fake.Now), kvwatch.WithStreamProbeInterval(probeInterval),
			kvwatch.WithAfterFunc(func(delay time.Duration, f func()) kvwatch.Timer {
				return fake.AfterFunc(delay, f)
			})))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the store to open its provisioned bucket", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	fake.AwaitArmedAt(t, "the stream probe to be armed", fake.Now().Add(probeInterval))
	ctx := context.Background()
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
	js, err := operator.JetStream()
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
	if err := known.RecordWithin(ctx, KnownSession{SessionID: "ses_after_delete"}, nil); err != nil {
		t.Fatalf("a write that keeps the stored principal, over the deleted bucket = %v, want nil: the store writes nothing and its caller is answered", err)
	}
	if err := known.TouchWithin(ctx, "ses_before_delete", nil); err != nil {
		t.Fatalf("a clean stop's write over the deleted bucket = %v, want nil", err)
	}
	if _, _, err := known.Read(ctx, "ses_before_delete"); !errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Fatalf("the leader read over the deleted bucket = %v, want %v", err, ErrKnownSessionsUnavailable)
	}
}
