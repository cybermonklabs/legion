package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// The pre-window phase's record in a step, which judge-input carries into the report's Background
// work section: phase.json, which cluster.sh replay-mix writes once the phase's step 4 is done; the
// counts loadgen background wrote at steps 0, 1 and 2; the directory of step 3's writes (loadgen
// run's meta.json and summary.json, its merges.json, and loadgen webhooks' record); and
// background-base.json, the start counts of the same phase run at multiple 1, which are each loop's
// base and which replay-mix --background-base puts there. The window's own webhook sender writes
// webhooks.json in the step itself.
const (
	prewindowFile      = "phase.json"
	prewindowWritesDir = "phase"
	backgroundBaseFile = "background-base.json"
)

// prewindowRecord is phase.json: the multiple M, the stated time T of step 3's writes, step 0's
// pending target, state.json's record of the stub embedder's answer time (nil where state.json held
// none), and each api and rooms pod step 4 stopped.
type prewindowRecord struct {
	Multiple     int            `json:"multiple"`
	Duration     string         `json:"duration"`
	EmbedPending int64          `json:"embed_pending"`
	StubEmbed    *standIn       `json:"stub_embed"`
	Pods         []prewindowPod `json:"pods"`
}

// prewindowPod is one pod step 4 stopped: its Deployment, when that Deployment was scaled to 0, and
// the first poll (each second) that found the pod gone, which is no earlier than its stop.
type prewindowPod struct {
	Pod        string    `json:"pod"`
	Deployment string    `json:"deployment"`
	ScaledAt   time.Time `json:"scaled_at"`
	GoneAt     time.Time `json:"gone_at"`
}

// webhooksSummary is what the report gives of a loadgen webhooks record: the sender, the day and
// source of its rates, the day and source of their split by event and action where it is another
// day's, the multiple or copies it sent at, its deliveries and their answers, the arrivals it
// dropped at its in-flight cap, and each event of the day it sent none of, with why.
type webhooksSummary struct {
	From         time.Time      `json:"from"`
	To           time.Time      `json:"to"`
	Source       string         `json:"source"`
	Split        *webhookSplit  `json:"split,omitempty"`
	Hour         string         `json:"hour"`
	RateMultiple float64        `json:"rate_multiple"`
	Copies       int            `json:"copies"`
	Started      time.Time      `json:"started"`
	Ended        time.Time      `json:"ended"`
	LastSent     *time.Time     `json:"last_sent,omitempty"`
	Sent         []webhooksSent `json:"sent"`
	Dropped      int            `json:"dropped"`
	LeftOut      []webhookLeft  `json:"left_out,omitempty"`
	Deliveries   int            `json:"deliveries"`
	Answered     map[string]int `json:"answered"`
}

// backgroundPrewindow is what the start file of a pre-window phase records of it: its stated T, its
// last write (phaseWrites) and each pod step 4 stopped, with its stop's seconds after that write.
// A base made of the file carries them, so the judge holds a run to a base of the same T and
// compares the two runs' latest stops.
type backgroundPrewindow struct {
	Duration  string               `json:"duration"`
	LastWrite time.Time            `json:"last_write"`
	Pods      []reportPrewindowPod `json:"pods"`
}

