//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crashMissingCallbackLine = "intake slack callback without event id"

type crashBodyTokenCase struct {
	Name           string
	Body           []byte
	Digest         string
	Token          string
	Large          bool
	IsCallback     bool
	ExactRetryOf   string
	DistinctFrom   string
	StoredSequence uint64
	StoredSubject  string
	StoredAttempt  string
	StoredObject   string
}

type crashBodyTokenOrphan struct {
	Name       string    `json:"name"`
	Token      string    `json:"token"`
	Digest     string    `json:"digest"`
	Attempt    string    `json:"attempt"`
	ObjectName string    `json:"object_name"`
	BodyBytes  int       `json:"body_bytes"`
	CreatedAt  time.Time `json:"created_at"`
}

func crashBodyTokenDigest(body []byte) (digest, token string) {
	sum := sha256.Sum256(body)
	digest = hex.EncodeToString(sum[:])
	token = "body" + digest[:28]
	return digest, token
}

func crashBuildMissingIDControlBody(large bool, tag string) []byte {
	padding := "raw-control-" + tag
	if large {
		padding = tag + "-" + strings.Repeat("c", (600<<10)-64)
	}
	body := []byte(fmt.Sprintf(`{"type":"app_rate_limited","team_id":"T01234567","padding":"%s"}`, padding))
	return body
}

func crashBuildMissingIDCallbackBody(t testing.TB, stack *Stack, idFieldJSON string, large bool, tag string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stack.module, "internal/webhook/testdata/slack-app-mention.json"))
	if err != nil {
		t.Fatalf("read slack-app-mention fixture: %v", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode slack-app-mention fixture: %v", err)
	}
	delete(payload, "event_id")
	padVal := "cb-" + tag
	if large {
		padVal = tag + "-" + strings.Repeat("k", (600<<10)-64)
	}
	padJSON, err := json.Marshal(padVal)
	if err != nil {
		t.Fatal(err)
	}
	payload["padding"] = padJSON
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if idFieldJSON != "" {
		encoded = append(encoded[:len(encoded)-1], []byte(","+idFieldJSON+"}")...)
	}
	return encoded
}

