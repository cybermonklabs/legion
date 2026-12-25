package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func writeStepJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

var prewindowStubEmbed = standIn{AnswerTime: standInSample, Day: "2026-11-30", Source: "Cloud Logging, Dispatch's embeddings calls",
	Answers: 4000, P50Seconds: 0.21, P95Seconds: 0.48}

func prewindowStep(t *testing.T) (string, time.Time, *backgroundFile) {
	t.Helper()
	step := t.TempDir()
	writesStart := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	writesEnd := writesStart.Add(10 * time.Minute)
	lastSent := writesEnd.Add(5 * time.Second)
	ws := writesEnd.Add(10 * time.Minute)
	stub := prewindowStubEmbed
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{
		Multiple: 10, Duration: "10m", EmbedPending: 1500, StubEmbed: &stub,
		Pods: []prewindowPod{
			{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: writesEnd.Add(20 * time.Second), GoneAt: writesEnd.Add(40 * time.Second)},
			{Pod: "dispatch-b", Deployment: "dispatch", ScaledAt: writesEnd.Add(20 * time.Second), GoneAt: writesEnd.Add(75 * time.Second)},
		},
	})
	loops := func(phase string, multiple float64, embedding, outboxOwed int64) backgroundFile {
		return backgroundFile{Phase: phase, Multiple: multiple, At: writesStart, Loops: []backgroundLoop{
			{Loop: embeddingQueueLoop, Owed: embedding, Unit: "embeddings", Class: classReMark.String()},
			{Loop: "outbox", Owed: outboxOwed, Unit: "events", Class: classPhase.String()},
		}}
	}
	before := loops(backgroundPhaseBefore, 10, 1500, 30)
	before.Embedding = &backgroundEmbedding{Pending: 1500, Embedded: 20000}
	setupMark := int64(4900)
	deletedAtSetup, noRowAtSetup := int64(2), int64(0)
	before.Setup = &backgroundSetup{APIPods: 3, Drained: []backgroundDebt{
		{Loop: "compaction sweep", Unit: "documents", OwedAtStart: 2270, Read: 2270, ReadFailed: 1, Refused: []string{"00000000-0000-4000-a000-000000000007: answered 503"},
			OwedDeleted: &deletedAtSetup, OwedNoRow: &noRowAtSetup, SetApartCount: 1, SetApart: []setApartRead{{ID: "00000000-0000-4000-a000-00000000000a", Answer: 404, Project: "SEED"}},
			DrainStartSeconds: 125, AfterMinute: 2110, RatePerSecond: 2.7, BoundSeconds: 1808, WaitedSeconds: 980},
		{Loop: "search coverage counts", Unit: "delta rows", OwedAtStart: 40, Mark: &setupMark, AfterMinute: 0, RatePerSecond: 4, BoundSeconds: 120, WaitedSeconds: 10},
	}}
	writeStepJSON(t, filepath.Join(step, backgroundBeforeFile), before)
	mark, written := int64(5150), int64(130)
	deletedAtDrain, noRowAtDrain := int64(0), int64(3)
	refusedAtDrain := make([]string, 0, 10)
	for i := range 10 {
		refusedAtDrain = append(refusedAtDrain, fmt.Sprintf("00000000-0000-4000-a000-0000000001%02d: answered 404 in project CMP, which the reader sees", i))
	}
	setApartAtDrain := []setApartRead{{ID: "00000000-0000-4000-a000-000000000201", Answer: 410, Project: "CMP"}}
	for i := range 9 {
		setApartAtDrain = append(setApartAtDrain, setApartRead{ID: fmt.Sprintf("00000000-0000-4000-a000-0000000002%02d", 10+i), Answer: 404, Project: "SEED"})
	}
	writeStepJSON(t, filepath.Join(step, backgroundDrainFile), backgroundFile{Phase: backgroundPhaseDrain, Multiple: 10, At: writesStart,
		Drained: []backgroundDrained{{Loop: "outbox", How: "waits for the publisher", BoundSeconds: 120, WaitedSeconds: 12, OwedAtStart: 30},
			{Loop: "compaction sweep", How: "one read of each live owed document", BoundSeconds: 300, WaitedSeconds: 140, OwedAtStart: 40, Read: 40, ReadFailed: 12, Unread: 2,
				Refused: refusedAtDrain, OwedDeleted: &deletedAtDrain, OwedNoRow: &noRowAtDrain, SetApartCount: 12, SetApart: setApartAtDrain},
			{Loop: "search coverage counts", How: "a fold takes every delta row", BoundSeconds: 120, WaitedSeconds: 10, OwedAtStart: 2, Mark: &mark, WrittenDuring: &written}}})
	writeStepJSON(t, filepath.Join(step, backgroundHeldFile), loops(backgroundPhaseHeld, 10, 1600, 0))
	base := loops(backgroundPhaseStart, 1, 1650, 200)
	base.Prewindow = &backgroundPrewindow{Duration: "10m", LastWrite: writesEnd.Add(-time.Hour), Pods: []reportPrewindowPod{{Pod: "dispatch-c", Deployment: "dispatch", SecondsAfterLastWrite: 50}}}
	writeStepJSON(t, filepath.Join(step, backgroundBaseFile), base)
	start := loops(backgroundPhaseStart, 10, 16100, 2000)
	start.EmbeddingAtRaise = &backgroundEmbedding{Pending: 1700, Embedded: 20000}
	writes := filepath.Join(step, prewindowWritesDir)
	writeStepJSON(t, filepath.Join(writes, "meta.json"), metaFile{Step: "phase", WindowStart: writesStart, WindowEnd: writesEnd})
	writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{Mix: &mixRecord{Entries: []mixEntryRecord{
		{Name: "POST /api/v1/issues", Offered: 6000}, {Name: "PATCH /api/v1/issues/{key}", Offered: 3000},
	}}})
	writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{
		Source: "relay's access lines", Split: &webhookSplit{Source: "listener's identity lines", Lines: 4000},
		Hour: "peak", Copies: 10, Started: writesStart, Ended: writesEnd, LastSent: &lastSent, Deliveries: 120, Dropped: 30,
		LeftOut: []webhookLeft{{Event: "deployment_status", Deliveries: 14, Why: "no covered loop reads it"}},
		Sent:    []webhooksSent{{Event: "check_run", Action: "completed", Sent: 120, Answered: map[string]int{"200": 120}}},
	})
	return step, ws, &start
}

