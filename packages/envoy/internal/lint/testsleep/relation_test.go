package testsleep_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// A file_split's destination selects the files the split puts its pieces in as the move tool
// selects them (tools/moves/internal/transform/split.go): a glob of the shared file's directory, or
// a directory. A sleep that a split moves from the shared file into a piece keeps the allowance and
// the seed row of the shared file at the base under the piece's path, and a piece that holds more
// sleeps than the shared file did is growth. Each row splits original_test.go, whose one sleep the
// base lists and seeds, into one_part_test.go, whose head rows name it.
func TestAFileSplitKeepsTheAllowanceOfTheSleepsItMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, destination string
		sleeps            int
		growth            bool
	}{
		{"a glob of the shared file's directory", "packages/daemon/split/*_part_test.go", 1, false},
		{"the shared file's directory", "packages/daemon/split", 1, false},
		{"a glob, with one more sleep in the piece and its rows raised", "packages/daemon/split/*_part_test.go", 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := splitTree(t, row.sleeps)
			report, err := testsleep.Run{
				Root: root,
				Base: &testsleep.Base{
					Commit:  "the-base",
					List:    "packages/daemon/split/original_test.go 1 timing-as-subject " + splitReason + "\n",
					HasList: true,
					Seed:    "packages/daemon/split/original_test.go 1\n",
					HasSeed: true,
				},
				Moves: `[{"id":"20261222000000-split","kind":"file_split","sources":["packages/daemon/split/original_test.go"],"destinations":["` + row.destination + `"]}]`,
			}.Judge()
			if err != nil {
				t.Fatal(err)
			}
			if report.Files != 1 || report.Sleeps != row.sleeps {
				t.Fatalf("the census read %d files with %d sleeps, want 1 file with %d", report.Files, report.Sleeps, row.sleeps)
			}
			if !row.growth {
				if len(report.Findings) > 0 {
					t.Fatalf("the split to %s gave %d findings, want none:\n%s", row.destination, len(report.Findings), strings.Join(report.Findings, "\n"))
				}
				return
			}
			for _, want := range []string{
				"packages/daemon/split/one_part_test.go is allowed 2 real-clock sleeps, and the list at the base the-base allows it 1",
				"seeds packages/daemon/split/one_part_test.go with 2, and the seed at the base the-base gives it 1",
			} {
				if !containsLine(report.Findings, want) {
					t.Errorf("no finding says %q; the findings:\n%s", want, strings.Join(report.Findings, "\n"))
				}
			}
		})
	}
}

// splitReason is the reason of the split file's row, at the base and at the head.
const splitReason = "This span tests a real elapsed interval in its subject."

// splitTree writes a checkout after the split: go.work with the four modules the rule reads, each
// with a test file; the shared file's skeleton; the piece with sleeps sleeps; and the list and the
// seed, which name the piece with that count.
func splitTree(t *testing.T, sleeps int) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		testsleep.WorkPath:                       "go 1.27\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n\t./packages/envoy/infra\n\t./tools\n)\n",
		"packages/daemon/split/original_test.go": "package split\n",
		"packages/daemon/split/one_part_test.go": "package split\n\nimport \"time\"\n\nfunc one() {\n" + strings.Repeat("\ttime.Sleep(time.Second)\n", sleeps) + "}\n",
		testsleep.ListPath:                       "packages/daemon/split/one_part_test.go " + strconv.Itoa(sleeps) + " timing-as-subject " + splitReason + "\n",
		testsleep.SeedPath:                       "packages/daemon/split/one_part_test.go " + strconv.Itoa(sleeps) + "\n",
		"packages/daemon/go.mod":                 "module example.com/daemon\n",
		"packages/daemon/module_test.go":         "package daemon\n",
		"packages/envoy/go.mod":                  "module example.com/envoy\n",
		"packages/envoy/module_test.go":          "package envoy\n",
		"packages/envoy/infra/go.mod":            "module example.com/infra\n",
		"packages/envoy/infra/module_test.go":    "package infra\n",
		"tools/go.mod":                           "module example.com/tools\n",
		"tools/module_test.go":                   "package tools\n",
	}
	for name, content := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}