// crashRunBodyTokenSupplement exercises all valid missing-ID Slack control and
// event_callback objects (inline and >512 KiB up to 1 MiB), inspects raw stored
// receipts before consumption, verifies exact-byte retry deduplication and
// distinct digest prefixes, verifies post-consumption deletion/diagnostics/
// non-publication, and creates the receiver-stop large control orphan.
func crashRunBodyTokenSupplement(
	t testing.TB,
	stack *Stack,
	recvObs *crashWireObserver,
	rec *crashRecorder,
) crashBodyTokenOrphan {
	t.Helper()
	nc, js := stack.Provisioning(t)
	jsNew, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("open jetstream API for body-token supplement: %v", err)
	}
	ctx := context.Background()

	// Ensure Slack durable is idle before pausing for pre-consumption inspection.
	crashAwaitDurablesDrained(t, js, 60*time.Second)

	pauseCtx, pauseCancel := context.WithTimeout(ctx, 15*time.Second)
	pauseResp, err := jsNew.PauseConsumer(pauseCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, time.Now().Add(10*time.Minute))
	pauseCancel()
	if err != nil || !pauseResp.Paused {
		t.Fatalf("pause %s for pre-consumption receipt inspection: resp=%+v err=%v", bus.IntakeSlackDurable, pauseResp, err)
	}
	resumed := false
	defer func() {
		if !resumed {
			rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _ = jsNew.ResumeConsumer(rCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
			rCancel()
		}
	}()

	inlineCtrl := crashBuildMissingIDControlBody(false, "inline-1")
	inlineCtrlDistinct := append([]byte(" \n"), inlineCtrl...)
	largeCtrl := crashBuildMissingIDControlBody(true, "large-1")
	largeCtrlDistinct := append([]byte(" \n"), largeCtrl...)
	largeCB := crashBuildMissingIDCallbackBody(t, stack, "", true, "large-cb-1")
	largeCBDistinct := append([]byte(" \n"), largeCB...)

	for name, b := range map[string][]byte{
		"largeCtrl":         largeCtrl,
		"largeCtrlDistinct": largeCtrlDistinct,
		"largeCB":           largeCB,
		"largeCBDistinct":   largeCBDistinct,
	} {
		if len(b) <= delivery.InlineLimit || len(b) > 1<<20 {
			t.Fatalf("body-token %s size %d outside (%d, %d]", name, len(b), delivery.InlineLimit, 1<<20)
		}
	}

	cases := []*crashBodyTokenCase{
		{Name: "inline-control-app-rate-limited", Body: inlineCtrl, Large: false, IsCallback: false},
		{Name: "inline-control-exact-retry", Body: inlineCtrl, Large: false, IsCallback: false, ExactRetryOf: "inline-control-app-rate-limited"},
		{Name: "inline-control-distinct-prefix", Body: inlineCtrlDistinct, Large: false, IsCallback: false, DistinctFrom: "inline-control-app-rate-limited"},
		{Name: "inline-control-empty-object", Body: []byte(`{}`), Large: false, IsCallback: false},
		{Name: "large-control-app-rate-limited", Body: largeCtrl, Large: true, IsCallback: false},
		{Name: "large-control-exact-retry", Body: largeCtrl, Large: true, IsCallback: false, ExactRetryOf: "large-control-app-rate-limited"},
		{Name: "large-control-distinct-prefix", Body: largeCtrlDistinct, Large: true, IsCallback: false, DistinctFrom: "large-control-app-rate-limited"},
		{Name: "inline-callback-absent-id", Body: crashBuildMissingIDCallbackBody(t, stack, "", false, "absent"), Large: false, IsCallback: true},
		{Name: "inline-callback-empty-id", Body: crashBuildMissingIDCallbackBody(t, stack, `"event_id":""`, false, "empty"), Large: false, IsCallback: true},
		{Name: "inline-callback-null-id", Body: crashBuildMissingIDCallbackBody(t, stack, `"event_id":null`, false, "null"), Large: false, IsCallback: true},
		{Name: "inline-callback-numeric-id", Body: crashBuildMissingIDCallbackBody(t, stack, `"event_id":7`, false, "num"), Large: false, IsCallback: true},
		{Name: "inline-callback-wrong-case-id", Body: crashBuildMissingIDCallbackBody(t, stack, `"Event_ID":"wrong-case"`, false, "case"), Large: false, IsCallback: true},
		{Name: "large-callback-absent-id", Body: largeCB, Large: true, IsCallback: true},
		{Name: "large-callback-exact-retry", Body: largeCB, Large: true, IsCallback: true, ExactRetryOf: "large-callback-absent-id"},
		{Name: "large-callback-distinct-prefix", Body: largeCBDistinct, Large: true, IsCallback: true, DistinctFrom: "large-callback-absent-id"},
	}

	byName := map[string]*crashBodyTokenCase{}
	for _, tc := range cases {
		tc.Digest, tc.Token = crashBodyTokenDigest(tc.Body)
		byName[tc.Name] = tc
	}

	// Snapshot ENVOY_NOTIFICATIONS sequence and processor metrics before sending.
	notifBefore, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before body-token supplement: %v", bus.Stream, err)
	}
	_, metricsBefore := crashScrapeMetrics(t, stack.Processor().MetricsAddress)
	slackProcessedBefore := crashMetricSum(metricsBefore, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed})
	slackMalformedBefore := crashMetricSum(metricsBefore, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Malformed})
	slackBodyAbsentBefore := crashMetricSum(metricsBefore, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.BodyAbsent})

	// Send every case through the real built receiver while Slack durable is paused.
	distinctCount := 0
	allAccepted := true
	dedupeOK := true
	distinctPrefixOK := true
	for _, tc := range cases {
		beforeInfo, err := js.StreamInfo(bus.IntakeDeliveriesStream)
		if err != nil {
			t.Fatalf("stream info before %s: %v", tc.Name, err)
		}
		status := stack.SendSlack(t, tc.Body)
		if status != http.StatusOK {
			allAccepted = false
		}
		afterInfo, err := js.StreamInfo(bus.IntakeDeliveriesStream)
		if err != nil {
			t.Fatalf("stream info after %s: %v", tc.Name, err)
		}
		if tc.ExactRetryOf != "" {
			if afterInfo.State.Msgs != beforeInfo.State.Msgs {
				dedupeOK = false
			}
		} else {
			distinctCount++
			if afterInfo.State.Msgs != beforeInfo.State.Msgs+1 {
				dedupeOK = false
			}
		}
		if tc.DistinctFrom != "" {
			orig := byName[tc.DistinctFrom]
			if tc.Token == orig.Token || tc.Digest[:28] == orig.Digest[:28] {
				distinctPrefixOK = false
			}
		}
	}

	// Inspect every distinct stored raw receipt BEFORE consumption.
	objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
	if err != nil {
		t.Fatalf("open body store for pre-consumption inspection: %v", err)
	}
	preInspectionOK := true
	var preObservations []map[string]any
	for _, tc := range cases {
		if tc.ExactRetryOf != "" {
			continue
		}
		subjectFilter := bus.IntakeDeliverySubjects + ".slack." + tc.Token + ".*"
		raw, err := js.GetLastMsg(bus.IntakeDeliveriesStream, subjectFilter)
		if err != nil {
			preInspectionOK = false
			preObservations = append(preObservations, map[string]any{"case": tc.Name, "token": tc.Token, "error": err.Error()})
			continue
		}
		tc.StoredSequence = raw.Sequence
		tc.StoredSubject = raw.Subject
		tc.StoredAttempt = strings.TrimPrefix(raw.Subject, bus.IntakeDeliverySubjects+".slack."+tc.Token+".")
		tc.StoredObject = raw.Header.Get("Envoy-Intake-Object")

		msgID := raw.Header.Get(nats.MsgIdHdr)
		rawEmptySenderPrefix := len(raw.Data) >= 2 && raw.Data[0] == '0' && raw.Data[1] == ':'
		rawInlineMatch := true
		rawObjectMatch := true
		wantObject := ""
		if tc.Large {
			wantObject = "slack." + tc.Token + "." + tc.Digest + "." + tc.StoredAttempt
			rawInlineMatch = len(raw.Data) == 2
			objBytes, objErr := objects.GetBytes(tc.StoredObject)
			rawObjectMatch = objErr == nil && tc.StoredObject == wantObject && bytes.Equal(objBytes, tc.Body)
		} else {
			rawInlineMatch = len(raw.Data) >= 2 && bytes.Equal(raw.Data[2:], tc.Body)
			rawObjectMatch = tc.StoredObject == ""
		}

		readCtx, readCancel := context.WithTimeout(ctx, 10*time.Second)
		parsed, readErr := delivery.Read(readCtx, &nats.Msg{Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, objects)
		readCancel()

		caseOK := readErr == nil &&
			parsed.Route == delivery.Slack &&
			parsed.SenderID == "" &&
			parsed.Digest == tc.Digest &&
			bytes.Equal(parsed.Body, tc.Body) &&
			msgID == "slack."+tc.Token &&
			raw.Subject == bus.IntakeDeliverySubjects+".slack."+tc.Token+"."+tc.StoredAttempt &&
			rawEmptySenderPrefix && rawInlineMatch && rawObjectMatch

		if !caseOK {
			preInspectionOK = false
		}
		obs := map[string]any{
			"case":                   tc.Name,
			"large":                  tc.Large,
			"is_callback":            tc.IsCallback,
			"body_bytes":             len(tc.Body),
			"token":                  tc.Token,
			"digest":                 tc.Digest,
			"sequence":               raw.Sequence,
			"subject":                raw.Subject,
			"msg_id":                 msgID,
			"sender_id_empty":        readErr == nil && parsed.SenderID == "",
			"raw_zero_sender_prefix": rawEmptySenderPrefix,
			"raw_inline_match":       rawInlineMatch,
			"raw_object_match":       rawObjectMatch,
			"object_name":            tc.StoredObject,
			"expected_object_name":   wantObject,
			"ok":                     caseOK,
		}
		if readErr != nil {
			obs["read_error"] = readErr.Error()
		}
		preObservations = append(preObservations, obs)
		rec.appendJSONL(t, "body-token-receipts.jsonl", obs)
	}

	rec.assert(t, "body-token-pre-consumption-raw-receipts", allAccepted && dedupeOK && distinctPrefixOK && preInspectionOK, map[string]any{
		"all_accepted":       allAccepted,
		"dedupe_ok":          dedupeOK,
		"distinct_prefix_ok": distinctPrefixOK,
		"pre_inspection_ok":  preInspectionOK,
		"distinct_stored":    distinctCount,
		"observations":       preObservations,
	})

	// Resume Slack durable and require the built processor to consume all stored
	// missing-ID receipts without publication, held records, or CI-pending copies.
	resumeCtx, resumeCancel := context.WithTimeout(ctx, 15*time.Second)
	resumeResp, err := jsNew.ResumeConsumer(resumeCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
	resumeCancel()
	if err != nil || resumeResp.Paused {
		t.Fatalf("resume %s after pre-consumption inspection: resp=%+v err=%v", bus.IntakeSlackDurable, resumeResp, err)
	}
	resumed = true

	crashAwaitDurablesDrained(t, js, 60*time.Second)

	// Wait briefly for processed large-body deletions (which run immediately after ack).
	var deletedBodies []string
	var lingeringBodies []string
	testwait.Holds(waitBound(t, 20*time.Second), 100*time.Millisecond, func() bool {
		lingeringBodies = nil
		deletedBodies = nil
		for _, tc := range cases {
			if !tc.Large || tc.ExactRetryOf != "" || tc.StoredObject == "" {
				continue
			}
			_, err := objects.GetInfo(tc.StoredObject)
			if errors.Is(err, nats.ErrObjectNotFound) {
				deletedBodies = append(deletedBodies, tc.StoredObject)
			} else {
				lingeringBodies = append(lingeringBodies, tc.StoredObject)
			}
		}
		return len(lingeringBodies) == 0
	})

	notifAfter, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s after body-token supplement: %v", bus.Stream, err)
	}
	heldKeys := crashListHeldKeys(t, nc, js)
	pendingCount := crashCountPending(t, js)
	_, metricsAfter := crashScrapeMetrics(t, stack.Processor().MetricsAddress)
	slackProcessedDelta := crashMetricSum(metricsAfter, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed}) - slackProcessedBefore
	slackMalformedDelta := crashMetricSum(metricsAfter, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Malformed}) - slackMalformedBefore
	slackBodyAbsentDelta := crashMetricSum(metricsAfter, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.BodyAbsent}) - slackBodyAbsentBefore

	noPubHeldPending := notifAfter.State.LastSeq == notifBefore.State.LastSeq &&
		len(heldKeys) == 0 && pendingCount == 0 &&
		slackMalformedDelta == 0 && slackBodyAbsentDelta == 0 &&
		int(slackProcessedDelta) >= distinctCount

	rec.assert(t, "body-token-no-publication-held-pending", noPubHeldPending, map[string]any{
		"notifications_last_seq_before": notifBefore.State.LastSeq,
		"notifications_last_seq_after":  notifAfter.State.LastSeq,
		"held_keys":                     heldKeys,
		"pending_copies":                pendingCount,
		"slack_processed_delta":         slackProcessedDelta,
		"expected_distinct_count":       distinctCount,
		"slack_malformed_delta":         slackMalformedDelta,
		"slack_body_absent_delta":       slackBodyAbsentDelta,
	})

	rec.assert(t, "body-token-processed-bodies-deleted", len(lingeringBodies) == 0 && len(deletedBodies) == 4, map[string]any{
		"deleted_objects":   deletedBodies,
		"lingering_objects": lingeringBodies,
	})

	// Check processor JSON logs for exact receipt-token diagnostics on every
	// missing-ID event_callback (inline and large) and none on control objects.
	procLogs, procLogsErr := crashReadProgramJSONLogs(stack, "processor")
	diagByToken := map[string]int{}
	for _, row := range procLogs {
		msg, _ := row["msg"].(string)
		if msg != crashMissingCallbackLine {
			continue
		}
		level, _ := row["level"].(string)
		route, _ := row["route"].(string)
		deliv, _ := row["delivery"].(string)
		if level == "INFO" && route == "slack" && deliv != "" {
			diagByToken[deliv]++
		}
	}
	var missingCallbackDiags []string
	var unexpectedControlDiags []string
	for _, tc := range cases {
		if tc.ExactRetryOf != "" {
			continue
		}
		count := diagByToken[tc.Token]
		if tc.IsCallback {
			if count < 1 {
				missingCallbackDiags = append(missingCallbackDiags, fmt.Sprintf("%s(%s)", tc.Name, tc.Token))
			}
		} else {
			if count != 0 {
				unexpectedControlDiags = append(unexpectedControlDiags, fmt.Sprintf("%s(%s)=%d", tc.Name, tc.Token, count))
			}
		}
	}
	rec.assert(t, "body-token-callback-diagnostics", procLogsErr == nil && len(missingCallbackDiags) == 0 && len(unexpectedControlDiags) == 0, map[string]any{
		"log_inspection_error":       stack.clean(fmt.Sprint(procLogsErr)),
		"diagnostic_counts_by_token": diagByToken,
		"missing_callback_diags":     missingCallbackDiags,
		"unexpected_control_diags":   unexpectedControlDiags,
	})

	// Exercise receiver stop after object acknowledgement and before delivery
	// publication for a distinct large missing-ID Slack control object (>512 KiB).
	orphanBody := crashBuildMissingIDControlBody(true, "orphan-stop-"+randomHex(t, 6))
	if len(orphanBody) <= delivery.InlineLimit || len(orphanBody) > 1<<20 {
		t.Fatalf("orphan body size %d outside (%d, %d]", len(orphanBody), delivery.InlineLimit, 1<<20)
	}
	orphanDigest, orphanToken := crashBodyTokenDigest(orphanBody)
	killRec := crashKillReceiverAfterBodyAckBeforeDeliveryAck(
		t, stack, recvObs, rec,
		"body-token-large-control-orphan-stop", 0,
		delivery.Slack, "", "", orphanBody,
	)
	orphanOK := killRec.BodyPresent && killRec.DeliveryAbsent && killRec.HTTPStatus == 0 &&
		killRec.ObjectName != "" && strings.HasPrefix(killRec.ObjectName, "slack."+orphanToken+"."+orphanDigest+".") &&
		killRec.Anomaly == ""
	rec.assert(t, "body-token-orphan-created-before-publish", orphanOK, killRec)

	return crashBodyTokenOrphan{
		Name:       "large-control-orphan",
		Token:      orphanToken,
		Digest:     orphanDigest,
		Attempt:    killRec.Attempt,
		ObjectName: killRec.ObjectName,
		BodyBytes:  len(orphanBody),
		CreatedAt:  time.Now().UTC(),
	}
}

