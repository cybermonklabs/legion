package textreaders

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestPackagesWithoutAPassUseTheSameCensusInBothModes(t *testing.T) {
	t.Parallel()
	root := filepath.Join(analysistest.TestData(), "stale", "src", "github.com", "sjawhar", "envoy")
	for _, stale := range []bool{false, true} {
		r := rule{readers: staleCensus, rawRead: rawReadOf(rowMessages), stale: stale}
		got, err := r.checkPassless(root, "amd64", []string{"go1.1"})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"internal/forcedorder/forcedorder.go:14:37: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw",
		}
		if stale {
			want = append(want, `internal/forcedorder/forcedorder.go:7:1: textreaders: internal/forcedorder/forcedorder.go's entry "msg=\"dispatch: request\"" of textreaders.TextReaders admits no raw read`)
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
		if len(got) != 1 || !strings.HasPrefix(got[0], "internal/forcedorder/forcedorder.go:5:12: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw") {
			t.Errorf("stale=%t: reports %q, want only the odatrace-only package's read", stale, got)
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
	r := rule{rawRead: rawReadOf(rowMessages)}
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
