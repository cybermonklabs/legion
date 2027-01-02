package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
)

func phaseReceiptTestTime(seconds int64) time.Time { return time.Unix(946684800+seconds, 0).UTC() }

func phaseReceiptTestSample(before, after int64, events uint64) phaseProbeSample {
	return phaseProbeSample{BeforeNS: strconv.FormatInt(phaseReceiptTestTime(before).UnixNano(), 10), AfterNS: strconv.FormatInt(phaseReceiptTestTime(after).UnixNano(), 10), Events: events}
}

func TestPhaseReceiptClocksSeparateOldReplacementAndCutoffSends(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(90)
	ledger := phaseReceiptLedger{Domain: "rooms", Attempts: []phaseReceipt{
		{Writer: "room", Sequence: 1, Transport: "websocket", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptReceived, Process: "old-rooms", ReceiptAt: &ack},
		{Writer: "room", Sequence: 2, Transport: "websocket", BeginEvent: 3, EndEvent: 4, Outcome: phaseReceiptReceived, Process: "old-rooms", ReceiptAt: &ack},
		{Writer: "room", Sequence: 3, Transport: "websocket", BeginEvent: 5, EndEvent: 6, Outcome: phaseReceiptReceived, Process: "replacement", ReceiptAt: &ack},
	}}
	probes := map[string]phaseProbeDomain{"rooms": {Samples: []phaseProbeSample{
		phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(1, 1, 2), phaseReceiptTestSample(20, 20, 2),
		phaseReceiptTestSample(21, 21, 4), phaseReceiptTestSample(80, 80, 4), phaseReceiptTestSample(81, 81, 6),
	}}}
	old := []phaseOldPod{{Pod: "old-rooms", UID: "uid-old", GoneAt: phaseReceiptTestTime(70)}}
	got := phaseStopClocks(phaseReceiptTestTime(10), old, phaseCoordinatorClock{Source: "exact fixture"}, probes, []phaseReceiptLedger{ledger})
	if len(got.Actual.Unknown) != 0 || !got.Actual.Earliest.Equal(phaseReceiptTestTime(20)) || !got.Actual.Latest.Equal(phaseReceiptTestTime(21)) {
		t.Errorf("actual origin = %+v, want old room send [20s,21s], not receipt at 90s or replacement at 80s", got.Actual)
	}
	if len(got.Cutoff.Unknown) != 0 || !got.Cutoff.Earliest.Equal(phaseReceiptTestTime(0)) || !got.Cutoff.Latest.Equal(phaseReceiptTestTime(1)) {
		t.Errorf("cutoff origin = %+v, want first room send [0s,1s]", got.Cutoff)
	}
}

func TestPhaseReceiptClocksKeepPossibleLastSendsUnknown(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(20)
	for _, tc := range []struct {
		name    string
		attempt phaseReceipt
		unknown bool
	}{
		{"dropped acknowledgement", phaseReceipt{Transport: "websocket", Outcome: phaseReceiptUnknown, Process: "old"}, true},
		{"received flag without receipt", phaseReceipt{Transport: "http", Outcome: phaseReceiptReceived, Process: "old"}, true},
		{"NATS acknowledgement only", phaseReceipt{Transport: "nats", Outcome: phaseReceiptReceived, ReceiptAt: &ack}, true},
		{"unmatched relay is not replacement", phaseReceipt{Transport: "http-relay", Outcome: phaseReceiptUnknown, Process: "listener", ReceiptAt: &ack}, true},
		{"relay named like old Dispatch is not receipt", phaseReceipt{Transport: "http-relay", Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack}, true},
		{"failed before transport", phaseReceipt{Transport: "http", Outcome: phaseReceiptFailed}, false},
		{"unmapped process remains unknown", phaseReceipt{Transport: "websocket", Outcome: phaseReceiptUnknown, Process: "new"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.attempt.Writer, tc.attempt.Sequence, tc.attempt.BeginEvent, tc.attempt.EndEvent = "sender", 1, 3, 4
			ledger := phaseReceiptLedger{Domain: "run", Attempts: []phaseReceipt{
				{Writer: "replay", Sequence: 1, Transport: "http", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack}, tc.attempt,
			}}
			probes := map[string]phaseProbeDomain{"run": {Samples: []phaseProbeSample{
				phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(1, 1, 2), phaseReceiptTestSample(2, 2, 2), phaseReceiptTestSample(3, 3, 4),
			}}}
			got := phaseStopClocks(phaseReceiptTestTime(10), []phaseOldPod{{Pod: "old", UID: "uid", GoneAt: ack}}, phaseCoordinatorClock{Source: "fixture"}, probes, []phaseReceiptLedger{ledger})
			if (len(got.Actual.Unknown) > 0) != tc.unknown || (len(got.Cutoff.Unknown) > 0) != tc.unknown {
				t.Errorf("origins = %+v, want unknown=%t", got, tc.unknown)
			}
		})
	}
}

