package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const (
	prewindowFile       = "phase.json"
	prewindowWritesDir  = "phase"
	prewindowRoomsFile  = "phase-rooms.json"
	prewindowLegionFile = "phase-legion.json"
	backgroundBaseFile  = "background-base.json"
)

type prewindowRecord struct {
	Multiple      int                         `json:"multiple"`
	Duration      string                      `json:"duration"`
	EmbedPending  int64                       `json:"embed_pending"`
	EmbedFloor    int64                       `json:"embed_floor"`
	EmbedFloorWhy string                      `json:"embed_floor_why"`
	StubEmbed     *standIn                    `json:"stub_embed"`
	Cutoff        time.Time                   `json:"cutoff"`
	Clock         phaseCoordinatorClock       `json:"clock"`
	ReceiptProbes map[string]phaseProbeDomain `json:"receipt_probes"`
	Pods          []prewindowPod              `json:"pods"`
}

type prewindowPod struct {
	Pod           string    `json:"pod"`
	UID           string    `json:"uid"`
	Deployment    string    `json:"deployment"`
	ScaledAt      time.Time `json:"scaled_at"`
	LastPresentAt time.Time `json:"last_present_at"`
	GoneAt        time.Time `json:"gone_at"`
}

type webhooksSummary struct {
	From          time.Time           `json:"from"`
	To            time.Time           `json:"to"`
	Source        string              `json:"source"`
	Split         *webhookSplit       `json:"split,omitempty"`
	Hour          string              `json:"hour"`
	Peak          *webhooksPeak       `json:"peak,omitempty"`
	RateMultiple  float64             `json:"rate_multiple"`
	PlannedRate   float64             `json:"planned_per_second,omitempty"`
	Share         float64             `json:"share,omitempty"`
	Copies        int                 `json:"copies"`
	Started       time.Time           `json:"started"`
	PlannedUntil  *time.Time          `json:"planned_until,omitempty"`
	Ended         time.Time           `json:"ended"`
	LastSent      *time.Time          `json:"last_sent,omitempty"`
	PhaseReceipts *phaseReceiptLedger `json:"phase_receipts,omitempty"`
	Sent          []webhooksSent      `json:"sent"`
	Dropped       int                 `json:"dropped"`
	MaxInFlight   int                 `json:"max_in_flight,omitempty"`
	LeftOut       []webhookLeft       `json:"left_out,omitempty"`
	Attempts      int                 `json:"attempts"`
	Acked         int                 `json:"acked"`
	WritesUnknown bool                `json:"-"`
	Deliveries    int                 `json:"deliveries"`
	Answered      map[string]int      `json:"answered"`
	Minutes       []webhooksMinute    `json:"minutes,omitempty"`
	Waiting       *webhooksWaiting    `json:"waiting,omitempty"`
}

func (w *webhooksSummary) UnmarshalJSON(data []byte) error {
	type wire webhooksSummary
	var rec struct {
		*wire
		Attempts *int `json:"attempts"`
	}
	rec.wire = (*wire)(w)
	if err := json.Unmarshal(data, &rec); err != nil {
		return err
	}
	w.WritesUnknown = rec.Attempts == nil
	if rec.Attempts != nil {
		w.Attempts = *rec.Attempts
	} else {
		w.Attempts = w.Deliveries
	}
	return nil
}

type backgroundPrewindow struct {
	Duration   string               `json:"duration"`
	LastWrite  time.Time            `json:"last_write"`
	Cutoff     time.Time            `json:"cutoff"`
	StopClocks phaseClockOrigins    `json:"stop_clocks"`
	Pods       []reportPrewindowPod `json:"pods"`
}

type reportPrewindow struct {
	Multiple            int                         `json:"multiple"`
	Duration            string                      `json:"duration"`
	WritesSeconds       float64                     `json:"writes_seconds"`
	EmbedPending        int64                       `json:"embed_pending"`
	EmbedFloor          int64                       `json:"embed_floor"`
	EmbedFloorWhy       string                      `json:"embed_floor_why,omitempty"`
	StubEmbed           *standIn                    `json:"stub_embed,omitempty"`
	Offered             int64                       `json:"offered"`
	Sent                int64                       `json:"sent"`
	OfferedPerSecond    float64                     `json:"offered_per_second"`
	SentPerSecond       float64                     `json:"sent_per_second"`
	Entries             []replayEntryCounts         `json:"entries"`
	ShortEntries        []shortEntry                `json:"short_entries,omitempty"`
	Unmeasured          bool                        `json:"unmeasured"`
	Webhooks            *webhooksSummary            `json:"webhooks,omitempty"`
	Merges              *mergesRecord               `json:"merges,omitempty"`
	MergesWritesUnknown bool                        `json:"merges_writes_unknown,omitempty"`
	LastWrite           time.Time                   `json:"last_write"`
	Cutoff              time.Time                   `json:"cutoff"`
	StopClocks          phaseClockOrigins           `json:"stop_clocks"`
	ReceiptLedgers      []phaseReceiptLedger        `json:"receipt_ledgers"`
	Clock               phaseCoordinatorClock       `json:"clock"`
	ReceiptProbes       map[string]phaseProbeDomain `json:"receipt_probes"`
	Before              *backgroundFile             `json:"before,omitempty"`
	Drain               *backgroundFile             `json:"drain,omitempty"`
	Held                *backgroundFile             `json:"held,omitempty"`
	Base                *backgroundFile             `json:"base,omitempty"`
	Pods                []reportPrewindowPod        `json:"pods"`
	Readings            prewindowReadings           `json:"readings"`
	Rooms               *prewindowRooms             `json:"rooms,omitempty"`
}

type prewindowRooms struct {
	Multiple            int               `json:"multiple"`
	Sockets             int               `json:"sockets"`
	BySize              prewindowRoomPick `json:"by_size"`
	Fallback            prewindowRoomPick `json:"fallback"`
	HoldingAt           string            `json:"holding_at"`
	StoppedAt           time.Time         `json:"stopped_at"`
	RoomsAtStop         int               `json:"rooms_at_stop"`
	SocketsAtStop       int               `json:"sockets_at_stop"`
	PossibleRoomsAtStop int               `json:"possible_rooms_at_stop"`
	Unmeasured          string            `json:"unmeasured,omitempty"`
}

type prewindowRoomPick struct {
	Rooms    int   `json:"rooms"`
	Bytes    int64 `json:"bytes"`
	Smallest int64 `json:"smallest"`
	Largest  int64 `json:"largest"`
}

