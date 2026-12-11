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

// nativeFlags reads them from the native producer's recorded go test command.
func nativeFlags(command []string) (goFlags, error) {
	f := goFlags{Tags: []string{}}
	for i := 2; i < len(command); i++ {
		arg := command[i]
		if arg == "-args" || arg == "--args" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		switch name {
		case "race":
			switch {
			case !hasValue || value == "true" || value == "1":
				f.Race = true
			case value == "false" || value == "0":
				f.Race = false
			default:
				return goFlags{}, fmt.Errorf("unrecognized race flag %q", arg)
			}
		case "tags":
			if !hasValue {
				if i+1 >= len(command) {
					return goFlags{}, fmt.Errorf("tags flag has no value")
				}
				i++
				value = command[i]
			}
			f.Tags = goTags(value)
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
	Report   string `json:"report"`
	Suite    string `json:"suite"`
	Job      string `json:"job"`
	Artifact string `json:"artifact,omitempty"`
	RunID    int64  `json:"run_id"`
	Attempt  int    `json:"attempt"`
	JobID    int64  `json:"job_id"`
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
	flags   goFlags
	key     string // suite, race setting and tags
	actions map[string]map[string]bool
}

// sameSuitePair is one suite, race setting and tag set that ran a moved test at the base.
type sameSuitePair struct {
	Suite       string      `json:"suite"`
	Flags       goFlags     `json:"flags"`
	Base        []suiteUnit `json:"base"`
	Head        []suiteUnit `json:"head"`
	HeadResult  string      `json:"head_result"`
	UnitChanged bool        `json:"unit_changed"`
	key         string
}

type sameSuiteMove struct {
	moveInput
	Status string          `json:"status"`
	Pairs  []sameSuitePair `json:"pairs"`
}

// readSameSuiteReports gathers each report's suite, unit, flags and test actions. The flags of a
// BEP result come from its invocation's canonical command line, with the target package's BUILD
// file at the report's own commit read for rule attributes that would override them.
func readSameSuiteReports(ctx context.Context, m *proofManifest, reports []preparedReport, src *sourceRepo) ([]sameSuiteReport, error) {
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
		unit := suiteUnit{Report: p.input.Name, Suite: suite, Job: p.source.JobName, RunID: p.source.RunID, Attempt: p.source.Attempt, JobID: p.source.JobID}
		if p.source.Artifact != nil {
			unit.Artifact = p.source.Artifact.Name
		}
		var flags goFlags
		var err error
		if p.input.BEP != nil {
			if flags, err = bepFlags(p.stream); err != nil {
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
		} else if flags, err = nativeFlags(p.input.NativeCommand); err != nil {
			return nil, fmt.Errorf("report %s: %w", p.input.Name, err)
		}
		actions, err := testActions(p.path)
		if err != nil {
			return nil, fmt.Errorf("report %s: %w", p.input.Name, err)
		}
		out = append(out, sameSuiteReport{unit, p.input.Side, pkg, flags, suite + " " + flags.key(), actions})
	}
	return out, nil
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

// sameSuite finds, for each moved test, each suite that ran it at the base with its race setting
// and tags, and requires the test to pass at the head in a report of that suite, with the same
// race setting and tags, in the test's new package.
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
				move.Pairs = append(move.Pairs, sameSuitePair{Suite: r.unit.Suite, Flags: r.flags, key: r.key})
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
			if pair.HeadResult != "pass" {
				move.Status = "missing"
			}
		}
		moves = append(moves, move)
	}
	return moves
}

func runSameSuite(ctx context.Context, m *proofManifest, reports []preparedReport, src *sourceRepo, output string, record *invocation) (int, error) {
	read, err := readSameSuiteReports(ctx, m, reports, src)
	if err != nil {
		return -1, err
	}
	moves := sameSuite(m, read)
	var lines []string
	failed := 0
	for _, move := range moves {
		if move.Status != "same" {
			failed++
		}
		if move.Status == "no-base-run" {
			lines = append(lines, fmt.Sprintf("NOBASE %s %s->%s", move.Test, move.From, move.To))
			continue
		}
		for _, pair := range move.Pairs {
			line := fmt.Sprintf("%s %s->%s suite=%s %s base=%s head=%s", move.Test, move.From, move.To, pair.Suite, pair.Flags.key(), units(pair.Base), units(pair.Head))
			if pair.UnitChanged {
				line += " unit=changed"
			}
			if pair.HeadResult == "pass" {
				lines = append(lines, "SAME "+line)
			} else {
				lines = append(lines, "MISSING "+line+" result="+pair.HeadResult)
			}
		}
	}
	lines = append(lines, fmt.Sprintf("SAME-SUITE moves=%d failed=%d", len(moves), failed))
	model := struct {
		Moves []sameSuiteMove `json:"moves"`
	}{moves}
	return writeModel(output, "same-suite-model", "same-suite.json", model, lines, failed, record)
}
