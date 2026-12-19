//go:build intake_harness && unix

package harness

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/proctest"
)

// tenfoldLimit is the most of a store's limit the check allows its use to reach.
const tenfoldLimit = 0.70

// TestIntakeTenfoldNative is ip-v-tenfold on the launcher's three-server stack with the hand-over
// taken, the head's receiver and processor each under its own grant: fifteen minutes of the
// GitHub deliveries of the staged corpus at 306 a second, one minute of them at 577, a 2 MiB and a
// 25 MiB body each minute and one Slack event each second; the processor stopped for an hour while
// that load goes on, each store's use read; the processor started again and its backlog read to 0
// within two hours; then, with the processor running, the CI lane alone left unanswered by the
// Job's own proxies for the phase's 61 minutes, with the corpus's failing-lane inventory, and
// until that inventory is stored and read, both pending stores read at least once a second; then
// the pending copies drained within two hours and every check_run the harness counted in the phase
// published on notifications.ci by its sender's id. The load goes on until the pending stores are
// empty. Every count the comparison reads is the processor's own, read whole at each stop.
func TestIntakeTenfoldNative(t *testing.T) {
	// Not parallel: it starts a complete multi-process stack and holds it for hours.
	run := os.Getenv("RUN")
	if run == "" {
		t.Fatal("ip-v-tenfold writes its verdict and evidence under RUN; set RUN to the run's directory")
	}
	evidenceDir := filepath.Join(run, "tenfold")
	if err := os.MkdirAll(evidenceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	verdict := NewVerdict("ip-v-tenfold")
	// Registered before any prerequisite, so a failed setup or cleanup cannot write a pass.
	t.Cleanup(func() { verdict.Write(t, filepath.Join(run, "verdict-tenfold.json")) })
	evidence := &tenfoldEvidence{values: map[string]any{}}
	t.Cleanup(func() { evidence.write(t, filepath.Join(evidenceDir, "evidence.json")) })
	reconciliation := &tenfoldEvidence{values: map[string]any{"reached": false}}
	t.Cleanup(func() { reconciliation.write(t, filepath.Join(evidenceDir, "reconciliation.json")) })
	// Every evidence file exists from here on, so a run that ends early still stores each one.
	storeLog := tenfoldOpenLog(t, evidenceDir, "store-samples.jsonl")
	durableLog := tenfoldOpenLog(t, evidenceDir, "durable-samples.jsonl")
	metricsLog := tenfoldOpenLog(t, evidenceDir, "processor-metrics.jsonl")
	sendLog := tenfoldOpenLog(t, evidenceDir, "sends.jsonl")
	minuteLog := tenfoldOpenLog(t, evidenceDir, "replay-minutes.jsonl")
	windowLog := tenfoldOpenLog(t, evidenceDir, "failing-lane-check-runs.jsonl")
	publicationLog := tenfoldOpenLog(t, evidenceDir, "ci-publications.jsonl")
	faultLog := tenfoldOpenLog(t, evidenceDir, "failing-lane-minutes.jsonl")
	stackLogs := filepath.Join(evidenceDir, "stack-logs.tar.gz")
	if _, err := tenfoldArchiveStackLogs(stackLogs, nil); err != nil {
		t.Fatal(err)
	}

	corpus := tenfoldLoadCorpus(t, t.TempDir())
	evidence.set("corpus", corpus.Evidence)
	verdict.Assert(t, "tenfold-corpus-verified", true, map[string]any{"manifest_sha256": corpus.ManifestSHA256, "corpus_name": corpus.Name,
		"templates": len(corpus.Templates), "volume_bodies": len(corpus.Volume), "slack_bodies": len(corpus.Slack), "minutes": corpus.Minutes})

	// Registered before Start, so it runs after Start's cleanup has stopped and joined every
	// started program. onInitialized supplies the partial stack even if Start fails: small logs
	// survive whole, while large logs keep at most 8 MiB from each end, cut back to whole lines.
	var stack *Stack
	t.Cleanup(func() {
		logs, err := tenfoldArchiveStackLogs(stackLogs, stack)
		evidence.set("stack_logs", logs)
		if err != nil {
			t.Errorf("archive the stack's logs: %v", err)
		}
	})
	stack = Start(t, Options{
		Dir:           filepath.Join(run, "tenfold-stack"),
		Dispatch:      true,
		onInitialized: func(s *Stack) { stack = s },
	})
	stack.RecordBinaries(t, verdict)
	stopped := stack.AwaitKey(t, bus.WebhookRedeliveryBucket, "stopped")
	taken := stack.AwaitKey(t, bus.IntakeStateBucket, "handover.taken")
	verdict.Assert(t, "dispatch-stopped-marker", stopped.Revision() > 0, map[string]any{"bucket": bus.WebhookRedeliveryBucket, "key": "stopped", "revision": stopped.Revision()})
	verdict.Assert(t, "processor-handover-taken", taken.Revision() > 0, map[string]any{"bucket": bus.IntakeStateBucket, "key": "handover.taken", "revision": taken.Revision()})
	nc, js := stack.Provisioning(t)
	jsx, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	storesSampler := tenfoldStartStoreSampler(t, js, storeLog)
	durables := tenfoldStartDurableSampler(t, js, durableLog)
	scrapes := tenfoldStartMetricsSampler(t, metricsLog)
	generation := 1
	scrapes.Follow(stack.Processor().MetricsAddress, generation)

	traffic := tenfoldNewTraffic(stack, corpus, sendLog, minuteLog, windowLog, randomHex(t, 6))
	lead := traffic.measureVerify(t)
	t0 := time.Now().Add(lead + 5*time.Second).Truncate(time.Second).Add(time.Second)
	rate := func(minute int) float64 {
		if minute == tenfoldBurstMinute {
			return tenfoldBurstRate
		}
		return tenfoldRate
	}
	traffic.Start(t0, rate)
	t.Cleanup(traffic.Stop)
	evidence.set("load", map[string]any{"t0": t0, "rate_per_s": tenfoldRate, "burst_rate_per_s": tenfoldBurstRate, "burst_minute": tenfoldBurstMinute,
		"replay_segment":    "one minute of envoyload.ReplayCorpus of the GitHub-only view per minute, each started its measured verification time before the minute",
		"verification_lead": lead.String(), "pairs": "2 MiB template at :15 and 25 MiB template at :45 of each minute",
		"slack": "one Slack event at :00.5 of each second"})

	// Phase 1: fifteen minutes of load, the processor running. Its last half minute reads the CI
	// lane: a lane already failed here (a CI stream at its limit) leaves the failing-lane phase
	// nothing to prove, so the run ends at once with that reading rather than hours later.
	tenfoldSleepUntil(t0.Add(tenfoldPhase1 - 30*time.Second))
	phase1Lane := tenfoldLaneWorking(t, js, scrapes)
	evidence.set("lane_in_phase1", phase1Lane)
	verdict.Assert(t, "ci-lane-working-in-phase1", phase1Lane["working"] == true, phase1Lane)
	if phase1Lane["working"] != true {
		t.Fatal("the CI lane did not publish in phase 1, so its failing-lane phase cannot start from a working lane")
	}
	tenfoldSleepUntil(t0.Add(tenfoldPhase1))
	evidence.set("phase1_totals_at_end", traffic.Totals())

	// The stopped hour: each store's use read while the load goes on.
	hourStart := t0.Add(tenfoldPhase1)
	storesSampler.Open("stopped-and-after")
	storesSampler.Open("stopped-hour")
	first := tenfoldQuiescedStop(t, stack, jsx, js, scrapes, generation)
	evidence.set("generation_1", first)
	verdict.Assert(t, "processor-stopped", first.Exit == 0 && first.Error == "", first)
	stoppedAt := time.Now()
	tenfoldSleepUntil(stoppedAt.Add(tenfoldStopped))
	hour := storesSampler.Close("stopped-hour")
	hourEnd := time.Now()
	evidence.set("stopped_hour_stores", hour)
	everyMinute := true
	for _, store := range tenfoldStores() {
		if tenfoldUnread(hour[store.Name]) != "" {
			everyMinute = false
		}
	}
	verdict.Assert(t, "stopped-hour-stores-read-each-minute", everyMinute, tenfoldGapSummary(hour))
	// Each segment of phase 1 has answered by now: each sent its whole minute at its rate, and the
	// receiver answered every send of phase 1 2xx.
	phase1 := map[int]any{}
	short := 0
	for _, segment := range traffic.Segments() {
		m, _ := segment["minute"].(int)
		if m >= int(tenfoldPhase1/time.Minute) {
			continue
		}
		phase1[m] = segment
		if sent, _ := segment["sent"].(int); float64(sent) != rate(m)*60 || !tenfoldSegmentWhole(segment) {
			short++
		}
	}
	phase1Offered := traffic.Offered(t0, hourStart)
	evidence.set("phase1_offered", phase1Offered)
	verdict.Assert(t, "phase1-offered-load", short == 0 && len(phase1) == int(tenfoldPhase1/time.Minute) && phase1Offered.Accepted(),
		map[string]any{"segments": phase1, "segments_short": short, "offered": phase1Offered})

	// The processor starts again while the load goes on; its backlog is read each second.
	stack.Processor().Start(t)
	startedAt := time.Now()
	generation++
	scrapes.Follow(stack.Processor().MetricsAddress, generation)
	durables.ArmBacklog(startedAt)
	// The stopped hour's load is judged once each of its sends has its answer. The answers of its
	// newest replay segment come after the processor starts again, so the wait keeps it stopped
	// no longer than the hour.
	traffic.AwaitAnswered(hourEnd)
	stoppedOffered := traffic.Offered(hourStart, hourEnd)
	evidence.set("stopped_hour_offered", stoppedOffered)
	verdict.Assert(t, "stopped-hour-offered-load-accepted", stoppedOffered.Accepted(), stoppedOffered)
	tenfoldAwait(startedAt.Add(tenfoldDrainBound), func() bool { _, _, _, _, zero := durables.BacklogZero(); return zero })
	zeroAt, githubAtZero, slackAtZero, backlogGap, zero := durables.BacklogZero()
	drainEnd := zeroAt
	if !zero {
		drainEnd = time.Now()
	}
	// The stopped hour and the drain after it: each intake store at most 70% of its limit. The
	// failing-lane phase's pending stores are read against its own window below.
	after := storesSampler.Close("stopped-and-after")
	evidence.set("stopped_and_after_stores", after)
	traffic.AwaitAnswered(drainEnd)
	drainOffered := traffic.Offered(hourEnd, drainEnd)
	evidence.set("drain_offered", drainOffered)
	verdict.Assert(t, "drain-offered-load-accepted", drainOffered.Accepted(), drainOffered)
	backlog := map[string]any{"processor_started_at": startedAt, "backlog_zero_at": zeroAt, "github_durable": githubAtZero, "slack_durable": slackAtZero,
		"within": zeroAt.Sub(startedAt).String(), "bound": tenfoldDrainBound.String(), "longest_read_gap": backlogGap.String(),
		"offered_load_accepted": drainOffered.Accepted()}
	evidence.set("backlog", backlog)
	// A backlog read empty while the receiver refused the load is no catch-up: a stream that takes
	// nothing has nothing to drain, so the drain counts only with its load accepted.
	verdict.Assert(t, "backlog-zero-within-2h", zero && zeroAt.Sub(startedAt) <= tenfoldDrainBound && drainOffered.Accepted(), backlog)
	verdict.Assert(t, "backlog-read-each-minute", backlogGap <= time.Minute, map[string]any{"longest_read_gap": backlogGap.String()})
	within, observed := tenfoldWithinLimit(after)
	verdict.Assert(t, "stores-at-most-70pct-in-and-after-the-stopped-hour", within, observed)
	if !zero {
		t.Fatalf("the processor's backlog did not reach 0 within %s of its start; the failing-lane phase needs a drained processor", tenfoldDrainBound)
	}

	// The failing-lane phase. The processor restarts once more, behind the Job's proxies, so the
	// fault drops its CI-lane publishes alone and nothing else it sends.
	second := tenfoldQuiescedStop(t, stack, jsx, js, scrapes, generation)
	evidence.set("generation_2", second)
	verdict.Assert(t, "processor-stopped-for-the-fault-proxies", second.Exit == 0 && second.Error == "", second)
	var proxies []*proctest.WireProxy
	var proxyURLs []string
	for _, server := range strings.Split(stack.URLs(), ",") {
		proxy := proctest.StartWireProxy(t, server)
		proxies = append(proxies, proxy)
		proxyURLs = append(proxyURLs, proxy.URL())
	}
	stack.Processor().Env["NATS_URLS"] = strings.Join(proxyURLs, ",")
	stack.Processor().Start(t)
	generation++
	scrapes.Follow(stack.Processor().MetricsAddress, generation)
	working := tenfoldLaneWorking(t, js, scrapes)
	evidence.set("lane_before_fault", working)
	verdict.Assert(t, "ci-lane-working-before-fault", working["working"] == true, working)
	if working["working"] != true {
		t.Fatal("the CI lane did not publish before its fault; the failing-lane phase would read a lane already failed")
	}

	faultStart := t0.Add(time.Duration(time.Since(t0)/time.Minute+1) * time.Minute)
	if time.Until(faultStart) < 5*time.Second {
		faultStart = faultStart.Add(time.Minute)
	}
	notifications, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	tenfoldSleepUntil(faultStart)
	before, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	connections := make([]int, len(proxies))
	for i, proxy := range proxies {
		proxy.Set(func(msg *nats.Msg) bool { return !strings.HasPrefix(msg.Subject, bus.CISubjects+".") }, nil)
		connections[i] = proxy.Connections()
	}
	failedAt := time.Now()
	storesSampler.Open("failing-lane")
	window := time.Duration(corpus.Minutes) * time.Minute
	traffic.OpenWindow(faultStart)
	traffic.HoldPairs(faultStart.Add(window))
	traffic.StartVolume(faultStart)
	published := &tenfoldPublished{ids: map[string]uint64{}, log: publicationLog}
	ciReader := tenfoldFollow(t, js, bus.CIEventsStream, bus.CISubjects+".>", before.State.LastSeq+1, true, published.visit)
	lanes := &tenfoldLanes{github: map[int]int64{}, slack: map[string]bool{}, start: faultStart}
	githubReader := tenfoldFollow(t, js, bus.Stream, contracts.GithubTopicPrefix+">", notifications.State.LastSeq+1, true, lanes.visitGitHub)
	slackReader := tenfoldFollow(t, js, bus.Stream, "notifications.slack.>", notifications.State.LastSeq+1, false, lanes.visitSlack)
	evidence.set("fault", map[string]any{"kind": "proctest.WireProxy in front of each server for the processor alone, dropping each publish under " + bus.CISubjects + ".> unanswered",
		"window_start": faultStart, "failed_at": failedAt, "ci_events_last_seq_before": before.State.LastSeq, "proxy_connections": connections})
	settle := time.Now().Add(10 * time.Second)
	tenfoldSleepUntil(settle)
	settled, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}

	// One row a minute while the lane fails: the processor's deliveries processed, the GitHub
	// lane's envelopes stored, the GitHub durable's unacknowledged deliveries and the copies.
	// The window's pairs are its own: none is sent from its end until the lane answers again.
	var rows []map[string]any
	previous := scrapes.Latest().Sum("envoy_intake_processed_total", "outcome", "processed")
	for minute := 1; minute <= corpus.Minutes; minute++ {
		tenfoldSleepUntil(faultStart.Add(time.Duration(minute) * time.Minute))
		latest := scrapes.Latest()
		processed := latest.Sum("envoy_intake_processed_total", "outcome", "processed")
		github, _ := durables.Latest(bus.IntakeGitHubDurable)
		row := map[string]any{"minute": minute, "processed_total": processed, "processed_in_minute": processed - previous,
			"github_envelopes_in_minute": lanes.githubIn(minute - 1), "github_durable_unacknowledged": github.NumAckPending,
			"pending_copies": latest.Sum("envoy_intake_ci_pending_copies"), "scraped_at": latest.ReadAt}
		rows = append(rows, row)
		faultLog.Write(row)
		previous = processed
	}
	<-traffic.VolumeDone()
	pairs, volume := traffic.Inventory(faultStart.Add(window))
	inventory := append(append([]tenfoldSend(nil), pairs...), volume...)
	sentWhole := len(pairs) == 2*corpus.Minutes && len(volume) == len(corpus.Volume)
	for _, send := range inventory {
		sentWhole = sentWhole && send.accepted()
	}
	stored := tenfoldAwaitCopies(t, js, inventory, time.Now().Add(15*time.Minute))
	pendingRead := map[string]tenfoldReading{}
	for _, store := range tenfoldStores() {
		if store.Name == bus.IntakeCIPendingStream || store.Name == bus.IntakeCIPendingBodiesBucket {
			reading := storesSampler.read(context.Background(), store)
			storesSampler.record(reading)
			pendingRead[store.Name] = reading
		}
	}
	inventoryEvidence := map[string]any{"pairs": len(pairs), "pairs_wanted": 2 * corpus.Minutes, "volume": len(volume), "volume_wanted": len(corpus.Volume),
		"all_2xx": sentWhole, "copies_found": stored.found, "copies_missing": stored.missing, "copy_read_errors": stored.readErrors, "pending_read_after_inventory": pendingRead}
	evidence.set("failing_lane_inventory", inventoryEvidence)
	verdict.Assert(t, "failing-lane-inventory-stored-and-read", sentWhole && len(stored.missing) == 0, inventoryEvidence)

	held, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	reconnected := false
	for i, proxy := range proxies {
		reconnected = reconnected || proxy.Connections() != connections[i]
	}
	_, ciSeen, _ := ciReader.Seen()
	integrity := map[string]any{"ci_events_last_seq_settled": settled.State.LastSeq, "ci_events_last_seq_at_restore": held.State.LastSeq,
		"publications_read_during_fault_after_settle": held.State.LastSeq - settled.State.LastSeq, "reader_count_before_restore": ciSeen, "processor_reconnected": reconnected}
	for _, proxy := range proxies {
		proxy.Set(nil, nil)
	}
	restoredAt := time.Now()
	traffic.CloseWindow(restoredAt)
	heldPairs := traffic.ReleasePairs()
	integrity["template_sends_held_after_the_window"] = heldPairs
	lane := storesSampler.Close("failing-lane")
	evidence.set("fault_integrity", integrity)
	evidence.set("failing_lane_stores", lane)
	evidence.set("failing_lane_minutes", rows)
	verdict.Assert(t, "failing-lane-fault-held", held.State.LastSeq == settled.State.LastSeq && !reconnected, integrity)
	for _, name := range []string{bus.IntakeCIPendingStream, bus.IntakeCIPendingBodiesBucket} {
		m := lane[name]
		verdict.Assert(t, "failing-lane-"+name+"-read-each-second", m.Readings > 0 && m.LongestGap <= time.Second,
			map[string]any{"readings": m.Readings, "failed_reads": m.Failed, "longest_gap": m.LongestGap.String(), "first": m.First, "last": m.Last, "window": []time.Time{failedAt, restoredAt}})
		verdict.Assert(t, "failing-lane-"+name+"-largest-at-most-70pct", m.Readings > 0 && m.Reading.Use >= 0 && m.Reading.Use <= tenfoldLimit, m.Reading)
	}
	lanesHeld, laneRows := true, []map[string]any{}
	for _, row := range rows {
		ok := row["processed_in_minute"].(float64) > 0 && row["github_envelopes_in_minute"].(int64) > 0
		lanesHeld = lanesHeld && ok
		if !ok {
			laneRows = append(laneRows, row)
		}
	}
	verdict.Assert(t, "failing-lane-github-lane-publishes-and-acknowledges", lanesHeld && len(rows) == corpus.Minutes,
		map[string]any{"minutes": len(rows), "minutes_without_progress": laneRows})

	_, slackSent := traffic.WindowSends(faultStart, restoredAt)
	tenfoldAwait(time.Now().Add(5*time.Minute), func() bool { return lanes.slackMissing(slackSent) == 0 })
	missingSlack := lanes.slackMissingIDs(slackSent, 100)
	_, slackSeen, slackErr := slackReader.Seen()
	_, githubSeen, githubErr := githubReader.Seen()
	slackResult := map[string]any{"slack_sent_in_window": len(slackSent), "slack_missing": lanes.slackMissing(slackSent), "first_missing": missingSlack,
		"slack_envelopes_read": slackSeen, "github_envelopes_read": githubSeen, "reader_errors": fmt.Sprint(slackErr, githubErr)}
	verdict.Assert(t, "failing-lane-slack-lane-publishes", len(slackSent) > 0 && lanes.slackMissing(slackSent) == 0 && slackErr == nil, slackResult)

	// The copies drain once the lane answers; the load goes on.
	emptyAt, emptied, emptyErr := tenfoldAwaitPendingEmpty(js, restoredAt.Add(tenfoldDrainBound))
	drain := map[string]any{"restored_at": restoredAt, "empty_at": emptyAt, "within": emptyAt.Sub(restoredAt).String(), "bound": tenfoldDrainBound.String()}
	if emptyErr != nil {
		drain["error"] = emptyErr.Error()
	}
	evidence.set("pending_drain", drain)
	verdict.Assert(t, "pending-stores-empty-within-2h", emptied && emptyAt.Sub(restoredAt) <= tenfoldDrainBound, drain)

	// The load ends; every answer is in. The processor finishes what is stored.
	traffic.Stop()
	finalDrain := tenfoldAwait(time.Now().Add(30*time.Minute), func() bool {
		github, okGitHub := durables.Latest(bus.IntakeGitHubDurable)
		slack, okSlack := durables.Latest(bus.IntakeSlackDurable)
		pending, okPending := durables.Latest(bus.IntakeCIPendingDurable)
		after := time.Now().Add(-2 * time.Second)
		return okGitHub && okSlack && okPending && github.ReadAt.After(after) && slack.ReadAt.After(after) && pending.ReadAt.After(after) &&
			github.NumPending == 0 && github.NumAckPending == 0 && slack.NumPending == 0 && slack.NumAckPending == 0 &&
			pending.NumPending == 0 && pending.NumAckPending == 0
	})
	lastFinal := tenfoldWholeCounters(stack.Processor().MetricsAddress, generation)
	last := tenfoldGeneration{Generation: generation, Final: lastFinal, Error: lastFinal.Error}
	evidence.set("generation_3", last)

	// Every check_run accepted in the failing-lane phase has its notifications.ci publication.
	end, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	readAll := tenfoldAwaitReader(ciReader, end.State.LastSeq, 15*time.Minute)
	checkRuns, _ := traffic.WindowSends(faultStart, restoredAt)
	missing := published.missing(checkRuns)
	reconciled := map[string]any{"reached": true, "window": []time.Time{faultStart, restoredAt}, "check_runs_accepted": len(checkRuns), "publications_read": published.count(),
		"reader_complete": readAll, "ci_events_last_seq": end.State.LastSeq, "missing": len(missing), "first_missing": tenfoldFirst(missing, 1000),
		"stored_bytes_per_message": tenfoldPerMessage(end), "counted_from": "tenfold/" + filepath.Base(windowLog.path), "published_from": "tenfold/" + filepath.Base(publicationLog.path)}
	for key, value := range reconciled {
		reconciliation.set(key, value)
	}
	verdict.Assert(t, "failing-lane-check-runs-published", readAll && len(checkRuns) > 0 && len(missing) == 0, reconciled)

	// The comparison: each delivery answered 2xx was processed, and none was lost.
	totals := traffic.Totals()
	var processed, other float64
	for _, g := range []tenfoldGeneration{first, second, last} {
		processed += g.Final.Sum("envoy_intake_processed_total", "outcome", "processed")
		other += g.Final.Sum("envoy_intake_processed_total") - g.Final.Sum("envoy_intake_processed_total", "outcome", "processed")
	}
	accepted := totals.AcceptedTotal()
	comparison := map[string]any{"answered_2xx": accepted, "processed": processed, "lost": float64(accepted) - processed, "other_outcomes": other,
		"by_kind": totals, "final_drain": finalDrain, "processed_by_generation": []float64{
			first.Final.Sum("envoy_intake_processed_total", "outcome", "processed"), second.Final.Sum("envoy_intake_processed_total", "outcome", "processed"),
			last.Final.Sum("envoy_intake_processed_total", "outcome", "processed")}}
	evidence.set("comparison", comparison)
	verdict.Assert(t, "every-delivery-answered-2xx", totals.RefusedTotal() == 0 && accepted > 0, map[string]any{"not_2xx": totals.Refused, "accepted": accepted})
	verdict.Assert(t, "every-2xx-delivery-processed-none-lost", finalDrain && last.Error == "" && float64(accepted) == processed && other == 0, comparison)

	var gapsFinal float64
	for _, g := range []tenfoldGeneration{first, second, last} {
		gapsFinal += g.Final.Sum("envoy_intake_ci_gaps_total")
	}
	maxGaps, maxGapsAt := scrapes.MaxGaps()
	verdict.Assert(t, "ci-gaps-zero", gapsFinal == 0 && maxGaps == 0, map[string]any{"final_total_all_generations": gapsFinal, "largest_scraped": maxGaps, "largest_at": maxGapsAt})

	receiver := tenfoldScrape(context.Background(), stack.Receiver().MetricsAddress, 0)
	evidence.set("receiver_counts", receiver)
	exit := stack.Processor().Stop(t)
	verdict.Assert(t, "processor-stopped-at-the-end", exit == 0, map[string]int{"exit": exit})
}