func TestPhaseReceiptClockDominanceNeedsFiniteTransportUpperBound(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(100)
	for _, tc := range []struct {
		name    string
		end     uint64
		probes  []phaseProbeSample
		unknown bool
	}{
		{"all async transport joined before confirmed room send", 2, []phaseProbeSample{phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(10, 10, 2)}, false},
		{"async retries still possible", 4, []phaseProbeSample{phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(10, 10, 2)}, true},
		{"unknown transport upper overlaps confirmed send", 2, []phaseProbeSample{phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(30, 30, 2)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := map[string]phaseProbeDomain{
				"run":   {Samples: tc.probes},
				"rooms": {Samples: []phaseProbeSample{phaseReceiptTestSample(20, 20, 0), phaseReceiptTestSample(21, 21, 2)}},
			}
			ledgers := []phaseReceiptLedger{
				{Domain: "run", Attempts: []phaseReceipt{{Writer: "merges", Sequence: 1, Transport: "nats", BeginEvent: 1, EndEvent: tc.end, Outcome: phaseReceiptUnknown, Process: "listener", Error: "consumer not observed"}}},
				{Domain: "rooms", Attempts: []phaseReceipt{{Writer: "room", Sequence: 1, Transport: "websocket", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack}}},
			}
			got := phaseStopClocks(phaseReceiptTestTime(40), []phaseOldPod{{Pod: "old", UID: "uid", GoneAt: ack}}, phaseCoordinatorClock{Source: "fixture"}, probes, ledgers)
			if (len(got.Actual.Unknown) > 0) != tc.unknown || (len(got.Cutoff.Unknown) > 0) != tc.unknown {
				t.Errorf("origins = %+v, want unresolved=%t", got, tc.unknown)
			}
		})
	}
}

func TestPhaseReceiptClockQuantumAndCutoffMembershipAreBounded(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(30)
	probes := map[string]phaseProbeDomain{"rooms": {Samples: []phaseProbeSample{
		phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(1, 1, 2), phaseReceiptTestSample(9, 9, 2), phaseReceiptTestSample(11, 11, 4),
	}}}
	ledger := phaseReceiptLedger{Domain: "rooms", Attempts: []phaseReceipt{
		{Writer: "room", Sequence: 1, Transport: "websocket", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack},
		{Writer: "room", Sequence: 2, Transport: "websocket", BeginEvent: 3, EndEvent: 4, Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack},
	}}
	q := int64(10 * time.Millisecond)
	got := phaseStopClocks(phaseReceiptTestTime(10), []phaseOldPod{{Pod: "old", UID: "uid", GoneAt: ack}}, phaseCoordinatorClock{Source: "centisecond fixture", QuantumNS: q}, probes, []phaseReceiptLedger{ledger})
	if len(got.Actual.Unknown) > 0 || !got.Actual.Earliest.Equal(phaseReceiptTestTime(9)) || !got.Actual.Latest.Equal(phaseReceiptTestTime(11).Add(10*time.Millisecond)) {
		t.Errorf("actual bracket = %+v, want [9,11.01]", got.Actual)
	}
	if len(got.Cutoff.Unknown) > 0 || !got.Cutoff.Earliest.Equal(phaseReceiptTestTime(0)) || !got.Cutoff.Latest.Equal(phaseReceiptTestTime(10).Add(10*time.Millisecond)) || got.QuantumNS != q {
		t.Errorf("cutoff bracket = %+v, want first certainly-before lower 0, possible straddler upper 10.01, quantum %d", got, q)
	}
}

