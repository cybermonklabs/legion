//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitsForIssueOwnerLock(t *testing.T, database *store.Store, issue string, pid uint32) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from pg_locks l where l.pid = $3 and not l.granted and `+apitest.IssueOwnerLockKey+`)
	`, store.IssueOwner(issue).LockKey(), int64(store.OwnerLockNamespace), int64(pid)).Scan(&waiting); err != nil {
		t.Fatalf("read whether backend %d waits for %s's owner lock: %v", pid, issue, err)
	}
	return waiting
}

func TestARoleHolderWriteThatWaitedForTheOwnerLockRecordsItsPairAfterTheWriteBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.RoleHolderIssue(t, handler)
	owner := store.IssueOwner(issue)
	first := core.IssueRoleHolderSetEntryForTest{Role: "architect", Session: "ses-first"}
	second := core.IssueRoleHolderSetEntryForTest{Role: "tester", Session: "ses-second"}
	publication := func(holders ...core.IssueRoleHolderSetEntryForTest) *http.Request {
		return handler.DaemonRequest(t, "/api/v2/issues/"+issue+"/role-holder-session-set",
			map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))})
	}
	publish := func(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	firstStore, firstPID := testserver.OneConnectionStore(t, deps)
	firstDeps := deps
	firstDeps.Store = firstStore
	firstHandler := http.NewServeMux()
	testcleanup.Add(t, api.Register(firstHandler, t.Context(), firstDeps).Wait)
	conn, err := firstStore.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the first write's connection: %v", err)
	}
	_, err = conn.Exec(ctx, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int4, pg_catalog.hashtext($2::pg_catalog.text))`, store.OwnerLockNamespace, owner.LockKey())
	conn.Release()
	if err != nil {
		t.Fatalf("hold %s at session level on backend %d: %v", owner.LockKey(), firstPID, err)
	}
	held := true
	release := func() bool {
		if !held {
			return true
		}
		held = false
		conn, err := firstStore.Pool.Acquire(ctx)
		if err != nil {
			t.Errorf("acquire the first write's connection to let go of %s: %v", owner.LockKey(), err)
			return false
		}
		defer conn.Release()
		var freed bool
		if err := conn.QueryRow(ctx, `select pg_catalog.pg_advisory_unlock($1::pg_catalog.int4, pg_catalog.hashtext($2::pg_catalog.text))`, store.OwnerLockNamespace, owner.LockKey()).Scan(&freed); err != nil || !freed {
			t.Errorf("let go of %s on backend %d: freed %t, %v", owner.LockKey(), firstPID, freed, err)
			return false
		}
		return true
	}
	defer release()

	secondHandler, secondPID := testserver.OneConnectionHandler(t, deps)
	secondAnswered := make(chan *httptest.ResponseRecorder, 1)
	secondRequest := publication(first, second)
	go func() { secondAnswered <- publish(secondHandler, secondRequest) }()
	if early := testwait.Until(t, "the second write to queue for "+owner.LockKey()+", its transaction begun", func() (*httptest.ResponseRecorder, bool) {
		select {
		case response := <-secondAnswered:
			return response, true
		default:
		}
		return nil, waitsForIssueOwnerLock(t, database, issue, secondPID)
	}); early != nil {
		t.Fatalf("the second write answered %d before it queued for %s: %s", early.Code, owner.LockKey(), early.Body.String())
	}

	firstAnswered := make(chan *httptest.ResponseRecorder, 1)
	firstRequest := publication(first)
	go func() { firstAnswered <- publish(firstHandler, firstRequest) }()
	if response := testwait.Receive(t, "the first write, on the backend that holds "+owner.LockKey(), firstAnswered); response.Code != http.StatusOK {
		t.Fatalf("the first write: status=%d body=%s", response.Code, response.Body.String())
	}
	select {
	case response := <-secondAnswered:
		t.Fatalf("the second write answered %d while the test held %s: %s", response.Code, owner.LockKey(), response.Body.String())
	default:
	}
	if !waitsForIssueOwnerLock(t, database, issue, secondPID) {
		t.Fatalf("the second write no longer waits for %s once the first write committed, though the test holds it", owner.LockKey())
	}

	if !release() {
		t.FailNow()
	}
	if response := testwait.Receive(t, "the second write, once the test let go of "+owner.LockKey(), secondAnswered); response.Code != http.StatusOK {
		t.Fatalf("the second write: status=%d body=%s", response.Code, response.Body.String())
	}

	for _, table := range []string{"issue_role_holders", "issue_role_session_holders"} {
		recorded := recordedAtBySession(t, database, table, issue)
		firstAt, firstStored := recorded[first.Session]
		secondAt, secondStored := recorded[second.Session]
		if len(recorded) != 2 || !firstStored || !secondStored || !secondAt.After(firstAt) {
			t.Errorf("%s records %s at %s and %s at %s (%d rows), want %s, whose write waited for the owner lock, after %s, whose write held it",
				table, first.Session, firstAt.Format(time.RFC3339Nano), second.Session, secondAt.Format(time.RFC3339Nano), len(recorded),
				second.Session, first.Session)
		}
	}
}

func recordedAtBySession(t *testing.T, database *store.Store, table, issue string) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select session, recorded_at from `+table+` where issue_key = $1`, issue)
	if err != nil {
		t.Fatalf("read %s of %s: %v", table, issue, err)
	}
	defer rows.Close()
	recorded := map[string]time.Time{}
	for rows.Next() {
		var session string
		var at time.Time
		if err := rows.Scan(&session, &at); err != nil {
			t.Fatalf("scan %s of %s: %v", table, issue, err)
		}
		recorded[session] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s of %s: %v", table, issue, err)
	}
	return recorded
}
