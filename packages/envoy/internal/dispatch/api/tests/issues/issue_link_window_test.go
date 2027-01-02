//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedLinkWindowRepositoryIdentity(t *testing.T, h *mergewindowtest.Harness) {
	t.Helper()
	recorded := h.Exec(`
		insert into project_repository_ids (project, repo, repository_id)
		select p.key, w.repo, $2
		from projects p join merge_window_repositories w on w.repo = p.default_repo
		where p.key = 'WIN' and w.repo = $1 and w.default_branch <> ''
	`, mergewindowtest.Repo, mergewindowtest.RepositoryID)
	if recorded.RowsAffected() != 1 {
		t.Fatalf("recorded %d repository IDs for project WIN, want one for the window's %s", recorded.RowsAffected(), mergewindowtest.Repo)
	}
}

func TestAnIssueLinkReadsItsPullRequestOnceAndMovesTheMergeWindow(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.GitHub.ServePullReads()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: h.Store, MergeWindowRepos: []string{mergewindowtest.Repo}})
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "WIN", "name": "Window"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project WIN: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.SetDefaultRepository(t, handler, "WIN", mergewindowtest.Repo)
	seedLinkWindowRepositoryIdentity(t, h)
	issue := func(title string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "WIN", "title": title, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response).Key
	}
	high, other, low := issue("S's second issue"), issue("T's work"), issue("S's first issue")

	base := h.Origin.SHA("main")
	s := h.Commit(base, "s edits s", map[string]string{"s.txt": "s\n"})
	tt := h.Commit(base, "t edits s", map[string]string{"s.txt": "t\n"})
	h.Open(401, high, s, "s-work", "main")
	h.GitHub.Edit(401, func(p *mergewindowtest.Pull) { p.Title = "feat: " + high + " the second work" })
	h.Open(402, other, tt, "t-work", "main")
	h.Approve(401, s)
	h.Settle(401, s)
	h.Approve(402, tt)
	h.Settle(402, tt)
	w := &windowWrites{h: h}
	h.Pass()
	w.require(t, "S and T before the link", windowCreate(s, "success", windowFree(401)), windowCreate(tt, "failure", "Held by #401"))

	ctx, cancel := context.WithCancel(t.Context())
	readAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := h.Store.Pool.QueryRow(ctx, `select read_at from merge_window_repositories where repo = $1`, mergewindowtest.Repo).Scan(&at); err != nil {
			t.Fatalf("read the repository's last complete read: %v", err)
		}
		return at
	}
	seeded := readAt()
	leases, err := h.Store.Pool.Leases()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	lease, err := leases.For("merge window reconcile")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	hub := &pglisten.Hub{Owner: "issue-link-window-test", Dial: h.Store.Pool.Listener}
	wake := hub.Wake(delivery.MergeWindowRefreshChannel)
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, h.GitHubClient(), h.CI, []string{mergewindowtest.Repo}, nil)
	listenerDone, runnerDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(listenerDone); hub.Run(ctx) }()
	go func() { defer close(runnerDone); reconcile.Run(ctx, lease, nil, nil, wake, 0) }()
	testcleanup.Add(t, func() { cancel(); <-runnerDone; <-listenerDone })
	boot := testwait.Until(t, "the window reconcile's complete pass at its start", func() (time.Time, bool) {
		at := readAt()
		return at, !at.Equal(seeded)
	})
	h.Pass()
	w.require(t, "the complete pass at the loop's start")

	wakes := listenRefreshWakes(t, ctx, h)
	release := h.GitHub.HoldPullReads(401)
	testcleanup.Add(t, release)
	head := func() string {
		t.Helper()
		var issueKey *string
		var checkedAt *time.Time
		if err := h.Store.Pool.QueryRow(ctx, `select issue_key, checked_at from pull_request_heads where repo = $1 and number = 401`,
			mergewindowtest.Repo).Scan(&issueKey, &checkedAt); err != nil {
			t.Fatalf("read #401's head row: %v", err)
		}
		issued, read := "no issue", "unread"
		if issueKey != nil {
			issued = *issueKey
		}
		if checkedAt != nil {
			read = "read"
		}
		return issued + ", " + read
	}

	link := fmt.Sprintf("https://github.com/%s/pull/401", mergewindowtest.Repo)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+low,
		map[string]any{"external_links": []map[string]string{{"url": link}}}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link #401 from %s: status=%d body=%s", low, response.Code, response.Body.String())
	}
	testwait.Until(t, "a read of #401 through the App after "+low+" linked it", func() (string, bool) {
		reads := h.GitHub.PullReads()
		return fmt.Sprintf("REST reads %+v; #401's row: %s; refresh wakes %q", reads, head(), wakes()), len(reads) > 0
	})
	if got, want := head(), high+", unread"; got != want {
		t.Fatalf("#401's row while its read is held = %s, want %s: the link leaves the issue of the last read until the next", got, want)
	}
	got := testwait.Until(t, "the link's wake of the window's refresh", func() ([]string, bool) {
		got := wakes()
		return got, len(got) > 0
	})
	if !slices.Equal(got, []string{""}) {
		t.Fatalf("the link woke the window's refresh %q, want once, with no repository's name", got)
	}
	h.Pass()
	for _, posted := range h.Posted()[w.seen:] {
		if posted.Conclusion == "success" {
			t.Fatalf("the window posted a success on %s (%s) while the read #401's link owes was held: a rank no read gave", posted.Head, posted.Title)
		}
	}
	w.require(t, "the link, before the read that applies it: S and T keep their check runs while #401's facts are owed")
	requireMissingFact(t, h, "the Dispatch issue of #401")

	release()
	testwait.Until(t, "#401's row naming "+low+" and its owed read ending", func() (string, bool) {
		got := head()
		var owed bool
		if err := h.Store.Pool.QueryRow(ctx, `select exists (
			select from pull_request_link_reads where repo = $1 and number = 401
		)`, mergewindowtest.Repo).Scan(&owed); err != nil {
			t.Fatalf("read #401's owed link read: %v", err)
		}
		return fmt.Sprintf("%s; link read owed: %t", got, owed), got == low+", read" && !owed
	})
	h.Pass()
	w.require(t, "the read that applies the link", windowCreate(s, "failure", "Held by #402"), windowCreate(tt, "success", windowFree(402)))

	reads := h.GitHub.PullReads()
	if len(reads) != 1 || reads[0].Path != "/repos/"+mergewindowtest.Repo+"/pulls/401" || !h.GitHub.Minted(reads[0].Token) {
		t.Fatalf("REST reads of pull requests = %+v, want one of #401 with an installation token the App minted, and none of #402", reads)
	}
	if at := readAt(); !at.Equal(boot) {
		t.Fatalf("the repository's last complete read moved from %s to %s: a periodic pass, not the link, read #401", boot, at)
	}
}