func prewindowProcs(ws time.Time) ([]dispatchProcess, windowSeries) {
	procs := []dispatchProcess{{Pod: "dispatch-a", Scrapes: []processScrape{
		{At: ws.Add(-10 * time.Second), Series: map[string]float64{outbox.OldestUnsentMetric: 600}},
		{At: ws.Add(15 * time.Second), Series: map[string]float64{outbox.OldestUnsentMetric: 60}},
		{At: ws.Add(30 * time.Second), Series: map[string]float64{outbox.OldestUnsentMetric: 10}},
	}}}
	window := windowSeries{Delta: map[string]float64{
		liveDeliveryBeforeStartMetric + `{path="bus"}`: 300, liveDeliveryBeforeStartMetric + `{path="socket"}`: 0,
		liveDeliveryMetric + `_count{path="bus"}`: 9000,
	}}
	return procs, window
}

// TestTheReportGivesThePrewindowPhasesCountsRateAndPodStops: the Background work section of a run
// whose phase ran gives M, T and the phase's rate from its writes, step 0's setup wait on the
// compaction debt, with the owed documents it set apart, those its reads set apart with their
// answers and projects, and the reads Dispatch refused, its target and the embedding queue at steps
// 0 and 5, the stub embedder's answer time, each loop's B, R, start and base with start over base,
// step 1's drains with a marked drain's mark and the compaction sweep's documents set apart and
// reads refused, each pod's stop after the phase's last write (the sender's, which came after the
// writes' arrivals ended), both senders' rates and sources, and the readings of events committed
// before the window.
func TestTheReportGivesThePrewindowPhasesCountsRateAndPodStops(t *testing.T) {
	t.Parallel()
	step, ws, start := prewindowStep(t)
	procs, window := prewindowProcs(ws)
	p, err := readStepPrewindow(step, procs, window, ws, ws.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.Writes != 9000 || p.WritesSeconds != 600 || p.WritesPerSecond != 15 {
		t.Errorf("the phase's writes are %d over %g s at %g a second, want 9,000 over 600 s at 15", p.Writes, p.WritesSeconds, p.WritesPerSecond)
	}
	var b strings.Builder
	sender := &webhooksSummary{Source: "relay's access lines", Hour: "peak", RateMultiple: 10, Deliveries: 1200,
		Sent: []webhooksSent{{Event: "workflow_run", Action: "completed", Sent: 1200, Answered: map[string]int{"200": 1199, "500": 1}}}}
	renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p, Webhooks: sender})
	got := b.String()
	for _, want := range []string{
		"Multiple 10. T 10m: step 3's writes ran 600 s, 9000 writes (every copy counted), 15.00 a second.",
		"Step 0's setup wait drained the work the copy or the setup left owed, on 3 api pods:",
		"- compaction sweep: 2270 documents owed at its start (2270 read through Dispatch, 1 refused), began draining after 125 s, 2110 left a minute later, 2.70 a second, 0 after 980 s of its 1808 s bound. " +
			"2 owed documents were set apart as deleted and 0 as having no document row, left to the hourly sweep. " +
			"1 owed documents were set apart by their reads, left to the hourly sweep: 00000000-0000-4000-a000-00000000000a (404 in project SEED, which the reader does not see). " +
			"Of its reads, 1 refused: 00000000-0000-4000-a000-000000000007: answered 503.",
		"- search coverage counts: 40 delta rows owed at its start, at or below id 4900, began draining after 0 s, 0 left a minute later, 4.00 a second, 0 after 10 s of its 120 s bound.",
		"search coverage counts drained the 2 rows at or below id 5150, the largest at step 1's start; 130 rows were written past it during step 1.",
		"| compaction sweep | 40 | 0 | 140 s | 300 s | one read of each live owed document |",
		"compaction sweep at step 1's start: 0 owed documents were set apart as deleted and 3 as having no document row, left to the hourly sweep.",
		"compaction sweep at step 1: 12 owed documents were set apart by their reads, left to the hourly sweep, the first 10: 00000000-0000-4000-a000-000000000201 (410 in project CMP: deleted), " +
			"00000000-0000-4000-a000-000000000210 (404 in project SEED, which the reader does not see),",
		"compaction sweep at step 1: of its reads, 12 refused, the first 10: 00000000-0000-4000-a000-000000000100: answered 404 in project CMP, which the reader sees, 00000000-0000-4000-a000-000000000101:",
		"Step 0 waited for the embedding queue to come down to 1500 pending rows. The stub embedder's answer time, as state.json records it: drawn from a sample, p50 0.21 s, p95 0.48 s, of 4000 answers on 2026-11-30, from Cloud Logging, Dispatch's embeddings calls.",
		"Embedding queue at step 0: 1500 pending, 20000 embedded.",
		"Embedding queue at step 5, before the raise: 1700 pending, 20000 embedded.",
		"Each loop's base is " + backgroundBaseFile + ", the start counts of the phase at multiple 1, counted after a phase of T 10m.",
		"| embedding queue | covered, re-marked | 1500 | 1600 | 16100 | — | 1650 | 9.76 |",
		"| outbox | covered, by the pre-window phase | 30 | 0 | 2000 | — | 200 | 10.00 |",
		"| outbox | 30 | 0 | 12 s | 120 s | waits for the publisher |",
		"| dispatch-a | dispatch | 2026-12-20T10:10:40Z | 35.0 |",
		"| dispatch-b | dispatch | 2026-12-20T10:11:15Z | 70.0 |",
		"Step 3's webhook sender (loadgen webhooks): 120 deliveries each delivery 10 times",
		"It dropped 30 deliveries at its cap of 256 in flight. It left out these events of the day's record: deployment_status (14 deliveries that day: no covered loop reads it).",
		"It dropped 0 deliveries at its cap of 256 in flight. It left out no event of the day's record.",
		"compaction sweep at step 1: 2 of its owed documents were not read by its bound.",
		"Rates: relay's access lines",
		"Split by event and action: listener's identity lines",
		"The window's webhook sender (loadgen webhooks): 1200 deliveries at 10 times the day's rate",
		"| workflow_run | completed | 1200 | 200 1199, 500 1 |",
		"1 oldest-unsent readings of the window, the largest 60 s, name an event committed before it, the last at 2026-12-20T10:20:15Z.",
		"Live deliveries of events committed before the process that delivered them started (" + liveDeliveryBeforeStartMetric + " over the window): 300 on the bus path, 0 on the socket path. The live delivery measure holds them too, each timed from its event's created_at.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the Background work section lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "set apart as deleted"); n != 2 {
		t.Errorf("the Background work section sets owed documents apart %d times, want twice, the compaction sweep's at steps 0 and 1:\n%s", n, got)
	}
	if n := strings.Count(got, "set apart by their reads"); n != 2 {
		t.Errorf("the Background work section gives the documents set apart by their reads %d times, want twice, the compaction sweep's at steps 0 and 1:\n%s", n, got)
	}
}

