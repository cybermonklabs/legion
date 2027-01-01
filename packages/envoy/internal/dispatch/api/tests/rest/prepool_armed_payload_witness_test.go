//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestPrepoolQueuedPublishReturnsWhileTransportWriterIsHeld(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	hold := testnats.StartHandshakeHold(t, url)
	publisher, err := bus.Connect([]string{hold.URL()}, bus.WithConnectInBackground(),
		bus.WithSilentCutDetection(), bus.WithPublishAcknowledgementClock(clocktest.Held()))
	if err != nil {
		t.Fatalf("connect the queued-message publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	testwait.Eventually(t, "the publisher to connect and read the deployed subjects", func() bool {
		return publisher.HookedConnectionEvents() != 0
	})
	conn := publisher.Connection()
	limit := conn.MaxPayload()
	if limit <= 0 {
		t.Fatalf("the connection reports payload limit %d, want a positive limit before holding its write", limit)
	}
	payload := strings.Repeat("p", int(limit)+1)
	envelope := contracts.AgentSendEnvelope("ses_prepool_armed_payload", "prepool-armed-payload:send", contracts.Message{
		Source: "dispatch", Text: "bounded queued payload lookup", Payload: &payload, ExpectsReply: contracts.ExpectsReplyOptional,
	})
	if err := envelope.Validate(); err != nil {
		t.Fatalf("validate the oversized agent-send envelope before publishing: %v", err)
	}
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	invoking := make(chan uint64, 1)
	served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{
		AgentPublisher: apitest.AgentPublisherFunc(func(ctx context.Context, item contracts.Envelope) (bool, error) {
			invoking <- goroutinetest.ID()
			return publisher.PublishSessionCopy(ctx, item.Topic, item, item.EventID)
		}),
	})
	defer api.ServerNatsExitForTest(served).Expire()
	background := api.ServerBackgroundForTest(served)
	if err := api.ServerNatsExitForTest(served).Ctx.Err(); err != nil {
		t.Fatalf("the API exit cutoff ended before the queued publish: %v", err)
	}
	execution, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if err := execution.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("the queued publish's execution context = %v, want context.Canceled before the actual call", err)
	}
	release := hold.HoldStalledWrite(t, conn)
	defer release()
	var producerReturned, ownerReturned, consumersReturned <-chan struct{}
	t.Cleanup(func() {
		release()
		stop()
		api.ServerNatsExitForTest(served).Expire()
		if producerReturned != nil {
			testwait.ReceiveInCleanup(t, "the actual queued-publish producer to return after releasing the writer", producerReturned)
		}
		if ownerReturned != nil {
			testwait.ReceiveInCleanup(t, "the canonical queued-publish owner Wait to return after releasing the writer", ownerReturned)
		}
		if consumersReturned != nil {
			testwait.ReceiveInCleanup(t, "the early API consumer phase to return during cleanup", consumersReturned)
		}
		joined := make(chan struct{})
		go func() {
			defer close(joined)
			background.Wait()
		}()
		testwait.ReceiveInCleanup(t, "the complete API background owner to join after releasing its dependencies", joined)
	})
	if t.Failed() {
		return
	}
	type publishResult struct {
		duplicate bool
		err       error
	}
	published := make(chan publishResult, 1)
	producerDone := make(chan struct{})
	producerReturned = producerDone
	go func() {
		defer close(producerDone)
		duplicate, err := api.ServerPublishQueuedMessageForTest(served, execution, envelope.Topic, envelope, envelope.EventID)
		published <- publishResult{duplicate: duplicate, err: err}
	}()
	invocation := testwait.Receive(t, "the actual API queued invocation to enter its real bus publisher", invoking)
	got, answered := testwait.Within(published, time.Second)
	if !answered {
		t.Fatal("the oversized API queued publish did not answer within one second while the real writer remained held")
	}
	testwait.Receive(t, "the actual queued-publish producer to return before shutdown entry", producerDone)
	var refusal *bus.MessageTooLargeError
	if got.duplicate || !errors.As(got.err, &refusal) || refusal.MaxPayload != limit || refusal.Size <= limit || refusal.Data != 0 ||
		!errors.Is(got.err, bus.ErrTooLarge) || !errors.Is(got.err, bus.ErrRefused) {
		t.Fatalf("the actual API publish under canceled execution returned duplicate=%t, error=%v; want a physical size refusal against the original payload limit %d", got.duplicate, got.err, limit)
	}
	if errors.Is(got.err, context.Canceled) || errors.Is(got.err, context.DeadlineExceeded) || errors.Is(got.err, bus.ErrReconnecting) ||
		errors.Is(got.err, bus.ErrRequestLostWithConnection) || errors.Is(got.err, bus.ErrUnacknowledged) || errors.Is(got.err, bus.ErrPublishUnconfirmed) {
		t.Fatalf("the physical API refusal was replaced or combined with cancellation or a transport answer: %v", got.err)
	}
	testnats.RequireLockHeld(t, conn)
	ownerDone := make(chan struct{})
	ownerReturned = ownerDone
	go func() {
		defer close(ownerDone)
		served.QueuedPublishes.Wait()
	}()
	if _, returned := testwait.Within(ownerDone, time.Second); !returned {
		t.Fatal("the canonical queued-publish owner Wait did not return within one second while the actual NATS writer remained held")
	}
	testwait.Eventually(t, "the actual API retained invocation to return without releasing the transport writer", func() bool {
		return !goroutinetest.Live(invocation)
	})
	if err := served.QueuedPublishes.WaitContext(execution); err != nil {
		t.Errorf("the queued-publish owner stayed busy after its canonical Wait returned: %v", err)
	}
	if served.QueuedPublishes.Stopped() {
		t.Fatal("queued-publish admission stopped before shutdown entry")
	}
	if err := api.ServerNatsExitForTest(served).Ctx.Err(); err != nil {
		t.Fatalf("the API exit cutoff ended instead of the oversized publish answering: %v", err)
	}
	testnats.RequireLockHeld(t, conn)

	stop()
	background.ArmExit(time.Now().Add(time.Minute))
	consumersDone := make(chan struct{})
	consumersReturned = consumersDone
	go func() {
		defer close(consumersDone)
		background.WaitConsumers()
	}()
	testwait.Receive(t, "the actual early consumer phase to return independently of the stalled queued publisher", consumersDone)
	if served.QueuedPublishes.Stopped() {
		t.Fatal("the WaitConsumers early phase closed queued-publish admission")
	}
	if err := api.ServerNatsExitForTest(served).Ctx.Err(); err != nil {
		t.Fatalf("the early consumer phase ended the armed API exit cutoff: %v", err)
	}
	testnats.RequireLockHeld(t, conn)
}
