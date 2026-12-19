//go:build unix

package sweep_test

import (
	"net/http"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The delivery the receiver-backed rows have GitHub send: a workflow_run's recorded body.
const (
	sentEvent   = "workflow_run"
	sentFixture = "workflow-run-default-branch-push.json"
)

// stored is each delivery the delivery stream holds of the GitHub route, n of them, read through
// the durable and none acknowledged.
func stored(t *testing.T, rig *sweepRig, n int) []delivery.Delivery {
	t.Helper()
	var read []delivery.Delivery
	for _, msg := range intaketest.Take(t, rig.base.JS, delivery.GitHub, n) {
		d, err := delivery.Read(testnats.Context(t), msg, nil)
		require.NoError(t, err)
		read = append(read, d)
	}
	return read
}

// attemptsPath is the redelivery request of the attempt id.
func attemptsPath(id int64) string {
	return "POST /app/hook/deliveries/" + strconv.FormatInt(id, 10) + "/attempts"
}

// The App hook's failed delivery is asked for again (R12): under each example App, configured
// alone, GitHub fails to reach the receiver with a delivery; once the receiver is up, the sweep's
// pass asks GitHub to send it again with the failed attempt's id, through the stand-in for
// Cipher's proxy, and GitHub's redelivery reaches the receiver, which stores it under its sender's
// id and the App's webhook id; the record counts the ask, and the next pass reads GitHub's OK
// attempt and closes the record with no further request.
func TestTheAppHooksFailedDeliveryIsRedelivered(t *testing.T) {
	t.Parallel()
	for _, app := range proctest.ExampleApps() {
		t.Run(app.Hook.Owner, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, app.Hook, withinTheKeep)
			receiver := rig.base.StartReceiver(t, intaketest.ReceiverSetup{})
			var up atomic.Bool
			toIntake := toReceiver(t, receiver, app.Hook, intaketest.GitHubFixture(t, sentFixture))
			log := newHookLog(t, rig.clock, func(guid, event string) int {
				if !up.Load() {
					return unreachable(guid, event)
				}
				return toIntake(guid, event)
			})
			proxy := rig.serve(log)
			const guid = "b1d2c3e4-0000-4000-8000-000000000101"
			failed := log.send(guid, sentEvent, false)
			require.Equal(t, http.StatusBadGateway, failed.StatusCode)
			require.Zero(t, rig.base.Stored(t), "the delivery GitHub could not send was stored")

			up.Store(true)
			rig.clock.Advance(time.Minute)
			swept := rig.sweeper(t, "processor-a")
			report := pass(t, swept)
			require.Equal(t, 1, report.Asked, "the failed delivery was not asked for again")
			require.Equal(t, []string{attemptsPath(failed.ID)}, callsOf(proxy.Redeliveries()), "the redelivery request names the failed attempt")
			attempts := log.Attempts(guid)
			require.Len(t, attempts, 2, "GitHub sent the delivery %d times", len(attempts))
			require.True(t, attempts[1].Redelivery)
			require.Equal(t, "OK", attempts[1].Status, "the receiver did not take the redelivery")
			got := stored(t, rig, 1)
			require.Equal(t, guid, got[0].SenderID, "the stored delivery's sender id")
			require.Equal(t, app.Hook.ID, got[0].Hook, "the stored delivery's hook is not the App's webhook id")
			require.Equal(t, 1, rig.recordOf(t, guid).Attempts, "the record does not count the ask")

			rig.clock.Advance(sweep.Interval)
			pass(t, swept)
			require.Len(t, proxy.Redeliveries(), 1, "a delivery GitHub recorded OK was asked for again")
			require.True(t, rig.recordOf(t, guid).Delivered, "the record of a delivery GitHub recorded OK is not closed")
		})
	}
}

