//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Only the project's own proven daemon writes its outage, with the project's outage grant on: the
// grant admits no other caller.
func TestLegionOutageAcceptsOnlyItsProvenProjectDaemon(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true, OutageIssueProjects: []string{apitest.BrokerTestProject}}})
	project := apitest.BrokerTestProject
	if got := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := testserver.NewBrokerCaller(t)
	body := map[string]any{"action": "join", "item": 1, "effect": 1, "kind": "start", "subject": project + "-1/task", "episode": 1, "last_error": "launch refused"}
	path := "/api/v2/projects/" + project + "/legion-outages"
	rig.Broker.Says("non-daemon", apitest.LiveNamedToken(caller.Jkt))
	rig.RequireCreateRefused(t, func() *http.Request {
		return caller.Presenting(t, http.MethodPost, path, "non-daemon", body)
	})
	t.Run("other project's daemon", func(t *testing.T) {
		rig.Broker.Says("other-project", testserver.LiveDaemonTokenOf(caller.Jkt, "OTHER"))
		rig.RequireCreateRefused(t, func() *http.Request {
			return caller.Presenting(t, http.MethodPost, path, "other-project", body)
		})
		end := map[string]any{"action": "end", "item": 1, "effect": 2}
		response := rig.Serve(caller.Presenting(t, http.MethodPost, path, "other-project", end))
		apitest.RequireRefused(t, response, http.StatusForbidden, apicode.ProjectScope.V1Name())
		if got := response.Header().Get("WWW-Authenticate"); got != "" {
			t.Errorf("unexpected authentication challenge on end: %q", got)
		}
	})
	t.Run("daemon session on a person-scoped token", func(t *testing.T) {
		token := testserver.LiveDaemonToken(caller.Jkt)
		token.ProjectScope, token.Projects = cipheroauth.ProjectScopePerson, nil
		rig.Broker.Says("person", token)
		response := rig.Serve(caller.Presenting(t, http.MethodPost, path, "person", body))
		apitest.RequireRefused(t, response, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
		if got := response.Header().Get("WWW-Authenticate"); got != "" {
			t.Errorf("unexpected authentication challenge for person: %q", got)
		}
	})
	t.Run("no legion status", func(t *testing.T) {
		token := testserver.LiveDaemonToken(caller.Jkt)
		token.Scope = "dispatch.write"
		rig.Broker.Says("no-legion-status", token)
		response := rig.Serve(caller.Presenting(t, http.MethodPost, path, "no-legion-status", body))
		if response.Code != http.StatusForbidden {
			t.Errorf("status %d %s, want 403", response.Code, response.Body.String())
		}
	})
	if got := apitest.CountRows(t, rig.Database, "select count(*) from issues"); got != 0 {
		t.Fatalf("unauthorized writes created %d issues", got)
	}
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	got := rig.Serve(caller.Presenting(t, http.MethodPost, path, "daemon", body))
	if got.Code != http.StatusOK {
		t.Fatalf("proven project daemon: %d %s, want 200", got.Code, got.Body.String())
	}

	rig.Broker.Says("issue-creator", apitest.LiveIssueCreateToken(caller.Jkt, project, apitest.BrokerTestSession))
	effects := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects where project = $1", project)
	for _, tc := range []struct {
		action string
		body   map[string]any
	}{
		{"join", apitest.OutageJoin(1, 2, project+"-1/another-task", "launch refused")},
		{"end", map[string]any{"action": "end", "item": 1, "effect": 3}},
	} {
		t.Run(tc.action+" with issue-create but no daemon identity", func(t *testing.T) {
			request := caller.Presenting(t, http.MethodPost, path, "issue-creator", tc.body)
			request.Header.Set(contracts.IdempotencyKeyHeader, "issue-creator-"+tc.action)
			response := rig.Serve(request)
			apitest.RequireRefused(t, response, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
			if got := response.Header().Get("WWW-Authenticate"); got != "" {
				t.Errorf("unexpected authentication challenge: %q", got)
			}
			if got := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_effects where project = $1", project); got != effects {
				t.Errorf("refused %s changed outage effects from %d to %d", tc.action, effects, got)
			}
		})
	}
}