// TestTheReportSaysWhatTheSetupWaitSetApartAndWhetherTheSweepRan: a setup wait that owed no live
// document gives the owed documents it set apart; and the Background work section says how many
// passes the server's compaction sweep ran in the window, with each pass's counts or its error, that
// it ran none, or why that is unmeasured.
func TestTheReportSaysWhatTheSetupWaitSetApartAndWhetherTheSweepRan(t *testing.T) {
	t.Parallel()
	deleted, noRow := int64(1), int64(0)
	var b strings.Builder
	renderSetupMarkdown(&b, &backgroundSetup{APIPods: 2, Drained: []backgroundDebt{{Loop: "compaction sweep", Unit: "documents", OwedDeleted: &deleted, OwedNoRow: &noRow}}})
	if want := "- compaction sweep: 0 documents owed at its start. 1 owed documents were set apart as deleted and 0 as having no document row, left to the hourly sweep.\n"; !strings.Contains(b.String(), want) {
		t.Errorf("the setup wait lacks %q:\n%s", want, b.String())
	}

	at := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	start := &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, At: at}
	for _, c := range []struct {
		sweep *compactionSweepReading
		want  string
	}{
		{&compactionSweepReading{Passes: []compactionSweepPass{
			{At: at, Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, Forgotten: 1},
			{At: at.Add(time.Hour), Error: "list the documents to compact: timeout"},
		}}, "The server's compaction sweep ran 2 passes in the window: at 2026-12-20T10:30:00Z, 3 compacted of 5 candidates (40 rows deleted, 1 left to the queue, 1 forgotten); at 2026-12-20T11:30:00Z, failed: list the documents to compact: timeout.\n"},
		{&compactionSweepReading{Passes: []compactionSweepPass{{At: at, Candidates: 2, Compacted: 2, RowsDeleted: 9}}},
			"The server's compaction sweep ran 1 pass in the window: at 2026-12-20T10:30:00Z, 2 compacted of 2 candidates (9 rows deleted, 0 left to the queue, 0 forgotten).\n"},
		{&compactionSweepReading{}, "The server's compaction sweep ran no pass in the window.\n"},
		{&compactionSweepReading{Unmeasured: "the step holds no final-metrics-<pod>.log"},
			"The server's compaction sweep in the window: unmeasured, since the step holds no final-metrics-<pod>.log.\n"},
		{nil, "The server's compaction sweep in the window: unmeasured, since the judge's input holds no reading of the Dispatch pods' logs for it.\n"},
	} {
		var b strings.Builder
		renderBackgroundMarkdown(&b, reportBackground{Start: start, CompactionSweep: c.sweep})
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("the section lacks %q:\n%s", c.want, b.String())
		}
	}
}