// reportPrewindow is the report's pre-window phase: phase.json's multiple, T, pending target and
// stub embedder's record; T as step 3's writes measured it and the phase's rate (loadgen run's
// writes, each copy counted, the sender's deliveries and the merges); the phase's last write;
// loadgen background's counts at steps 0, 1 and 2 and the base; each pod's stop measured from the
// last write; and what of the window's measures came from events committed before it.
type reportPrewindow struct {
	Multiple      int      `json:"multiple"`
	Duration      string   `json:"duration"`
	WritesSeconds float64  `json:"writes_seconds"`
	EmbedPending  int64    `json:"embed_pending"`
	StubEmbed     *standIn `json:"stub_embed,omitempty"`
	// Writes is loadgen run's writes offered over the phase, every copy counted, and
	// WritesPerSecond the same over WritesSeconds.
	Writes          int64            `json:"writes"`
	WritesPerSecond float64          `json:"writes_per_second"`
	Webhooks        *webhooksSummary `json:"webhooks,omitempty"`
	Merges          *mergesRecord    `json:"merges,omitempty"`
	// LastWrite is the end of the writes' arrivals or the sender's last delivery, whichever is later:
	// no later than the phase's last write, so each pod's time from it is no shorter than its own.
	LastWrite time.Time            `json:"last_write"`
	Before    *backgroundFile      `json:"before,omitempty"`
	Drain     *backgroundFile      `json:"drain,omitempty"`
	Held      *backgroundFile      `json:"held,omitempty"`
	Base      *backgroundFile      `json:"base,omitempty"`
	Pods      []reportPrewindowPod `json:"pods"`
	Readings  prewindowReadings    `json:"readings"`
}

// reportPrewindowPod is one pod step 4 stopped, with its stop's seconds after the phase's last
// write.
type reportPrewindowPod struct {
	Pod                   string    `json:"pod"`
	Deployment            string    `json:"deployment"`
	GoneAt                time.Time `json:"gone_at"`
	SecondsAfterLastWrite float64   `json:"seconds_after_last_write"`
}

// prewindowReadings names the window's readings that come from events committed before it: each
// outbox oldest-unsent reading in the window older than the time since the window's start, the
// largest of them and the last scrape that took one (Until); and, by path, the live deliveries of
// events committed before the process that delivered them started (liveDeliveryBeforeStartMetric's
// window delta, every Dispatch process having started after the phase's writes), or why the window
// holds no whole delta (FramesUnmeasured).
type prewindowReadings struct {
	OldestUnsent           int                `json:"oldest_unsent"`
	OldestUnsentMaxSeconds float64            `json:"oldest_unsent_max_seconds"`
	Until                  *time.Time         `json:"until,omitempty"`
	Frames                 map[string]float64 `json:"frames,omitempty"`
	FramesUnmeasured       string             `json:"frames_unmeasured,omitempty"`
}

// readStepWebhooks reads a loadgen webhooks record, nil when the step holds none.
func readStepWebhooks(path string) (*webhooksSummary, error) {
	w, found, err := readStepFile[webhooksSummary](path, "webhook sender's record", "a webhook sender's record", true)
	if err != nil || !found {
		return nil, err
	}
	return &w, nil
}

// readPhaseRun reads the pre-window phase's record at path, phase.json, and its step 3 writes'
// directory beside it, for the start file of a run at multiple: a record of another multiple or of
// no T, and a pod with no time it was found gone, are refused by name.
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
	pods, err := podStops(path, rec.Pods, writes.last)
	if err != nil {
		return nil, err
	}
	return &backgroundPrewindow{Duration: rec.Duration, LastWrite: writes.last, Pods: pods}, nil
}

// phaseWrites is what step 3's directory records of the phase's writes: when their arrivals began
// and ended, the webhook sender's record, nil where it holds none, and the phase's last write, the
// later of the arrivals' end and the sender's last delivery: no later than the phase's last write,
// so each pod's time from it is no shorter than its own.
type phaseWrites struct {
	from, to, last time.Time
	sender         *webhooksSummary
}