// A delivery the receiver refused at a full store is asked for again once the store has room
// (R12): the delivery stream holds one delivery and holds one already, so the receiver answers the
// delivery 503 and GitHub records the failure. The sweep asks again, and GitHub's redelivery meets
// the full store again; the record keeps its next attempt. The processor then takes the delivery
// that filled the store, and the sweep's pass at the record's next attempt asks again, GitHub's
// redelivery is stored, and the next pass closes the record. A sweep that gives up a delivery
// after a refusal at a full store fails the row.
func TestADeliveryRefusedAtAFullStoreIsAskedForAgain(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep, intaketest.DeliveriesMessages(1))
	receiver := rig.base.StartReceiver(t, intaketest.ReceiverSetup{})
	toIntake := toReceiver(t, receiver, rig.hook, intaketest.GitHubFixture(t, sentFixture))
	require.Equal(t, http.StatusOK, toIntake("b1d2c3e4-0000-4000-8000-000000000201", sentEvent), "the delivery that fills the store")
	log := newHookLog(t, rig.clock, toIntake)
	proxy := rig.serve(log)
	const guid = "b1d2c3e4-0000-4000-8000-000000000202"
	refused := log.send(guid, sentEvent, false)
	require.Equal(t, http.StatusServiceUnavailable, refused.StatusCode, "the receiver did not refuse the delivery at its full store")

	rig.clock.Advance(time.Minute)
	swept := rig.sweeper(t, "processor-a")
	pass(t, swept)
	require.Len(t, proxy.Redeliveries(), 1, "the delivery refused at a full store was not asked for again")
	attempts := log.Attempts(guid)
	require.Len(t, attempts, 2)
	require.Equal(t, http.StatusServiceUnavailable, attempts[1].StatusCode, "the redelivery met no full store")
	record := rig.recordOf(t, guid)
	require.False(t, record.Expired, "the delivery refused at a full store was given up")
	require.True(t, record.NextAttemptAt.After(rig.clock.Now()), "the record holds no later attempt: %s", record.NextAttemptAt)

	// The processor takes the delivery that filled the store, and the store has room.
	filled := intaketest.Take(t, rig.base.JS, delivery.GitHub, 1)
	require.NoError(t, filled[0].AckSync())
	rig.clock.Set(record.NextAttemptAt)
	pass(t, swept)
	require.Len(t, proxy.Redeliveries(), 2, "the pass at the record's next attempt did not ask again")
	attempts = log.Attempts(guid)
	require.Equal(t, "OK", attempts[len(attempts)-1].Status, "the redelivery was not stored once the store had room")
	require.Equal(t, guid, stored(t, rig, 1)[0].SenderID)

	rig.clock.Advance(sweep.Interval)
	pass(t, swept)
	require.Len(t, proxy.Redeliveries(), 2, "a stored delivery was asked for again")
	require.True(t, rig.recordOf(t, guid).Delivered, "the record of the stored delivery is not closed")
	require.Empty(t, intaketest.LinesOf(t, rig.logs, sweep.GaveUpLine), "a delivery was given up")
}

// passLines is each PassLine of the rig's sweeps, in order.
func passLines(t *testing.T, rig *sweepRig) []map[string]any {
	t.Helper()
	return intaketest.LinesOf(t, rig.logs, sweep.PassLine)
}

// listed is the GUIDs of the line's member member, a list of deliveries.
func listed(line map[string]any, member string) map[string]string {
	got := map[string]string{}
	entries, _ := line[member].([]any)
	for _, entry := range entries {
		fields := entry.(map[string]any)
		due, _ := fields["due_at"].(string)
		if due == "" {
			due, _ = fields["next_attempt_at"].(string)
		}
		got[fields["guid"].(string)] = due
	}
	return got
}