// tenfoldEvidence is the run's evidence document, written whole at the test's end, a failed end
// included.
type tenfoldEvidence struct {
	mu     sync.Mutex
	values map[string]any
}

func (e *tenfoldEvidence) set(key string, value any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.values[key] = value
}

func (e *tenfoldEvidence) write(t testing.TB, path string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	tenfoldWriteJSON(t, path, e.values)
}

func tenfoldWriteJSON(t testing.TB, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Errorf("encode %s: %v", path, err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Errorf("write %s: %v", path, err)
	}
}

// tenfoldStackLogLimit caps the source bytes kept from one stack log, before scrubbing and the
// omission marker. Small logs survive whole; larger logs keep an 8 MiB head and 8 MiB tail,
// each cut back to whole lines.
const tenfoldStackLogLimit = 16 << 20

// tenfoldStackLog is one stack log the archive holds: its bytes on disk and those the archive
// keeps, scrubbed, or why it holds none of them.
type tenfoldStackLog struct {
	Name     string `json:"name"`
	Bytes    int64  `json:"bytes"`
	Archived int    `json:"archived_bytes"`
	Cut      bool   `json:"cut,omitempty"`
	Error    string `json:"error,omitempty"`
}

// tenfoldArchiveStackLogs writes the archive at path: the log of each NATS server, the receiver,
// the processor and Dispatch in the stack's logs directory, each scrubbed by Stack.clean, and no
// other file of the stack's directory, which holds its seeds and keys. With no stack it writes an
// empty archive. It writes a new file and renames it over path, so path always holds a whole
// archive, and a log it cannot read is named with its error and left out.
func tenfoldArchiveStackLogs(path string, stack *Stack) ([]tenfoldStackLog, error) {
	logs := []tenfoldStackLog{}
	var dir string
	var names []string
	if stack != nil {
		dir = filepath.Join(stack.Dir, "logs")
		entries, err := os.ReadDir(dir)
		if err != nil {
			return logs, err
		}
		for _, entry := range entries {
			if name := entry.Name(); entry.Type().IsRegular() && strings.HasSuffix(name, ".log") && tenfoldStackLogName(name) {
				names = append(names, name)
			}
		}
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".stack-logs-*.tmp")
	if err != nil {
		return logs, err
	}
	defer os.Remove(file.Name())
	zipped := gzip.NewWriter(file)
	archive := tar.NewWriter(zipped)
	for _, name := range names {
		entry := tenfoldStackLog{Name: name}
		kept, info, cut, err := tenfoldReadStackLog(filepath.Join(dir, name))
		if err != nil {
			entry.Error = err.Error()
			logs = append(logs, entry)
			continue
		}
		data := []byte(stack.clean(string(kept)))
		entry.Bytes, entry.Archived, entry.Cut = info.Size(), len(data), cut
		if err := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: info.ModTime()}); err != nil {
			_ = file.Close()
			return logs, err
		}
		if _, err := archive.Write(data); err != nil {
			_ = file.Close()
			return logs, err
		}
		logs = append(logs, entry)
	}
	if err := errors.Join(archive.Close(), zipped.Close(), file.Sync(), file.Close()); err != nil {
		return logs, err
	}
	return logs, os.Rename(file.Name(), path)
}

