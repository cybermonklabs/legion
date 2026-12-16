package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// BuildGo writes to out each Go test binary run executes for the models' Go tests, each built with
// go test -c in a scratch tree of the model, as run's go test would build it there: with the entry's
// tags and -trimpath, and goEnv's environment at the deep depth, so with the tree's own workspace.
// GoBinary names each one's path:
//   - the entry's test binary, which the go-tests stage runs;
//   - for an entry with a fuzz target, its fuzz build (go test -c -fuzz instruments the build),
//     which the fuzz stage runs;
//   - for each fault of a property the entry decides, the test binary of the fault's patched tree,
//     which the fault's check runs.
//
// It also writes out/test2json, the event converter each run of a binary goes through, built from
// the Go SDK's cmd/test2json: the SDK ships no binary of it, and `go tool test2json` would build it
// where the run happens.
//
// run with Options.GoBinaries set to out runs these binaries in place of go test.
func (r Runner) BuildGo(ctx context.Context, models []manifest.Model, out string) error {
	if r.Capture == nil {
		r.Capture = checker.Capture
	}
	if r.Packages == nil {
		r.Packages = (&selection.Packages{Root: r.Root, Run: r.Capture}).List
	}
	out, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "legion-models-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	s := session{Runner: r, work: work, env: checker.Environment(), options: Options{Depth: "deep"}}
	if slices.ContainsFunc(models, func(m manifest.Model) bool { return len(m.GoTests) > 0 }) {
		if err := s.buildTest2JSON(ctx, out); err != nil {
			return err
		}
	}
	for _, m := range models {
		for _, test := range m.GoTests {
			if err := s.buildGo(ctx, m, test, manifest.Fault{}, false, out); err != nil {
				return fmt.Errorf("%s %s: %w", m.ID, test.Name, err)
			}
			if test.Fuzz != "" {
				if err := s.buildGo(ctx, m, test, manifest.Fault{}, true, out); err != nil {
					return fmt.Errorf("%s %s fuzz: %w", m.ID, test.Name, err)
				}
			}
			for _, f := range m.Faults {
				if !slices.ContainsFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates && p.GoTest == test.Name }) {
					continue
				}
				if err := s.buildGo(ctx, m, test, f, false, out); err != nil {
					return fmt.Errorf("%s %s fault %s: %w", m.ID, test.Name, f.Name, err)
				}
			}
		}
	}
	return nil
}

// GoBinary is the path under dir of the test binary BuildGo writes for a Go test entry of model m:
// <model>/<entry>/test, <model>/<entry>/fuzz for the fuzz build, and <model>/<entry>/faults/<fault>
// for a fault's.
func GoBinary(dir string, m manifest.Model, test manifest.GoTest, fuzz bool, fault string) string {
	switch {
	case fuzz:
		return filepath.Join(dir, m.ID, test.Name, "fuzz")
	case fault != "":
		return filepath.Join(dir, m.ID, test.Name, "faults", fault)
	}
	return filepath.Join(dir, m.ID, test.Name, "test")
}

// Test2JSON is the path under dir of the event converter BuildGo writes.
func Test2JSON(dir string) string { return filepath.Join(dir, "test2json") }

// buildTest2JSON writes Test2JSON(out) from the SDK's cmd/test2json, outside any workspace.
func (s *session) buildTest2JSON(ctx context.Context, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	env := maps.Clone(s.env)
	env["GOWORK"] = "off"
	built := s.Capture(ctx, checker.Command{Args: []string{"go", "build", "-trimpath", "-o", Test2JSON(out), "cmd/test2json"}, Dir: out, Env: env})
	if built.Problem != "" {
		return fmt.Errorf("go build cmd/test2json: %s", built.Problem)
	}
	if built.Code != 0 || !manifest.RegularFile(Test2JSON(out)) {
		return fmt.Errorf("go build cmd/test2json exited %d and wrote no %s: %s", built.Code, Test2JSON(out), strings.TrimSpace(built.Text))
	}
	return nil
}

// buildGo writes one test binary of an entry: its test binary in a tree of the model, or in the tree
// of the fault f where f names one, or its fuzz build.
func (s *session) buildGo(ctx context.Context, m manifest.Model, test manifest.GoTest, f manifest.Fault, fuzz bool, out string) error {
	var tree string
	var err error
	if f.Name != "" {
		tree, err = s.faultTree(ctx, m, f, treeOptions{test: &test})
	} else {
		tree, err = s.tree(ctx, m, treeOptions{test: &test})
	}
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	bin := GoBinary(out, m, test, fuzz, f.Name)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	pkg := selection.GoPackage(test.Package)
	args := buildGoCommand(test, bin, pkg)
	what := ""
	switch {
	case fuzz:
		args = buildFuzzCommand(test, bin, pkg)
		what = " fuzz " + test.Fuzz
	case f.Name != "":
		what = " fault " + f.Name
	}
	built := s.Capture(ctx, checker.Command{Args: args, Dir: filepath.Join(tree, test.Module), Env: s.goEnv(m, tree, "", m.Depths[s.options.Depth])})
	if built.Problem != "" {
		return fmt.Errorf("go test -c: %s", built.Problem)
	}
	if built.Code != 0 {
		return fmt.Errorf("go test -c exited %d: %s", built.Code, strings.TrimSpace(built.Text))
	}
	if !manifest.RegularFile(bin) {
		return fmt.Errorf("go test -c wrote no test binary at %s (a package with no test files?)", bin)
	}
	var took float64
	if built.Elapsed != nil {
		took = built.Elapsed.Seconds()
	}
	_, err = fmt.Fprintf(s.Stdout, "models: built %s %s%s%s in %.1fs\n", test.Module, pkg, tagsLabel(test.Tags), what, took)
	return err
}

// buildGoCommand is the go test -c that writes an entry's test binary at bin: run's build flags.
func buildGoCommand(test manifest.GoTest, bin, pkg string) []string {
	return goCommand(test, "test", "-c", "-trimpath", "-o", bin, pkg)
}

// buildFuzzCommand is the go test -c that writes an entry's fuzz build at bin: the fuzz stage's
// build flags, with -fuzz of its one fuzz target, which instruments the build.
func buildFuzzCommand(test manifest.GoTest, bin, pkg string) []string {
	return goCommand(test, "test", "-c", "-trimpath", "-fuzz", "^"+test.Fuzz+"$", "-o", bin, pkg)
}

func tagsLabel(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return " (tags " + strings.Join(tags, ",") + ")"
}
