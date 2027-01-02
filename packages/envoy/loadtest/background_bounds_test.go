package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func pairedStates(bg reportBackground) map[string]measure {
	out := map[string]measure{}
	for _, m := range prewindowMeasures(bg) {
		if m.ID == measurePrewindowLatestApart || m.ID == measurePrewindowLatestApartCutoff {
			out[m.ID] = m
		}
	}
	return out
}

func TestPairedStopsUseAllQualifiedUIDOriginsInBothRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		delay float64
		want  measureState
	}{{90, measureFail}, {15, measurePass}} {
		bg := prewindowRun(10, hundred, timesBase(10), []float64{tc.delay}, 100)
		base := bg.Prewindow.Base.Prewindow
		base.Pods = append(base.Pods, reportPrewindowPod{Pod: "base-b", UID: "base-b-uid", Deployment: "dispatch", ScaledAt: base.Cutoff,
			LastPresentAt: base.LastWrite.Add(95 * time.Second), GoneAt: base.LastWrite.Add(95 * time.Second)})
		own := phaseClockOrigin{Earliest: base.LastWrite.Add(10 * time.Second), Latest: base.LastWrite.Add(10 * time.Second)}
		other := phaseClockOrigin{Earliest: base.LastWrite.Add(85 * time.Second), Latest: base.LastWrite.Add(85 * time.Second)}
		base.StopClocks.ByUID["base-uid"] = phasePodOrigins{Actual: own, Cutoff: own}
		base.StopClocks.ByUID["base-b-uid"] = phasePodOrigins{Actual: other, Cutoff: other}
		got := pairedStates(bg)
		if len(got) != 2 {
			t.Fatalf("paired measures = %+v, want both clocks", got)
		}
		for id, m := range got {
			if m.State != tc.want {
				t.Errorf("run delay %gs against the base's run-wide delay 15s: %s = %s (%s), want %s", tc.delay, id, m.State, m.Reason, tc.want)
			}
		}
	}
}

func TestPairedStopsRetainEveryUIDsUnknownInCurrentAndLoadedBase(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"current", "base"} {
		t.Run(side, func(t *testing.T) {
			bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 45}, 40)
			clocks, uid := &bg.Prewindow.StopClocks, "uid-a"
			if side == "base" {
				base := bg.Prewindow.Base.Prewindow
				base.Pods = append(base.Pods, reportPrewindowPod{Pod: "base-b", UID: "base-b-uid", Deployment: "dispatch", ScaledAt: base.Cutoff,
					LastPresentAt: base.LastWrite.Add(50 * time.Second), GoneAt: base.LastWrite.Add(50 * time.Second)})
				base.StopClocks.ByUID["base-b-uid"] = base.StopClocks.ByUID["base-uid"]
				clocks, uid = &base.StopClocks, "base-uid"
			}
			origin := clocks.ByUID[uid]
			origin.Actual.Unknown = []string{"an unresolved send to this UID"}
			origin.Cutoff.Unknown = slices.Clone(origin.Actual.Unknown)
			clocks.ByUID[uid] = origin
			for id, m := range pairedStates(bg) {
				if m.State != measureUnmeasured || !strings.Contains(m.Reason, "an unresolved send to this UID") {
					t.Errorf("an earlier-stopping UID's unknown origin leaves %s %s (%s), want unmeasured naming it", id, m.State, m.Reason)
				}
			}
		})
	}
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 45}, 40)
	delete(bg.Prewindow.StopClocks.ByUID, "uid-a")
	for id, m := range pairedStates(bg) {
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, "uid-a") {
			t.Errorf("a captured UID with no recorded origin leaves %s %s (%s), want unmeasured naming it", id, m.State, m.Reason)
		}
	}
}

