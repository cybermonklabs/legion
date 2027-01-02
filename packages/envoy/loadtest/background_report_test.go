package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	requestLast := writesEnd.Add(-time.Second)
	ws := writesEnd.Add(10 * time.Minute)
	stub := prewindowStubEmbed
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{
		Multiple: 10, Duration: "10m", EmbedPending: 1500, EmbedFloor: 0, EmbedFloorWhy: "a seed copy, embedded before the copy", StubEmbed: &stub,
		Cutoff: writesEnd.Add(20 * time.Second),
		Clock:  phaseCoordinatorClock{Source: "fixture coordinator"},
		Pods: []prewindowPod{
			{Pod: "dispatch-a", UID: "old-a", Deployment: "dispatch", ScaledAt: writesEnd.Add(20 * time.Second), LastPresentAt: writesEnd.Add(40 * time.Second), GoneAt: writesEnd.Add(40 * time.Second)},
			{Pod: "dispatch-b", UID: "old-b", Deployment: "dispatch", ScaledAt: writesEnd.Add(20 * time.Second), LastPresentAt: writesEnd.Add(75 * time.Second), GoneAt: writesEnd.Add(75 * time.Second)},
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
		{Loop: "search upkeep", Unit: "marks", OwedAtStart: 40, Mark: &setupMark, AfterMinute: 0, RatePerSecond: 4, BoundSeconds: 120, WaitedSeconds: 10},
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
			{Loop: "search upkeep", How: "the worker applies every mark", BoundSeconds: 120, WaitedSeconds: 10, OwedAtStart: 2, Mark: &mark, WrittenDuring: &written}}})
	writeStepJSON(t, filepath.Join(step, backgroundHeldFile), loops(backgroundPhaseHeld, 10, 1600, 0))
	base := loops(backgroundPhaseStart, 1, 1650, 200)
	base.Prewindow = &backgroundPrewindow{Duration: "10m", LastWrite: writesEnd.Add(-time.Hour), Pods: []reportPrewindowPod{{Pod: "dispatch-c", Deployment: "dispatch"}}}
	writeStepJSON(t, filepath.Join(step, backgroundBaseFile), base)
	start := loops(backgroundPhaseStart, 10, 16100, 2000)
	start.EmbeddingAtRaise = &backgroundEmbedding{Pending: 1700, Embedded: 20000}
	writes := filepath.Join(step, prewindowWritesDir)
	writeStepJSON(t, filepath.Join(writes, "meta.json"), metaFile{Step: "phase", WindowStart: writesStart, WindowEnd: writesEnd})
	writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{Mix: &mixRecord{Entries: []mixEntryRecord{
		{Name: "POST /api/v1/issues", Offered: 6000, Sent: 6000}, {Name: "PATCH /api/v1/issues/{key}", Offered: 3000, Sent: 3000},
	}}, Requests: requestsSummary{LastSent: &requestLast}})
	writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{
		Source: "relay's access lines", Split: &webhookSplit{Source: "listener's identity lines", Lines: 4000},
		Hour: "peak", Copies: 10, Started: writesStart, Ended: writesEnd, LastSent: &lastSent, Attempts: 120, Deliveries: 120, Acked: 120, Dropped: 30,
		LeftOut: []webhookLeft{{Event: "deployment_status", Deliveries: 14, Why: "no covered loop reads it"}},
		Sent:    []webhooksSent{{Event: "check_run", Action: "completed", Attempts: 120, Sent: 120, Acked: 120, Answered: map[string]int{"200": 120}}},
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

func TestTheReportGivesThePrewindowPhasesCountsRateAndPodStops(t *testing.T) {
	t.Parallel()
	step, ws, start := prewindowStep(t)
	procs, window := prewindowProcs(ws)
	p, err := readStepPrewindow(step, procs, window, ws, ws.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.Offered != 9000 || p.Sent != 9000 || p.WritesSeconds != 600 || p.OfferedPerSecond != 15 || p.SentPerSecond != 15 {
		t.Errorf("the phase's traffic is %d offered and %d sent over %g s at %g offered and %g sent a second, want 9,000 of each over 600 s at 15", p.Offered, p.Sent, p.WritesSeconds, p.OfferedPerSecond, p.SentPerSecond)
	}
	var b strings.Builder
	sender := &webhooksSummary{Source: "relay's access lines", Hour: "peak", Peak: &webhooksPeak{Hour: "16", Deliveries: 226_619}, RateMultiple: 10, Share: 0.5, Copies: 1, Attempts: 1200, Deliveries: 1200, Acked: 1199,
		Sent: []webhooksSent{{Event: "workflow_run", Action: "completed", Attempts: 1200, Sent: 1200, Acked: 1199, Answered: map[string]int{"200": 1199, "500": 1}}}}
	renderBackgroundMarkdown(&b, reportBackground{Start: start, Prewindow: p, Webhooks: sender})
	got := b.String()
	for _, want := range []string{
		"Multiple 10. T 10m: step 3's replay ran 600 s, 9000 offers (every copy counted), 15.00 offered a second; 9000 transport-confirmed sends, 15.00 sent a second.",
		"Step 0's setup wait drained the work the copy or the setup left owed, on 3 api pods:",
		"- compaction sweep: 2270 documents owed at its start (2270 read through Dispatch, 1 refused), began draining after 125 s, 2110 left a minute later, 2.70 a second, 0 after 980 s of its 1808 s bound. " +
			"2 owed documents were set apart as deleted and 0 as having no document row, left to the hourly sweep. " +
			"1 owed documents were set apart by their reads, left to the hourly sweep: 00000000-0000-4000-a000-00000000000a (404 in project SEED, which the reader does not see). " +
			"Of its reads, 1 refused: 00000000-0000-4000-a000-000000000007: answered 503.",
		"- search upkeep: 40 marks owed at its start, at or below id 4900, began draining after 0 s, 0 left a minute later, 4.00 a second, 0 after 10 s of its 120 s bound.",
		"search upkeep drained the 2 rows at or below id 5150, the largest at step 1's start; 130 rows were written past it during step 1.",
		"| compaction sweep | 40 | 0 | 140 s | 300 s | one read of each live owed document |",
		"compaction sweep at step 1's start: 0 owed documents were set apart as deleted and 3 as having no document row, left to the hourly sweep.",
		"compaction sweep at step 1: 12 owed documents were set apart by their reads, left to the hourly sweep, the first 10: 00000000-0000-4000-a000-000000000201 (410 in project CMP: deleted), " +
			"00000000-0000-4000-a000-000000000210 (404 in project SEED, which the reader does not see),",
		"compaction sweep at step 1: of its reads, 12 refused, the first 10: 00000000-0000-4000-a000-000000000100: answered 404 in project CMP, which the reader sees, 00000000-0000-4000-a000-000000000101:",
		"Step 0 waited for the embedding queue to come down to 1500 pending rows; floor 0: a seed copy, embedded before the copy. The stub embedder's answer time, as state.json records it: drawn from a sample, p50 0.21 s, p95 0.48 s, of 4000 answers on 2026-11-30, from Cloud Logging, Dispatch's embeddings calls.",
		"Embedding queue at step 0: 1500 pending, 20000 embedded.",
		"Embedding queue at step 5, before the raise: 1700 pending, 20000 embedded.",
		"Each loop's base is " + backgroundBaseFile + ", the start counts of the phase at multiple 1, counted after a phase of T 10m.",
		"| embedding queue | covered, re-marked | 1500 | 1600 | 16100 | — | 1650 | 9.76 |",
		"| outbox | covered, by the pre-window phase | 30 | 0 | 2000 | — | 200 | 10.00 |",
		"| outbox | 30 | 0 | 12 s | 120 s | waits for the publisher |",
		"| dispatch-a | old-a | dispatch | 2026-12-20T10:10:20Z | 2026-12-20T10:10:40Z | 2026-12-20T10:10:40Z | unmeasured:",
		"| dispatch-b | old-b | dispatch | 2026-12-20T10:10:20Z | 2026-12-20T10:11:15Z | 2026-12-20T10:11:15Z | unmeasured:",
		"Step 3's webhook sender (loadgen webhooks): 120 attempts, 120 complete delivery writes, 120 acknowledgements each delivery 10 times",
		"It dropped 30 deliveries at its cap of 256 in flight. It left out these events of the day's record: deployment_status (14 deliveries that day: no covered loop reads it).",
		"It dropped 0 deliveries at its cap of 256 in flight. It left out no event of the day's record.",
		"compaction sweep at step 1: 2 of its owed documents were not read by its bound.",
		"Rates: relay's access lines",
		"Split by event and action: listener's identity lines",
		"The window's webhook sender (loadgen webhooks): 1200 attempts, 1200 complete delivery writes, 1199 acknowledgements at 10 times the day's rate and a share of 0.5 of that, " +
			"hour peak (16 UTC, 226619 deliveries, shared among the events by the whole day's counts), from ",
		"| workflow_run | completed | 1200 | 1200 | 1199 | 200 1199, 500 1 |",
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
			{At: at, Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, LeftToOwner: 2, Forgotten: 1},
			{At: at.Add(time.Hour), Error: "list the documents to compact: timeout"},
		}}, "The server's compaction sweep ran 2 passes in the window: at 2026-12-20T10:30:00Z, 3 compacted of 5 candidates (40 rows deleted, 1 left to the queue, 2 left to their owner, 1 forgotten); at 2026-12-20T11:30:00Z, failed: list the documents to compact: timeout.\n"},
		{&compactionSweepReading{Passes: []compactionSweepPass{{At: at, Candidates: 2, Compacted: 2, RowsDeleted: 9}}},
			"The server's compaction sweep ran 1 pass in the window: at 2026-12-20T10:30:00Z, 2 compacted of 2 candidates (9 rows deleted, 0 left to the queue, 0 left to their owner, 0 forgotten).\n"},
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

	start.SearchUpkeep = &backgroundUpkeep{Marking: true, ActivatedAt: new(at.Add(-time.Hour)), Marks: 12, EmbeddingQueue: 340}
	for end, want := range map[*backgroundFile]string{
		{Phase: backgroundPhaseEnd, At: at.Add(time.Hour), SearchUpkeep: &backgroundUpkeep{Marks: 7}}: "it does not mark, its first count has not ended, search_upkeep_marks holds 7 rows and embedding_queue 0",
		{Phase: backgroundPhaseEnd, At: at.Add(time.Hour)}:                                            "not recorded",
	} {
		var b strings.Builder
		renderBackgroundMarkdown(&b, reportBackground{Start: start, End: end})
		want = "The search upkeep at the window's start: it marks, its first count ended at 2026-12-20T09:30:00Z, search_upkeep_marks holds 12 rows and embedding_queue 340. At its end: " + want + ".\n"
		if !strings.Contains(b.String(), want) {
			t.Errorf("the section lacks %q:\n%s", want, b.String())
		}
	}
}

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

