package session

import (
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pastAnyRun is a span no run of a test binary reaches: half the longest time.Duration, about 146
// years, so the store's doubling of a retry's wait after a failed attempt (repairUntilStopped's
// min(2*wait, retryMax)) cannot overflow it.
const pastAnyRun = time.Duration(math.MaxInt64 / 2)

// retryPastTheRun is a known-session store's retry wait (withKnownSessionRetry) that no run of t's
// binary reaches (retryPast). A row whose subject is something other than the retry, BucketPresent
// or the watcher, then passes only on that subject: a retry the run could reach, as a fixed hour is
// under a deadline more than an hour away and a day is under -timeout 0, would open or follow the
// bucket on its own while the row's shared wait still waits.
func retryPastTheRun(t *testing.T) time.Duration {
	t.Helper()
	deadline, ok := t.Deadline()
	retry, past := retryPast(time.Until(deadline), ok)
	if !past {
		t.Fatalf("the test binary's deadline, %s, is too far away for a retry wait an hour past it: the store doubles a retry wait (repairUntilStopped), so it may be at most pastAnyRun (%v); run with a shorter -timeout, or -timeout 0", deadline.Format(time.RFC3339), pastAnyRun)
	}
	return retry
}

// retryPast is a retry wait an hour past a deadline left away, and pastAnyRun when there is no
// deadline (hasDeadline false, as under -timeout 0). past is false when that hour would put the
// wait above pastAnyRun, the longest wait whose doubling does not overflow time.Duration.
func retryPast(left time.Duration, hasDeadline bool) (retry time.Duration, past bool) {
	if !hasDeadline {
		return pastAnyRun, true
	}
	if left > pastAnyRun-time.Hour {
		return 0, false
	}
	return left + time.Hour, true
}

// A known-session store's retry wait for a row is an hour past the binary's deadline whenever a
// wait the store can double without overflow can be, and is refused only when none can.
func TestARetryPastTheRunIsPastEveryDeadline(t *testing.T) {
	t.Parallel()
	for _, left := range []time.Duration{0, 10 * time.Minute, pastAnyRun - time.Hour, pastAnyRun - time.Hour + 1, 2000000 * time.Hour, 2562047 * time.Hour, math.MaxInt64} {
		got, past := retryPast(left, true)
		switch {
		case !past && pastAnyRun-left >= time.Hour:
			t.Errorf("retryPast(%v) refused a deadline that a wait of at most pastAnyRun can be an hour past", left)
		case past && (pastAnyRun-left < time.Hour || got != left+time.Hour || got <= 0 || got > pastAnyRun):
			t.Errorf("retryPast(%v) = %v: not an hour past the deadline, or above pastAnyRun (%v), which the store's doubling overflows", left, got, pastAnyRun)
		}
	}
	if got, past := retryPast(0, false); !past || got != pastAnyRun {
		t.Errorf("retryPast under -timeout 0 = %v, %t; want pastAnyRun (%v), true", got, past, pastAnyRun)
	}
}

// A store whose open found its bucket missing opens it as soon as the listener says a read found
// the bucket there (BucketPresent), not at its retry's next attempt. The retry's waits here are
// past any run (retryPastTheRun), standing in for the five-minute cap the production retry backs
// off to: the store stays unopened for the whole control window once the bucket is created, and
// opens once BucketPresent wakes it, with nothing else to open it while the row runs. Without
// BucketPresent nothing but its retry or a connection event wakes such a store, so it writes no
// record for up to five minutes after /healthz reads the bucket there. A write while the bucket is
// missing answers nil and writes nothing: the listener serves without the bucket.
func TestAStoreWhoseBucketWasMissingOpensWhenToldItIsThere(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	retry := retryPastTheRun(t)
	known, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(retry, retry))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() || !known.bucketMissing.Load() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so this test says nothing", known.Opened(), known.bucketMissing.Load())
	}
	bustest.ProvisionURL(t, uri, 1)
	// No shared wait: an absence control; only the store's retry, which no run reaches
	// (retryPastTheRun), would open it in the span.
	if testwait.Holds(2*time.Second, 50*time.Millisecond, known.Opened) {
		t.Fatal("control: the store opened the created bucket on its own, with its retry past the run, so this test says nothing about BucketPresent")
	}
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: "ses_before_present"}, nil); err != nil {
		t.Fatalf("a write before the store opened its bucket = %v, want nil: the store writes nothing and its caller is answered", err)
	}

	known.BucketPresent(testwait.Context(t))
	testwait.Until(t, "the store to open its bucket after BucketPresent, with the bucket there (the last read is whether it had)", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	if _, ok := known.Get("ses_before_present"); ok {
		t.Fatal("the write made before the store opened its bucket is in the bucket, want nothing written")
	}
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: "ses_after_present"}, nil); err != nil {
		t.Fatalf("a record after the store opened its bucket: %v", err)
	}
	if _, ok := known.Get("ses_after_present"); !ok {
		t.Fatal("control: the write after the store opened its bucket is not there, so the check above says nothing")
	}
}

