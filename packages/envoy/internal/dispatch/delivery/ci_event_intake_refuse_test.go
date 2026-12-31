package delivery

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnOlderDeliveryCopiedOntoTheLaneIsRefusedAsADuplicate(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	item := ciEnvelope(contracts.GithubCheckRun, "delivery-older", checkRunBody(970, "failure"))
	r.start()
	r.startRepairLane()
	older := r.publish(item)
	r.awaitAckFloor(older)
	r.awaitRepairFloor(r.publish(runRepair(970, "success", time.Now().UTC().Truncate(time.Microsecond), r.streamEpoch(), older)))
	before := r.readRun(970)
	if before.conclusion != "success" || before.unresolved {
		t.Fatalf("after the delivery and read: %+v; want resolved success", before)
	}
	copied := r.publishWithID(item, "different-message-id")
	r.awaitAckFloor(copied)
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="duplicate"`); got != "1" {
		t.Errorf("duplicate count = %q, want 1", got)
	}
	after := r.readRun(970)
	if after.conclusion != "success" || after.unresolved || after.streamSeq != before.streamSeq || after.delivery != before.delivery {
		t.Errorf("after duplicate: %+v; want unchanged %+v", after, before)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("parked rows = %d, want none", parked)
	}
}

// The listener's write fences share the copy stream, and dispatch-ci's filter, with the copies. The
// copy intake acknowledges each fence and refuses, parks and applies none, while a message under
// another subject outside the copy subjects is still refused and counted (the control). Mutant:
// Decode without the fence case (each fence is counted as refused for its subject; fails).
func TestTheCopyIntakeAcknowledgesTheListenersWriteFencesQuietly(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(133), time.Now().UTC().Truncate(time.Second)
	const suite = 70030
	r.openHead(133, sha)
	ctx, cancel := context.WithCancel(t.Context())
	ended, err := StartDedicatedCIIntake(ctx, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{r.url}, envoybustest.WithName(name))
	}, r.pool, storetest.RawLeases(t, r.pool), r.metrics, CIWindow{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); ended() })
	r.hear(contracts.GithubCheckSuite, "fenced-suite", withSuiteCreated(
		suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusOK)
	last := r.lastSequence(cievidence.CopiesStream)
	fences := 0
	for seq := uint64(1); seq <= last; seq++ {
		if msg, err := r.js.GetMsg(cievidence.CopiesStream, seq); err == nil && strings.HasPrefix(msg.Subject, cievidence.CopiesFenceSubjectPrefix) {
			fences++
		}
	}
	if fences == 0 {
		t.Fatalf("the copy stream holds no write fence among its %d messages; the test needs the listener's fence", last)
	}
	r.awaitCopiesAndReceipts()
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="subject"`); got != "" && got != "0" {
		t.Errorf("the intake refused %s messages for their subject among %d fences, want none", got, fences)
	}
	if parked := r.parkedCount(""); parked != 0 {
		t.Errorf("parked rows = %d, want none", parked)
	}
	if _, err := r.js.Publish(cievidence.CopiesSubjectPrefix+"outside", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, r.lastSequence(cievidence.CopiesStream))
	if got := r.metricValue("envoy_dispatch_ci_intake_refused_total", `reason="subject"`); got != "1" {
		t.Errorf("the message outside the copy subjects was refused %q times for its subject, want 1", got)
	}
}
