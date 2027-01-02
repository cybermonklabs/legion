//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commentsRoute = "/api/v1/issues/{key}/comments"

//nolint:paralleltest // it swaps the default logger (CaptureDebugLog).
func TestAWriteWhoseClientLeavesWhileItWaitsForAConnectionCountsAsNoRefusal(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "GONE", "A client that leaves", "Plain spec.")
	registry := metrics.New()
	logged := apitest.CaptureDebugLog(t)
	client, leave := context.WithCancel(accesslog.WithObserver(t.Context(), accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}})))
	defer leave()
	client, waiting := connwait.RefuseWait(client, 0)
	release := storetest.HoldConnections(t, database.Pool, 0)
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Nobody waits for this."}, "alice")
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(client))
	}()
	testwait.Until(t, "the write to wait for a connection", func() (int, bool) { return waiting.Waits(), waiting.Waits() > 0 })
	leave()
	testwait.Receive(t, "the write whose client left to end", done)
	release()

	if lines := apitest.RouteLines(t, logged, http.MethodPost, commentsRoute); !apitest.OneLineReads(lines, accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status %d", lines, accesslog.StatusClientClosed)
	}
	if faults := apitest.ErrorLines(logged); len(faults) != 0 {
		t.Errorf("a write its client left wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	if counted := string(registry.Text(accesslog.OverloadRefusalsMetric)); strings.Contains(counted, accesslog.OverloadRefusalsMetric+"{") {
		t.Errorf("a write its client left counts as a refusal:\n%s", counted)
	}
	if stored := apitest.CommentsNamed(t, database, issue.Key, "Nobody waits for this."); stored != 0 {
		t.Errorf("the comment is stored %d times, want none", stored)
	}
}

//nolint:paralleltest // it swaps the default logger (CaptureDebugLog).
func TestEachRefusedWaitCountsOnceUnderItsRouteAndWritesNoErrorLine(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "BUSY", "A busy pool", "Plain spec.")
	registry := metrics.New()
	observed := accesslog.WithObserver(t.Context(), accesslog.NewObserver(registry, []accesslog.TimedRoute{{Method: http.MethodPost}}))
	logged := apitest.CaptureDebugLog(t)
	for nth := range 2 {
		ctx, _ := connwait.RefuseWait(observed, nth+1)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "It is refused."}, "alice").WithContext(ctx))
		apitest.RequireTryAgain(t, "a comment whose wait was refused", response.Result(), apitest.TryAgainCode(nth+1))
	}
	counted := string(registry.Text(accesslog.OverloadRefusalsMetric))
	for _, labels := range []string{
		`method="POST",route="` + commentsRoute + `",code="4xx",error="OVERLOADED",wait="first"`,
		`method="POST",route="` + commentsRoute + `",code="5xx",error="DATABASE_BUSY",wait="later"`,
	} {
		if line := accesslog.OverloadRefusalsMetric + "{" + labels + "} 1\n"; !strings.Contains(counted, line) {
			t.Errorf("the refusals read\n%s\nwant the line %s", counted, line)
		}
	}
	if series := strings.Count(counted, accesslog.OverloadRefusalsMetric+"{"); series != 2 {
		t.Errorf("two refused requests count in %d series, want 2:\n%s", series, counted)
	}
	if faults := apitest.ErrorLines(logged); len(faults) != 0 {
		t.Errorf("a refused wait wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
	}
	if stored := apitest.CommentsNamed(t, database, issue.Key, "It is refused."); stored != 0 {
		t.Errorf("the refused comment is stored %d times, want none", stored)
	}
}

func TestARefusalWhoseInvocationStepsCouldNotBeReadSaysToTryAgain(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateListedIssues(t, handler, "CORE", 1)[0]
	step := func(method, path, key string, body map[string]any) *http.Request {
		request := apitest.NewDispatchRequest(t, method, path, body, "alice")
		request.Header.Set("Dispatch-Invocation-Id", "two-steps")
		request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("a", 64))
		request.Header.Set("Idempotency-Key", key)
		return request
	}
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, step(http.MethodPost, "/api/v2/issues/"+issue+"/comments", "first", map[string]any{"body": "Done."}))
	apitest.WantStatus(t, "the first step", first, http.StatusCreated)
	apitest.RefuseEachWait(t, handler, func(int) *http.Request {
		return step(http.MethodPut, apitest.IssueStatePath(issue), "second", map[string]any{"state": "no-such-state"})
	}, func(what string, refused int, response *httptest.ResponseRecorder) {
		if refused != 0 {
			apitest.RequireTryAgain(t, what, response.Result(), apitest.TryAgainCode(refused))
			return
		}
		apitest.WantStatus(t, what, response, http.StatusBadRequest)
		if !strings.Contains(response.Body.String(), `"invocation_steps":[{"key":"first"`) {
			t.Errorf("%s answers %s, want the first step named", what, response.Body.String())
		}
	})
}

func TestTheNextWriterOfADocumentGetsItsTurnAfterARefusedEdit(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "refused-edits", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	const mostWaits = 40
	document := testserver.CreateProjectDocument(t, process.handler, "TEST", "handbook.md", turnParagraphs(mostWaits)).ID
	edit := func(ctx context.Context, request turnRequest) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		process.handler.ServeHTTP(response, apitest.NewDispatchRequest(t, request.method, request.target, request.body, "alice").WithContext(ctx))
		return response
	}
	for nth := 1; nth <= mostWaits; nth++ {
		ctx, refused := connwait.RefuseWait(t.Context(), nth)
		request := turnEdit(document, turnParagraph(nth-1))
		response := edit(ctx, request)
		if !refused.Reached() {
			if nth < 3 {
				t.Errorf("the edit waited for a connection %d times, want its caller's reads and its write to wait", nth-1)
			}
			if response.Code != http.StatusOK {
				t.Errorf("the edit with no wait refused: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			return
		}
		apitest.RequireTryAgain(t, "the edit whose wait was refused", response.Result(), apitest.TryAgainCode(nth))
		again := process.send(t, request)
		requireTurnsSucceed(t, again)
		if stored := apitest.DecodeBody[apitest.EditReadBack](t, again.response); !stored.Changed {
			t.Errorf("the edit sent again after its wait %d was refused changed nothing, so the refused one was stored: %s", nth, again.answer())
		}
	}
	t.Errorf("the edit waited for a connection more than %d times", mostWaits)
}

func TestADocumentSettlesOnceAConnectionIsFreeHoweverLongItWaits(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	settles := clocktest.New(time.Now())
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, DocumentClock: settles})
	turnProject(t, handler, "TEST")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "handbook.md", turnParagraphs(1)).ID
	testserver.AwaitSettled(t, database, document)
	edit := turnEdit(document, turnParagraph(0))
	apitest.WantStatus(t, "edit the document", apitest.DispatchRequest(t, handler, edit.method, edit.target, edit.body, "alice"), http.StatusOK)

	release := storetest.HoldConnections(t, database.Pool, 0)
	before := database.Pool.Stat().EmptyAcquireWaitTime()
	time.AfterFunc(4*bounds.Later, release)
	settles.Advance(apitest.DocumentSettleReach)
	testwait.Until(t, "a background read to get the connection that it waited past both bounds for", func() (time.Duration, bool) {
		waited := database.Pool.Stat().EmptyAcquireWaitTime() - before
		return waited, waited > bounds.First+bounds.Later
	})
	testserver.AwaitSettled(t, database, document)
}