// TestTheReportGivesALoopTheSetupWaitSkippedWithItsReason: a setup wait in the legacy CI lane mode
// gives the CI intake as not drained, with its reason, never as owing 0; where nothing else owed,
// it found no loop owing work, and where a loop owed, it drained that loop's work.
func TestTheReportGivesALoopTheSetupWaitSkippedWithItsReason(t *testing.T) {
	t.Parallel()
	intake := loopDef(t, "CI intake")
	skipped := backgroundDebt{Loop: intake.name, Unit: intake.unit, Skipped: intake.lane.why}
	notDrained := "- CI intake: not drained: " + intake.lane.why + ".\n"
	var b strings.Builder
	renderSetupMarkdown(&b, &backgroundSetup{APIPods: 2, Drained: []backgroundDebt{skipped}})
	got := b.String()
	for _, want := range []string{"Step 0's setup wait found no loop the pre-window phase feeds owing work.\n", notDrained} {
		if !strings.Contains(got, want) {
			t.Errorf("a legacy-mode setup wait that owed nothing else lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "owed at its start") || strings.Contains(got, "drained the work") {
		t.Errorf("a legacy-mode setup wait that owed nothing else gives the skipped CI intake as owing or drained:\n%s", got)
	}

	b.Reset()
	renderSetupMarkdown(&b, &backgroundSetup{APIPods: 2, Drained: []backgroundDebt{skipped,
		{Loop: "outbox publisher", Unit: "events", OwedAtStart: 2, DrainStartSeconds: 95, RatePerSecond: 0.4, BoundSeconds: 120, WaitedSeconds: 100}}})
	got = b.String()
	for _, want := range []string{"Step 0's setup wait drained the work the copy or the setup left owed, on 2 api pods:\n", notDrained, "- outbox publisher: 2 events owed at its start"} {
		if !strings.Contains(got, want) {
			t.Errorf("a legacy-mode setup wait that drained the outbox lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "CI intake: 0 messages owed") || strings.Contains(got, "found no loop") {
		t.Errorf("a legacy-mode setup wait that drained the outbox gives the skipped CI intake as owing 0, or says it found no loop owing work:\n%s", got)
	}
}

// TestThePrewindowTablesGiveAnInactiveLoopAsInactiveWithItsReason: a loop the run's CI lane mode
// stops, which loadgen background writes inactive and with no class, is given in the pre-window
// table as inactive, at each count it is inactive in, with no start over base even beside a base
// that counted it, and with its reason under the table; step 1's drains give it as not drained,
// with its reason; and a loop the mode runs keeps its class, counts and drain.
func TestThePrewindowTablesGiveAnInactiveLoopAsInactiveWithItsReason(t *testing.T) {
	t.Parallel()
	intake := loopDef(t, "CI intake")
	why := intake.lane.why
	loops := func(outbox int64) *backgroundFile {
		return &backgroundFile{Multiple: 1, Loops: []backgroundLoop{
			{Loop: intake.name, Unit: intake.unit, Inactive: why, How: "inactive: " + why},
			{Loop: "outbox", Owed: outbox, Unit: "events", Class: classPhase.String()},
		}}
	}
	base := &backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Loops: []backgroundLoop{
		{Loop: intake.name, Owed: 50, Unit: intake.unit, Class: classPhase.String()},
		{Loop: "outbox", Owed: 200, Unit: "events", Class: classPhase.String()},
	}}
	p := &reportPrewindow{Multiple: 1, Before: loops(30), Held: loops(0), Base: base,
		Drain: &backgroundFile{Phase: backgroundPhaseDrain, Drained: []backgroundDrained{
			{Loop: intake.name, How: intake.drain.how, BoundSeconds: 300, Skipped: why},
			{Loop: "outbox", How: "waits for the publisher", BoundSeconds: 120, WaitedSeconds: 12, OwedAtStart: 30},
		}}}
	var b strings.Builder
	renderBackgroundMarkdown(&b, reportBackground{Start: loops(200), End: loops(0), Prewindow: p})
	got := b.String()
	for _, want := range []string{
		"| CI intake | inactive | inactive | inactive | inactive | inactive | 50 | — |\n",
		"\nCI intake is inactive where a count says so: neither covered nor drained, since " + why + ".\n",
		"| CI intake | — | — | — | — | not drained: " + why + " |\n",
		"| outbox | covered, by the pre-window phase | 30 | 0 | 200 | 0 | 200 | 1.00 |\n",
		"| outbox | 30 | 0 | 12 s | 120 s | waits for the publisher |\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the pre-window tables lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "| CI intake | covered") || strings.Contains(got, "| CI intake | 0 |") {
		t.Errorf("the pre-window tables give the inactive CI intake as covered or drained:\n%s", got)
	}
}

// TestARunAtMultipleOneIsItsOwnBase: with no base file, a phase at multiple 1 takes its own start
// counts as each loop's base, and one above 1 says it has none rather than dividing by its own.
func TestARunAtMultipleOneIsItsOwnBase(t *testing.T) {
	t.Parallel()
	_, ws, start := prewindowStep(t)
	for _, c := range []struct {
		multiple int
		want     string
	}{
		{1, "| outbox | covered, by the pre-window phase | 30 | 0 | 2000 | — | 2000 | 1.00 |"},
		{10, "| outbox | covered, by the pre-window phase | 30 | 0 | 2000 | — | — | — |"},
	} {
		before := &backgroundFile{Loops: []backgroundLoop{{Loop: embeddingQueueLoop, Owed: 1500, Class: classReMark.String()}, {Loop: "outbox", Owed: 30, Class: classPhase.String()}}}
		p := &reportPrewindow{Multiple: c.multiple, Before: before, Held: &backgroundFile{Loops: []backgroundLoop{{Loop: "outbox"}}}, LastWrite: ws}
		var b strings.Builder
		renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p})
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("at multiple %d the section lacks %q:\n%s", c.multiple, c.want, b.String())
		}
	}
}

