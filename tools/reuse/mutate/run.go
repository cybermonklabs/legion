package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

const mutantDeadline = 15 * time.Minute

// Snapshot is the copy of the Go sources every mutant of one run compiles. A run reads the tree
// once, into its own directory, and overlays every file of the decision, the harness and this tool
// from that copy, so an edit to the working tree while the run is going cannot mix two versions of
// the tree into one mutant.
type Snapshot struct {
	Root  string
	Dir   string
	Files map[string]string
}
var snapshotPackages = []string{"reuse", "reuse/internal/fields", "reuse/proof", "reuse/proof/enum", "reuse/mutate"}
var snapshotPackages = []string{"reuse", "reuse/proof", "reuse/proof/enum", "reuse/mutate"}

func takeSnapshot(root, dir string) (*Snapshot, error) {
	snap := &Snapshot{Root: root, Dir: dir, Files: map[string]string{}}
	for _, pkg := range snapshotPackages {
		entries, err := os.ReadDir(filepath.Join(root, pkg))
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(dir, pkg), 0o755); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			rel := pkg + "/" + name
			data, err := os.ReadFile(filepath.Join(root, rel))
			if err != nil {
				return nil, err
			}
			copied := filepath.Join(dir, pkg, name)
			if err := os.WriteFile(copied, data, 0o644); err != nil {
				return nil, err
			}
			snap.Files[rel] = copied
		}
	}
	return snap, nil
}

func (s *Snapshot) writeOverlay(path string, mutated map[string]string) error {
	replace := map[string]string{}
	for rel, copied := range s.Files {
		replace[filepath.Join(s.Root, rel)] = copied
	}
	for rel, file := range mutated {
		if _, held := s.Files[rel]; !held {
			return fmt.Errorf("the snapshot holds no %s", rel)
		}
		replace[filepath.Join(s.Root, rel)] = file
	}
	var out strings.Builder
	out.WriteString(`{"Replace":{`)
	for i, from := range slices.Sorted(maps.Keys(replace)) {
		if i > 0 {
			out.WriteString(",")
		}
		fmt.Fprintf(&out, "%q:%q", from, replace[from])
	}
	out.WriteString("}}")
	return os.WriteFile(path, []byte(out.String()), 0o644)
}

func buildChecker(ctx context.Context, root, overlay, bin string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "build", "-overlay="+overlay, "-o", bin, "./reuse/mutate")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runChecker(ctx context.Context, bin, root, golden, unknown string) (string, int) {
	cmd := exec.CommandContext(ctx, bin, "-check", "-oracle", golden, "-unknown-out", unknown)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), codeAgree
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode()
	}
	return string(out) + err.Error() + "\n", -1
}

const (
	stateKilled     = "killed"
	stateSurvivor   = "survivor"
	stateNoCompile  = "did not compile"
	stateUnresolved = "unresolved"
)

type verdict struct {
	state  string
	reason string
	detail string
}

type killLoop struct {
	snap     *Snapshot
	oracle   *LeanOracle
	dir      string
	jobs     int
	progress io.Writer

	mu       sync.Mutex
	lines    map[string]enum.Outcome
	probe    string
	golden   string
	extended int
}

func (k *killLoop) oracleAnswers(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	outcomes, err := k.oracle.Outcomes(ctx, []string{k.probe})
	if err != nil {
		return err
	}
	if len(outcomes) != 1 || outcomes[0] != k.lines[k.probe] {
		return fmt.Errorf("the proved rule answers the line %q with %+v, the golden holds %+v", k.probe, outcomes, k.lines[k.probe])
	}
	return nil
}

func (k *killLoop) currentGolden() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.golden
}

func (k *killLoop) prove(ctx context.Context, lines []string) (int, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.oracle == nil {
		return 0, "", errors.New("the run reads a golden oracle from a file, so the lines it does not hold cannot be proved: re-run without -oracle")
	}
	var fresh []string
	for _, line := range lines {
		if _, held := k.lines[line]; !held {
			fresh = append(fresh, line)
		}
	}
	if len(fresh) == 0 {
		return 0, k.golden, nil
	}
	outcomes, err := k.oracle.Outcomes(ctx, fresh)
	if err != nil {
		return 0, "", err
	}
	if len(outcomes) != len(fresh) {
		return 0, "", fmt.Errorf("the proved rule answered %d lines of %d", len(outcomes), len(fresh))
	}
	for i, line := range fresh {
		k.lines[line] = outcomes[i]
	}
	k.extended++
	path := filepath.Join(k.dir, fmt.Sprintf("oracle-%d.txt", k.extended))
	if err := WriteGolden(path, Golden{Product: enum.Product, Lines: k.lines}); err != nil {
		return 0, "", err
	}
	k.golden = path
	return len(fresh), path, nil
}

