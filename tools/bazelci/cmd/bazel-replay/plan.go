package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Job is one job of a run after the change: one entry of the shard plan's shard, browser or lint
// matrix. After its fixed cost (from its start to Bazel's first action, analysis included) it runs
// its groups one after another, each on as many workers as its runner has cores.
type Job struct {
	// Name is the entry's matrix and the entry's name (shard-x86-64-1, browser-alone), or the
	// matrix alone where the entry is named after it (lint). The fixed costs and the output
	// name a job by it.
	Name string
	// Artifact is the token in bazel-results-<Artifact>-<attempt> and bazel-cache-<Artifact>-<attempt>:
	// matrix + "-" + entry, including lint-lint and shard-x86-64-1. Unlike Name, it never omits
	// an entry named after its matrix.
	Artifact string
	// Arch is the runner's architecture, archX86 or archArm.
	Arch   string
	Groups []Group
	Cores  int
	Fixed  float64
}

// Group is one Bazel invocation of a job: the labels of one configuration, in the plan's order,
// and its command, test, or build for targets that compile and run nothing.
type Group struct {
	Configuration, Command string
	Labels                 []string
}

// Configured is one configured target: a Bazel label as one named configuration of one
// architecture runs it. The plan holds each once. One label can be several configured targets
// (in two configurations, or on both architectures), and each has its own times, sizes, spawns
// and cache entries.
type Configured struct {
	Arch, Configuration, Label string
}

func (c Configured) String() string {
	return fmt.Sprintf("%s (%s, %s)", c.Label, c.Configuration, c.Arch)
}

// The replay's architecture names, which the fixed costs' cores name.
const (
	archX86 = "x86_64"
	archArm = "arm64"
)

// planArchitectures maps the shard plan's architecture names to the replay's.
var planArchitectures = map[string]string{"x86-64": archX86, "arm64": archArm}

// ShardPlan is a read --shard-plan: the commit it was planned at, and its jobs in the plan's
// order (the shard entries, the browser entries, lint).
type ShardPlan struct {
	Head string
	Jobs []Job
}

// planFile is the --shard-plan JSON envelope. Shard, Browser and Lint hold the ordered job
// matrices. The remaining fields record planning provenance and timing, not replayed work.
// All fields are declared so the strict decoder can refuse unknown fields.
// The replay accepts and ignores the opaque dispatch_admission metadata.
// A local plan with no base holds comparison {"kind": "none", "commit": null} in place of
// ci_base_sha, names its base-reading configurations in no_base_configurations and marks their
// groups with the same comparison; a plan with a base holds none of the three. A local plan, one
// planned with no event name, holds local true, and a plan of CI no local.
type planFile struct {
	Head                 string          `json:"head"`
	Local                bool            `json:"local,omitempty"`
	CIBaseSHA            string          `json:"ci_base_sha,omitempty"`
	Comparison           *planComparison `json:"comparison,omitempty"`
	NoBaseConfigurations []string        `json:"no_base_configurations,omitempty"`
	RegistryMode         string          `json:"registry_mode"`
	TwoBuildsPrevious    *planPrevious   `json:"two_builds_previous,omitempty"`
	DispatchAdmission    json.RawMessage `json:"dispatch_admission,omitempty"`
	QuerySeconds         float64         `json:"query_seconds"`
	Shard                []planEntry     `json:"shard"`
	Browser              []planEntry     `json:"browser"`
	Lint                 []planEntry     `json:"lint"`
}

// planComparison is what a plan's base-reading checks compare with: kind none with a null
// commit, or kind commit with the commit ci_base_sha names.
type planComparison struct {
	Kind   string  `json:"kind"`
	Commit *string `json:"commit"`
}

type planPrevious struct {
	Named  string `json:"named"`
	Commit string `json:"commit"`
	SHA256 string `json:"sha256"`
}

type planEntry struct {
	Entry        string      `json:"entry"`
	Architecture string      `json:"architecture"`
	RunsOn       string      `json:"runs_on"`
	Restores     []string    `json:"restores,omitempty"`
	Groups       []planGroup `json:"groups"`
}

