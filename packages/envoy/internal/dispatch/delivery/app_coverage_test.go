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
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	unblock()
	if got := repositories.Load(); got != 1 {
		t.Fatalf("the canceled pass started %d repository listings, want one", got)
	}
	CheckProjectAppCoverage(ctx, now, pool, client(), log, "ci reconcile")
	if a, b := inventories.Load(), repositories.Load(); a != 2 || b != 2 {
		t.Fatalf("the retry after cancellation took the totals to %d App listings and %d repository listings, want two of each", a, b)
	}
}