// TestALinkSavedAsTheRoleOfARequestOwesTheMergeWindowItsRead saves an issue's links as the role of a request, which has no right on the
// reads that the merge window owes. In both versions the save leaves the read of its pull request due, as the tables' owner.
func TestALinkSavedAsTheRoleOfARequestOwesTheMergeWindowItsRead(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{MergeWindowRepos: []string{mergewindowtest.Repo}})
	issue := testserver.CreateTestIssue(t, handler, "LINK", "An issue whose work is in a pull request")
	storetest.OpenTaskTables(t, database)
	requests := testserver.RoutesOnRequests(t, database, served, "PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}")
	for number, version := range map[int]string{401: "/api/v1", 402: "/api/v2"} {
		links := []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, number)}}
		answer := apitest.DispatchRequest(t, requests, http.MethodPatch, version+"/issues/"+issue, map[string]any{"external_links": links}, "alice")
		apitest.RequireTaken(t, "link a pull request through "+version, answer, http.StatusOK)
		var due int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_link_reads where repo = lower($1) and number = $2 and due_at <= clock_timestamp()`,
			mergewindowtest.Repo, number).Scan(&due); err != nil || due != 1 {
			t.Errorf("a link saved through %s leaves %d reads of its pull request due (%v), want 1", version, due, err)
		}
	}
}

func TestALinkPatchAndAnAttributionMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo = mergewindowtest.Repo
	ctx := t.Context()
	held, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		MergeWindowRepos: []string{repo},
		Settle:           apitest.PastTheRun,
		AfterIssueLoad: func(context.Context, string) {
			close(held)
			<-release
		},
	})
	from := testserver.CreateTestIssue(t, handler, "FROM", "Old attribution")
	to := testserver.CreateTestIssue(t, handler, "MOVE", "New attribution")
	pool := database.Pool
	broker := events.NewBroker()
	head := delivery.PullRequestHead{
		Repo: repo, Number: 401, HeadSHA: "head-401", HeadRef: "work", BaseRef: "main", State: "open",
		IssueKey: &from, AttributionComplete: true, AttributionReason: "the head branch work",
	}
	if err := delivery.UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ($1, 401, nextval('pull_request_link_read_generations'), 'infinity')`, repo); err != nil {
		t.Fatal(err)
	}

	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+to, map[string]any{
			"external_links": []map[string]string{{"url": "https://github.com/" + repo + "/pull/401"}},
		}, "alice")
	}()
	testwait.Receive(t, "PATCH to take the destination issue's owner lock", held)
	moved := make(chan error, 1)
	head.IssueKey = &to
	go func() { moved <- delivery.UpsertPullRequestHead(ctx, pool, broker, head) }()
	if err, early := storetest.AwaitWriterInMemory(t, database, "the attribution move", moved); early {
		t.Fatalf("head write answered before waiting on PATCH: %v", err)
	}
	resume()
	if err := testwait.Receive(t, "the head write", moved); err != nil {
		t.Errorf("move head attribution: %v", err)
	}
	if response := testwait.Receive(t, "the issue PATCH", patched); response.Code != http.StatusOK {
		t.Fatalf("PATCH status=%d body=%s", response.Code, response.Body.String())
	}
	var issue string
	if err := pool.QueryRow(ctx, `select issue_key from pull_request_heads where repo = $1 and number = 401`, repo).Scan(&issue); err != nil || issue != to {
		t.Fatalf("head credits %q, error %v; want %q", issue, err, to)
	}
}

