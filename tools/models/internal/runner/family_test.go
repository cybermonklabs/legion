package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestDeepFamilyRunNumberPrecedence(t *testing.T) {
	t.Setenv("GITHUB_RUN_NUMBER", "35")
	for _, tc := range []struct {
		explicit bool
		value    string
		want     uint64
	}{{false, "", 35}, {true, "0", 0}, {true, "51", 51}} {
		if n, err := ParseRunNumber(tc.explicit, tc.value); n != tc.want || err != nil {
			t.Fatalf("%+v: %d %v", tc, n, err)
		}
	}
	t.Setenv("GITHUB_RUN_NUMBER", "bad")
	if _, err := ParseRunNumber(false, ""); err == nil {
		t.Fatal("accepted bad run number")
	}
	t.Setenv("GITHUB_RUN_NUMBER", "")
	if _, err := ParseRunNumber(false, ""); err == nil {
		t.Fatal("accepted missing run number")
	}
}

func TestFamilyShardRunsOnceAndSummaryNamesIt(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Depth, s.options.RunNumber = "deep", 35
	m.Inputs = []manifest.Input{{Family: "approved", Path: "shards/approved_{shard}.qnt", Shards: 16, Depth: "deep", Use: "tlc-main", Timeout: "75m", Generate: []string{"generators/fake", "{shard}"}},
		{Family: "other", Path: "other/committed_{shard}.qnt", Shards: 4, Depth: "deep", Use: "tlc-main", Timeout: "10s"}}
	file(t, s.Root, "generators/fake", `#!/bin/sh
mkdir -p shards
printf 'module approved_%s { invariant mutex = true }\n' "$1" > "shards/approved_$1.qnt"
`)
	file(t, s.Root, "other/committed_3.qnt", "module committed_3 { invariant mutex = true }\n")
	selected := selected(*m, "exhaustive")
	s.results.Models = []selection.Model{selected}
	expected := []string{"shards/approved_3.qnt", "other/committed_3.qnt"}
	calls := 0
	trees := map[string]bool{}
	var generatorDeadline time.Time
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] != "/quint" && !isTLC(c) {
			if c.Args[1] != "3" || c.Args[0] != filepath.Join(c.Dir, "generators/fake") {
				t.Fatal(c)
			}
			deadline, ok := ctx.Deadline()
			if !ok || c.Timeout != 75*time.Minute || time.Until(deadline) > c.Timeout {
				t.Fatalf("generator deadline: %v (set=%t), timeout: %v", deadline, ok, c.Timeout)
			}
			generatorDeadline = deadline
			return checker.Capture(ctx, c)
		}
		if calls >= len(expected) {
			t.Fatal(c)
		}
		// One deadline bounds the generator, the transpile and the TLC run of a shard.
		if deadline, ok := ctx.Deadline(); !ok || calls == 0 && !deadline.Equal(generatorDeadline) {
			t.Fatalf("%s deadline: %v (set=%t), generator deadline: %v", c.Args[1], deadline, ok, generatorDeadline)
		}
		if isTranspile(c) {
			// Each shard is its own tree, so each is transpiled on its own, as the module it declares.
			path := filepath.Join(c.Dir, expected[calls])
			module := strings.TrimSuffix(filepath.Base(path), ".qnt")
			if trees[c.Dir] || c.Args[len(c.Args)-1] != path || describe(t, c) != "compile "+module || !manifest.RegularFile(path) {
				t.Fatal(c)
			}
			trees[c.Dir] = true
			return checker.Output{Text: "---- MODULE " + module + " ----\n====\n"}
		}
		if got, want := tlcCheckOf(t, c), "q_inv == mutex"; got != want {
			t.Fatalf("checked %q, want %q", got, want)
		}
		if want := []time.Duration{75 * time.Minute, 10 * time.Second}[calls]; c.Timeout != want {
			t.Fatalf("timeout: %v want %v", c.Timeout, want)
		}
		calls++
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	}
	if err := s.families(t.Context(), selected, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(trees) != 2 || len(s.results.Rows) != 2 || s.results.ExitCode() != 0 || !strings.HasPrefix(s.results.Rows[0].Line(), "PASS fixture family approved shard 3/16 exhaustive:") {
		t.Fatal(s.results.Rows)
	}
	if text := s.results.Summary(); !strings.Contains(text, "- `fixture` / family `approved` shard 3/16 (exhaustive): **PASS**") || !strings.Contains(text, "family `other` shard 3/4 (exhaustive): **PASS**") {
		t.Fatal(text)
	}
	for tree := range trees {
		if _, err := os.Stat(tree); !os.IsNotExist(err) {
			t.Fatalf("left family tree: %s %v", tree, err)
		}
	}
}