func TestThePhaseGivesTheStubEmbeddersAnswerTimeAsStateJSONRecordsIt(t *testing.T) {
	t.Parallel()
	fallback := &standIn{AnswerTime: standInFallback, Latency: "300ms", Why: "production's log holds no embeddings call of the day"}
	drawn := *fallback
	drawn.Latency, drawn.QueryDelays = "1ms", &standInQueryDelays{SHA256: "95b3", Lines: 1000}
	for _, c := range []struct {
		stub *standIn
		want string
	}{
		{&drawn, "the fallback, 1ms and a draw for each query call from the file of 1000 lines of SHA-256 95b3 (production's log holds no embeddings call of the day)."},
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
	withLastSent := func(t *testing.T, writes string, last time.Time, run, merges, sender time.Duration) {
		t.Helper()
		runAt, mergeAt, senderAt := last.Add(run), last.Add(merges), last.Add(sender)
		writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{
			Parts: []string{partMerges, partWebhooks}, Requests: requestsSummary{LastSent: &runAt,
				PhaseReceipts: &phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{phaseReportReceipt("replay", "dispatch-a", runAt)}}},
			Mix: &mixRecord{Entries: []mixEntryRecord{{Name: "POST /api/v1/issues", Offered: 6000, Sent: 6000}}},
		})
		writeStepJSON(t, filepath.Join(writes, mergesFile), mergesRecord{PerDay: 100, Merges: 3, Copies: 10, Acked: 3, LastSent: &mergeAt,
			PhaseReceipts: &phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{phaseReportReceipt("merges", "dispatch-a", mergeAt)}}})
		writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{
			Hour: "peak", Copies: 10, Started: writesStart, Ended: plannedEnd, Deliveries: 30, LastSent: &senderAt,
			Sent:          []webhooksSent{{Event: "push", Sent: 30, Answered: map[string]int{"200": 30}}},
			PhaseReceipts: &phaseReceiptLedger{Domain: "webhooks", Attempts: []phaseReceipt{phaseReportReceipt("webhooks", "dispatch-a", senderAt)}},
		})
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
			withLastSent(t, writes, last, c.run, c.merges, c.sender)
			gone := last.Add(120*time.Second + 400*time.Millisecond)
			writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500,
				Cutoff: last.Add(30 * time.Second),
				Clock:  phaseCoordinatorClock{Source: "fixture coordinator"},
				ReceiptProbes: map[string]phaseProbeDomain{
					"run":      phaseReportProbe(last.Add(c.run), last.Add(c.merges)),
					"webhooks": phaseReportProbe(last.Add(c.sender)),
					"rooms":    phaseReportProbe(last.Add(-time.Minute)),
				},
				Pods: []prewindowPod{{Pod: "dispatch-a", UID: "old-a", Deployment: "dispatch", ScaledAt: last.Add(30 * time.Second), LastPresentAt: gone, GoneAt: gone}}})
			holding := last.Add(-time.Minute).Format(time.RFC3339Nano)
			writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), openDocsReport{HoldingAt: &holding,
				PhaseReceipts: &phaseReceiptLedger{Domain: "rooms", Attempts: []phaseReceipt{phaseReportReceipt("rooms", "dispatch-a", last.Add(-time.Minute))}}})
			writePhaseLegionFixture(t, step, last.Add(-2*time.Minute))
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
	writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{})
	writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{Hour: "peak", Copies: 10, Started: writesStart, Ended: plannedEnd})
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StopClocks.Actual.Unknown) == 0 || len(p.StopClocks.Cutoff.Unknown) == 0 {
		t.Errorf("a phase with no observed send holds clocks %+v, want both unknown", p.StopClocks)
	}
	if code, ids := reportExit(prewindowMeasures(reportBackground{Prewindow: p})); code == exitAllPass {
		t.Errorf("a phase with no observed send exits %d naming %v, want no pass", code, ids)
	}
}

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
	writePhaseRoomFixture(t, step, drive)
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
	if err := os.Remove(filepath.Join(step, prewindowRoomsFile)); err != nil {
		t.Fatal(err)
	}
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500})
	if got := render(); !strings.Contains(got, "The phase ran no step 4") || strings.Contains(got, "Rooms:") || strings.Contains(got, "Step 4's") {
		t.Errorf("a phase.json with no cutoff and no pod renders\n%s\nwant it to say the phase ran no step 4, with no rooms or step 4 cutoff", got)
	}
}

