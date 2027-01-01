//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundWaitConsumersKeepsQueuedPublishCutoffAtOriginalDeadline(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		lifetime, stop := context.WithCancel(t.Context())
		defer stop()
		entered, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		recorder := conversations.NewAgentPublishRecorder()
		served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{
			AgentPublisher: apitest.AgentPublisherFunc(func(ctx context.Context, envelope contracts.Envelope) (bool, error) {
				close(entered)
				<-release
				return recorder.PublishSessionCopy(ctx, envelope.Topic, envelope, envelope.EventID)
			}),
		})
		background := api.ServerBackgroundForTest(served)
		deadline := time.Now().Add(4 * time.Second)
		background.ArmExit(deadline)
		synctest.Sleep(time.Second)
		stop()
		background.WaitConsumers()
		background.WaitConsumers()

		published, returned := make(chan error, 1), make(chan struct{})
		envelope := contracts.AgentSendEnvelope("ses_phase", "held-at-cutoff", contracts.Message{Text: "held queued message"})
		go func() {
			defer close(returned)
			_, err := api.ServerPublishQueuedMessageForTest(served, t.Context(), envelope.Topic, envelope, envelope.EventID)
			published <- err
		}()
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("WaitConsumers closed queued-publish admission before the external producer ran")
		}
		synctest.Sleep(time.Until(deadline) - time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-published:
			t.Fatalf("the held queued publish answered before the original cutoff: %v", err)
		default:
		}
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case err := <-published:
			if !errors.Is(err, conversations.ErrQueuedPublishWaitAtExitForTest) {
				t.Fatalf("the queued publish answered %v at the original cutoff, want an unconfirmed publish", err)
			}
		default:
			t.Fatal("WaitConsumers suppressed or postponed the queued publish's original cutoff")
		}
		testwait.Receive(t, "the external queued-publish producer's actual return", returned)

		waited := make(chan struct{})
		go func() { defer close(waited); background.Wait() }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the complete background wait returned while the actual queued publisher invocation was held")
		default:
		}
		release <- struct{}{}
		testwait.Receive(t, "the complete background wait to join the released queued publisher invocation", waited)
		background.WaitConsumers()
		background.Wait()
	})
}

func TestBackgroundWaitPreservesHealthyQueuedPublishAndStopsUnusedCutoff(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		lifetime, stop := context.WithCancel(t.Context())
		defer stop()
		entered, release := make(chan struct{}), make(chan struct{})
		releasePublish := sync.OnceFunc(func() { close(release) })
		defer releasePublish()
		publishStarted := sync.OnceFunc(func() { close(entered) })
		recorder := conversations.NewAgentPublishRecorder()
		served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{
			AgentPublisher: apitest.AgentPublisherFunc(func(ctx context.Context, envelope contracts.Envelope) (bool, error) {
				publishStarted()
				<-release
				return recorder.PublishSessionCopy(ctx, envelope.Topic, envelope, envelope.EventID)
			}),
		})
		background := api.ServerBackgroundForTest(served)
		deadline := time.Now().Add(4 * time.Second)
		background.ArmExit(deadline)
		stop()
		background.WaitConsumers()
		envelope := contracts.AgentSendEnvelope("ses_phase", "healthy-before-cutoff", contracts.Message{Text: "healthy queued message"})
		type result struct {
			duplicate bool
			err       error
		}
		published, returned := make(chan result, 1), make(chan struct{})
		go func() {
			defer close(returned)
			duplicate, err := api.ServerPublishQueuedMessageForTest(served, t.Context(), envelope.Topic, envelope, envelope.EventID)
			published <- result{duplicate: duplicate, err: err}
		}()
		testwait.Receive(t, "the post-consumer-phase queued publish to enter its publisher", entered)
		releasePublish()
		if got := testwait.Receive(t, "the healthy queued publish's actual answer", published); got.duplicate || got.err != nil {
			t.Fatalf("the healthy queued publish answered duplicate=%v, error=%v; want a new stored message", got.duplicate, got.err)
		}
		testwait.Receive(t, "the healthy queued-publish producer's actual return", returned)
		background.Wait()
		stored := recorder.Published()
		if len(stored) != 1 || stored[0].PayloadSummary != "healthy queued message" {
			t.Fatalf("the publisher stored %v, want the healthy message admitted after WaitConsumers", stored)
		}
		synctest.Sleep(time.Until(deadline) + time.Second)
		synctest.Wait()
		if err := api.ServerNatsExitForTest(served).Ctx.Err(); err != nil {
			t.Fatalf("the complete background wait left its unused cutoff active: %v", err)
		}
		if _, err := api.ServerPublishQueuedMessageForTest(served, t.Context(), envelope.Topic, envelope, envelope.EventID); !errors.Is(err, conversations.ErrQueuedPublishNotStartedAtExitForTest) {
			t.Fatalf("a queued publish after the complete background wait answered %v, want admission refused", err)
		}
	})
}

