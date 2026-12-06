package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The workflow files say three things the jobs API does not: which job of a suite runs which Bazel
// unit (so a bazel-bep-<job>-<unit>-<leg> artifact belongs to a job, its runner and its log), which
// job needs which (so a suite's work path is its longest chain), and which service containers a
// job declares. The reader takes them from the files' own layout, which
// .github/scripts/check-workflow-files.sh holds the repository's workflows to: each job a two-space
// key under `jobs:`, its `name`, `needs`, `uses` and `services` keys four spaces in, each service a
// key six spaces in, its steps list items under `steps:`, and a step's inputs under its `with:`.

// wfJob is one job of a workflow file.
type wfJob struct {
	ID       string
	Name     string // the name template, "" when the job names none
	Needs    []string
	Uses     string   // the reusable workflow a job of ci.yaml calls
	Services []string // the keys of its services: block, the service containers it declares
	Units    []wfUnit
}

// wfUnit is one step that runs .github/actions/bazel-test, with its inputs as written.
type wfUnit struct {
	Job, Unit, Leg string
}

// workflows holds ci.yaml's jobs and the jobs of each workflow file they call.
type workflows struct {
	ci    map[string]wfJob   // ci.yaml's jobs by id
	files map[string][]wfJob // each workflow file's jobs, by its base name
	ids   []string           // ci.yaml's job ids, longest first
}

func loadWorkflows(dir string) (*workflows, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	w := &workflows{ci: map[string]wfJob{}, files: map[string][]wfJob{}}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		jobs := parseWorkflow(string(data))
		w.files[filepath.Base(path)] = jobs
		if filepath.Base(path) == "ci.yaml" {
			for _, job := range jobs {
				w.ci[job.ID] = job
				w.ids = append(w.ids, job.ID)
			}
		}
	}
	if len(w.ci) == 0 {
		return nil, fmt.Errorf("%s holds no ci.yaml with jobs", dir)
	}
	slices.SortFunc(w.ids, func(a, b string) int { return len(b) - len(a) })
	return w, nil
}

// yamlLine is a line of a workflow file with its indent and its text, comments left out.
type yamlLine struct {
	indent int
	text   string
}

func yamlLines(data string) []yamlLine {
	var lines []yamlLine
	for line := range strings.Lines(data) {
		text := strings.TrimRight(line, " \t\r\n")
		trimmed := strings.TrimLeft(text, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lines = append(lines, yamlLine{indent: len(text) - len(trimmed), text: trimmed})
	}
	return lines
}

// yamlValue is a scalar as written after its key: its trailing comment and its quotes left out.
func yamlValue(s string) string {
	if i := strings.Index(s, " #"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	}
	return s
}

// key splits "name: value" into its key and value; ok is false for a line that is no key.
func key(text string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(text, ":")
	if !ok || name == "" || strings.ContainsAny(name, " \"'{[$") {
		return "", "", false
	}
	return name, yamlValue(value), true
}

// parseWorkflow reads the jobs of one workflow file.
func parseWorkflow(data string) []wfJob {
	lines := yamlLines(data)
	start := slices.IndexFunc(lines, func(l yamlLine) bool { return l.indent == 0 && l.text == "jobs:" })
	if start < 0 {
		return nil
	}
	var jobs []wfJob
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if lines[i].indent == 0 {
			end = i
			break
		}
	}
	for i := start + 1; i < end; {
		id, _, ok := key(lines[i].text)
		if lines[i].indent != 2 || !ok {
			i++
			continue
		}
		j := i + 1
		for j < end && lines[j].indent > 2 {
			j++
		}
		jobs = append(jobs, parseJob(id, lines[i+1:j]))
		i = j
	}
	return jobs
}

// parseJob reads one job's keys and its bazel-test steps from the lines below its key.
func parseJob(id string, lines []yamlLine) wfJob {
	job := wfJob{ID: id}
	for i := 0; i < len(lines); i++ {
		if lines[i].indent != 4 {
			continue
		}
		name, value, ok := key(lines[i].text)
		if !ok {
			continue
		}
		switch name {
		case "name":
			job.Name = value
		case "uses":
			job.Uses = value
		case "needs":
			if strings.HasPrefix(value, "[") {
				for need := range strings.SplitSeq(strings.Trim(value, "[]"), ",") {
					if need = yamlValue(need); need != "" {
						job.Needs = append(job.Needs, need)
					}
				}
			} else if value != "" {
				job.Needs = append(job.Needs, value)
			}
			for i+1 < len(lines) && lines[i+1].indent > 4 && strings.HasPrefix(lines[i+1].text, "- ") {
				i++
				job.Needs = append(job.Needs, yamlValue(strings.TrimPrefix(lines[i].text, "- ")))
			}
		case "services":
			// An inline value (an expression) declares services the reader cannot name.
			if value != "" {
				job.Services = append(job.Services, value)
			}
			for i+1 < len(lines) && lines[i+1].indent > 4 {
				i++
				if service, _, ok := key(lines[i].text); ok && lines[i].indent == 6 {
					job.Services = append(job.Services, service)
				}
			}
		case "steps":
			j := i + 1
			for j < len(lines) && lines[j].indent > 4 {
				j++
			}
			job.Units = parseSteps(lines[i+1 : j])
			i = j - 1
		}
	}
	return job
}