func TestPairedStopsIncludePollingAndAPIReadUncertainty(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{80.9}, 21.1)
	p, base := bg.Prewindow, bg.Prewindow.Base.Prewindow
	p.Pods[0].LastPresentAt = p.LastWrite.Add(79900 * time.Millisecond)
	base.Pods[0].LastPresentAt = base.LastWrite.Add(20 * time.Second)
	for id, m := range pairedStates(bg) {
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, "crosses the 60-second bound") {
			t.Errorf("stops last present at 79.9s/20.0s and first absent at 80.9s/21.1s judge %s %s (%s), want unmeasured", id, m.State, m.Reason)
		}
	}
	single := prewindowRun(10, hundred, timesBase(10), []float64{121}, 100)
	single.Prewindow.Pods[0].LastPresentAt = single.Prewindow.LastWrite.Add(119 * time.Second)
	for _, m := range prewindowMeasures(single) {
		if strings.HasPrefix(m.ID, "background.pod.dispatch-a.") && m.State != measureUnmeasured {
			t.Errorf("a stop last present at 119s and first absent at 121s judges %s %s, want unmeasured", m.ID, m.State)
		}
	}
	legacy := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	legacy.Prewindow.Base.Prewindow.Pods[0].LastPresentAt = time.Time{}
	for id, m := range pairedStates(legacy) {
		if m.State != measureUnmeasured {
			t.Errorf("a base without last-presence evidence judges %s %s, want unmeasured", id, m.State)
		}
	}
}

func TestPairedStopsRetainAmbiguousLatestStopOrdering(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{80.9, 80}, 20.2)
	p := bg.Prewindow
	p.Pods[0].LastPresentAt = p.LastWrite.Add(60 * time.Second)
	p.Pods[1].LastPresentAt = p.LastWrite.Add(79500 * time.Millisecond)
	for id, m := range pairedStates(bg) {
		if m.State != measureUnmeasured {
			t.Errorf("one UID found gone last and another last present latest judge %s %s (%s), want unmeasured", id, m.State, m.Reason)
		}
	}
}

func TestRecordedEmbeddingBaselineCannotDrainBelowItsFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pending, owed int64
		wantError     bool
	}{{1001, 999, true}, {999, 999, true}, {1600, 1400, true}, {1000, 1000, false}, {1001, 1000, false}} {
		f := backgroundFile{Phase: backgroundPhaseBefore, Embedding: &backgroundEmbedding{Pending: tc.pending},
			Loops: []backgroundLoop{{Loop: embeddingQueueLoop, Owed: tc.owed}}}
		if err := validateBackgroundEmbeddingBaseline(f, 1500, 1000); (err != nil) != tc.wantError {
			t.Errorf("a recorded snapshot of %d pending and B %d against floor 1000 and target 1500 answered %v, want an error %t", tc.pending, tc.owed, err, tc.wantError)
		}
	}
	if err := validateBackgroundEmbeddingBaseline(backgroundFile{Phase: backgroundPhaseBefore}, 1500, 1000); err == nil {
		t.Error("a step 0 file with no embedding count passed its floor")
	}
	if err := validateBackgroundEmbeddingBaseline(backgroundFile{Phase: backgroundPhaseBefore}, 0, 1000); err != nil {
		t.Errorf("a count with no embedding target answered %v", err)
	}
}