func TestThePhasesRoomsAreCountedAtItsFirstStop(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	first := time.Date(2026, 12, 20, 10, 10, 20, 0, time.UTC)
	stamp := func(d time.Duration) string { return first.Add(d).Format(time.RFC3339Nano) }
	holding := stamp(-time.Minute)
	size := int64(1000)
	writePhaseRoomFixture(t, step, openDocsReport{Multiple: 10, HoldingAt: &holding, Documents: []openDocsReportDocument{
		{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize},
		{ID: "b", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize},
	}, Sockets: []openDocsReportSocket{
		{Doc: "a", Caller: "opendocs-0-0", Opened: stamp(-2 * time.Minute), Closed: stamp(400 * time.Millisecond)},
		{Doc: "b", Caller: "opendocs-1-0", Opened: stamp(-2 * time.Minute), Closed: stamp(-300 * time.Millisecond)},
	}})
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", EmbedPending: 1500, Pods: []prewindowPod{
		{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: first.Add(time.Second), LastPresentAt: first.Add(30 * time.Second), GoneAt: first.Add(30 * time.Second)},
		{Pod: "dispatch-b", Deployment: "dispatch-rooms", ScaledAt: first, LastPresentAt: first.Add(40 * time.Second), GoneAt: first.Add(40 * time.Second)},
	}})
	drive, _, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "fixture", "rooms", false)
	if err != nil {
		t.Fatal(err)
	}
	writePhaseRoomFixture(t, step, drive)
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