func TestPhaseReceiptClocksRejectIncompleteOrAmbiguousEvidence(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(30)
	old := []phaseOldPod{{Pod: "old", UID: "uid", GoneAt: ack}}
	attempt := phaseReceipt{Writer: "room", Sequence: 1, Transport: "websocket", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptReceived, Process: "old", ReceiptAt: &ack}
	validProbes := map[string]phaseProbeDomain{"rooms": {Samples: []phaseProbeSample{phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(2, 2, 2)}}}
	for _, tc := range []struct {
		name     string
		old      []phaseOldPod
		clock    phaseCoordinatorClock
		probes   map[string]phaseProbeDomain
		attempts []phaseReceipt
	}{
		{"missing inventory", nil, phaseCoordinatorClock{Source: "fixture"}, validProbes, []phaseReceipt{attempt}},
		{"ambiguous pod name", []phaseOldPod{old[0], {Pod: "old", UID: "another", GoneAt: ack}}, phaseCoordinatorClock{Source: "fixture"}, validProbes, []phaseReceipt{attempt}},
		{"missing coordinator clock", old, phaseCoordinatorClock{}, validProbes, []phaseReceipt{attempt}},
		{"missing probes", old, phaseCoordinatorClock{Source: "fixture"}, nil, []phaseReceipt{attempt}},
		{"missing initial sample", old, phaseCoordinatorClock{Source: "fixture"}, map[string]phaseProbeDomain{"rooms": {Samples: []phaseProbeSample{phaseReceiptTestSample(2, 2, 2)}}}, []phaseReceipt{attempt}},
		{"counter goes backwards", old, phaseCoordinatorClock{Source: "fixture"}, map[string]phaseProbeDomain{"rooms": {Samples: []phaseProbeSample{phaseReceiptTestSample(0, 0, 2), phaseReceiptTestSample(2, 2, 1)}}}, []phaseReceipt{attempt}},
		{"duplicate attempt identity", old, phaseCoordinatorClock{Source: "fixture"}, validProbes, []phaseReceipt{attempt, attempt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := phaseStopClocks(phaseReceiptTestTime(10), tc.old, tc.clock, tc.probes, []phaseReceiptLedger{{Domain: "rooms", Attempts: tc.attempts}})
			if len(got.Actual.Unknown) == 0 || len(got.Cutoff.Unknown) == 0 {
				t.Errorf("invalid evidence accepted: %+v", got)
			}
		})
	}
}

func TestPhaseReceiptCollectorKeepsACKSeparateFromTransportInterval(t *testing.T) {
	t.Parallel()
	base := phaseReceiptTestTime(0)
	collector := newPhaseReceiptCollector("rooms")
	first := collector.begin("room", "websocket", "old", "document", base)
	collector.received(first, base.Add(40*time.Second))
	collector.finish(first, base.Add(time.Second), nil)
	second := collector.begin("room", "websocket", "old", "document", base.Add(2*time.Second))
	collector.finish(second, base.Add(3*time.Second), errors.New("connection reset"))
	got := collector.snapshot()
	if got.Domain != "rooms" || len(got.Attempts) != 2 {
		t.Fatalf("ledger = %+v, want received and uncertain failed write", got)
	}
	a, b := got.Attempts[0], got.Attempts[1]
	if a.Sequence != 1 || a.Outcome != phaseReceiptReceived || !a.SendStart.Equal(base) || !a.SendEnd.Equal(base.Add(time.Second)) || a.ReceiptAt == nil || !a.ReceiptAt.Equal(base.Add(40*time.Second)) || a.BeginEvent == 0 || a.EndEvent <= a.BeginEvent {
		t.Errorf("ACK-before-write-return receipt = %+v", a)
	}
	if b.Sequence != 2 || b.Outcome != phaseReceiptUnknown || b.Error != "connection reset" || b.ReceiptAt != nil || b.BeginEvent <= a.EndEvent || b.EndEvent <= b.BeginEvent {
		t.Errorf("failed transport attempt = %+v, want unresolved possible receipt", b)
	}
}