// TestThePhaseGivesTheStubEmbeddersAnswerTimeAsStateJSONRecordsIt: phase.json carries state.json's
// record of the stub embedder, and the report gives a fallback's latency and reason from it, or
// says the run's state.json held none.
func TestThePhaseGivesTheStubEmbeddersAnswerTimeAsStateJSONRecordsIt(t *testing.T) {
	t.Parallel()
	fallback := &standIn{AnswerTime: standInFallback, Latency: "300ms", Why: "production's log holds no embeddings call of the day"}
	for _, c := range []struct {
		stub *standIn
		want string
	}{
		{fallback, "The stub embedder's answer time, as state.json records it: the fallback, 300ms (production's log holds no embeddings call of the day)."},
		{nil, "The run's state.json held no record of the stub embedder's answer time."},
	} {
		step, ws, start := prewindowStep(t)
		writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500, StubEmbed: c.stub})
		p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p})
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("the section lacks %q:\n%s", c.want, b.String())
		}
	}
}

// TestTheReportSaysWhenTheWindowHoldsNoWholeCountOfThoseDeliveries: a window some process of which
// is not whole gives no count of the deliveries of events committed before its process started,
// and says why.
func TestTheReportSaysWhenTheWindowHoldsNoWholeCountOfThoseDeliveries(t *testing.T) {
	t.Parallel()
	step, ws, start := prewindowStep(t)
	procs, _ := prewindowProcs(ws)
	window := windowSeries{Delta: map[string]float64{}, Unmeasured: true, Reason: "a process at 10.0.0.1 had no scrape"}
	p, err := readStepPrewindow(step, procs, window, ws, ws.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p})
	want := "Live deliveries of events committed before the process that delivered them started: unmeasured, since a process at 10.0.0.1 had no scrape."
	if !strings.Contains(b.String(), want) || strings.Contains(b.String(), "on the bus path") {
		t.Errorf("the section lacks %q, or gives a count:\n%s", want, b.String())
	}
}

