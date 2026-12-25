package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func newGroupEvaluator(t *testing.T, database *store.Store, c *clocktest.Fake, count int) (*mergewindow.Evaluator, *mergewindowtest.GitHub) {
	t.Helper()
	github, client := mergewindowtest.NewPublicationGitHub(t)
	return &mergewindow.Evaluator{
		Pool: database.Pool, GitHub: client, Repos: []string{mergewindowtest.Repo},
		Clock: c, Load: groupLoad(count),
	}, github
}

func TestPostAttemptsShareInstallationBudgetRollingHour(t *testing.T) {
	database := storetest.Open(t)
	c := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	evaluator, github := newGroupEvaluator(t, database, c, 2*mergewindow.PostsPerHour)
	start := c.Now()
	other := replica(evaluator)
	otherGitHub, otherClient := mergewindowtest.NewPublicationGitHub(t)
	other.GitHub = otherClient
	other.Repos = []string{"o/other"}
	passes := mergewindow.PostsPerHour/mergewindow.PostsPerMinute + 1
	for n := range passes {
		e := evaluator
		if n%2 == 1 {
			e = other
		}
		e.Pass(t.Context())
		if n < passes-1 {
			c.Advance(time.Minute)
		}
	}
	if n := github.Attempts() + otherGitHub.Attempts(); n != mergewindow.PostsPerHour {
		t.Fatalf("rolling hour attempted %d, want %d", n, mergewindow.PostsPerHour)
	}
	var retryAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select retry_at from merge_window_passes where repo='o/r'`).Scan(&retryAt); err != nil {
		t.Fatal(err)
	}
	if want := start.Add(time.Hour); !retryAt.Equal(want) {
		t.Fatalf("the hour of %d attempts retries at %v, want %v", mergewindow.PostsPerHour, retryAt, want)
	}
	c.Advance(start.Add(time.Hour - time.Nanosecond).Sub(c.Now()))
	if next := other.Pass(t.Context()); !next.Equal(retryAt) {
		t.Fatalf("before the hour boundary the replica retries at %v, want %v", next, retryAt)
	}
	if n := github.Attempts() + otherGitHub.Attempts(); n != mergewindow.PostsPerHour {
		t.Fatalf("before hour boundary attempted %d, want %d", n, mergewindow.PostsPerHour)
	}
	c.Advance(time.Nanosecond)
	if next, want := other.Pass(t.Context()), start.Add(time.Hour+time.Minute); !next.Equal(want) {
		t.Fatalf("at the hour boundary the next minute retries at %v, want %v", next, want)
	}
	if n, want := github.Attempts()+otherGitHub.Attempts(), mergewindow.PostsPerHour+mergewindow.PostsPerMinute; n != want {
		t.Fatalf("at hour boundary attempted %d, want %d", n, want)
	}

	for _, row := range []struct {
		name         string
		hour, minute time.Duration
	}{
		{name: "minute_limit_expires_last", hour: 30 * time.Second, minute: 50 * time.Second},
		{name: "hour_limit_expires_last", hour: 50 * time.Second, minute: 30 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			c := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			evaluator, github := newGroupEvaluator(t, database, c, 1)
			other := replica(evaluator)
			otherGitHub, otherClient := mergewindowtest.NewPublicationGitHub(t)
			other.GitHub = otherClient
			other.Repos = []string{"o/other"}
			start := c.Now()
			if _, err := database.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
				select 'installation:1', $1 from generate_series(1, $2)`,
				start.Add(-time.Hour+row.hour), mergewindow.PostsPerHour-mergewindow.PostsPerMinute); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at)
				select 'installation:1', $1 from generate_series(1, $2)`,
				start.Add(-time.Minute+row.minute), mergewindow.PostsPerMinute); err != nil {
				t.Fatal(err)
			}
			want := start.Add(max(row.hour, row.minute))
			for n, candidate := range []*mergewindow.Evaluator{evaluator, other} {
				if due := candidate.Pass(t.Context()); !due.Equal(want) {
					t.Fatalf("replica %d returned retry %v, want the later limiting expiry %v", n, due, want)
				}
			}
			if n := github.Attempts() + otherGitHub.Attempts(); n != 0 {
				t.Fatalf("exhausted shared bounds sent %d attempts, want none", n)
			}
			c.Set(start.Add(min(row.hour, row.minute)))
			if due := other.Pass(t.Context()); !due.Equal(want) {
				t.Fatalf("after the earlier limit expires retry = %v, want %v", due, want)
			}
			c.Set(want.Add(-time.Nanosecond))
			other.Pass(t.Context())
			if n := github.Attempts() + otherGitHub.Attempts(); n != 0 {
				t.Fatalf("before the later limiting expiry sent %d attempts, want none", n)
			}
			c.Set(want)
			other.Pass(t.Context())
			if n := github.Attempts() + otherGitHub.Attempts(); n != 1 {
				t.Fatalf("at the later limiting expiry sent %d attempts, want one", n)
			}
			evaluator.Pass(t.Context())
			if n := github.Attempts() + otherGitHub.Attempts(); n != 2 {
				t.Fatalf("the other replica could not use the freed shared budget: %d attempts, want two", n)
			}
		})
	}
}

func TestPostAttemptsShareInstallationBudgetLocallyHeld(t *testing.T) {
	database := storetest.Open(t)
	c := clocktest.Held()
	evaluator, github := newGroupEvaluator(t, database, c, 0)
	limits := ratelimit.New(database.Pool)
	githubapp.WithLimits(limits)(evaluator.GitHub)
	evaluator.Pass(t.Context())
	other := replica(evaluator)
	otherGitHub, otherClient := mergewindowtest.NewPublicationGitHub(t)
	githubapp.WithLimits(limits)(otherClient)
	other.GitHub = otherClient
	other.Repos = []string{"o/other"}
	other.Pass(t.Context())
	evaluator.Load = groupLoad(1)
	other.Load = evaluator.Load
	if _, err := limits.Record(t.Context(), githubapp.InstallationScope(1), time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatal(err)
	}
	evaluator.Pass(t.Context())
	other.Pass(t.Context())
	if n := github.Attempts() + otherGitHub.Attempts(); n != 0 {
		t.Fatalf("a local hold sent %d writes", n)
	}
	var reserved int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != 0 {
		t.Fatalf("a request never sent consumed %d attempts", reserved)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from github_rate_limits`); err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Hour)
	evaluator.Pass(t.Context())
	other.Pass(t.Context())
	if n := github.Attempts() + otherGitHub.Attempts(); n != 2 {
		t.Fatalf("after the local hold ended the replicas sent %d writes, want 2", n)
	}
	if first, second := github.Attempts(), otherGitHub.Attempts(); first != 1 || second != 1 {
		t.Fatalf("after the local hold ended the replicas sent %d and %d writes, want one each", first, second)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != 2 {
		t.Fatalf("the two sent writes consumed %d shared attempts, want 2", reserved)
	}
}

