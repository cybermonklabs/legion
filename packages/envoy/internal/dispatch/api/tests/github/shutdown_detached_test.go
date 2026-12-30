//go:build testhooks

package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheJoinWaitsForAHeldSnippetFetchUntilTheExitDeadlineCancelsItAndKeepsNoAnswerOfIt(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
		var joins atomic.Int32
		*core.GitHubSnippetFilesJoinedForTest(api.ServerGithubSnippetsForTest(served)) = func(string) { joins.Add(1) }
		noneKept := func() (core.GitHubSnippetFile, bool, error) { return core.GitHubSnippetFile{}, false, nil }
		started := make(chan struct{})
		ended := make(chan error, 1)
		go func() {
			_, _ = api.ServerGithubSnippetsForTest(served).Shared(t.Context(), "held", noneKept, func(core.GitHubSnippetFile, error) {}, func(ctx context.Context) (core.GitHubSnippetFile, error) {
				close(started)
				<-ctx.Done()
				ended <- ctx.Err()
				return core.GitHubSnippetFile{}, ctx.Err()
			})
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		deadline := time.Now().Add(store.GitHubSnippetReadTimeout / 3)
		api.ServerNatsExitForTest(served).Arm(deadline)
		api.ServerBackgroundForTest(served).Stop()
		waited := make(chan time.Time, 1)
		go func() {
			api.ServerWaitBackgroundForTest(served)
			waited <- time.Now()
		}()
		synctest.Wait()
		select {
		case at := <-waited:
			t.Fatalf("the join returned at %s, before the exit deadline %s, while the shared snippet fetch was held", at, deadline)
		default:
		}
		if at := testwait.Receive(t, "the join to return once the exit deadline ended the held snippet fetch", waited); !at.Equal(deadline) {
			t.Fatalf("the join returned at %s, want at the exit deadline %s, before the fetch's own %s bound", at, deadline, store.GitHubSnippetReadTimeout)
		}
		if err := testwait.Receive(t, "the held snippet fetch's end", ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("the held snippet fetch ended with %v, want %v", err, context.Canceled)
		}
		fetched := false
		_, err := api.ServerGithubSnippetsForTest(served).Shared(t.Context(), "held", noneKept, func(core.GitHubSnippetFile, error) {}, func(context.Context) (core.GitHubSnippetFile, error) {
			fetched = true
			return core.GitHubSnippetFile{Content: "fetched past the exit deadline"}, nil
		})
		if joined := joins.Load(); joined != 0 {
			t.Fatalf("a read of the key once the cancelled fetch ended joined it %d times and answered %v: the cancelled fetch's error was kept as the key's answer", joined, err)
		}
		if fetched || !errors.Is(err, core.ErrShuttingDown) {
			t.Fatalf("a read of the key once admission stopped fetched=%t and answered %v, want no fetch and %v", fetched, err, core.ErrShuttingDown)
		}
	})
}

func TestASnippetFetchThatStartsOnceTheExitDeadlinePassedSettlesCancelledWithoutFetching(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
		api.ServerBackgroundForTest(served).ArmExit(time.Now())
		fetched := false
		_, err := api.ServerGithubSnippetsForTest(served).Shared(t.Context(), "late", func() (core.GitHubSnippetFile, bool, error) {
			return core.GitHubSnippetFile{}, false, nil
		}, func(core.GitHubSnippetFile, error) {}, func(context.Context) (core.GitHubSnippetFile, error) {
			fetched = true
			return core.GitHubSnippetFile{Content: "fetched past the exit deadline"}, nil
		})
		if fetched || !errors.Is(err, context.Canceled) {
			t.Fatalf("a snippet fetch that started once the exit deadline passed fetched=%t and settled with %v, want no fetch and %v", fetched, err, context.Canceled)
		}
	})
}

func TestASnippetFetchRunsOnItsStartingRequestsValuesAndCallerKind(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
		type requestValue struct{}
		tagged := githubrate.WithCaller(context.WithValue(t.Context(), requestValue{}, "the starting request's value"), core.ResultsCaller)
		request, leave := context.WithCancel(tagged)
		defer leave()
		type fetchValues struct {
			value  any
			caller string
		}
		seen := make(chan fetchValues, 1)
		release := make(chan struct{})
		defer close(release)
		go func() {
			_, _ = api.ServerGithubSnippetsForTest(served).Shared(request, "values", func() (core.GitHubSnippetFile, bool, error) {
				return core.GitHubSnippetFile{}, false, nil
			}, func(core.GitHubSnippetFile, error) {}, func(ctx context.Context) (core.GitHubSnippetFile, error) {
				seen <- fetchValues{ctx.Value(requestValue{}), githubrate.CallerOf(ctx)}
				<-release
				return core.GitHubSnippetFile{}, nil
			})
		}()
		got := testwait.Receive(t, "the shared snippet fetch to start", seen)
		if got.value != "the starting request's value" || got.caller != core.ResultsCaller {
			t.Fatalf("the snippet fetch ran with the request value %v and the GitHub caller %q, want %q and its starting request's %q",
				got.value, got.caller, "the starting request's value", core.ResultsCaller)
		}
	})
}

