package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundCloseAfterDrainCancelsAHeldSnippetFetchAtTheExitDeadline(t *testing.T) {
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

func TestARequestWaitingOnASnippetFetchIsCutAtTheExitDeadlineBeforeHTTPDrains(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.githubSnippets.init()
		started := make(chan struct{})
		type answer struct {
			at  time.Time
			err error
		}
		answered := make(chan answer, 1)
		go func() {
			_, err := served.githubSnippets.shared(t.Context(), "held", func() (gitHubSnippetFile, bool, error) {
				return gitHubSnippetFile{}, false, nil
			}, func(gitHubSnippetFile, error) {}, func(ctx context.Context) (gitHubSnippetFile, error) {
				close(started)
				<-ctx.Done()
				return gitHubSnippetFile{}, ctx.Err()
			})
			answered <- answer{time.Now(), err}
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		deadline := time.Now().Add(store.GitHubSnippetReadTimeout / 3)
		served.background().ArmExit(deadline)
		got := testwait.Receive(t, "the request's wait on the held snippet fetch to end", answered)
		if !got.at.Equal(deadline) || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("the request waiting on the held fetch ended at %s with %v, want at the exit deadline %s with %v, with HTTP not drained and before the fetch's own %s bound",
				got.at, got.err, deadline, context.Canceled, store.GitHubSnippetReadTimeout)
		}
	})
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
		served.closeAfterDrain()
		if served.goReadWorker(func() {}) {
			t.Fatal("closeAfterDrain left read admission open")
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
