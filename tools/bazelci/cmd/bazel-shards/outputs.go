package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

// matrixItem is one element of a matrix output: the fields of a plan's entry ci.yaml's matrix
// jobs read.
type matrixItem struct {
	Entry        string   `json:"entry"`
	Architecture string   `json:"architecture"`
	RunsOn       string   `json:"runs_on"`
	Restores     []string `json:"restores,omitempty"`
}

// plannedJob is one of the six _planned outputs: a job of ci.yaml whose start reads the plan, by
// its output's name less _planned, and whether the run starts it.
type plannedJob struct {
	output  string
	planned bool
}

// plannedJobs is the six _planned outputs, read from the plan, mode and configuration metadata:
// shard, browser and lint are planned exactly where their matrix holds an entry; browser-report
// where the plan holds a browser entry or a shard group whose configuration declares database_skips,
// and for a replacement of browser-report; priority-conflicts
// and pr-title on every event but a workflow_dispatch, on a dispatch of all and on main's deep
// dispatch (which names no job); the release comparison plans priority-conflicts alone and a
// replacement priority-conflicts only for a lost priority-conflicts or changes. A request and an
// off-main deep request plan neither, and refused plans nothing.
func plannedJobs(p *shardPlan, run runMode, file *configurations.File) []plannedJob {
	report := len(p.Browser) > 0 || slices.ContainsFunc(p.Shard, func(e entry) bool {
		return slices.ContainsFunc(e.Groups, func(g group) bool {
			return slices.ContainsFunc(file.Configurations, func(c configurations.Configuration) bool {
				return c.Name == g.Configuration && c.DatabaseSkips != ""
			})
		})
	})
	priority, title := true, true
	if run.mode != "" {
		switch run.mode {
		case "all":
		case "release":
			title = false
		case "replacement":
			report = report || run.job == "browser-report"
			priority = run.job == "priority-conflicts" || run.job == "changes"
			title = false
		case "deep":
			report = false
			priority, title = run.job == "", run.job == ""
		case "request":
			priority, title = false, false
		default:
			report, priority, title = false, false, false
		}
	}
	return []plannedJob{
		{"shard", len(p.Shard) > 0},
		{"browser", len(p.Browser) > 0},
		{"lint", len(p.Lint) > 0},
		{"browser_report", report},
		{"priority_conflicts", priority},
		{"pr_title", title},
	}
}

// publish appends the run's scheduling outputs to the GitHub output file at path, in GitHub's
// file-command format, each output once, all from the one plan the run wrote: the matrices
// shard, browser and lint (each entry's entry, architecture, runs_on and optional restores, in the
// plan's order, [] for none), the six _planned outputs (true or false), and as delimited text the
// dispatch's mode (dispatch_mode), the job it names (requested_job) and the planner's refusal
// (refusal), each empty where there is none.
func publish(path string, p *shardPlan, run runMode, refusal string, file *configurations.File) error {
	var b strings.Builder
	for _, matrix := range p.matrices() {
		items := []matrixItem{}
		for _, e := range matrix.entries {
			items = append(items, matrixItem{Entry: e.Entry, Architecture: e.Architecture, RunsOn: e.RunsOn, Restores: e.Restores})
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s=%s\n", matrix.job, raw)
	}
	for _, job := range plannedJobs(p, run, file) {
		fmt.Fprintf(&b, "%s_planned=%t\n", job.output, job.planned)
	}
	delimiter := "ghadelimiter_" + rand.Text()
	for _, text := range []struct{ name, value string }{{"dispatch_mode", run.mode}, {"requested_job", run.job}, {"refusal", refusal}} {
		if strings.Contains(text.value, delimiter) {
			return fmt.Errorf("the output %s holds its delimiter %s", text.name, delimiter)
		}
		fmt.Fprintf(&b, "%s<<%s\n%s\n%s\n", text.name, delimiter, text.value, delimiter)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