func TestAnHTTPRequestWaitingOnASnippetFetchIsAnsweredAtTheExitDeadlineWhileHTTPDrains(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	served := make(chan time.Time, 1)
	listening := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.handlers[0].ServeHTTP(w, r)
		served <- time.Now()
	}))
	t.Cleanup(listening.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, listening.URL+snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	type answer struct {
		at     time.Time
		status int
		body   apiMoveGithub.GitHubSnippetAnswerForTest
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := listening.Client().Do(request)
		if err != nil {
			answered <- answer{at: time.Now(), err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		var body apiMoveGithub.GitHubSnippetAnswerForTest
		err = json.NewDecoder(response.Body).Decode(&body)
		answered <- answer{time.Now(), response.StatusCode, body, err}
	}()
	testwait.Receive(t, "the snippet request's fetch to reach GitHub", arrived)
	deadline := time.Now().Add(500 * time.Millisecond)
	api.ServerBackgroundForTest(rig.servers[0]).ArmExit(deadline)
	drained := make(chan time.Time, 1)
	go func() {
		_ = listening.Config.Shutdown(context.Background())
		drained <- time.Now()
	}()
	got := testwait.Receive(t, "the snippet request's answer once the exit deadline ended its fetch", answered)
	if got.err != nil || got.status != http.StatusOK || got.body.Snippet != nil {
		t.Fatalf("the snippet request answered %d with %+v (%v), want 200 with no snippet", got.status, got.body.Snippet, got.err)
	}
	if late := got.at.Sub(deadline); late < 0 || late > time.Second {
		t.Fatalf("the snippet request was answered %s after the exit deadline, want between 0 and 1s, well before the fetch's own %s bound",
			late, store.GitHubSnippetReadTimeout)
	}
	servedAt := testwait.Receive(t, "the snippet request's handler to return", served)
	if drainedAt := testwait.Receive(t, "HTTP to drain once the snippet request was answered", drained); drainedAt.Before(servedAt) {
		t.Fatalf("HTTP drained at %s, before the snippet request's handler it waited on returned at %s", drainedAt, servedAt)
	}
}

func TestASnippetFetchTheExitDeadlineEndsReleasesItsClaim(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	claims := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from github_read_claims`).Scan(&count); err != nil {
			t.Fatalf("count the GitHub read claims: %v", err)
		}
		return count
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "the snippet fetch to reach GitHub", arrived)
	if held := claims(); held != 1 {
		t.Fatalf("%d GitHub read claims held while the snippet fetch waits on GitHub, want its 1", held)
	}
	api.ServerBackgroundForTest(rig.servers[0]).ArmExit(time.Now())
	answer, body := snippetAnswer(t, testwait.Receive(t, "the snippet request's answer once the exit deadline ended its fetch", responses))
	requireNoSnippet(t, "the snippet fetch the exit deadline ended", answer, body)
	if held := claims(); held != 0 {
		t.Fatalf("%d GitHub read claims held once the exit deadline ended the fetch, want none: another process would wait out the claim's lease", held)
	}
}

func TestAKeyedWriteOnceDetachedWorkClosedIsRefusedAsShuttingDownAndClaimsNoKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	api.ServerBackgroundForTest(rig.Server).Stop()
	response := rig.Send(t, "a", nil, "alice", "after-close")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SHUTTING_DOWN" {
		t.Fatalf("a keyed write once detached work closed: status=%d code=%s, want 503 SHUTTING_DOWN", response.Code, code)
	}
	if runs := rig.Runs.Load(); runs != 0 {
		t.Fatalf("the refused keyed write ran its handler %d times, want none", runs)
	}
	if rows := rig.Rows(t); rows != 0 {
		t.Fatalf("the refused keyed write left %d key rows, want none", rows)
	}
}

func TestADeliverySweepOnceDetachedWorkClosedSendsNothingAndLeavesTheSideQuestionOwed(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	testserver.CreateTestIssue(t, handler, "SHUT", "An owed side question")
	document := testserver.CreateProjectDocument(t, handler, "SHUT", "Glossary", "# Glossary\n\nA word.\n").ID
	id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "30 seconds")[0]
	api.ServerBackgroundForTest(served).Stop()
	if err := api.ServerSettleOwedDeliveriesForTest(served, context.Background()); err != nil {
		t.Fatalf("the sweep pass once detached work closed returned %v, want nil", err)
	}
	if keys := apitest.KeysOf(sends); len(keys) != 0 {
		t.Fatalf("the sweep pass once detached work closed sent %v, want nothing", keys)
	}
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `select question_owed from definitions where id = $1::uuid`, id).Scan(&owed); err != nil {
		t.Fatalf("read the side question: %v", err)
	}
	if !owed {
		t.Fatal("the sweep pass once detached work closed settled the side question, want it left owed")
	}
}

func TestARewriteSideQuestionOnceDetachedWorkClosedAnswersNoSideAnswer(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	api.ServerBackgroundForTest(served).Stop()
	answers := api.ServerAskRewriteSideQuestionForTest(served, t.Context(), t.Context(), *api.NewAskRewriteRunForTest(api.AskRewriteRunFieldsForTest{}), reviewer.Subject{}, time.Time{})
	if side := testwait.Receive(t, "the refused side question's answer", answers); api.SideAnswerAnswerForTest(&side).Text != "" || api.SideAnswerMessageForTest(&side) != "" {
		t.Fatalf("the refused side question answered %+v, want no side answer", side)
	}
}
