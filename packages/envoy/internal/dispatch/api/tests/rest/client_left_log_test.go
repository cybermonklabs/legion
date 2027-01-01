//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const (
	holdDocumentRows = "lock table artifacts in access exclusive mode"
	holdAccessRows   = "lock table project_access in access exclusive mode"
)

func TestADocumentUpgradeWhoseClientLeavesReadsAsClosedByItsClient(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*clientCloseRig, func(context.Context) *http.Request) {
		rig := newClientCloseRig(t, testserver.TestServerOptions{DocumentSocket: true, Settle: apitest.PastTheRun})
		apitest.CreateTestProject(t, rig.handler, "TEST")
		document := testserver.CreateProjectDocument(t, rig.handler, "TEST", "Notes", "Notes.\n")
		return rig, func(ctx context.Context) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, "/ws/doc/"+document.ID+"?"+apitest.BrowserPageQuery(), nil, "alice").WithContext(ctx)
		}
	}
	t.Run("as it reads its document's project", func(t *testing.T) {
		t.Parallel()
		rig, upgrade := open(t)
		rig.requireClosedByItsClient(t, holdDocumentRows, http.MethodGet, core.DocumentSocketPatternForTest, upgrade)
	})
	t.Run("as it reads its caller's access again", func(t *testing.T) {
		t.Parallel()
		rig, upgrade := open(t)
		documents, from := rig.hold(t, holdDocumentRows), rig.logged.Len()
		client, leave := context.WithCancel(t.Context())
		defer leave()
		held, answered := rig.send(upgrade(client))
		queuedRequestBackend(t, documents, http.MethodGet, core.DocumentSocketPatternForTest, held, answered)
		access := rig.hold(t, holdAccessRows)
		api.ServerSocketAccessForTest(rig.served).Invalidate()
		rig.release(t, documents)
		queuedRequestBackend(t, access, http.MethodGet, core.DocumentSocketPatternForTest, held, answered)
		leave()
		testwait.Receive(t, "the upgrade its client left to answer", answered)
		requireClosedLine(t, rig.logged.String()[from:], http.MethodGet, core.DocumentSocketPatternForTest)
	})
}

func subscribeHeldAtItsAccessRead(t *testing.T, options testserver.TestServerOptions) (*testserver.LiveSocketRig, *testserver.SocketClient) {
	t.Helper()
	rig := testserver.NewLiveSocketRig(t, options, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	rig.Sockets(t, 1)
	apitest.HoldLock(t, rig.Database, holdAccessRows)
	client.Send(t, testserver.DeliverySubscribe("issue", core.DeliveryLiveView{Kind: "legion_issue", Issue: apitest.IssueMember("LIVE-1")}))
	apitest.AwaitLockWaiters(t, rig.Database, 1)
	return rig, client
}

//nolint:paralleltest // apitest.CaptureDebugLog replaces the process's default logger.
func TestALiveSocketWhoseClientLeavesDuringASubscriptionWritesNoErrorLine(t *testing.T) {
	logged := apitest.CaptureDebugLog(t)
	pings := clocktest.New(time.Now())
	rig, client := subscribeHeldAtItsAccessRead(t, testserver.TestServerOptions{LiveSocketPingClock: pings})
	if err := client.Conn.Close(); err != nil {
		t.Fatalf("leave the live socket: %v", err)
	}
	testwait.Until(t, "the server to find its client gone at a ping and to end the socket", func() (int, bool) {
		pings.Advance(core.DefaultStreamHeartbeatForTest)
		open := len(core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)))
		return open, open == 0
	})
	if faults := apitest.ErrorLines(logged); len(faults) != 0 {
		t.Errorf("a subscription whose client left wrote ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
}

//nolint:paralleltest // apitest.CaptureDebugLog replaces the process's default logger.
func TestALiveSocketWhoseSubscriptionTheServerEndsWritesItsErrorLine(t *testing.T) {
	logged := apitest.CaptureDebugLog(t)
	rig, client := subscribeHeldAtItsAccessRead(t, testserver.TestServerOptions{})
	var cancelled int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where pg_cancel_backend(pid)) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting).Scan(&cancelled); err != nil || cancelled != 1 {
		t.Fatalf("cancel the subscription's held read: %d cancelled, %v", cancelled, err)
	}
	client.Refusal(t, "issue", apicode.InternalError.V1Name())
	faults := apitest.ErrorLines(logged)
	if len(faults) != 1 || !strings.Contains(faults[0], `msg="dispatch: live socket could not read the projects its caller sees"`) ||
		!strings.Contains(faults[0], "pg_code="+pgerrcode.QueryCanceled) {
		t.Errorf("a subscription whose read the server ended under a live client wrote these ERROR lines, want the one that names its PostgreSQL code:\n%s", strings.Join(faults, "\n"))
	}
}