func (r *prewindowRoomPick) add(bytes int64) {
	if r.Rooms == 0 || bytes < r.Smallest {
		r.Smallest = bytes
	}
	r.Largest = max(r.Largest, bytes)
	r.Rooms++
	r.Bytes += bytes
}

func (r prewindowRoomPick) text(what string) string {
	if r.Rooms == 0 {
		return "none " + what
	}
	return fmt.Sprintf("%d %s (%d to %d bytes, %d in all)", r.Rooms, what, r.Smallest, r.Largest, r.Bytes)
}

func readPrewindowRooms(step string, stoppedAt time.Time, clock phaseCoordinatorClock, probes phaseProbeDomain) (*prewindowRooms, error) {
	path := filepath.Join(step, prewindowRoomsFile)
	drive, found, err := readStepFile[openDocsReport](path, "pre-window phase's rooms", "an open-documents drive report", true)
	if err != nil || !found {
		return nil, err
	}
	switch {
	case drive.HoldingAt == nil:
		return nil, fmt.Errorf("%s is the report of a drive whose sockets never all synced (holding_at null): the pre-window phase holds its rooms only once every socket has synced", path)
	case stoppedAt.IsZero():
		return nil, fmt.Errorf("%s records the phase's rooms, and %s records no stop of the api and rooms pods, at which they are counted", path, prewindowFile)
	}
	rooms := &prewindowRooms{Multiple: drive.Multiple, HoldingAt: *drive.HoldingAt, StoppedAt: stoppedAt}
	for _, doc := range drive.Documents {
		var stored int64
		if doc.StoredBytes != nil {
			stored = *doc.StoredBytes
		}
		switch doc.Pick {
		case openDocsPickSize:
			rooms.BySize.add(stored)
		case openDocsPickFallback:
			rooms.Fallback.add(stored)
		default:
			return nil, fmt.Errorf("%s holds document %s picked %q, not by size or from the fallback list", path, doc.ID, doc.Pick)
		}
		rooms.Sockets += doc.Sockets
	}
	probe := newPhaseProbeClock(probes, time.Duration(max(clock.QuantumNS, 0)))
	if len(drive.Sockets) > 0 && len(probes.Samples) == 0 {
		rooms.Unmeasured = prewindowFile + " holds no receipt_probes.rooms causal snapshots, so no connection edge can be placed on the coordinator clock"
	}
	sockets, docs, possible := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, socket := range drive.Sockets {
		connected, maybe, why := socket.phaseConnectedAt(stoppedAt, probe)
		if why != "" && rooms.Unmeasured == "" {
			rooms.Unmeasured = why
		}
		if maybe {
			possible[socket.Doc] = true
		}
		if connected {
			sockets[socket.Caller], docs[socket.Doc] = true, true
		}
	}
	rooms.SocketsAtStop, rooms.RoomsAtStop, rooms.PossibleRoomsAtStop = len(sockets), len(docs), len(possible)
	return rooms, nil
}

func (s openDocsReportSocket) phaseConnectedAt(at time.Time, clock phaseProbeClock) (bool, bool, string) {
	if clock.problem != "" {
		return false, true, clock.problem
	}
	if s.OpenedEvent == 0 || (s.Closed != "" && s.ClosedEvent == 0) {
		return false, true, "socket " + s.Caller + " holds no causal connection-edge events on the coordinator clock"
	}
	opened := clock.bracket(s.OpenedEvent, s.OpenedEvent)
	if !opened.lowerKnown || !opened.upperKnown {
		return false, true, "socket " + s.Caller + " has no causal bracket of its connection opening"
	}
	if opened.lower.After(at.Add(clock.quantum)) {
		return false, false, ""
	}
	openedBefore := !opened.upper.After(at)
	if s.Closed == "" {
		return openedBefore, true, ""
	}
	closed := clock.bracket(s.ClosedEvent, s.ClosedEvent)
	if !closed.lowerKnown || !closed.upperKnown {
		return false, true, "socket " + s.Caller + " has no causal bracket of its connection closing"
	}
	if !closed.upper.After(at) {
		return false, false, ""
	}
	return openedBefore && closed.lower.After(at.Add(clock.quantum)), true, ""
}

type reportPrewindowPod struct {
	Pod                string          `json:"pod"`
	UID                string          `json:"uid"`
	ScaledAt           time.Time       `json:"scaled_at"`
	Deployment         string          `json:"deployment"`
	LastPresentAt      time.Time       `json:"last_present_at"`
	GoneAt             time.Time       `json:"gone_at"`
	StopAfterLastWrite *phaseStopDelay `json:"stop_after_last_write,omitempty"`
}

type phaseStopDelay struct {
	LowSeconds  float64 `json:"low_seconds"`
	HighSeconds float64 `json:"high_seconds"`
}

type prewindowReadings struct {
	OldestUnsent           int                `json:"oldest_unsent"`
	OldestUnsentMaxSeconds float64            `json:"oldest_unsent_max_seconds"`
	Until                  *time.Time         `json:"until,omitempty"`
	Frames                 map[string]float64 `json:"frames,omitempty"`
	FramesUnmeasured       string             `json:"frames_unmeasured,omitempty"`
}

func readStepWebhooks(path string) (*webhooksSummary, error) {
	w, found, err := readStepFile[webhooksSummary](path, "webhook sender's record", "a webhook sender's record", true)
	if err != nil || !found {
		return nil, err
	}
	return &w, nil
}

func readPhaseRun(path string, multiple float64) (*backgroundPrewindow, error) {
	rec, _, err := readStepFile[prewindowRecord](path, "-phase-record", "a pre-window phase file", false)
	if err != nil {
		return nil, err
	}
	switch {
	case float64(rec.Multiple) != multiple:
		return nil, fmt.Errorf("-phase-record %s records the phase at multiple %d, and -multiple is %g", path, rec.Multiple, multiple)
	case rec.Duration == "":
		return nil, fmt.Errorf("-phase-record %s records no T, the time of the phase's writes", path)
	}
	writes, err := readPhaseWrites(filepath.Join(filepath.Dir(path), prewindowWritesDir))
	if err != nil {
		return nil, err
	}
	pods, err := podStops(path, rec.Pods)
	if err != nil {
		return nil, err
	}
	clocks, _, err := readPhaseStopClocks(filepath.Dir(path), rec, writes)
	if err != nil {
		return nil, err
	}
	setPodStopDelays(pods, clocks)
	return &backgroundPrewindow{Duration: rec.Duration, LastWrite: writes.last, Pods: pods,
		Cutoff: rec.Cutoff, StopClocks: clocks}, nil
}