func TestRejectedWriterStopsTheBatchAndTheRetryUsesANewWriter(t *testing.T) {
	database := storetest.Open(t)
	c := clocktest.Held()
	evaluator, github := newGroupEvaluator(t, database, c, 3)
	github.RefuseWrites(http.MethodPost, http.StatusUnauthorized, 1)
	retry := evaluator.Pass(t.Context())
	if n := github.Attempts(); n != 1 {
		t.Fatalf("after the writer is rejected, sent %d writes, want only the rejected one", n)
	}
	var reserved int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts`).Scan(&reserved); err != nil || reserved != 1 {
		t.Fatalf("the rejected attempt must stay charged: count=%d, err=%v", reserved, err)
	}
	if !retry.After(c.Now()) {
		t.Fatalf("writer retry was not deferred: %s", retry)
	}
	evaluator.Pass(t.Context())
	if n := github.Attempts(); n != 1 {
		t.Fatalf("before the retry, sent %d writes, want 1", n)
	}
	c.Advance(retry.Sub(c.Now()))
	evaluator.Pass(t.Context())
	if attempted, posted := github.Attempts(), len(github.Posted()); attempted != 4 || posted != 3 {
		t.Fatalf("a fresh writer did not recover the batch: %d attempts and %d accepted, want 4 and 3", attempted, posted)
	}
}