// tenfoldStackLogName answers whether a log of the stack's directory is a NATS server's, the
// receiver's, the processor's or Dispatch's, each generation's its own file.
func tenfoldStackLogName(name string) bool {
	for _, prefix := range []string{"nats-", "receiver", "processor", "dispatch"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// tenfoldReadStackLog reads a stack log whole, or one over tenfoldStackLogLimit as its first and
// last halves of the limit, each cut back to whole lines so that no line, and no secret in one,
// is split before Stack.clean reads it, with a line between them that names the bytes left out.
func tenfoldReadStackLog(path string) ([]byte, os.FileInfo, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	if info.Size() <= tenfoldStackLogLimit {
		data, err := io.ReadAll(file)
		return data, info, false, err
	}
	const half = tenfoldStackLogLimit / 2
	head := make([]byte, half)
	if _, err := io.ReadFull(io.NewSectionReader(file, 0, half), head); err != nil {
		return nil, nil, false, err
	}
	tail := make([]byte, half)
	if _, err := io.ReadFull(io.NewSectionReader(file, info.Size()-half, half), tail); err != nil {
		return nil, nil, false, err
	}
	head = head[:bytes.LastIndexByte(head, '\n')+1]
	if at := bytes.IndexByte(tail, '\n'); at >= 0 {
		tail = tail[at+1:]
	} else {
		tail = nil
	}
	marker := fmt.Sprintf("[%d bytes of this log left out: the archive keeps its first and last %d MiB]\n", info.Size()-int64(len(head)+len(tail)), half>>20)
	return append(append(head, marker...), tail...), info, true, nil
}

// tenfoldGeneration is one processor generation's end: its counters read whole once nothing was
// in its hands, its exit, and the pause that let its in-hand deliveries finish.
type tenfoldGeneration struct {
	Generation int            `json:"generation"`
	Final      tenfoldMetrics `json:"final_counters"`
	PausedAt   time.Time      `json:"durables_paused_at,omitempty"`
	IdleAt     time.Time      `json:"in_hand_zero_at,omitempty"`
	ResumedAt  time.Time      `json:"durables_resumed_at,omitempty"`
	Exit       int            `json:"exit"`
	Error      string         `json:"error,omitempty"`
}

// tenfoldQuiescedStop stops the processor's current generation with its counters read whole:
// it pauses both delivery durables, so the generation takes nothing new while the load goes on
// into the stream, waits for the deliveries in its hands to be acknowledged, reads its counters
// until two reads agree, sends SIGTERM and waits for its exit, and resumes both durables while
// the processor is stopped. The pause is recorded; no delivery leaves the stream by it.
func tenfoldQuiescedStop(t testing.TB, stack *Stack, jsx jetstream.JetStream, js nats.JetStreamContext, scrapes *tenfoldMetricsSampler, generation int) tenfoldGeneration {
	t.Helper()
	g := tenfoldGeneration{Generation: generation}
	address := stack.Processor().MetricsAddress
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
		if err := tenfoldPause(ctx, jsx, durable, true); err != nil {
			t.Fatalf("pause %s: %v", durable, err)
		}
	}
	g.PausedAt = time.Now()
	resumed := false
	resume := func() {
		if resumed {
			return
		}
		resumed = true
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
			if err := tenfoldPause(ctx, jsx, durable, false); err != nil {
				t.Errorf("resume %s: %v", durable, err)
			}
		}
		g.ResumedAt = time.Now()
	}
	defer resume()
	idleDeadline := time.Now().Add(5 * time.Minute)
	idleCtx, cancelIdle := context.WithDeadline(context.Background(), idleDeadline)
	defer cancelIdle()
	idle := tenfoldAwait(idleDeadline, func() bool {
		for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
			if d := tenfoldReadDurable(idleCtx, js, bus.IntakeDeliveriesStream, durable); d.Error != "" || d.NumAckPending != 0 {
				return false
			}
		}
		return true
	})
	g.IdleAt = time.Now()
	if !idle {
		g.Error = "the generation's in-hand deliveries were not acknowledged within 5m of the pause"
	}
	g.Final = tenfoldWholeCounters(address, generation)
	if g.Final.Error != "" && g.Error == "" {
		g.Error = g.Final.Error
	}
	scrapes.Follow("", generation)
	g.Exit = stack.Processor().Stop(t)
	resume()
	return g
}