// With enforcement on, a project the outage grant does not name gets no outage issue: the join is
// refused 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create and writes nothing. The refusal
// releases its key, so the daemon's repeat of the same join under the same key opens the issue once
// the deployment names the project (the server built again on the same store, as a rollout does).
// A refusal kept under the key would answer that repeat the 403 again.
func TestLegionOutageOpensOnceTheDeploymentGrantsItsProject(t *testing.T) {
	t.Parallel()
	ungranted := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true}})
	if got := ungranted.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Outage"}); got.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", got.Code, got.Body.String())
	}
	caller := testserver.NewBrokerCaller(t)
	join := func() *http.Request {
		request := caller.Presenting(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/legion-outages", "daemon",
			apitest.OutageJoin(1, 61, "A/x", "launch refused"))
		request.Header.Set(contracts.IdempotencyKeyHeader, "outage-before-its-grant")
		return request
	}
	ungranted.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	ungranted.RequireCreateRefused(t, join)
	if got := apitest.CountRows(t, ungranted.Database, "select (select count(*) from core_outage_items) + (select count(*) from core_outage_effects)"); got != 0 {
		t.Fatalf("the refused join left %d outage rows, want none", got)
	}

	granted := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store:             ungranted.Database,
		IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true, OutageIssueProjects: []string{apitest.BrokerTestProject}},
	})
	granted.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the same join under its key once the project is granted", granted.Serve(join()), http.StatusOK))
	if opened.Issue == "" || opened.Ended {
		t.Fatalf("the granted join answered %+v, want the open outage issue", opened)
	}
	if got := apitest.CountRows(t, granted.Database, "select count(*) from core_outage_items where dispatch_issue = $1", opened.Issue); got != 1 {
		t.Errorf("the granted join left %d outage items for %s, want 1", got, opened.Issue)
	}
}