// readPhaseWrites reads step 3's directory, writes.
func readPhaseWrites(writes string) (phaseWrites, error) {
	meta, err := readStepMeta(writes)
	if err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	var w phaseWrites
	if w.from, w.to, err = stepWindow(meta); err != nil {
		return phaseWrites{}, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	if w.sender, err = readStepWebhooks(filepath.Join(writes, webhooksFile)); err != nil {
		return phaseWrites{}, err
	}
	w.last = w.to
	if w.sender != nil && w.sender.LastSent != nil && w.sender.LastSent.After(w.last) {
		w.last = *w.sender.LastSent
	}
	return w, nil
}

// podStops is each pod of path's record step 4 stopped, with its stop's seconds after last; a pod
// with no time it was found gone is refused by name.
func podStops(path string, pods []prewindowPod, last time.Time) ([]reportPrewindowPod, error) {
	out := make([]reportPrewindowPod, 0, len(pods))
	for _, pod := range pods {
		if pod.GoneAt.IsZero() {
			return nil, fmt.Errorf("%s records the pod %s with no time it was found gone", path, pod.Pod)
		}
		out = append(out, reportPrewindowPod{Pod: pod.Pod, Deployment: pod.Deployment, GoneAt: pod.GoneAt, SecondsAfterLastWrite: pod.GoneAt.Sub(last).Seconds()})
	}
	return out, nil
}

// readStepPrewindow reads the pre-window phase's record of a step: nil for a step without
// phase.json, a run with no phase. A step with phase.json must hold the phase's counts at steps 0,
// 1 and 2 and its writes' meta.json and summary.json, each refused by name when missing; a base file
// must hold start counts at multiple 1, and a stub embedder's record an answer time a run applied.
// window is the window's per-process deltas (sampleWindow).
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
	p := &reportPrewindow{Multiple: rec.Multiple, Duration: rec.Duration, EmbedPending: rec.EmbedPending, StubEmbed: rec.StubEmbed}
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
	sum, err := readStepSummary(writesDir)
	if err != nil {
		return nil, fmt.Errorf("the pre-window phase's writes: %w", err)
	}
	p.WritesSeconds = writes.to.Sub(writes.from).Seconds()
	for _, e := range replayEntries(sum) {
		p.Writes += e.Offered
	}
	p.WritesPerSecond = float64(p.Writes) / p.WritesSeconds
	p.LastWrite, p.Webhooks = writes.last, writes.sender
	merges, mergesFound, err := readStepFile[mergesRecord](filepath.Join(writesDir, mergesFile), "pre-window phase's merges", "a merges record", true)
	if err != nil {
		return nil, err
	}
	if mergesFound {
		p.Merges = &merges
	}
	if p.Pods, err = podStops(path, rec.Pods, p.LastWrite); err != nil {
		return nil, err
	}
	p.Readings = readingsBeforeWindow(procs, window, ws, we)
	return p, nil
}

// readingsBeforeWindow finds the readings of [ws, we] that come from events committed before ws.
// An oldest-unsent reading v taken at t is of an event committed at t − v, before the window when
// that is before ws. Each process counts in liveDeliveryBeforeStartMetric, once its StampWait has
// passed, each delivery of an event committed before it started; the window's delta of it reaches
// each process's final lines, written after the step's drain, so it holds every such delivery of
// the window.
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

// setupOf is step 0's setup wait as the before file records it, or nil.
func setupOf(before *backgroundFile) *backgroundSetup {
	if before == nil {
		return nil
	}
	return before.Setup
}

