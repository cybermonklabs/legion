//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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

//nolint:paralleltest // apitest.CaptureDebugLog replaces the process's default logger.
func TestAReadWhoseClientLeavesWritesNoWarning(t *testing.T) {
	get := func(target string, header http.Header) func(context.Context) *http.Request {
		return func(ctx context.Context) *http.Request {
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx)
			for name, values := range header {
				request.Header[name] = values
			}
			return request
		}
	}
	const repo = "acme/widgets"
	for _, row := range []struct {
		name, lock, route string
		options           testserver.TestServerOptions
		request           func(t *testing.T, rig *clientCloseRig) func(context.Context) *http.Request
	}{
		{
			"the pull requests behind an issue's results", "lock table pull_request_heads in access exclusive mode", "/api/v1/issues/{key}/results",
			testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" }),
			func(t *testing.T, rig *clientCloseRig) func(context.Context) *http.Request {
				issue := testserver.IssueInRepository(t, rig.handler, "TEST", repo, "An issue with one result").Key
				apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md",
					":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it.\"}\nIt works.\n:::\n")
				if recorded := testserver.RecordResult(t, rig.handler, issue, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
					t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body)
				}
				return get("/api/v1/issues/"+issue+"/results", nil)
			},
		},
		{
			"the references of a priority", "lock table comments in access exclusive mode", "/api/v1/priorities", testserver.TestServerOptions{},
			func(t *testing.T, rig *clientCloseRig) func(context.Context) *http.Request {
				apitest.CreateTestProject(t, rig.handler, "TEST")
				issue := apitest.TitleIssue(t, rig.handler, "An issue that a priority cites").Key
				comment := apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "The order."}, "alice").ID
				if created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/priorities",
					map[string]any{"id": "cites", "title": "Cites", "description": "See dispatch://" + issue + "/comment/" + comment + "."}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("create the priority: status=%d body=%s", created.Code, created.Body)
				}
				return get("/api/v1/priorities", http.Header{texttrees.Header: {"1"}})
			},
		},
		{
			"the build of a live socket's page", "lock table server_processes in access exclusive mode", core.LiveSocketPatternForTest, testserver.TestServerOptions{},
			func(*testing.T, *clientCloseRig) func(context.Context) *http.Request {
				return get(core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"=/assets/index-left.js", nil)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := apitest.CaptureDebugLog(t)
			rig := newClientCloseRig(t, row.options)
			request := row.request(t, rig)
			testserver.AwaitBackgroundWrites(t, rig.served)
			ofServer, ofProcess := rig.logged.Len(), logged.Len()
			rig.requireClosedByItsClient(t, row.lock, http.MethodGet, row.route, request)
			for line := range strings.Lines(rig.logged.String()[ofServer:] + logged.String()[ofProcess:]) {
				if strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR") {
					t.Errorf("the read whose client left wrote: %s", line)
				}
			}
		})
	}
}
