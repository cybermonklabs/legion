package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// goFlags is the race detector and the Go build tags a report's tests ran under.
type goFlags struct {
	Race bool     `json:"race"`
	Tags []string `json:"tags"`
}

func (f goFlags) key() string {
	return fmt.Sprintf("race=%t tags=%s", f.Race, strings.Join(f.Tags, ","))
}

func goTags(value string) []string {
	tags := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' })
	slices.Sort(tags)
	return slices.Compact(tags)
}

// goConfigOption is rules_go's race or tags build setting in Bazel's canonical form, as the
// repository's --config=race and tag configurations expand to it.
var goConfigOption = regexp.MustCompile(`^--@@?(?:rules_go|io_bazel_rules_go)\+?//go/config:(race|tags)=(.*)$`)

// bepFlags reads the race detector and tags from the canonical command line of the invocation that
// ran the result. An option that names them in another form is refused, not guessed.
func bepFlags(stream *bep.Stream) (goFlags, error) {
	if stream.Canonical == nil {
		return goFlags{}, fmt.Errorf("BEP has no canonical command line")
	}
	f := goFlags{Tags: []string{}}
	for _, option := range stream.Canonical.Options {
		if m := goConfigOption.FindStringSubmatch(option); m != nil {
			switch {
			case m[1] == "tags":
				f.Tags = goTags(strings.TrimSuffix(strings.TrimPrefix(m[2], "["), "]"))
			case m[2] == "true" || m[2] == "1":
				f.Race = true
			case m[2] == "false" || m[2] == "0":
				f.Race = false
			default:
				return goFlags{}, fmt.Errorf("unrecognized race option %q", option)
			}
		} else if strings.Contains(option, "go/config:race") || strings.Contains(option, "go/config:tags") || strings.Contains(option, "gotags") || strings.HasPrefix(option, "--features=race") {
			return goFlags{}, fmt.Errorf("unrecognized Go race or tags option %q", option)
		}
	}
	return f, nil
}

// testActions reads which actions each test of a validated report's events has.
func testActions(name string) (map[string]map[string]bool, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actions := make(map[string]map[string]bool)
	d := json.NewDecoder(bufio.NewReader(f))
	for {
		var e struct {
			Test   string
			Action string
		}
		if err := d.Decode(&e); err == io.EOF {
			return actions, nil
		} else if err != nil {
			return nil, err
		}
		if e.Test == "" {
			continue
		}
		if actions[e.Test] == nil {
			actions[e.Test] = make(map[string]bool)
		}
		actions[e.Test][e.Action] = true
	}
}

// suiteUnit names where one report's results ran: the suite is the caller job of ci.yaml, the
// first part of the Actions job name; the job and its artifact name the unit within it.
type suiteUnit struct {
	Report   string      `json:"report"`
	Suite    string      `json:"suite"`
	Job      string      `json:"job"`
	Artifact string      `json:"artifact,omitempty"`
	RunID    int64       `json:"run_id"`
	Attempt  int         `json:"attempt"`
	JobID    int64       `json:"job_id"`
	Commit   string      `json:"commit"`
	Native   *nativeStep `json:"native,omitempty"`
}

// nativeStep is a native report's declared go test command and the step of its job log that
// printed it. The reader reads no race setting or tag from it: the consumer reads that step's
// source at both commits.
type nativeStep struct {
	Command []string `json:"native_command"`
	Step    string   `json:"step,omitempty"`
	Problem string   `json:"problem,omitempty"`
}

// unit is the identity two runs of the same unit share: a Bazel unit's BEP artifact name, or a
// native step's job name.
func (u suiteUnit) unit() string {
	if strings.HasPrefix(u.Artifact, "bazel-bep-") {
		return u.Artifact
	}
	return u.Job
}

type sameSuiteReport struct {
	unit    suiteUnit
	side    string
	pkg     string
	flags   *goFlags // a Bazel unit's, read from its BEP canonical command line
	key     string   // suite, and a Bazel unit's race setting and tags
	actions map[string]map[string]bool
}

// sameSuitePair is one suite that ran a moved test at the base: with one race setting and tag
// set for Bazel units, or as native reports, whose flags the reader does not read.
type sameSuitePair struct {
	Suite       string      `json:"suite"`
	Flags       *goFlags    `json:"flags,omitempty"`
	Native      bool        `json:"native,omitempty"`
	Base        []suiteUnit `json:"base"`
	Head        []suiteUnit `json:"head"`
	HeadResult  string      `json:"head_result"`
	UnitChanged bool        `json:"unit_changed"`
	// Status is same or declared, which pass, or missing or no-step, which fail.
	Status string `json:"status"`
	key    string
}

type sameSuiteMove struct {
	moveInput
	Status string          `json:"status"`
	Pairs  []sameSuitePair `json:"pairs"`
}