// crashAssertBodyTokenOrphanReclaimed verifies after the reclaim age window
// that the large missing-ID Slack control orphan was reclaimed, no invalid-token
// ERROR was logged, and the wire proxy captured BOTH exact guarded stream fence
// acknowledgements (delivery fence + held fence). A missing held fence fails
// even if the unreferenced object was deleted.
func crashAssertBodyTokenOrphanReclaimed(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
	orphan crashBodyTokenOrphan,
) {
	t.Helper()
	_, js := stack.Provisioning(t)
	objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
	if err != nil {
		t.Fatalf("open body store for orphan verification: %v", err)
	}
	_, infoErr := objects.GetInfo(orphan.ObjectName)
	orphanDeleted := errors.Is(infoErr, nats.ErrObjectNotFound)

	wantDeliveryGuard := bus.IntakeDeliverySubjects + ".slack." + orphan.Token + "." + orphan.Attempt
	wantHeldSubject := "$KV." + bus.IntakeHeldBucket + "." + bus.IntakeHeldFenceKey
	wantHeldGuard := "$KV." + bus.IntakeHeldBucket + ".slack." + orphan.Token

	var deliveryFences []crashFenceCapture
	var heldFences []crashFenceCapture
	for _, f := range procObs.snapshotFences() {
		if f.Kind == "delivery" &&
			f.Subject == bus.IntakeDeliveryFenceSubject &&
			f.ExpectedStream == bus.IntakeDeliveriesStream &&
			f.ExpectedLastSubjSeq == "0" &&
			f.GuardedSubject == wantDeliveryGuard &&
			f.AckStream == bus.IntakeDeliveriesStream &&
			f.AckSequence > 0 {
			deliveryFences = append(deliveryFences, f)
		}
		if f.Kind == "held" &&
			f.Subject == wantHeldSubject &&
			f.ExpectedStream == "KV_"+bus.IntakeHeldBucket &&
			f.ExpectedLastSubjSeq == "0" &&
			f.GuardedSubject == wantHeldGuard &&
			f.AckStream == "KV_"+bus.IntakeHeldBucket &&
			f.AckSequence > 0 {
			heldFences = append(heldFences, f)
		}
	}

	rec.appendJSONL(t, "body-token-fences.jsonl", map[string]any{
		"orphan":              orphan,
		"orphan_deleted":      orphanDeleted,
		"want_delivery_guard": wantDeliveryGuard,
		"want_held_guard":     wantHeldGuard,
		"delivery_fences":     deliveryFences,
		"held_fences":         heldFences,
		"all_captured_fences": len(procObs.snapshotFences()),
	})

	var invalidTokenErrors []map[string]any
	procLogs, procLogsErr := crashReadProgramJSONLogs(stack, "processor")
	for _, row := range procLogs {
		level, _ := row["level"].(string)
		if level != "ERROR" {
			continue
		}
		key, _ := row["key"].(string)
		msg, _ := row["msg"].(string)
		if strings.Contains(key, orphan.Token) || strings.Contains(msg, "not a valid 32-byte receipt token") {
			invalidTokenErrors = append(invalidTokenErrors, row)
		}
	}

	rec.assert(t, "body-token-orphan-reclaimed", orphanDeleted, map[string]any{
		"object_name": orphan.ObjectName,
		"deleted":     orphanDeleted,
		"get_error":   fmt.Sprint(infoErr),
	})
	rec.assert(t, "body-token-no-invalid-token-error", procLogsErr == nil && len(invalidTokenErrors) == 0, map[string]any{
		"log_inspection_error": stack.clean(fmt.Sprint(procLogsErr)),
		"token":                orphan.Token,
		"invalid_token_errors": invalidTokenErrors,
	})
	rec.assert(t, "body-token-orphan-two-fences", len(deliveryFences) >= 1 && len(heldFences) >= 1, map[string]any{
		"orphan_deleted":       orphanDeleted,
		"want_delivery_guard":  wantDeliveryGuard,
		"want_held_guard":      wantHeldGuard,
		"delivery_fence_count": len(deliveryFences),
		"held_fence_count":     len(heldFences),
		"delivery_fences":      deliveryFences,
		"held_fences":          heldFences,
	})
}

