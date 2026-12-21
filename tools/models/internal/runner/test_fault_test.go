package runner

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A fault with tests runs in the test stage: its patch goes into a tree of its own, and quint test
// reruns the named tests there. The fake quint reads the file it is given, so the verdict follows
// what the patch changed, and a patch that leaves the model alone must escape.
func TestTestFaultIsCaughtOnlyWhenItsPatchBreaksANamedTest(t *testing.T) {
	const source = "module main {\n  val guard = true\n  run refusedTest = guard\n  run otherTest = true\n}\n"
	for _, tc := range []struct {
		name, patch, status, detail string
	}{
		{"caught", "--- a/model/model.qnt\n+++ b/model/model.qnt\n@@ -1,3 +1,3 @@\n module main {\n-  val guard = true\n+  val guard = false\n   run refusedTest = guard\n",
			verdict.Pass, "caught: refusedTest failed"},
		{"control: a patch that changes nothing the tests read", "--- a/model/README.md\n+++ b/model/README.md\n@@ -1 +1 @@\n-readme\n+changed\n",
			verdict.Fail, "fault escaped: refusedTest passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := quintFixture(t)
			m.Stages = []string{"test"}
			file(t, s.Root, "model/model.qnt", source)
			file(t, s.Root, "model/README.md", "readme\n")
			file(t, s.Root, "patches/planted.patch", tc.patch)
			m.Faults = []manifest.Fault{{Name: "planted", Patch: "patches/planted.patch", Violates: "mutex", Tests: []string{"refusedTest"}}}
			var matches []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c) // The fault tree's patch is applied for real.
				}
				if c.Args[1] != "test" {
					t.Fatalf("unexpected command %v", c.Args)
				}
				data, err := os.ReadFile(c.Args[2])
				if err != nil {
					t.Fatal(err)
				}
				i := slices.Index(c.Args, "--match")
				if i < 0 {
					matches = append(matches, "")
					return checker.Output{Text: "  2 passing (2ms)\n"}
				}
				matches = append(matches, c.Args[i+1])
				if strings.Contains(string(data), "guard = false") {
					return checker.Output{Text: "\n  main\n    1) refusedTest failed after 1 test(s)\n\n  1 failed\n", Code: 1}
				}
				return checker.Output{Text: "  1 passing (2ms)\n"}
			}
			s.model(t.Context(), m, nil)
			rows := s.results.Rows
			if len(rows) != 2 || rows[0].Fault != "" || rows[0].Verdict.Status != verdict.Pass {
				t.Fatalf("rows = %+v", rows)
			}
			if fault := rows[1]; fault.Fault != "planted" || fault.Property != "mutex" || fault.Stage != "test" ||
				fault.Verdict.Status != tc.status || fault.Verdict.Detail != tc.detail || !strings.HasPrefix(fault.Bounds, "file=model/model.qnt match=^(refusedTest)$ ") {
				t.Fatalf("fault row = %+v", fault)
			}
			if !slices.Equal(matches, []string{"", "^(refusedTest)$"}) {
				t.Fatalf("quint test calls matched %q", matches)
			}
		})
	}
}