// TestThePrewindowReaderRefusesAnIncompletePhase: a step whose phase.json is there refuses, by name,
// a missing count of step 2, a base counted at a multiple other than 1, a pod with no time it was
// found gone, and a stub embedder's record that states no answer time a run applied.
func TestThePrewindowReaderRefusesAnIncompletePhase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, step string)
		want  string
	}{
		{"no held count", func(t *testing.T, step string) { _ = os.Remove(filepath.Join(step, backgroundHeldFile)) }, "the step holds no " + backgroundHeldFile},
		{"base above multiple 1", func(t *testing.T, step string) {
			writeStepJSON(t, filepath.Join(step, backgroundBaseFile), backgroundFile{Phase: backgroundPhaseStart, Multiple: 10})
		}, "a loop's base is its start count at multiple 1"},
		{"pod never gone", func(t *testing.T, step string) {
			writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Pods: []prewindowPod{{Pod: "dispatch-a"}}})
		}, "records the pod dispatch-a with no time it was found gone"},
		{"stub embedder of no answer time", func(t *testing.T, step string) {
			writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, StubEmbed: &standIn{AnswerTime: "guess"}})
		}, `the stub embedder's record has the answer time "guess"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, _ := prewindowStep(t)
			c.spoil(t, step)
			_, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("readStepPrewindow = %v, want an error naming %q", err, c.want)
			}
		})
	}
}

func TestThePhasesLastWriteIsTheLatestSendOfItsWriters(t *testing.T) {
	t.Parallel()
	writesStart := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	plannedEnd := writesStart.Add(10*time.Minute + 600*time.Millisecond)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	withLastSent := func(t *testing.T, path string, v any, at time.Time) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) == summaryFileName {
			m["requests"].(map[string]any)["last_sent"] = stamp(at)
		} else {
			m["last_sent"] = stamp(at)
		}
		writeStepJSON(t, path, m)
	}
	for _, c := range []struct {
		latest              string
		run, merges, sender time.Duration
	}{
		{"the run", 0, -2 * time.Second, -time.Second},
		{"the merges driver", -time.Second, 0, -2 * time.Second},
		{"the webhook sender", -2 * time.Second, -time.Second, 0},
	} {
		t.Run(c.latest, func(t *testing.T) {
			step, ws, start := prewindowStep(t)
			last := writesStart.Add(10 * time.Minute)
			writes := filepath.Join(step, prewindowWritesDir)
			writeStepJSON(t, filepath.Join(writes, "meta.json"), metaFile{Step: "phase", WindowStart: writesStart, WindowEnd: plannedEnd})
			withLastSent(t, filepath.Join(writes, summaryFileName), summary{Mix: &mixRecord{Entries: []mixEntryRecord{{Name: "POST /api/v1/issues", Offered: 6000}}}}, last.Add(c.run))
			withLastSent(t, filepath.Join(writes, mergesFile), mergesRecord{PerDay: 100, Merges: 3, Copies: 10}, last.Add(c.merges))
			withLastSent(t, filepath.Join(writes, webhooksFile), webhooksSummary{Hour: "peak", Copies: 10, Started: writesStart, Ended: plannedEnd, Deliveries: 30}, last.Add(c.sender))
			gone := last.Add(120*time.Second + 400*time.Millisecond)
			writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500,
				Pods: []prewindowPod{{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: last.Add(30 * time.Second), GoneAt: gone}}})
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if !p.LastWrite.Equal(last) {
				t.Errorf("the phase's last write is %s, want %s, %s's last send", stamp(p.LastWrite), stamp(last), c.latest)
			}
			id := "background.pod.dispatch-a.stop_after_last_write"
			var judged *measure
			for _, m := range prewindowMeasures(reportBackground{Start: start, Prewindow: p}) {
				if m.ID == id {
					judged = &m
				}
			}
			switch {
			case judged == nil:
				t.Errorf("the phase is judged by no %s line", id)
			case judged.State != measureFail:
				t.Errorf("a pod found gone at %s, 120.4 s after the last send at %s, judges %s %s (%s)", stamp(gone), stamp(last), id, judged.State, judged.Reason)
			}
		})
	}

	step, ws, _ := prewindowStep(t)
	writes := filepath.Join(step, prewindowWritesDir)
	writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{Hour: "peak", Copies: 10, Started: writesStart, Ended: plannedEnd})
	if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "record no send") {
		t.Errorf("a phase none of whose writers records a send read with %v, want a refusal saying its writes record no send", err)
	}
}

// The phase's rooms come from the open-documents drive's report, which step 4 leaves as
// phase-rooms.json: the report names how many rooms the drive held by the reading's sizes and how
// many from the copy's documents that hold a mention or an ask block, each with their sizes, the
// sockets, when every socket had synced, and how many rooms and sockets were connected as step 4
// stopped the api and rooms pods (phase.json's first scaled_at); a phase with no such file says its
// rooms are unrecorded, and a document of another pick, or a drive whose sockets never all synced,
// is refused, naming it.
func TestTheReportNamesThePhasesRoomsByHowEachWasPicked(t *testing.T) {
	t.Parallel()
	step, ws, start := prewindowStep(t)
	read := func() (*reportPrewindow, error) {
		t.Helper()
		return readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(10*time.Minute))
	}
	render := func() string {
		t.Helper()
		p, err := read()
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p})
		return b.String()
	}
	if got := render(); !strings.Contains(got, "Rooms: the step holds no phase-rooms.json, so the rooms the phase held are unrecorded.") {
		t.Errorf("a phase with no rooms file renders\n%s\nwant it to say its rooms are unrecorded", got)
	}
	size := func(n int64) *int64 { return &n }
	holding := "2026-12-20T09:59:30.000000Z"
	drive := openDocsReport{Multiple: 10, HoldingAt: &holding, Documents: []openDocsReportDocument{
		{ID: "a", StoredBytes: size(1000), Sockets: 1, Pick: openDocsPickSize},
		{ID: "b", StoredBytes: size(52000), Sockets: 2, Pick: openDocsPickSize},
		{ID: "c", StoredBytes: size(300), Sockets: 1, Pick: openDocsPickFallback},
	}, Sockets: []openDocsReportSocket{
		{Doc: "a", Caller: "opendocs-0-0", Opened: "2026-12-20T09:59:10.000000Z", Closed: "2026-12-20T10:10:25.000000Z"},
		{Doc: "b", Caller: "opendocs-1-0", Opened: "2026-12-20T09:59:10.000000Z", Closed: "2026-12-20T10:05:00.000000Z"},
		{Doc: "b", Caller: "opendocs-1-0", Opened: "2026-12-20T10:05:05.000000Z", Closed: "2026-12-20T10:10:21.000000Z"},
		{Doc: "b", Caller: "opendocs-1-1", Opened: "2026-12-20T09:59:10.000000Z", Closed: "2026-12-20T10:09:00.000000Z"},
		{Doc: "c", Caller: "opendocs-2-0", Opened: "2026-12-20T10:10:21.000000Z", Closed: ""},
		{Doc: "c", Caller: "opendocs-2-0", Opened: "2026-12-20T09:59:10.000000Z", Closed: "2026-12-20T10:10:19.000000Z"},
	}}
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	want := "Rooms: loadgen open-docs held the reading's documents 10 times, " +
		"2 by the reading's sizes (1000 to 52000 bytes, 53000 in all) and 1 from the copy's documents that hold a mention or an ask block, " +
		"whatever their size (300 to 300 bytes, 300 in all), with 4 sockets, every one synced at 2026-12-20T09:59:30.000000Z; " +
		"as step 4 stopped the api and rooms pods, at 2026-12-20T10:10:20Z, 2 of the 3 rooms and 2 of the 4 sockets were connected."
	if got := render(); !strings.Contains(got, want) {
		t.Errorf("the phase's rooms render\n%s\nwant\n%s", got, want)
	}
	drive.HoldingAt = nil
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "whose sockets never all synced (holding_at null)") {
		t.Errorf("a rooms file of a drive whose sockets never all synced read with %v, want a refusal naming it", err)
	}
	drive.HoldingAt = &holding
	drive.Documents = append(drive.Documents, openDocsReportDocument{ID: "d", StoredBytes: size(10), Sockets: 1, Pick: openDocsPickSeed})
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	if _, err := read(); err == nil || !strings.Contains(err.Error(), `document d picked "seed"`) {
		t.Errorf("a rooms file holding a seeded document read with %v, want a refusal naming it", err)
	}
}

// The phase's rooms are counted at step 4's first scale of an api and rooms Deployment, the
// earliest scaled_at of phase.json's pods: a socket that closed after it, though before a later
// Deployment's scale, was connected at the stop, and one that closed before it was not. A rooms
// file beside a phase.json that records no pod's stop is refused, naming it.
func TestThePhasesRoomsAreCountedAtItsFirstStop(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	first := time.Date(2026, 12, 20, 10, 10, 20, 0, time.UTC)
	stamp := func(d time.Duration) string { return first.Add(d).Format(time.RFC3339Nano) }
	holding := stamp(-time.Minute)
	size := int64(1000)
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), openDocsReport{Multiple: 10, HoldingAt: &holding, Documents: []openDocsReportDocument{
		{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize},
		{ID: "b", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize},
	}, Sockets: []openDocsReportSocket{
		{Doc: "a", Caller: "opendocs-0-0", Opened: stamp(-2 * time.Minute), Closed: stamp(400 * time.Millisecond)},
		{Doc: "b", Caller: "opendocs-1-0", Opened: stamp(-2 * time.Minute), Closed: stamp(-300 * time.Millisecond)},
	}})
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500, Pods: []prewindowPod{
		{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: first.Add(time.Second), GoneAt: first.Add(30 * time.Second)},
		{Pod: "dispatch-b", Deployment: "dispatch-rooms", ScaledAt: first, GoneAt: first.Add(40 * time.Second)},
	}})
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if r := p.Rooms; r == nil || !r.StoppedAt.Equal(first) || r.SocketsAtStop != 1 || r.RoomsAtStop != 1 {
		t.Errorf("the rooms are %+v, want counted at the first scale, %s, with the socket that closed 0.4 s after it connected and the one that closed 0.3 s before it not", r, stamp(0))
	}

	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500})
	if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "records no stop of the api and rooms pods") {
		t.Errorf("a rooms file beside a phase.json of no pod's stop read with %v, want a refusal saying it records no stop", err)
	}
}