func TestThePhaseReportSeparatesOffersFromSendsAndNamesIncompleteTraffic(t *testing.T) {
	t.Parallel()
	step, ws, start := prewindowStep(t)
	last := ws.Add(-10 * time.Minute)
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{
		Requests: requestsSummary{LastSent: &last},
		Mix: &mixRecord{Unmeasured: true, UnmeasuredEntries: []string{"POST /api/v1/issues"}, Entries: []mixEntryRecord{
			{Name: "POST /api/v1/issues", Method: "POST", Route: "/api/v1/issues", Offered: 10, Sent: 8, Answered: 7, Unsent: 2, Unmeasured: true},
		}},
	})
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.Offered != 10 || p.Sent != 8 || p.OfferedPerSecond != 10.0/600 || p.SentPerSecond != 8.0/600 {
		t.Errorf("phase traffic = %d offered, %d sent, rates %g and %g; want 10, 8, 10/600 and 8/600", p.Offered, p.Sent, p.OfferedPerSecond, p.SentPerSecond)
	}
	if len(p.Entries) != 1 || p.Entries[0].Offered != 10 || p.Entries[0].Sent != 8 ||
		len(p.ShortEntries) != 1 || p.ShortEntries[0].Entry != "POST /api/v1/issues" || p.ShortEntries[0].Offered != 10 || p.ShortEntries[0].Sent != 8 {
		t.Errorf("phase entries = %+v, short entries = %+v; want the incomplete issue entry with 10 offers and 8 sends", p.Entries, p.ShortEntries)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"offered": "10", "sent": "8"} {
		if string(data[key]) != want {
			t.Errorf("phase JSON %s = %s, want %s", key, data[key], want)
		}
	}
	for _, key := range []string{"writes", "writes_per_second"} {
		if _, found := data[key]; found {
			t.Errorf("phase JSON still labels replay traffic %s: %s", key, b)
		}
	}
	var md strings.Builder
	renderBackgroundMarkdown(&md, reportBackground{Start: start, Prewindow: p})
	for _, want := range []string{
		"10 offers (every copy counted), 0.02 offered a second; 8 transport-confirmed sends, 0.01 sent a second.",
		"| POST /api/v1/issues | 10 | 8 | 7 | 0 |",
		"Phase traffic is incomplete: POST /api/v1/issues sent 8 of 10 offered.",
		"Neither offers nor transport-confirmed sends prove committed writes.",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("phase report lacks %q:\n%s", want, md.String())
		}
	}
}

func TestThePhaseReaderRequiresEachDeclaredWriterRecord(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		part string
		file string
	}{
		{partMerges, mergesFile},
		{partWebhooks, webhooksFile},
	} {
		t.Run(c.part, func(t *testing.T) {
			step, ws, _ := prewindowStep(t)
			last := ws.Add(-10 * time.Minute)
			writes := filepath.Join(step, prewindowWritesDir)
			writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{
				Parts: []string{c.part}, Requests: requestsSummary{LastSent: &last},
			})
			if err := os.Remove(filepath.Join(writes, c.file)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for _, read := range []struct {
				name string
				run  func() error
			}{
				{"report", func() error {
					_, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
					return err
				}},
				{"phase counts", func() error {
					_, err := readPhaseRun(filepath.Join(step, prewindowFile), 10)
					return err
				}},
			} {
				if err := read.run(); err == nil || !strings.Contains(err.Error(), c.file) || !strings.Contains(err.Error(), c.part) {
					t.Errorf("%s accepted missing declared %s evidence: %v", read.name, c.part, err)
				}
			}
			writeStepJSON(t, filepath.Join(writes, summaryFileName), summary{Requests: requestsSummary{LastSent: &last}})
			if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err != nil {
				t.Errorf("a disabled %s writer must remain optional: %v", c.part, err)
			}
		})
	}
}

func TestThePhaseReaderRefusesAnUnknownShortEntry(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{
		Mix: &mixRecord{Unmeasured: true, UnmeasuredEntries: []string{"POST /missing"}},
	})
	if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "POST /missing") {
		t.Errorf("a short entry absent from the phase plan read with %v, want a refusal naming it", err)
	}
}

func TestThePhaseRoomsUseHalfOpenConnectionIntervals(t *testing.T) {
	t.Parallel()
	stop := time.Date(2026, 12, 20, 10, 10, 20, 123456000, time.UTC)
	for _, c := range []struct {
		name   string
		opened time.Time
		closed time.Time
		held   int
	}{
		{"closed before stop", stop.Add(-time.Minute), stop.Add(-time.Nanosecond), 0},
		{"closed exactly at stop", stop.Add(-time.Minute), stop, 0},
		{"closed after stop", stop.Add(-time.Minute), stop.Add(time.Nanosecond), 1},
		{"opened exactly at stop", stop, stop.Add(time.Minute), 1},
		{"opened after stop", stop.Add(time.Nanosecond), stop.Add(time.Minute), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, _ := prewindowStep(t)
			holding := stop.Add(-time.Minute).Format(time.RFC3339Nano)
			size := int64(1000)
			writePhaseRoomFixture(t, step, openDocsReport{
				Multiple: 10, HoldingAt: &holding,
				Documents: []openDocsReportDocument{{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize}},
				Sockets: []openDocsReportSocket{{
					Doc: "a", Caller: "opendocs-0-0", Opened: c.opened.Format(time.RFC3339Nano), Closed: c.closed.Format(time.RFC3339Nano),
				}},
			})
			writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{Multiple: 10, Duration: "10m", Pods: []prewindowPod{
				{Pod: "dispatch-a", Deployment: "dispatch", ScaledAt: stop, GoneAt: stop.Add(time.Second)},
			}})
			drive, _, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "fixture", "rooms", false)
			if err != nil {
				t.Fatal(err)
			}
			writePhaseRoomFixture(t, step, drive)
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if r := p.Rooms; r == nil || !r.StoppedAt.Equal(stop) || r.RoomsAtStop != c.held || r.SocketsAtStop != c.held {
				t.Fatalf("rooms at %s = %+v, want %d held", stop.Format(time.RFC3339Nano), r, c.held)
			}
			m := prewindowRoomsMeasure(p.Rooms)
			want := measureFail
			if c.held == 1 {
				want = measurePass
			}
			if m.State != want || !m.Gated {
				t.Errorf("rooms gate = %s, gated %t; want %s and gated", m.State, m.Gated, want)
			}
			var md strings.Builder
			renderPrewindowMarkdown(&md, reportBackground{Prewindow: p})
			if !strings.Contains(md.String(), "2026-12-20T10:10:20.123456Z") {
				t.Errorf("report lost the stop's timestamp precision:\n%s", md.String())
			}
		})
	}
}

