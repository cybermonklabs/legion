package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedIdentityRepositoryNames(t *testing.T, ctx context.Context, pool *store.Pool, count int) {
	t.Helper()
	for index := range count {
		seedProjectRepository(t, ctx, pool, fmt.Sprintf("ID%d", index+1), "Repository identity", fmt.Sprintf("identity/r%02d", index+1))
	}
}

func identitiesAskedThrough(t *testing.T, ctx context.Context, pool *store.Pool) (name string, at time.Time) {
	t.Helper()
	err := pool.QueryRow(ctx, `select scope, through from delivery_reconcile_progress where step = $1`, repositoryIdentitiesStep).Scan(&name, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return name, at
}

// TestASaveOfTheSettingsKeepsThePlaceInTheRepositoryNames: a save of the delivery settings starts every step of the
// reconcile again that reads by them. The pass over the repository names reads none and goes on where it was.
func TestASaveOfTheSettingsKeepsThePlaceInTheRepositoryNames(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	for step, scope := range map[string]string{repositoryIdentitiesStep: "identity/r07", checksRunsStep: "acme/widgets"} {
		if err := RecordReconcileProgress(ctx, pool, step, scope, now); err != nil {
			t.Fatal(err)
		}
	}
	seedDeliverySettings(t, ctx, pool)
	for step, want := range map[string]string{repositoryIdentitiesStep: "identity/r07", checksRunsStep: ""} {
		if scope, err := ReconcileProgressScope(ctx, pool, step); err != nil || scope != want {
			t.Errorf("after the save the step %s stands at %q, %v, want %q", step, scope, err, want)
		}
	}
}

func TestAReconcilePassResolvesOnlyItsStoredRepositoryNamePage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIdentityRepositoryNames(t, ctx, pool, 26)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	var queries []string
	fake.handle("GET /repos/identity/{repo}", func(w http.ResponseWriter, request *http.Request) {
		name := request.PathValue("repo")
		mu.Lock()
		queries = append(queries, "identity/"+name)
		mu.Unlock()
		index, err := strconv.Atoi(name[1:])
		if err != nil {
			refuseRequest(t, w, "unexpected repository %q", name)
			return
		}
		mustEncode(t, w, map[string]any{"id": 3100 + index, "visibility": "private", "full_name": "NotEvidence/Canonical"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	leases := deliveryTestLeases(t, pool)
	due := time.Unix(1_800_000_000, 0)
	reconcile.leasedPass(ctx, leases, due)
	mu.Lock()
	firstQueries := append([]string(nil), queries...)
	mu.Unlock()
	var want []string
	for index := range 25 {
		want = append(want, fmt.Sprintf("identity/r%02d", index+1))
	}
	if !reflect.DeepEqual(firstQueries, want) {
		t.Fatalf("first leased page read %v, want %v", firstQueries, want)
	}
	if name, _ := identitiesAskedThrough(t, ctx, pool); name != "identity/r25" {
		t.Fatalf("the first pass asked through %q, want identity/r25", name)
	}
	var count, invented, grants int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where repository <> '' or previous_repository <> ''
		or visibility <> 'PRIVATE' or repository_id < 3101 or repository_id > 3125 or observed_at > last_observed_at)
		from github_repository_observations where source = 'repository_authority_rest'`).Scan(&count, &invented); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select (select count(*) from github_repository_generations where visibility is not null) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if count != 25 || invented != 0 || grants != 0 {
		t.Fatalf("first page observations=%d invented=%d grants=%d, want 25,0,0", count, invented, grants)
	}
	reconcile.leasedPass(ctx, leases, due.Add(ReconcileInterval))
	if name, at := identitiesAskedThrough(t, ctx, pool); name != "" || at.IsZero() {
		t.Fatalf("the pass over the last name left %q at %v, want the start of the names", name, at)
	}
	if err := pool.QueryRow(ctx, `select count(distinct queried_repository) from github_repository_observations
		where source = 'repository_authority_rest'`).Scan(&count); err != nil || count != 26 {
		t.Fatalf("second page retained %d query spellings, want 26: %v", count, err)
	}
}

func TestARepositoryNameThatGitHubCannotHaveHoldsUpNoIdentity(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIdentityRepositoryNames(t, ctx, pool, 3)
	claimMarkExec(t, pool, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/0/.git.git', 'url')`,
		seedHeadIssue(t, ctx, pool, 3))
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/identity/{repo}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 3130, "visibility": "private"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileRepositoryIdentities(ctx); err != nil {
		t.Fatalf("read the ids beside a link to no repository: %v", err)
	}
	var stored int
	if err := pool.QueryRow(ctx, `select count(distinct queried_repository) from github_repository_observations`).Scan(&stored); err != nil || stored != 3 {
		t.Errorf("the pass stored the ids of %d repositories, %v; want 3", stored, err)
	}
	if name, at := identitiesAskedThrough(t, ctx, pool); name != "" || at.IsZero() {
		t.Errorf("the pass left %q at %v, want the start of the names", name, at)
	}
}

func TestARepositoryNameThatGitHubCannotHaveEndsAFullPage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	for _, url := range []string{"https://github.com/j/.git.git", "https://github.com/k/behind"} {
		claimMarkExec(t, pool, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
	}
	seedIdentityRepositoryNames(t, ctx, pool, repositoryIdentityBatch-2)
	page, err := refs.RepositoryNames(ctx, pool, "", repositoryIdentityBatch)
	if err != nil || len(page) != repositoryIdentityBatch || page[len(page)-1] != "j/.git" {
		t.Fatalf("the first page is %q, %v; the case needs %d names, the last of them j/.git", page, err, repositoryIdentityBatch)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 3130, "visibility": "private"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	for _, pass := range []struct {
		stored int
		after  string
		behind bool
	}{{repositoryIdentityBatch - 1, "j/.git", false}, {repositoryIdentityBatch, "", true}} {
		if err := reconcile.reconcileRepositoryIdentities(ctx); err != nil {
			t.Fatalf("read the page that asks through %q: %v", pass.after, err)
		}
		var stored int
		var behind bool
		if err := pool.QueryRow(ctx, `select count(distinct queried_repository), coalesce(bool_or(queried_repository = 'k/behind'), false)
			from github_repository_observations`).Scan(&stored, &behind); err != nil || stored != pass.stored || behind != pass.behind {
			t.Errorf("the passes stored the ids of %d repositories, k/behind among them: %t, %v; want %d and %t", stored, behind, err, pass.stored, pass.behind)
		}
		if name, at := identitiesAskedThrough(t, ctx, pool); name != pass.after || at.IsZero() {
			t.Errorf("the pass asked through %q at %v, want %q", name, at, pass.after)
		}
	}
}

func TestRepositoryIdentityResolutionKeepsUnknownNamesAndStoreFailuresRetryable(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIdentityRepositoryNames(t, ctx, pool, 3)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	calls := map[string]int{}
	fake.handle("GET /repos/identity/{repo}", func(w http.ResponseWriter, request *http.Request) {
		name := request.PathValue("repo")
		mu.Lock()
		calls[name]++
		mu.Unlock()
		if name == "r01" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mustEncode(t, w, map[string]any{"id": 3130, "visibility": "public"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	leases := deliveryTestLeases(t, pool)
	due := time.Unix(1_800_000_000, 0)
	reconcile.leasedPass(ctx, leases, due)
	var known, unknown int
	if err := pool.QueryRow(ctx, `select count(*),count(*) filter (where queried_repository = 'identity/r01' or repository_id <= 0)
		from github_repository_observations`).Scan(&known, &unknown); err != nil {
		t.Fatal(err)
	}
	if known != 2 || unknown != 0 {
		t.Fatalf("known=%d unknown-as-evidence=%d, want 2 and 0", known, unknown)
	}
	name, asked := identitiesAskedThrough(t, ctx, pool)
	if name != "" || asked.IsZero() {
		t.Fatalf("an unknown name held the pass at %q, %v", name, asked)
	}
	if _, err := pool.Exec(ctx, `create function refuse_identity_fact() returns trigger language plpgsql as
		$$ begin raise exception 'identity fact fault'; end $$;
		create trigger refuse_identity_fact before insert or update on github_repository_observations
		for each row execute function refuse_identity_fact()`); err != nil {
		t.Fatal(err)
	}
	reconcile.leasedPass(ctx, leases, due.Add(ReconcileInterval))
	if name, at := identitiesAskedThrough(t, ctx, pool); name != "" || !at.Equal(asked) {
		t.Fatalf("a pass that stored no id moved on to %q at %v, want what it was at %v", name, at, asked)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_identity_fact on github_repository_observations;
		drop function refuse_identity_fact()`); err != nil {
		t.Fatal(err)
	}
	reconcile.leasedPass(ctx, leases, due.Add(2*ReconcileInterval))
	mu.Lock()
	unknownCalls := calls["r01"]
	mu.Unlock()
	if unknownCalls != 3 {
		t.Fatalf("unknown name read %d times across three sweeps, want three", unknownCalls)
	}
	if err := pool.QueryRow(ctx, `select count(*) from github_repository_observations`).Scan(&known); err != nil || known != 2 {
		t.Fatalf("repeated unchanged facts made %d observations, want two: %v", known, err)
	}
}

func TestRepositoryIdentityResolutionRespectsTheExistingLeaseAndCancellation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIdentityRepositoryNames(t, ctx, pool, 1)
	fake := newFakeGitHub(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	leases := deliveryTestLeases(t, pool)
	taken, release := make(chan struct{}), make(chan struct{})
	held := make(chan bool, 1)
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	go func() {
		held <- duty.Exclusive(ctx, nil, leases, deliveryReconcileLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the held reconcile lease", taken)
	reconcile.leasedPass(ctx, leases, time.Unix(1_800_000_000, 0))
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("held lease minted %d tokens", mints)
	}
	releaseOnce()
	if !testwait.Receive(t, "the held pass to return", held) {
		t.Fatal("test never held the lease")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	reconcile.leasedPass(cancelled, leases, time.Unix(1_800_000_000, 0).Add(ReconcileInterval))
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("cancelled pass minted %d tokens", mints)
	}
	if name, at := identitiesAskedThrough(t, ctx, pool); name != "" || !at.IsZero() {
		t.Fatalf("a skipped pass asked through %q at %v", name, at)
	}
}

func TestRepositoryIdentityResolutionCapsActualRESTAttemptsAndResumesTheInterruptedName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedIdentityRepositoryNames(t, ctx, pool, 25)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	requests := 0
	var attempts atomic.Int64
	fake.handle("GET /repos/identity/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		mustEncode(t, w, map[string]any{"id": fake.installID, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	fake.handle("GET /repos/identity/{repo}", func(w http.ResponseWriter, request *http.Request) {
		mu.Lock()
		requests++
		attempts.Add(1)
		mu.Unlock()
		hop, _ := strconv.Atoi(request.URL.Query().Get("hop"))
		if hop < 4 {
			w.Header().Set("Location", githubtest.URL(request, request.URL.Path)+"?hop="+strconv.Itoa(hop+1))
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		mustEncode(t, w, map[string]any{"id": 3130, "visibility": "public"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileRepositoryIdentities(ctx); err != nil {
		t.Fatalf("the pass that runs out of requests: %v", err)
	}
	mu.Lock()
	authorityRequests := requests
	mu.Unlock()
	if authorityRequests == 0 || attempts.Load()+fake.tokenMints.Load() != 100 {
		t.Fatalf("authority calls=%d total attempts=%d, want a nonempty prefix and exactly 100 attempts", authorityRequests, attempts.Load()+fake.tokenMints.Load())
	}
	var facts int
	if err := pool.QueryRow(ctx, `select count(*) from github_repository_observations`).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	if name, _ := identitiesAskedThrough(t, ctx, pool); facts == 0 || facts >= 25 || name != fmt.Sprintf("identity/r%02d", facts) {
		t.Fatalf("a pass that ran out of requests stored %d ids and asked through %q, want only what it finished", facts, name)
	}
	if err := reconcile.reconcileRepositoryIdentities(ctx); err != nil {
		t.Fatalf("the pass that goes on: %v", err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from github_repository_observations`).Scan(&facts); err != nil || facts != 25 {
		t.Fatalf("resumed pass retained %d facts, want 25: %v", facts, err)
	}
}