// A join opens one issue, assigned to the project's default and holding the error as a comment, and
// embeds nothing, since an outage's create runs no related-item check; another obligation adds a
// comment; a repeat of an effect adds nothing; a changed body under the same effect is refused; the
// end closes the issue through the issue writer once.
func TestLegionOutageOpensCommentsAndClosesOnce(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	first := r.Send(t, "o-1", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod"))
	if first.Code != http.StatusOK {
		t.Fatalf("first join: %d %s", first.Code, first.Body.String())
	}
	(*api.ServerReadWorkersForTest(r.Served)).Wait()
	if r.Embedder.Calls != 0 {
		t.Errorf("the join that opened the outage's issue embedded %d texts, want none: no check reads them", r.Embedder.Calls)
	}
	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, first)
	var assignee, status string
	if err := r.Database.Pool.QueryRow(context.Background(), `select coalesce(assignee,''), status from issues where key=$1`, opened.Issue).Scan(&assignee, &status); err != nil {
		t.Fatal(err)
	}
	var want string
	if err := r.Database.Pool.QueryRow(context.Background(), `select default_assignee from projects where key=$1`, apitest.BrokerTestProject).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if assignee != want || status == "done" {
		t.Fatalf("opened issue assignee %q status %q, want the project default %q and open", assignee, status, want)
	}
	if second := r.Send(t, "o-2", apitest.OutageJoin(1, 12, "B/y", "no start error is recorded")); second.Code != http.StatusOK || apitest.DecodeBody[core.LegionOutageRecordForTest](t, second).Issue != opened.Issue {
		t.Fatalf("second join: %d %s", second.Code, second.Body.String())
	}
	if repeat := r.Send(t, "o-1b", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod")); repeat.Code != http.StatusOK {
		t.Fatalf("repeated effect under a new key: %d %s", repeat.Code, repeat.Body.String())
	}
	if changed := r.Send(t, "o-1c", apitest.OutageJoin(1, 11, "A/x", "a different error")); changed.Code < 400 || changed.Code >= 500 {
		t.Fatalf("changed body under the same effect: %d %s, want a refusal", changed.Code, changed.Body.String())
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key=$1", opened.Issue); got != 2 {
		t.Fatalf("comments on the outage = %d, want 2 (one per obligation)", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key=$1 and body like '%launch refused: no pod%'", opened.Issue); got != 1 {
		t.Fatalf("comments holding the first error = %d, want 1", got)
	}
	end := map[string]any{"action": "end", "item": 1, "effect": 13}
	if closed := r.Send(t, "o-end", end); closed.Code != http.StatusOK {
		t.Fatalf("end: %d %s", closed.Code, closed.Body.String())
	}
	if again := r.Send(t, "o-end-2", end); again.Code != http.StatusOK {
		t.Fatalf("repeated end: %d %s", again.Code, again.Body.String())
	}
	if err := r.Database.Pool.QueryRow(context.Background(), `select status from issues where key=$1`, opened.Issue).Scan(&status); err != nil || status != "done" {
		t.Fatalf("outage issue status %q (%v), want done", status, err)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from events where issue_key=$1 and type='issue.closed'", opened.Issue); got != 1 {
		t.Fatalf("status-change events = %d, want exactly one close through the issue writer", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from issues where project_key=$1", apitest.BrokerTestProject); got != 1 {
		t.Fatalf("issues = %d, want one outage issue", got)
	}
}

func TestAStaleDismissalAndAJoinOfItsOpenOutageAreBothStored(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	(*api.ServerInboxStatementBoundForTest(r.Served)) = apitest.PastTheRun
	outage := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the first join",
		r.Send(t, "o-1", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod")), http.StatusOK)).Issue
	earlier := testserver.SeedProject(t, r.BrokerTokenRig, "AAA", "Locked before the outage's project")
	paths := []string{"/api/v1/issues/" + earlier.Issue + "/comments", "/api/v1/issues/" + outage + "/comments"}
	threads, rows := make([]string, len(paths)), make([]string, len(paths))
	for i, path := range paths {
		threads[i] = apitest.SeedUnreadThread(t, r.Handler, path, "Does the pod start?")
		rows[i] = inbox.InboxDismissReplyPrefixForTest + threads[i]
	}
	stale := testserver.DismissBody(t, r.Database, apitest.BrokerTestPerson, rows)
	for i, path := range paths {
		apitest.SessionComment(t, r.Handler, path, map[string]any{"body": "It does now.", "reply_to": threads[i]})
	}
	testserver.AwaitSettledDocuments(t, r.Database)

	held := apitest.BeginGateHold(t, r.Database, "the owner lock of AAA")
	if err := store.LockOwner(t.Context(), held.Tx, store.ProjectOwner(earlier.Key)); err != nil {
		t.Fatalf("hold the owner lock of AAA: %v", err)
	}
	dismissal := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return apitest.PostInboxDismiss(t, r.Handler, apitest.BrokerTestPerson, stale)
	})
	storetest.WaitForLockWaiters(t, held.Tx, 1)
	join := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return r.Send(t, "o-2", apitest.OutageJoin(1, 12, "B/y", "no start error is recorded"))
	})
	if _, early := storetest.AwaitWriterInMemory(t, r.Database, "the join", join.Done); early {
		t.Fatalf("the join answered %d %s while the dismissal stood before it", join.Response.Code, join.Response.Body)
	}
	held.Release()
	testwait.Receive(t, "the stale dismissal to answer once AAA was released", dismissal.Done)
	testwait.Receive(t, "the join to answer once AAA was released", join.Done)

	if dismissal.Response.Code != http.StatusOK || join.Response.Code != http.StatusOK {
		t.Fatalf("the stale dismissal answered %d %q and the join %d %q, want 200 from both",
			dismissal.Response.Code, dismissal.Response.Body.String(), join.Response.Code, join.Response.Body.String())
	}
	if dismissed := apitest.DismissedBy(t, dismissal.Response); dismissed != 0 {
		t.Errorf("the stale dismissal dismissed %d threads, want none", dismissed)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key=$1 and body like '%no start error is recorded%'", outage); got != 1 {
		t.Errorf("the outage holds %d comments of the join, want 1", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from core_outage_effects where project=$1 and item=1 and effect=12", apitest.BrokerTestProject); got != 1 {
		t.Errorf("the join recorded %d effects, want 1", got)
	}
}