func TestBackgroundWaitConsumersAndFullWaitJoinSameSubscriptionPhase(t *testing.T) {
	t.Parallel()
	for _, fullFirst := range []bool{false, true} {
		name := "consumers first"
		if fullFirst {
			name = "full wait first"
		}
		t.Run(name, func(t *testing.T) {
			lifetime, stop := context.WithCancel(t.Context())
			defer stop()
			logged := &heldContextCallbackLog{entered: make(chan struct{}), release: make(chan struct{})}
			releaseLog := sync.OnceFunc(func() { close(logged.release) })
			defer releaseLog()
			served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{Logger: slog.New(slog.NewTextHandler(logged, nil))})
			background := api.ServerBackgroundForTest(served)
			started, release := make(chan struct{}), make(chan struct{})
			releaseSubscription := sync.OnceFunc(func() { close(release) })
			defer releaseSubscription()
			running := api.ServerRunSubscriptionForTest(served, t.Context(), &served.AgentSubscriptions, func(context.Context) {
				close(started)
				<-release
			})
			*access.RunningSubscriptionAgentExitForTest(running) = api.ServerNatsExitForTest(served)
			testwait.Receive(t, "the actual agent subscription to start", started)
			background.ArmExit(time.Now())
			running.Stop()
			stop()

			first := background.WaitConsumers
			if fullFirst {
				first = background.Wait
			}
			startWait := func(wait func()) (uint64, <-chan struct{}) {
				ids, returned := make(chan uint64, 1), make(chan struct{})
				go func() {
					defer close(returned)
					ids <- goroutinetest.ID()
					wait()
				}()
				return testwait.Receive(t, "the named background wait to start", ids), returned
			}
			remains := func(returned <-chan struct{}, while string) func() string {
				return func() string {
					select {
					case <-returned:
						return "a named background wait returned while " + while
					default:
						return ""
					}
				}
			}
			id, firstReturned := startWait(first)
			apitest.AwaitParked(t, "the first named background wait", id, apitest.WorkWaitState, "duty.(*Work).Wait", func() string {
				select {
				case <-logged.entered:
					return "the deferred-subscription observation ran before the subscription's actual return"
				default:
					return remains(firstReturned, "the actual subscription was held")()
				}
			})
			waiters := make([]<-chan struct{}, 0, 5)
			for _, wait := range []func(){background.WaitConsumers, background.Wait, background.WaitConsumers} {
				id, returned := startWait(wait)
				apitest.AwaitParked(t, "a concurrent named background wait", id, "", "api.(*server).waitBackgroundConsumers",
					remains(returned, "the actual subscription was held"))
				waiters = append(waiters, returned)
			}
			select {
			case <-logged.entered:
				t.Fatal("the deferred-subscription observation ran before the subscription's actual return")
			default:
			}
			releaseSubscription()
			testwait.Receive(t, "the joined subscription's deferred observation to reach its logger", logged.entered)
			apitest.AwaitParked(t, "the first named wait in its deferred observation", id, apitest.WorkWaitState, "routes_test.(*heldContextCallbackLog).Write",
				remains(firstReturned, "the first-phase observation was held"))
			for _, wait := range []func(){background.WaitConsumers, background.Wait} {
				id, returned := startWait(wait)
				apitest.AwaitParked(t, "a named wait joining the still-running observation", id, "", "api.(*server).waitBackgroundConsumers",
					remains(returned, "the first-phase observation was held"))
				waiters = append(waiters, returned)
			}
			for _, returned := range waiters {
				if reason := remains(returned, "the first-phase observation was held")(); reason != "" {
					t.Fatal(reason)
				}
			}
			releaseLog()
			testwait.Receive(t, "the first named wait to finish the whole early phase", firstReturned)
			for _, returned := range waiters {
				testwait.Receive(t, "each concurrent named wait to join the whole early phase", returned)
			}
			background.WaitConsumers()
			background.Wait()
			if got := logged.calls.Load(); got != 1 {
				t.Fatalf("the joined subscription produced %d deferred observations, want one", got)
			}
			if line := logged.buffer.String(); !strings.Contains(line, "joined agent-stream subscriptions after the socket stop deadline") || !strings.Contains(line, "subscriptions=1") {
				t.Fatalf("the joined subscription's deferred observation was lost: %s", line)
			}
		})
	}
}