func TestEditorReceiptsBindFIFOACKsToTransportAndUpgradeProcess(t *testing.T) {
	t.Parallel()
	for _, process := range []string{"old-rooms", ""} {
		t.Run("process="+process, func(t *testing.T) {
			served := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				header := http.Header{}
				if process != "" {
					header.Set("X-Dispatch-Process", process)
				}
				conn, err := (&gws.Upgrader{}).Upgrade(w, r, header)
				if err != nil {
					served <- err
					return
				}
				defer func() { _ = conn.Close() }()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				for range 2 {
					if _, _, err := conn.ReadMessage(); err != nil {
						served <- err
						return
					}
				}
				for i := range 3 {
					if _, _, err := conn.ReadMessage(); err != nil {
						served <- err
						return
					}
					if i == 2 {
						continue
					}
					payload := encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarUint(uint64(1 - i)) })
					if err := conn.WriteMessage(gws.BinaryMessage, hocuspocusFrame("document", hocuspocusSyncStatus, payload)); err != nil {
						served <- err
						return
					}
				}
				served <- nil
			}))
			defer server.Close()
			stats := newEditorStats()
			stats.receipts = newPhaseReceiptCollector("rooms")
			conn, err := dialEditor(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "fixture-person", "1",
				&editorDoc{artifactID: "document", anyParagraph: true}, stats)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.close()
			positions := rand.New(rand.NewPCG(1, 2))
			before := time.Now()
			for range 3 {
				if err := conn.send(positions, " word", 0, true, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-served; err != nil {
				t.Fatal(err)
			}
			select {
			case <-conn.ended:
			case <-time.After(5 * time.Second):
				t.Fatal("the editor did not drain the two receipts and closed connection")
			}
			after := time.Now()
			ledger := stats.receipts.snapshot()
			if len(ledger.Attempts) != 3 {
				t.Fatalf("update receipts = %+v, want all three writes", ledger.Attempts)
			}
			for i, attempt := range ledger.Attempts {
				want := phaseReceiptUnknown
				if process != "" && i < 2 {
					want = phaseReceiptReceived
				}
				if attempt.Sequence != uint64(i+1) || attempt.Outcome != want || attempt.Process != process || attempt.BeginEvent == 0 || attempt.EndEvent <= attempt.BeginEvent ||
					attempt.SendStart.Before(before) || attempt.SendEnd.Before(attempt.SendStart) || attempt.SendEnd.After(after) {
					t.Errorf("attempt %d = %+v, want ordered transport interval and %s", i, attempt, want)
				}
				if (attempt.ReceiptAt != nil) != (i < 2) {
					t.Errorf("attempt %d receipt = %v, want receipt only for the two ACKs (accepted and refused)", i, attempt.ReceiptAt)
				}
			}
			stats.mu.Lock()
			acked, refused := stats.acked, stats.refused
			stats.mu.Unlock()
			if acked != 1 || refused != 1 {
				t.Errorf("ACK counts = %d accepted, %d refused; want one each", acked, refused)
			}
			dir := t.TempDir()
			dr := &openDocsDrive{out: dir, stderr: io.Discard, report: openDocsReport{PhaseReceipts: &ledger}}
			if err := dr.write(); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, openDocsReportName))
			if err != nil {
				t.Fatal(err)
			}
			var report openDocsReport
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if report.PhaseReceipts == nil || len(report.PhaseReceipts.Attempts) != 3 || report.PhaseReceipts.Attempts[2].Outcome != phaseReceiptUnknown {
				t.Errorf("open-docs report lost unresolved write: %s", raw)
			}
		})
	}
}

