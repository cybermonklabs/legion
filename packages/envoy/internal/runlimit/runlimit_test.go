package runlimit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/runlimit"
)

func TestDetachedWorkKeepsTheOriginalLimitThroughAnotherDetach(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	client, leave := context.WithCancel(t.Context())
	request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(client)
	defer endRequest()
	runs.Advance(8 * time.Minute)
	first, endFirst := runlimit.Outliving(request)
	defer endFirst()
	leave()
	endRequest()
	runs.Advance(time.Minute)
	second, endSecond := runlimit.Outliving(first)
	defer endSecond()
	runs.Set(start.Add(10*time.Minute - time.Nanosecond))
	for name, work := range map[string]context.Context{"first": first, "second": second} {
		if err := work.Err(); err != nil {
			t.Errorf("%s work ended before the request's limit: %v", name, err)
		}
	}
	runs.Advance(time.Nanosecond)
	for name, work := range map[string]context.Context{"first": first, "second": second} {
		if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s work at the request's limit: %v, want deadline exceeded", name, err)
		}
	}
}

func TestDetachedWorkKeepsItsShorterBoundAndItsRequestsLimit(t *testing.T) {
	t.Parallel()
	for _, remaining := range []time.Duration{time.Second, time.Minute} {
		t.Run(remaining.String(), func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			runs := clocktest.New(start)
			request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
			defer endRequest()
			runs.Advance(10*time.Minute - remaining)
			work, endWork := runlimit.OutlivingFor(request, runs, 5*time.Second)
			defer endWork()
			bound := min(remaining, 5*time.Second)
			runs.Advance(bound - time.Nanosecond)
			if err := work.Err(); err != nil {
				t.Fatalf("detached work ended before its bound: %v", err)
			}
			runs.Advance(time.Nanosecond)
			if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("detached work at its bound: %v, want deadline exceeded", err)
			}
		})
	}
}

func TestWorkBegunAfterItsRequestsLimitHasAlreadyEnded(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
	defer endRequest()
	runs.Advance(10 * time.Minute)
	within, endWithin := runlimit.Within(request, context.Background())
	defer endWithin()
	outliving, endOutliving := runlimit.Outliving(request)
	defer endOutliving()
	outlivingFor, endOutlivingFor := runlimit.OutlivingFor(request, runs, 5*time.Second)
	defer endOutlivingFor()
	for name, work := range map[string]context.Context{"Within": within, "Outliving": outliving, "OutlivingFor": outlivingFor} {
		if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s work begun after the request's limit: %v, want deadline exceeded", name, err)
		}
	}
}

func TestSettlementBegunAfterItsRequestsLimitUsesItsOwnBound(t *testing.T) {
	t.Parallel()
	for _, ended := range []string{"at its bound", "by its owner"} {
		t.Run(ended, func(t *testing.T) {
			t.Parallel()
			start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
			runs := clocktest.New(start)
			type recordKey struct{}
			client, leave := context.WithCancel(context.WithValue(t.Context(), recordKey{}, "record"))
			request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(client)
			defer endRequest()
			runs.Advance(10 * time.Minute)
			leave()
			settling, endSettling := runlimit.SettlingFor(request, runs, 5*time.Second)
			defer endSettling()
			if got := settling.Value(recordKey{}); got != "record" {
				t.Errorf("settlement record value = %v, want record", got)
			}
			if limit, limited := runlimit.Of(settling); limited {
				t.Errorf("settlement still carries its request's limit %v", limit.Until)
			}
			runs.Advance(5*time.Second - time.Nanosecond)
			if err := settling.Err(); err != nil {
				t.Fatalf("settlement ended before its own bound: %v", err)
			}
			want := context.DeadlineExceeded
			if ended == "by its owner" {
				endSettling()
				want = context.Canceled
			} else {
				runs.Advance(time.Nanosecond)
			}
			if err := settling.Err(); !errors.Is(err, want) {
				t.Errorf("settlement ended by %s: %v, want %v", ended, err, want)
			}
		})
	}
}

func TestALimitLeavesAnOperationsOwnDeadlineVisible(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	want := time.Now().Add(time.Minute)
	operation, endOperation := context.WithDeadline(context.Background(), want)
	defer endOperation()
	limited, endLimit := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(operation)
	defer endLimit()
	if at, shown := limited.Deadline(); !shown || !at.Equal(want) {
		t.Fatalf("visible deadline = %s (%t), want the operation's minute", at, shown)
	}
}

func TestWorkWithoutARequestLimitKeepsItsOwnLifetime(t *testing.T) {
	t.Parallel()
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	work, end := runlimit.Within(context.Background(), parent)
	defer end()
	if work != parent {
		t.Fatal("work without a request limit changed context")
	}
	cancelParent()
	if !errors.Is(work.Err(), context.Canceled) {
		t.Fatalf("work after its own cancellation: %v", work.Err())
	}
}
