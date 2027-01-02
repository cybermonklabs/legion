//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The read of the event log that finds a result's event wakes the settler for the mark of that result.
// The wake here is the log's alone, so the mark's own notification reaches nobody, and the result is
// recorded only once the loop rests with no timer.
func TestAResultIsSettledOnItsEventAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	loop := runServedCheckStatesLoop(t, rig, hubtest.Wakes(t, rig.Database, events.EventsChannel)[0])
	testwait.Next(t, "the loop to rest with nothing owed", &loop.reports, func(report loopReport) bool { return !report.armed })

	after := apitest.LastEventID(t, rig.Database)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	published := testwait.Until(t, "the loop to publish the state that the result changed", func() ([]apitest.CheckStatesEvent, bool) {
		changed := apitest.CheckStateEventsAfter(t, rig.Database, after)
		return changed, len(changed) > 0
	})
	apitest.WantEvents(t, "the pass after the result", published, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
}
