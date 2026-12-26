//go:build natslive

package scan_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// An arm whose first open of the liveness bucket gets no answer, as a request to a stream with no
// leader gets none, opens it again and takes the partition: the open waits store.OpenRequestWait,
// it is made again at the arm's next round, and Arm.Run goes on.
func TestAnArmWhoseLivenessBucketOpenGetsNoAnswerOpensItAgain(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 0)
	lost := proxy.LoseAnswers(fanouttest.StreamInfo("KV_"+topology.FanoutLivenessBucket), "", 1, 0)
	arm, err := scan.New(conn, w.pinnedThrough(t, proxy, w.config("replica-a")))
	if err != nil {
		t.Fatalf("the arm of replica-a: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- arm.Run(ctx) }()
	ended, endedWith := false, error(nil)
	t.Cleanup(func() {
		cancel()
		if !ended {
			testwait.Receive(t, "the arm to end its run", done)
		}
		_ = arm.Drain(context.Background())
	})
	testwait.Receive(t, "the arm's first open of the liveness bucket to get no answer", lost.Lost())
	owned := testwait.Until(t, "the arm to take the partition after its first open got no answer", func() ([]uint32, bool) {
		select {
		case endedWith = <-done:
			ended = true
			return nil, true
		default:
		}
		owned := arm.Owned()
		return owned, len(owned) == 1
	})
	if ended {
		t.Fatalf("the arm ended its run with %v after its first open of the liveness bucket got no answer, owning %v", endedWith, owned)
	}
}
