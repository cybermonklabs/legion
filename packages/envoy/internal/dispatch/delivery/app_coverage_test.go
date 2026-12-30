package delivery

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAppCoverageRetriesAfterTheReservationExpiresAndAListingFails(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PRESENT", "Present", "acme/widgets")
	fake := newFakeGitHub(t)
	var listings atomic.Int32
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/app/installations" {
			if listings.Add(1) == 1 {
				http.Error(w, "failed to list installations", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"id":1,"permissions":{"contents":"read"}}]`))
			return
		}
		fake.mux.ServeHTTP(w, req)
	}})
	now := time.Now()
	log := slog.New(&logtest.Recorder{})
	if _, err := pool.Exec(ctx, `
		insert into github_app_coverage (app_client_id, reserved_until)
		values ($1, statement_timestamp() + interval '1 hour')`, client.AppClientID()); err != nil {
		t.Fatal(err)
	}
	CheckProjectAppCoverage(ctx, now, pool, client, log, "dispatch: CI-results repair")
	if got := listings.Load(); got != 0 {
		t.Fatalf("while another caller held the reservation, sent %d App listings, want zero", got)
	}
	if _, err := pool.Exec(ctx, `
		update github_app_coverage set reserved_until = statement_timestamp() - interval '1 hour'
		where app_client_id = $1`, client.AppClientID()); err != nil {
		t.Fatal(err)
	}
	CheckProjectAppCoverage(ctx, now, pool, client, log, "dispatch: CI-results repair")
	if got := listings.Load(); got != 1 {
		t.Fatalf("after the reservation expired, sent %d App listings, want one", got)
	}
	CheckProjectAppCoverage(ctx, now, pool, client, log, "ci reconcile")
	if got := listings.Load(); got != 2 {
		t.Fatalf("after the failed listing, sent %d App listings total, want two", got)
	}
	if got := fake.tokenMints.Load(); got != 1 {
		t.Fatalf("the installation without an account name minted %d tokens, want one", got)
	}
}

func TestAppCoverageRetriesAnInterruptedRepositoryScan(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PRESENT", "Present", "acme/widgets")
	fake := newFakeGitHub(t)
	interrupted, cancel := context.WithCancel(ctx)
	defer cancel()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var inventories, repositories atomic.Int32
	client := func() *githubapp.Client {
		t.Helper()
		return newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/app/installations":
				inventories.Add(1)
				_, _ = w.Write([]byte(`[{"id":1,"account":{"login":"Acme"},"permissions":{"contents":"read"}}]`))
				return
			case "/installation/repositories":
				if repositories.Add(1) == 1 {
					cancel()
					<-release
				}
			}
			fake.mux.ServeHTTP(w, req)
		}})
	}
	now := time.Now()
	log := slog.New(&logtest.Recorder{})
	CheckProjectAppCoverage(interrupted, now, pool, client(), log, "dispatch: CI-results repair")
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "ci reconcile")
	if a, b := inventories.Load(), repositories.Load(); a != 1 || b != 1 {
		t.Fatalf("while the canceled caller's repository read was still running, sent %d App listings and %d repository listings, want one of each", a, b)
	}
	unblock()
	testwait.Eventually(t, "the interrupted inventory to release its reservation", func() bool {
		var released bool
		if err := pool.QueryRow(ctx, `select reserved_until is null from github_app_coverage`).Scan(&released); err != nil {
			t.Fatal(err)
		}
		return released
	})
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "ci reconcile")
	if a, b := inventories.Load(), repositories.Load(); a != 2 || b != 2 {
		t.Fatalf("the retry after cancellation took the totals to %d App listings and %d repository listings, want two of each", a, b)
	}
}

func TestAppCoverageRetriesAfterAnInstallationHold(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PRESENT", "Present", "acme/widgets")
	fake := newFakeGitHub(t)
	var inventories, repositories atomic.Int32
	client := func() *githubapp.Client {
		t.Helper()
		return newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/app/installations":
				inventories.Add(1)
				_, _ = w.Write([]byte(`[{"id":1,"account":{"login":"Acme"},"permissions":{"contents":"read"}}]`))
				return
			case "/installation/repositories":
				if repositories.Add(1) == 1 {
					w.Header().Set("Retry-After", "60")
					http.Error(w, "the installation is rate limited", http.StatusTooManyRequests)
					return
				}
			}
			fake.mux.ServeHTTP(w, req)
		}}, githubapp.WithLimits(ratelimit.New(pool)))
	}
	now := time.Now()
	log := slog.New(&logtest.Recorder{})
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "dispatch: CI-results repair")
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "ci reconcile")
	if a, b := inventories.Load(), repositories.Load(); a != 1 || b != 1 {
		t.Fatalf("while the hold stood, sent %d App listings and %d repository listings, want one of each", a, b)
	}
	if tag, err := pool.Exec(ctx, `update github_rate_limits set until = statement_timestamp() - interval '1 second' where scope = $1`, githubapp.InstallationScope(1)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire the installation hold: changed %d rows, %v", tag.RowsAffected(), err)
	}
	if _, err := pool.Exec(ctx, `update github_app_coverage set reserved_until = statement_timestamp() - interval '1 second' where reserved_until is not null`); err != nil {
		t.Fatal(err)
	}
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "ci reconcile")
	if a, b := inventories.Load(), repositories.Load(); a != 2 || b != 2 {
		t.Fatalf("after the installation hold ended, sent %d App listings and %d repository listings, want two of each", a, b)
	}
}