// tenfoldWholeCounters reads a generation's counters until two reads two seconds apart agree on
// every series the stage reads, within two minutes.
func tenfoldWholeCounters(address string, generation int) tenfoldMetrics {
	var previous tenfoldMetrics
	end := time.Now().Add(2 * time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	for ctx.Err() == nil {
		current := tenfoldScrape(ctx, address, generation)
		if current.Error == "" && previous.Error == "" && previous.Series != nil && reflect.DeepEqual(tenfoldCounters(previous), tenfoldCounters(current)) {
			return current
		}
		previous = current
		wait := min(2*time.Second, time.Until(end))
		if wait <= 0 {
			break
		}
		time.Sleep(wait)
	}
	previous.Error = fmt.Sprintf("the counters of generation %d did not hold still for two reads within 2m: %s", generation, previous.Error)
	return previous
}

// tenfoldCounters is a scrape's counters alone, without the pending-copies gauge.
func tenfoldCounters(m tenfoldMetrics) map[string]float64 {
	out := map[string]float64{}
	for key, value := range m.Series {
		if !strings.HasPrefix(key, "envoy_intake_ci_pending_copies") {
			out[key] = value
		}
	}
	return out
}

// tenfoldLaneWorking checks, before the fault, that the CI lane publishes: ENVOY_CI_EVENTS grows
// within a minute, has room, and the pending stream holds no copy.
func tenfoldLaneWorking(t testing.TB, js nats.JetStreamContext, scrapes *tenfoldMetricsSampler) map[string]any {
	t.Helper()
	first, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	tenfoldSleepUntil(time.Now().Add(30 * time.Second))
	second, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := js.StreamInfo(bus.IntakeCIPendingStream)
	if err != nil {
		t.Fatal(err)
	}
	latest := scrapes.Latest()
	room := second.Config.MaxBytes <= 0 || second.State.Bytes < uint64(second.Config.MaxBytes)
	return map[string]any{
		"working":              second.State.LastSeq > first.State.LastSeq && room && pending.State.Msgs == 0 && latest.Sum("envoy_intake_ci_gaps_total") == 0,
		"ci_events_seq":        []uint64{first.State.LastSeq, second.State.LastSeq},
		"ci_events_bytes":      second.State.Bytes,
		"ci_events_max_bytes":  second.Config.MaxBytes,
		"pending_copies":       pending.State.Msgs,
		"gaps":                 latest.Sum("envoy_intake_ci_gaps_total"),
		"published_by_kind":    latest.Sum("envoy_intake_ci_published_total"),
		"stored_bytes_per_msg": tenfoldPerMessage(second),
	}
}

// tenfoldCopies is the failing-lane inventory's copies found in the pending stream.
type tenfoldCopies struct {
	found      int
	missing    []string
	readErrors []string
}

// tenfoldStreamLeaderErr verifies that a clustered StreamInfo answer came from the stream's leader.
func tenfoldStreamLeaderErr(info *nats.StreamInfo, what string) error {
	if info == nil {
		return fmt.Errorf("%s returned no stream info", what)
	}
	if info.Cluster == nil {
		return nil
	}
	if info.Cluster.Leader == "" {
		return fmt.Errorf("%s has no stream leader", what)
	}
	for _, replica := range info.Cluster.Replicas {
		if replica != nil && replica.Name == info.Cluster.Leader {
			return fmt.Errorf("%s came from a stream follower", what)
		}
	}
	return nil
}

// tenfoldAwaitCopies waits until each inventory send's copy is in ENVOY_INTAKE_CI_PENDING, read
// by its sender's token on the copy's subject from the stream's leader.
func tenfoldAwaitCopies(t testing.TB, js nats.JetStreamContext, sends []tenfoldSend, deadline time.Time) tenfoldCopies {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	// The filter has exactly a sender token, attempt and copy ID, never a fence or a
	// similarly prefixed sender. StreamInfo follows all subject-detail pages under asking.
	prefix := bus.IntakeCIPendingSubjects + ".github."
	left := map[string]string{}
	for _, send := range sends {
		left[bus.SenderToken(send.SenderID)] = send.SenderID
	}
	result := tenfoldCopies{}
	for len(left) > 0 && ctx.Err() == nil {
		asking, cancel := context.WithTimeout(ctx, 30*time.Second)
		info, err := js.StreamInfo(bus.IntakeCIPendingStream, &nats.StreamInfoRequest{SubjectsFilter: prefix + "*.*.*"}, nats.Context(asking))
		cancel()
		if err == nil {
			err = tenfoldStreamLeaderErr(info, "pending subject list")
		}
		if err != nil {
			result.readErrors = append(result.readErrors, fmt.Sprintf("%s: %v", time.Now().UTC().Format(time.RFC3339Nano), err))
		} else {
			for subject, count := range info.State.Subjects {
				tail, ok := strings.CutPrefix(subject, prefix)
				if !ok || count == 0 {
					continue
				}
				token, tail, ok := strings.Cut(tail, ".")
				if !ok {
					continue
				}
				attempt, copyID, ok := strings.Cut(tail, ".")
				if !ok || len(attempt) == 0 || len(attempt) > 22 || len(copyID) == 0 || len(copyID) > 22 || strings.Contains(copyID, ".") {
					continue
				}
				if _, expected := left[token]; expected {
					delete(left, token)
					result.found++
				}
			}
		}
		if len(left) > 0 {
			wait := min(5*time.Second, time.Until(deadline))
			if wait <= 0 {
				break
			}
			time.Sleep(wait)
		}
	}
	if len(left) > 0 && ctx.Err() != nil && len(result.readErrors) == 0 {
		result.readErrors = append(result.readErrors, fmt.Sprintf("%s: %v", time.Now().UTC().Format(time.RFC3339Nano), ctx.Err()))
	}
	for _, id := range left {
		result.missing = append(result.missing, id)
	}
	sort.Strings(result.missing)
	return result
}

// tenfoldAwaitPendingEmpty waits until both pending stores hold nothing, read from their leaders.
func tenfoldAwaitPendingEmpty(js nats.JetStreamContext, deadline time.Time) (time.Time, bool, error) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var last error
	for ctx.Err() == nil {
		asking, cancel := context.WithTimeout(ctx, 3*time.Second)
		pending, errPending := js.StreamInfo(bus.IntakeCIPendingStream, nats.Context(asking))
		if errPending == nil {
			errPending = tenfoldStreamLeaderErr(pending, bus.IntakeCIPendingStream)
		}
		var bodies *nats.StreamInfo
		var errBodies error
		if errPending == nil && asking.Err() == nil {
			bodies, errBodies = js.StreamInfo("OBJ_"+bus.IntakeCIPendingBodiesBucket, nats.Context(asking))
			if errBodies == nil {
				errBodies = tenfoldStreamLeaderErr(bodies, "OBJ_"+bus.IntakeCIPendingBodiesBucket)
			}
		}
		cancel()
		last = errors.Join(errPending, errBodies)
		if last == nil && bodies != nil && pending.State.Msgs == 0 && bodies.State.Msgs == 0 {
			now := time.Now()
			if !now.After(deadline) {
				return now, true, nil
			}
			break
		}
		wait := min(time.Second, time.Until(deadline))
		if wait <= 0 {
			break
		}
		time.Sleep(wait)
	}
	return time.Time{}, false, errors.Join(last, ctx.Err())
}

