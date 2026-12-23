package delivery

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProtectedBasesSeedEveryConfiguredRepositoryThroughItsInstallation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 622)
	seedProjectRepository(t, ctx, pool, "PDEF", "Default without issues", "acme/unrostered")
	seedProjectRepository(t, ctx, pool, "PNOA", "No installation", "acme/unreadable")
	if _, err := pool.Exec(ctx, `update issues set repo='acme/issue-override' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,read_at)
		values ('acme/window-only','staging','head','{}',now())`); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation("acme/unreadable", http.StatusNotFound)
	for _, repo := range []struct {
		name, branch string
		installation int64
	}{{"widgets", "main", 1}, {"unrostered", "trunk", 2}, {"issue-override", "integration", 3}, {"unreadable", "main", 0}} {
		full := "acme/" + repo.name
		if repo.installation != 0 {
			fake.handle("GET /repos/"+full+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"id": repo.installation, "app_slug": "delivery-test", "permissions": fake.permissions})
			})
		}
		fake.handle("GET /repos/"+full, func(w http.ResponseWriter, r *http.Request) {
			if id := installationIDFromToken(r); repo.installation == 0 || id != repo.installation {
				t.Errorf("repository %s requested with unauthorized token %q", full, r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mustEncode(t, w, map[string]any{"full_name": full, "default_branch": repo.branch})
		})
	}
	client := fake.newTestClient()
	broker := events.NewBroker()
	for processed := 0; ; processed++ {
		next, err := processProtectedBaseSeed(ctx, pool, client, broker, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if next == nil || next.After(time.Now()) {
			if processed != 5 {
				t.Fatalf("processed %d configured repositories, want 5", processed)
			}
			break
		}
	}
	rows, err := pool.Query(ctx, `select repo || ':' || base_ref from repository_protected_bases
		where repo in ('acme/widgets','acme/unrostered','acme/issue-override','acme/unreadable','acme/window-only')
		and source='github_default' order by repo`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := []string{"acme/issue-override:integration", "acme/unrostered:trunk", "acme/widgets:main", "acme/window-only:staging"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("seeded defaults = %v (%v); want %v", got, err, want)
	}
	var refused bool
	if err := pool.QueryRow(ctx, `select last_error is not null and retry_at is null from repository_protected_base_reads
		where repo='acme/unreadable'`).Scan(&refused); err != nil || !refused {
		t.Fatalf("unreadable repository was not recorded without a retry: %t (%v)", refused, err)
	}
}

func TestProtectedBaseWorkerWakesOnMergeWindowWritesWithoutAnApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	workerCtx, cancel := context.WithCancel(ctx)
	hub := &pglisten.Hub{Owner: "protected base test", Dial: pool.Listener}
	wake := hub.Wake(ProtectedBaseReadsChannel)
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		hub.Run(workerCtx)
	}()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		RunProtectedBaseReads(workerCtx, pool, nil, events.NewBroker(), wake)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "protected base listener to stop", hubDone)
		testwait.Receive(t, "protected base worker to stop", workerDone)
	})
	if _, err := pool.Exec(ctx, `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,read_at)
		values ('acme/window-only','main','head','{}',now())`); err != nil {
		t.Fatal(err)
	}
	await := func(want string) {
		t.Helper()
		testwait.Until(t, "protected default to be "+want, func() (string, bool) {
			var branch string
			err := pool.QueryRow(ctx, `select base_ref from repository_protected_bases
				where repo='acme/window-only' and source='github_default'`).Scan(&branch)
			return branch, err == nil && branch == want
		})
	}
	await("main")
	if _, err := pool.Exec(ctx, `update merge_window_repositories set default_branch='trunk' where repo='acme/window-only'`); err != nil {
		t.Fatal(err)
	}
	await("trunk")
}
