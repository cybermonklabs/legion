package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// Log the first three read errors and summarize further failures as a total.
func TestReadErrorsLogsTheFirstAndATotalPastThem(t *testing.T) {
	const limit = 3
	for _, failures := range []int{1, limit, limit + 2} {
		var buf logtest.Buffer
		errs := readErrors{name: "probe", lg: log.New(&buf, "", 0)}
		for i := range failures {
			errs.add(fmt.Errorf("failure %d", i+1))
		}
		if got := errs.done(); got != failures {
			t.Fatalf("done() = %d after %d failures", got, failures)
		}
		lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
		logged := 0
		for i := range failures {
			for _, l := range lines {
				if strings.Contains(l, fmt.Sprintf("failure %d", i+1)) {
					logged++
					if i >= limit {
						t.Errorf("%d failures: failure %d is logged, past the first %d", failures, i+1, limit)
					}
				}
			}
		}
		if logged != min(failures, limit) {
			t.Errorf("%d failures: %d logged, want %d", failures, logged, min(failures, limit))
		}
		totals := len(lines) - logged
		if failures <= limit {
			if totals != 0 {
				t.Errorf("%d failures: %d lines besides the failures, want no total:\n%s", failures, totals, buf.String())
			}
			continue
		}
		last := lines[len(lines)-1]
		if totals != 1 || !strings.Contains(last, "probe") || !strings.Contains(last, strconv.Itoa(failures)) {
			t.Errorf("%d failures: want one last line that names the probe and the count:\n%s", failures, buf.String())
		}
	}
}

func TestPollCountsEveryFailedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf logtest.Buffer
		calls := 0
		from := time.Now()
		failed := poll(t.Context(), from, from.Add(30*time.Millisecond), time.Millisecond, "probe", log.New(&buf, "", 0), func(context.Context) error {
			calls++
			if calls%2 == 0 {
				return nil
			}
			return errors.New("relation does not exist")
		})
		if calls != 31 || failed != 16 {
			t.Fatalf("%d failed of %d reads, want 16 of 31", failed, calls)
		}
		if logged := strings.Count(buf.String(), "relation does not exist"); logged != 3 {
			t.Fatalf("failure logged %d times, want 3", logged)
		}
	})
}

func TestPollStopsUncountedWhenTheContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf logtest.Buffer
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		from := time.Now()
		failed := poll(ctx, from, from.Add(time.Hour), time.Millisecond, "probe", log.New(&buf, "", 0), func(context.Context) error {
			calls++
			cancel()
			return context.Canceled
		})
		if failed != 0 || calls != 1 || buf.Len() != 0 {
			t.Fatalf("%d failed of %d reads, log %q: want one read, not counted, nothing logged", failed, calls, buf.String())
		}
	})
}

func TestPollSkipsTheSlotsASlowReadOverran(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		var arrivals []time.Duration
		failed := poll(t.Context(), from, from.Add(60*time.Millisecond), 10*time.Millisecond, "probe", log.New(&logtest.Buffer{}, "", 0), func(context.Context) error {
			arrivals = append(arrivals, time.Since(from))
			time.Sleep(25 * time.Millisecond)
			return nil
		})
		want := []time.Duration{0, 25 * time.Millisecond, 50 * time.Millisecond}
		if failed != 0 || !slices.Equal(arrivals, want) {
			t.Fatalf("arrivals %v (%d failed), want %v and none failed", arrivals, failed, want)
		}
	})
}
