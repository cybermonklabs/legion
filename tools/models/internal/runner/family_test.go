package runner

import (
	"context"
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