func TestBackgroundComparisonRecordFitsBaseInputWithoutAuditLoss(t *testing.T) {
	t.Parallel()
	step, _, last := phaseReportClockStep(t)
	path := filepath.Join(step, prewindowFile)
	rec, _, err := readStepFile[prewindowRecord](path, "fixture", "a phase record", false)
	if err != nil {
		t.Fatal(err)
	}
	late, end := last.Add(50*time.Second), last.Add(51*time.Second)
	ledger := phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{phaseReportReceipt("replay", "dispatch-a", last)}}
	for i := range 6000 {
		ledger.Attempts = append(ledger.Attempts, phaseReceipt{Writer: "replay-unresolved", Sequence: uint64(i + 1), Transport: "http",
			BeginEvent: uint64(late.UnixNano()), EndEvent: uint64(end.UnixNano()) + 1, Outcome: phaseReceiptUnknown,
			SendStart: late, SendEnd: end, Error: "connection closed without a receiver answer"})
	}
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{Requests: requestsSummary{LastSent: &last, Sent: 6001, PhaseReceipts: &ledger}})
	rec.ReceiptProbes["run"] = phaseReportProbe(last.Add(-time.Second), last, late, end)
	writeStepJSON(t, path, rec)
	phase, err := readPhaseRun(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Prewindow: phase})
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > 1<<20 {
		t.Fatalf("the base comparison record of a phase of 6,000 unresolved sends holds %d bytes, past --background-base's 1 MiB", len(encoded))
	}
	for _, field := range []string{`"receipt_ledgers"`, `"receipt_probes"`, `"seconds_after_last_write"`} {
		if bytes.Contains(encoded, []byte(field)) {
			t.Errorf("the base comparison record carries %s", field)
		}
	}
	var loaded backgroundFile
	if err := json.Unmarshal(encoded, &loaded); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"old-a", "old-rooms"} {
		origin := prewindowUIDOrigin(loaded.Prewindow.StopClocks, uid, false)
		if len(origin.Unknown) == 0 || len(origin.Unknown) > phaseUnknownKept+1 || !strings.Contains(origin.Unknown[len(origin.Unknown)-1], "more unresolved conditions") {
			t.Errorf("UID %s's bounded origin = %d reasons, want at most %d naming the rest", uid, len(origin.Unknown), phaseUnknownKept+1)
		}
	}
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	bg.Prewindow.Base.Prewindow = loaded.Prewindow
	if m := pairedStates(bg)[measurePrewindowLatestApart]; m.State != measureUnmeasured {
		t.Errorf("a loaded base whose actual-send unknowns were bounded judges %s %s, want unmeasured", measurePrewindowLatestApart, m.State)
	}
	audit, _, err := readStepFile[summary](filepath.Join(step, prewindowWritesDir, summaryFileName), "audit", "a summary", false)
	if err != nil || audit.Requests.PhaseReceipts == nil || len(audit.Requests.PhaseReceipts.Attempts) != 6001 {
		t.Fatalf("the step's full receipt ledger did not stay apart from the base record: %v", err)
	}
}

func TestALegacyBaseRecordStillLoadsWithoutQualifyingItsStops(t *testing.T) {
	t.Parallel()
	step := t.TempDir()
	legacy := `{"phase":"start","multiple":1,"loops":[],"prewindow":{"duration":"10m","last_write":"2026-12-20T09:10:00Z",
		"cutoff":"2026-12-20T09:10:01Z","receipt_ledgers":[{"domain":"run","attempts":[]}],"clock":{"source":"old","quantum_ns":0},
		"receipt_probes":{"run":{"source":"old","samples":[]}},"stop_clocks":{"actual":{"earliest":"2026-12-20T09:10:00Z","latest":"2026-12-20T09:10:00Z"},
		"cutoff":{"earliest":"2026-12-20T09:10:00Z","latest":"2026-12-20T09:10:00Z"},"by_uid":{"base-uid":{"actual":{"earliest":"2026-12-20T09:10:00Z","latest":"2026-12-20T09:10:00Z"},
		"cutoff":{"earliest":"2026-12-20T09:10:00Z","latest":"2026-12-20T09:10:00Z"}}}},
		"pods":[{"pod":"base-a","uid":"base-uid","deployment":"dispatch","scaled_at":"2026-12-20T09:10:01Z","gone_at":"2026-12-20T09:10:40Z","seconds_after_last_write":40}]}}`
	if err := os.WriteFile(filepath.Join(step, backgroundBaseFile), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	base, err := readBackgroundFile(step, backgroundBaseFile)
	if err != nil {
		t.Fatal(err)
	}
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40}, 40)
	bg.Prewindow.Base = base
	for id, m := range pairedStates(bg) {
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, "last-presence") {
			t.Errorf("a legacy base judges %s %s (%s), want unmeasured for its missing last-presence evidence", id, m.State, m.Reason)
		}
	}
}