func TestEditorReceiptRejectsMalformedACKWithoutConsumingItsWrite(t *testing.T) {
	t.Parallel()
	at := phaseReceiptTestTime(0)
	stats := newEditorStats()
	stats.receipts = newPhaseReceiptCollector("rooms")
	id := stats.receipts.begin("room", "websocket", "old", "document", at)
	stats.receipts.finish(id, at.Add(time.Second), nil)
	conn := &editorConn{stats: stats, acks: []ackWait{{update: true, inWindow: true, receipt: id}}}
	bad := encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarUint(2) })
	if err := conn.handle(hocuspocusFrame("document", hocuspocusSyncStatus, bad), at.Add(2*time.Second)); err == nil {
		t.Fatal("invalid SyncStatus 2 confirmed receipt")
	}
	if got := stats.receipts.snapshot().Attempts[0]; got.ReceiptAt != nil || got.Outcome != phaseReceiptUnknown {
		t.Errorf("malformed ACK confirmed %+v", got)
	}
	if len(conn.acks) != 1 {
		t.Fatalf("malformed ACK consumed the pending write: %+v", conn.acks)
	}
	good := encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarUint(1) })
	if err := conn.handle(hocuspocusFrame("document", hocuspocusSyncStatus, good), at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := stats.receipts.snapshot().Attempts[0]; got.ReceiptAt == nil || got.Outcome != phaseReceiptReceived {
		t.Errorf("valid ACK failed to confirm the pending write: %+v", got)
	}
}

func TestPhaseProbeGatesSendsAndPersistsItsFinalCounter(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "probe.sock")
	if err := os.WriteFile(path+".final", []byte("18446744073709551615\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop, ready, err := servePhaseProbe(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := os.Stat(path + ".final"); !os.IsNotExist(err) {
		t.Fatalf("stale final was retained: %v", err)
	}
	select {
	case <-ready:
		t.Fatal("producer ready before coordinator sampled it")
	default:
	}
	var first bytes.Buffer
	if err := phaseProbeAnswer([]string{"-socket", path}, strings.NewReader("sample\n"), &first); err != nil {
		t.Fatal(err)
	}
	initial, err := strconv.ParseUint(strings.TrimSpace(first.String()), 10, 64)
	if err != nil {
		t.Fatalf("initial probe = %q: %v", first.String(), err)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("initial sample did not release producer")
	}
	marker := phaseEvent()
	if initial >= marker {
		t.Fatalf("initial counter %d did not precede transport event %d", initial, marker)
	}
	stop()
	var final bytes.Buffer
	if err := phaseProbeAnswer([]string{"-socket", path}, strings.NewReader("terminal\n"), &final); err != nil {
		t.Fatal(err)
	}
	last, err := strconv.ParseUint(strings.TrimSpace(final.String()), 10, 64)
	if err != nil || last < marker {
		t.Errorf("terminal probe after socket closed = %q (%v), want count >= %d", final.String(), err, marker)
	}
	var wrong bytes.Buffer
	if err := phaseProbeAnswer([]string{"-socket", path + "-missing"}, strings.NewReader("sample\n"), &wrong); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(wrong.String(), "error ") {
		t.Errorf("missing producer answered %q, want explicit error", wrong.String())
	}
}

func TestOrdinaryEditorWorkloadAllocatesNoPhaseLedger(t *testing.T) {
	t.Parallel()
	stats := newEditorStats()
	if stats.receipts != nil {
		t.Fatal("ordinary editor stats allocate a phase receipt collector")
	}
	got := (&editorWorkload{stats: stats}).summary(1)
	if got.PhaseReceipts != nil {
		t.Errorf("ordinary editor report carries a phase ledger: %+v", got.PhaseReceipts)
	}
}

