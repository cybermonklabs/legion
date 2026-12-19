package processor_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIncomingPrefetchRespectsCountAndByteBoundsWithoutStarvingLargeDeliveries(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	var mu sync.Mutex
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	seen := map[delivery.Route]int{}
	proc := rig.NewProcessor(t, proctest.ProcessorSetup{})
	processor.SetMaterializationHooksForTest(proc.Processor, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		if stage != admission.Incoming {
			return
		}
		mu.Lock()
		seen[d.Route]++
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}, nil)
	runCtx, cancel := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- proc.Run(runCtx) }()
	t.Cleanup(func() {
		releaseAll()
		cancel()
		require.NoError(t, testwait.Receive(t, "processor run to return", ran))
	})

	// Send more Slack small inline deliveries than SlackPrefetchLimit (while far below
	// stores.SlackUnacknowledged = 100) to prove the local message-count cap holds.
	const slackTotal = processor.SlackPrefetchLimit + 12
	for i := range slackTotal {
		body := fmt.Appendf(nil, `{"type":"app_rate_limited","token":"x","team_id":"T%d","api_app_id":"A1"}`, i)
		d := intaketest.Delivery(delivery.Slack, "", body)
		msg, err := d.Message()
		require.NoError(t, err)
		_, err = rig.JS.PublishMsg(msg)
		require.NoError(t, err)
	}

	// Send 512 KiB GitHub inline deliveries exceeding GitHubPrefetchBytes while staying below
	// GitHubPrefetchLimit (32), proving PullMaxBytes stops prefetch before the count cap.
	const inlineSize = delivery.InlineLimit
	const githubInlineCount = 20
	pad := strings.Repeat("a", inlineSize-64)
	githubBody := []byte(`{"action":"opened","pad":"` + pad + `"}`)
	require.LessOrEqual(t, len(githubBody), delivery.InlineLimit)
	for i := range githubInlineCount {
		d := intaketest.Delivery(delivery.GitHub, "prefetch-gh-"+string(rune('a'+i)), githubBody)
		d.Event = "ping"
		msg, err := d.Message()
		require.NoError(t, err)
		_, err = rig.JS.PublishMsg(msg)
		require.NoError(t, err)
	}

	testwait.Until(t, "both routes to saturate their local prefetch budgets", func() ([2]int, bool) {
		sl, err1 := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.Slack))
		gh, err2 := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub))
		if err1 != nil || err2 != nil {
			return [2]int{}, false
		}
		got := [2]int{sl.NumAckPending, gh.NumAckPending}
		return got, sl.NumAckPending == processor.SlackPrefetchLimit && gh.NumAckPending > 0 && gh.NumPending > 0
	})

	// Hold briefly to verify neither durable over-fetches beyond its local bound.
	time.Sleep(150 * time.Millisecond)
	slInfo, err := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.Slack))
	require.NoError(t, err)
	require.Equal(t, processor.SlackPrefetchLimit, slInfo.NumAckPending, "Slack local prefetch exceeded count cap")
	require.Equal(t, uint64(slackTotal-processor.SlackPrefetchLimit), slInfo.NumPending)

	ghInfo, err := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub))
	require.NoError(t, err)
	require.Less(t, ghInfo.NumAckPending, githubInlineCount, "GitHub local prefetch ignored PullMaxBytes byte cap")
	require.LessOrEqual(t, ghInfo.NumAckPending*len(githubBody), processor.GitHubPrefetchBytes, "GitHub prefetched payload exceeded GitHubPrefetchBytes")
	require.Greater(t, ghInfo.NumPending, uint64(0))

	// Enqueue one object-backed delivery exceeding InlineLimit to confirm it progresses once the
	// gate opens with no byte-budget starvation.
	largeBody := []byte(`{"action":"opened","pad":"` + strings.Repeat("b", stores.LargestMessage) + `"}`)
	largeDelivery := intaketest.Delivery(delivery.GitHub, "prefetch-gh-large", largeBody)
	largeDelivery.Event = "ping"
	largeID := intaketest.Identity(t, largeDelivery.Route, largeDelivery.SenderID, largeDelivery.Digest)
	largeDelivery.Object = delivery.ObjectName(largeID, largeDelivery.Attempt)
	objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
	require.NoError(t, err)
	_, err = objects.PutBytes(largeDelivery.Object, largeBody)
	require.NoError(t, err)
	largeMsg, err := largeDelivery.Message()
	require.NoError(t, err)
	_, err = rig.JS.PublishMsg(largeMsg)
	require.NoError(t, err)

	releaseAll()
	testwait.Until(t, "all prefetched and queued deliveries to drain cleanly", func() ([2]uint64, bool) {
		sl, err1 := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.Slack))
		gh, err2 := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub))
		if err1 != nil || err2 != nil {
			return [2]uint64{}, false
		}
		rem := [2]uint64{sl.NumPending + uint64(sl.NumAckPending), gh.NumPending + uint64(gh.NumAckPending)}
		return rem, rem[0] == 0 && rem[1] == 0
	})
}

func TestIncomingPrefetchDrainsMultiBatchBacklogWithoutBatchCompleted(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	const total = 5 * processor.GitHubPrefetchLimit
	for i := range total {
		d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("backlog-gh-%04d", i), []byte(`{"action":"opened"}`))
		d.Event = "ping"
		msg, err := d.Message()
		require.NoError(t, err)
		_, err = rig.JS.PublishMsg(msg)
		require.NoError(t, err)
	}

	p := rig.StartProcessor(t, proctest.ProcessorSetup{})
	testwait.Until(t, "multi-batch GitHub backlog to drain completely", func() (uint64, bool) {
		info, err := rig.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(delivery.GitHub))
		if err != nil {
			return 0, false
		}
		rem := info.NumPending + uint64(info.NumAckPending)
		return rem, rem == 0
	})
	require.Equal(t, int64(total), intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(delivery.GitHub), "outcome": processor.Processed}))
	require.Empty(t, intaketest.LinesOf(t, rig.Logs, "intake pull failed"), "continuous full batches must not fail with 409 Batch Completed")
}