func TestAnEndAndAJoinOfOneOpenOutageAreBothStored(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	outage := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the first join",
		r.Send(t, "o-1", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod")), http.StatusOK)).Issue
	testserver.AwaitSettledDocuments(t, r.Database)

	held := apitest.BeginGateHold(t, r.Database, "the owner lock of the outage's project")
	if err := store.LockOwner(t.Context(), held.Tx, store.ProjectOwner(apitest.BrokerTestProject)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", apitest.BrokerTestProject, err)
	}
	end := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return r.Send(t, "o-end", map[string]any{"action": "end", "item": 1, "effect": 13})
	})
	storetest.WaitForLockWaiters(t, held.Tx, 1)
	join := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return r.Send(t, "o-2", apitest.OutageJoin(1, 12, "B/y", "no start error is recorded"))
	})
	if _, early := storetest.AwaitWriterInMemory(t, r.Database, "the join", join.Done); early {
		t.Fatalf("the join answered %d %s while the end stood before it", join.Response.Code, join.Response.Body)
	}
	held.Release()
	testwait.Receive(t, "the end to answer once the project was released", end.Done)
	testwait.Receive(t, "the join to answer once the project was released", join.Done)

	if end.Response.Code != http.StatusOK || join.Response.Code != http.StatusOK {
		t.Fatalf("the end answered %d %q and the join %d %q, want 200 from both",
			end.Response.Code, end.Response.Body.String(), join.Response.Code, join.Response.Body.String())
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from core_outage_items where project=$1 and item=1 and ended", apitest.BrokerTestProject); got != 1 {
		t.Errorf("%d items are ended, want the outage's one", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from events where issue_key=$1 and type='issue.closed'", outage); got != 1 {
		t.Errorf("the outage's issue closed %d times, want once", got)
	}
	for effect, operation := range map[int]string{12: "join", 13: "end"} {
		if got := apitest.CountRows(t, r.Database, "select count(*) from core_outage_effects where project=$1 and item=1 and effect=$2 and operation=$3", apitest.BrokerTestProject, effect, operation); got != 1 {
			t.Errorf("effect %d is recorded %d times as the %s, want once", effect, got, operation)
		}
	}
}