type phaseWrites struct {
	from, to, last      time.Time
	sum                 summary
	merges              *mergesRecord
	mergesWritesUnknown bool
	short               []shortEntry
	sender              *webhooksSummary
}

func readPhaseWrites(writes string) (phaseWrites, error) {
	meta, err := readStepMeta(writes)
	if err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	var w phaseWrites
	if w.from, w.to, err = stepWindow(meta); err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	if w.sum, err = readStepSummary(writes); err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	if w.short, err = shortEntriesOf(w.sum.Mix); err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	for _, part := range []string{partMerges, partWebhooks} {
		if slices.Contains(w.sum.Parts, part) {
			if missing := unwrittenFiles(writes, part); len(missing) > 0 {
				return phaseWrites{}, fmt.Errorf("the pre-window phase's writes declare %s, and %s holds no %s", part, writes, strings.Join(missing, ", "))
			}
		}
	}
	merges, found, err := readStepFile[mergesRecord](filepath.Join(writes, mergesFile), "pre-window phase's merges", "a merges record", true)
	if err != nil {
		return phaseWrites{}, err
	}
	if found {
		w.merges = &merges
		written, _, err := readStepFile[struct {
			Written *int `json:"written"`
		}](filepath.Join(writes, mergesFile), "pre-window phase's merge writes", "a merges record", false)
		if err != nil {
			return phaseWrites{}, err
		}
		w.mergesWritesUnknown = written.Written == nil
	}
	if w.sender, err = readStepWebhooks(filepath.Join(writes, webhooksFile)); err != nil {
		return phaseWrites{}, err
	}
	replaySent := w.sum.Requests.Sent > 0 || w.sum.Requests.Answered > 0
	if w.sum.Mix != nil {
		replaySent = replaySent || slices.ContainsFunc(w.sum.Mix.Entries, func(e mixEntryRecord) bool { return e.Sent > 0 })
	}
	type send struct {
		file     string
		at       *time.Time
		observed bool
	}
	sends := [3]send{{summaryFileName, w.sum.Requests.LastSent, replaySent}}
	if w.merges != nil {
		sends[1] = send{mergesFile, w.merges.LastSent, w.merges.Acked > 0}
	}
	if w.sender != nil {
		answered := false
		for _, entry := range w.sender.Sent {
			for status, count := range entry.Answered {
				answered = answered || (status != "error" && count > 0)
			}
		}
		sends[2] = send{webhooksFile, w.sender.LastSent, answered}
	}
	for _, sent := range sends {
		if (sent.at == nil && sent.observed) || (sent.at != nil && sent.at.IsZero()) {
			return phaseWrites{}, fmt.Errorf("the pre-window phase's writes in %s hold %s without a valid last_sent transport-write timestamp", writes, sent.file)
		}
		if sent.at != nil && sent.at.After(w.last) {
			w.last = *sent.at
		}
	}
	return w, nil
}

func podStops(path string, pods []prewindowPod) ([]reportPrewindowPod, error) {
	out := make([]reportPrewindowPod, 0, len(pods))
	for _, pod := range pods {
		if pod.GoneAt.IsZero() {
			return nil, fmt.Errorf("%s records the pod %s with no time it was found gone", path, pod.Pod)
		}
		out = append(out, reportPrewindowPod{Pod: pod.Pod, UID: pod.UID, Deployment: pod.Deployment, ScaledAt: pod.ScaledAt,
			LastPresentAt: pod.LastPresentAt, GoneAt: pod.GoneAt})
	}
	return out, nil
}

func setPodStopDelays(pods []reportPrewindowPod, clocks phaseClockOrigins) {
	for i := range pods {
		pod := &pods[i]
		origin := prewindowUIDOrigin(clocks, pod.UID, false)
		if pod.LastPresentAt.IsZero() || pod.GoneAt.IsZero() || prewindowOriginUnknown(origin) != "" {
			continue
		}
		low, high := prewindowDelayBounds(*pod, origin, clocks.QuantumNS)
		pod.StopAfterLastWrite = &phaseStopDelay{LowSeconds: low.Seconds(), HighSeconds: high.Seconds()}
	}
}

