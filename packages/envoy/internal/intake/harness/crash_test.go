//go:build intake_harness && unix

package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crashKillsPerPoint = 20

// TestIntakeCrashNative runs the complete native crash-recovery proof against
// the built receiver, processor, Dispatch, and same-head daemon readers on a three-server
// JetStream cluster at the one-time profile, performs 20 literal SIGKILLs at
// each of the 5 crash points (plus a separate built-program POST /admin/fault
// exit-3 probe), resends 100 GitHub IDs and 20 Slack event IDs one real hour
// later, inspects all stores/streams/records/readers at 1 hour 5 minutes,
// exercises the full missing-ID Slack body-token supplement and two-fence
// orphan reclaim capture, and finishes with the separate paused-consumer
// body-token backlog row on one continuously-running processor.
func TestIntakeCrashNative(t *testing.T) {
	// Not parallel: runs a full three-server JetStream cluster, broker stack,
	// receiver, processor, Dispatch, and real same-head daemon reader over real
	// wall-clock reclaim and duplicate windows.
	verdict := NewVerdict("ip-v-crash")
	outDir := os.Getenv("RUN")
	if outDir == "" {
		outDir = t.TempDir()
	}
	rec := crashNewRecorder(t, verdict, outDir)
	var stack *Stack
	// Register verdict write and sanitized fault-log export BEFORE Start so any
	// prerequisite or cleanup failure cannot produce a passing verdict.
	t.Cleanup(func() {
		rec.exportSanitizedFaultLogs(t, stack)
		verdict.Write(t, filepath.Join(outDir, "verdict-crash.json"))
	})

	// Phase 0: verify staged corpus, resolve 1x profile, boot 3-server cluster,
	// broker, receiver, processor, Dispatch, and same-head daemon + merge-window
	// readers, then place wire observers in front of receiver and processor.
	corpus := crashLoadCorpusAndProfile(t, rec)
	repo, owner, repoName := crashFixtureRepo(t)
	heads := crashSettlementHeads(crashKillsPerPoint + 1) // 20 literal SIGKILL + 1 /admin/fault probe

	opts := ReadersOptions(t, repo, heads)
	opts.Dir = filepath.Join(outDir, "crash-stack")
	opts.Servers = 3
	stack = Start(t, opts)
	stack.RecordBinaries(t, verdict)

	stopped := stack.AwaitKey(t, bus.WebhookRedeliveryBucket, "stopped")
	taken := stack.AwaitKey(t, bus.IntakeStateBucket, "handover.taken")
	rec.assert(t, "handover-stopped-and-taken", stopped.Revision() > 0 && taken.Revision() > 0, map[string]any{
		"stopped_revision":        stopped.Revision(),
		"handover_taken_revision": taken.Revision(),
	})

	readers := StartReaders(t, stack, repo, heads)
	t.Cleanup(func() {
		// Join the reader before exporting its final log and collected observations,
		// including when a later proof row ends the test with a fatal error.
		readers.Stop(t)
		readers.Export(t)
	})
	readers.RecordBinaries(t, verdict)

	firstServerURL := strings.Split(stack.URLs(), ",")[0]
	recvObs := crashStartWireObserver(t, firstServerURL)
	procObs := crashStartWireObserver(t, firstServerURL)

	// Re-route built receiver and processor through the wire observers and allow
	// the public fixture repository on ENVOY_INTAKE_FAULT_REPOSITORIES for the
	// separate /admin/fault probe (never altering ENVOY_CI_VERIFY defaults).
	stack.Receiver().Stop(t)
	stack.Receiver().Env["NATS_URLS"] = recvObs.URL()
	stack.Receiver().Start(t)

	stack.Processor().Stop(t)
	stack.Processor().Env["NATS_URLS"] = procObs.URL()
	stack.Processor().Env["ENVOY_INTAKE_FAULT_REPOSITORIES"] = repo
	stack.Processor().Start(t)

	rec.assert(t, "wire-observers-attached", recvObs.Connections() >= 1 && procObs.Connections() >= 1, map[string]any{
		"receiver_proxy_connections":  recvObs.Connections(),
		"processor_proxy_connections": procObs.Connections(),
	})

	// Phase 1: run continuous 1x corpus replay alongside all 5 x 20 literal
	// SIGKILL rows + separate POST /admin/fault exit-3 probe.
	ledger := crashNewLedger(rec)
	bg := crashStartBackgroundReplay(t, stack, corpus, ledger)

	// 1A: 20x receiver SIGKILL after body store ack / before delivery stream ack.
	recvBodyKills := make([]crashKillRecord, 0, crashKillsPerPoint)
	recvBodyOrphans := make([]string, 0, crashKillsPerPoint)
	recvBodyAnomalies := []string{}
	for i := range crashKillsPerPoint {
		deliveryID := fmt.Sprintf("crash-recv-body-ack-%02d-%s", i, randomHex(t, 8))
		body := crashBuildLargeGitHubBody(t, stack, owner, repoName, 6000+i, deliveryID, 600<<10)
		kr := crashKillReceiverAfterBodyAckBeforeDeliveryAck(
			t, stack, recvObs, rec,
			"receiver-after-body-ack-before-delivery-ack", i,
			delivery.GitHub, "issues", deliveryID, body,
		)
		bg.updateReceiver(stack.Receiver().Address)
		recvBodyKills = append(recvBodyKills, kr)
		if kr.ObjectName != "" {
			recvBodyOrphans = append(recvBodyOrphans, kr.ObjectName)
		}
		if !kr.BodyPresent || !kr.DeliveryAbsent || kr.HTTPStatus != 0 || kr.Signal != "killed" || kr.Anomaly != "" {
			recvBodyAnomalies = append(recvBodyAnomalies, fmt.Sprintf("iter=%d signal=%s status=%d body=%t absent=%t anomaly=%q",
				i, kr.Signal, kr.HTTPStatus, kr.BodyPresent, kr.DeliveryAbsent, kr.Anomaly))
		}
	}
	rec.assert(t, "receiver-kill-after-body-ack-before-delivery-ack", len(recvBodyKills) == crashKillsPerPoint && len(recvBodyAnomalies) == 0, map[string]any{
		"count":        len(recvBodyKills),
		"orphan_count": len(recvBodyOrphans),
		"anomalies":    recvBodyAnomalies,
	})

	// 1B: 20x receiver SIGKILL after delivery stream ack / before HTTP answer.
	// Uses multi-envelope issue_comment bodies so an in-request processing
	// mutant leaves deliveries part-done while the real stack queues durably.
	type crashMultiTarget struct {
		deliveryID string
		topics     []string
		source     string
	}
	multiTargets := make([]crashMultiTarget, 0, crashKillsPerPoint*2)
	recvStreamKills := make([]crashKillRecord, 0, crashKillsPerPoint)
	recvStreamAnomalies := []string{}
	for i := range crashKillsPerPoint {
		deliveryID := fmt.Sprintf("crash-recv-stream-ack-%02d-%s", i, randomHex(t, 8))
		body, topics := crashBuildMultiEnvelopeCommentBody(t, stack, owner, repoName, 6100+i, deliveryID)
		kr := crashKillReceiverAfterDeliveryAckBeforeAnswer(t, stack, recvObs, rec, i, "issue_comment", deliveryID, body)
		bg.updateReceiver(stack.Receiver().Address)
		recvStreamKills = append(recvStreamKills, kr)
		multiTargets = append(multiTargets, crashMultiTarget{deliveryID: deliveryID, topics: topics, source: "receiver-stream-ack-kill"})
		if kr.ServerAckStream != bus.IntakeDeliveriesStream || kr.ServerAckSequence == 0 || kr.HTTPStatus != 0 || kr.Signal != "killed" || kr.Anomaly != "" {
			recvStreamAnomalies = append(recvStreamAnomalies, fmt.Sprintf("iter=%d signal=%s stream=%s seq=%d status=%d anomaly=%q",
				i, kr.Signal, kr.ServerAckStream, kr.ServerAckSequence, kr.HTTPStatus, kr.Anomaly))
		}
	}
	rec.assert(t, "receiver-kill-after-stream-ack-before-answer", len(recvStreamKills) == crashKillsPerPoint && len(recvStreamAnomalies) == 0, map[string]any{
		"count":               len(recvStreamKills),
		"client_ack_consumed": false,
		"anomalies":           recvStreamAnomalies,
	})

	// 1C: 20x processor SIGKILL after take / before first publish.
	procTakeKills := make([]crashKillRecord, 0, crashKillsPerPoint)
	procTakeAnomalies := []string{}
	for i := range crashKillsPerPoint {
		deliveryID := fmt.Sprintf("crash-proc-take-%02d-%s", i, randomHex(t, 8))
		body := crashBuildSingleEnvelopeIssuesBody(t, stack, owner, repoName, 6200+i, deliveryID)
		kr := crashKillProcessorAfterTakeBeforeFirstPublish(t, stack, procObs, rec, ledger, i, "issues", deliveryID, body)
		procTakeKills = append(procTakeKills, kr)
		if kr.HTTPStatus != http.StatusOK || kr.Signal != "killed" || kr.BlockedSubject == "" || kr.Anomaly != "" {
			procTakeAnomalies = append(procTakeAnomalies, fmt.Sprintf("iter=%d signal=%s status=%d blocked=%q anomaly=%q",
				i, kr.Signal, kr.HTTPStatus, kr.BlockedSubject, kr.Anomaly))
		}
	}
	rec.assert(t, "processor-kill-after-take-before-first-publish", len(procTakeKills) == crashKillsPerPoint && len(procTakeAnomalies) == 0, map[string]any{
		"count":     len(procTakeKills),
		"anomalies": procTakeAnomalies,
	})

	// 1D: 20x processor SIGKILL between two publishes of one delivery.
	procBetweenKills := make([]crashKillRecord, 0, crashKillsPerPoint)
	procBetweenAnomalies := []string{}
	for i := range crashKillsPerPoint {
		deliveryID := fmt.Sprintf("crash-proc-between-%02d-%s", i, randomHex(t, 8))
		body, topics := crashBuildMultiEnvelopeCommentBody(t, stack, owner, repoName, 6300+i, deliveryID)
		kr := crashKillProcessorBetweenTwoPublishes(t, stack, procObs, rec, ledger, i, "issue_comment", deliveryID, body, topics)
		procBetweenKills = append(procBetweenKills, kr)
		multiTargets = append(multiTargets, crashMultiTarget{deliveryID: deliveryID, topics: topics, source: "processor-between-publishes-kill"})
		if kr.HTTPStatus != http.StatusOK || kr.Signal != "killed" || kr.ServerAckStream != bus.Stream || kr.ServerAckSequence == 0 || kr.BlockedSubject != topics[1] || kr.Anomaly != "" {
			procBetweenAnomalies = append(procBetweenAnomalies, fmt.Sprintf("iter=%d signal=%s stream=%s seq=%d blocked=%q anomaly=%q",
				i, kr.Signal, kr.ServerAckStream, kr.ServerAckSequence, kr.BlockedSubject, kr.Anomaly))
		}
	}
	rec.assert(t, "processor-kill-between-two-publishes", len(procBetweenKills) == crashKillsPerPoint && len(procBetweenAnomalies) == 0, map[string]any{
		"count":     len(procBetweenKills),
		"anomalies": procBetweenAnomalies,
	})

	// 1E: 20x processor SIGKILL after CI settlement published / before marked.
	procSettleKills := make([]crashKillRecord, 0, crashKillsPerPoint)
	procSettleAnomalies := []string{}
	var head0DeliveryID string
	var head0Body []byte
	for i := range crashKillsPerPoint {
		deliveryID := fmt.Sprintf("crash-proc-settle-%02d-%s", i, randomHex(t, 8))
		body := crashBuildCheckRunBody(t, stack, owner, repoName, heads[i], int64(910001+i), int64(810001+i))
		if i == 0 {
			head0DeliveryID = deliveryID
			head0Body = body
		}
		kr := crashKillProcessorAfterSettlementPublishBeforeMark(t, stack, procObs, rec, ledger, i, owner, repoName, heads[i], deliveryID, body)
		procSettleKills = append(procSettleKills, kr)
		if kr.HTTPStatus != http.StatusOK || kr.Signal != "killed" || kr.ServerAckStream != bus.Stream || kr.ServerAckSequence == 0 || kr.SettledMarkedPrior || kr.Anomaly != "" {
			procSettleAnomalies = append(procSettleAnomalies, fmt.Sprintf("iter=%d signal=%s stream=%s seq=%d marked_prior=%t anomaly=%q",
				i, kr.Signal, kr.ServerAckStream, kr.ServerAckSequence, kr.SettledMarkedPrior, kr.Anomaly))
		}
	}
	rec.assert(t, "processor-kill-after-settlement-publish-before-mark", len(procSettleKills) == crashKillsPerPoint && len(procSettleAnomalies) == 0, map[string]any{
		"count":     len(procSettleKills),
		"anomalies": procSettleAnomalies,
	})

	// 1F: Separate built-program POST /admin/fault exit-3 probe on head[20].
	faultDeliveryID := fmt.Sprintf("crash-admin-fault-%s", randomHex(t, 8))
	faultBody := crashBuildCheckRunBody(t, stack, owner, repoName, heads[crashKillsPerPoint], 910100, 810100)
	faultRec := crashProbeAdminFault(t, stack, procObs, rec, ledger, owner, repoName, heads[crashKillsPerPoint], faultDeliveryID, faultBody)
	rec.assert(t, "processor-admin-fault-exit3-probe", faultRec.ExitCode == processor.FaultExitCode && !faultRec.SettledMarkedPrior && faultRec.Anomaly == "", faultRec)

	// Stop background 1x replay cleanly so all in-flight HTTP answers land in the ledger.
	replayRes, replayErr := bg.stop()
	rec.assert(t, "one-time-profile-replay-executed", replayRes.Sent > 0, map[string]any{
		"corpus_name":         replayRes.CorpusName,
		"rate_per_s":          replayRes.RatePerSec,
		"achieved_rate_per_s": replayRes.AchievedRatePerSec,
		"sent":                replayRes.Sent,
		"by_status":           replayRes.ByStatus,
		"by_route":            replayRes.ByRoute,
		"stop_err":            fmt.Sprint(replayErr),
	})

	steadyProcPID := stack.Processor().PID()
	nc, js := stack.Provisioning(t)
	crashAwaitDurablesDrained(t, js, 2*time.Minute)
	crashAwaitAllCIHeadsSettled(t, nc, js, owner, repoName, heads, 2*time.Minute)

	// Phase 2: select exact 100 GitHub + 20 Slack resend set, run missing-ID
	// Slack body-token supplement + orphan creation, resend all 120 IDs one REAL
	// hour later, and inspect every surface at 1 hour 5 minutes.
	ghResends, slResends := crashEnsureResendSet(t, stack, ledger, owner, repoName)
	firstSendAnchor := time.Now().UTC()
	crashAwaitDurablesDrained(t, js, 90*time.Second)

	btOrphan := crashRunBodyTokenSupplement(t, stack, recvObs, rec)

	// Wait on the REAL wall clock until 1 hour after firstSendAnchor (guaranteed
	// >= 1 real hour after every one of the 100 GitHub and 20 Slack first sends).
	resendAt := firstSendAnchor.Add(time.Hour)
	for {
		rem := time.Until(resendAt)
		if rem <= 0 {
			break
		}
		if !stack.Processor().running() || stack.Processor().PID() != steadyProcPID {
			t.Fatalf("processor exited during 1h wait before resends: startPID=%d currentPID=%d", steadyProcPID, stack.Processor().PID())
		}
		time.Sleep(min(rem, 30*time.Second))
	}

	ciHeads, err := crashExpectedCIHeads(owner, repoName, heads, ledger.snapshot())
	if err != nil {
		t.Fatalf("collect accepted CI heads: %v", err)
	}
	notifBeforeResend := crashScanNotifications(t, js)
	ciBeforeResend := crashReadAllCIHeads(t, nc, js, ciHeads)

	resendHTTPFailures := 0
	for _, item := range ghResends {
		now := time.Now().UTC()
		status := stack.SendGitHub(t, item.DeliveryID, item.Event, item.Body)
		if status != http.StatusOK {
			resendHTTPFailures++
		}
		rec.appendJSONL(t, "resends.jsonl", map[string]any{
			"route":           item.Route,
			"event":           item.Event,
			"delivery_id":     item.DeliveryID,
			"first_sent_at":   item.FirstSentAt,
			"resent_at":       now,
			"elapsed_seconds": now.Sub(item.FirstSentAt).Seconds(),
			"http_status":     status,
		})
	}
	for _, item := range slResends {
		now := time.Now().UTC()
		status := stack.SendSlack(t, item.Body)
		if status != http.StatusOK {
			resendHTTPFailures++
		}
		rec.appendJSONL(t, "resends.jsonl", map[string]any{
			"route":           item.Route,
			"event":           item.Event,
			"delivery_id":     item.DeliveryID,
			"first_sent_at":   item.FirstSentAt,
			"resent_at":       now,
			"elapsed_seconds": now.Sub(item.FirstSentAt).Seconds(),
			"http_status":     status,
		})
	}
	// Also resend one settled check_run delivery with the same X-GitHub-Delivery
	// to verify directly that settled CI records do not change.
	ciResendStatus := stack.SendGitHub(t, head0DeliveryID, "check_run", head0Body)
	rec.appendJSONL(t, "resends.jsonl", map[string]any{
		"route":       "github",
		"event":       "check_run",
		"delivery_id": head0DeliveryID,
		"resent_at":   time.Now().UTC(),
		"http_status": ciResendStatus,
		"kind":        "settled-ci-resend",
	})

	crashAwaitDurablesDrained(t, js, 2*time.Minute)

	notifAfterResend := crashScanNotifications(t, js)
	ciAfterResend := crashReadAllCIHeads(t, nc, js, ciHeads)

	newEnvelopesAfterResend := notifAfterResend.Msgs - notifBeforeResend.Msgs
	ciChanges := []string{}
	for key := range ciHeads {
		before, hadBefore := ciBeforeResend[key]
		after, hasAfter := ciAfterResend[key]
		if !hadBefore || !hasAfter || !crashCIStateEqual(before, after) {
			ciChanges = append(ciChanges, key)
		}
	}
	sort.Strings(ciChanges)
	rec.assert(t, "resends-no-new-envelopes", resendHTTPFailures == 0 && newEnvelopesAfterResend == 0 && notifAfterResend.LastSeq == notifBeforeResend.LastSeq, map[string]any{
		"github_resent":           len(ghResends),
		"slack_resent":            len(slResends),
		"http_failures":           resendHTTPFailures,
		"msgs_before":             notifBeforeResend.Msgs,
		"msgs_after":              notifAfterResend.Msgs,
		"last_seq_before":         notifBeforeResend.LastSeq,
		"last_seq_after":          notifAfterResend.LastSeq,
		"new_envelopes_published": newEnvelopesAfterResend,
	})
	rec.assert(t, "resends-ci-settled-unchanged", ciResendStatus == http.StatusOK && len(ciChanges) == 0, map[string]any{
		"ci_resend_status": ciResendStatus,
		"heads_checked":    len(ciBeforeResend),
		"heads_expected":   len(ciHeads),
		"changed_heads":    ciChanges,
	})

	// Wait on the REAL wall clock until 1 hour 5 minutes after firstSendAnchor
	// (and at least 1 hour 3 minutes after btOrphan creation so reclaim has run).
	inspectAt := firstSendAnchor.Add(65 * time.Minute)
	if orphanReady := btOrphan.CreatedAt.Add(63 * time.Minute); orphanReady.After(inspectAt) {
		inspectAt = orphanReady
	}
	for {
		rem := time.Until(inspectAt)
		if rem <= 0 {
			break
		}
		if !stack.Processor().running() || stack.Processor().PID() != steadyProcPID {
			t.Fatalf("processor exited during 1h5m wait: startPID=%d currentPID=%d", steadyProcPID, stack.Processor().PID())
		}
		time.Sleep(min(rem, 30*time.Second))
	}

	// Complete 1h5m inspection across body store, delivery stream, notifications
	// stream, CI records, processor counts, and real same-head daemon & merge-window
	// readers.
	crashAwaitDurablesDrained(t, js, 60*time.Second)

	remainingObjects := crashListObjects(t, js, bus.IntakeBodiesBucket)
	remainingNames := make([]string, len(remainingObjects))
	for i, obj := range remainingObjects {
		remainingNames[i] = obj.Name
	}
	rec.assert(t, "body-store-no-orphan-objects", len(remainingObjects) == 0, map[string]any{
		"remaining_objects":     remainingNames,
		"expected_reclaimed_gh": len(recvBodyOrphans),
		"expected_reclaimed_bt": btOrphan.ObjectName,
	})

	crashAssertBodyTokenOrphanReclaimed(t, stack, procObs, rec, btOrphan)

	delivInfo, err := js.StreamInfo(bus.IntakeDeliveriesStream)
	if err != nil {
		t.Fatalf("read %s at 1h5m: %v", bus.IntakeDeliveriesStream, err)
	}
	heldAt1h5m := crashListHeldKeys(t, nc, js)
	pendingAt1h5m := crashCountPending(t, js)
	rec.assert(t, "delivery-stream-held-pending-clean", delivInfo.State.Msgs == 0 && len(heldAt1h5m) == 0 && pendingAt1h5m == 0, map[string]any{
		"delivery_stream_msgs": delivInfo.State.Msgs,
		"held_keys":            heldAt1h5m,
		"ci_pending_msgs":      pendingAt1h5m,
	})

	finalNotif := crashScanNotifications(t, js)
	finalCI := crashReadAllCIHeads(t, nc, js, ciHeads)

	// Verify every 2xx delivery processed to its end (0 lost) and no duplicates.
	entries := ledger.snapshot()
	var missingEnvelopes []string
	var duplicateEnvelopes []string
	var missingCIRecords []string
	seenExpectedKey := map[crashEnvelopeKey]bool{}
	for _, e := range entries {
		for _, want := range e.ExpectedEnvelopes {
			copies := finalNotif.ByTopicDedupe[want]
			if len(copies) == 0 {
				missingEnvelopes = append(missingEnvelopes, fmt.Sprintf("%s/%s(%s)", e.Route, e.DeliveryID, want.Topic))
			} else if len(copies) > 1 && !seenExpectedKey[want] {
				duplicateEnvelopes = append(duplicateEnvelopes, fmt.Sprintf("%s|%s=%d", want.Topic, want.DedupeKey, len(copies)))
			}
			seenExpectedKey[want] = true
		}
		for _, hk := range e.ExpectedCIHeads {
			if _, ok := finalCI[hk]; ok {
				continue
			}
			missingCIRecords = append(missingCIRecords, hk)
		}
	}
	rec.assert(t, "all-2xx-processed-zero-lost", len(missingEnvelopes) == 0 && len(missingCIRecords) == 0, map[string]any{
		"ledger_2xx_deliveries": len(entries),
		"missing_envelopes":     missingEnvelopes,
		"missing_ci_records":    missingCIRecords,
		"lost_count":            len(missingEnvelopes) + len(missingCIRecords),
	})
	rec.assert(t, "no-duplicate-envelopes", len(duplicateEnvelopes) == 0, map[string]any{
		"duplicate_envelopes": duplicateEnvelopes,
	})

	// Check zero part-done multi-envelope deliveries across receiver and processor kills.
	var partDone []string
	for _, mt := range multiTargets {
		got := finalNotif.BySourceEventID[mt.deliveryID]
		gotTopics := map[string]int{}
		for _, env := range got {
			gotTopics[env.Envelope.Topic]++
		}
		if !crashTopicsExactlyOnce(mt.topics, gotTopics) {
			partDone = append(partDone, fmt.Sprintf("%s(%s): expected exactly one per topic %v, got %v", mt.deliveryID, mt.source, mt.topics, gotTopics))
		}
	}
	rec.assert(t, "no-part-done-deliveries", len(partDone) == 0, map[string]any{
		"multi_envelope_targets": len(multiTargets),
		"part_done":              partDone,
	})

	// Verify every CI settlement head once by identity across ENVOY_NOTIFICATIONS,
	// envoy_ci_state, same-head daemon (PullRequestChecks / processed_events /
	// pull_requests), and same-head Dispatch merge window (pull_request_window_checks).
	var settlementIdentityIssues []string
	var readerIssues []string
	settlementSummary := make([]map[string]any, 0, len(heads))
	for _, h := range heads {
		hk := crashHeadKey(repo, h.Number, h.SHA)
		envs := finalNotif.SettlementsByHead[hk]
		ciState, hasCI := finalCI[hk]
		identity := crashVerifyHeadSettlementIdentity(hk, ciState, hasCI, envs)
		settlementIdentityIssues = append(settlementIdentityIssues, identity.Issues...)
		headObservations := make([]ReadersObservation, 0, len(envs))
		for _, stored := range envs {
			obs, awaitErr := readers.AwaitBounded(t, stored.Envelope, stored.Sequence, 45*time.Second)
			headObservations = append(headObservations, obs)
			rec.appendJSONL(t, "settlement-readers.jsonl", map[string]any{
				"head":        hk,
				"observation": obs,
				"error":       fmt.Sprint(awaitErr),
			})
			if awaitErr != nil {
				readerIssues = append(readerIssues, fmt.Sprintf("%s seq=%d: %v", hk, stored.Sequence, awaitErr))
				continue
			}
			if obs.Daemon.ProcessedEventCount != 1 || obs.Daemon.HeadRunSettlementMatches != 1 || len(obs.Daemon.HeadRunSteps) != 1 {
				readerIssues = append(readerIssues, fmt.Sprintf("%s daemon count mismatch: processed=%d matches=%d steps=%d",
					hk, obs.Daemon.ProcessedEventCount, obs.Daemon.HeadRunSettlementMatches, len(obs.Daemon.HeadRunSteps)))
			}
			if !obs.Window.Present || obs.Window.Unread || obs.Window.Generation != obs.Generation || obs.Window.Snapshot != obs.Snapshot {
				readerIssues = append(readerIssues, fmt.Sprintf("%s window mismatch: present=%t unread=%t gen=%d/%d snap=%q/%q",
					hk, obs.Window.Present, obs.Window.Unread, obs.Window.Generation, obs.Generation, obs.Window.Snapshot, obs.Snapshot))
			}
		}
		if len(envs) == 0 {
			readerIssues = append(readerIssues, fmt.Sprintf("%s: no settlement envelope observed for readers", hk))
		}
		settlementSummary = append(settlementSummary, map[string]any{
			"head":                hk,
			"envelope_count":      len(envs),
			"stored_copies":       identity.StoredCopies,
			"event_id":            identity.EventID,
			"dedupe_key":          identity.DedupeKey,
			"ci_generation":       ciState.Generation,
			"ci_emitted_count":    ciState.EmittedCount,
			"ci_settled_emitted":  ciState.SettledEmitted,
			"reader_observations": len(headObservations),
		})
	}
	rec.assert(t, "settlements-once-by-identity", len(settlementIdentityIssues) == 0, map[string]any{
		"heads_checked": len(heads),
		"issues":        settlementIdentityIssues,
		"summary":       settlementSummary,
	})
	rec.assert(t, "readers-settlement-once", len(readerIssues) == 0 && len(settlementIdentityIssues) == 0, map[string]any{
		"heads_checked": len(heads),
		"reader_issues": readerIssues,
	})

	// Scrape processor metrics at 1h5m.
	_, procMetrics := crashScrapeMetrics(t, stack.Processor().MetricsAddress)
	ghProcessed := crashMetricSum(procMetrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed})
	slProcessed := crashMetricSum(procMetrics, processor.ProcessedMetric, map[string]string{"route": "slack", "outcome": processor.Processed})
	totalMalformed := crashMetricSum(procMetrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed})
	totalBodyAbsent := crashMetricSum(procMetrics, processor.ProcessedMetric, map[string]string{"outcome": processor.BodyAbsent})
	rec.assert(t, "processor-counts-healthy", ghProcessed > 0 && slProcessed > 0 && totalMalformed == 0 && totalBodyAbsent == 0, map[string]any{
		"processor_pid":    stack.Processor().PID(),
		"github_processed": ghProcessed,
		"slack_processed":  slProcessed,
		"malformed":        totalMalformed,
		"body_absent":      totalBodyAbsent,
	})

	rec.writeJSON(t, "final-inspection.json", map[string]any{
		"inspected_at":         time.Now().UTC(),
		"first_send_anchor":    firstSendAnchor,
		"elapsed_since_anchor": time.Since(firstSendAnchor).String(),
		"remaining_objects":    remainingNames,
		"delivery_stream_msgs": delivInfo.State.Msgs,
		"notifications_msgs":   finalNotif.Msgs,
		"notifications_last":   finalNotif.LastSeq,
		"held_keys":            heldAt1h5m,
		"ci_pending_msgs":      pendingAt1h5m,
		"ledger_2xx_count":     len(entries),
		"settlement_summary":   settlementSummary,
		"processor_metrics": map[string]float64{
			"github_processed": ghProcessed,
			"slack_processed":  slProcessed,
			"malformed":        totalMalformed,
			"body_absent":      totalBodyAbsent,
		},
	})

	// Phase 3: Separate post-crash paused body-token backlog row with ONE
	// continuously-running processor (no restart, no fake clock).
	crashRunPausedBacklogRow(t, stack, procObs, rec)
}

