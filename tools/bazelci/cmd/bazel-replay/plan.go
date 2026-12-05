package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Job is one job of a run after the change: a shard or browser job, its runner's architecture
// and cores, its fixed cost (from its start to Bazel's first action, analysis included), and its
// targets, in the order Bazel takes them.
type Job struct {
	Name    string   `json:"name"`
	Arch    string   `json:"architecture"`
	Targets []string `json:"targets"`
	Cores   int      `json:"-"`
	Fixed   float64  `json:"-"`
}

const (
	archX86 = "x86_64"
	archArm = "arm64"
)

// shardPlan is the --shard-plan file: {"jobs": [{"name", "architecture", "targets"}, ...]}.
type shardPlan struct {
	Jobs []Job `json:"jobs"`
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// ReadShardPlan reads a --shard-plan file.
func ReadShardPlan(path string) ([]Job, error) {
	var p shardPlan
	if err := readJSON(path, &p); err != nil {
		return nil, err
	}
	seen := map[string]string{}
	for _, j := range p.Jobs {
		if j.Name == "" || j.Arch != archX86 && j.Arch != archArm {
			return nil, fmt.Errorf("%s: job %q: a name and an architecture (%s or %s) are needed", path, j.Name, archX86, archArm)
		}
		for _, t := range j.Targets {
			if other, dup := seen[t]; dup {
				return nil, fmt.Errorf("%s: %s is in jobs %s and %s", path, t, other, j.Name)
			}
			seen[t] = j.Name
		}
	}
	return p.Jobs, nil
}

// requiredTarget is one line of the --required file: a label, its architecture, and the job
// that runs it where the plan's rule does not decide it (a browser job).
type requiredTarget struct {
	Label, Arch, Job string
}

// ReadRequired reads a --required file: one target a line, "<label> <x86_64|arm64> [<job>]";
// blank lines and lines from "#" are skipped.
func ReadRequired(path string) ([]requiredTarget, error) {
	var out []requiredTarget
	err := eachLine(path, func(n int, f []string) error {
		if len(f) < 2 || len(f) > 3 || f[1] != archX86 && f[1] != archArm {
			return fmt.Errorf("line %d: %q is no \"<label> <%s|%s> [<job>]\"", n, strings.Join(f, " "), archX86, archArm)
		}
		t := requiredTarget{Label: f[0], Arch: f[1]}
		if len(f) == 3 {
			t.Job = f[2]
		}
		out = append(out, t)
		return nil
	})
	return out, err
}

// ReadLabels reads a file of labels, one a line (the --held-back file).
func ReadLabels(path string) (map[string]bool, error) {
	out := map[string]bool{}
	err := eachLine(path, func(n int, f []string) error {
		if len(f) != 1 {
			return fmt.Errorf("line %d: %q is no single label", n, strings.Join(f, " "))
		}
		out[f[0]] = true
		return nil
	})
	return out, err
}

func eachLine(path string, fn func(n int, fields []string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if fields := strings.Fields(line); len(fields) > 0 {
			if err := fn(n, fields); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	return sc.Err()
}

// The browser job that takes each target tagged exclusive, where no line names its job.
const browserAlone = "browser-alone"

// DefaultPlan is the plan's rule (dispatch://INFRA-7803 plan, "The run's jobs"): each target a
// line of --required names a job for goes to that job; each target tagged exclusive goes to the
// browser job alone; the other labels of each architecture, sorted, are split over its shards in
// contiguous runs of equal count, the first ones one longer (bazel/bazel-select.sh's leg rule).
func DefaultPlan(required []requiredTarget, g *Graph, shardsX86, shardsArm int) ([]Job, error) {
	named := map[string]*Job{}
	var order []string
	byArch := map[string][]string{}
	for _, t := range required {
		_, tags, ok := g.Rule(t.Label)
		if !ok {
			return nil, fmt.Errorf("the graph holds no rule %s", t.Label)
		}
		job := t.Job
		if job == "" && slices.Contains(tags, "exclusive") {
			job = browserAlone
		}
		if job == "" {
			byArch[t.Arch] = append(byArch[t.Arch], t.Label)
			continue
		}
		j, ok := named[job]
		if !ok {
			j = &Job{Name: job, Arch: t.Arch}
			named[job] = j
			order = append(order, job)
		}
		if j.Arch != t.Arch {
			return nil, fmt.Errorf("job %s holds %s targets and %s, an %s target", job, j.Arch, t.Label, t.Arch)
		}
		j.Targets = append(j.Targets, t.Label)
	}
	var jobs []Job
	for _, a := range []struct {
		arch, prefix string
		n            int
	}{{archX86, "shard-x64", shardsX86}, {archArm, "shard-arm64", shardsArm}} {
		labels := byArch[a.arch]
		slices.Sort(labels)
		used := min(a.n, len(labels))
		for leg := 1; leg <= used; leg++ {
			base, extra := len(labels)/used, len(labels)%used
			start := (leg-1)*base + min(leg-1, extra)
			n := base
			if leg <= extra {
				n++
			}
			jobs = append(jobs, Job{Name: fmt.Sprintf("%s-%d", a.prefix, leg-1), Arch: a.arch, Targets: labels[start : start+n]})
		}
	}
	slices.Sort(order)
	for _, name := range order {
		j := named[name]
		slices.Sort(j.Targets)
		jobs = append(jobs, *j)
	}
	return jobs, nil
}

// fixedCost is one job's entry of the --fixed-costs file.
type fixedCost struct {
	StartToFirstAction float64 `json:"start_to_first_action_seconds"`
	Analysis           float64 `json:"analysis_seconds"`
}

// FixedCosts is the --fixed-costs file:
//
//	{
//	  "upload_seconds": <the upload job's time from the run's end to its last write>,
//	  "cores": {"x86_64": 4, "arm64": 4},
//	  "jobs": {
//	    "changes": {"start_to_first_action_seconds": s, "analysis_seconds": s},
//	    "default": {...},
//	    "<job>": {...}
//	  }
//	}
//
// "changes" is the first job's whole time. A job with no entry of its own takes "default".
type FixedCosts struct {
	Upload float64              `json:"upload_seconds"`
	Cores  map[string]int       `json:"cores"`
	Jobs   map[string]fixedCost `json:"jobs"`
}

// ReadFixedCosts reads a --fixed-costs file.
func ReadFixedCosts(path string) (*FixedCosts, error) {
	var c FixedCosts
	if err := readJSON(path, &c); err != nil {
		return nil, err
	}
	if _, ok := c.Jobs["changes"]; !ok {
		return nil, fmt.Errorf("%s: no entry for the changes job", path)
	}
	return &c, nil
}

// changes is the changes job's time.
func (c *FixedCosts) changes() float64 {
	f := c.Jobs["changes"]
	return f.StartToFirstAction + f.Analysis
}

// apply sets each job's fixed cost and cores.
func (c *FixedCosts) apply(jobs []Job) error {
	for i := range jobs {
		j := &jobs[i]
		f, ok := c.Jobs[j.Name]
		if !ok {
			if f, ok = c.Jobs["default"]; !ok {
				return fmt.Errorf("the fixed costs name no job %s and no default", j.Name)
			}
		}
		j.Fixed = f.StartToFirstAction + f.Analysis
		j.Cores = c.Cores[j.Arch]
		if j.Cores == 0 {
			j.Cores = 4
		}
	}
	return nil
}