type planGroup struct {
	Configuration string          `json:"configuration"`
	Command       string          `json:"command"`
	StartupFlags  []string        `json:"startup_flags"`
	Flags         []string        `json:"flags"`
	RunUnder      string          `json:"run_under,omitempty"`
	GitReads      []string        `json:"git_reads,omitempty"`
	Comparison    *planComparison `json:"comparison,omitempty"`
	LabelsFile    string          `json:"labels_file"`
	Count         int             `json:"count"`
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

// ReadShardPlan reads a --shard-plan file and the label file of each of its groups. A label file
// is relative to the plan's directory, and its count of labels must be the group's count.
// A configured target that the plan holds twice is refused. One label in two configurations,
// or on both architectures, is two configured targets.
func ReadShardPlan(path string) (*ShardPlan, error) {
	var f planFile
	if err := readJSON(path, &f); err != nil {
		return nil, err
	}
	if err := f.checkComparison(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p := &ShardPlan{Head: f.Head}
	jobOf := map[string]bool{}
	placed := map[Configured]string{}
	for _, m := range []struct {
		matrix  string
		entries []planEntry
	}{{"shard", f.Shard}, {"browser", f.Browser}, {"lint", f.Lint}} {
		for _, e := range m.entries {
			name := jobName(m.matrix, e.Entry)
			arch, ok := planArchitectures[e.Architecture]
			if e.Entry == "" || !ok {
				return nil, fmt.Errorf("%s: %s entry %q: an entry name and an architecture (x86-64 or arm64) are needed, and it gives %q", path, m.matrix, e.Entry, e.Architecture)
			}
			if jobOf[name] {
				return nil, fmt.Errorf("%s: two entries make the job %s", path, name)
			}
			jobOf[name] = true
			j := Job{Name: name, Artifact: m.matrix + "-" + e.Entry, Arch: arch}
			for _, g := range e.Groups {
				if g.Configuration == "" || g.Command != "test" && g.Command != "build" {
					return nil, fmt.Errorf("%s: job %s: a group needs a configuration and the command test or build, and it gives %q and %q", path, name, g.Configuration, g.Command)
				}
				labels, err := groupLabels(path, g)
				if err != nil {
					return nil, err
				}
				for _, l := range labels {
					c := Configured{arch, g.Configuration, l}
					if other, dup := placed[c]; dup {
						return nil, fmt.Errorf("%s: %s is in the jobs %s and %s", path, c, other, name)
					}
					placed[c] = name
				}
				j.Groups = append(j.Groups, Group{Configuration: g.Configuration, Command: g.Command, Labels: labels})
			}
			p.Jobs = append(p.Jobs, j)
		}
	}
	return p, nil
}

// checkComparison refuses a plan whose comparison disagrees with itself: one of a kind other than
// none or commit, one of kind none beside a commit or a ci_base_sha, one of kind commit whose
// commit is not ci_base_sha, a group's comparison other than the no-base fact of a plan of kind
// none, and no_base_configurations other than the configurations of the groups so marked. The
// base itself stays provenance: a plan with no comparison, as every plan before the no-base mode
// is, is read as it always was.
func (f *planFile) checkComparison() error {
	noBase := false
	if c := f.Comparison; c != nil {
		switch {
		case c.Kind == "none" && c.Commit == nil && f.CIBaseSHA == "":
			noBase = true
		case c.Kind == "commit" && c.Commit != nil && *c.Commit != "" && *c.Commit == f.CIBaseSHA:
		default:
			return fmt.Errorf("its comparison (kind %q) disagrees with its ci_base_sha %q: kind none holds no commit and no ci_base_sha, and kind commit names ci_base_sha", c.Kind, f.CIBaseSHA)
		}
	}
	var marked []string
	for _, entries := range [][]planEntry{f.Shard, f.Browser, f.Lint} {
		for _, e := range entries {
			for _, g := range e.Groups {
				if g.Comparison == nil {
					continue
				}
				if !noBase || g.Comparison.Kind != "none" || g.Comparison.Commit != nil {
					return fmt.Errorf("group %s of entry %s carries a comparison other than the no-base fact of a plan with no base", g.Configuration, e.Entry)
				}
				marked = append(marked, g.Configuration)
			}
		}
	}
	slices.Sort(marked)
	if marked = slices.Compact(marked); !slices.Equal(marked, f.NoBaseConfigurations) {
		return fmt.Errorf("no_base_configurations is %q, and the groups that carry the no-base fact are of %q", f.NoBaseConfigurations, marked)
	}
	return nil
}

// jobName is the job of an entry of a matrix. The plan gives no job name: this is the replay's.
func jobName(matrix, entry string) string {
	if entry == matrix {
		return matrix
	}
	return matrix + "-" + entry
}

// groupLabels reads a group's label file, which labels_file names relative to the plan's
// directory, and refuses a file that disagrees with the group's count.
func groupLabels(planPath string, g planGroup) ([]string, error) {
	text, err := os.ReadFile(filepath.Join(filepath.Dir(planPath), filepath.FromSlash(g.LabelsFile)))
	if err != nil {
		return nil, err
	}
	labels := strings.Fields(string(text))
	if len(labels) != g.Count {
		return nil, fmt.Errorf("%s: %s holds %d labels, and the plan says %d", planPath, g.LabelsFile, len(labels), g.Count)
	}
	return labels, nil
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

// fixedCost is one job's entry of the --fixed-costs file.
type fixedCost struct {
	StartToFirstAction float64 `json:"start_to_first_action_seconds"`
	// Analysis is accepted and ignored: already inside start_to_first_action_seconds.
	Analysis float64 `json:"analysis_seconds"`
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
// "changes" is the first job's whole time. A job is named as Job.Name says (shard-x86-64-1,
// browser-alone, lint), and one with no entry of its own takes "default". A job's fixed cost is
// charged once, however many groups it runs; analysis_seconds is part of that interval, not
// added to it. Later invocations use their own BEP start-to-first-action measurements.
// The cores are by the replay's architecture names: the plan's x86-64 is x86_64.
// An architecture with no entry takes 4 cores.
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
	return f.StartToFirstAction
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
		j.Fixed = f.StartToFirstAction
		j.Cores = c.Cores[j.Arch]
		if j.Cores == 0 {
			j.Cores = 4
		}
	}
	return nil
}