func crashAwaitAllCIHeadsSettled(t testing.TB, nc *nats.Conn, js nats.JetStreamContext, owner, repoName string, heads []ReadersHead, timeout time.Duration) {
	t.Helper()
	reader, err := cistore.OpenReader(nc, js)
	if err != nil {
		t.Fatalf("open CI reader: %v", err)
	}
	var lastPending string
	ok := testwait.Holds(waitBound(t, timeout), 250*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, h := range heads {
			st, present, err := reader.Head(ctx, owner, repoName, strconv.Itoa(h.Number), h.SHA)
			if err != nil {
				lastPending = fmt.Sprintf("PR#%d err=%v", h.Number, err)
				return false
			}
			if !present || !st.SettledEmitted || st.Claim != nil {
				lastPending = fmt.Sprintf("PR#%d present=%t settled=%t claim_nil=%t", h.Number, present, st.SettledEmitted, st.Claim == nil)
				return false
			}
		}
		return true
	})
	if !ok {
		t.Fatalf("CI heads did not settle within %s (last pending: %s)", timeout, lastPending)
	}
}

func crashReadAllCIHeads(t testing.TB, nc *nats.Conn, js nats.JetStreamContext, heads map[string]contracts.CIHead) map[string]cistore.State {
	t.Helper()
	reader, err := cistore.OpenReader(nc, js)
	if err != nil {
		t.Fatalf("open CI reader: %v", err)
	}
	out := make(map[string]cistore.State, len(heads))
	inspectionCtx := testwait.Context(t)
	keys := make([]string, 0, len(heads))
	for key := range heads {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		head := heads[key]
		if actualKey, err := crashCIHeadKey(head); err != nil || actualKey != key {
			t.Fatalf("invalid expected CI identity %q (%+v): key=%q error=%v", key, head, actualKey, err)
		}
		ctx, cancel := context.WithTimeout(inspectionCtx, waitBound(t, 5*time.Second))
		st, present, err := reader.Head(ctx, head.Owner, head.Repo, head.Number, head.SHA)
		cancel()
		if err != nil {
			t.Fatalf("read CI head %s: %v", key, err)
		}
		if present {
			out[key] = st
		}
	}
	return out
}