func listenRefreshWakes(t *testing.T, ctx context.Context, h *mergewindowtest.Harness) func() []string {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, h.Store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	if _, err := conn.Exec(ctx, "listen "+delivery.MergeWindowRefreshChannel); err != nil {
		t.Fatalf("listen %s: %v", delivery.MergeWindowRefreshChannel, err)
	}
	var mu sync.Mutex
	var payloads []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			mu.Lock()
			payloads = append(payloads, notification.Payload)
			mu.Unlock()
		}
	}()
	testcleanup.Add(t, func() {
		<-done
		_ = conn.Close(context.Background())
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(payloads)
	}
}

type windowWrites struct {
	h    *mergewindowtest.Harness
	seen int
}

func (w *windowWrites) require(t *testing.T, step string, want ...string) {
	t.Helper()
	posted := w.h.Posted()
	got := make([]string, 0, len(posted)-w.seen)
	for _, p := range posted[w.seen:] {
		got = append(got, strings.Join([]string{p.Method, p.Head, p.Conclusion, p.Title}, " "))
	}
	w.seen = len(posted)
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Fatalf("%s: wrote\n  %s\nwant\n  %s", step, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func requireMissingFact(t *testing.T, h *mergewindowtest.Harness, fact string) {
	t.Helper()
	var missing []string
	if err := h.Store.Pool.QueryRow(t.Context(), `select array(select jsonb_object_keys(missing_facts->'since')) from merge_window_passes where repo = $1`,
		mergewindowtest.Repo).Scan(&missing); err != nil {
		t.Fatalf("read the facts the last pass lacked: %v", err)
	}
	if !slices.Contains(missing, fact) {
		t.Fatalf("the last pass lacked %q, want %q among them", missing, fact)
	}
}

func windowCreate(head, conclusion, title string) string {
	return strings.Join([]string{http.MethodPost, head, conclusion, title}, " ")
}

func windowFree(n int) string {
	return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
}
