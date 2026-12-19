//go:build unix

package processor_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/natsgrant"
)

func malformedSlackReceipts(t *testing.T) {
	for _, raw := range []string{`{"type":`, "null", "[]", `"text"`, "123", "true", "false"} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			rig := stateRig(t)
			body := []byte(raw)
			d := intaketest.Delivery(delivery.Slack, "", body)
			storeAttempt(t, rig, d)
			p := rig.StartProcessor(t, proctest.ProcessorSetup{})
			awaitAcknowledged(t, rig)
			awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Malformed}, 1)
			require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
			require.Empty(t, rig.PublicationIDs(t))
			lines := intaketest.LinesOf(t, rig.Logs, processor.MalformedLine)
			require.Len(t, lines, 1)
			require.Equal(t, bodyReceiptToken(body), lines[0]["delivery"])
			require.NotEmpty(t, lines[0]["error"])
			requireNoReceiptState(t, rig)
		})
	}
	t.Run("GitHub null keeps its non-error outcome", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		d := intaketest.Delivery(delivery.GitHub, "github-null", []byte("null"))
		d.Event = "ping"
		storeAttempt(t, rig, d)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{})
		awaitAcknowledged(t, rig)
		awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}, 1)
		require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed}))
		require.Empty(t, intaketest.LinesOf(t, rig.Logs, processor.MalformedLine))
	})
}

func largeBodyTokenProcessing(t *testing.T) {
	for _, refuseDelete := range []bool{false, true} {
		t.Run(fmt.Sprintf("delete refused=%t", refuseDelete), func(t *testing.T) {
			t.Parallel()
			var rig *proctest.Rig
			var setup proctest.ProcessorSetup
			if refuseDelete {
				grant := natsgrant.IntakeProcessor()
				grant.PublishDeny = append(grant.PublishDeny, "$JS.API.STREAM.PURGE.OBJ_"+bus.IntakeBodiesBucket)
				var granted *proctest.Granted
				rig, granted = proctest.NewGrantedRig(t, grant)
				setup = granted.Setup(setup)
			} else {
				rig = stateRig(t)
			}
			body := bodyReceiptObject(true)
			require.Greater(t, len(body), delivery.InlineLimit)
			require.LessOrEqual(t, len(body), 1<<20)
			requireStored(t, sendSlack(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), body, time.Now()), "large missing-ID object")
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			msg := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
			d, err := delivery.Read(t.Context(), msg, objects)
			require.NoError(t, err)
			require.Equal(t, body, d.Body)
			require.Empty(t, d.SenderID)
			require.NotEmpty(t, d.Object)
			// Drive a real handling of the fetched delivery; a refused delete
			// follows its actual AckSync, not a publisher or store double.
			p := rig.NewProcessor(t, setup)
			require.NoError(t, processor.HandlingForTest(p.Processor, delivery.Slack, msg)(t.Context()))
			awaitAcknowledged(t, rig)
			require.EqualValues(t, 1, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}))
			require.Empty(t, rig.PublicationIDs(t))
			requireNoReceiptState(t, rig)
			if refuseDelete {
				lines := intaketest.LinesOf(t, rig.Logs, "intake object delete failed")
				require.Len(t, lines, 1)
				require.Equal(t, bodyReceiptToken(body), lines[0]["delivery"])
				require.Equal(t, "WARN", lines[0]["level"])
				require.NotEmpty(t, lines[0]["error"])
				require.Equal(t, body, readObject(t, rig, d.Object))
			} else {
				require.Empty(t, objectSubjects(t, rig, bus.IntakeBodiesBucket), "both chunk and meta subjects must be purged")
			}
		})
	}
}

func lateBodyTokenReceipt(t *testing.T) {
	rig := stateRig(t)
	body := bodyReceiptObject(false)
	d := intaketest.Delivery(delivery.Slack, "", body)
	d.Received = time.Now().UTC().Add(-processor.LateCopyAge - time.Minute)
	storeAttempt(t, rig, d)
	p := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clocktest.New(time.Now().UTC())})
	awaitAcknowledged(t, rig)
	awaitCount(t, p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Processed}, 1)
	require.EqualValues(t, 1, intaketest.Count(p.Metrics, processor.LateCopiesMetric, map[string]string{"hook": ""}))
	lines := intaketest.LinesOf(t, rig.Logs, "intake late copy")
	require.Len(t, lines, 1)
	require.Equal(t, bodyReceiptToken(body), lines[0]["delivery"])
	require.Empty(t, rig.PublicationIDs(t))
	requireNoReceiptState(t, rig)
}

// Verify the failure cache distinguishes body receipts and supplied IDs even
// though every body receipt has the same empty sender field. The ordinary
// handling never publishes these controls, so use the test-only failed-step
// seam to exercise the real log and its bounded production cache.
func receiptFailureDeduplication(t *testing.T) {
	rig := stateRig(t)
	p := rig.NewProcessor(t, proctest.ProcessorSetup{})
	first := intaketest.Delivery(delivery.Slack, "", bodyReceiptObject(false))
	second := intaketest.Delivery(delivery.Slack, "", append([]byte(" "), first.Body...))
	for _, d := range []delivery.Delivery{first, second, first, second} {
		processor.FailReceiptForTest(p.Processor, d)
	}
	lines := intaketest.LinesOf(t, rig.Logs, "slack publish failed")
	require.Len(t, lines, 4)
	for i, level := range []string{"ERROR", "ERROR", "WARN", "WARN"} {
		require.Equal(t, level, lines[i]["level"])
		d := []delivery.Delivery{first, second}[i%2]
		require.Equal(t, bodyReceiptToken(d.Body), lines[i]["delivery"])
	}
}