// readSameSuiteReports gathers each report's suite, unit and test actions. The flags of a BEP
// result come from its invocation's canonical command line, with the target package's BUILD file
// at the report's own commit read for rule attributes that would override them. A native report
// keeps its declared command and the step of its bound job log that printed it.
func readSameSuiteReports(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo) ([]sameSuiteReport, error) {
	// A move's from package is read against the base commit's module layout, its to package
	// against the head's.
	baseLayout, err := src.layout(ctx, m.BaseSHA)
	if err != nil {
		return nil, err
	}
	headLayout, err := src.layout(ctx, m.HeadSHA)
	if err != nil {
		return nil, err
	}
	for _, mv := range m.Moves {
		if _, err := baseLayout.packageDirectory(mv.From); err != nil {
			return nil, fmt.Errorf("move %+v: %w", mv, err)
		}
		if _, err := headLayout.packageDirectory(mv.To); err != nil {
			return nil, fmt.Errorf("move %+v: %w", mv, err)
		}
	}
	var out []sameSuiteReport
	checked := make(map[[2]string]bool)
	for _, p := range reports {
		pkg := comparisonPackage(p.input)
		named := slices.ContainsFunc(m.Moves, func(mv moveInput) bool {
			return p.input.Side == "base" && mv.From == pkg || p.input.Side == "head" && mv.To == pkg
		})
		if !named {
			return nil, fmt.Errorf("report %s: package %s is no move's %s package", p.input.Name, pkg, map[string]string{"base": "from", "head": "to"}[p.input.Side])
		}
		suite, _, _ := strings.Cut(p.source.JobName, " / ")
		unit := suiteUnit{Report: p.input.Name, Suite: suite, Job: p.source.JobName, RunID: p.source.RunID, Attempt: p.source.Attempt, JobID: p.source.JobID, Commit: p.source.HeadSHA}
		if p.source.Artifact != nil {
			unit.Artifact = p.source.Artifact.Name
		}
		r := sameSuiteReport{unit: unit, side: p.input.Side, pkg: pkg, key: suite + " native"}
		if p.input.BEP != nil {
			flags, err := bepFlags(p.stream)
			if err != nil {
				return nil, fmt.Errorf("report %s: %w", p.input.Name, err)
			}
			directory, err := labelDirectory(p.input.BEP.Result.Label)
			if err != nil {
				return nil, err
			}
			if place := [2]string{p.source.HeadSHA, directory}; !checked[place] {
				if err := src.targetAttributes(ctx, place[0], place[1]); err != nil {
					return nil, fmt.Errorf("report %s: %w", p.input.Name, err)
				}
				checked[place] = true
			}
			r.flags, r.key = &flags, suite+" "+flags.key()
		} else {
			r.unit.Native = declaredStep(files, m.Sources, p)
		}
		actions, err := testActions(p.path)
		if err != nil {
			return nil, fmt.Errorf("report %s: %w", p.input.Name, err)
		}
		r.actions = actions
		out = append(out, r)
	}
	return out, nil
}

// declaredStep finds the job log bound for a native report's own job and the step in it that
// printed the report's declared command. A missing log or step is the report's problem, which
// fails its row.
func declaredStep(files *sourceFiles, sources []sourceInput, p preparedReport) *nativeStep {
	n := &nativeStep{Command: p.input.NativeCommand}
	i := slices.IndexFunc(sources, func(s sourceInput) bool {
		return s.Log != nil && s.RunID == p.source.RunID && s.Attempt == p.source.Attempt && s.JobID == p.source.JobID
	})
	if i < 0 {
		n.Problem = fmt.Sprintf("no step identity: no job log of job %d is bound", p.source.JobID)
		return n
	}
	name, err := files.get(inputRef{Source: sources[i].Key})
	if err == nil {
		n.Step, err = producingStep(name, p.source.JobName, p.input.NativeCommand)
	}
	if err != nil {
		n.Problem = "no step identity: " + err.Error()
	}
	return n
}

// units names a pair's distinct units, in order.
func units(us []suiteUnit) string {
	return strings.Join(unitSet(us), "|")
}

