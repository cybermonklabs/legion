package delivery

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProjectScopeDoesNotNarrowRepositoryVisibilityCheck(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/shared"
	seedProjectRepository(t, ctx, pool, "FIRST", "First", repo)
	seedProjectRepository(t, ctx, pool, "SECOND", "Second", repo)
	seedProjectRepository(t, ctx, pool, "OTHER", "Other", "acme/other")
	all := []string{"FIRST", "SECOND", "OTHER"}
	for _, row := range []struct {
		project string
		visible []string
		want    bool
	}{
		{"FIRST", []string{"FIRST"}, false},
		{"FIRST", all, true},
		{"OTHER", all, false},
	} {
		got, err := ProjectConfiguresRepository(ctx, pool, row.project, repo, row.visible)
		if err != nil || got != row.want {
			t.Errorf("project %s, visible %v: got %t (%v), want %t", row.project, row.visible, got, err, row.want)
		}
	}
}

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
		next, err := processProtectedBaseSeed(ctx, pool, client, broker, nil, time.Now())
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

func TestMergeOutsideMergeWindowRefreshesRenamedGitHubDefault(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 624)
	const repo = "acme/widgets"
	fake := newFakeGitHub(t)
	var renamed atomic.Bool
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
		if installationIDFromToken(r) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		branch := "master"
		if renamed.Load() {
			branch = "main"
		}
		mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": branch})
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	checkRefresh := expectCloseBasisRefreshFor(t, issue)
	var promotedRefreshes int
	refresh := func(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) ([]model.Event, error) {
		if _, err := checkRefresh(ctx, tx, key, actor); err != nil {
			return nil, err
		}
		var protected bool
		err := tx.QueryRow(ctx, `select protected_base from work_pr_finalized where repo=$1 and number=624`, repo).Scan(&protected)
		if protected {
			promotedRefreshes++
		}
		return nil, err
	}
	readDefault := func() {
		t.Helper()
		if _, err := processProtectedBaseSeed(ctx, pool, client, broker, refresh, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	assertProtection := func(want []string) {
		t.Helper()
		rows, err := pool.Query(ctx, `select source || ':' || base_ref from repository_protected_bases where repo=$1 order by source`, repo)
		if err != nil {
			t.Fatal(err)
		}
		bases, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(bases, want) {
			t.Fatalf("protected bases = %v (%v); want %v", bases, err, want)
		}
	}
	readDefault()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := PutProtectedBases(ctx, tx, broker, refresh, repo, []string{"release"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertProtection([]string{"explicit:release", "github_default:master"})
	listener := listenConn(t, ctx, pool, ProtectedBaseReadsChannel)
	renamed.Store(true)
	if _, err := upsertPullRequestHead(ctx, pool, broker, refresh, PullRequestHead{
		Repo: repo, Number: 624, State: "merged", BaseRef: "main",
		HeadSHA: strings.Repeat("a", 40), MergeCommitSHA: strings.Repeat("b", 40),
		IssueKey: &issue, AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	readDefault()
	assertProtection([]string{"explicit:release", "github_default:main"})
	if wake := notifiedBeforeMarker(t, ctx, pool, listener, ProtectedBaseReadsChannel); wake == nil {
		t.Fatal("merge did not wake the protected-base worker")
	}
	var protected bool
	err = pool.QueryRow(ctx, `select protected_base from work_pr_finalized where repo=$1 and number=624`, repo).Scan(&protected)
	if err != nil || !protected || promotedRefreshes != 1 {
		t.Fatalf("receipt protected=%t, close basis refreshed after promotion %d times (%v); want true and one refresh", protected, promotedRefreshes, err)
	}
}

func TestIssueInsertsDoNotRequeueParkedRepositoryReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "PNOA", "No installation", "acme/unreadable")
	if _, err := pool.Exec(ctx, `update repository_protected_base_reads set retry_at=null,last_error='no installation'
		where repo='acme/unreadable'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issues (key,project_key,number,title,status,created_by,rank,repo)
		values ('PNOA-1','PNOA',1,'Work in parked repository','todo','{"kind":"system","id":"test"}','PNOA-1','Acme/Unreadable')`); err != nil {
		t.Fatal(err)
	}
	var refused bool
	if err := pool.QueryRow(ctx, `select retry_at is null from repository_protected_base_reads
		where repo='acme/unreadable'`).Scan(&refused); err != nil || !refused {
		t.Fatalf("ordinary issue repository write requeued a parked read: parked=%t (%v)", refused, err)
	}
	if _, err := pool.Exec(ctx, `insert into merge_window_repositories
		(repo,default_branch,base_sha,required_checks,read_at)
		values ('acme/unreadable','trunk','head','{}',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := processProtectedBaseSeed(ctx, pool, nil, events.NewBroker(), nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	var branch string
	if err := pool.QueryRow(ctx, `select base_ref from repository_protected_bases
		where repo='acme/unreadable' and source='github_default'`).Scan(&branch); err != nil || branch != "trunk" {
		t.Fatalf("providing a merge-window default did not wake the parked read: branch=%q (%v)", branch, err)
	}
}

func TestProtectedMergePromotionReservesBothProjectSequences(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first := seedHeadIssue(t, ctx, pool, 635)
	second := seedGadgetsIssue(t, ctx, pool, 636)
	if _, err := pool.Exec(ctx, `insert into work_pr_finalized
		(issue_key,repo,number,outcome,base_ref,protected_base)
		values ($1,'acme/widgets',635,'merged','main',false),($2,'acme/widgets',636,'merged','main',false)`,
		first, second); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := PutProtectedBases(ctx, tx, events.NewBroker(), nil, "acme/widgets", []string{"main"}); err != nil {
		t.Fatal(err)
	}
	var projects, merges int
	err = tx.QueryRow(ctx, `select
		(select count(*) from project_event_seq where project in (select project_key from issues where key in ($1,$2)) and last=0),
		(select count(*) from work_pr_finalized where repo='acme/widgets' and number in (635,636) and protected_base)`,
		first, second).Scan(&projects, &merges)
	if err != nil || projects != 2 || merges != 2 {
		t.Fatalf("sequence reservations=%d promoted merges=%d (%v); want two of each", projects, merges, err)
	}
}

func TestProtectedBasesRejudgesStoredBindings(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 635)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, pool, broker, PullRequestHead{
		Repo: repo, Number: 635, HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		State: "merged", BaseRef: "main", MergeCommitSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue,claims_receipt)
		values ($1,635,$2,'ship',$2,false)`, repo, issue); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := PutProtectedBases(ctx, tx, broker, nil, repo, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	var task string
	if err := tx.QueryRow(ctx, `select coalesce(task_id,'') from work_pr_finalized
		where repo=$1 and number=635 and issue_key=$2 and protected_base`, repo, issue).Scan(&task); err != nil || task != "ship" {
		t.Fatalf("promoted receipt task=%q (%v); want ship from the stored effective binding", task, err)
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
		RunProtectedBaseReads(workerCtx, pool, nil, events.NewBroker(), nil, wake)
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
