package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

func quintFixture(t *testing.T) (*session, selection.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	m.Quint = manifest.Quint{Main: "model.qnt", Module: "main", Tests: []string{"model.qnt"}}
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}}
	m.Depths["ci"] = manifest.Depth{Exhaustive: &manifest.Search{}}
	s.env["QUINT"], s.env["QUINT_VERSION"], s.env["QUINT_EVALUATOR_VERSION"] = "/quint", "0.35.0", "0.8.0"
	return s, selection.Model{Model: m}
}

func TestSelectedSimulationAbsentAtDepthIsNoResult(t *testing.T) {
	s, m := quintFixture(t)
	m.Stages = []string{"typecheck", "simulate"}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[1] != "typecheck" {
			t.Fatal(c.Args)
		}
		if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return checker.Output{Elapsed: new(250 * time.Millisecond)}
	}
	s.model(t.Context(), m, nil)
	rows := s.results.Rows
	if s.results.ExitCode() != 1 || len(rows) != 2 || !strings.HasPrefix(rows[0].Line(), "PASS fixture typecheck: ") || !strings.HasPrefix(rows[1].Line(), "NORESULT fixture mutex simulate: selected check did not produce a result") {
		t.Fatal(rows)
	}
}

func TestNotRunSearchHasNoTimeAndExitsThree(t *testing.T) {
	s, m := quintFixture(t)
	t.Setenv("MODELS_JAVA", "0")
	m.Stages = []string{"exhaustive"}
	m.Faults = []manifest.Fault{{Name: "planted", Violates: "mutex"}}
	s.Tools = func(_ context.Context, _ string, java bool, _ io.Writer) (map[string]string, error) {
		if java {
			t.Fatal("attempted to install Java")
		}
		return map[string]string{"QUINT": "/quint", "QUINT_VERSION": "0.35.0", "QUINT_EVALUATOR_VERSION": "0.8.0", "APALACHE_VERSION": "0.62.4"}, nil
	}
	s.Capture = func(context.Context, checker.Command) checker.Output {
		t.Fatal("started TLC without Java")
		return checker.Output{}
	}
	run(t, s.Runner, []selection.Model{m}, Options{Depth: "ci"}, 3)
	out := s.Stdout.(fmt.Stringer).String()
	if !strings.Contains(out, "NOTRUN fixture mutex exhaustive:") || !strings.Contains(out, "NOTRUN fixture mutex fault planted exhaustive:") || strings.Count(out, "completed=no]") != 2 || strings.Contains(out, "time=") {
		t.Fatal(out)
	}
}

func TestQuintStaticUsesDepthOverridesAndOnlyItsInputs(t *testing.T) {
	s, m := quintFixture(t)
	m.Stages = []string{"typecheck", "test"}
	m.Depths["ci"] = manifest.Depth{Simulate: &manifest.Search{Main: "./sample.qnt", Seed: "0x12", Samples: "17"}, Exhaustive: &manifest.Search{Main: "sample.qnt"}}
	m.Inputs = append(m.Inputs, manifest.Input{Path: "fixed/test.qnt", Depth: "ci", Use: "quint-test"}, manifest.Input{Path: "fixed/deep.qnt", Depth: "deep", Use: "quint-test"})
	for _, name := range []string{"model/sample.qnt", "fixed/test.qnt", "fixed/deep.qnt"} {
		file(t, s.Root, name, "")
	}
	var paths []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		qnt := c.Args[2]
		if !manifest.RegularFile(qnt) {
			t.Fatal(qnt)
		}
		tree := filepath.Dir(c.Dir)
		p, err := filepath.Rel(tree, qnt)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
		for _, name := range []string{"fixed/data.json", "fixed/deep.qnt", "source/logic.go"} {
			if manifest.RegularFile(filepath.Join(tree, name)) {
				t.Fatalf("copied %s", name)
			}
		}
		switch c.Args[1] {
		case "typecheck":
			result := c.Args[4]
			if manifest.RegularFile(result) || manifest.RegularFile(filepath.Join(tree, "fixed/test.qnt")) {
				t.Fatalf("unexpected file in %s", tree)
			}
			if err := os.WriteFile(result, []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			return checker.Output{}
		case "test":
			if !manifest.RegularFile(filepath.Join(tree, "fixed/test.qnt")) || !slices.Contains(c.Args, "--seed=0x12") || !slices.Contains(c.Args, "--max-samples=17") || slices.Contains(c.Args, "--main") != (p == "model/model.qnt") {
				t.Fatal(c.Args)
			}
			return checker.Output{Text: "  1 passing (2ms)\n"}
		default:
			t.Fatal(c.Args)
			return checker.Output{}
		}
	}
	s.model(t.Context(), m, nil)
	if s.results.ExitCode() != 0 || !slices.Equal(paths, []string{"model/model.qnt", "model/sample.qnt", "model/model.qnt", "fixed/test.qnt"}) {
		t.Fatalf("paths: %v, rows: %v", paths, s.results.Rows)
	}
}
