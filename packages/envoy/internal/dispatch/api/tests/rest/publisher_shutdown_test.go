//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the process-wide default logger (captureLog, logtest.SetDefault).
func TestDispatchQueuedPublishesStopWaitingAtExitDeadline(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for _, row := range []struct {
		name     string
		detached bool
	}{
		{"detached delivery", true},
		{"request still running after the background joins", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
			hold := testnats.StartHandshakeHold(t, url)
			publisher, err := envoybustest.Connect([]string{hold.URL()}, envoybustest.WithConnectInBackground(),
				envoybustest.WithSilentCutDetection(), envoybustest.WithPublishAcknowledgementClock(clocktest.Held()), envoybustest.WithLogger(envoybustest.Logger(t)))
			if err != nil {
				t.Fatalf("connect the publisher: %v", err)
			}
			testcleanup.Add(t, publisher.Close)
			testwait.Eventually(t, "the publisher to connect and read the deployed subjects", func() bool {
				return publisher.HookedConnectionEvents() != 0
			})
			conn := publisher.Connection()
			hold.HoldStalledWrite(t, conn)
			if t.Failed() {
				return
			}
			lifetime, stop := context.WithCancel(t.Context())
			defer stop()
			served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{AgentPublisher: publisher})

			pending := *conversations.NewPendingMessageDeliveryForTest(conversations.PendingMessageDeliveryFieldsForTest{Resolved: *conversations.NewResolvedMentionForTest(conversations.ResolvedMentionFieldsForTest{AttemptSessionID: "ses_stalled", Delivery: "send"})})
			queue := func(key string) (conversations.SendOutcomeForTest, error) {
				return api.ServerQueueForUnknownSessionForTest(served, t.Context(), model.Message{Body: "queue this"}, pending,
					key, contracts.ExpectsReplyOptional, "no live session ses_stalled", time.Now().Add(model.IntentSendWindow))
			}
			type result struct {
				outcome conversations.SendOutcomeForTest
				cutoff  error
				at      time.Time
			}
			publishing, published := make(chan uint64, 1), make(chan result, 1)
			settling, settled := apitest.HeldUntilReleased(t)
			defer settled()
			run := func() {
				publishing <- goroutinetest.ID()
				outcome, cutoff := queue("msg-1:send")
				published <- result{outcome: outcome, cutoff: cutoff, at: time.Now()}
				<-settling
			}
			if row.detached {
				api.ServerDetachedForTest(served).Go(run)
			} else {
				go run()
			}
			id := testwait.Receive(t, "the queued publish to start", publishing)
			apitest.AwaitParked(t, "the queued publish", id, "select", "api/conversations.(*Server).publishQueuedMessage", func() string {
				select {
				case got := <-published:
					return fmt.Sprintf("the queued publish finished before shutdown: %+v, cutoff %v", got.outcome, got.cutoff)
				default:
					return ""
				}
			})

			stop()
			deadline := time.Now().Add(time.Second)
			waiting, continued := make(chan uint64, 1), make(chan time.Time, 1)
			go func() {
				waiting <- goroutinetest.ID()
				core.NatsExitWaitArmForTest(api.ServerNatsExitForTest(served), deadline)
				api.ServerWaitBackgroundForTest(served)
				continued <- time.Now()
			}()
			if row.detached {
				id := testwait.Receive(t, "the shutdown wait to start", waiting)
				apitest.AwaitParked(t, "the shutdown wait", id, apitest.WorkWaitState, "duty.(*Work).Wait", func() string {
					select {
					case <-continued:
						return "shutdown skipped the detached delivery"
					default:
						return ""
					}
				})
				if !time.Now().Before(deadline) {
					t.Fatal("the shutdown wait did not reach the detached join before the exit deadline")
				}
			} else if at := testwait.Receive(t, "the background joins to finish while the request still runs", continued); !at.Before(deadline) {
				t.Fatal("the background joins did not finish before the exit deadline")
			}

			var got result
			testnats.AnswersWithin(t, 3*time.Second, "the publish to answer at the exit deadline", func() error {
				got = <-published
				return nil
			})
			if late := got.at.Sub(deadline); late < 0 || late > time.Second {
				t.Fatalf("publish returned %s after the exit deadline, want between 0 and 1s", late)
			}
			if conversations.SendOutcomeQueuedForTest(&got.outcome) || conversations.SendOutcomeDuplicateForTest(&got.outcome) || conversations.SendOutcomeEnvelopeIDForTest(&got.outcome) != nil ||
				conversations.SendOutcomeFailureForTest(&got.outcome) != "" || !errors.Is(got.cutoff, conversations.ErrQueuedPublishWaitAtExitForTest) {
				t.Fatalf("cutoff recorded %+v, cutoff %v; want a recoverable unconfirmed publish with no envelope ID", got.outcome, got.cutoff)
			}
			testnats.RequireLockHeld(t, conn)
			if row.detached {
				select {
				case <-continued:
					t.Fatal("the exit deadline ended the detached work instead of only its publish")
				default:
				}
			} else {
				var late conversations.SendOutcomeForTest
				var cutoff error
				testnats.AnswersWithin(t, time.Second, "a publish started after the exit deadline", func() error {
					late, cutoff = queue("msg-2:send")
					return nil
				})
				if conversations.SendOutcomeQueuedForTest(&late) || conversations.SendOutcomeDuplicateForTest(&late) || conversations.SendOutcomeEnvelopeIDForTest(&late) != nil ||
					conversations.SendOutcomeFailureForTest(&late) != "" || !errors.Is(cutoff, conversations.ErrQueuedPublishNotStartedAtExitForTest) {
					t.Fatalf("late queue call recorded %+v, cutoff %v; want a recoverable cutoff before any publish", late, cutoff)
				}
			}
			settled()
			if row.detached {
				testwait.Receive(t, "shutdown to continue when the detached delivery finishes", continued)
			}
		})
	}
}
