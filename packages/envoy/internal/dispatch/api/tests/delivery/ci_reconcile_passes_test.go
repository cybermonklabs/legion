//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestCIReconcilePassesAnswersTheLastDayNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	instance := apitest.SeedServerProcess(t, database, 0)
	older := apitest.EndedCIPass(t, database, instance, 6*time.Hour, "complete")
	newer := apitest.EndedCIPass(t, database, instance, time.Hour, "rate_limit")
	apitest.EndedCIPass(t, database, instance, 30*time.Hour, "deadline")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := apitest.DecodeBody[[]apitest.CiPassView](t, response)
	if len(passes) != 2 {
		t.Fatalf("the route answered %d passes, want the two within the day: %+v", len(passes), passes)
	}
	if passes[0].ID != newer || passes[1].ID != older {
		t.Fatalf("the route answered %d then %d, want the newest first: %d then %d", passes[0].ID, passes[1].ID, newer, older)
	}
	first := passes[0]
	if first.State != "rate_limit" {
		t.Errorf("the newest pass reads %q, want the outcome it recorded", first.State)
	}
	if first.Instance != instance {
		t.Errorf("the pass names instance %q, want %q", first.Instance, instance)
	}
	if first.EndedAt == nil {
		t.Fatal("an ended pass carries no end time")
	}
	if first.Counts == nil {
		t.Fatal("an ended pass carries no counts")
	}
	want := struct{ rest, records, heads, known int }{3, 5, 20, 45}
	got := *first.Counts
	if got.RESTRequests != want.rest || got.Records != want.records || got.Heads != want.heads || got.HeadsKnown != want.known {
		t.Errorf("the counts read %+v, want %+v", got, want)
	}
}

func TestCIReconcilePassesShowsARunningPass(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{ProcessLiveWindow: apitest.PastTheRun})
	instance := apitest.SeedServerProcess(t, database, 0)
	running := apitest.OpenCIPass(t, database, instance, time.Minute)
	testserver.HoldCIReconcileLease(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := apitest.DecodeBody[[]apitest.CiPassView](t, response)
	if len(passes) != 1 || passes[0].ID != running {
		t.Fatalf("the route answered %+v, want the one open pass %d", passes, running)
	}
	if passes[0].State != string(core.CiPassRunningForTest) {
		t.Fatalf("the open pass reads %q, want %q", passes[0].State, core.CiPassRunningForTest)
	}
	if passes[0].Counts != nil {
		t.Errorf("a running pass carries counts %+v, want none", passes[0].Counts)
	}
}

func TestCIReconcilePassesShowsAKilledPassAsEndedWithoutCompleting(t *testing.T) {
	t.Parallel()
	const liveWindow = time.Second
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{ProcessLiveWindow: liveWindow})
	instance := apitest.SeedServerProcess(t, database, 5*time.Second)
	killed := apitest.OpenCIPass(t, database, instance, time.Minute)
	testserver.HoldCIReconcileLease(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := apitest.DecodeBody[[]apitest.CiPassView](t, response)
	if len(passes) != 1 || passes[0].ID != killed {
		t.Fatalf("the route answered %+v, want the one open pass %d", passes, killed)
	}
	if passes[0].State != string(core.CiPassAbandonedForTest) {
		t.Fatalf("the killed pass reads %q, want %q: its heartbeat is 5s old and the live window is %s",
			passes[0].State, core.CiPassAbandonedForTest, liveWindow)
	}
}

// An open pass a newer pass has overtaken reads as ended without completing, though its process is
// live and the lease is held: one process runs one pass at a time and the lease keeps the
// processes to one pass between them, so only the newest row can be a pass still running. The
// newer row, of another live process under the same lease, is the control: it reads running.
func TestCIReconcilePassesReadsAnOvertakenOpenPassAsEndedWithoutCompleting(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{ProcessLiveWindow: apitest.PastTheRun})
	overtaken := apitest.OpenCIPass(t, database, apitest.SeedServerProcess(t, database, 0), 2*time.Minute)
	running := apitest.OpenCIPass(t, database, apitest.SeedServerProcess(t, database, 0), time.Minute)
	testserver.HoldCIReconcileLease(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := apitest.DecodeBody[[]apitest.CiPassView](t, response)
	if len(passes) != 2 || passes[0].ID != running || passes[1].ID != overtaken {
		t.Fatalf("the route answered %+v, want the running pass %d, then the overtaken pass %d", passes, running, overtaken)
	}
	if passes[0].State != string(core.CiPassRunningForTest) || passes[1].State != string(core.CiPassAbandonedForTest) {
		t.Fatalf("the passes read %q then %q, want %q then %q", passes[0].State, passes[1].State, core.CiPassRunningForTest, core.CiPassAbandonedForTest)
	}
}