func TestPhaseReceiptDominanceIsStrictAndSpecificToEachOldUID(t *testing.T) {
	t.Parallel()
	ack := phaseReceiptTestTime(100)
	for _, tc := range []struct {
		name           string
		candidateUpper int64
		wantUnknown    bool
	}{
		{"strictly earlier", 19, false},
		{"equal upper and lower", 20, true},
		{"overlapping", 21, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := []phaseOldPod{
				{Pod: "api", UID: "api-uid", GoneAt: ack},
				{Pod: "rooms", UID: "rooms-uid", GoneAt: ack},
				{Pod: "no-receipts", UID: "empty-uid", GoneAt: ack},
			}
			probes := map[string]phaseProbeDomain{
				"run":   {Samples: []phaseProbeSample{phaseReceiptTestSample(0, 0, 0), phaseReceiptTestSample(tc.candidateUpper, tc.candidateUpper, 2)}},
				"rooms": {Samples: []phaseProbeSample{phaseReceiptTestSample(20, 20, 0), phaseReceiptTestSample(21, 21, 2), phaseReceiptTestSample(30, 30, 2), phaseReceiptTestSample(31, 31, 4)}},
			}
			ledgers := []phaseReceiptLedger{
				{Domain: "run", Attempts: []phaseReceipt{{Writer: "merges", Sequence: 1, Transport: "nats", BeginEvent: 1, EndEvent: 2, Outcome: phaseReceiptUnknown}}},
				{Domain: "rooms", Attempts: []phaseReceipt{
					{Writer: "api-editor", Sequence: 1, Transport: "websocket", BeginEvent: 1, EndEvent: 2, Process: "api", Outcome: phaseReceiptReceived, ReceiptAt: &ack},
					{Writer: "room-editor", Sequence: 1, Transport: "websocket", BeginEvent: 3, EndEvent: 4, Process: "rooms", Outcome: phaseReceiptReceived, ReceiptAt: &ack},
				}},
			}
			got := phaseStopClocks(phaseReceiptTestTime(40), old, phaseCoordinatorClock{Source: "fixture"}, probes, ledgers)
			api, rooms, empty := got.ByUID["api-uid"], got.ByUID["rooms-uid"], got.ByUID["empty-uid"]
			if (len(api.Actual.Unknown) > 0) != tc.wantUnknown || (len(api.Cutoff.Unknown) > 0) != tc.wantUnknown {
				t.Errorf("API UID = %+v, want unresolved=%t despite later receipt to rooms UID", api, tc.wantUnknown)
			}
			if len(rooms.Actual.Unknown) > 0 || len(rooms.Cutoff.Unknown) > 0 {
				t.Errorf("rooms UID did not use its own strictly later qualifying receipt: %+v", rooms)
			}
			if !strings.Contains(strings.Join(empty.Actual.Unknown, "; "), "no confirmed send to old pod empty-uid") ||
				!strings.Contains(strings.Join(empty.Cutoff.Unknown, "; "), "no confirmed send to old pod empty-uid") {
				t.Errorf("UID without receipt inherited another pod's origin: %+v", empty)
			}
		})
	}
}

func TestReplayReceiptsKeepRedirectedSendsAsUnknownCandidates(t *testing.T) {
	t.Parallel()
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Dispatch-Process", "second-old-pod")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer final.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Dispatch-Process", "first-old-pod")
		http.Redirect(w, r, final.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	a := newAPI(first.URL, "", 1)
	defer a.client.CloseIdleConnections()
	mr := &mixRun{setup: &mixSetup{}, phaseReceipts: newPhaseReceiptCollector("run")}
	mr.send(t.Context(), a, mixRequest{
		entry: &mixEntry{Name: "POST /api/v1/issues"}, method: http.MethodPost,
		path: "/", anonymous: true, body: map[string]string{"title": "redirected"},
	}, false, &requestLoad{recs: newCollector[reqRec](1)})
	ledger := mr.phaseReceipts.snapshot()
	var confirmed, unresolved int
	for _, attempt := range ledger.Attempts {
		switch attempt.Outcome {
		case phaseReceiptReceived:
			confirmed++
			if attempt.Process != "second-old-pod" {
				t.Errorf("final response bound to %q, want second-old-pod", attempt.Process)
			}
		case phaseReceiptUnknown:
			unresolved++
			if attempt.Process != "" || attempt.EndEvent <= attempt.BeginEvent {
				t.Errorf("redirected transport not retained as an unbound interval: %+v", attempt)
			}
		}
	}
	if confirmed != 1 || unresolved != 1 {
		t.Fatalf("redirected HTTP call kept %d confirmed and %d unknown intervals, want one final receipt and one prior-send candidate: %+v", confirmed, unresolved, ledger)
	}
}