// tenfoldPublished is each CI-lane publication read from ENVOY_CI_EVENTS, by message id.
type tenfoldPublished struct {
	mu  sync.Mutex
	ids map[string]uint64
	log *tenfoldLog
}

func (p *tenfoldPublished) visit(msg *nats.Msg, metadata *nats.MsgMetadata) {
	id := msg.Header.Get(nats.MsgIdHdr)
	p.mu.Lock()
	p.ids[id] = metadata.Sequence.Stream
	p.mu.Unlock()
	p.log.Write(map[string]any{"seq": metadata.Sequence.Stream, "subject": msg.Subject, "msg_id": id, "stored_at": metadata.Timestamp})
}

func (p *tenfoldPublished) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.ids)
}

// missing answers each counted sender id with no publication under either message id the lane
// gives it (bus.PublishCIObservation): github.<GUID>, or github:token:<token>.
func (p *tenfoldPublished) missing(sends []tenfoldWindowSend) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, send := range sends {
		_, plain := p.ids["github."+send.SenderID]
		_, token := p.ids["github:token:"+bus.SenderToken(send.SenderID)]
		if !plain && !token {
			out = append(out, send.SenderID)
		}
	}
	return out
}

// tenfoldLanes counts the GitHub lane's envelopes by minute of the failing lane and keeps the
// Slack lane's sender ids.
type tenfoldLanes struct {
	mu     sync.Mutex
	start  time.Time
	github map[int]int64
	slack  map[string]bool
}