func TestFamilyGeneratorFailureMissingShardAndJavaGate(t *testing.T) {
	for _, tc := range []struct {
		name, script, want, detail string
		java                       bool
	}{
		{"generator fails", "exit 9", verdict.NoResult, "generator failed (exit 9)", true},
		{"generator wrote nothing", "exit 0", verdict.NoResult, "missing shard file", true},
		{"missing hold", "mkdir shards; printf 'module shard_0 {}' > shards/shard_0.qnt", verdict.NoResult, "missing hold definitions: mutex", true},
		{"committed shard missing", "", verdict.NoResult, "missing shard file", true},
		{"without Java", "exit 9", verdict.NotRun, "families run with MODELS_JAVA=1 in ci-results.yaml's formal-models job at the depth deep (its daily schedule on main, for each model a check of .dispatch/spec names)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Depth, s.java = "deep", tc.java
			in := manifest.Input{Family: "approved", Path: "shards/shard_{shard}.qnt", Shards: 2, Depth: "deep", Use: "tlc-main", Timeout: "1m"}
			if tc.script != "" {
				file(t, s.Root, "fake", "#!/bin/sh\n"+tc.script+"\n")
				in.Generate = []string{"fake", "{shard}"}
			}
			m.Inputs = []manifest.Input{in}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if !tc.java || c.Args[0] == "/quint" {
					t.Fatal(c.Args)
				}
				return checker.Capture(ctx, c)
			}
			if err := s.families(t.Context(), selected(*m, "exhaustive"), nil); err != nil {
				t.Fatal(err)
			}
			if len(s.results.Rows) != 1 || s.results.Rows[0].Verdict.Status != tc.want || !strings.Contains(s.results.Rows[0].Line(), tc.detail) {
				t.Fatal(s.results.Rows)
			}
			if !tc.java && strings.Contains(s.results.Rows[0].Line(), "cmd/models job") {
				t.Fatal(s.results.Rows)
			}
		})
	}
}

func TestFamilyGeneratorTimeoutSkipsTLC(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Depth = "deep"
	m.Inputs = []manifest.Input{{
		Family: "approved", Path: "shard_{shard}.qnt", Shards: 2, Depth: "deep", Use: "tlc-main",
		Timeout: "100ms", Generate: []string{"fake", "{shard}"},
	}}
	file(t, s.Root, "fake", "")
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "/quint" {
			t.Fatal("started TLC after the family deadline")
		}
		select {
		case <-ctx.Done():
			return checker.Output{Code: -1, Problem: "interrupted"}
		case <-time.After(time.Second):
			t.Fatal("the generator did not receive the family deadline")
			return checker.Output{}
		}
	}
	if err := s.families(t.Context(), selected(*m, "exhaustive"), nil); err != nil {
		t.Fatal(err)
	}
	rows := s.results.Rows
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.NoResult || rows[0].Verdict.Detail != "family timed out after 100ms" {
		t.Fatal(rows)
	}
}

func TestFamilyModelLimitAndInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"model-limit", &modelLimit{"deep", "1s"}},
		{"interrupt", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Depth = "deep"
			first := manifest.Input{Family: "first", Path: "shard_{shard}.qnt", Shards: 2,
				Depth: "deep", Use: "tlc-main", Timeout: "1m", Generate: []string{"fake", "{shard}"}}
			second := first
			second.Family = "second"
			m.Inputs = []manifest.Input{first, second}
			file(t, s.Root, "fake", "")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			calls := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				calls++
				if calls != 1 || c.Args[0] == "/quint" {
					t.Fatalf("checker started after the generator: %v", c.Args)
				}
				cancel(tc.cause)
				if context.Cause(ctx) != tc.cause {
					t.Fatalf("family did not inherit the model's cause: %v", context.Cause(ctx))
				}
				return checker.Output{Code: -1, Problem: "interrupted"}
			}
			err := s.families(ctx, selected(*m, "exhaustive"), nil)
			rows := s.results.Rows
			if calls != 1 {
				t.Fatalf("checker calls = %d, want 1", calls)
			}
			if tc.cause == context.Canceled {
				if err != context.Canceled || len(rows) != 0 {
					t.Fatalf("interrupt: error = %v, rows = %v", err, rows)
				}
				return
			}
			if err != nil || len(rows) != 2 {
				t.Fatalf("model limit: error = %v, rows = %v", err, rows)
			}
			for i, row := range rows {
				if row.Family != m.Inputs[i].Family || row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != tc.cause.Error() {
					t.Fatalf("family row %d = %+v", i, row)
				}
			}
		})
	}
}

func TestFamilyReportsModelDeadlineInsteadOfFamilyTimeout(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Depth = "deep"
	m.Inputs = []manifest.Input{{
		Family: "approved", Path: "shard_{shard}.qnt", Shards: 2,
		Depth: "deep", Use: "tlc-main", Timeout: "1m",
	}}
	file(t, s.Root, "shard_0.qnt", "module shard_0 { invariant mutex = true }\n")
	cause := &modelLimit{"deep", "1s"}
	ctx, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(time.Second), cause)
	defer cancel()
	called := false
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		called = true
		if !isTranspile(c) && !isTLC(c) {
			t.Fatalf("unexpected checker: %v", c.Args)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("family checker did not receive a deadline")
		}
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != cause {
			t.Fatalf("family context: error = %v, cause = %v", ctx.Err(), context.Cause(ctx))
		}
		return checker.Output{Code: -1, Problem: ctx.Err().Error()}
	}
	err := s.families(ctx, selected(*m, "exhaustive"), nil)
	rows := s.results.Rows
	if err != nil || !called || len(rows) != 1 {
		t.Fatalf("error = %v, TLC called = %t, rows = %v", err, called, rows)
	}
	if row := rows[0]; row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != cause.Error() {
		t.Fatalf("want NORESULT for %q, got %s", cause, row.Line())
	}
}

func TestFamilyDoesNotRunOrInstallJavaWithoutSelectedHold(t *testing.T) {
	t.Setenv("MODELS_JAVA", "1")
	for _, tc := range []struct {
		property manifest.Property
		exit     int
	}{
		{manifest.Property{Name: "reached", Kind: "witness"}, 1},
		// A depth with no exhaustive bounds runs no check of a temporal property, so it reports
		// NOTRUN, not a selected check that produced no result.
		{manifest.Property{Name: "eventually", Kind: "hold", Temporal: true}, 3},
		{manifest.Property{Name: "agrees", Kind: "hold", GoTest: "comparison"}, 1},
	} {
		p := tc.property
		t.Run(p.Name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Inputs = []manifest.Input{{Family: "approved", Path: "shards/shard_{shard}.qnt", Shards: 2, Depth: "deep", Use: "tlc-main", Timeout: "1m"}}
			m.Properties = []manifest.Property{p}
			models := []selection.Model{selected(*m, "exhaustive")}
			if NeedsRunNumber(models, "deep") {
				t.Fatal("a run without a Quint hold needs no run number")
			}
			s.Tools = func(_ context.Context, _ string, java bool, _ io.Writer) (map[string]string, error) {
				if java {
					t.Error("attempted to install Java for an unselected family")
				}
				return s.env, nil
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				t.Errorf("started checker for an unselected family: %v", c.Args)
				return checker.Output{Code: 1}
			}
			run(t, s.Runner, models, Options{Depth: "deep"}, tc.exit)
			if out := s.Stdout.(fmt.Stringer).String(); strings.Contains(out, "family approved") || strings.Contains(out, "family `approved`") {
				t.Fatal(out)
			}
		})
	}
}
