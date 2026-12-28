package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheExitDeadlineCancelsAHeldSnippetFetchThatCloseAfterDrainWaitsFor(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.githubSnippets.init()
		started := make(chan struct{})
		ended := make(chan error, 1)
		go func() {
			_, _ = served.githubSnippets.shared(t.Context(), "held", func() (gitHubSnippetFile, bool, error) {
				return gitHubSnippetFile{}, false, nil
			}, func(gitHubSnippetFile, error) {}, func(ctx context.Context) (gitHubSnippetFile, error) {
				close(started)
				<-ctx.Done()
				ended <- ctx.Err()
				return gitHubSnippetFile{}, ctx.Err()
			})
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		deadline := time.Now().Add(store.GitHubSnippetReadTimeout / 3)
		served.natsExit.arm(deadline)
		served.waitBackground()
		waited := make(chan time.Time, 1)
		go func() {
			served.closeAfterDrain()
			waited <- time.Now()
		}()
		synctest.Wait()
		select {
		case at := <-waited:
			t.Fatalf("closeAfterDrain returned at %s, before the exit deadline %s, while the shared snippet fetch was held", at, deadline)
		default:
		}
		if at := testwait.Receive(t, "closeAfterDrain to return once the exit deadline ended the held snippet fetch", waited); !at.Equal(deadline) {
			t.Fatalf("closeAfterDrain returned at %s, want at the exit deadline %s, before the fetch's own %s bound", at, deadline, store.GitHubSnippetReadTimeout)
		}
		if err := testwait.Receive(t, "the held snippet fetch's end", ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("the held snippet fetch ended with %v, want %v", err, context.Canceled)
		}
	})
}

func TestASnippetFetchThatStartsOnceTheExitDeadlinePassedSettlesCancelledWithoutFetching(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.githubSnippets.init()
		served.background().ArmExit(time.Now())
		fetched := false
		_, err := served.githubSnippets.shared(t.Context(), "late", func() (gitHubSnippetFile, bool, error) {
			return gitHubSnippetFile{}, false, nil
		}, func(gitHubSnippetFile, error) {}, func(context.Context) (gitHubSnippetFile, error) {
			fetched = true
			return gitHubSnippetFile{content: "fetched past the exit deadline"}, nil
		})
		if fetched || !errors.Is(err, context.Canceled) {
			t.Fatalf("a snippet fetch that started once the exit deadline passed fetched=%t and settled with %v, want no fetch and %v", fetched, err, context.Canceled)
		}
	})
}

func TestASnippetFetchRunsOnItsStartingRequestsValuesAndCallerKind(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.githubSnippets.init()
		type requestValue struct{}
		tagged := githubrate.WithCaller(context.WithValue(t.Context(), requestValue{}, "the starting request's value"), ResultsCaller)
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
			_, _ = served.githubSnippets.shared(request, "values", func() (gitHubSnippetFile, bool, error) {
				return gitHubSnippetFile{}, false, nil
			}, func(gitHubSnippetFile, error) {}, func(ctx context.Context) (gitHubSnippetFile, error) {
				seen <- fetchValues{ctx.Value(requestValue{}), githubrate.CallerOf(ctx)}
				<-release
				return gitHubSnippetFile{}, nil
			})
		}()
		got := testwait.Receive(t, "the shared snippet fetch to start", seen)
		if got.value != "the starting request's value" || got.caller != ResultsCaller {
			t.Fatalf("the snippet fetch ran with the request value %v and the GitHub caller %q, want %q and its starting request's %q",
				got.value, got.caller, "the starting request's value", ResultsCaller)
		}
	})
}