func (k *killLoop) judge(ctx context.Context, m Mutant) verdict {
	dir, err := os.MkdirTemp("", "reuse-mutant-")
	if err != nil {
		return verdict{state: stateUnresolved, reason: err.Error()}
	}
	defer os.RemoveAll(dir)
	src, err := os.ReadFile(k.snap.Files[m.File])
	if err != nil {
		return verdict{state: stateUnresolved, reason: err.Error()}
	}
	mutated := filepath.Join(dir, m.Stem+".go")
	if err := os.WriteFile(mutated, m.Apply(src), 0o644); err != nil {
		return verdict{state: stateUnresolved, reason: err.Error()}
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := k.snap.writeOverlay(overlay, map[string]string{m.File: mutated}); err != nil {
		return verdict{state: stateUnresolved, reason: err.Error()}
	}
	deadline, stop := context.WithTimeout(ctx, mutantDeadline)
	defer stop()
	bin := filepath.Join(dir, "check")
	if out, err := buildChecker(deadline, k.snap.Root, overlay, bin); err != nil {
		return failedBuild(out, err, mutated, k.snap.Root)
	}
	unknown := filepath.Join(dir, "unknown.txt")
	out, code := runChecker(deadline, bin, k.snap.Root, k.currentGolden(), unknown)
	switch code {
	case codeAgree:
		return verdict{state: stateSurvivor, reason: "the whole bound agrees"}
	case codeDisagree:
		return verdict{state: stateKilled, reason: "disagreement", detail: out}
	case codeUnknown:
		return k.judgeUnknown(deadline, bin, unknown, out)
	default:
		return verdict{state: stateUnresolved, reason: fmt.Sprintf("the checker exited %d", code), detail: out}
	}
}

func (k *killLoop) judgeUnknown(ctx context.Context, bin, unknown, first string) verdict {
	lines, err := readUnknown(unknown)
	if err != nil {
		return verdict{state: stateUnresolved, reason: err.Error(), detail: first}
	}
	added, golden, err := k.prove(ctx, lines)
	if err != nil {
		if k.oracle == nil {
			return verdict{state: stateUnresolved, reason: err.Error(), detail: first}
		}
		if healthy := k.oracleAnswers(ctx); healthy != nil {
			return verdict{state: stateUnresolved, reason: err.Error(), detail: "the proved rule also refused a line of the golden: " + healthy.Error() + "\n" + first}
		}
		return verdict{state: stateKilled, reason: "the proved rule cannot read the lines it renders: " + firstLine(err.Error(), err), detail: first}
	}
	out, code := runChecker(ctx, bin, k.snap.Root, golden, unknown)
	switch code {
	case codeAgree:
		return verdict{state: stateSurvivor, reason: fmt.Sprintf("the whole bound agrees, %d new lines proved", added)}
	case codeDisagree:
		return verdict{state: stateKilled, reason: fmt.Sprintf("disagreement-after-proving %d new lines", added), detail: out}
	default:
		return verdict{state: stateUnresolved, reason: fmt.Sprintf("the checker exited %d after proving %d new lines", code, added), detail: out}
	}
}

func failedBuild(out string, err error, mutated, builtIn string) verdict {
	if !namesFile(out, mutated, builtIn) {
		return verdict{state: stateUnresolved, reason: "the build failed for a reason other than the mutation: " + firstLine(out, err), detail: out}
	}
	return verdict{state: stateNoCompile, reason: firstLine(out, err)}
}

func namesFile(out, file, builtIn string) bool {
	want, err := os.Stat(file)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(out, "\n") {
		path, _, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(builtIn, path)
		}
		if named, err := os.Stat(path); err == nil && os.SameFile(named, want) {
			return true
		}
	}
	return false
}

func firstLine(out string, err error) string {
	for line := range strings.SplitSeq(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return trimmed
	}
	return err.Error()
}

func (k *killLoop) walk(ctx context.Context, mutants []Mutant) []verdict {
	verdicts := make([]verdict, len(mutants))
	next := make(chan int)
	var wait sync.WaitGroup
	var done int
	var count sync.Mutex
	for range max(k.jobs, 1) {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for at := range next {
				verdicts[at] = k.judge(ctx, mutants[at])
				count.Lock()
				done++
				fmt.Fprintf(k.progress, "[%d/%d] %s %s %s\n", done, len(mutants), verdicts[at].state, mutants[at].ID, verdicts[at].reason)
				count.Unlock()
			}
		}()
	}
	for at := range mutants {
		next <- at
	}
	close(next)
	wait.Wait()
	return verdicts
}