// The rows outlive the process that wrote them: a process deletes its registry row when its drain
// ends, and the route still answers its passes. An ended pass answers the outcome and counts it
// recorded, and an open one, though it is the newest row and the lease is held, reads as ended
// without completing, since a process the registry no longer holds runs nothing.
func TestCIReconcilePassesReadsThePassesOfAProcessThatLeftTheRegistry(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{ProcessLiveWindow: apitest.PastTheRun})
	gone := apitest.SeedServerProcess(t, database, 0)
	ended := apitest.EndedCIPass(t, database, gone, 2*time.Hour, "complete")
	open := apitest.OpenCIPass(t, database, gone, time.Minute)
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, gone); err != nil {
		t.Fatalf("deregister %s: %v", gone, err)
	}
	testserver.HoldCIReconcileLease(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := apitest.DecodeBody[[]apitest.CiPassView](t, response)
	if len(passes) != 2 || passes[0].ID != open || passes[1].ID != ended {
		t.Fatalf("the route answered %+v, want the open pass %d, then the ended pass %d", passes, open, ended)
	}
	if passes[0].State != string(core.CiPassAbandonedForTest) {
		t.Errorf("the open pass of a deregistered process reads %q, want %q", passes[0].State, core.CiPassAbandonedForTest)
	}
	if passes[1].Instance != gone || passes[1].State != "complete" || passes[1].Counts == nil {
		t.Errorf("the ended pass of a deregistered process reads %+v, want instance %s, complete, with its counts", passes[1], gone)
	}
}

func TestCIReconcilePassesIsReadableBySignedInCallersAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	instance := apitest.SeedServerProcess(t, database, 0)
	apitest.EndedCIPass(t, database, instance, time.Minute, "complete")

	anonymous := httptest.NewRequest(http.MethodGet, "/api/v1/ci-reconcile/passes", nil)
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, anonymous)
	if refused.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller is answered %d, want 401: %s", refused.Code, refused.Body.String())
	}

	bearer := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil)
	if bearer.Code != http.StatusOK {
		t.Fatalf("an agent token is answered %d, want 200: %s", bearer.Code, bearer.Body.String())
	}
	if len(apitest.DecodeBody[[]apitest.CiPassView](t, bearer)) != 1 {
		t.Fatalf("the bearer's answer holds %s, want the one pass", bearer.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestCIReconcilePassesAnswersAnEmptyListWhenNoPassHasRun(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if body := strings.TrimSpace(response.Body.String()); body != "[]" {
		t.Fatalf("the route answered %q, want []", body)
	}
}

func TestCIReconcilePassesGiveTheirCountsToAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	instance := apitest.SeedServerProcess(t, f.Database, 0)
	apitest.EndedCIPass(t, f.Database, instance, time.Hour, "rate_limit")
	f.Project(t, "PASSHIDE")

	read := func(t *testing.T, target, login string) apitest.CiPassView {
		t.Helper()
		response := f.Send(t, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", target, login, response.Code, response.Body.String())
		}
		var passes []apitest.CiPassView
		if strings.HasPrefix(target, "/api/v2/") {
			passes = apitest.DecodeBody[struct {
				Items []apitest.CiPassView `json:"items"`
			}](t, response).Items
		} else {
			passes = apitest.DecodeBody[[]apitest.CiPassView](t, response)
		}
		if len(passes) != 1 || passes[0].Instance != instance || passes[0].State != "rate_limit" || passes[0].EndedAt == nil {
			t.Fatalf("%s as %s reads %+v, want the one ended pass", target, login, passes)
		}
		return passes[0]
	}
	targets := []string{"/api/v1/ci-reconcile/passes", "/api/v2/ci-reconcile-passes"}
	for _, target := range targets {
		if read(t, target, apitest.AccessFull).Counts == nil {
			t.Errorf("%s withholds the counts while every project is public", target)
		}
	}
	f.MakePrivate(t, "PASSHIDE")
	for _, target := range targets {
		if counts := read(t, target, apitest.AccessFull).Counts; counts != nil {
			t.Errorf("%s gives a reader from whom a project is hidden the counts %+v", target, *counts)
		}
		if read(t, target, apitest.AccessOwner).Counts == nil {
			t.Errorf("%s withholds the counts from a reader of every project", target)
		}
		apitest.WantAccess(t, target+" as a restricted member", f.Send(t, http.MethodGet, target, nil, apitest.AccessRestricted),
			http.StatusForbidden, apicode.RestrictedMember)
	}
}
