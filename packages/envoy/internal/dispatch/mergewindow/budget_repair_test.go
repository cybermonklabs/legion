package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func groupLoad(count int) func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
	return func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		s := mergewindow.Snapshot{Repo: repo}
		for n := 1; n <= count; n++ {
			s.MergeGroups = append(s.MergeGroups, fmt.Sprintf("%040x", n))
		}
		return s, nil
	}
}

func TestPostAttemptsShareInstallationBudgetRollingHour(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	h.Evaluator.Load = groupLoad(501)
	start := h.Clock.Now()
	other := replica(h.Evaluator)
	other.GitHub = h.GitHubClient()
	other.Repos = []string{"o/other"}
	for n := range 7 {
		e := h.Evaluator
		if n%2 == 1 {
			e = other
		}
		e.Pass(t.Context())
		if n < 6 {
			h.Clock.Advance(time.Minute)
		}
	}
	if n := h.GitHub.Attempts(); n != 400 {
		t.Fatalf("rolling hour attempted %d, want 400", n)
	}
	h.Clock.Advance(start.Add(time.Hour - time.Nanosecond).Sub(h.Clock.Now()))
	other.Pass(t.Context())
	if n := h.GitHub.Attempts(); n != 400 {
		t.Fatalf("before hour boundary attempted %d, want 400", n)
	}
	h.Clock.Advance(time.Nanosecond)
	other.Pass(t.Context())
	if n := h.GitHub.Attempts(); n != 460 {
		t.Fatalf("at hour boundary attempted %d, want 460", n)
	}
}

func TestPostAttemptsShareInstallationBudgetLocallyHeld(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	limits := ratelimit.New(h.Store.Pool)
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithLimits(limits))
	// Cache the scoped writer without posting, so the hold stops the write, not the mint.
	h.Evaluator.Load = groupLoad(0)
	h.Pass()
	h.Evaluator.Load = groupLoad(1)
	if err := limits.Record(t.Context(), githubapp.InstallationScope(1), time.Hour); err != nil {
		t.Fatal(err)
	}
	h.Pass()
	if n := h.GitHub.Attempts(); n != 0 {
		t.Fatalf("a local hold sent %d writes", n)
	}
	var reserved int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != 0 {
		t.Fatalf("a request never sent consumed %d attempts", reserved)
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `delete from github_rate_limits`); err != nil {
		t.Fatal(err)
	}
	h.Clock.Advance(time.Hour)
	h.Pass()
	if n := h.GitHub.Attempts(); n != 1 {
		t.Fatalf("after local hold ended: %d writes, want 1", n)
	}
}

func TestRejectedWriterStopsTheBatchAndTheRetryUsesANewWriter(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.Load = groupLoad(3)
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnauthorized, 1)
	retry := h.Pass()
	if n := h.GitHub.Attempts(); n != 1 {
		t.Fatalf("after the writer is rejected, sent %d writes, want only the rejected one", n)
	}
	var reserved int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil || reserved != 1 {
		t.Fatalf("the rejected attempt must stay charged: count=%d, err=%v", reserved, err)
	}
	if !retry.After(h.Clock.Now()) {
		t.Fatalf("writer retry was not deferred: %s", retry)
	}
	h.Pass()
	if n := h.GitHub.Attempts(); n != 1 {
		t.Fatalf("before the retry, sent %d writes, want 1", n)
	}
	h.Clock.Advance(retry.Sub(h.Clock.Now()))
	h.Pass()
	if attempted, posted := h.GitHub.Attempts(), len(h.Posted()); attempted != 4 || posted != 3 {
		t.Fatalf("a fresh writer did not recover the batch: %d attempts and %d accepted, want 4 and 3", attempted, posted)
	}
}