func TestLegionPublisherLifetimeMustCloseBeforeEveryUIDsOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		at          time.Duration
		open        bool
		missing     bool
		wantUnknown bool
	}{
		{"joined before every confirmed send", -3 * time.Second, false, false, false},
		{"joined after confirmed sends", 25 * time.Second, false, false, true},
		{"publisher tail never joined", -3 * time.Second, true, false, true},
		{"no Legion record", 0, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step, ws, last := phaseReportClockStep(t)
			writePhaseLegionFixture(t, step, last.Add(tc.at))
			legionPath := filepath.Join(step, prewindowLegionFile)
			switch {
			case tc.missing:
				if err := os.Remove(legionPath); err != nil {
					t.Fatal(err)
				}
			case tc.open:
				rec, _, err := readStepFile[phaseWriterRecord](legionPath, "fixture", "a Legion record", false)
				if err != nil {
					t.Fatal(err)
				}
				rec.PhaseReceipts.Attempts[0].EndEvent = 0
				writeStepJSON(t, legionPath, rec)
			}
			p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			for _, uid := range []string{"old-a", "old-rooms"} {
				if got := p.StopClocks.ByUID[uid].Actual; (len(got.Unknown) > 0) != tc.wantUnknown {
					t.Errorf("UID %s's actual origin = %+v, want unknown %t", uid, got, tc.wantUnknown)
				}
			}
		})
	}
}