// A redelivery Cipher's proxy refused is sent again at the time its record stores, by a sweeper
// started after the one that met the refusal (R12): the stand-in refuses the first redelivery
// APP_TOKEN_REFUSED, as the proxy does at this head; that sweeper stops, and another starts on the
// same bucket once its lease has ended. Each pass's PassLine is read: the new sweeper's pass before
// the record's next_attempt_at sends nothing and leaves the delivery for that time, and its first
// pass at that time sends the redelivery, naming the time it was due at. A sweep that keeps its
// next try in memory alone, and one that passes over the due record on that first pass, fail.
func TestARefusedRedeliveryIsSentAgainAtItsStoredTimeAfterARestart(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
	log := newHookLog(t, rig.clock, unreachable)
	proxy := rig.serve(log)
	refusals := 0
	proxy.refuseRedelivery = func(string) bool { refusals++; return refusals == 1 }
	const guid = "b1d2c3e4-0000-4000-8000-000000000301"
	failed := log.send(guid, sentEvent, false)
	rig.clock.Advance(time.Minute)
	pass(t, rig.sweeper(t, "processor-a"))
	due := rig.recordOf(t, guid).NextAttemptAt
	require.Equal(t, 1, rig.recordOf(t, guid).Refusals, "the proxy's refusal is not on the record")

	restarted := rig.sweeper(t, "processor-a-restarted")
	rig.clock.Set(rig.clock.Now().Add(sweep.LeaseTerm + time.Second))
	require.True(t, rig.clock.Now().Before(due), "the restart is not before the record's next attempt")
	report := pass(t, restarted)
	require.True(t, report.Leased, "the restarted sweeper took no lease once the first one's ended")
	require.Len(t, proxy.Redeliveries(), 1, "a pass before the record's next attempt sent the redelivery")
	lines := passLines(t, rig)
	before := lines[len(lines)-1]
	require.Equal(t, map[string]string{guid: due.Format(time.RFC3339Nano)}, listed(before, "left"),
		"the pass before the record's next attempt does not leave the delivery for that time: %v", before)

	rig.clock.Set(due)
	pass(t, restarted)
	redeliveries := proxy.Redeliveries()
	require.Len(t, redeliveries, 2, "the first pass at the record's next attempt did not send the redelivery")
	require.Equal(t, attemptsPath(failed.ID), redeliveries[1].String())
	lines = passLines(t, rig)
	at := lines[len(lines)-1]
	require.Equal(t, map[string]string{guid: due.Format(time.RFC3339Nano)}, listed(at, "asked"),
		"the pass at the record's next attempt does not name the delivery asked and its due time: %v", at)
	require.Equal(t, rig.hook.ID, at["hook"], "the pass line's hook is not the webhook id")
}

// Each delivery a sweep gives up at GitHub's 3-day keep writes one GaveUpLine at ERROR, with the
// hook, the sender's id and the time of its first failed attempt (R12). Three deliveries fail a
// minute apart and a fourth two days later; every redelivery is refused, so each is asked again at
// its record's next attempt, until GitHub no longer lists the first failures and their records,
// which the index brings back, reach the keep: two at one pass and the third at the next. The
// fourth is asked again and not given up, and a pass after gives none up again.
func TestASweepWritesOneLineForEachDeliveryItGivesUp(t *testing.T) {
	t.Parallel()
	start := withinTheKeep
	rig := newSweepRig(t, proctest.FirstApp.Hook, start)
	log := newHookLog(t, rig.clock, unreachable)
	proxy := rig.serve(log)
	proxy.refuseRedelivery = func(string) bool { return true }
	guids := []string{"b1d2c3e4-0000-4000-8000-000000000401", "b1d2c3e4-0000-4000-8000-000000000402", "b1d2c3e4-0000-4000-8000-000000000403"}
	firsts := map[string]time.Time{}
	for _, guid := range guids {
		firsts[guid] = log.send(guid, sentEvent, false).DeliveredAt
		rig.clock.Advance(time.Minute)
	}
	const kept = "b1d2c3e4-0000-4000-8000-000000000404"
	rig.clock.Set(start.Add(48 * time.Hour))
	log.send(kept, sentEvent, false)

	swept := rig.sweeper(t, "processor-a")
	rig.clock.Set(start.Add(sweep.Keep - 2*time.Minute))
	rig.passAtPace(t, swept)
	require.Len(t, proxy.Redeliveries(), 4, "the pass did not ask again for each failed delivery")
	require.Empty(t, intaketest.LinesOf(t, rig.logs, sweep.GaveUpLine), "a delivery within the keep was given up")

	rig.clock.Set(start.Add(sweep.Keep + 90*time.Second))
	report := rig.passAtPace(t, swept)
	require.Equal(t, 2, report.GaveUp, "the pass did not give up the two deliveries past the keep")
	rig.clock.Set(start.Add(sweep.Keep + 10*time.Minute))
	report = rig.passAtPace(t, swept)
	require.Equal(t, 1, report.GaveUp, "the pass did not give up the third delivery past the keep")
	rig.clock.Advance(time.Minute)
	rig.passAtPace(t, swept)

	lines := map[string]map[string]any{}
	for _, line := range intaketest.LinesOf(t, rig.logs, sweep.GaveUpLine) {
		guid, _ := line["sender_id"].(string)
		require.NotContains(t, lines, guid, "a second %q line of %s: %v", sweep.GaveUpLine, guid, line)
		lines[guid] = line
	}
	require.Len(t, lines, len(guids), "one %q line for each delivery given up:\n%s", sweep.GaveUpLine, rig.logs.String())
	for _, guid := range guids {
		line, ok := lines[guid]
		require.True(t, ok, "no %q line of %s", sweep.GaveUpLine, guid)
		require.Equal(t, "ERROR", line["level"], "the line of %s: %v", guid, line)
		require.Equal(t, rig.hook.ID, line["hook"], "the line of %s does not name the webhook id: %v", guid, line)
		require.Equal(t, firsts[guid].Format(time.RFC3339), line["delivered_at"], "the line of %s does not name its first failed attempt: %v", guid, line)
		require.True(t, rig.recordOf(t, guid).Expired, "the record of %s, given up, is not closed", guid)
	}
	require.False(t, rig.recordOf(t, kept).Expired, "the delivery within the keep was given up")
}