func TestThePhaseReaderRequiresTheTimestampOfAnObservedTransportWrite(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		file  string
		value any
	}{
		{"replay send", summaryFileName, summary{Mix: &mixRecord{Entries: []mixEntryRecord{{Name: "POST /api/v1/issues", Offered: 1, Sent: 1}}}}},
		{"acknowledged merge", mergesFile, mergesRecord{Merges: 1, Envelopes: 1, Acked: 1}},
		{"answered webhook", webhooksFile, webhooksSummary{Deliveries: 1, Sent: []webhooksSent{{Event: "push", Sent: 1, Answered: map[string]int{"500": 1}}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, _ := prewindowStep(t)
			writeStepJSON(t, filepath.Join(step, prewindowWritesDir, c.file), c.value)
			if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), c.file) || !strings.Contains(err.Error(), "last_sent") {
				t.Errorf("%s without its transport-write timestamp read with %v, want a refusal naming %s and last_sent", c.name, err, c.file)
			}
		})
	}
}

func TestThePhaseReaderDoesNotTreatAttemptsAsTransportWrites(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		file  string
		value any
	}{
		{"merge enqueue", mergesFile, mergesRecord{Merges: 1, Envelopes: 1, Unacked: 1}},
		{"failed webhook attempt", webhooksFile, webhooksSummary{Deliveries: 1, Sent: []webhooksSent{{Event: "push", Sent: 1, Answered: map[string]int{"error": 1}}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, _ := prewindowStep(t)
			writeStepJSON(t, filepath.Join(step, prewindowWritesDir, c.file), c.value)
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatalf("an attempt with no observed write: %v", err)
			}
			want := time.Date(2026, 12, 20, 10, 10, 5, 0, time.UTC)
			if c.file == webhooksFile {
				want = time.Date(2026, 12, 20, 10, 9, 59, 0, time.UTC)
			}
			if !p.LastWrite.Equal(want) {
				t.Errorf("last write = %s, want the latest observed transport write at %s", p.LastWrite, want)
			}
		})
	}
}

func TestThePhaseReaderRefusesAZeroTransportWriteTimestamp(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	zero := time.Time{}
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{Requests: requestsSummary{LastSent: &zero}})
	if _, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), summaryFileName) || !strings.Contains(err.Error(), "last_sent") {
		t.Errorf("a zero transport-write timestamp read with %v, want a refusal naming %s and last_sent", err, summaryFileName)
	}
}

func phaseReportReceipt(writer, process string, at time.Time) phaseReceipt {
	receipt := at.Add(time.Millisecond)
	event := uint64(at.UnixNano())
	return phaseReceipt{Writer: writer, Sequence: 1, Transport: "http", SendStart: at, SendEnd: at,
		BeginEvent: event, EndEvent: event + 1, Outcome: phaseReceiptReceived, Process: process, ReceiptAt: &receipt}
}

func phaseReportProbe(times ...time.Time) phaseProbeDomain {
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	times = slices.CompactFunc(times, time.Time.Equal)
	domain := phaseProbeDomain{Source: "fixture causal snapshots"}
	for _, at := range times {
		ns := strconv.FormatInt(at.UnixNano(), 10)
		event := uint64(at.UnixNano())
		domain.Samples = append(domain.Samples,
			phaseProbeSample{BeforeNS: ns, AfterNS: ns, Events: event - 1},
			phaseProbeSample{BeforeNS: ns, AfterNS: ns, Events: event + 1})
	}
	return domain
}

func phaseReportClockStep(t *testing.T) (string, time.Time, time.Time) {
	t.Helper()
	step, ws, _ := prewindowStep(t)
	last := time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC)
	cutoff := last.Add(10 * time.Second)
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{
		Multiple: 10, Duration: "10m", Cutoff: cutoff,
		Clock: phaseCoordinatorClock{Source: "fixture coordinator"},
		ReceiptProbes: map[string]phaseProbeDomain{
			"run":      phaseReportProbe(last.Add(-time.Second), last),
			"webhooks": phaseReportProbe(last.Add(-2 * time.Second)),
			"rooms":    phaseReportProbe(last.Add(-time.Second), last.Add(20*time.Second), last.Add(110*time.Second)),
		},
		Pods: []prewindowPod{
			{Pod: "dispatch-a", UID: "old-a", Deployment: "dispatch", ScaledAt: cutoff, LastPresentAt: last.Add(90 * time.Second), GoneAt: last.Add(90 * time.Second)},
			{Pod: "rooms-a", UID: "old-rooms", Deployment: "dispatch-rooms", ScaledAt: cutoff.Add(time.Second), LastPresentAt: last.Add(100 * time.Second), GoneAt: last.Add(100 * time.Second)},
		},
	})
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{
		Parts: []string{partMerges, partWebhooks},
		Requests: requestsSummary{LastSent: &last, PhaseReceipts: &phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{
			phaseReportReceipt("replay", "dispatch-a", last),
		}}},
	})
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, mergesFile), mergesRecord{
		LastSent: &last, PhaseReceipts: &phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{
			phaseReportReceipt("merges", "dispatch-a", last.Add(-time.Second)),
		}},
	})
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, webhooksFile), webhooksSummary{
		LastSent: &last, PhaseReceipts: &phaseReceiptLedger{Domain: "webhooks", Attempts: []phaseReceipt{
			phaseReportReceipt("webhooks", "dispatch-a", last.Add(-2*time.Second)),
		}},
	})
	holding := last.Add(-time.Minute).Format(time.RFC3339Nano)
	size := int64(1000)
	before := phaseReportReceipt("rooms", "rooms-a", last.Add(-time.Second))
	after := phaseReportReceipt("rooms", "rooms-a", last.Add(20*time.Second))
	after.Sequence = 2
	replacement := phaseReportReceipt("rooms", "rooms-new", last.Add(110*time.Second))
	replacement.Sequence = 3
	writePhaseRoomFixture(t, step, openDocsReport{
		Multiple: 10, HoldingAt: &holding,
		Documents:     []openDocsReportDocument{{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize}},
		Sockets:       []openDocsReportSocket{{Doc: "a", Caller: "opendocs-0-0", Opened: holding, Closed: last.Add(100 * time.Second).Format(time.RFC3339Nano)}},
		PhaseReceipts: &phaseReceiptLedger{Domain: "rooms", Attempts: []phaseReceipt{before, after, replacement}},
	})
	writePhaseLegionFixture(t, step, last.Add(-3*time.Second))
	return step, ws, last
}