func TestPhaseProbeReadsAnHTTPCounterAndRefusesAnInvalidRecord(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			servePhaseEvents(w, r)
		case "/record":
			_, _ = w.Write([]byte(`{"attempts":0,"phase_receipts":{"domain":"legion","attempts":[]}}`))
		case "/wrong":
			_, _ = w.Write([]byte(`{"attempts":3}`))
		default:
			http.Error(w, "not ready", http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	before := phaseEvent()
	var counter bytes.Buffer
	if err := phaseProbeAnswer([]string{"-url", server.URL + "/events"}, strings.NewReader("one\n"), &counter); err != nil {
		t.Fatal(err)
	}
	if got, err := strconv.ParseUint(strings.TrimSpace(counter.String()), 10, 64); err != nil || got < before {
		t.Errorf("the HTTP counter answered %q (%v), want at least the event %d", counter.String(), err, before)
	}
	var missing bytes.Buffer
	if err := phaseProbeAnswer([]string{"-url", server.URL + "/unavailable"}, strings.NewReader("one\n"), &missing); err != nil || !strings.HasPrefix(missing.String(), "error ") {
		t.Errorf("an unavailable HTTP counter answered %q, %v; want an error sample", missing.String(), err)
	}
	var record bytes.Buffer
	if err := phaseProbeAnswer([]string{"-url", server.URL + "/record", "-record"}, strings.NewReader(""), &record); err != nil || !json.Valid(record.Bytes()) {
		t.Fatalf("the phase receipt record answered %q, %v", record.String(), err)
	}
	for _, path := range []string{"/wrong", "/unavailable"} {
		var out bytes.Buffer
		if err := phaseProbeAnswer([]string{"-url", server.URL + path, "-record"}, strings.NewReader(""), &out); err == nil || out.Len() != 0 {
			t.Errorf("the record at %s answered %q, %v; want a refusal and nothing printed", path, out.String(), err)
		}
	}
	if err := phaseProbeAnswer([]string{"-socket", "x", "-url", server.URL}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Error("phase-probe took both -socket and -url")
	}
}

func TestPhaseRoomEdgesThatStraddleTheStopAreNotCountedHeld(t *testing.T) {
	t.Parallel()
	stop := time.Date(2026, 12, 20, 10, 10, 20, 0, time.UTC)
	ns := func(d time.Duration) string { return strconv.FormatInt(stop.Add(d).UnixNano(), 10) }
	clock := newPhaseProbeClock(phaseProbeDomain{Samples: []phaseProbeSample{
		{BeforeNS: ns(-10 * time.Second), AfterNS: ns(-10 * time.Second), Events: 0},
		{BeforeNS: ns(-9 * time.Second), AfterNS: ns(-9 * time.Second), Events: 1},
		{BeforeNS: ns(-time.Second), AfterNS: ns(-time.Second), Events: 1},
		{BeforeNS: ns(time.Second), AfterNS: ns(time.Second), Events: 2},
	}}, 0)
	socket := openDocsReportSocket{Caller: "opendocs-0-0", Doc: "a", Opened: "x", Closed: "y", OpenedEvent: 1, ClosedEvent: 2}
	connected, possible, why := socket.phaseConnectedAt(stop, clock)
	if connected || !possible || why != "" {
		t.Errorf("a close bracketed across the stop answered connected %t, possible %t (%q), want possible only", connected, possible, why)
	}
	m := prewindowRoomsMeasure(&prewindowRooms{BySize: prewindowRoomPick{Rooms: 1}, PossibleRoomsAtStop: 1})
	if m.State != measureUnmeasured || !m.Gated {
		t.Errorf("a room only possibly held at the stop judges %s, want gated unmeasured", m.State)
	}
	socket.OpenedEvent = 0
	if _, _, why := socket.phaseConnectedAt(stop, clock); why == "" {
		t.Error("a socket without causal edges was placed on the coordinator clock")
	}
}

func TestPublicStopDelaysUseAlignedCoordinatorBoundsAcrossClockEpochs(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	coord := time.Unix(946684900, 0).UTC()
	cutoff := coord.Add(10 * time.Second)
	wall := time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC)
	writeStepJSON(t, filepath.Join(step, prewindowFile), prewindowRecord{
		Multiple: 10, Duration: "10m", Cutoff: cutoff,
		Clock: phaseCoordinatorClock{Source: "coordinator BOOTTIME, fixed epoch 2000-01-01", QuantumNS: int64(10 * time.Millisecond)},
		ReceiptProbes: map[string]phaseProbeDomain{
			"run":      phaseReportProbe(coord),
			"webhooks": phaseReportProbe(coord.Add(-time.Second)),
			"rooms":    phaseReportProbe(coord.Add(5 * time.Second)),
		},
		Pods: []prewindowPod{
			{Pod: "dispatch-a", UID: "old-a", Deployment: "dispatch", ScaledAt: cutoff, LastPresentAt: coord.Add(89 * time.Second), GoneAt: coord.Add(90 * time.Second)},
			{Pod: "rooms-a", UID: "old-rooms", Deployment: "dispatch-rooms", ScaledAt: cutoff, LastPresentAt: coord.Add(94 * time.Second), GoneAt: coord.Add(95 * time.Second)},
		},
	})
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, summaryFileName), summary{
		Parts: []string{partWebhooks},
		Requests: requestsSummary{LastSent: &wall, Sent: 1, PhaseReceipts: &phaseReceiptLedger{
			Domain: "run", Attempts: []phaseReceipt{phaseReportReceipt("replay", "dispatch-a", coord)},
		}},
	})
	writeStepJSON(t, filepath.Join(step, prewindowWritesDir, webhooksFile), webhooksSummary{
		LastSent: &wall, Attempts: 1, Deliveries: 1, Acked: 1,
		PhaseReceipts: &phaseReceiptLedger{Domain: "webhooks", Attempts: []phaseReceipt{phaseReportReceipt("webhooks", "dispatch-a", coord.Add(-time.Second))}},
	})
	holding := coord.Add(-time.Minute).Format(time.RFC3339Nano)
	size := int64(1000)
	writePhaseRoomFixture(t, step, openDocsReport{
		Multiple: 10, HoldingAt: &holding,
		Documents:     []openDocsReportDocument{{ID: "a", StoredBytes: &size, Sockets: 1, Pick: openDocsPickSize}},
		Sockets:       []openDocsReportSocket{{Doc: "a", Caller: "opendocs-0-0", Opened: holding, Closed: coord.Add(20 * time.Second).Format(time.RFC3339Nano)}},
		PhaseReceipts: &phaseReceiptLedger{Domain: "rooms", Attempts: []phaseReceipt{phaseReportReceipt("rooms", "rooms-a", coord.Add(5*time.Second))}},
	})
	writePhaseLegionFixture(t, step, coord.Add(-2*time.Second))
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := phaseStopDelay{LowSeconds: (88990 * time.Millisecond).Seconds(), HighSeconds: (90010 * time.Millisecond).Seconds()}
	for _, pod := range p.Pods {
		if got := pod.StopAfterLastWrite; got == nil || *got != want {
			t.Errorf("pod %s public delay = %+v, want %+v on the coordinator clock despite wall last_sent %s", pod.Pod, got, want, wall)
		}
	}
}

