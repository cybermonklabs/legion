package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The report's sections of a run on the cluster copy beside its measures: the layout of its
// Dispatch Deployments (layout.json), the background work at its window's start and end (loadgen
// background's files), its rollout (rollout.json), the 5xx and resets of each minute (summary.json's
// minutes) and each pod of the run the cluster preempted, evicted or lost (disturbed-pods.json).
// replay-mix writes the step files; judge-input carries them in judge-input.json, and the report
// renders each section, or the reason it has none.

// The step files of the copy's layout, its rollout and its stand-ins, which cluster.sh replay-mix
// writes.
const (
	layoutFileName   = "layout.json"
	rolloutFileName  = "rollout.json"
	standInsFileName = "stand-ins.json"
)

// The layouts cluster.sh up --layout names: one Deployment of every role, or the roles apart.
const (
	layoutAll   = "all"
	layoutSplit = "split"
)

// stepLayout is layout.json: the layout the copy ran, each Dispatch Deployment with its roles,
// replicas, pod size (Kubernetes quantities) and pool size settings, and each Dispatch pod the run
// saw with its Deployment and roles.
type stepLayout struct {
	Layout      string             `json:"layout"`
	Deployments []layoutDeployment `json:"deployments"`
	Pods        []layoutPod        `json:"pods"`
}

type layoutDeployment struct {
	Name     string            `json:"name"`
	Roles    []string          `json:"roles"`
	Replicas int               `json:"replicas"`
	CPU      string            `json:"cpu"`
	Memory   string            `json:"memory"`
	Pools    map[string]string `json:"pools"`
}

type layoutPod struct {
	Pod        string   `json:"pod"`
	Deployment string   `json:"deployment"`
	Roles      []string `json:"roles"`
}

// stepRollout is rollout.json: the to-build's migrate Job and when it completed (null for a build
// with no migrate step), and each Dispatch pod of the rollout with its build, its start, and when
// it was ready and deleted (null for not in the run).
type stepRollout struct {
	MigrateJob *rolloutMigrateJob `json:"migrate_job"`
	Pods       []rolloutPod       `json:"pods"`
}

type rolloutMigrateJob struct {
	Name        string    `json:"name"`
	CompletedAt time.Time `json:"completed_at"`
}

type rolloutPod struct {
	Pod        string     `json:"pod"`
	Deployment string     `json:"deployment"`
	Build      string     `json:"build"`
	StartedAt  time.Time  `json:"started_at"`
	ReadyAt    *time.Time `json:"ready_at"`
	DeletedAt  *time.Time `json:"deleted_at"`
}

// readStepLayout reads layout.json, nil for a step without it: a run on no cluster copy, or one
// of a cluster.sh before the layouts.
func readStepLayout(step string) (*stepLayout, error) {
	l, found, err := readStepFile[stepLayout](filepath.Join(step, layoutFileName), "layout", "a layout file", true)
	if err != nil || !found {
		return nil, err
	}
	if l.Layout != layoutAll && l.Layout != layoutSplit {
		return nil, fmt.Errorf("%s names the layout %q, which is neither %s nor %s", filepath.Join(step, layoutFileName), l.Layout, layoutAll, layoutSplit)
	}
	return &l, nil
}

// readStepRollout reads rollout.json, nil for a step without it, a run that rolled no build.
func readStepRollout(step string) (*stepRollout, error) {
	r, found, err := readStepFile[stepRollout](filepath.Join(step, rolloutFileName), "rollout", "a rollout file", true)
	if err != nil || !found {
		return nil, err
	}
	if len(r.Pods) == 0 {
		return nil, fmt.Errorf("%s holds no rollout pod", rolloutFileName)
	}
	return &r, nil
}

// stepStandIns is stand-ins.json: by each stand-in's key, the answer time of each stand-in the copy
// runs in place of a service production calls, and what it served in the window, so the report
// shows what each answered at; a stand-in the run did not start is absent.
type stepStandIns map[string]*standIn

// Decode each key separately so one unread stand-in does not hide the others.
func readStepStandIns(step string) (*stepStandIns, error) {
	path := filepath.Join(step, standInsFileName)
	records, found, err := readStepFile[map[string]json.RawMessage](path, "stand-ins", "a stand-ins file", true)
	if err != nil || !found {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("%s holds no stand-in record", path)
	}
	s := make(stepStandIns, len(records))
	for key, raw := range records {
		var in standIn
		if err := json.Unmarshal(raw, &in); err != nil {
			s[key] = nil
			continue
		}
		if in.Served != nil {
			var fields struct {
				Served map[string]json.RawMessage `json:"served"`
			}
			_ = json.Unmarshal(raw, &fields)
			complete := true
			for _, field := range []string{"alive", "answered", "refused", "abandoned", "failed_publishes"} {
				value, held := fields.Served[field]
				if !held || string(value) == "null" {
					complete = false
				}
			}
			if !complete {
				in.Served = nil
			}
		}
		s[key] = &in
	}
	return &s, nil
}

