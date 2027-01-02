//go:build testhooks

package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	githubwire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	githubroutes "github.com/sjawhar/envoy/internal/dispatch/github/routes"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheJoinWaitsForAHeldSnippetFetchUntilTheExitDeadlineCancelsItAndKeepsNoAnswerOfIt(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var handlers *githubroutes.Handlers
		served := apptest.RegisterWithGitHub(&handlers)(http.NewServeMux(), t.Context(), core.Deps{})
		noneKept := func() (githubroutes.SnippetFileForTest, bool, error) {
			return githubroutes.SnippetFileForTest{}, false, nil
		}
		started := make(chan struct{})
		ended := make(chan error, 1)
		go func() {
			_, _ = githubroutes.SnippetFilesSharedForTest(githubroutes.HandlersSnippetsForTest(handlers), t.Context(), "held", noneKept, func(githubroutes.SnippetFileForTest, error) {}, func(ctx context.Context) (githubroutes.SnippetFileForTest, error) {
				close(started)
				<-ctx.Done()
				ended <- ctx.Err()
				return githubroutes.SnippetFileForTest{}, ctx.Err()
			})
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		deadline := time.Now().Add(dispatchgithub.SnippetReadTimeout / 3)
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
			t.Fatalf("the join returned at %s, want at the exit deadline %s, before the fetch's own %s bound", at, deadline, dispatchgithub.SnippetReadTimeout)
		}
		if err := testwait.Receive(t, "the held snippet fetch's end", ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("the held snippet fetch ended with %v, want %v", err, context.Canceled)
		}
		synctest.Wait()
		fetched := false
		_, err := githubroutes.SnippetFilesSharedForTest(githubroutes.HandlersSnippetsForTest(handlers), t.Context(), "held", noneKept, func(githubroutes.SnippetFileForTest, error) {}, func(context.Context) (githubroutes.SnippetFileForTest, error) {
			fetched = true
			return githubroutes.NewSnippetFileForTest("", "", "fetched past the exit deadline"), nil
		})
		if fetched || !errors.Is(err, core.ErrShuttingDown) {
			t.Fatalf("a read of the key once admission stopped fetched=%t and answered %v, want no fetch and %v, and not the cancelled fetch's error", fetched, err, core.ErrShuttingDown)
		}
	})
}

func TestASnippetFetchThatStartsOnceTheExitDeadlinePassedSettlesCancelledWithoutFetching(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var handlers *githubroutes.Handlers
		served := apptest.RegisterWithGitHub(&handlers)(http.NewServeMux(), t.Context(), core.Deps{})
		api.ServerBackgroundForTest(served).ArmExit(time.Now())
		fetched := false
		_, err := githubroutes.SnippetFilesSharedForTest(githubroutes.HandlersSnippetsForTest(handlers), t.Context(), "late", func() (githubroutes.SnippetFileForTest, bool, error) {
			return githubroutes.SnippetFileForTest{}, false, nil
		}, func(githubroutes.SnippetFileForTest, error) {}, func(context.Context) (githubroutes.SnippetFileForTest, error) {
			fetched = true
			return githubroutes.NewSnippetFileForTest("", "", "fetched past the exit deadline"), nil
		})
		if fetched || !errors.Is(err, context.Canceled) {
			t.Fatalf("a snippet fetch that started once the exit deadline passed fetched=%t and settled with %v, want no fetch and %v", fetched, err, context.Canceled)
		}
	})
}

func TestASnippetFetchRunsOnItsStartingRequestsValuesAndCallerKind(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var handlers *githubroutes.Handlers
		apptest.RegisterWithGitHub(&handlers)(http.NewServeMux(), t.Context(), core.Deps{})
		type requestValue struct{}
		tagged := githubrate.WithCaller(context.WithValue(t.Context(), requestValue{}, "the starting request's value"), checkkit.ResultsCaller)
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
			_, _ = githubroutes.SnippetFilesSharedForTest(githubroutes.HandlersSnippetsForTest(handlers), request, "values", func() (githubroutes.SnippetFileForTest, bool, error) {
				return githubroutes.SnippetFileForTest{}, false, nil
			}, func(githubroutes.SnippetFileForTest, error) {}, func(ctx context.Context) (githubroutes.SnippetFileForTest, error) {
				seen <- fetchValues{ctx.Value(requestValue{}), githubrate.CallerOf(ctx)}
				<-release
				return githubroutes.SnippetFileForTest{}, nil
			})
		}()
		got := testwait.Receive(t, "the shared snippet fetch to start", seen)
		if got.value != "the starting request's value" || got.caller != checkkit.ResultsCaller {
			t.Fatalf("the snippet fetch ran with the request value %v and the GitHub caller %q, want %q and its starting request's %q",
				got.value, got.caller, "the starting request's value", checkkit.ResultsCaller)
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
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, listening.URL+apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	type answer struct {
		at     time.Time
		status int
		body   githubwire.GitHubSnippetAnswer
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
		var body githubwire.GitHubSnippetAnswer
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
			late, dispatchgithub.SnippetReadTimeout)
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
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from duty_holds where name like 'github-read:%'`).Scan(&count); err != nil {
			t.Fatalf("count the GitHub read claims: %v", err)
		}
		return count
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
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
	answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "the snippet request's answer once the exit deadline ended its fetch", responses))
	requireNoSnippet(t, "the snippet fetch the exit deadline ended", answer, body)
	if held := claims(); held != 0 {
		t.Fatalf("%d GitHub read claims held once the exit deadline ended the fetch, want none: another process would wait out the claim's lease", held)
	}
}
