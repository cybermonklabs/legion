//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteThatWaitedMayGiveP0ByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	const project = apitest.BrokerTestProject
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	rig.SaySession("writer", project, apitest.BrokerTestSession)
	prioritize := func(priority int) func(*testing.T, string) {
		return func(t *testing.T, parent string) {
			apitest.SeedExec(t, rig.Database, "change the parent's priority during the wait", `update issues set priority = $1 where key = $2`, priority, parent)
		}
	}
	for _, test := range []struct {
		name     string
		priority int
		change   func(t *testing.T, parent string)
		refused  bool
	}{
		{"its new parent became P0", 1, prioritize(0), true},
		{"its new parent is P0 no more", 0, prioritize(1), false},
		{"its session became the project's controller", 0, func(t *testing.T, _ string) {
			rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1)
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := rig.Issue(t, apitest.OtherControllerProject, "Parent where "+test.name, map[string]any{"priority": test.priority}).Key
			issue := rig.Issue(t, project, "Child where "+test.name, nil).Key
			held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner(issue))
			})
			if err != nil {
				t.Fatalf("hold the issue: %v", err)
			}
			release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
			testcleanup.Add(t, release)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- rig.Send(t, "writer", http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent})
			}()
			if response, early := awaitLockWait(t, rig.Database, "the move under the parent", answered); early {
				t.Fatalf("the move answered while its issue was busy: %d %s", response.Code, response.Body)
			}
			test.change(t, parent)
			release()
			response := testwait.Receive(t, "the move to answer once its issue is free", answered)
			if test.refused {
				apitest.RequireP0Refusal(t, response)
			} else {
				apitest.RequireTaken(t, "the move under the parent", response, http.StatusOK)
			}
		})
	}
}

func TestAWriteThatWaitedIsJudgedByTheProvenSessionsSettingThatItFindsThen(t *testing.T) {
	t.Parallel()
	setting := "/api/v1/projects/" + apitest.BrokerTestProject + "/proven-sessions"
	for _, test := range []struct {
		name   string
		before bool
		method string
	}{{"turned on during the wait", false, http.MethodPut}, {"turned off during the wait", true, http.MethodDelete}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			serving := testserver.UnlistedProject.Serving
			serving.Settle = time.Hour
			rig := testserver.NewLegionStatusRigOn(t, serving)
			tree := rig.ManagedTree(t, apitest.WorkingChild)
			shared := testserver.UnprovenArchitect(rig).As
			handler, _ := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
			elsewhere := &testserver.BrokerTokenRig{Handler: handler}
			if test.before {
				apitest.RequireTaken(t, "turn proven sessions on", rig.AsPerson(t, http.MethodPut, setting, map[string]any{}), http.StatusOK)
			}
			held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner(tree.Child))
			})
			if err != nil {
				t.Fatalf("hold the issue: %v", err)
			}
			release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
			testcleanup.Add(t, release)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- shared.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"parent": nil})
			}()
			if response, early := awaitLockWait(t, rig.Database, "the clear of the child's parent", answered); early {
				t.Fatalf("the clear answered while its issue was busy: %d %s", response.Code, response.Body)
			}
			var body any
			if !test.before {
				body = map[string]any{}
			}
			apitest.RequireTaken(t, "the change of proven sessions in another process", elsewhere.AsPerson(t, test.method, setting, body), http.StatusOK)
			release()
			response := testwait.Receive(t, "the clear to answer once its issue is free", answered)
			if test.before {
				apitest.RequireTaken(t, "the clear without proof", response, http.StatusOK)
			} else {
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "only a person or the project's controller")
			}
		})
	}
}

func TestACloseThatWaitedReadsTheDeployThatWasRecordedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, false)
	held, err := rig.Database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(rig.Key))
	})
	if err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	release := sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	answered := rig.startClose(t, t.Context(), rig.Handler)
	if response, early := awaitLockWait(t, rig.Database, "the close", answered); early {
		t.Fatalf("the close answered while its issue was busy: %d %s", response.Code, response.Body)
	}
	if err := testserver.FloorRecordRun(t.Context(), rig.Database, apitest.AfterMergeC2, apitest.DatabaseClock(t, rig.Database)); err != nil {
		t.Fatalf("record a deploy during the wait: %v", err)
	}
	release()
	testserver.WantCloseRefused(t, testwait.Receive(t, "the close once its issue is free", answered), apicode.CloseCheckPending, "live")
}

func awaitLockWait[T any](t *testing.T, database *store.Store, what string, answered <-chan T) (answer T, early bool) {
	t.Helper()
	testwait.Until(t, what+" to wait at a lock", func() (int, bool) {
		select {
		case answer = <-answered:
			early = true
			return 0, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where wait_event_type = 'Lock' and datname = current_database()`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	return answer, early
}