func readStepPrewindow(step string, procs []dispatchProcess, window windowSeries, ws, we time.Time) (*reportPrewindow, error) {
	path := filepath.Join(step, prewindowFile)
	rec, found, err := readStepFile[prewindowRecord](path, "pre-window phase", "a pre-window phase file", true)
	if err != nil || !found {
		return nil, err
	}
	if rec.Multiple < 1 {
		return nil, fmt.Errorf("%s names the multiple %d, not a whole number of at least 1", path, rec.Multiple)
	}
	if rec.StubEmbed != nil {
		if why := rec.StubEmbed.refusal(); why != "" {
			return nil, fmt.Errorf("%s: the stub embedder's record %s", path, why)
		}
	}
	p := &reportPrewindow{Multiple: rec.Multiple, Duration: rec.Duration, EmbedPending: rec.EmbedPending, EmbedFloor: rec.EmbedFloor, EmbedFloorWhy: rec.EmbedFloorWhy, StubEmbed: rec.StubEmbed}
	for _, f := range []struct {
		name  string
		phase string
		into  **backgroundFile
	}{
		{backgroundBeforeFile, backgroundPhaseBefore, &p.Before},
		{backgroundDrainFile, backgroundPhaseDrain, &p.Drain},
		{backgroundHeldFile, backgroundPhaseHeld, &p.Held},
		{backgroundBaseFile, backgroundPhaseStart, &p.Base},
	} {
		got, err := readBackgroundFile(step, f.name)
		if err != nil {
			return nil, err
		}
		switch {
		case got == nil && f.name == backgroundBaseFile:
			continue
		case got == nil:
			return nil, fmt.Errorf("%s records a pre-window phase, and the step holds no %s, its counts at the phase %s", path, f.name, f.phase)
		case got.Phase != f.phase:
			return nil, fmt.Errorf("%s holds the counts of phase %q, not %s", filepath.Join(step, f.name), got.Phase, f.phase)
		case f.name == backgroundBaseFile && got.Multiple != 1:
			return nil, fmt.Errorf("%s holds start counts at multiple %g: a loop's base is its start count at multiple 1", filepath.Join(step, f.name), got.Multiple)
		}
		*f.into = got
	}
	writesDir := filepath.Join(step, prewindowWritesDir)
	writes, err := readPhaseWrites(writesDir)
	if err != nil {
		return nil, err
	}
	p.WritesSeconds = writes.to.Sub(writes.from).Seconds()
	p.Entries, p.ShortEntries = replayEntries(writes.sum), writes.short
	p.Unmeasured = writes.sum.Mix != nil && writes.sum.Mix.Unmeasured
	for _, e := range p.Entries {
		p.Offered += e.Offered
		p.Sent += e.Sent
	}
	p.OfferedPerSecond = float64(p.Offered) / p.WritesSeconds
	p.SentPerSecond = float64(p.Sent) / p.WritesSeconds
	p.LastWrite, p.Merges, p.Webhooks = writes.last, writes.merges, writes.sender
	p.MergesWritesUnknown = writes.mergesWritesUnknown
	if p.Pods, err = podStops(path, rec.Pods); err != nil {
		return nil, err
	}
	p.Readings = readingsBeforeWindow(procs, window, ws, we)
	var stoppedAt time.Time
	for _, pod := range rec.Pods {
		if stoppedAt.IsZero() || pod.ScaledAt.Before(stoppedAt) {
			stoppedAt = pod.ScaledAt
		}
	}
	if p.Rooms, err = readPrewindowRooms(step, stoppedAt, rec.Clock, rec.ReceiptProbes["rooms"]); err != nil {
		return nil, err
	}
	if p.StopClocks, p.ReceiptLedgers, err = readPhaseStopClocks(step, rec, writes); err != nil {
		return nil, err
	}
	setPodStopDelays(p.Pods, p.StopClocks)
	p.Cutoff = rec.Cutoff
	p.Clock, p.ReceiptProbes = rec.Clock, rec.ReceiptProbes
	return p, nil
}

func readingsBeforeWindow(procs []dispatchProcess, window windowSeries, ws, we time.Time) prewindowReadings {
	var r prewindowReadings
	for _, p := range procs {
		for _, s := range p.Scrapes {
			if s.At.Before(ws) || s.At.After(we) {
				continue
			}
			for key, v := range s.Series {
				if name, _ := splitMetricKey(key); name != outbox.OldestUnsentMetric || !s.At.Add(-time.Duration(v*float64(time.Second))).Before(ws) {
					continue
				}
				r.OldestUnsent++
				r.OldestUnsentMaxSeconds = max(r.OldestUnsentMaxSeconds, v)
				if r.Until == nil || s.At.After(*r.Until) {
					at := s.At
					r.Until = &at
				}
			}
		}
	}
	if window.Unmeasured {
		r.FramesUnmeasured = window.Reason
		return r
	}
	r.Frames = map[string]float64{}
	for key, v := range window.Delta {
		if name, labels := splitMetricKey(key); name == liveDeliveryBeforeStartMetric {
			r.Frames[labels["path"]] += v
		}
	}
	return r
}

func setupOf(before *backgroundFile) *backgroundSetup {
	if before == nil {
		return nil
	}
	return before.Setup
}

func renderSetupMarkdown(b *strings.Builder, s *backgroundSetup) {
	switch {
	case s == nil:
		fmt.Fprint(b, "Step 0 ran no setup wait on the work the copy left owed.\n")
		return
	case !slices.ContainsFunc(s.Drained, func(d backgroundDebt) bool { return d.Skipped == "" }):
		fmt.Fprint(b, "Step 0's setup wait found no loop the pre-window phase feeds owing work.\n")
		if len(s.Drained) == 0 {
			return
		}
		fmt.Fprint(b, "\n")
	default:
		fmt.Fprintf(b, "Step 0's setup wait drained the work the copy or the setup left owed, on %d api pods:\n\n", s.APIPods)
	}
	for _, d := range s.Drained {
		if d.Skipped != "" {
			fmt.Fprintf(b, "- %s: not drained: %s.\n", d.Loop, d.Skipped)
			continue
		}
		owed := fmt.Sprintf("%d %s owed at its start", d.OwedAtStart, d.Unit)
		if d.Mark != nil {
			owed += fmt.Sprintf(", at or below id %d", *d.Mark)
		}
		if d.Read > 0 {
			owed += fmt.Sprintf(" (%d read through Dispatch, %d refused)", d.Read, d.ReadFailed)
		}
		line := fmt.Sprintf("- %s: %s.", d.Loop, owed)
		if d.OwedAtStart > 0 {
			line = fmt.Sprintf("- %s: %s, began draining after %.0f s, %d left a minute later, %.2f a second, 0 after %.0f s of its %.0f s bound.",
				d.Loop, owed, d.DrainStartSeconds, d.AfterMinute, d.RatePerSecond, d.WaitedSeconds, d.BoundSeconds)
		}
		if apart := setApartText(d.OwedDeleted, d.OwedNoRow); apart != "" {
			line += " " + apart + "."
		}
		if byReads := setApartReadsText(d.SetApartCount, d.SetApart); byReads != "" {
			line += " " + byReads + "."
		}
		if d.ReadFailed > 0 {
			line += " Of its reads, " + refusals(d.ReadFailed, d.Refused) + "."
		}
		fmt.Fprintln(b, line)
	}
	fmt.Fprint(b, "\n")
}

func setApartText(deleted, noRow *int64) string {
	if deleted == nil || noRow == nil {
		return ""
	}
	return fmt.Sprintf("%d owed documents were set apart as deleted and %d as having no document row, left to the hourly sweep", *deleted, *noRow)
}

func setApartReadsText(count int, kept []setApartRead) string {
	if count == 0 {
		return ""
	}
	named := make([]string, len(kept))
	for i, s := range kept {
		if s.Answer == http.StatusNotFound {
			named[i] = fmt.Sprintf("%s (404 in project %s, which the reader does not see)", s.ID, s.Project)
		} else {
			named[i] = fmt.Sprintf("%s (%d in project %s: deleted)", s.ID, s.Answer, s.Project)
		}
	}
	first := ""
	if count > len(kept) {
		first = fmt.Sprintf(", the first %d", len(kept))
	}
	return fmt.Sprintf("%d owed documents were set apart by their reads, left to the hourly sweep%s: %s", count, first, strings.Join(named, ", "))
}