func TestAsyncPhaseReportsSeparateAttemptsWritesAndLegacyRecords(t *testing.T) {
	t.Parallel()
	step, ws, _ := prewindowStep(t)
	writes := filepath.Join(step, prewindowWritesDir)
	last := ws.Add(-10 * time.Minute)
	writeStepJSON(t, filepath.Join(writes, mergesFile), mergesRecord{PerDay: 50, Copies: 10, Attempts: 6, Merges: 4, Envelopes: 12, Written: 9, Acked: 7, LastSent: &last})
	writeStepJSON(t, filepath.Join(writes, webhooksFile), webhooksSummary{
		Source: "relay", Hour: "peak", Copies: 10, Attempts: 20, Deliveries: 12, Acked: 9, LastSent: &last,
		Sent: []webhooksSent{{Event: "check_run", Action: "completed", Attempts: 20, Sent: 12, Acked: 9, Answered: map[string]int{"200": 9, "500": 3, "error": 8}}},
	})
	p, err := readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.MergesWritesUnknown || p.Merges == nil || p.Merges.Attempts != 6 || p.Merges.Merges != 4 ||
		p.Merges.Envelopes != 12 || p.Merges.Written != 9 || p.Merges.Acked != 7 {
		t.Errorf("current merge traffic = %+v, writes unknown %t; want distinct attempts, notifications, envelopes, writes and acknowledgements",
			p.Merges, p.MergesWritesUnknown)
	}
	if p.Webhooks == nil || p.Webhooks.WritesUnknown || p.Webhooks.Attempts != 20 || p.Webhooks.Deliveries != 12 ||
		p.Webhooks.Acked != 9 || len(p.Webhooks.Sent) != 1 {
		t.Fatalf("current webhook traffic = %+v; want 20 attempts, 12 writes and 9 acknowledgements", p.Webhooks)
	}
	delivery := p.Webhooks.Sent[0]
	if delivery.Attempts != 20 || delivery.Sent != 12 || delivery.Acked != 9 ||
		delivery.Answered["200"] != 9 || delivery.Answered["500"] != 3 || delivery.Answered["error"] != 8 {
		t.Errorf("current webhook outcomes = %+v; want distinct attempts, writes, acknowledgements and every outcome", delivery)
	}

	if err := os.WriteFile(filepath.Join(writes, mergesFile), []byte(`{"merges_per_day":50,"merges":4,"envelopes":8,"acked":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(writes, webhooksFile), []byte(`{"source":"relay","hour":"peak","copies":10,"deliveries":20,"sent":[{"event":"push","sent":20,"answered":{"error":20}}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = readStepPrewindow(step, nil, windowSeries{}, ws, ws.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.Merges == nil || !p.MergesWritesUnknown || p.Merges.Merges != 4 || p.Merges.Envelopes != 8 || p.Merges.Written != 0 {
		t.Errorf("legacy merge traffic = %+v, writes unknown %t; want retained notifications and envelopes without invented writes",
			p.Merges, p.MergesWritesUnknown)
	}
	if p.Webhooks == nil || !p.Webhooks.WritesUnknown || p.Webhooks.Attempts != 20 || p.Webhooks.Acked != 0 ||
		len(p.Webhooks.Sent) != 1 || p.Webhooks.Sent[0].Answered["error"] != 20 {
		t.Errorf("legacy webhook traffic = %+v; want retained attempts and errors without invented acknowledgements", p.Webhooks)
	}
}

func TestOpenDocsDriveStampsCausalConnectionEdgesOnlyDuringPhase(t *testing.T) {
	t.Parallel()
	sock := &openDocsDriveSocket{login: "opendocs-0-0", ed: &editorDoc{artifactID: "doc-1"}}
	ordinary := &openDocsDrive{}
	i := ordinary.opened(sock, "rooms-a")
	ordinary.closed(i)
	if got := ordinary.report.Sockets[i]; got.OpenedEvent != 0 || got.ClosedEvent != 0 {
		t.Errorf("an ordinary open-docs drive stamped phase edge events %+v", got)
	}
	phase := &openDocsDrive{phaseReceipts: newPhaseReceiptCollector("rooms")}
	before := phaseEvent()
	i = phase.opened(sock, "rooms-a")
	phase.closed(i)
	after := phaseEvent()
	if got := phase.report.Sockets[i]; got.OpenedEvent <= before || got.ClosedEvent <= got.OpenedEvent || got.ClosedEvent >= after {
		t.Errorf("a phase open-docs drive stamped %+v, want ordered events in (%d, %d)", got, before, after)
	}
}