// The App sweep calls GitHub only through the two operations of an App webhook's deliveries
// (R12), GET /app/hook/deliveries and POST /app/hook/deliveries/<id>/attempts, as INFRA-8403's set
// admits them: a pass over a delivery log of three pages, with deliveries failed, delivered, and
// failed then delivered, reads every page and asks again for each delivery still failing, each by
// its newest failed attempt, and the stand-in's record of every call it heard holds those calls
// and no other, none of them refused.
func TestTheAppSweepCallsOnlyTheTwoDeliveryOperations(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
	reachable := map[string]bool{"b1d2c3e4-0000-4000-8000-000000000502": true}
	log := newHookLog(t, rig.clock, func(guid, event string) int {
		if reachable[guid] {
			return http.StatusAccepted
		}
		return unreachable(guid, event)
	})
	log.pageSize = 2
	proxy := rig.serve(log)
	failedOnce := log.send("b1d2c3e4-0000-4000-8000-000000000501", sentEvent, false)
	log.send("b1d2c3e4-0000-4000-8000-000000000502", sentEvent, false)
	log.send("b1d2c3e4-0000-4000-8000-000000000503", sentEvent, false)
	failedTwice := log.send("b1d2c3e4-0000-4000-8000-000000000503", sentEvent, true)
	log.send("b1d2c3e4-0000-4000-8000-000000000504", sentEvent, false)
	reachable["b1d2c3e4-0000-4000-8000-000000000504"] = true
	log.send("b1d2c3e4-0000-4000-8000-000000000504", sentEvent, true)
	rig.clock.Advance(time.Minute)
	rig.passAtPace(t, rig.sweeper(t, "processor-a"))

	operation := regexp.MustCompile(`^(GET /app/hook/deliveries|POST /app/hook/deliveries/[0-9]+/attempts)$`)
	calls := proxy.Calls()
	require.NotEmpty(t, calls, "the pass called nothing")
	for _, call := range calls {
		require.True(t, call.Admitted, "the sweep made a call the delivery operation set refuses: %s", call)
		require.Regexp(t, operation, call.String(), "the sweep made a call of no delivery operation")
	}
	require.Equal(t, []string{"GET /app/hook/deliveries", "GET /app/hook/deliveries", "GET /app/hook/deliveries"}, callsOf(listings(calls)), "the pass did not read the three pages")
	require.ElementsMatch(t, []string{attemptsPath(failedOnce.ID), attemptsPath(failedTwice.ID)}, callsOf(proxy.Redeliveries()),
		"the pass did not ask again for each failing delivery by its newest failed attempt")
}

// listings is the listing calls of calls.
func listings(calls []proxyCall) []proxyCall {
	var gets []proxyCall
	for _, call := range calls {
		if call.Method == http.MethodGet {
			gets = append(gets, call)
		}
	}
	return gets
}

// callsOf is each call as "<method> <path>".
func callsOf(calls []proxyCall) []string {
	shown := make([]string, 0, len(calls))
	for _, call := range calls {
		shown = append(shown, call.String())
	}
	return shown
}