func (l *tenfoldLanes) visitGitHub(_ *nats.Msg, metadata *nats.MsgMetadata) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at := metadata.Timestamp.Sub(l.start); at >= 0 {
		l.github[int(at/time.Minute)]++
	}
}

func (l *tenfoldLanes) visitSlack(msg *nats.Msg, _ *nats.MsgMetadata) {
	var envelope contracts.Envelope
	if json.Unmarshal(msg.Data, &envelope) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slack[envelope.SourceEventID] = true
}

func (l *tenfoldLanes) githubIn(minute int) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.github[minute]
}

func (l *tenfoldLanes) slackMissing(sends []tenfoldWindowSend) int {
	return len(l.slackMissingIDs(sends, -1))
}

func (l *tenfoldLanes) slackMissingIDs(sends []tenfoldWindowSend, limit int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, send := range sends {
		if !l.slack[send.SenderID] {
			out = append(out, send.SenderID)
		}
	}
	if limit >= 0 {
		return tenfoldFirst(out, limit)
	}
	return out
}

func tenfoldFirst(list []string, n int) []string {
	if len(list) > n {
		return list[:n]
	}
	return list
}

// tenfoldPerMessage is a stream's stored bytes per message, the measured size of what it holds.
func tenfoldPerMessage(info *nats.StreamInfo) float64 {
	if info.State.Msgs == 0 {
		return 0
	}
	return float64(info.State.Bytes) / float64(info.State.Msgs)
}

