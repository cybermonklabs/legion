package textreaders

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestPackagesWithoutAPassUseTheSameCensusInBothModes(t *testing.T) {
	t.Parallel()
	root := filepath.Join(analysistest.TestData(), "stale", "src", "github.com", "sjawhar", "envoy")
	for _, stale := range []bool{false, true} {
		r := newRule(staleCensus, rowMessages, stale)
		got, err := r.checkPassless(root, "amd64", []string{"go1.1"})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"internal/forcedorder/forcedorder.go:14:37: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw",
		}
		if stale {
			want = append(want,
				`internal/forcedorder/forcedorder.go:7:1: textreaders: internal/forcedorder/forcedorder.go's entry "msg=\"dispatch: request\"" of textreaders.TextReaders admits no raw read`,
				`internal/lint/textreaders/messages.txt: textreaders: messages.txt names internal/dispatch/redeliver as a writer of "webhook redeliver", and the module holds no such file or directory`)
		}
		if len(got) != len(want) {
			t.Errorf("stale=%t: reports %q, want prefixes %q", stale, got, want)
			continue
		}
		for index, prefix := range want {
			if !strings.HasPrefix(got[index], prefix) {
				t.Errorf("stale=%t: report %q, want prefix %q", stale, got[index], prefix)
			}
		}
	}
}

func TestTheDeclaredSourceCheckerFindsAPackageThatCannotCompile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, source := range map[string]string{
		"go.mod":                              "module github.com/sjawhar/envoy\n",
		"internal/forcedorder/forcedorder.go": "//go:build odatrace\n\npackage forcedorder\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"compiled/read.go":                    "package compiled\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"tagged/read.go":                      "//go:build multiprocess\n\npackage tagged\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"infra/go.mod":                        "module github.com/sjawhar/envoy/infra\n",
		"infra/read.go":                       "//go:build odatrace\n\npackage infra\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"testdata/ignored.go":                 "//go:build odatrace\n\npackage ignored\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"vendor/ignored.go":                   "//go:build odatrace\n\npackage ignored\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"_ignored/ignored.go":                 "//go:build odatrace\n\npackage ignored\n\nvar read = `msg=\"dispatch: listening\"`\n",
		".ignored/ignored.go":                 "//go:build odatrace\n\npackage ignored\n\nvar read = `msg=\"dispatch: listening\"`\n",
		"dispatchlog/ignored.go":              "//go:build odatrace\n\npackage dispatchlog\n\nvar read = `msg=\"dispatch: listening\"`\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, stale := range []bool{false, true} {
		got, err := CheckPassless(root, stale)
		if err != nil {
			t.Fatal(err)
		}
		// The tree holds none of messages.txt's writers, which the stale mode reports apart.
		reads := slices.DeleteFunc(got, func(diagnostic string) bool {
			return strings.HasPrefix(diagnostic, "internal/lint/textreaders/messages.txt: ")
		})
		if len(reads) != 1 || !strings.HasPrefix(reads[0], "internal/forcedorder/forcedorder.go:5:12: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw") {
			t.Errorf("stale=%t: reports %q, want only the odatrace-only package's read", stale, reads)
		}
	}
	if err := os.Remove(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckPassless(root, false); err == nil {
		t.Fatal("a source tree without the module's declared go.mod must be refused")
	}
}

func TestTheDeclaredSourceCheckerReadsArchitectureAndReleaseConstraints(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := "//go:build go1.99\n\npackage future\n\nvar read = `route=unmatched`\n"
	if err := os.WriteFile(filepath.Join(root, "future_amd64.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRule(nil, rowMessages, false)
	for _, row := range []struct {
		arch     string
		released bool
		want     int
	}{
		{"amd64", false, 1},
		{"amd64", true, 0},
		{"arm64", true, 1},
	} {
		releases := []string{"go1.1"}
		if row.released {
			releases = append(releases, "go1.99")
		}
		got, err := r.checkPassless(root, row.arch, releases)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != row.want {
			t.Errorf("%s with releases %s: reports %q, want %d", row.arch, strings.Join(releases, ","), got, row.want)
		}
	}
	if got, err := r.checkPassless(filepath.Join(root, "missing"), "amd64", nil); err == nil || len(got) != 0 {
		t.Errorf("a missing source root reports %q, error %v; want an error", got, err)
	}
}

// A writer of messages.txt the module lacks, deleted or moved, fails nothing by default and is
// reported in the stale mode.
func TestMissingOrMovedWritersAreReportedOnlyInStaleMode(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	original := filepath.Join(root, "writer.go")
	moved := filepath.Join(root, "moved.go")
	for _, state := range []string{"missing", "present", "moved"} {
		switch state {
		case "present":
			if err := os.WriteFile(original, []byte("package writer\n\nvar message = \"dispatch\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "moved":
			if err := os.Rename(original, moved); err != nil {
				t.Fatal(err)
			}
		}
		for _, stale := range []bool{false, true} {
			r := newRule(nil, []Message{{Text: "dispatch", Writers: []string{"writer.go"}}}, stale)
			got, err := r.checkPassless(root, "amd64", nil)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if stale && state != "present" {
				want = 1
			}
			if len(got) != want {
				t.Errorf("%s, stale=%t: reports %q, want %d missing-writer diagnostics", state, stale, got, want)
			}
			if want == 1 && len(got) == 1 && !strings.Contains(got[0], `messages.txt names writer.go as a writer of "dispatch"`) {
				t.Errorf("missing-writer diagnostic = %q", got[0])
			}
		}
	}
}
