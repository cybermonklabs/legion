package githubapp

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestLimitRecordContextEndsABlockedWriteOnItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "")
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		type valueKey struct{}
		caller, cancelCaller := context.WithCancel(context.WithValue(context.Background(), valueKey{}, "kept"))
		defer cancelCaller()
		started := time.Now()
		record, cancelRecord := client.limitRecordContext(caller)
		defer cancelRecord()
		ended := make(chan error, 1)
		go func() {
			<-record.Done()
			ended <- record.Err()
		}()

		cancelCaller()
		synctest.Wait()
		select {
		case err := <-ended:
			t.Fatalf("the caller's cancellation ended the blocked ledger write: %v", err)
		default:
		}
		if got := record.Value(valueKey{}); got != "kept" {
			t.Fatalf("the ledger context lost the caller's value: %v", got)
		}
		deadline, bounded := record.Deadline()
		if !bounded || deadline.Sub(started) != LimitRecordTimeout {
			t.Fatalf("the ledger context's deadline is %v (bounded=%v), want exactly %s after %v", deadline, bounded, LimitRecordTimeout, started)
		}

		time.Sleep(LimitRecordTimeout - time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-ended:
			t.Fatalf("the blocked ledger write ended before its %s budget: %v", LimitRecordTimeout, err)
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-ended:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the blocked ledger write ended with %v, want DeadlineExceeded", err)
			}
		default:
			t.Fatal("the ledger context's own timeout did not end the blocked write")
		}
		if cause := context.Cause(record); !errors.Is(cause, context.DeadlineExceeded) {
			t.Fatalf("the ledger context's cause is %v, want DeadlineExceeded", cause)
		}
	})
}

func TestLimitRecordContextEndsAtItsRequestsLimit(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "")
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	caller, leave := context.WithCancel(t.Context())
	defer leave()
	request, end := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(caller)
	defer end()
	record, endRecord := client.limitRecordContext(request)
	defer endRecord()
	leave()
	if err := record.Err(); err != nil {
		t.Fatalf("the ledger write ended as its client left: %v", err)
	}
	runs.Advance(10 * time.Minute)
	if err := record.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the ledger write at its request's limit: %v, want its deadline passed", err)
	}
}