// parseSteps reads the steps that run .github/actions/bazel-test. A step is a list item at the
// steps' indent; its keys are two spaces past the dash, and the inputs under its `with:` two more.
// A key deeper than that (a line of a `run:` script) is no input.
func parseSteps(lines []yamlLine) []wfUnit {
	if len(lines) == 0 {
		return nil
	}
	dash := lines[0].indent
	var units []wfUnit
	for i := 0; i < len(lines); {
		j := i + 1
		for j < len(lines) && (lines[j].indent > dash || !strings.HasPrefix(lines[j].text, "- ")) {
			j++
		}
		step := slices.Clone(lines[i:j])
		step[0] = yamlLine{indent: dash + 2, text: strings.TrimPrefix(step[0].text, "- ")}
		var unit wfUnit
		bazelTest := false
		for k := 0; k < len(step); k++ {
			name, value, ok := key(step[k].text)
			if step[k].indent != dash+2 || !ok {
				continue
			}
			switch {
			case name == "uses" && value == "./.github/actions/bazel-test":
				bazelTest = true
			case name == "with":
				for k+1 < len(step) && step[k+1].indent > dash+2 {
					k++
					input, value, ok := key(step[k].text)
					if step[k].indent != dash+4 || !ok {
						continue
					}
					switch input {
					case "job":
						unit.Job = value
					case "unit":
						unit.Unit = value
					case "leg":
						unit.Leg = value
					}
				}
			}
		}
		if bazelTest {
			units = append(units, unit)
		}
		i = j
	}
	return units
}

var expression = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)

// callee answers the job of a reusable workflow that a jobs API name "<caller> / <name>" names,
// and the matrix leg its name holds ("" when none). A name template's ${{ matrix.leg }} matches
// the leg; any other expression matches any text. A matrix job with no name is "<id> (<values>)".
func (w *workflows) callee(caller, name string) (wfJob, string, bool) {
	file := filepath.Base(w.ci[caller].Uses)
	for _, job := range w.files[file] {
		pattern := "^" + regexp.QuoteMeta(job.ID) + `(?: \((?P<leg>[^)]*)\))?$`
		if job.Name != "" {
			var b strings.Builder
			b.WriteString("^")
			last := 0
			for _, m := range expression.FindAllStringSubmatchIndex(job.Name, -1) {
				b.WriteString(regexp.QuoteMeta(job.Name[last:m[0]]))
				if job.Name[m[2]:m[3]] == "matrix.leg" {
					b.WriteString(`(?P<leg>[0-9]+)`)
				} else {
					b.WriteString(`.*?`)
				}
				last = m[1]
			}
			b.WriteString(regexp.QuoteMeta(job.Name[last:]) + "$")
			pattern = b.String()
		}
		re := regexp.MustCompile(pattern)
		if m := re.FindStringSubmatch(name); m != nil {
			leg := ""
			if i := re.SubexpIndex("leg"); i >= 0 {
				leg = m[i]
			}
			return job, leg, true
		}
	}
	return wfJob{}, "", false
}

// splitJobName splits a jobs API name into the ci.yaml job that calls a reusable workflow and the
// called job's own name. A job of ci.yaml itself has no " / ".
func splitJobName(name string) (caller, callee string) {
	caller, callee, ok := strings.Cut(name, " / ")
	if !ok {
		return name, ""
	}
	return caller, callee
}

// jobOf answers the workflow job that runs the jobs API job named name: a job of a reusable workflow
// for "<caller> / <name>", a job of ci.yaml itself otherwise.
func (w *workflows) jobOf(name string) (wfJob, bool) {
	caller, calleeName := splitJobName(name)
	if calleeName == "" {
		job, ok := w.ci[caller]
		return job, ok
	}
	job, _, ok := w.callee(caller, calleeName)
	return job, ok
}

// artifactNames are the bazel-bep-* artifacts the units of job write, for the jobs API job named
// name. An input the reader cannot resolve (an expression other than ${{ inputs.job }} or
// ${{ matrix.leg }}) leaves the unit out.
func (w *workflows) artifactNames(name string) []string {
	caller, calleeName := splitJobName(name)
	if calleeName == "" {
		return nil
	}
	job, leg, ok := w.callee(caller, calleeName)
	if !ok {
		return nil
	}
	var names []string
	for _, unit := range job.Units {
		jobID := unit.Job
		if expression.MatchString(jobID) {
			if expression.FindStringSubmatch(jobID)[1] != "inputs.job" {
				continue
			}
			jobID = caller
		}
		unitLeg := unit.Leg
		switch {
		case unitLeg == "":
			unitLeg = "1"
		case expression.MatchString(unitLeg):
			if expression.FindStringSubmatch(unitLeg)[1] != "matrix.leg" || leg == "" {
				continue
			}
			unitLeg = leg
		}
		if _, err := strconv.Atoi(unitLeg); err != nil || unit.Unit == "" || expression.MatchString(unit.Unit) {
			continue
		}
		names = append(names, "bazel-bep-"+jobID+"-"+unit.Unit+"-"+unitLeg)
	}
	return names
}

// suiteOfArtifact is the ci.yaml job an artifact's name starts with, the longest that does: the
// suite of an artifact no job of the jobs API writes.
func (w *workflows) suiteOfArtifact(name string) string {
	rest := strings.TrimPrefix(name, "bazel-bep-")
	for _, id := range w.ids {
		if strings.HasPrefix(rest, id+"-") {
			return id
		}
	}
	return ""
}

// needsOf answers the needs of the called job id in the workflow file that suite's ci.yaml job calls.
func (w *workflows) needsOf(suite, id string) []string {
	for _, job := range w.files[filepath.Base(w.ci[suite].Uses)] {
		if job.ID == id {
			return job.Needs
		}
	}
	return nil
}