// tenfoldGapSummary is each store's read count, failed reads, longest gap and last answered read
// in a window.
func tenfoldGapSummary(window map[string]tenfoldMax) map[string]any {
	out := map[string]any{}
	for name, m := range window {
		out[name] = map[string]any{"readings": m.Readings, "failed_reads": m.Failed, "longest_gap": m.LongestGap.String(), "last_read_at": m.Last}
	}
	return out
}

// tenfoldLargest is the largest reading in a window of each store read in it. A store with no
// answered read has none: its failed reads tell no use, so it never stands here at a use of zero.
func tenfoldLargest(window map[string]tenfoldMax) map[string]tenfoldReading {
	out := map[string]tenfoldReading{}
	for name, m := range window {
		if m.Readings > 0 {
			out[name] = m.Reading
		}
	}
	return out
}

// tenfoldUnread answers why a window did not read a store throughout, or "" when it did: a store
// with no answered read, or more than a minute without one, the span from its last answered read
// to the window's close included, so reads that failed to the window's end leave it unread.
func tenfoldUnread(m tenfoldMax) string {
	switch {
	case m.Readings == 0:
		return fmt.Sprintf("no read answered; %d failed", m.Failed)
	case m.LongestGap > time.Minute:
		return fmt.Sprintf("%s without an answered read; %d failed", m.LongestGap, m.Failed)
	}
	return ""
}