func renderPrewindowMarkdown(b *strings.Builder, bg reportBackground) {
	p := bg.Prewindow
	fmt.Fprint(b, "\n### Pre-window phase\n\n")
	if p == nil {
		if bg.PrewindowNotPart != "" {
			fmt.Fprintf(b, "It is %s.\n", bg.PrewindowNotPart)
		} else {
			fmt.Fprintf(b, "Unmeasured: the step holds no %s. Whether work was drained, fed or raised before the window is unknown.\n", prewindowFile)
		}
		renderWebhooksMarkdown(b, "The window's webhook sender", bg.Webhooks)
		return
	}
	fmt.Fprintf(b, "Multiple %d. T %s: step 3's replay ran %.0f s, %d offers (every copy counted), %.2f offered a second; %d transport-confirmed sends, %.2f sent a second.\n",
		p.Multiple, p.Duration, p.WritesSeconds, p.Offered, p.OfferedPerSecond, p.Sent, p.SentPerSecond)
	fmt.Fprintln(b, "Neither offers nor transport-confirmed sends prove committed writes.")
	if len(p.Entries) > 0 {
		fmt.Fprintln(b, "\n| phase replay entry | offered | sent | answered | dropped |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- |")
		var incomplete []string
		for _, e := range p.Entries {
			fmt.Fprintf(b, "| %s | %d | %d | %d | %d |\n", strings.ReplaceAll(e.Entry, "|", "\\|"), e.Offered, e.Sent, e.Answered, e.Dropped)
			if e.Sent < e.Offered {
				incomplete = append(incomplete, fmt.Sprintf("%s sent %d of %d offered", e.Entry, e.Sent, e.Offered))
			}
		}
		if len(incomplete) > 0 {
			fmt.Fprintf(b, "\nPhase traffic is incomplete: %s.\n", strings.Join(incomplete, "; "))
		}
	}
	if p.Unmeasured {
		fmt.Fprintln(b, "The phase replay records its traffic as unmeasured.")
	}
	if m := p.Merges; m != nil {
		if p.MergesWritesUnknown {
			fmt.Fprintf(b, "The merges driver recorded %d successful fake notifications and %d planned envelopes; its legacy record has no confirmed publication-write count.\n", m.Merges, m.Envelopes)
		} else {
			fmt.Fprintf(b, "The merges driver recorded %d merge attempts, %d successful fake notifications, %d planned envelopes, %d complete publication writes including retransmissions, and %d acknowledgements at %g merges a day, each %d times.\n",
				m.Attempts, m.Merges, m.Envelopes, m.Written, m.Acked, m.PerDay, max(m.Copies, 1))
		}
	}
	stopRan := prewindowStopRan(p.Cutoff, len(p.Pods))
	if !stopRan {
		fmt.Fprintln(b, "The phase ran no step 4: it held no documents open and stopped no api or rooms pod, so it records no rooms and no pod stop.")
	} else if r := p.Rooms; r != nil {
		fmt.Fprintf(b, "Rooms: loadgen open-docs held the reading's documents %d times, %s and %s, with %d sockets, every one synced at %s; "+
			"as step 4 stopped the api and rooms pods, at %s, %d of the %d rooms and %d of the %d sockets were connected.\n",
			r.Multiple, r.BySize.text("by the reading's sizes"), r.Fallback.text("from the copy's documents that hold a mention or an ask block, whatever their size"), r.Sockets,
			r.HoldingAt, r.StoppedAt.UTC().Format(time.RFC3339Nano), r.RoomsAtStop, r.BySize.Rooms+r.Fallback.Rooms, r.SocketsAtStop, r.Sockets)
		if r.Unmeasured != "" {
			fmt.Fprintf(b, "Room coverage is unmeasured: %s.\n", r.Unmeasured)
		} else if r.PossibleRoomsAtStop > r.RoomsAtStop {
			fmt.Fprintf(b, "Causal connection-edge uncertainty permits %d rooms at the first scale; only %d are certain.\n", r.PossibleRoomsAtStop, r.RoomsAtStop)
		}
	} else {
		fmt.Fprintf(b, "Rooms: the step holds no %s, so the rooms the phase held are unrecorded.\n", prewindowRoomsFile)
	}
	renderSetupMarkdown(b, setupOf(p.Before))
	floor := ""
	if p.EmbedFloorWhy != "" {
		floor = fmt.Sprintf("; floor %d: %s", p.EmbedFloor, p.EmbedFloorWhy)
	}
	fmt.Fprintf(b, "Step 0 waited for the embedding queue to come down to %d pending rows%s. %s\n", p.EmbedPending, floor, stubEmbedSentence(p.StubEmbed))
	if p.Before != nil && p.Before.Embedding != nil {
		fmt.Fprintf(b, "Embedding queue at step 0: %d pending, %d embedded.\n", p.Before.Embedding.Pending, p.Before.Embedding.Embedded)
	}
	if bg.Start != nil && bg.Start.EmbeddingAtRaise != nil {
		fmt.Fprintf(b, "Embedding queue at step 5, before the raise: %d pending, %d embedded.\n", bg.Start.EmbeddingAtRaise.Pending, bg.Start.EmbeddingAtRaise.Embedded)
	}
	base, baseFrom := prewindowBase(bg)
	switch {
	case base == nil:
		fmt.Fprintf(b, "\nNo base: the step holds no %s, the start counts of the same phase at multiple 1.\n", backgroundBaseFile)
	case base.Prewindow == nil:
		fmt.Fprintf(b, "\nEach loop's base is %s, which records no T.\n", baseFrom)
	default:
		fmt.Fprintf(b, "\nEach loop's base is %s, counted after a phase of T %s.\n", baseFrom, base.Prewindow.Duration)
	}
	fmt.Fprintln(b, "\n| loop | class | B (step 0) | R (step 2) | start (step 6) | end | base | start ÷ base |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, l := range bg.loopsInOrder(p) {
		start := countOf(bg.Start, l)
		ratio := "—"
		if b0, ok := owedOf(base, l); ok && b0 > 0 {
			if s, ok := owedOf(bg.Start, l); ok {
				ratio = fmt.Sprintf("%.2f", float64(s)/float64(b0))
			}
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", l, loopClassOf(bg, p, l), countOf(p.Before, l), countOf(p.Held, l), start, countOf(bg.End, l), countOf(base, l), ratio)
	}
	for _, l := range bg.loopsInOrder(p) {
		for _, f := range []*backgroundFile{p.Before, p.Held, bg.Start, bg.End, base} {
			if loop := loopOf(f, l); loop != nil && loop.Inactive != "" {
				fmt.Fprintf(b, "\n%s is inactive where a count says so: neither covered nor drained, since %s.\n", l, loop.Inactive)
				break
			}
		}
	}
	renderBackgroundPartsMarkdown(b, bg, p, base)
	if p.Drain != nil && len(p.Drain.Drained) > 0 {
		fmt.Fprintln(b, "\nStep 1's drains:\n\n| loop | owed at its start | left | waited | bound | how |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
		for _, d := range p.Drain.Drained {
			if d.Skipped != "" {
				fmt.Fprintf(b, "| %s | — | — | — | — | not drained: %s |\n", d.Loop, strings.ReplaceAll(d.Skipped, "|", "\\|"))
				continue
			}
			left := fmt.Sprintf("%d", d.Left)
			if d.FinalUnconfirmed {
				left = fmt.Sprintf("unconfirmed (last read %d at %.0f s)", d.Left, d.WaitedSeconds)
			}
			fmt.Fprintf(b, "| %s | %d | %s | %.0f s | %.0f s | %s |\n", d.Loop, d.OwedAtStart, left, d.WaitedSeconds, d.BoundSeconds, strings.ReplaceAll(d.How, "|", "\\|"))
		}
		for _, d := range p.Drain.Drained {
			if d.FinalUnconfirmed {
				fmt.Fprintf(b, "\n%s at step 1: final count unconfirmed; the total bound left no final read.\n", d.Loop)
			}
			if d.Mark != nil && d.WrittenDuring != nil {
				fmt.Fprintf(b, "\n%s drained the %d rows at or below id %d, the largest at step 1's start; %d rows were written past it during step 1.\n", d.Loop, d.OwedAtStart, *d.Mark, *d.WrittenDuring)
			}
			if apart := setApartText(d.OwedDeleted, d.OwedNoRow); apart != "" {
				fmt.Fprintf(b, "\n%s at step 1's start: %s.\n", d.Loop, apart)
			}
			if byReads := setApartReadsText(d.SetApartCount, d.SetApart); byReads != "" {
				fmt.Fprintf(b, "\n%s at step 1: %s.\n", d.Loop, byReads)
			}
			if d.ReadFailed > 0 {
				fmt.Fprintf(b, "\n%s at step 1: of its reads, %s.\n", d.Loop, refusals(d.ReadFailed, d.Refused))
			}
			if d.Unread > 0 {
				fmt.Fprintf(b, "\n%s at step 1: %d of its owed documents were not read by its bound.\n", d.Loop, d.Unread)
			}
		}
	}
	if stopRan {
		fmt.Fprintf(b, "\nStep 4's common pre-scale cutoff is %s. Each old pod's stop lies between the API read that last found its captured UID present and the read that first found it absent, including both reads and polling uncertainty. Both receipt-confirmed send clocks are required; the recorded transport-only last_sent at %s is informational, not a stop-clock origin.\n\n",
			p.Cutoff.UTC().Format(time.RFC3339Nano), p.LastWrite.UTC().Format(time.RFC3339Nano))
		fmt.Fprintf(b, "Run-wide Actual-send origin: %s. Cutoff-send origin: %s. The paired 60-second lines use the maxima of every captured UID's qualified origin bounds and retain every UID's unknowns. Each 120-second line uses its own UID's origin.\n\n",
			prewindowOriginText(prewindowRunOrigin(p.StopClocks, p.Pods, false)), prewindowOriginText(prewindowRunOrigin(p.StopClocks, p.Pods, true)))
		fmt.Fprintf(b, "Coordinator clock: %s; timestamp quantum %d ns. Send and connection-edge intervals come from causal probe event snapshots, not producer wall clocks.\n\n", p.Clock.Source, p.StopClocks.QuantumNS)
		fmt.Fprintln(b, "| pod | UID | deployment | scaled at | last present | first absent | actual-send delay | cutoff-send delay |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- |")
		for _, pod := range p.Pods {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", pod.Pod, pod.UID, pod.Deployment,
				pod.ScaledAt.UTC().Format(time.RFC3339Nano), pod.LastPresentAt.UTC().Format(time.RFC3339Nano), pod.GoneAt.UTC().Format(time.RFC3339Nano),
				prewindowDelayText(pod, prewindowUIDOrigin(p.StopClocks, pod.UID, false), p.StopClocks.QuantumNS),
				prewindowDelayText(pod, prewindowUIDOrigin(p.StopClocks, pod.UID, true), p.StopClocks.QuantumNS))
		}
		attempts, received, failed, unknown := 0, 0, 0, 0
		for _, ledger := range p.ReceiptLedgers {
			for _, attempt := range ledger.Attempts {
				attempts++
				switch attempt.Outcome {
				case phaseReceiptReceived:
					received++
				case phaseReceiptFailed:
					failed++
				default:
					unknown++
				}
			}
		}
		fmt.Fprintf(b, "\nWriter receipt evidence: %d attempts, %d recorded received, %d proven not sent, %d unresolved. Receipt ledgers retain the process, UID, send intervals, receipt timestamps and errors; a replacement-pod send updates neither old-pod origin.\n",
			attempts, received, failed, unknown)
	}
	renderWebhooksMarkdown(b, "Step 3's webhook sender", p.Webhooks)
	renderWebhooksMarkdown(b, "The window's webhook sender", bg.Webhooks)
	r := p.Readings
	fmt.Fprint(b, "\nEvents committed before the window: ")
	if r.Until == nil {
		fmt.Fprint(b, "no oldest-unsent reading of the window names an event older than the window.")
	} else {
		fmt.Fprintf(b, "%d oldest-unsent readings of the window, the largest %.0f s, name an event committed before it, the last at %s.",
			r.OldestUnsent, r.OldestUnsentMaxSeconds, r.Until.UTC().Format(time.RFC3339))
	}
	const frames = " Live deliveries of events committed before the process that delivered them started"
	paths := sortedKeys(r.Frames)
	switch {
	case r.FramesUnmeasured != "":
		fmt.Fprintf(b, "%s: unmeasured, since %s.\n", frames, r.FramesUnmeasured)
	case len(paths) == 0:
		fmt.Fprintf(b, "%s: not counted, since the window's deltas hold no %s (a build that does not export it).\n", frames, liveDeliveryBeforeStartMetric)
	default:
		counts := make([]string, len(paths))
		for i, path := range paths {
			counts[i] = fmt.Sprintf("%.0f on the %s path", r.Frames[path], path)
		}
		fmt.Fprintf(b, "%s (%s over the window): %s. The live delivery measure holds them too, each timed from its event's created_at.\n",
			frames, liveDeliveryBeforeStartMetric, strings.Join(counts, ", "))
	}
}

func renderBackgroundPartsMarkdown(b *strings.Builder, bg reportBackground, p *reportPrewindow, base *backgroundFile) {
	printed := false
	for _, name := range bg.loopsInOrder(p) {
		parts := map[string]string{}
		for _, file := range []*backgroundFile{p.Before, p.Held, base, bg.Start, bg.End} {
			if loop := loopOf(file, name); loop != nil {
				for _, part := range loop.Parts {
					parts[part.Name] = part.Unit
				}
			}
		}
		for _, part := range sortedKeys(parts) {
			if !printed {
				fmt.Fprintln(b, "\nInput-debt components are counted separately, not as distinct issue recomputations. A workflow issue whose plan and run both changed is counted once.")
				fmt.Fprintln(b, "\n| loop | input debt | unit | B | R | base | start | end |")
				fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- |")
				printed = true
			}
			cell := func(file *backgroundFile) string {
				if loop := loopOf(file, name); loop != nil && loop.Unmeasured == "" {
					for _, count := range loop.Parts {
						if count.Name == part {
							return fmt.Sprint(count.Owed)
						}
					}
				}
				return "—"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", name, part, parts[part],
				cell(p.Before), cell(p.Held), cell(base), cell(bg.Start), cell(bg.End))
		}
	}
}

func stubEmbedSentence(in *standIn) string {
	switch {
	case in == nil:
		return "The run's state.json held no record of the stub embedder's answer time."
	case in.AnswerTime == standInSample:
		return fmt.Sprintf("The stub embedder's answer time, as state.json records it: drawn from a sample, p50 %g s, p95 %g s, of %d answers on %s, from %s.",
			in.P50Seconds, in.P95Seconds, in.Answers, in.Day, in.Source)
	}
	return fmt.Sprintf("The stub embedder's answer time, as state.json records it: the fallback, %s (%s).", in.fallbackTime(), in.Why)
}

func (w *webhooksSummary) planText() string {
	at := fmt.Sprintf("at %g times the day's rate", w.RateMultiple)
	if w.Share > 0 {
		at += fmt.Sprintf(" and a share of %g of that", w.Share)
	}
	if w.Copies > 1 {
		at = fmt.Sprintf("each delivery %d times", w.Copies)
	}
	return at + ", hour " + w.Peak.named(w.Hour)
}

func renderWebhooksMarkdown(b *strings.Builder, title string, w *webhooksSummary) {
	if w == nil {
		return
	}
	counts := fmt.Sprintf("%d attempts, %d complete delivery writes, %d acknowledgements", w.Attempts, w.Deliveries, w.Acked)
	if w.WritesUnknown {
		counts = fmt.Sprintf("%d legacy delivery attempts, confirmed writes and acknowledgements unknown", w.Attempts)
	}
	fmt.Fprintf(b, "\n%s (loadgen webhooks): %s %s, from %s to %s. Rates: %s, %s to %s.",
		title, counts, w.planText(), w.Started.UTC().Format(time.RFC3339), w.Ended.UTC().Format(time.RFC3339),
		w.Source, w.From.UTC().Format(time.RFC3339), w.To.UTC().Format(time.RFC3339))
	if w.Split != nil {
		fmt.Fprintf(b, " Split by event and action: %s, %s to %s, %d lines.", w.Split.Source, w.Split.From.UTC().Format(time.RFC3339), w.Split.To.UTC().Format(time.RFC3339), w.Split.Lines)
	}
	if w.PlannedUntil != nil {
		fmt.Fprintf(b, " It planned deliveries until %s.", w.PlannedUntil.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(b, " It dropped %d deliveries at its cap of %d in flight.", w.Dropped, cmp.Or(w.MaxInFlight, webhookUnrecordedMaxInFlight))
	if len(w.LeftOut) == 0 {
		fmt.Fprint(b, " It left out no event of the day's record.")
	} else {
		left := make([]string, len(w.LeftOut))
		for i, l := range w.LeftOut {
			left[i] = fmt.Sprintf("%s (%d deliveries that day: %s)", l.Event, l.Deliveries, l.Why)
		}
		fmt.Fprintf(b, " It left out these events of the day's record: %s.", strings.Join(left, "; "))
	}
	fmt.Fprintln(b, "\n\n| event | action | attempts | complete writes | acknowledged | answered |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
	for _, s := range w.Sent {
		answers := make([]string, 0, len(s.Answered))
		for _, status := range sortedKeys(s.Answered) {
			answers = append(answers, fmt.Sprintf("%s %d", status, s.Answered[status]))
		}
		writes, acked, attempts := fmt.Sprint(s.Sent), fmt.Sprint(s.Acked), s.Attempts
		if w.WritesUnknown {
			writes, acked, attempts = "unknown", "unknown", s.Sent
		}
		fmt.Fprintf(b, "| %s | %s | %d | %s | %s | %s |\n", s.Event, s.Action, attempts, writes, acked, strings.Join(answers, ", "))
	}
	renderWebhooksWaitingMarkdown(b, w.Waiting)
}

func prewindowBase(bg reportBackground) (*backgroundFile, string) {
	p := bg.Prewindow
	switch {
	case p == nil:
		return nil, ""
	case p.Base != nil:
		return p.Base, backgroundBaseFile + ", the start counts of the phase at multiple 1"
	case p.Multiple == 1 && bg.Start != nil:
		return bg.Start, "this run's own start counts, at multiple 1"
	}
	return nil, ""
}

func (bg reportBackground) loopsInOrder(p *reportPrewindow) []string {
	var names []string
	for _, f := range []*backgroundFile{p.Before, p.Held, bg.Start, bg.End} {
		if f == nil {
			continue
		}
		for _, l := range f.Loops {
			if !slices.Contains(names, l.Loop) {
				names = append(names, l.Loop)
			}
		}
	}
	return names
}

func loopClassOf(bg reportBackground, p *reportPrewindow, loop string) string {
	class := "—"
	for _, f := range []*backgroundFile{bg.Start, p.Before, p.Held, bg.End} {
		switch l := loopOf(f, loop); {
		case l == nil:
		case l.Class != "":
			return l.Class
		case l.Inactive != "":
			class = "inactive"
		}
	}
	return class
}

func loopOf(f *backgroundFile, loop string) *backgroundLoop {
	if f == nil {
		return nil
	}
	for i := range f.Loops {
		if f.Loops[i].Loop == loop {
			return &f.Loops[i]
		}
	}
	return nil
}

func owedOf(f *backgroundFile, loop string) (int64, bool) {
	l := loopOf(f, loop)
	if l == nil || l.Unmeasured != "" || l.Inactive != "" {
		return 0, false
	}
	return l.Owed, true
}

func countOf(f *backgroundFile, loop string) string {
	l := loopOf(f, loop)
	switch {
	case l == nil:
		return "—"
	case l.Unmeasured != "":
		return "unmeasured"
	case l.Inactive != "":
		return "inactive"
	}
	return fmt.Sprint(l.Owed)
}

func readPhaseStopClocks(step string, rec prewindowRecord, writes phaseWrites) (phaseClockOrigins, []phaseReceiptLedger, error) {
	rooms, found, err := readStepFile[openDocsReport](filepath.Join(step, prewindowRoomsFile), "pre-window phase's room receipts", "an open-documents drive report", true)
	if err != nil {
		return phaseClockOrigins{}, nil, err
	}
	legion, legionFound, err := readStepFile[phaseWriterRecord](filepath.Join(step, prewindowLegionFile), "pre-window phase's Legion receipts", "a phase writer record", true)
	if err != nil {
		return phaseClockOrigins{}, nil, err
	}
	old := make([]phaseOldPod, 0, len(rec.Pods))
	for _, pod := range rec.Pods {
		old = append(old, phaseOldPod{Pod: pod.Pod, UID: pod.UID, GoneAt: pod.GoneAt})
	}
	ledgers := make([]phaseReceiptLedger, 0, 5)
	var missing []string
	add := func(name, domain string, ledger *phaseReceiptLedger, active bool) {
		if ledger == nil {
			missing = append(missing, name+" holds no phase_receipts ledger")
			return
		}
		if active && len(ledger.Attempts) == 0 {
			missing = append(missing, name+" records writer activity but its phase_receipts ledger holds no attempts")
		}
		if ledger.Domain != domain {
			missing = append(missing, name+" records receipt domain "+ledger.Domain+", not "+domain)
		}
		if probe, ok := rec.ReceiptProbes[domain]; !ok || probe.Source == "" || len(probe.Samples) == 0 {
			missing = append(missing, prewindowFile+" holds no receipt_probes."+domain+" causal snapshots for "+name)
		}
		ledgers = append(ledgers, *ledger)
	}
	replayActive := writes.sum.Requests.LastSent != nil || writes.sum.Requests.Sent > 0 || writes.sum.Requests.Answered > 0
	for _, route := range writes.sum.Requests.Routes {
		replayActive = replayActive || route.Count > 0
	}
	if writes.sum.Mix != nil {
		replayActive = replayActive || slices.ContainsFunc(writes.sum.Mix.Entries, func(e mixEntryRecord) bool { return e.Sent > 0 })
	}
	add(filepath.Join(prewindowWritesDir, summaryFileName), "run", writes.sum.Requests.PhaseReceipts, replayActive)
	if writes.merges != nil {
		add(filepath.Join(prewindowWritesDir, mergesFile), "run", writes.merges.PhaseReceipts,
			writes.merges.LastSent != nil || writes.merges.Attempts > 0 || writes.merges.Envelopes > 0 || writes.merges.Written > 0)
	}
	if writes.sender != nil {
		add(filepath.Join(prewindowWritesDir, webhooksFile), "webhooks", writes.sender.PhaseReceipts,
			writes.sender.LastSent != nil || writes.sender.Attempts > 0 || writes.sender.Deliveries > 0 || len(writes.sender.Answered) > 0)
	}
	if found {
		add(prewindowRoomsFile, "rooms", rooms.PhaseReceipts, rooms.Updates.Sent > 0 || rooms.Updates.Acknowledged > 0)
	} else {
		missing = append(missing, "the phase holds no "+prewindowRoomsFile+" receipt evidence")
	}
	if legionFound {
		add(prewindowLegionFile, "legion", legion.PhaseReceipts, legion.Attempts > 0 || legion.LastSent != nil)
		if legion.PhaseReceipts != nil && !legion.PhaseReceipts.tailClosed() {
			missing = append(missing, prewindowLegionFile+" holds no joined publisher-tail end, so Legion reconnect retransmissions remain possible")
		}
	} else {
		missing = append(missing, "the phase holds no "+prewindowLegionFile+" receipt evidence")
	}
	clocks := phaseStopClocks(rec.Cutoff, old, rec.Clock, rec.ReceiptProbes, ledgers)
	clocks.Actual.Unknown = append(slices.Clone(missing), clocks.Actual.Unknown...)
	clocks.Cutoff.Unknown = append(slices.Clone(missing), clocks.Cutoff.Unknown...)
	for uid, origins := range clocks.ByUID {
		origins.Actual.Unknown = append(slices.Clone(missing), origins.Actual.Unknown...)
		origins.Cutoff.Unknown = append(slices.Clone(missing), origins.Cutoff.Unknown...)
		clocks.ByUID[uid] = origins
	}
	return clocks.bounded(), ledgers, nil
}

func prewindowOriginText(origin phaseClockOrigin) string {
	if why := prewindowOriginUnknown(origin); why != "" {
		return "unmeasured: " + why
	}
	return fmt.Sprintf("[%s, %s]", origin.Earliest.UTC().Format(time.RFC3339Nano), origin.Latest.UTC().Format(time.RFC3339Nano))
}

func prewindowDelayText(pod reportPrewindowPod, origin phaseClockOrigin, quantumNS int64) string {
	if pod.LastPresentAt.IsZero() || pod.GoneAt.IsZero() {
		return "unmeasured: no last-presence/first-absence stop evidence"
	}
	if why := prewindowOriginUnknown(origin); why != "" {
		return "unmeasured: " + why
	}
	low, high := prewindowDelayBounds(pod, origin, quantumNS)
	return fmt.Sprintf("[%s, %s]", low, high)
}
