package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestFamilyGeneratorFailureMissingShardAndJavaGate(t *testing.T) {
	for _, tc := range []struct {
		name, script, want, detail string
		java                       bool
	}{
		{"generator fails", "exit 9", verdict.NoResult, "generator failed (exit 9)", true},
		{"generator wrote nothing", "exit 0", verdict.NoResult, "missing shard file", true},
		{"missing hold", "mkdir shards; printf 'module shard_0 {}' > shards/shard_0.qnt", verdict.NoResult, "missing hold definitions: mutex", true},
		{"committed shard missing", "", verdict.NoResult, "missing shard file", true},
		{"without Java", "exit 9", verdict.NotRun, "families run with MODELS_JAVA=1 in the model's deep Bazel test", false},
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
		})
	}
}

func TestGoFileGeneratorUnderARootPinWritesTheShard(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	for _, tc := range []struct {
		hold, want string
	}{
		{"mutex", verdict.Pass},
		{"wrong", verdict.NoResult},
	} {
		t.Run(tc.hold, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Depth = "deep"
			file(t, s.Root, "go.mod", "module example.com/root\ngo 1.23\n")
			file(t, s.Root, "tools/models/README.md", "")
			file(t, s.Root, "generators/shard.go", `package main
import "os"
func main() {
	if err := os.MkdirAll("shards", 0755); err != nil { panic(err) }
	shard := os.Args[1]
	text := "module shard_" + shard + " {\n  val " + os.Args[2] + " = true\n}\n"
	if err := os.WriteFile("shards/shard_"+shard+".qnt", []byte(text), 0600); err != nil { panic(err) }
}
`)
			m.Inputs = []manifest.Input{{Family: "generated", Path: "shards/shard_{shard}.qnt", Shards: 2,
				Depth: "deep", Use: "tlc-main", Timeout: "45s",
				Generate: []string{"go", "run", "generators/shard.go", "{shard}", tc.hold}}}
			var generated string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "go" {
					out := checker.Capture(ctx, c)
					data, err := os.ReadFile(filepath.Join(c.Dir, "shards/shard_0.qnt"))
					if err != nil {
						t.Fatalf("generator output: %v; go output: %+v", err, out)
					}
					generated = string(data)
					return out
				}
				return reply(c)
			}
			if err := s.families(t.Context(), selected(*m, "exhaustive"), nil); err != nil {
				t.Fatal(err)
			}
			if want := "module shard_0 {\n  val " + tc.hold + " = true\n}\n"; generated != want {
				t.Fatalf("generated shard = %q, want %q", generated, want)
			}
			if len(s.results.Rows) != 1 || s.results.Rows[0].Verdict.Status != tc.want {
				t.Fatalf("family rows = %+v, want %s", s.results.Rows, tc.want)
			}
			if tc.hold == "wrong" && !strings.Contains(s.results.Rows[0].Verdict.Detail, "missing hold definitions: mutex") {
				t.Fatal(s.results.Rows[0].Verdict)
			}
			if _, err := os.Stat(filepath.Join(s.Root, "shards/shard_0.qnt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("generator wrote into the checkout: %v", err)
			}
		})
	}
}