func TestThePhaseReportUsesOldPodReceiptsForBothStopClocks(t *testing.T) {
	t.Parallel()
	step, ws, last := phaseReportClockStep(t)
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		origin phaseClockOrigin
		want   time.Time
	}{
		{"actual", p.StopClocks.Actual, last.Add(20 * time.Second)},
		{"cutoff", p.StopClocks.Cutoff, last},
	} {
		if len(c.origin.Unknown) != 0 || !c.origin.Earliest.Equal(c.want) || !c.origin.Latest.Equal(c.want) {
			t.Errorf("%s origin = %+v, want the confirmed old-pod send at %s", c.name, c.origin, c.want)
		}
	}
	for _, c := range []struct {
		uid            string
		actual, cutoff time.Time
	}{
		{"old-a", last, last},
		{"old-rooms", last.Add(20 * time.Second), last.Add(-time.Second)},
	} {
		own := p.StopClocks.ByUID[c.uid]
		if len(own.Actual.Unknown) != 0 || len(own.Cutoff.Unknown) != 0 || !own.Actual.Earliest.Equal(c.actual) || !own.Cutoff.Earliest.Equal(c.cutoff) {
			t.Errorf("UID %s clocks = %+v, want actual %s cutoff %s", c.uid, own, c.actual, c.cutoff)
		}
	}
	saved, err := readPhaseRun(filepath.Join(step, prewindowFile), 10)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.StopClocks.Actual.Earliest.Equal(last.Add(20*time.Second)) || !saved.StopClocks.Cutoff.Earliest.Equal(last) {
		t.Errorf("saved comparison record = %+v, want the same two clocks", saved)
	}
	var md strings.Builder
	renderPrewindowMarkdown(&md, reportBackground{Prewindow: p})
	for _, want := range []string{
		"Actual-send origin: [2026-12-20T10:10:20Z, 2026-12-20T10:10:20Z]",
		"Cutoff-send origin: [2026-12-20T10:10:00Z, 2026-12-20T10:10:00Z]",
		"| dispatch-a | old-a | dispatch | 2026-12-20T10:10:10Z | 2026-12-20T10:11:30Z | 2026-12-20T10:11:30Z | [1m30s, 1m30s] | [1m30s, 1m30s] |",
		"| rooms-a | old-rooms | dispatch-rooms | 2026-12-20T10:10:11Z | 2026-12-20T10:11:40Z | 2026-12-20T10:11:40Z | [1m20s, 1m20s] | [1m41s, 1m41s] |",
		"7 attempts",
		"a replacement-pod send updates neither old-pod origin",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("dual-clock report lacks %q:\n%s", want, md.String())
		}
	}
}

func TestThePhaseReportLeavesMissingReceiptEvidenceUnmeasured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		file  string
		value any
		want  string
	}{
		{"replay ledger", filepath.Join(prewindowWritesDir, summaryFileName), summary{}, "summary.json"},
		{"merges ledger", filepath.Join(prewindowWritesDir, mergesFile), mergesRecord{}, "merges.json"},
		{"webhook ledger", filepath.Join(prewindowWritesDir, webhooksFile), webhooksSummary{}, "webhooks.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, _ := phaseReportClockStep(t)
			writeStepJSON(t, filepath.Join(step, c.file), c.value)
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			for _, origin := range []phaseClockOrigin{p.StopClocks.Actual, p.StopClocks.Cutoff} {
				if !strings.Contains(strings.Join(origin.Unknown, "; "), c.want) {
					t.Errorf("origin = %+v, want missing %s evidence", origin, c.want)
				}
			}
			for uid, origins := range p.StopClocks.ByUID {
				for _, origin := range []phaseClockOrigin{origins.Actual, origins.Cutoff} {
					if !strings.Contains(strings.Join(origin.Unknown, "; "), c.want) {
						t.Errorf("UID %s origin = %+v, want missing %s evidence", uid, origin, c.want)
					}
				}
			}
			for _, m := range prewindowMeasures(reportBackground{Prewindow: p}) {
				if strings.HasPrefix(m.ID, "background.pod.") && m.State == measurePass {
					t.Errorf("missing ledger permits %s to pass", m.ID)
				}
			}
		})
	}
}