// A store that opened its bucket needs no word from the listener when the bucket is deleted under
// it and created again: its watcher follows the new bucket by itself, with its retry's waits past
// any run (retryPastTheRun) so nothing else moves it, and BucketPresent leaves such a store alone.
// This is why BucketPresent wakes only a store that never opened its bucket.
func TestAnOpenStoreFollowsItsBucketCreatedAgainWithNoWord(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	conn := testnats.Connect(t, uri)
	retry := retryPastTheRun(t)
	known, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(retry, retry))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the store to open its provisioned bucket (the last read is whether it had)", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	ended := func() bool { w := known.watch(); return w != nil && w.Err() != nil }
	operator := testnats.Connect(t, uri)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	testwait.Until(t, "the store's watcher to end after its bucket was deleted (the last read is whether it had)", func() (bool, bool) {
		gone := ended()
		return gone, gone
	})
	config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket, as `envoy-infra buckets` would: %v", err)
	}
	testwait.Until(t, "the open store's watcher to follow its bucket created again, with no word from the listener (the last read is whether it still read ended)", func() (bool, bool) {
		gone := ended()
		return gone, !gone
	})
	record := `{"session_id":"ses_written_elsewhere","last_seen":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	if _, err := kv.Put("ses_written_elsewhere", []byte(record)); err != nil {
		t.Fatalf("write a record through another connection: %v", err)
	}
	testwait.Until(t, "the store's copy to take a record written to the bucket created again (the last read is whether it had)", func() (bool, bool) {
		_, ok := known.cached("ses_written_elsewhere")
		return ok, ok
	})
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: "ses_own_write"}, nil); err != nil {
		t.Fatalf("the store's own write to the bucket created again: %v", err)
	}
}

// A store whose bucket is deleted under its watcher answers as a store whose bucket is not open:
// a registration's admission and its write are ErrKnownSessionsUnavailable, which the registration
// route admits with a warning, a write that keeps the stored principal answers nil, and the
// handover gate's read is ErrKnownSessionsUnavailable too. A deleted bucket stays missing until the
// operator creates it (envoy-infra buckets), so answering any of these as a failure of the
// principal (ErrPrincipalUnrecorded) would refuse every registration with a 503 for all that time,
// where the listener serves without the bucket.
func TestAStoreWhoseBucketWasDeletedUnderItAnswersAsNotOpen(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	bustest.ProvisionURL(t, uri, 1)
	conn := testnats.Connect(t, uri)
	known, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), withKnownSessionRetry(time.Hour, time.Hour))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the store to open its provisioned bucket", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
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
	testwait.Until(t, "the store's watcher to end after its bucket was deleted", func() (string, bool) {
		w := known.watch()
		if w == nil {
			return "no watcher", false
		}
		if err := w.Err(); err != nil {
			return err.Error(), true
		}
		return "the watcher is still running", false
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
