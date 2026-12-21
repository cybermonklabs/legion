package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The report's sections of a run on the cluster copy beside its measures: the layout of its
// Dispatch Deployments (layout.json), the background work at its window's start and end (loadgen
// background's files), its rollout (rollout.json) and the 5xx and resets of each minute (summary.json's
// minutes). replay-mix writes the step files; judge-input carries them in judge-input.json, and
// the report renders each section, or the reason it has none.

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
	return &r, nil
}

// stepStandIns is stand-ins.json: the answer time of each stand-in the copy runs in place of a
// service production calls, and what it served in the window, so the report shows what each
// answered at; nil for a stand-in the run did not start.
type stepStandIns struct {
	MergeWindow   *standIn `json:"merge_window,omitempty"`
	Chat          *standIn `json:"chat,omitempty"`
	ModelGateway  *standIn `json:"model_gateway,omitempty"`
	Identity      *standIn `json:"identity,omitempty"`
	Embed         *standIn `json:"embed,omitempty"`
	SecretsBroker *standIn `json:"secrets_broker,omitempty"`
	Legion        *standIn `json:"legion,omitempty"`
	FileStore     *standIn `json:"file_store,omitempty"`
}

// namedStandIn is a stand-in of stand-ins.json with its key there and its name in the report.
type namedStandIn struct {
	key, name string
	in        *standIn
}

// inOrder is each stand-in of s, in the report's order.
func (s stepStandIns) inOrder() []namedStandIn {
	return []namedStandIn{{"merge_window", "merge window", s.MergeWindow}, {"chat", "chat", s.Chat},
		{"model_gateway", "model gateway", s.ModelGateway}, {"identity", "Google sign-in", s.Identity}, {"embed", "embed", s.Embed},
		{"secrets_broker", "secrets broker", s.SecretsBroker},
		{"legion", "Legion daemons", s.Legion},
		{"file_store", "file store", s.FileStore}}
}

// readStepStandIns reads stand-ins.json, nil for a step without it. It refuses a stand-in whose
// answer time is neither kind or lacks what its kind states, naming it, since the report would
// otherwise give an answer time no run applied.
func readStepStandIns(step string) (*stepStandIns, error) {
	path := filepath.Join(step, standInsFileName)
	s, found, err := readStepFile[stepStandIns](path, "stand-ins", "a stand-ins file", true)
	if err != nil || !found {
		return nil, err
	}
	for _, named := range s.inOrder() {
		if named.in == nil {
			continue
		}
		if why := named.in.refusal(); why != "" {
			return nil, fmt.Errorf("%s: the stand-in %s %s", path, named.key, why)
		}
	}
	return &s, nil
}

// renderStandInsMarkdown appends the Stand-ins section: each stand-in's answer time and where it
// came from, and what it served in the window, "not run" for one the file leaves out; or the reason
// there is none. A stand-in that refused a request, or was not alive at the window's start and end,
// is unmeasured: the routes that called it were not timed against the service it stands for.
func renderStandInsMarkdown(b *strings.Builder, s *stepStandIns) {
	fmt.Fprint(b, "\n## Stand-ins\n\n")
	if s == nil {
		fmt.Fprintf(b, "Skipped: the step holds no %s, so the run states no stand-in's answer time.\n", standInsFileName)
		return
	}
	fmt.Fprintln(b, "| stand-in | answer time | from | served in the window |")
	fmt.Fprintln(b, "| --- | --- | --- | --- |")
	for _, named := range s.inOrder() {
		in := named.in
		if in == nil {
			fmt.Fprintf(b, "| %s | not run | — | — |\n", named.name)
			continue
		}
		answer, from := fmt.Sprintf("the fallback, %s", in.Latency), in.Why
		if in.AnswerTime == standInSample {
			answer = fmt.Sprintf("drawn from a sample: p50 %g s, p95 %g s", in.P50Seconds, in.P95Seconds)
			from = fmt.Sprintf("%d answers of %s, from %s", in.Answers, in.Day, in.Source)
		}
		served := "unmeasured: the step read nothing it served"
		switch count := in.Served; {
		case count == nil:
		case !count.Alive:
			served = "unmeasured: the stand-in did not answer at the window's start or end"
		case count.Refused > 0:
			served = fmt.Sprintf("unmeasured: it refused %d requests, beside %d answers", count.Refused, count.Answered)
		default:
			served = fmt.Sprintf("%d answers, no refusal", count.Answered)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s |\n", named.name, answer, strings.ReplaceAll(from, "|", "\\|"), served)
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
