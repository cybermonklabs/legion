// Package proof builds the Lean proof of the reuse rule, checks the pinned statements, and runs
// the proved rule as an oracle so a difference test can compare the shipped decision code against
// the same definition the theorems speak about.
package proof

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed Core.lean Pin.lean Oracle.lean
var sources embed.FS

// ExpectedTheorems names the pinned theorems. A build that prints no axioms line for one of these
// checked nothing and fails.
var ExpectedTheorems = []string{"Incr.reuse_sound", "Incr.decide_sound"}

// MaterializeSources writes the committed .lean sources into dir, which it creates if absent, so a
// caller can Build them from a writable copy without relying on the runfiles layout.
func MaterializeSources(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"Core.lean", "Pin.lean", "Oracle.lean"} {
		data, err := sources.ReadFile(name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// leanCommand resolves the Lean executable. It looks up "lean" on PATH first, so a Bazel run that
// puts the lean tool group on PATH finds it, and falls back to the LEGION_LEAN environment variable
// when PATH has none, so a plain `go test` finds a Lean named only by that variable.
func leanCommand() (string, error) {
	if p, err := exec.LookPath("lean"); err == nil {
		return p, nil
	}
	if p := os.Getenv("LEGION_LEAN"); p != "" {
		return p, nil
	}
	return "", errors.New("proof: no lean command: not on PATH and LEGION_LEAN is unset")
}

// Built reports what a Build checked.
type Built struct {
	// Axioms maps each theorem that printed an axioms line to the axioms it depends on.
	Axioms map[string][]string
	// OleanDir holds Core.olean and is the LEAN_PATH the oracle runs under.
	OleanDir string
	// Output is everything lean printed while building and checking.
	Output string

	dir string
}

var axiomsLine = regexp.MustCompile(`^'([^']+)' depends on axioms: \[(.*)\]$`)
var noAxiomsLine = regexp.MustCompile(`^'([^']+)' does not depend on any axioms$`)

// Build compiles the proof and the pin file and reports what it checked. It compiles Core.lean to
// Core.olean in workDir, checks Pin.lean against it, and fails when lean exits non-zero, when its
// output holds an error or the word sorry, or when any expected theorem printed no axioms line.
func Build(ctx context.Context, dir, workDir string) (Built, error) {
	lean, err := leanCommand()
	if err != nil {
		return Built{}, err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return Built{}, err
	}
	olean := filepath.Join(workDir, "Core.olean")

	coreOut, coreErr := runLean(ctx, lean, dir, nil, "-o", olean, "Core.lean")
	if coreErr != nil {
		return Built{}, fmt.Errorf("proof: Core.lean did not compile: %w\n%s", coreErr, coreOut)
	}
	pinOut, pinErr := runLean(ctx, lean, dir, []string{"LEAN_PATH=" + workDir}, "Pin.lean")
	if pinErr != nil {
		return Built{}, fmt.Errorf("proof: Pin.lean did not check: %w\n%s", pinErr, pinOut)
	}

	out := coreOut + pinOut
	if strings.Contains(out, "error:") {
		return Built{}, fmt.Errorf("proof: lean reported an error:\n%s", out)
	}
	if strings.Contains(strings.ToLower(out), "sorry") {
		return Built{}, fmt.Errorf("proof: lean output holds `sorry`:\n%s", out)
	}

	axioms := parseAxioms(out)
	for _, th := range ExpectedTheorems {
		if _, ok := axioms[th]; !ok {
			return Built{}, fmt.Errorf("proof: nothing was checked: no axioms line for %s", th)
		}
	}
	return Built{Axioms: axioms, OleanDir: workDir, Output: out, dir: dir}, nil
}

func parseAxioms(out string) map[string][]string {
	m := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if sm := axiomsLine.FindStringSubmatch(line); sm != nil {
			var axs []string
			for _, a := range strings.Split(sm[2], ",") {
				if a = strings.TrimSpace(a); a != "" {
					axs = append(axs, a)
				}
			}
			m[sm[1]] = axs
			continue
		}
		if sm := noAxiomsLine.FindStringSubmatch(line); sm != nil {
			m[sm[1]] = nil
		}
	}
	return m
}

func runLean(ctx context.Context, lean, cwd string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, lean, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), extraEnv...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

// Answer is the oracle's decision for one case.
type Answer struct {
	ID     string
	Reuse  bool
	Result string
}

// Oracle answers generated cases with the proved rule.
type Oracle struct {
	dir      string
	oleanDir string
}

// NewOracle returns an oracle that runs the Oracle.lean of a Build.
func NewOracle(b Built) *Oracle {
	return &Oracle{dir: b.dir, oleanDir: b.OleanDir}
}

// Answer runs the proved rule over cases and returns one answer per case, in order. Each case is a
// line in the format Oracle.lean reads: `<id>` tab `<world>` tab `<records>`. It fails when the
// oracle answered a different number of cases than it was given, or returned an id that was not
// sent.
func (o *Oracle) Answer(ctx context.Context, cases []string) ([]Answer, error) {
	if len(cases) == 0 {
		return nil, nil
	}
	lean, err := leanCommand()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, lean, "--run", "Oracle.lean")
	cmd.Dir = o.dir
	cmd.Env = append(os.Environ(), "LEAN_PATH="+o.oleanDir)
	cmd.Stdin = strings.NewReader(strings.Join(cases, "\n") + "\n")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("proof: oracle failed: %w\n%s", err, errBuf.String())
	}

	sent := make(map[string]bool, len(cases))
	for _, c := range cases {
		id := c
		if i := strings.IndexByte(c, '\t'); i >= 0 {
			id = c[:i]
		}
		sent[id] = true
	}

	trimmed := strings.TrimRight(out.String(), "\n")
	var lines []string
	if trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	if len(lines) != len(cases) {
		return nil, fmt.Errorf("proof: oracle answered %d cases, sent %d", len(lines), len(cases))
	}

	answers := make([]Answer, 0, len(lines))
	for _, ln := range lines {
		parts := strings.Split(ln, "\t")
		if len(parts) != 3 {
			return nil, fmt.Errorf("proof: cannot parse oracle line %q", ln)
		}
		if !sent[parts[0]] {
			return nil, fmt.Errorf("proof: oracle returned id %q that was not sent", parts[0])
		}
		a := Answer{ID: parts[0]}
		switch parts[1] {
		case "reuse":
			a.Reuse = true
			a.Result = parts[2]
		case "run":
		default:
			return nil, fmt.Errorf("proof: unknown decision %q in oracle line %q", parts[1], ln)
		}
		answers = append(answers, a)
	}
	return answers, nil
}
