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

// The step files of the copy's layout and its rollout, which cluster.sh replay-mix writes.
const (
	layoutFileName  = "layout.json"
	rolloutFileName = "rollout.json"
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

// reportBackground is the report's background work: the loops' owed work at the window's start
// and at its end, either nil where the run wrote no such file.
type reportBackground struct {
	Start *backgroundFile `json:"start"`
	End   *backgroundFile `json:"end"`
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

// renderBackgroundMarkdown appends the Background work section: the multiple, and each loop's owed
// work at the window's start and at its end with how the start's count was made; or the reason
// there is none.
func renderBackgroundMarkdown(b *strings.Builder, bg reportBackground) {
	fmt.Fprint(b, "\n## Background work\n\n")
	if bg.Start == nil && bg.End == nil {
		fmt.Fprintf(b, "Skipped: the step holds neither %s nor %s, so the run counted no background work.\n", backgroundStartFile, backgroundEndFile)
		return
	}
	type row struct {
		unit, how  string
		start, end *int64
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
				r = &row{unit: l.Unit}
				rows[l.Loop] = r
				order = append(order, l.Loop)
			}
			owed := l.Owed
			if end {
				r.end = &owed
			} else {
				r.start, r.how = &owed, l.How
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
	count := func(n *int64) string {
		if n == nil {
			return "—"
		}
		return fmt.Sprint(*n)
	}
	fmt.Fprintln(b, "| loop | unit | owed at start | owed at end | how |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- |")
	for _, name := range order {
		r := rows[name]
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", name, r.unit, count(r.start), count(r.end), strings.ReplaceAll(r.how, "|", "\\|"))
	}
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