// renderSetupMarkdown gives step 0's setup wait: each loop it found owing work or setting owed
// documents apart, with what it owed, the documents read, its rate, the time it took and its bound,
// the owed documents it set apart at its start and by their reads, and the reads Dispatch refused.
func renderSetupMarkdown(b *strings.Builder, s *backgroundSetup) {
	switch {
	case s == nil:
		fmt.Fprint(b, "Step 0 ran no setup wait on the work the copy left owed.\n")
		return
	case len(s.Drained) == 0:
		fmt.Fprint(b, "Step 0's setup wait found no loop step 1 drains owing work.\n")
		return
	}
	fmt.Fprintf(b, "Step 0's setup wait drained the work the copy or the setup left owed, on %d api pods:\n\n", s.APIPods)
	for _, d := range s.Drained {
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

// setApartText says how many owed documents a drain set apart at its start, "" for a drain that
// sets none apart. It gives both counts, 0 too, so a reader sees the drain counted them.
func setApartText(deleted, noRow *int64) string {
	if deleted == nil || noRow == nil {
		return ""
	}
	return fmt.Sprintf("%d owed documents were set apart as deleted and %d as having no document row, left to the hourly sweep", *deleted, *noRow)
}

// setApartReadsText names the owed documents a drain's reads set apart, each by id, answer and
// project, "" where they set none apart.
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

// renderPrewindowMarkdown appends the pre-window phase to the Background work section: M, T and the
// phase's rate, step 0's setup wait on the work the copy left owed, its target and the embedding
// queue at steps 0 and 5, the stub embedder's answer time, each loop's B, R, start and end counts
// with its base and its start over its base, step 1's drains with each mark, the owed documents set
// apart and the reads Dispatch refused, each pod's stop after the phase's last write, and the
// readings of events committed before the window; or, with no phase record, why those readings
// are unmeasured.
func renderPrewindowMarkdown(b *strings.Builder, bg reportBackground) {
	p := bg.Prewindow
	fmt.Fprint(b, "\n### Pre-window phase\n\n")
	if p == nil {
		fmt.Fprintf(b, "Unmeasured: the step holds no %s. Whether work was drained, fed or raised before the window is unknown.\n", prewindowFile)
		renderWebhooksMarkdown(b, "The window's webhook sender", bg.Webhooks)
		return
	}
	fmt.Fprintf(b, "Multiple %d. T %s: step 3's writes ran %.0f s, %d writes (every copy counted), %.2f a second.\n", p.Multiple, p.Duration, p.WritesSeconds, p.Writes, p.WritesPerSecond)
	if p.Merges != nil {
		fmt.Fprintf(b, "The merges driver published %d merges at %g a day, each %d times.\n", p.Merges.Merges, p.Merges.PerDay, max(p.Merges.Copies, 1))
	}
	renderSetupMarkdown(b, setupOf(p.Before))
	fmt.Fprintf(b, "Step 0 waited for the embedding queue to come down to %d pending rows. %s\n", p.EmbedPending, stubEmbedSentence(p.StubEmbed))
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
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", l, classOf(bg, p, l), countOf(p.Before, l), countOf(p.Held, l), start, countOf(bg.End, l), countOf(base, l), ratio)
	}
	renderBackgroundPartsMarkdown(b, bg, p, base)
	if p.Drain != nil && len(p.Drain.Drained) > 0 {
		fmt.Fprintln(b, "\nStep 1's drains:\n\n| loop | owed at its start | left | waited | bound | how |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
		for _, d := range p.Drain.Drained {
			fmt.Fprintf(b, "| %s | %d | %d | %.0f s | %.0f s | %s |\n", d.Loop, d.OwedAtStart, d.Left, d.WaitedSeconds, d.BoundSeconds, strings.ReplaceAll(d.How, "|", "\\|"))
		}
		for _, d := range p.Drain.Drained {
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
	fmt.Fprintf(b, "\nStep 4 stopped every api and rooms pod at once. The phase's last write is taken at %s (the end of its writes' arrivals or the sender's last delivery), and each stop at the first poll that found the pod gone, so each time is no shorter than the pod's own.\n\n", p.LastWrite.UTC().Format(time.RFC3339))
	fmt.Fprintln(b, "| pod | deployment | gone at | seconds after the last write |")
	fmt.Fprintln(b, "| --- | --- | --- | --- |")
	for _, pod := range p.Pods {
		fmt.Fprintf(b, "| %s | %s | %s | %.0f |\n", pod.Pod, pod.Deployment, pod.GoneAt.UTC().Format(time.RFC3339), pod.SecondsAfterLastWrite)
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

// stubEmbedSentence is the stub embedder's answer time as state.json recorded it for the phase.
func stubEmbedSentence(in *standIn) string {
	switch {
	case in == nil:
		return "The run's state.json held no record of the stub embedder's answer time."
	case in.AnswerTime == standInSample:
		return fmt.Sprintf("The stub embedder's answer time, as state.json records it: drawn from a sample, p50 %g s, p95 %g s, of %d answers on %s, from %s.",
			in.P50Seconds, in.P95Seconds, in.Answers, in.Day, in.Source)
	}
	return fmt.Sprintf("The stub embedder's answer time, as state.json records it: the fallback, %s (%s).", in.Latency, in.Why)
}

// renderWebhooksMarkdown appends what a webhook sender sent and where its rates came from, or
// nothing for a run with no such sender.
func renderWebhooksMarkdown(b *strings.Builder, title string, w *webhooksSummary) {
	if w == nil {
		return
	}
	at := fmt.Sprintf("at %g times the day's rate", w.RateMultiple)
	if w.Copies > 0 {
		at = fmt.Sprintf("each delivery %d times", w.Copies)
	}
	fmt.Fprintf(b, "\n%s (loadgen webhooks): %d deliveries %s, hour %s, from %s to %s. Rates: %s, %s to %s.",
		title, w.Deliveries, at, w.Hour, w.Started.UTC().Format(time.RFC3339), w.Ended.UTC().Format(time.RFC3339),
		w.Source, w.From.UTC().Format(time.RFC3339), w.To.UTC().Format(time.RFC3339))
	if w.Split != nil {
		fmt.Fprintf(b, " Split by event and action: %s, %s to %s, %d lines.", w.Split.Source, w.Split.From.UTC().Format(time.RFC3339), w.Split.To.UTC().Format(time.RFC3339), w.Split.Lines)
	}
	fmt.Fprintf(b, " It dropped %d deliveries at its cap of %d in flight.", w.Dropped, webhookInflight)
	if len(w.LeftOut) == 0 {
		fmt.Fprint(b, " It left out no event of the day's record.")
	} else {
		left := make([]string, len(w.LeftOut))
		for i, l := range w.LeftOut {
			left[i] = fmt.Sprintf("%s (%d deliveries that day: %s)", l.Event, l.Deliveries, l.Why)
		}
		fmt.Fprintf(b, " It left out these events of the day's record: %s.", strings.Join(left, "; "))
	}
	fmt.Fprintln(b, "\n\n| event | action | sent | answered |")
	fmt.Fprintln(b, "| --- | --- | --- | --- |")
	for _, s := range w.Sent {
		answers := make([]string, 0, len(s.Answered))
		for _, status := range sortedKeys(s.Answered) {
			answers = append(answers, fmt.Sprintf("%s %d", status, s.Answered[status]))
		}
		fmt.Fprintf(b, "| %s | %s | %d | %s |\n", s.Event, s.Action, s.Sent, strings.Join(answers, ", "))
	}
}

// prewindowBase is the counts each loop's start is held to and where they came from: the base file,
// the start counts of the same phase at multiple 1, or a run's own start counts at multiple 1 where
// the step holds no base file; nil where a run above multiple 1 has none.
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

// loopsInOrder is every loop the phase's files and the window's count, in the order the step-0 file
// lists them, then each the start file adds.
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

// classOf is the loop's class as the first file that names it gives it.
func classOf(bg reportBackground, p *reportPrewindow, loop string) string {
	for _, f := range []*backgroundFile{bg.Start, p.Before, p.Held, bg.End} {
		if l := loopOf(f, loop); l != nil && l.Class != "" {
			return l.Class
		}
	}
	return "—"
}

// loopOf is f's count of loop, nil when f is nil or holds none.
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

// owedOf is f's owed work of loop, false when f holds no measured count of it.
func owedOf(f *backgroundFile, loop string) (int64, bool) {
	l := loopOf(f, loop)
	if l == nil || l.Unmeasured != "" {
		return 0, false
	}
	return l.Owed, true
}

// countOf is f's count of loop as a cell: the count, "unmeasured", or "—" where f holds none.
func countOf(f *backgroundFile, loop string) string {
	l := loopOf(f, loop)
	switch {
	case l == nil:
		return "—"
	case l.Unmeasured != "":
		return "unmeasured"
	}
	return fmt.Sprint(l.Owed)
}
