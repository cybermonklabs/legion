//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestBackgroundWaitJoinsCredentialCheckAfterItsTimeoutAnswer(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		*api.ServerSocketCheckBoundForTest(served) = time.Second
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		handlers := api.ServerSocketHandlersForTest(served)
		handlers.Begin(1)
		answered := api.ServerStartBoundedCheckForTest(served, httptest.NewRequest(http.MethodGet, "/ws/live", nil), func(r *http.Request) error {
			close(started)
			<-release
			return r.Context().Err()
		})
		testwait.Receive(t, "the credential check to start", started)
		if err := testwait.Receive(t, "the credential check's bounded answer", answered); !errors.Is(err, access.ErrCheckPastBoundForTest) {
			t.Fatalf("startBoundedCheck answered %v, want %v", err, access.ErrCheckPastBoundForTest)
		}
		handlers.Done()
		waited := make(chan struct{})
		go func() {
			defer close(waited)
			api.ServerBackgroundForTest(served).Stop()
			api.ServerWaitBackgroundForTest(served)
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the background joins returned while the timed-out credential check still ran")
		default:
		}
		release <- struct{}{}
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the background joins did not return within 1 s after the credential check returned")
		}
	})
}

func TestASocketsHandlerReturnsOnlyOnceItsCheckLoopHasEnded(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const every = time.Minute
		loopWaits, letLoopGo := make(chan struct{}), make(chan struct{})
		var holdNext atomic.Bool
		held := clocktest.WithNow(clock.Real(), func() time.Time {
			if holdNext.CompareAndSwap(true, false) {
				close(loopWaits)
				<-letLoopGo
			}
			return time.Now()
		})
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{CredentialCheck: every, Clock: held})
		checked, leave, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		handler := api.ServerWhileCallerResolvesForTest(served, func(*http.Request) error {
			close(checked)
			return nil
		}, nil, func(http.ResponseWriter, *http.Request) { <-leave })
		go func() {
			defer close(returned)
			handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ws/live", nil))
		}()
		synctest.Wait()
		holdNext.Store(true)
		testwait.Receive(t, "the socket's check loop to reach its check", loopWaits)
		synctest.Wait()
		select {
		case <-checked:
			t.Fatal("the credential check ran while the clock held the socket's check loop")
		default:
		}
		close(leave)
		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("the socket's handler returned while its check loop had a credential check still to start")
		default:
		}
		close(letLoopGo)
		synctest.Wait()
		for what, done := range map[string]chan struct{}{"handler": returned, "credential check": checked} {
			select {
			case <-done:
			default:
				t.Errorf("the socket's %s had not ended once its check loop went on", what)
			}
		}
		if left := api.ServerBackgroundForTest(served).Running(); len(left) != 0 {
			t.Fatalf("the server still counts %v once the socket's handler and its check ended", left)
		}
	})
}

func TestBackgroundWaitJoinsSnippetFetchAfterItsCallerLeaves(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		core.GitHubSnippetFilesInitForTest(api.ServerGithubSnippetsForTest(served))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		answered := make(chan error, 1)
		go func() {
			_, err := api.ServerGithubSnippetsForTest(served).Shared(ctx, "held", func() (core.GitHubSnippetFile, bool, error) {
				return core.GitHubSnippetFile{}, false, nil
			}, func(core.GitHubSnippetFile, error) {}, func(context.Context) (core.GitHubSnippetFile, error) {
				close(started)
				<-release
				return core.GitHubSnippetFile{Content: "released"}, nil
			})
			answered <- err
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		cancel()
		if err := testwait.Receive(t, "the cancelled snippet caller to return", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("shared = %v, want %v", err, context.Canceled)
		}
		waited := make(chan struct{})
		go func() {
			defer close(waited)
			api.ServerBackgroundForTest(served).Stop()
			api.ServerWaitBackgroundForTest(served)
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the background joins returned while the departed caller's shared snippet fetch still ran")
		default:
		}
		release <- struct{}{}
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the background joins did not return within 1 s after the shared snippet fetch returned")
		}
	})
}