// crashRunPausedBacklogRow runs the separate post-crash body-token backlog row
// with ONE continuously-running processor (no restart, no fake clock):
// PauseConsumer -> store >512 KiB missing-ID Slack object -> observe first
// reclaim listing -> wait beyond BOTH put+1h2m AND firstListing+1h2m -> observe
// post-deadline reclaim pass -> confirm still paused, receipt stored, complete
// body unchanged -> ResumeConsumer -> require full-body read, ack without
// publication, and object deletion.
func crashRunPausedBacklogRow(
	t testing.TB,
	stack *Stack,
	procObs *crashWireObserver,
	rec *crashRecorder,
) {
	t.Helper()
	nc, js := stack.Provisioning(t)
	jsNew, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("open jetstream API for paused backlog row: %v", err)
	}
	ctx := context.Background()

	crashAwaitDurablesDrained(t, js, 60*time.Second)

	startPID := stack.Processor().PID()
	startConns := procObs.Connections()
	if startPID == 0 || !stack.Processor().running() {
		t.Fatal("paused backlog row requires a running processor")
	}
	// The log of the processor generation this row keeps running: each reclaim pass the row waits
	// for is judged by the failures logged there within it.
	startLog := stack.Processor().LogPath

	// Pause envoy-intake-slack BEFORE storing the large body so no pull can prefetch it.
	pauseUntil := time.Now().UTC().Add(2 * time.Hour)
	pCtx, pCancel := context.WithTimeout(ctx, 15*time.Second)
	pauseResp, err := jsNew.PauseConsumer(pCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, pauseUntil)
	pCancel()
	if err != nil {
		t.Fatalf("PauseConsumer(%s/%s): %v", bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, err)
	}
	resumed := false
	defer func() {
		if !resumed {
			rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _ = jsNew.ResumeConsumer(rCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
			rCancel()
		}
	}()

	cCtx, cCancel := context.WithTimeout(ctx, 15*time.Second)
	consumer, err := jsNew.Consumer(cCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
	cCancel()
	if err != nil {
		t.Fatalf("lookup consumer %s/%s: %v", bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, err)
	}
	infoBeforePut, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("consumer info after pause: %v", err)
	}

	pauseConfirmed := pauseResp.Paused && pauseResp.PauseRemaining > 0 &&
		infoBeforePut.Paused && infoBeforePut.PauseRemaining > 0 &&
		infoBeforePut.NumPending == 0 && infoBeforePut.NumAckPending == 0
	rec.appendJSONL(t, "paused-backlog.jsonl", map[string]any{
		"step":            "paused-before-put",
		"processor_pid":   startPID,
		"pause_response":  pauseResp,
		"consumer_paused": infoBeforePut.Paused,
		"pause_remaining": infoBeforePut.PauseRemaining.String(),
		"num_pending":     infoBeforePut.NumPending,
		"num_ack_pending": infoBeforePut.NumAckPending,
	})
	rec.assert(t, "paused-backlog-consumer-paused-before-put", pauseConfirmed, map[string]any{
		"pause_response":  pauseResp,
		"consumer_paused": infoBeforePut.Paused,
		"pause_remaining": infoBeforePut.PauseRemaining.String(),
		"num_pending":     infoBeforePut.NumPending,
		"num_ack_pending": infoBeforePut.NumAckPending,
	})

	// Store a signed missing-ID Slack object >512 KiB (up to 1 MiB).
	backlogBody := crashBuildMissingIDControlBody(true, "paused-backlog-"+randomHex(t, 6))
	if len(backlogBody) <= delivery.InlineLimit || len(backlogBody) > 1<<20 {
		t.Fatalf("paused backlog body size %d outside (%d, %d]", len(backlogBody), delivery.InlineLimit, 1<<20)
	}
	digest, token := crashBodyTokenDigest(backlogBody)

	status := stack.SendSlack(t, backlogBody)
	putAt := time.Now().UTC()
	if status != http.StatusOK {
		t.Fatalf("paused backlog SendSlack returned %d, want 200", status)
	}

	// The receiver's 200 follows the stream's quorum store, but the paused consumer counts the
	// delivery only once its own server applies that store, so its info is read until it counts
	// one pending delivery or the bound ends. A prefetch still fails the check below: the
	// consumer must stay paused with nothing acknowledgement-pending.
	var infoAfterPut *jetstream.ConsumerInfo
	var infoAfterPutErr error
	testwait.Holds(waitBound(t, 10*time.Second), 50*time.Millisecond, func() bool {
		infoAfterPut, infoAfterPutErr = consumer.Info(ctx)
		return infoAfterPutErr == nil && infoAfterPut.NumPending >= 1
	})
	if infoAfterPutErr != nil {
		t.Fatalf("consumer info after put: %v", infoAfterPutErr)
	}
	rawBefore, err := js.GetLastMsg(bus.IntakeDeliveriesStream, bus.IntakeDeliverySubjects+".slack."+token+".*")
	if err != nil {
		t.Fatalf("stored delivery missing after paused put: %v", err)
	}
	objectName := rawBefore.Header.Get("Envoy-Intake-Object")
	attempt := strings.TrimPrefix(rawBefore.Subject, bus.IntakeDeliverySubjects+".slack."+token+".")
	objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
	if err != nil {
		t.Fatalf("open body store for paused backlog: %v", err)
	}
	storedBytesBefore, err := objects.GetBytes(objectName)
	if err != nil || !bytes.Equal(storedBytesBefore, backlogBody) {
		t.Fatalf("paused backlog object unreadable or altered immediately after put: object=%q err=%v match=%t", objectName, err, bytes.Equal(storedBytesBefore, backlogBody))
	}

	noPrefetch := infoAfterPut.Paused && infoAfterPut.NumPending == 1 && infoAfterPut.NumAckPending == 0 &&
		rawBefore.Header.Get(nats.MsgIdHdr) == "slack."+token &&
		objectName == "slack."+token+"."+digest+"."+attempt
	rec.appendJSONL(t, "paused-backlog.jsonl", map[string]any{
		"step":            "stored-while-paused",
		"put_at":          putAt,
		"token":           token,
		"digest":          digest,
		"sequence":        rawBefore.Sequence,
		"subject":         rawBefore.Subject,
		"object_name":     objectName,
		"body_bytes":      len(backlogBody),
		"consumer_paused": infoAfterPut.Paused,
		"num_pending":     infoAfterPut.NumPending,
		"num_ack_pending": infoAfterPut.NumAckPending,
	})
	rec.assert(t, "paused-backlog-stored-without-prefetch", noPrefetch, map[string]any{
		"put_at":          putAt,
		"sequence":        rawBefore.Sequence,
		"subject":         rawBefore.Subject,
		"object_name":     objectName,
		"consumer_paused": infoAfterPut.Paused,
		"num_pending":     infoAfterPut.NumPending,
		"num_ack_pending": infoAfterPut.NumAckPending,
	})

	// Observe the FIRST complete reclaim pass after putAt that logged no failure.
	firstPass, firstRejected := procObs.awaitReclaimPassAfter(t, putAt, 3*time.Minute, startLog)
	putDeadline := putAt.Add(62 * time.Minute)
	listingDeadline := firstPass.FinishedAt.Add(62 * time.Minute)
	laterDeadline := putDeadline
	if listingDeadline.After(laterDeadline) {
		laterDeadline = listingDeadline
	}
	rec.appendJSONL(t, "paused-backlog.jsonl", map[string]any{
		"step":             "first-reclaim-listing",
		"first_pass":       firstPass,
		"rejected_passes":  firstRejected,
		"put_deadline":     putDeadline,
		"listing_deadline": listingDeadline,
		"later_deadline":   laterDeadline,
	})

	// Wait on the REAL wall clock beyond BOTH put+1h2m AND firstListing+1h2m
	// without restarting the processor.
	for {
		remaining := time.Until(laterDeadline)
		if remaining <= 0 {
			break
		}
		if !stack.Processor().running() || stack.Processor().PID() != startPID {
			t.Fatalf("processor restarted or exited during paused backlog wait: startPID=%d currentPID=%d running=%t",
				startPID, stack.Processor().PID(), stack.Processor().running())
		}
		sleep := min(remaining, 30*time.Second)
		time.Sleep(sleep)
	}

	// Observe at least one complete reclaim pass strictly AFTER laterDeadline that logged no
	// failure.
	postDeadlinePass, postDeadlineRejected := procObs.awaitReclaimPassAfter(t, laterDeadline, 3*time.Minute, startLog)

	pidStillSame := stack.Processor().running() && stack.Processor().PID() == startPID
	connsAfterWait := procObs.Connections()
	infoAfterWait, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("consumer info after later deadline: %v", err)
	}
	rawAfterWait, rawAfterErr := js.GetLastMsg(bus.IntakeDeliveriesStream, rawBefore.Subject)
	stillStored := rawAfterErr == nil && rawAfterWait.Sequence == rawBefore.Sequence && rawAfterWait.Subject == rawBefore.Subject

	fullBodyAfterWait, bodyReadErr := objects.GetBytes(objectName)
	bodyIntact := bodyReadErr == nil && bytes.Equal(fullBodyAfterWait, backlogBody)

	rec.appendJSONL(t, "paused-backlog.jsonl", map[string]any{
		"step":               "post-deadline-verified",
		"post_deadline_pass": postDeadlinePass,
		"rejected_passes":    postDeadlineRejected,
		"processor_pid":      stack.Processor().PID(),
		"start_pid":          startPID,
		"proxy_conns_before": startConns,
		"proxy_conns_after":  connsAfterWait,
		"consumer_paused":    infoAfterWait.Paused,
		"pause_remaining":    infoAfterWait.PauseRemaining.String(),
		"num_pending":        infoAfterWait.NumPending,
		"num_ack_pending":    infoAfterWait.NumAckPending,
		"delivery_stored":    stillStored,
		"body_intact":        bodyIntact,
		"body_read_error":    fmt.Sprint(bodyReadErr),
	})

	rec.assert(t, "paused-backlog-no-restart-and-post-deadline-pass", pidStillSame && postDeadlinePass.StartedAt.After(laterDeadline), map[string]any{
		"start_pid":          startPID,
		"current_pid":        stack.Processor().PID(),
		"later_deadline":     laterDeadline,
		"post_deadline_pass": postDeadlinePass,
		"proxy_conns_before": startConns,
		"proxy_conns_after":  connsAfterWait,
	})
	rec.assert(t, "paused-backlog-still-paused-and-stored", infoAfterWait.Paused && infoAfterWait.PauseRemaining > 0 && infoAfterWait.NumPending == 1 && infoAfterWait.NumAckPending == 0 && stillStored, map[string]any{
		"consumer_paused": infoAfterWait.Paused,
		"pause_remaining": infoAfterWait.PauseRemaining.String(),
		"num_pending":     infoAfterWait.NumPending,
		"num_ack_pending": infoAfterWait.NumAckPending,
		"delivery_stored": stillStored,
		"delivery_error":  fmt.Sprint(rawAfterErr),
	})
	rec.assert(t, "paused-backlog-full-body-intact", bodyIntact, map[string]any{
		"object_name":    objectName,
		"expected_bytes": len(backlogBody),
		"observed_bytes": len(fullBodyAfterWait),
		"bytes_equal":    bodyIntact,
		"read_error":     fmt.Sprint(bodyReadErr),
	})

	// Snapshot notifications & metrics before ResumeConsumer.
	notifBeforeResume, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s before ResumeConsumer: %v", bus.Stream, err)
	}
	_, metricsBeforeResume := crashScrapeMetrics(t, stack.Processor().MetricsAddress)
	procBefore := crashMetricSum(metricsBeforeResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed})
	absentBefore := crashMetricSum(metricsBeforeResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.BodyAbsent})
	malformedBefore := crashMetricSum(metricsBeforeResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Malformed})

	rCtx, rCancel := context.WithTimeout(ctx, 15*time.Second)
	resumeResp, err := jsNew.ResumeConsumer(rCtx, bus.IntakeDeliveriesStream, bus.IntakeSlackDurable)
	rCancel()
	if err != nil {
		t.Fatalf("ResumeConsumer(%s/%s): %v", bus.IntakeDeliveriesStream, bus.IntakeSlackDurable, err)
	}
	resumed = true

	crashAwaitDurablesDrained(t, js, 60*time.Second)

	var finalObjErr error
	deletedAfterResume := testwait.Holds(waitBound(t, 20*time.Second), 100*time.Millisecond, func() bool {
		_, finalObjErr = objects.GetInfo(objectName)
		return errors.Is(finalObjErr, nats.ErrObjectNotFound)
	})

	notifAfterResume, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s after ResumeConsumer: %v", bus.Stream, err)
	}
	heldAfterResume := crashListHeldKeys(t, nc, js)
	pendingAfterResume := crashCountPending(t, js)
	_, metricsAfterResume := crashScrapeMetrics(t, stack.Processor().MetricsAddress)
	procDelta := crashMetricSum(metricsAfterResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed}) - procBefore
	absentDelta := crashMetricSum(metricsAfterResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.BodyAbsent}) - absentBefore
	malformedDelta := crashMetricSum(metricsAfterResume, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Malformed}) - malformedBefore
	pidStillSameEnd := stack.Processor().running() && stack.Processor().PID() == startPID

	resumeOK := !resumeResp.Paused && pidStillSameEnd && deletedAfterResume &&
		notifAfterResume.State.LastSeq == notifBeforeResume.State.LastSeq &&
		len(heldAfterResume) == 0 && pendingAfterResume == 0 &&
		procDelta == 1 && absentDelta == 0 && malformedDelta == 0

	rec.appendJSONL(t, "paused-backlog.jsonl", map[string]any{
		"step":                    "resumed-processed-deleted",
		"resume_response":         resumeResp,
		"processor_pid":           stack.Processor().PID(),
		"object_deleted":          deletedAfterResume,
		"notifications_before":    notifBeforeResume.State.LastSeq,
		"notifications_after":     notifAfterResume.State.LastSeq,
		"held_keys":               heldAfterResume,
		"pending_copies":          pendingAfterResume,
		"slack_processed_delta":   procDelta,
		"slack_body_absent_delta": absentDelta,
		"slack_malformed_delta":   malformedDelta,
	})
	rec.assert(t, "paused-backlog-resumed-processed-and-deleted", resumeOK, map[string]any{
		"resume_paused":           resumeResp.Paused,
		"processor_pid_unchanged": pidStillSameEnd,
		"object_deleted":          deletedAfterResume,
		"object_get_error":        fmt.Sprint(finalObjErr),
		"notifications_before":    notifBeforeResume.State.LastSeq,
		"notifications_after":     notifAfterResume.State.LastSeq,
		"held_keys":               heldAfterResume,
		"pending_copies":          pendingAfterResume,
		"slack_processed_delta":   procDelta,
		"slack_body_absent_delta": absentDelta,
		"slack_malformed_delta":   malformedDelta,
	})
}
