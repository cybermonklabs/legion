//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundWaitJoinsAgentListenerUntilClose(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(clock.Real(), time.Now().Add(time.Second))
	conn, err := net.Dial("unix", listener.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	waited := apitest.WaitParkedIn(t, "background wait", api.ServerWaitBackgroundFuncForTest(served), "duty.(*Work).Wait", "the agent listener was still accepting calls")
	listener.Close(clock.Real(), time.Now().Add(time.Second))
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("background wait did not return within 1 s after the agent listener closed")
	}
}

type probeHeldConn struct {
	net.Conn
	release <-chan struct{}
}

func (c probeHeldConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		<-c.release
	}
	return n, err
}

func TestAgentServeJoinsItsDisconnectProbeBeforeReturning(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served, client := net.Pipe()
		defer func() { _ = served.Close() }()
		defer func() { _ = client.Close() }()
		release := make(chan struct{})
		releaseProbe := sync.OnceFunc(func() { close(release) })
		defer releaseProbe()
		secret := []byte("disconnect-probe-test")
		listener := &core.AgentListener{Ctx: t.Context(), SecretForAPI: secret}
		ids, done := make(chan uint64, 1), make(chan struct{})
		go func() {
			defer close(done)
			ids <- goroutinetest.ID()
			core.AgentListenerServeForTest(listener, probeHeldConn{Conn: served, release: release})
		}()
		id := testwait.Receive(t, "the agent call to start", ids)
		body, err := json.Marshal(agentwire.HelloRequest{Instance: "probe-test"})
		if err != nil {
			t.Fatal(err)
		}
		request, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: secret, Call: agentwire.CallHello, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if err := agentwire.WriteFrame(client, request, agentwire.MaxRequestLimit); err != nil {
			t.Fatal(err)
		}
		if _, err := agentwire.ReadFrame(client, agentwire.AnswerLimit(agentwire.CallHello)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the agent call returned while its disconnect probe was still reading the closed connection")
		default:
		}
		releaseProbe()
		testwait.Receive(t, "the agent call to return once its disconnect probe returned", done)
		synctest.Wait()
		if left := apitest.GoroutinesStartedBy(id); len(left) != 0 {
			t.Fatalf("the agent call returned with its disconnect probe still running: %v", left)
		}
	})
}

func TestProductionReadWorkerRefusalDoesNotRunOrKeepObservationBusy(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
	*api.ServerReadWorkersForTest(served) = &duty.Work{}
	served.ReadWork.Stop()
	called := false
	if served.GoReadWorker(func() { called = true }) {
		t.Fatal("a stopped production read owner admitted a worker")
	}
	if called {
		t.Fatal("the refused production read worker ran")
	}
	if apitest.WorkRunning(*api.ServerReadWorkersForTest(served)) {
		t.Fatal("the refused production read worker left its optional observer busy")
	}
}

func TestARelatedCheckRefusedItsReadWorkersAnswersAtOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{Embedder: &apitest.FakeEmbedder{}})
		served.ReadWork.Stop()
		started := time.Now()
		embedding := core.ServerStartRelatedEmbeddingForTest(served.Server, t.Context(), "beacon keeper")
		testwait.Receive(t, "the refused embedding of the question to settle", core.RelatedEmbeddingDoneForTest(embedding))
		if err := core.RelatedEmbeddingErrForTest(embedding); !errors.Is(err, core.ErrShuttingDown) {
			t.Fatalf("the refused embedding of the question ended with %v, want %v", err, core.ErrShuttingDown)
		}
		check := api.ServerRelatedCheckForTest(served, t.Context(), *core.NewRelatedInputForTest(core.RelatedInputFieldsForTest{
			Project: "REFUSED", Text: "beacon keeper", Question: true, Embedding: embedding, Viewer: api.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		}))
		if check.Outcome != core.RelatedNotMadeForTest || check.Missing != core.RelatedSearchFailedMissingForTest {
			t.Fatalf("the check refused its read workers answered %q (%q), want %q (%q)",
				check.Outcome, check.Missing, core.RelatedNotMadeForTest, core.RelatedSearchFailedMissingForTest)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatalf("the check refused its read workers waited %s before it answered, want none", waited)
		}
	})
}

func TestARouteRosterReadWhoseFetchIsRefusedAnswersAtOnce(t *testing.T) {
	t.Parallel()
	for _, stopped := range []struct {
		name string
		work func(served *api.ServerForTest) *duty.Work
	}{
		{"the read workers", func(served *api.ServerForTest) *duty.Work { return &served.ReadWork }},
		{"the detached work", api.ServerDetachedForTest},
	} {
		for _, awaitStorage := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stopped, storage awaited %t", stopped.name, awaitStorage), func(t *testing.T) {
				t.Parallel()
				testwait.Bubble(t, func(t testing.TB) {
					served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
					stopped.work(served).Stop()
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					roster, err := core.QueuedRouteRosterFinishForTest(&core.QueuedRouteRosterForTest{}, ctx, served.Server, awaitStorage)
					if err != nil {
						t.Fatalf("the read answered %v, want an unreachable roster", err)
					}
					if roster.Answered || roster.Reason != model.RouteReasonUnreachable || !errors.Is(roster.Err, core.ErrShuttingDown) {
						t.Fatalf("the read answered answered=%t reason=%q err=%v, want an unreachable roster for %v",
							roster.Answered, roster.Reason, roster.Err, core.ErrShuttingDown)
					}
					if core.RosterCacheFetchForTest(api.ServerRostersForTest(served)) != nil {
						t.Fatal("the refused fetch stands as the running one, so each later read waits on it")
					}
					if apitest.WorkRunning(api.ServerDetachedForTest(served)) {
						t.Fatal("the refused fetch left the detached work busy, so the server's stop never ends")
					}
				})
			})
		}
	}
}

func TestTheStopOfAdmissionRefusesEveryServerWorkerAndSettlesItsResult(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		api.ServerBackgroundForTest(served).Stop()
		ran := false
		if served.GoReadWorker(func() { ran = true }) {
			t.Fatal("the stop of admission left production read admission open")
		}
		for _, counted := range []*duty.Work{&served.Subscriptions, &served.AgentSubscriptions} {
			running := api.ServerRunSubscriptionForTest(served, t.Context(), counted, func(context.Context) { ran = true })
			testwait.Receive(t, "the refused subscription's completed lifetime", api.RunningSubscriptionDoneForTest(running))
		}
		core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
		_, err := api.ServerGithubSnippetsForTest(served).Shared(t.Context(), "late", func() (core.GitHubSnippetFile, bool, error) {
			return core.GitHubSnippetFile{}, false, nil
		}, func(core.GitHubSnippetFile, error) {}, func(context.Context) (core.GitHubSnippetFile, error) {
			ran = true
			return core.GitHubSnippetFile{}, nil
		})
		if err == nil {
			t.Fatal("the stop of admission left shared snippet fetch admission open")
		}
		if served.AgentInterrupts.Go(func() { ran = true }) {
			t.Fatal("the stop of admission left agent interrupt admission open")
		}
		synctest.Wait()
		if ran {
			t.Fatal("a worker admitted after the stop of admission ran")
		}
		press, admitted := api.ServerReadPressTimeForTest(served, t.Context(), time.Now().Add(time.Second))
		if admitted {
			t.Fatal("the stop of admission left the press-time read admitted")
		}
		if _, err := api.PressTimeWaitForTest(press, t.Context()); err == nil {
			t.Fatal("a refused press-time read did not settle its result")
		}
	})
}