func TestAnHTTPRequestWaitingOnASnippetFetchIsAnsweredAtTheExitDeadlineWhileHTTPDrains(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.hold("*")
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
		at      time.Time
		status  int
		snippet *gitHubSnippetLines
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := listening.Client().Do(request)
		if err != nil {
			answered <- answer{at: time.Now(), err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		var body gitHubSnippetAnswer
		err = json.NewDecoder(response.Body).Decode(&body)
		answered <- answer{time.Now(), response.StatusCode, body.Snippet, err}
	}()
	testwait.Receive(t, "the snippet request's fetch to reach GitHub", arrived)
	deadline := time.Now().Add(500 * time.Millisecond)
	rig.servers[0].background().ArmExit(deadline)
	drained := make(chan time.Time, 1)
	go func() {
		_ = listening.Config.Shutdown(context.Background())
		drained <- time.Now()
	}()
	got := testwait.Receive(t, "the snippet request's answer once the exit deadline ended its fetch", answered)
	if got.err != nil || got.status != http.StatusOK || got.snippet != nil {
		t.Fatalf("the snippet request answered %d with %+v (%v), want 200 with no snippet", got.status, got.snippet, got.err)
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
	arrived, release := rig.github.hold("*")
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
	request := newDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "the snippet fetch to reach GitHub", arrived)
	if held := claims(); held != 1 {
		t.Fatalf("%d GitHub read claims held while the snippet fetch waits on GitHub, want its 1", held)
	}
	rig.servers[0].background().ArmExit(time.Now())
	answer, body := snippetAnswer(t, testwait.Receive(t, "the snippet request's answer once the exit deadline ended its fetch", responses))
	requireNoSnippet(t, "the snippet fetch the exit deadline ended", answer, body)
	if held := claims(); held != 0 {
		t.Fatalf("%d GitHub read claims held once the exit deadline ended the fetch, want none: another process would wait out the claim's lease", held)
	}
}

func TestBackgroundWaitLeavesReadWorkersARequestStartsWhileHTTPDrainsServed(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.waitBackground()
		answered := served.startBoundedCheck(httptest.NewRequest(http.MethodGet, "/ws/live", nil), func(*http.Request) error { return nil })
		if err := testwait.Receive(t, "the answer of a credential check a request started while HTTP drains", answered); err != nil {
			t.Fatalf("a credential check a request started after the background wait answered %v, want it served", err)
		}
	})
}

func TestBackgroundRunningCountsEachKindOfDetachedAndReadWorkStillRunning(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		release := make(chan struct{})
		if !served.detached.Go(func() { <-release }, func() { <-release }) || !served.goReadWorker(func() { <-release }) {
			t.Fatal("the server refused background work before its shutdown")
		}
		if got, want := served.background().Running(), map[string]int{"detached": 2, "workers": 1}; !maps.Equal(got, want) {
			t.Fatalf("Running = %v, want %v", got, want)
		}
		close(release)
		synctest.Wait()
		if got := served.background().Running(); len(got) != 0 {
			t.Fatalf("Running = %v once the work returned, want no kind", got)
		}
	})
}

func TestAKeyedWriteOnceDetachedWorkClosedIsRefusedAsShuttingDownAndClaimsNoKey(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	rig.server.background().CloseAfterDrain()
	response := rig.send(t, "a", nil, "alice", "after-close")
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SHUTTING_DOWN" {
		t.Fatalf("a keyed write once detached work closed: status=%d code=%s, want 503 SHUTTING_DOWN", response.Code, code)
	}
	if runs := rig.runs.Load(); runs != 0 {
		t.Fatalf("the refused keyed write ran its handler %d times, want none", runs)
	}
	if rows := rig.rows(t); rows != 0 {
		t.Fatalf("the refused keyed write left %d key rows, want none", rows)
	}
}

func TestADeliverySweepOnceDetachedWorkClosedSendsNothingAndLeavesTheSideQuestionOwed(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, agentSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	createTestIssue(t, handler, "SHUT", "An owed side question")
	document := createProjectDocument(t, handler, "SHUT", "Glossary", "# Glossary\n\nA word.\n").ID
	id := sweepRig{t: t, database: database}.strandSideQuestions(document, 1, "30 seconds")[0]
	served.background().CloseAfterDrain()
	if err := served.settleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("the sweep pass once detached work closed returned %v, want nil", err)
	}
	if keys := keysOf(sends); len(keys) != 0 {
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
	served := register(http.NewServeMux(), t.Context(), Deps{})
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	served.background().CloseAfterDrain()
	answers := served.askRewriteSideQuestion(t.Context(), t.Context(), askRewriteRun{}, reviewer.Subject{}, time.Time{})
	if side := testwait.Receive(t, "the refused side question's answer", answers); side.answer.Text != "" || side.message != "" {
		t.Fatalf("the refused side question answered %+v, want no side answer", side)
	}
}