func TestThePhaseReportRequiresCausalProbeEvidence(t *testing.T) {
	t.Parallel()
	step, ws, _ := phaseReportClockStep(t)
	rec, _, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "fixture", "a phase record", false)
	if err != nil {
		t.Fatal(err)
	}
	delete(rec.ReceiptProbes, "run")
	writeStepJSON(t, filepath.Join(step, prewindowFile), rec)
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []phaseClockOrigin{p.StopClocks.Actual, p.StopClocks.Cutoff} {
		if !strings.Contains(strings.Join(origin.Unknown, "; "), "receipt_probes.run") {
			t.Errorf("origin = %+v, want missing causal run snapshots", origin)
		}
	}
}

func TestThePhaseReportKeepsUnresolvedLateRoomWritesUnmeasured(t *testing.T) {
	t.Parallel()
	step, ws, last := phaseReportClockStep(t)
	drive, _, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "fixture", "a room report", false)
	if err != nil {
		t.Fatal(err)
	}
	drive.PhaseReceipts.Attempts = append(drive.PhaseReceipts.Attempts, phaseReceipt{
		Writer: "rooms", Sequence: 4, Transport: "websocket", SendStart: last.Add(30 * time.Second), SendEnd: last.Add(31 * time.Second),
		BeginEvent: uint64(last.Add(30 * time.Second).UnixNano()), EndEvent: uint64(last.Add(31*time.Second).UnixNano()) + 1,
		Outcome: phaseReceiptUnknown, Process: "rooms-a", Error: "acknowledgement lost",
	})
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	rec, _, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "fixture", "a phase record", false)
	if err != nil {
		t.Fatal(err)
	}
	rec.ReceiptProbes["rooms"] = phaseReportProbe(last.Add(-time.Second), last.Add(20*time.Second), last.Add(30*time.Second), last.Add(31*time.Second), last.Add(110*time.Second))
	writeStepJSON(t, filepath.Join(step, prewindowFile), rec)
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StopClocks.Actual.Unknown) == 0 || len(p.StopClocks.Cutoff.Unknown) != 0 {
		t.Errorf("late unresolved room write clocks = %+v, want actual unknown and frozen cutoff known", p.StopClocks)
	}
	for _, m := range prewindowMeasures(reportBackground{Prewindow: p}) {
		if m.ID == "background.pod.rooms-a.stop_after_last_write" && m.State != measureUnmeasured {
			t.Errorf("unresolved late old-room write = %s, want unmeasured", m.State)
		}
		if m.ID == "background.pod.rooms-a.stop_after_cutoff_write" && m.State != measurePass {
			t.Errorf("frozen cutoff clock = %s, want pass", m.State)
		}
	}
}

func TestThePhaseReportIgnoresProducerClockOffsets(t *testing.T) {
	t.Parallel()
	step, ws, last := phaseReportClockStep(t)
	drive, _, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "fixture", "a room report", false)
	if err != nil {
		t.Fatal(err)
	}
	for i := range drive.PhaseReceipts.Attempts {
		drive.PhaseReceipts.Attempts[i].SendStart = drive.PhaseReceipts.Attempts[i].SendStart.Add(24 * time.Hour)
		drive.PhaseReceipts.Attempts[i].SendEnd = drive.PhaseReceipts.Attempts[i].SendEnd.Add(24 * time.Hour)
	}
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !p.StopClocks.Actual.Earliest.Equal(last.Add(20*time.Second)) || !p.StopClocks.Actual.Latest.Equal(last.Add(20*time.Second)) ||
		!p.StopClocks.Cutoff.Earliest.Equal(last) || !p.StopClocks.Cutoff.Latest.Equal(last) {
		t.Errorf("causally bracketed clocks = %+v, want actual +20s and cutoff 0 regardless of producer wall clocks", p.StopClocks)
	}
}

func TestThePhaseReportAcceptsRoomsAsTheOnlyConfirmedWriter(t *testing.T) {
	t.Parallel()
	step, ws, _ := phaseReportClockStep(t)
	empty := &phaseReceiptLedger{Domain: "run"}
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{Requests: requestsSummary{PhaseReceipts: empty}})
	for _, file := range []string{mergesFile, webhooksFile} {
		if err := os.Remove(filepath.Join(step, prewindowWritesDir, file)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StopClocks.Actual.Unknown) == 0 || len(p.StopClocks.Cutoff.Unknown) == 0 {
		t.Errorf("rooms-only run clocks = %+v, want missing API UID evidence retained in both run-wide origins", p.StopClocks)
	}
	for _, m := range prewindowMeasures(reportBackground{Prewindow: p}) {
		if strings.HasPrefix(m.ID, "background.pod.rooms-a.") && m.State != measurePass {
			t.Errorf("rooms-only confirmed phase judges %s %s (%s), want pass", m.ID, m.State, m.Reason)
		}
		if strings.HasPrefix(m.ID, "background.pod.dispatch-a.") && m.State != measureUnmeasured {
			t.Errorf("rooms-only evidence invents a qualifying send for dispatch UID: %s is %s", m.ID, m.State)
		}
	}
}

func TestThePhaseReportRejectsEmptyReceiptsForObservedWriterActivity(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		sent bool
	}{
		{"written without an answer", true},
		{"refused without a write", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, last := phaseReportClockStep(t)
			requests := requestsSummary{
				Routes:        map[string]routeSummary{"POST /api/v1/issues": {Count: 1, TransportErrors: 1}},
				PhaseReceipts: &phaseReceiptLedger{Domain: "run"},
			}
			if c.sent {
				requests.Sent, requests.LastSent = 1, &last
			}
			writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{Requests: requests})
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			for _, origin := range []phaseClockOrigin{p.StopClocks.Actual, p.StopClocks.Cutoff} {
				if !strings.Contains(strings.Join(origin.Unknown, "; "), "records writer activity") {
					t.Errorf("origin = %+v, want empty activity ledger reported unknown", origin)
				}
			}
			for _, m := range prewindowMeasures(reportBackground{Prewindow: p}) {
				if strings.HasPrefix(m.ID, "background.pod.") && m.State == measurePass {
					t.Errorf("an empty replay-attempt ledger permits %s to pass", m.ID)
				}
			}
		})
	}
}

