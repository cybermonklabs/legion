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

const (
	layoutFileName   = "layout.json"
	rolloutFileName  = "rollout.json"
	standInsFileName = "stand-ins.json"
)

const (
	layoutAll   = "all"
	layoutSplit = "split"
)

type stepLayout struct {
	Layout      string             `json:"layout"`
	Deployments []layoutDeployment `json:"deployments"`
	Listener    *layoutListener    `json:"listener,omitempty"`
	Pods        []layoutPod        `json:"pods"`
}

// layoutListener is the size of the run's one listener pod, which takes the sessions and the webhooks. A
// larger load takes a larger pod, so the result names the size beside production's one pod.
type layoutListener struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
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

type stepStandIns map[string]*standIn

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

const (
	stubChatModelChange       = "9e8fc3b87f"
	stubChatModelChangeLanded = "2026-12-20"
)

func stubChatKeys() []string {
	b, _ := json.Marshal(stubChatDescription{})
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(b, &keys)
	return slices.Sorted(maps.Keys(keys))
}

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
			if in.AnswerTime == standInListener {
				answer, from = "the real listener's answer", in.Sessions.says()
			}
			if in.AnswerTime == standInSample {
				answer = fmt.Sprintf("drawn from a sample: p50 %g s, p95 %g s", in.P50Seconds, in.P95Seconds)
				from = fmt.Sprintf("%d answers of %s, from %s", in.Answers, in.Day, in.Source)
				if in.Why != "" {
					from += "; " + in.Why
				}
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

type reportBackground struct {
	Start            *backgroundFile         `json:"start"`
	End              *backgroundFile         `json:"end"`
	Prewindow        *reportPrewindow        `json:"prewindow,omitempty"`
	PrewindowNotPart string                  `json:"prewindow_not_part,omitempty"`
	Webhooks         *webhooksSummary        `json:"webhooks,omitempty"`
	CIRecords        *ciRecordsRecord        `json:"ci_records,omitempty"`
	CompactionSweep  *compactionSweepReading `json:"compaction_sweep,omitempty"`
	UpkeepRecount    *upkeepRecountReading   `json:"upkeep_recount,omitempty"`
	OneSourceSeed    *copyOneSourceSeed      `json:"one_source_seed,omitempty"`
	Work             *backgroundWork         `json:"work,omitempty"`
	LateJobs         *lateJobsHour           `json:"late_jobs,omitempty"`
	KeywordIndex     *keywordIndexReading    `json:"keyword_index,omitempty"`
}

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
	if l.Listener == nil {
		fmt.Fprintf(b, "\nThe step's %s holds no size of the listener.\n", layoutFileName)
	} else {
		fmt.Fprintf(b, "\nThe sessions and the webhooks go to one listener pod of %s CPU and %s.\n", l.Listener.CPU, l.Listener.Memory)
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

// owedLoop is what one background loop owed before and after the measured window. A cell is a count, or
// says that the loop was unmeasured, inactive or not counted at that end.
type owedLoop struct {
	Loop  string `json:"loop"`
	Unit  string `json:"unit"`
	Start string `json:"start"`
	End   string `json:"end"`
	How   string `json:"how"`
}

func (bg reportBackground) owedLoops() []owedLoop {
	var rows []owedLoop
	for at, f := range []*backgroundFile{bg.Start, bg.End} {
		if f == nil {
			continue
		}
		for _, l := range f.Loops {
			i := slices.IndexFunc(rows, func(r owedLoop) bool { return r.Loop == l.Loop })
			if i < 0 {
				i = len(rows)
				rows = append(rows, owedLoop{Loop: l.Loop, Unit: l.Unit, Start: "—", End: "—"})
			}
			r, cell := &rows[i], countOf(f, l.Loop)
			if at == 0 {
				r.Start, r.How = cell, l.How
				continue
			}
			r.End = cell
			why := map[string]string{"unmeasured": l.Unmeasured, "inactive": l.Inactive}[cell]
			if why == "" || strings.Contains(r.How, why) {
				continue
			}
			if r.How != "" {
				r.How += "; "
			}
			r.How += "at the window's end, " + cell + ": " + why
		}
	}
	return rows
}

func renderBackgroundMarkdown(b *strings.Builder, bg reportBackground) {
	fmt.Fprint(b, "\n## Background work\n\n")
	if bg.Start == nil && bg.End == nil {
		fmt.Fprintf(b, "Skipped: the step holds neither %s nor %s, so the run counted no background work.\n", backgroundStartFile, backgroundEndFile)
		fmt.Fprintf(b, "\n%s\n", oneSourceSeedSentence(bg.OneSourceSeed))
		return
	}
	defer renderPrewindowMarkdown(b, bg)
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
	for _, r := range bg.owedLoops() {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", r.Loop, r.Unit, r.Start, r.End, strings.ReplaceAll(r.How, "|", "\\|"))
	}
	fmt.Fprintf(b, "\n%s\n", compactionSweepSentence(bg.CompactionSweep))
	fmt.Fprintf(b, "\n%s\n", searchUpkeepSentence(bg.Start, bg.End))
	fmt.Fprintf(b, "\n%s\n", upkeepRecountSentence(bg.UpkeepRecount))
	fmt.Fprintf(b, "\n%s\n", oneSourceSeedSentence(bg.OneSourceSeed))
	renderBackgroundWorkMarkdown(b, bg.Work)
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

func oneSourceSeedSentence(s *copyOneSourceSeed) string {
	switch {
	case s == nil:
		return fmt.Sprintf("One-source seed at the copy's snapshot: unknown, since the step's %s records no reading of it.", copyRecordFile)
	case s.Kind == "":
		return "One-source seed: finished at the copy's snapshot."
	case !s.Inside:
		return fmt.Sprintf("One-source seed: at the start of %s at the copy's snapshot; the run's seed reads it and each kind after it whole, replicas included.", s.Kind)
	case s.Multiple < 2:
		return fmt.Sprintf("One-source seed: stopped inside %s at the copy's snapshot; at multiple %d the copy keeps its cursor, and the run's seed reads its tail.", s.Kind, s.Multiple)
	}
	return fmt.Sprintf("One-source seed: stopped inside %s at the copy's snapshot; the copy read %d sources of its tail at multiple %d, reading work the run's seed did not do.",
		s.Kind, s.TailRead, s.Multiple)
}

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
		passes[i] = fmt.Sprintf("at %s, %d compacted of %d candidates (%d rows deleted, %d left to the queue, %d left to their owner, %d forgotten)",
			at, p.Compacted, p.Candidates, p.RowsDeleted, p.LeftToQueue, p.LeftToOwner, p.Forgotten)
	}
	noun := "passes"
	if len(s.Passes) == 1 {
		noun = "pass"
	}
	return fmt.Sprintf("The server's compaction sweep ran %d %s in the window: %s.", len(s.Passes), noun, strings.Join(passes, "; "))
}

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

func renderScheduleMarkdown(b *strings.Builder, s *mixScheduleRecord) {
	if s == nil {
		return
	}
	fmt.Fprint(b, "\n## Schedule\n\n")
	if s.MeanRate != "" {
		renderMeanRateMarkdown(b, s)
		return
	}
	fmt.Fprintf(b, "File `%s`, SHA-256 `%s`.\n\n", s.Name, s.SHA256)
	at := func(minute int) string {
		return s.Hour.UTC().Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
	}
	fmt.Fprintf(b, "Source hour %s; start minute %d. Busiest minute %d, %s: %d requests, factor %.9g.\n\n", at(0), s.StartMinute, s.BusiestMinute, at(s.BusiestMinute), s.BusiestCount, s.BusiestFactor)
	switch {
	case !s.MinutesChecked:
		fmt.Fprint(b, "No minute was checked for downtime or lost log lines, so none was filled.\n\n")
	case len(s.Filled) == 0:
		fmt.Fprint(b, "Each minute was checked for downtime and lost log lines, and none was filled.\n\n")
	default:
		fmt.Fprint(b, "Filled minutes, missing or down in production, each sent at factor 1, the mean of the other minutes:\n\n| minute | at | requests counted | why |\n| ---: | --- | ---: | --- |\n")
		for _, f := range s.Filled {
			fmt.Fprintf(b, "| %d | %s | %d | %s |\n", f.Minute, at(f.Minute), f.Count, f.Why)
		}
		fmt.Fprintln(b)
	}
	fmt.Fprintln(b, "Arrivals are attributed to their scheduled source minute, excluding warm-up. Sent counts transport-confirmed requests; offered minus dropped also includes requests that failed before transmission.")
	fmt.Fprint(b, "\n| minute | at | factor | seconds | offered | dropped | sent |\n| ---: | --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, m := range s.Minutes {
		fmt.Fprintf(b, "| %d | %s | %.9g | %g | %d | %d | %d |\n", m.Minute, m.At.UTC().Format(time.RFC3339), m.Factor, m.Seconds, m.Offered, m.Dropped, m.Sent)
	}
}

func renderMeanRateMarkdown(b *strings.Builder, s *mixScheduleRecord) {
	fmt.Fprintf(b, "The step was %s. Its minutes count from the window's start, each planned at the same rate.\n\n", s.MeanRate)
	under := 0
	for _, m := range s.Minutes {
		if m.Offered > 0 && float64(m.Sent) < scheduleMinuteSentFloor*float64(m.Offered) {
			under++
		}
	}
	fmt.Fprintf(b, "Minutes that sent under %.2f of what they offered: %d of %d.\n", scheduleMinuteSentFloor, under, len(s.Minutes))
	fmt.Fprint(b, "\n| minute | from | seconds | offered | dropped | sent |\n| ---: | --- | ---: | ---: | ---: | ---: |\n")
	for _, m := range s.Minutes {
		fmt.Fprintf(b, "| %d | %s | %g | %d | %d | %d |\n", m.Minute, m.At.UTC().Format(time.RFC3339), m.Seconds, m.Offered, m.Dropped, m.Sent)
	}
}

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

const disturbedPodsFileName = "disturbed-pods.json"

type disturbedPodsRecord struct {
	ReadAt      time.Time      `json:"read_at"`
	EventsError string         `json:"events_error"`
	Pods        []disturbedPod `json:"pods"`
}

type disturbedPod struct {
	Pod        string     `json:"pod"`
	Deployment string     `json:"deployment"`
	Node       string     `json:"node"`
	Reason     string     `json:"reason"`
	Message    string     `json:"message"`
	At         *time.Time `json:"at"`
	From       string     `json:"from"`
}

const (
	disturbedBefore = "before"
	disturbedWindow = "window"
	disturbedAfter  = "after"
)

type placedDisturbance struct {
	disturbedPod
	Place   string  `json:"place,omitempty"`
	Seconds float64 `json:"seconds"`
	Span    string  `json:"span,omitempty"`
}

type reportDisturbedPods struct {
	ReadAt       *time.Time          `json:"read_at,omitempty"`
	EventsUnread string              `json:"events_unread,omitempty"`
	Pods         []placedDisturbance `json:"pods"`
	Unmeasured   string              `json:"unmeasured,omitempty"`
}

type stepSpan struct {
	name string
	end  time.Time
}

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