// An outage end takes its issue's owner lock before its project's, in the order of every issue
// write. Here a transaction holds the issue's lock, as another process's status change does, until
// the end's write waits for it; that transaction then takes the project's lock, which an end holding
// the project would deny it. The waiter is the end's write, and no settlement of the issue's
// document: it holds the deployment's issue-dependency lock.
func TestAnOutageEndLocksItsIssueBeforeItsProject(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the join",
		r.Send(t, "lock-order-join", apitest.OutageJoin(1, 21, "A/x", "launch refused")), http.StatusOK))
	apitest.AwaitNoSettlementOwed(t, r.Database)
	held, err := r.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), held, store.IssueOwner(opened.Issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", opened.Issue, err)
	}
	ended := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		ended <- r.Send(t, "lock-order-end", map[string]any{"action": "end", "item": 1, "effect": 22})
	}()
	testwait.Until(t, "the end's write to wait for its issue's owner lock (the writes that wait)", func() (int, bool) {
		select {
		case early := <-ended:
			t.Fatalf("the end answered %d %s while another transaction held %s", early.Code, early.Body, opened.Issue)
		default:
		}
		var writes int
		if err := r.Database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity a
			 where a.datname = current_database() and a.query like '%owner_lock%' and $1::int = any(pg_blocking_pids(a.pid))
			   and exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted
			     and l.classid = (hashtext('dispatch-issue-dependencies-deployment')::bigint & 4294967295)::oid
			     and l.objid = 0 and l.objsubid = 2)`, int(store.ConnForTest(held).PgConn().PID())).Scan(&writes); err != nil {
			t.Fatalf("read the writes that wait for %s: %v", opened.Issue, err)
		}
		return writes, writes == 1
	})
	if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(t.Context(), held, store.ProjectOwner(apitest.BrokerTestProject)); err != nil {
		t.Errorf("the end holds the owner lock of %s while it waits for %s's: %v", apitest.BrokerTestProject, opened.Issue, err)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatalf("let the locks go: %v", err)
	}
	apitest.WantStatus(t, "the outage end", apitest.AwaitAnswer(t, ended, "the outage end"), http.StatusOK)
	var status string
	if err := r.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, opened.Issue).Scan(&status); err != nil || status != "done" {
		t.Errorf("the outage's issue is %q (%v) after its end, want done", status, err)
	}
}

// The end of an outage takes its project's lock in one sorted step with those of the other projects
// whose delivery order its close can move. Here a transaction holds the project that comes first, so
// the end waits for it without the outage's own project, and that transaction can still take that one.
func TestAnOutageEndLocksItsProjectInOrderWithTheProjectsItReorders(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the join",
		r.Send(t, "project-order-join", apitest.OutageJoin(1, 41, "A/x", "launch refused")), http.StatusOK))
	var first string
	if err := r.Database.Pool.QueryRow(t.Context(), `select key from unnest(array['ORDA', 'ORDB', 'ORDC', 'ORDD', 'ORDE', 'ORDF', 'ORDG', 'ORDH']) key
		order by hashtext('project:' || key) limit 1`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	reordered := testserver.SeedProject(t, r.BrokerTokenRig, first, "Reordered")
	apitest.WantStatus(t, "make the outage's issue wait on the other project", r.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+opened.Issue,
		map[string]any{"status": "todo", "blocked_by": []string{reordered.Issue}}), http.StatusOK)
	apitest.AwaitNoSettlementOwed(t, r.Database)
	held, err := r.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the first project: %v", err)
	}
	testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), held, store.ProjectOwner(first)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", first, err)
	}
	ended := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		ended <- r.Send(t, "project-order-end", map[string]any{"action": "end", "item": 1, "effect": 42})
	}()
	apitest.WaitForDatabaseLocks(t, held, 1)
	if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(t.Context(), held, store.ProjectOwner(apitest.BrokerTestProject)); err != nil {
		t.Errorf("the end holds the owner lock of %s while it waits for %s's: %v", apitest.BrokerTestProject, first, err)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatalf("let the locks go: %v", err)
	}
	apitest.WantStatus(t, "the outage end", apitest.AwaitAnswer(t, ended, "the outage end"), http.StatusOK)
}

// A join of an open outage takes its issue's owner lock before its project's, as the outage's end
// does. Here a transaction holds the issue's lock, as an end does before it takes the project's,
// until the join of a new effect waits for it; that transaction then takes the project's lock,
// which a join holding the project would deny it until the deadlock detector ended one of them.
func TestAnOutageJoinLocksItsIssueBeforeItsProject(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the first join",
		r.Send(t, "join-order-first", apitest.OutageJoin(1, 31, "A/x", "launch refused")), http.StatusOK))
	apitest.AwaitNoSettlementOwed(t, r.Database)
	held, err := r.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), held, store.IssueOwner(opened.Issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", opened.Issue, err)
	}
	joined := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		joined <- r.Send(t, "join-order-second", apitest.OutageJoin(1, 32, "B/y", "no start error is recorded"))
	}()
	apitest.WaitForDatabaseLocks(t, held, 1)
	if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwner(t.Context(), held, store.ProjectOwner(apitest.BrokerTestProject)); err != nil {
		t.Errorf("the join holds the owner lock of %s while it waits for %s's: %v", apitest.BrokerTestProject, opened.Issue, err)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatalf("let the locks go: %v", err)
	}
	apitest.WantStatus(t, "the join of a new effect", apitest.AwaitAnswer(t, joined, "the join of a new effect"), http.StatusOK)
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key = $1", opened.Issue); got != 2 {
		t.Errorf("the outage's issue holds %d comments after two joins, want 2", got)
	}
}

// A private project's daemon opens the project's outage although the token's person is not on the
// project's list: the token acts for the project and sees it, in the project check and in the issue
// create that the join runs.
func TestAPrivateProjectsDaemonOpensItsOutageForAPersonWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	const owner = "outage-owner"
	apitest.SeedPeople(t, r.Database, owner)
	by := model.Actor{Kind: "user", ID: owner}
	apitest.AccessWrite(t, r.Database, "make the project private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, r.Deps.Events, apitest.BrokerTestProject, owner, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, r.Deps.Events, apitest.BrokerTestProject, model.ProjectPrivate, by); err != nil {
			return err
		}
		return nil
	})
	joined := r.Send(t, "private-join", apitest.OutageJoin(1, 21, "A/x", "launch refused: no pod"))
	if joined.Code != http.StatusOK {
		t.Fatalf("the daemon's join on private %s, its person %s not listed: %d %s, want 200", apitest.BrokerTestProject, apitest.BrokerTestPerson, joined.Code, joined.Body.String())
	}
	if opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, joined); opened.Issue == "" ||
		apitest.CountRows(t, r.Database, "select count(*) from issues where key=$1 and project_key=$2", opened.Issue, apitest.BrokerTestProject) != 1 {
		t.Fatalf("the join answered %s, want the outage issue it opened in %s", joined.Body.String(), apitest.BrokerTestProject)
	}
}

// A join that comes after its item ended is applied, not refused: the daemon queues joins under
// other issues than the end's, and its board rows of different issues run as they come due, so a
// join can reach Dispatch after the end. It answers ended, as a repeat of a join the item took
// before it ended does, records its effect, and posts no comment on the closed issue; the same
// request sent again under its key replays that answer, and its effect sent with another body is
// refused KEY_REUSED. The control is that repeat, which answers ended with or without the late
// join's rule.
func TestLegionOutageJoinAfterItsItemEndedAnswersEnded(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	first := r.Send(t, "late-1", apitest.OutageJoin(1, 51, "A/x", "launch refused"))
	if first.Code != http.StatusOK {
		t.Fatalf("first join: %d %s", first.Code, first.Body.String())
	}
	issue := apitest.DecodeBody[core.LegionOutageRecordForTest](t, first).Issue
	if ended := r.Send(t, "late-end", map[string]any{"action": "end", "item": 1, "effect": 52}); ended.Code != http.StatusOK {
		t.Fatalf("end: %d %s", ended.Code, ended.Body.String())
	}
	want := core.LegionOutageRecordForTest{Project: apitest.BrokerTestProject, Item: 1, Issue: issue, Ended: true}
	if repeat := r.Send(t, "late-1b", apitest.OutageJoin(1, 51, "A/x", "launch refused")); repeat.Code != http.StatusOK || apitest.DecodeBody[core.LegionOutageRecordForTest](t, repeat) != want {
		t.Fatalf("control: the first join sent again under a new key after the end: %d %s, want 200 %+v", repeat.Code, repeat.Body.String(), want)
	}
	late := apitest.OutageJoin(1, 53, "B/y", "no start error is recorded")
	for _, attempt := range []struct {
		name     string
		replayed string
	}{{"first sent", ""}, {"sent again under its key", "?1"}} {
		got := r.Send(t, "late-2", late)
		if got.Code != http.StatusOK || apitest.DecodeBody[core.LegionOutageRecordForTest](t, got) != want || got.Header().Get(contracts.IdempotencyReplayedHeader) != attempt.replayed {
			t.Fatalf("a new join of item 1 after it ended, %s: %d %s (%s %q), want 200 %+v (%q)", attempt.name, got.Code, got.Body.String(),
				contracts.IdempotencyReplayedHeader, got.Header().Get(contracts.IdempotencyReplayedHeader), want, attempt.replayed)
		}
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key=$1", issue); got != 1 {
		t.Fatalf("comments on the ended outage = %d, want 1: a join after the end posts none", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from core_outage_effects where project=$1 and item=1 and effect=53 and operation='join' and subject='B/y'", apitest.BrokerTestProject); got != 1 {
		t.Fatalf("recorded effects of the late join = %d, want 1", got)
	}
	if changed := r.Send(t, "late-2c", apitest.OutageJoin(1, 53, "B/y", "a different error")); changed.Code != http.StatusUnprocessableEntity || apitest.DecodeBody[apitest.RefusalAnswer](t, changed).Code != "KEY_REUSED" {
		t.Fatalf("the late join's effect sent with another body under a new key: %d %s, want 422 KEY_REUSED", changed.Code, changed.Body.String())
	}
}

// Two concurrent opens of different items in one project leave one open outage issue: the other is
// refused and writes nothing, to be sent again after the open one ends. A later open of another
// item while one is open is refused 503 OUTAGE_NOT_READY and writes nothing; the same open, under
// the same key the daemon's effect gives it, opens the project's next outage issue once the open
// one has ended, which it can only do because that refusal releases the key (storedStatus).
func TestLegionOutageKeepsOneOpenOutagePerProject(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	answers := make([]*httptest.ResponseRecorder, 2)
	var group sync.WaitGroup
	for i := range answers {
		group.Add(1)
		go func() {
			defer group.Done()
			answers[i] = r.Send(t, "open-"+string(rune('a'+i)), apitest.OutageJoin(int64(i+1), int64(20+i), "T/"+string(rune('a'+i)), "refused"))
		}()
	}
	group.Wait()
	ok := 0
	for _, a := range answers {
		if a.Code == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("concurrent opens answered %d and %d, want exactly one success", answers[0].Code, answers[1].Code)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from issues where project_key=$1", apitest.BrokerTestProject); got != 1 {
		t.Fatalf("issues after concurrent opens = %d, want one", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from core_outage_items where project=$1 and not ended", apitest.BrokerTestProject); got != 1 {
		t.Fatalf("open outage items = %d, want one", got)
	}
	var openItem int64
	if err := r.Database.Pool.QueryRow(context.Background(), "select item from core_outage_items where project=$1 and not ended", apitest.BrokerTestProject).Scan(&openItem); err != nil {
		t.Fatal(err)
	}
	later := apitest.OutageJoin(3, 30, "T/c", "refused")
	if refused := r.Send(t, "open-c", later); refused.Code != http.StatusServiceUnavailable || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != "OUTAGE_NOT_READY" {
		t.Fatalf("an open of another item while item %d is open: %d %s, want 503 OUTAGE_NOT_READY", openItem, refused.Code, refused.Body.String())
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from issues where project_key=$1", apitest.BrokerTestProject); got != 1 {
		t.Fatalf("issues after the refused open = %d, want one", got)
	}
	if ended := r.Send(t, "end-open", map[string]any{"action": "end", "item": openItem, "effect": 40}); ended.Code != http.StatusOK {
		t.Fatalf("end item %d: %d %s", openItem, ended.Code, ended.Body.String())
	}
	if retried := r.Send(t, "open-c", later); retried.Code != http.StatusOK || apitest.DecodeBody[core.LegionOutageRecordForTest](t, retried).Item != 3 {
		t.Fatalf("the open sent again under its own key after item %d ended: %d %s, want 200 for item 3", openItem, retried.Code, retried.Body.String())
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from issues where project_key=$1", apitest.BrokerTestProject); got != 2 {
		t.Fatalf("issues after the retried open = %d, want two", got)
	}
}

// Two joins of one new outage that both read no issue open one: the second's create finds the first's
// issue once it holds the project's lock, rolls back and joins that issue.
func TestTwoJoinsOfOneNewOutageOpenOneIssue(t *testing.T) {
	t.Parallel()
	r := testserver.NewOutageRig(t)
	held := apitest.BeginGateHold(t, r.Database, "the owner lock of "+apitest.BrokerTestProject)
	if err := store.LockOwner(t.Context(), held.Tx, store.ProjectOwner(apitest.BrokerTestProject)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", apitest.BrokerTestProject, err)
	}
	first := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return r.Send(t, "new-first", apitest.OutageJoin(1, 41, "A/x", "launch refused: no pod"))
	})
	storetest.WaitForLockWaiters(t, held.Tx, 1)
	second := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return r.Send(t, "new-second", apitest.OutageJoin(1, 42, "B/y", "no start error is recorded"))
	})
	if _, early := storetest.AwaitWriterInMemory(t, r.Database, "the second join", second.Done); early {
		t.Fatalf("the second join answered %d %s while the first's create stood before it", second.Response.Code, second.Response.Body)
	}
	held.Release()
	testwait.Receive(t, "the first join to answer once the project was released", first.Done)
	testwait.Receive(t, "the second join to answer once the project was released", second.Done)

	opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the first join", first.Response, http.StatusOK))
	joined := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the second join", second.Response, http.StatusOK))
	if opened.Issue == "" || joined != opened {
		t.Errorf("the joins of one outage answered %+v and %+v, want one issue", opened, joined)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from issues where project_key=$1", apitest.BrokerTestProject); got != 1 {
		t.Errorf("the two joins made %d issues, want one", got)
	}
	if got := apitest.CountRows(t, r.Database, "select count(*) from comments where issue_key=$1", opened.Issue); got != 2 {
		t.Errorf("the outage's issue holds %d comments, want one of each join", got)
	}
}

// A write whose answer is lost after commit gets the same record under its key, and writes nothing more.
func TestLegionOutageRecoversALostAnswer(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/api/v2/projects/" + apitest.BrokerTestProject + "/legion-outages",
		"/api/internal/projects/" + apitest.BrokerTestProject + "/outages",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewOutageRig(t)
			for _, write := range []struct {
				does string
				body map[string]any
			}{
				{"opens the outage", apitest.OutageJoin(1, 31, "L/x", "launch refused")},
				{"joins the open outage", apitest.OutageJoin(1, 32, "L/y", "launch refused again")},
				{"ends the outage", map[string]any{"action": "end", "item": 1, "effect": 33}},
			} {
				key := strings.ReplaceAll(write.does, " ", "-")
				first := r.SendTo(t, path, key, write.body)
				if first.Code != http.StatusOK {
					t.Fatalf("the write that %s: %d %s", write.does, first.Code, first.Body)
				}
				wrote := func() (counts [3]int64) {
					for at, rows := range []string{"issues where project_key=$1", "comments c join issues i on i.key = c.issue_key where i.project_key=$1", "events where project_key=$1"} {
						counts[at] = apitest.CountRows(t, r.Database, "select count(*) from "+rows, apitest.BrokerTestProject)
					}
					return counts
				}
				before := wrote()
				apitest.LoseAnswer(t, r.Database, key)
				again := r.SendTo(t, path, key, write.body)
				recorded := apitest.DecodeBody[core.LegionOutageRecordForTest](t, first)
				if got := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the repeat of the write that "+write.does, again, http.StatusOK)); recorded.Issue == "" || got != recorded {
					t.Errorf("the repeat of the write that %s: %+v, want the record of its first answer: %+v", write.does, got, recorded)
				}
				if after := wrote(); after != before || before[0] != 1 {
					t.Errorf("after the repeat of the write that %s the project holds %v issues, comments and events, want %v with one issue", write.does, after, before)
				}
			}
		})
	}
}