func TestThePhaseRoomsAlignConnectionEdgesInsteadOfComparingWallClocks(t *testing.T) {
	t.Parallel()
	step, ws, last := phaseReportClockStep(t)
	stop := last.Add(10 * time.Second)
	holding := last.Add(-time.Minute).Format(time.RFC3339Nano)
	size := int64(1000)
	writePhaseRoomFixture(t, step, openDocsReport{
		HoldingAt: &holding,
		Documents: []openDocsReportDocument{{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize}},
		Sockets:   []openDocsReportSocket{{Doc: "a", Caller: "opendocs-0-0", Opened: holding, Closed: stop.Add(-50 * time.Millisecond).Format(time.RFC3339Nano)}},
	})
	drive, _, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "fixture", "rooms", false)
	if err != nil {
		t.Fatal(err)
	}
	drive.Sockets[0].Opened = last.Add(time.Hour).Format(time.RFC3339Nano)
	drive.Sockets[0].Closed = stop.Add(50 * time.Millisecond).Format(time.RFC3339Nano)
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.Rooms == nil || !p.Rooms.StoppedAt.Equal(stop) || p.Rooms.RoomsAtStop != 0 || prewindowRoomsMeasure(p.Rooms).State != measureFail {
		t.Errorf("drive clock 100ms ahead claims a room closed 50ms before scale: %+v, want not held", p.Rooms)
	}
}

func TestThePhaseCannotDominateAnUnknownReceiverWithAnotherUIDsSend(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		at   time.Duration
	}{
		{"later than API receipt", time.Second},
		{"equal to API receipt", 0},
		{"strictly before API receipt", -500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, ws, last := phaseReportClockStep(t)
			at := last.Add(c.at)
			unknown := phaseReceipt{Writer: "merges", Sequence: 1, Transport: "nats",
				BeginEvent: uint64(at.UnixNano()), EndEvent: uint64(at.UnixNano()) + 1,
				Outcome: phaseReceiptUnknown, Process: "relay", Error: "consumer not observed"}
			writeStepJSON(t, filepath.Join(step, prewindowWritesDir, mergesFile), mergesRecord{
				PhaseReceipts: &phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{unknown}},
			})
			rec, _, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "fixture", "a phase record", false)
			if err != nil {
				t.Fatal(err)
			}
			rec.ReceiptProbes["run"] = phaseReportProbe(last, at)
			writeStepJSON(t, filepath.Join(step, prewindowFile), rec)
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			api, rooms := p.StopClocks.ByUID["old-a"], p.StopClocks.ByUID["old-rooms"]
			if c.at >= 0 {
				if len(api.Actual.Unknown) == 0 || len(api.Cutoff.Unknown) == 0 {
					t.Errorf("API clocks = %+v, want unresolved candidate not strictly earlier than its own qualifying send", api)
				}
			} else if len(api.Actual.Unknown) != 0 || len(api.Cutoff.Unknown) != 0 {
				t.Errorf("strictly earlier candidate remains unresolved for API: %+v", api)
			}
			if len(rooms.Actual.Unknown) != 0 {
				t.Errorf("room actual clock = %+v, want dominated by its own +20s confirmed receipt", rooms.Actual)
			}
			if len(rooms.Cutoff.Unknown) == 0 {
				t.Errorf("room cutoff clock = %+v, want unresolved candidate after its own -1s cutoff receipt", rooms.Cutoff)
			}
		})
	}
}

func writePhaseLegionFixture(t *testing.T, step string, at time.Time) {
	t.Helper()
	tail := phaseReportReceipt("legion", "", at)
	tail.Transport, tail.Outcome, tail.Correlation = "nats", phaseReceiptUnknown, phasePublisherTail
	tail.ReceiptAt = nil
	writeStepJSON(t, filepath.Join(step, prewindowLegionFile), phaseWriterRecord{
		PhaseReceipts: &phaseReceiptLedger{Domain: "legion", Attempts: []phaseReceipt{tail}},
	})
	rec, _, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "fixture", "phase", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ReceiptProbes == nil {
		rec.ReceiptProbes = map[string]phaseProbeDomain{}
	}
	rec.ReceiptProbes["legion"] = phaseReportProbe(at)
	writeStepJSON(t, filepath.Join(step, prewindowFile), rec)
}

func writePhaseRoomFixture(t *testing.T, step string, drive openDocsReport) {
	t.Helper()
	rec, _, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "fixture", "phase", false)
	if err != nil {
		t.Fatal(err)
	}
	var times []time.Time
	for _, sample := range rec.ReceiptProbes["rooms"].Samples {
		if at, ok := phaseEpochNS(sample.BeforeNS); ok {
			times = append(times, at)
		}
	}
	for i := range drive.Sockets {
		s := &drive.Sockets[i]
		opened, err := time.Parse(time.RFC3339Nano, s.Opened)
		if err != nil {
			t.Fatal(err)
		}
		s.OpenedEvent = uint64(opened.UnixNano())
		times = append(times, opened)
		if s.Closed != "" {
			closed, err := time.Parse(time.RFC3339Nano, s.Closed)
			if err != nil {
				t.Fatal(err)
			}
			s.ClosedEvent = uint64(closed.UnixNano())
			times = append(times, closed)
		}
	}
	if rec.ReceiptProbes == nil {
		rec.ReceiptProbes = map[string]phaseProbeDomain{}
	}
	rec.ReceiptProbes["rooms"] = phaseReportProbe(times...)
	writeStepJSON(t, filepath.Join(step, prewindowFile), rec)
	writeStepJSON(t, filepath.Join(step, prewindowRoomsFile), drive)
}