// tenfoldWithinLimit judges a window's intake stores against tenfoldLimit: each must have been
// read throughout the window (tenfoldUnread) and its largest use must be at most the limit. A
// store read with no limit (use -1) has no use to bound. A store whose reads failed is unread,
// with its failed reads, never within the limit at a use of zero.
func tenfoldWithinLimit(window map[string]tenfoldMax) (bool, map[string]any) {
	within := true
	over, unread := map[string]tenfoldReading{}, map[string]string{}
	for _, store := range tenfoldStores() {
		m := window[store.Name]
		if !store.Intake || m.Readings > 0 && m.Reading.Use < 0 {
			continue
		}
		if reason := tenfoldUnread(m); reason != "" {
			within = false
			unread[store.Name] = reason
		} else if m.Reading.Use > tenfoldLimit {
			within = false
			over[store.Name] = m.Reading
		}
	}
	return within, map[string]any{"over": over, "unread": unread, "reads": tenfoldGapSummary(window), "largest": tenfoldLargest(window)}
}

// tenfoldSleepUntil sleeps until at on the wall clock.
func tenfoldSleepUntil(at time.Time) {
	if wait := time.Until(at); wait > 0 {
		time.Sleep(wait)
	}
}

// tenfoldAwait asks condition each second until it holds or deadline passes.
func tenfoldAwait(deadline time.Time, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		wait := min(time.Second, time.Until(deadline))
		if wait <= 0 {
			return false
		}
		time.Sleep(wait)
	}
	return false
}