type crashHeadSettlementIdentity struct {
	StoredCopies int
	EventID      string
	DedupeKey    string
	Issues       []string
}

// crashVerifyHeadSettlementIdentity requires at least one stored settlement envelope for a settled
// CI head and verifies that every stored copy carries the exact same EventID, DedupeKey (matching
// ciState.Generation), and Payload (including snapshot and generation). Where the head's CI state
// was read, each copy's snapshot must be that state's hash (cistore.State.Hash, which a
// settlement's Summary.Snapshot carries): copies that agree with each other but name another
// snapshot settled some other state of the head.
func crashVerifyHeadSettlementIdentity(hk string, ciState cistore.State, hasCI bool, envs []crashStoredEnvelope) crashHeadSettlementIdentity {
	result := crashHeadSettlementIdentity{StoredCopies: len(envs)}
	if !hasCI || !ciState.SettledEmitted || ciState.Claim != nil {
		result.Issues = append(result.Issues, fmt.Sprintf("%s: ci_present=%t settled=%t claim_nil=%t", hk, hasCI, ciState.SettledEmitted, ciState.Claim == nil))
	}
	if len(envs) == 0 {
		result.Issues = append(result.Issues, fmt.Sprintf("%s: expected at least 1 settlement envelope, got 0", hk))
		return result
	}
	wantDedupeSuffix := fmt.Sprintf(".g%d", ciState.Generation)
	first := envs[0]
	result.EventID = first.Envelope.EventID
	result.DedupeKey = first.Envelope.DedupeKey
	var firstSnapshot, wantSnapshot string
	if hasCI {
		wantSnapshot = ciState.Hash()
	}
	for i, stored := range envs {
		env := stored.Envelope
		if env.EventID == "" {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: empty EventID", hk, i, stored.Sequence))
		}
		if env.DedupeKey == "" {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: empty DedupeKey", hk, i, stored.Sequence))
		}
		if hasCI {
			if ciState.Owner != "" && ciState.Repo != "" && ciState.Number != "" && ciState.SHA != "" {
				wantDedupeKey := fmt.Sprintf("github.checks.%s/%s.pr.%s.%s.g%d", ciState.Owner, ciState.Repo, ciState.Number, ciState.SHA, ciState.Generation)
				if env.DedupeKey != wantDedupeKey {
					result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: dedupe_key %q != expected %q", hk, i, stored.Sequence, env.DedupeKey, wantDedupeKey))
				}
			} else if !strings.HasSuffix(env.DedupeKey, wantDedupeSuffix) {
				result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: dedupe_key %q does not match ci generation %d (want suffix %q)", hk, i, stored.Sequence, env.DedupeKey, ciState.Generation, wantDedupeSuffix))
			}
		}
		var sum cistore.Summary
		if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: decode payload: %v", hk, i, stored.Sequence, err))
		} else {
			if hasCI && sum.Generation != ciState.Generation {
				result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: payload generation %d != ci generation %d", hk, i, stored.Sequence, sum.Generation, ciState.Generation))
			}
			if sum.Snapshot == "" {
				result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: empty payload snapshot", hk, i, stored.Sequence))
			}
			if hasCI && sum.Snapshot != wantSnapshot {
				result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: payload snapshot %q != ci state hash %q", hk, i, stored.Sequence, sum.Snapshot, wantSnapshot))
			}
			if i == 0 {
				firstSnapshot = sum.Snapshot
			} else if sum.Snapshot != firstSnapshot {
				result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: snapshot %q != first %q", hk, i, stored.Sequence, sum.Snapshot, firstSnapshot))
			}
		}
		if i == 0 {
			continue
		}
		if env.EventID != first.Envelope.EventID {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: event_id %q != first %q", hk, i, stored.Sequence, env.EventID, first.Envelope.EventID))
		}
		if env.DedupeKey != first.Envelope.DedupeKey {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: dedupe_key %q != first %q", hk, i, stored.Sequence, env.DedupeKey, first.Envelope.DedupeKey))
		}
		if env.Payload != first.Envelope.Payload {
			result.Issues = append(result.Issues, fmt.Sprintf("%s copy[%d] seq=%d: payload differs from first copy", hk, i, stored.Sequence))
		}
	}
	return result
}

func crashCIStateEqual(a, b cistore.State) bool {
	// MarkVerified can answer a previously captured request after settlement,
	// updating only these two fields (cistore/verify.go). Claims are not exempt:
	// schedule leaves a settled head idle, and MarkSettled clears its claim.
	// Compare all event identity, webhook times and check metadata, not Hash,
	// which intentionally omits metadata.
	a.VerifiedRev, a.VerifiedStream = b.VerifiedRev, b.VerifiedStream
	return reflect.DeepEqual(a, b)
}
