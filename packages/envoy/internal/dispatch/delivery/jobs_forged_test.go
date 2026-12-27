package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheJobIntakeDropsAForgedDeliveryWithoutRunningOrAnsweringIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	second := changeTestRun(501, DeliveryRunKindDeploy, time.Now(), time.Now())
	require.NoError(t, UpsertRun(ctx, pool, second))
	fake := newJobsFake(t)
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: envoybus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	publisher, err := envoybus.ConnectCommand(t.Name(), []string{url}, func(string) (string, bool) { return "", false }, "")
	require.NoError(t, err)
	t.Cleanup(publisher.Close)
	clock := fakeIntakeClock()
	jobs := newJobIntake(tuningFor(t), publisher, pool, deliveryTestLeases(t, pool), fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool))
	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); jobs.Run(running) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the job intake to stop", done)
	})
	var inbox string
	testwait.Eventually(t, "the job intake's binding", func() bool {
		info, err := js.ConsumerInfo(envoybus.Stream, envoybus.DispatchJobDurable)
		if err != nil || !info.PushBound {
			return false
		}
		inbox = info.Config.DeliverSubject
		return true
	})
	const notice = "notifications.notice.forged-job"
	notices, err := admin.SubscribeSync(notice)
	require.NoError(t, err)
	require.NoError(t, admin.FlushWithContext(testwait.Context(t)))
	forged, err := json.Marshal(contracts.Envelope{Topic: "notifications.github.acme.widgets.job.501.completed", Payload: jobPayload("acme/widgets", 501)})
	require.NoError(t, err)
	require.NoError(t, admin.PublishRequest(inbox, notice, forged))
	genuine, err := json.Marshal(contracts.Envelope{Topic: "notifications.github.acme.widgets.job.500.completed", Payload: jobPayload("acme/widgets", 500)})
	require.NoError(t, err)
	_, err = js.Publish("notifications.github.acme.widgets.job.500.completed", genuine)
	require.NoError(t, err)
	testwait.Eventually(t, "the genuine job to schedule its read", func() bool {
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		return jobs.pending[runKey{repo: "acme/widgets", runID: 500}] != nil
	})
	jobs.mu.Lock()
	_, forgedScheduled := jobs.pending[runKey{repo: "acme/widgets", runID: 501}]
	jobs.mu.Unlock()
	require.False(t, forgedScheduled, "the forged delivery must not schedule a job")
	clock.Advance(jobQuiet)
	require.Equal(t, int32(1), fake.calls.Load())
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 500)
	require.NoError(t, err)
	require.Len(t, stored, 2)
	stored, err = ListRunJobs(ctx, pool, "acme/widgets", 501)
	require.NoError(t, err)
	require.Empty(t, stored)
	testwait.Eventually(t, "the genuine job's acknowledgement", func() bool {
		info, err := js.ConsumerInfo(envoybus.Stream, envoybus.DispatchJobDurable)
		return err == nil && info.AckFloor.Stream > 0 && info.NumAckPending == 0
	})
	pending, _, err := notices.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "the forged reply subject must receive no acknowledgement")
}