// stubChatModelChange is main's change that made Define and the command bar answer sooner, their
// model calls no longer thinking before they answer, and stubChatModelChangeLanded the day it
// landed on main: a sample of stub-chat's from an earlier day draws the times production's calls
// took before it.
const (
	stubChatModelChange       = "9e8fc3b87f"
	stubChatModelChangeLanded = "2026-12-20"
)

// stubChatKeys are the keys stand-ins.json names stub-chat's two answer times by: those of its own
// record (-describe).
func stubChatKeys() []string {
	b, _ := json.Marshal(stubChatDescription{})
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(b, &keys)
	return slices.Sorted(maps.Keys(keys))
}

// renderStandInsMarkdown appends the Stand-ins section: each stand-in's answer time and where it
// came from, and what it served in the window, as its line in measures judged it
// (standInMeasure); the samples of stub-chat that predate stubChatModelChange; or the reason there
// is none.
func renderStandInsMarkdown(b *strings.Builder, s *stepStandIns, measures []measure) {
	fmt.Fprint(b, "\n## Stand-ins\n\n")
	if s == nil {
		fmt.Fprintf(b, "Skipped: the step holds no %s, so the run states no stand-in's answer time.\n", standInsFileName)
		return
	}
	fmt.Fprintln(b, "| stand-in | answer time | from | served in the window |")
	fmt.Fprintln(b, "| --- | --- | --- | --- |")
	var before []string
	chatKeys := stubChatKeys()
	for _, key := range slices.Sorted(maps.Keys(*s)) {
		in := (*s)[key]
		if in == nil {
			fmt.Fprintf(b, "| %s | unmeasured | %s holds no readable record | unmeasured |\n", key, standInsFileName)
			continue
		}
		why := in.refusal()
		answer, from := "unmeasured", "stand-ins.json: "+why
		if why == "" {
			answer, from = fmt.Sprintf("the fallback, %s", in.Latency), in.Why
			if in.AnswerTime == standInSample {
				answer = fmt.Sprintf("drawn from a sample: p50 %g s, p95 %g s", in.P50Seconds, in.P95Seconds)
				from = fmt.Sprintf("%d answers of %s, from %s", in.Answers, in.Day, in.Source)
				if slices.Contains(chatKeys, key) && in.Day < stubChatModelChangeLanded {
					before = append(before, fmt.Sprintf("%s (%s)", key, in.Day))
				}
			}
		}
		served := "unmeasured: the judge holds no line of it"
		id := fmt.Sprintf(measureStandInFormat, key)
		if i := slices.IndexFunc(measures, func(m measure) bool { return m.ID == id }); i >= 0 {
			served = fmt.Sprintf("%s: %s", measures[i].State, measures[i].Reason)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", key, answer, strings.ReplaceAll(from, "|", "\\|"), strings.ReplaceAll(served, "|", "\\|"))
	}
	if len(before) > 0 {
		fmt.Fprintf(b, "\nMain's %s, which landed on %s, made Define and the command bar answer sooner: the samples of %s are of a day before it, so these stand-ins answer at the slower times production's calls took then.\n",
			stubChatModelChange, stubChatModelChangeLanded, strings.Join(before, " and "))
	}
}

// reportBackground is the report's background work: the loops' owed work at the window's start
// and at its end, either nil where the run wrote no such file; the pre-window phase, nil for a run
// with none; the window's webhook sender's record, nil for a run without one; and the passes of the
// server's compaction sweep in the window, nil where the judge's input holds no reading of them.
type reportBackground struct {
	Start           *backgroundFile         `json:"start"`
	End             *backgroundFile         `json:"end"`
	Prewindow       *reportPrewindow        `json:"prewindow,omitempty"`
	Webhooks        *webhooksSummary        `json:"webhooks,omitempty"`
	CompactionSweep *compactionSweepReading `json:"compaction_sweep,omitempty"`
}

// renderLayoutMarkdown appends the Layout section: the layout, each Deployment's roles, replicas,
// pod size and pool sizes, and each pod's roles; or the reason there is none.
func renderLayoutMarkdown(b *strings.Builder, l *stepLayout) {
	fmt.Fprint(b, "\n## Layout\n\n")
	if l == nil {
		fmt.Fprintf(b, "Skipped: the step holds no %s, so the run recorded no layout of its Dispatch Deployments.\n", layoutFileName)
		return
	}
	fmt.Fprintf(b, "Layout `%s`.\n\n", l.Layout)
	fmt.Fprintln(b, "| deployment | roles | replicas | CPU | memory | pool sizes |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
	for _, d := range l.Deployments {
		fmt.Fprintf(b, "| %s | %s | %d | %s | %s | %s |\n", d.Name, strings.Join(d.Roles, ","), d.Replicas, d.CPU, d.Memory, poolSettingsText(d.Pools))
	}
	if len(l.Pods) == 0 {
		return
	}
	fmt.Fprintln(b, "\n| pod | deployment | roles |")
	fmt.Fprintln(b, "| --- | --- | --- |")
	for _, p := range l.Pods {
		fmt.Fprintf(b, "| %s | %s | %s |\n", p.Pod, p.Deployment, strings.Join(p.Roles, ","))
	}
}

// poolSettingsText is a Deployment's pool size settings, each setting=value in name order, or the
// defaults when it sets none.
func poolSettingsText(pools map[string]string) string {
	if len(pools) == 0 {
		return "the defaults"
	}
	keys := sortedKeys(pools)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + pools[k]
	}
	return strings.Join(parts, ", ")
}

// renderBackgroundMarkdown appends the Background work section: the multiple, each loop's owed
// work at the window's start and at its end with how the start's count was made, and the passes of
// the server's compaction sweep in the window, then the pre-window phase (renderPrewindowMarkdown);
// or the reason there is none. A loop a file holds unmeasured shows "unmeasured" in place of its
// count, which the file holds as 0, so that no reader takes the loop for one that owed nothing.
func renderBackgroundMarkdown(b *strings.Builder, bg reportBackground) {
	fmt.Fprint(b, "\n## Background work\n\n")
	if bg.Start == nil && bg.End == nil {
		fmt.Fprintf(b, "Skipped: the step holds neither %s nor %s, so the run counted no background work.\n", backgroundStartFile, backgroundEndFile)
		return
	}
	defer renderPrewindowMarkdown(b, bg)
	type row struct {
		unit, how, start, end string
	}
	rows := map[string]*row{}
	var order []string
	add := func(f *backgroundFile, end bool) {
		if f == nil {
			return
		}
		for _, l := range f.Loops {
			r := rows[l.Loop]
			if r == nil {
				r = &row{unit: l.Unit, start: "—", end: "—"}
				rows[l.Loop] = r
				order = append(order, l.Loop)
			}
			cell := fmt.Sprint(l.Owed)
			if l.Unmeasured != "" {
				cell = "unmeasured"
			}
			if !end {
				r.start, r.how = cell, l.How
				continue
			}
			r.end = cell
			if l.Unmeasured != "" && !strings.Contains(r.how, l.Unmeasured) {
				ended := "at the window's end, unmeasured: " + l.Unmeasured
				if r.how == "" {
					r.how = ended
				} else {
					r.how += "; " + ended
				}
			}
		}
	}
	add(bg.Start, false)
	add(bg.End, true)
	switch {
	case bg.Start == nil:
		fmt.Fprintf(b, "The step holds no %s: the owed work at the window's start was not counted.\n\n", backgroundStartFile)
	case bg.End == nil:
		fmt.Fprintf(b, "Multiple %g, counted at %s. The step holds no %s: the owed work at the window's end was not counted.\n\n",
			bg.Start.Multiple, bg.Start.At.UTC().Format(time.RFC3339), backgroundEndFile)
	default:
		fmt.Fprintf(b, "Multiple %g; counted at %s and at %s.\n\n", bg.Start.Multiple, bg.Start.At.UTC().Format(time.RFC3339), bg.End.At.UTC().Format(time.RFC3339))
	}
	fmt.Fprintln(b, "| loop | unit | owed at start | owed at end | how |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- |")
	for _, name := range order {
		r := rows[name]
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", name, r.unit, r.start, r.end, strings.ReplaceAll(r.how, "|", "\\|"))
	}
	fmt.Fprintf(b, "\n%s\n", compactionSweepSentence(bg.CompactionSweep))
	out := bg.End
	if bg.Start != nil {
		out = bg.Start
	}
	if len(out.Out) == 0 {
		return
	}
	fmt.Fprint(b, "\nNot counted, as out of R20:\n\n")
	fmt.Fprintln(b, "| loop | reason |")
	fmt.Fprintln(b, "| --- | --- |")
	for _, o := range out.Out {
		fmt.Fprintf(b, "| %s | %s |\n", o.Loop, strings.ReplaceAll(o.Reason, "|", "\\|"))
	}
}

// compactionSweepSentence says how many passes the server's compaction sweep ran in the window,
// each with its counts or its error, or why that is unmeasured, never a count of 0 in its place.
func compactionSweepSentence(s *compactionSweepReading) string {
	switch {
	case s == nil:
		return "The server's compaction sweep in the window: unmeasured, since the judge's input holds no reading of the Dispatch pods' logs for it."
	case s.Unmeasured != "":
		return "The server's compaction sweep in the window: unmeasured, since " + s.Unmeasured + "."
	case len(s.Passes) == 0:
		return "The server's compaction sweep ran no pass in the window."
	}
	passes := make([]string, len(s.Passes))
	for i, p := range s.Passes {
		at := p.At.UTC().Format(time.RFC3339)
		if p.Error != "" {
			passes[i] = fmt.Sprintf("at %s, failed: %s", at, p.Error)
			continue
		}
		passes[i] = fmt.Sprintf("at %s, %d compacted of %d candidates (%d rows deleted, %d left to the queue, %d forgotten)",
			at, p.Compacted, p.Candidates, p.RowsDeleted, p.LeftToQueue, p.Forgotten)
	}
	noun := "passes"
	if len(s.Passes) == 1 {
		noun = "pass"
	}
	return fmt.Sprintf("The server's compaction sweep ran %d %s in the window: %s.", len(s.Passes), noun, strings.Join(passes, "; "))
}

// renderMinutesMarkdown appends the table of each minute's requests, 5xx answers, resets and other
// requests with no complete answer; or the reason there is none.
func renderMinutesMarkdown(b *strings.Builder, minutes []minuteFailures) {
	fmt.Fprint(b, "\n## 5xx and resets by minute\n\n")
	if len(minutes) == 0 {
		fmt.Fprintln(b, "Skipped: summary.json holds no minutes, so the run recorded no count by minute.")
		return
	}
	fmt.Fprintln(b, "Each request the run sent counts in the minute it began in. A reset is a request whose connection was reset or closed under it; aborted, one that got no complete answer for another cause.")
	fmt.Fprintln(b)
	fmt.Fprintln(b, "| minute | requests | 5xx | resets | aborted |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- |")
	for _, m := range minutes {
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d |\n", m.Minute.UTC().Format(time.RFC3339), m.Requests, m.FiveXX, m.Resets, m.Aborted)
	}
}

// renderRolloutMarkdown appends the Rollout section: the migrate Job and each pod's build, start,
// ready and deletion times, in start order; or the reason there is none.
func renderRolloutMarkdown(b *strings.Builder, r *stepRollout) {
	fmt.Fprint(b, "\n## Rollout\n\n")
	if r == nil {
		fmt.Fprintf(b, "Skipped: the step holds no %s, so the run rolled no build.\n", rolloutFileName)
		return
	}
	if r.MigrateJob == nil {
		fmt.Fprintln(b, "No migrate Job: the to-build's image carries no migrate step.")
	} else {
		fmt.Fprintf(b, "Migrate Job %s completed at %s.\n", r.MigrateJob.Name, r.MigrateJob.CompletedAt.UTC().Format(time.RFC3339))
	}
	at := func(t *time.Time) string {
		if t == nil {
			return "—"
		}
		return t.UTC().Format(time.RFC3339)
	}
	pods := slices.Clone(r.Pods)
	slices.SortStableFunc(pods, func(a, b rolloutPod) int { return a.StartedAt.Compare(b.StartedAt) })
	fmt.Fprintln(b, "\n| pod | deployment | build | started | ready | deleted |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
	for _, p := range pods {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", p.Pod, p.Deployment, p.Build, p.StartedAt.UTC().Format(time.RFC3339), at(p.ReadyAt), at(p.DeletedAt))
	}
}

// disturbedPodsFileName is the record cluster.sh writes, before the run's pods can go, of each pod
// of the run the cluster preempted, evicted or lost (cluster.sh disturbed_pods_json).
const disturbedPodsFileName = "disturbed-pods.json"

// disturbedPodsRecord is disturbed-pods.json: when cluster.sh read the run's pods, why it read no
// pod events where kubectl refused them ("" where it read them), and each disturbance it found.
type disturbedPodsRecord struct {
	ReadAt      time.Time      `json:"read_at"`
	EventsError string         `json:"events_error"`
	Pods        []disturbedPod `json:"pods"`
}

// disturbedPod is one loss of a pod of the run: the pod, its Deployment (or the StatefulSet or Job
// that owns it), its node ("" where neither the pod nor the event names one), the reason and message
// an event or the pod's status gives, the time it gives (nil where it gives none), and which of the
// two it came from, "event" or "status".
type disturbedPod struct {
	Pod        string     `json:"pod"`
	Deployment string     `json:"deployment"`
	Node       string     `json:"node"`
	Reason     string     `json:"reason"`
	Message    string     `json:"message"`
	At         *time.Time `json:"at"`
	From       string     `json:"from"`
}

// Where in its step a disturbance fell: before the measured window, in it, or at or after its end.
const (
	disturbedBefore = "before"
	disturbedWindow = "window"
	disturbedAfter  = "after"
)

// placedDisturbance is a disturbedPod with where in its step it fell: Place; Seconds, its time
// before the window's start, past its start or past its end; and, for one before the window, Span,
// the stretch of the step it fell in (stepSpansBefore). One with no time has no place.
type placedDisturbance struct {
	disturbedPod
	Place   string  `json:"place,omitempty"`
	Seconds float64 `json:"seconds"`
	Span    string  `json:"span,omitempty"`
}

// reportDisturbedPods is the report's Disturbed pods section: when the run's pods were read, why
// their events were not where they were not, and each disturbance placed in the step; or, for a
// step with no record, why it is unmeasured.
type reportDisturbedPods struct {
	ReadAt       *time.Time          `json:"read_at,omitempty"`
	EventsUnread string              `json:"events_unread,omitempty"`
	Pods         []placedDisturbance `json:"pods"`
	Unmeasured   string              `json:"unmeasured,omitempty"`
}

// stepSpan is a stretch of a step before its window, named, up to end.
type stepSpan struct {
	name string
	end  time.Time
}

// stepSpansBefore are the stretches of a step before its window's start ws, in order, each ending
// at a time a file of the step records. With a pre-window phase p: its steps 0 to 2 end at their
// counts (background-before.json, -drain.json and -held.json), step 3 at its last write, steps 4 to
// 6 at the window's start count (start, background-start.json), and step 7 at loadgen run's start
// (meta.json's start); without one, the step's setup ends at that start. The warm-up then ends at
// ws. A time no file holds ends no stretch, so the stretch after it reaches back over it; with no
// start in meta.json the last stretch has no name.
func stepSpansBefore(meta metaFile, p *reportPrewindow, start *backgroundFile, ws time.Time) []stepSpan {
	var spans []stepSpan
	add := func(name string, end time.Time) {
		if !end.IsZero() {
			spans = append(spans, stepSpan{name, end})
		}
	}
	countAt := func(f *backgroundFile) time.Time {
		if f == nil {
			return time.Time{}
		}
		return f.At
	}
	if p != nil {
		add("pre-window phase step 0, or before it", countAt(p.Before))
		add("pre-window phase step 1", countAt(p.Drain))
		add("pre-window phase step 2", countAt(p.Held))
		add("pre-window phase step 3", p.LastWrite)
		add("pre-window phase steps 4 to 6", countAt(start))
		add("pre-window phase step 7", meta.Start)
	} else {
		add("the step's setup, or before it", meta.Start)
	}
	last := "the warm-up"
	if meta.Start.IsZero() {
		last = ""
	}
	return append(spans, stepSpan{last, ws})
}

// placeDisturbance is d placed in its step: before the window [ws, we), in the first of spans that
// ends after it; in the window; or at or after its end.
func placeDisturbance(d disturbedPod, spans []stepSpan, ws, we time.Time) placedDisturbance {
	p := placedDisturbance{disturbedPod: d}
	if d.At == nil {
		return p
	}
	at := *d.At
	switch {
	case at.Before(ws):
		p.Place, p.Seconds = disturbedBefore, ws.Sub(at).Seconds()
		for _, s := range spans {
			if at.Before(s.end) {
				p.Span = s.name
				break
			}
		}
	case at.Before(we):
		p.Place, p.Seconds = disturbedWindow, at.Sub(ws).Seconds()
	default:
		p.Place, p.Seconds = disturbedAfter, at.Sub(we).Seconds()
	}
	return p
}

// readStepDisturbedPods reads disturbed-pods.json, each disturbance placed in the step by spans and
// the window [ws, we); unmeasured, naming the file, for a step without it.
func readStepDisturbedPods(step string, spans []stepSpan, ws, we time.Time) (*reportDisturbedPods, error) {
	rec, found, err := readStepFile[disturbedPodsRecord](filepath.Join(step, disturbedPodsFileName), "disturbed pods", "a disturbed pods record", true)
	if err != nil {
		return nil, err
	}
	if !found {
		return &reportDisturbedPods{Unmeasured: fmt.Sprintf("the step holds no %s, which cluster.sh writes from the run's pods before they can go "+
			"and leaves unwritten, saying so in its log, where kubectl could not list them; a run on no cluster copy has none", disturbedPodsFileName)}, nil
	}
	out := &reportDisturbedPods{EventsUnread: rec.EventsError, Pods: make([]placedDisturbance, 0, len(rec.Pods))}
	if !rec.ReadAt.IsZero() {
		out.ReadAt = &rec.ReadAt
	}
	for _, d := range rec.Pods {
		out.Pods = append(out.Pods, placeDisturbance(d, spans, ws, we))
	}
	return out, nil
}

// where says where in its step p fell.
func (p placedDisturbance) where() string {
	switch p.Place {
	case disturbedWindow:
		return fmt.Sprintf("in the window, at +%.0f s", p.Seconds)
	case disturbedAfter:
		return fmt.Sprintf("after the window, %.0f s past its end", p.Seconds)
	case disturbedBefore:
		w := fmt.Sprintf("before the window, %.0f s before its start", p.Seconds)
		if p.Span != "" {
			w += ", in " + p.Span
		}
		return w
	}
	return "unplaced: the record gives it no time"
}

// renderDisturbedPodsMarkdown appends the Disturbed pods section: each pod of the run the cluster
// preempted, evicted or lost, in time order, with its Deployment, node, reason, message, time and
// where in the step it fell; "None" where the record holds none; and "Unmeasured", with why, for a
// step with no record and, beside the rest, for a pod deleted outright where the run read no pod
// events, which alone name such a pod. Nothing in it is gated.
func renderDisturbedPodsMarkdown(b *strings.Builder, d *reportDisturbedPods) {
	fmt.Fprint(b, "\n## Disturbed pods\n\n")
	switch {
	case d == nil:
		fmt.Fprintln(b, "Unmeasured: the judge's input holds no record of the run's disturbed pods.")
		return
	case d.Unmeasured != "":
		fmt.Fprintf(b, "Unmeasured: %s.\n", d.Unmeasured)
		return
	}
	read, unread := "the run's pods and their events", ""
	if d.EventsUnread != "" {
		read = "the run's pods"
		unread = fmt.Sprintf(" A pod deleted outright, as a taint manager's eviction or a scheduler's preemption deletes it, is unmeasured: "+
			"the namespace's pod events, which alone name it, were not read (%s).", strings.ReplaceAll(d.EventsUnread, "|", "\\|"))
	}
	if d.ReadAt != nil {
		read += " read at " + d.ReadAt.UTC().Format(time.RFC3339)
	}
	if len(d.Pods) == 0 {
		fmt.Fprintf(b, "None: no pod of the run ended Failed or was preempted or evicted, as %s show.%s\n", read, unread)
		return
	}
	fmt.Fprintf(b, "Each pod of the run that ended Failed or was preempted or evicted, as %s show, in time order. "+
		"Nothing here is gated: each line says where in the step its pod was lost.%s\n\n", read, unread)
	pods := slices.Clone(d.Pods)
	slices.SortStableFunc(pods, func(a, b placedDisturbance) int {
		switch {
		case a.At == nil && b.At == nil:
			return strings.Compare(a.Pod, b.Pod)
		case a.At == nil:
			return 1
		case b.At == nil:
			return -1
		}
		return a.At.Compare(*b.At)
	})
	orUnknown := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return strings.ReplaceAll(s, "|", "\\|")
	}
	fmt.Fprintln(b, "| pod | deployment | node | reason | message | at | where |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- |")
	for _, p := range pods {
		at := "—"
		if p.At != nil {
			at = fmt.Sprintf("%s (%s)", p.At.UTC().Format(time.RFC3339), p.From)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s |\n", p.Pod, orUnknown(p.Deployment), orUnknown(p.Node), orUnknown(p.Reason),
			strings.ReplaceAll(p.Message, "|", "\\|"), at, p.where())
	}
}