func unitSet(us []suiteUnit) []string {
	var names []string
	for _, u := range us {
		names = append(names, u.unit())
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// sameSuite finds, for each moved test, each suite that ran it at the base and requires the test
// to pass at the head in a report of that suite, in the test's new package. A Bazel unit's pair
// also needs the same race setting and tags. A native pair needs each report's producing step: it
// is DECLARED, never compared on flags. Either may run in another unit of the suite at the head.
func sameSuite(m *proofManifest, reports []sameSuiteReport) []sameSuiteMove {
	var moves []sameSuiteMove
	for _, mv := range m.Moves {
		move := sameSuiteMove{moveInput: mv}
		index := make(map[string]int)
		for _, r := range reports {
			a := r.actions[mv.Test]
			if r.side != "base" || r.pkg != mv.From || !a["pass"] && !a["fail"] {
				continue
			}
			i, ok := index[r.key]
			if !ok {
				i = len(move.Pairs)
				index[r.key] = i
				move.Pairs = append(move.Pairs, sameSuitePair{Suite: r.unit.Suite, Flags: r.flags, Native: r.flags == nil, key: r.key})
			}
			move.Pairs[i].Base = append(move.Pairs[i].Base, r.unit)
		}
		move.Status = "same"
		if len(move.Pairs) == 0 {
			move.Status = "no-base-run"
		}
		for i := range move.Pairs {
			pair := &move.Pairs[i]
			seen := make(map[string]bool)
			for _, r := range reports {
				if r.side != "head" || r.pkg != mv.To || r.key != pair.key {
					continue
				}
				pair.Head = append(pair.Head, r.unit)
				for action := range r.actions[mv.Test] {
					seen[action] = true
				}
			}
			switch {
			case seen["fail"]:
				pair.HeadResult = "fail"
			case seen["pass"]:
				pair.HeadResult = "pass"
			case seen["skip"]:
				pair.HeadResult = "skip"
			case len(seen) > 0:
				pair.HeadResult = "unfinished"
			default:
				pair.HeadResult = "absent"
			}
			pair.UnitChanged = !slices.Equal(unitSet(pair.Base), unitSet(pair.Head))
			stepless := slices.ContainsFunc(append(slices.Clone(pair.Base), pair.Head...), func(u suiteUnit) bool { return u.Native != nil && u.Native.Problem != "" })
			switch {
			case stepless:
				pair.Status = "no-step"
			case pair.HeadResult != "pass":
				pair.Status = "missing"
			case !pair.Native:
				pair.Status = "same"
			default:
				pair.Status = "declared"
			}
			switch {
			case pair.Status != "same" && pair.Status != "declared":
				move.Status = "failed"
			case pair.Status == "declared" && move.Status == "same":
				move.Status = "declared"
			}
		}
		moves = append(moves, move)
	}
	return moves
}

// declaredLine is a native pair's DECLARED row: the declared command, unit and producing step of
// its base reports and, where they differ, of its head reports.
func declaredLine(move sameSuiteMove, pair sameSuitePair) string {
	native := func(us []suiteUnit, field func(*nativeStep) string) string {
		var values []string
		for _, u := range us {
			values = append(values, field(u.Native))
		}
		slices.Sort(values)
		return strings.Join(slices.Compact(values), "|")
	}
	command := func(n *nativeStep) string { return strings.Join(n.Command, " ") }
	step := func(n *nativeStep) string { return n.Step }
	line := fmt.Sprintf("DECLARED %s suite=%s unit=%q", move.Test, pair.Suite, units(pair.Base))
	if pair.UnitChanged {
		line += fmt.Sprintf(" head_unit=%q", units(pair.Head))
	}
	line += fmt.Sprintf(" native_command=%q", native(pair.Base, command))
	if h := native(pair.Head, command); h != native(pair.Base, command) {
		line += fmt.Sprintf(" head_native_command=%q", h)
	}
	line += fmt.Sprintf(" step=%q", native(pair.Base, step))
	if h := native(pair.Head, step); h != native(pair.Base, step) {
		line += fmt.Sprintf(" head_step=%q", h)
	}
	return line + fmt.Sprintf(" base=%s head=%s", pair.Base[0].Commit, pair.Head[0].Commit)
}

// baseSteps names the producing step of each native base report of a failing pair, so a consumer
// can read it.
func baseSteps(pair sameSuitePair) string {
	var s string
	for _, u := range pair.Base {
		if u.Native != nil {
			s += fmt.Sprintf(" base_step=%q", u.Native.Step)
		}
	}
	return s
}

func runSameSuite(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo, output string, record *invocation) (int, error) {
	read, err := readSameSuiteReports(ctx, m, files, reports, src)
	if err != nil {
		return -1, err
	}
	moves := sameSuite(m, read)
	var lines []string
	failed, declared := 0, 0
	for _, move := range moves {
		if move.Status != "same" && move.Status != "declared" {
			failed++
		}
		if move.Status == "no-base-run" {
			lines = append(lines, fmt.Sprintf("NOBASE %s %s->%s", move.Test, move.From, move.To))
			continue
		}
		for _, pair := range move.Pairs {
			flags := "native"
			if pair.Flags != nil {
				flags = pair.Flags.key()
			}
			line := fmt.Sprintf("%s %s->%s suite=%s %s base=%s head=%s", move.Test, move.From, move.To, pair.Suite, flags, units(pair.Base), units(pair.Head))
			if pair.UnitChanged {
				line += " unit=changed"
			}
			switch pair.Status {
			case "same":
				lines = append(lines, "SAME "+line)
			case "declared":
				declared++
				lines = append(lines, declaredLine(move, pair))
			case "missing":
				lines = append(lines, "MISSING "+line+baseSteps(pair)+" result="+pair.HeadResult)
			case "no-step":
				var problems []string
				for _, u := range append(slices.Clone(pair.Base), pair.Head...) {
					if u.Native.Problem != "" {
						problems = append(problems, u.Report+": "+u.Native.Problem)
					}
				}
				lines = append(lines, "NOSTEP "+line+" "+strings.Join(problems, "; "))
			}
		}
	}
	lines = append(lines, fmt.Sprintf("SAME-SUITE moves=%d failed=%d declared=%d", len(moves), failed, declared))
	model := struct {
		Moves []sameSuiteMove `json:"moves"`
	}{moves}
	return writeModel(output, "same-suite-model", "same-suite.json", model, lines, failed, record)
}
