//go:build natslive

package router_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A router arm whose first open of the liveness bucket gets no answer, as a request to a stream
// with no leader gets none, opens it again and runs the router and the partition: the open waits
// store.OpenRequestWait, it is made again at the arm's next round, and Arm.Run goes on.
func TestARouterArmWhoseLivenessBucketOpenGetsNoAnswerOpensItAgain(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	conn, proxy := w.rig.ConnectFanout(t, 0)
	lost := proxy.LoseAnswers(fanouttest.StreamInfo("KV_"+topology.FanoutLivenessBucket), "", 1, 0)
	arm, r := w.startArmOn(t, conn, proxy, w.config("replica-a"))
	testwait.Receive(t, "the arm's first open of the liveness bucket to get no answer", lost.Lost())
	testwait.Until(t, "the arm to run the router and the partition after its first open got no answer", func() (string, bool) {
		r.requireRunning(t)
		owned := arm.Owned()
		return fmt.Sprintf("routing %t, partitions %v", arm.Routing(), owned), arm.Routing() && len(owned) == 1
	})
}
