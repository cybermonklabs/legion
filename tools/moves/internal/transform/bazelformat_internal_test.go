package transform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bazelbuild/buildtools/build"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

func TestGeneratedRulesKeepMarkers(t *testing.T) {
	f, err := build.ParseBuild("BUILD.bazel", []byte(`
load("//bazel/go:defs.bzl", "go_library")
go_library(name = "plain", visibility = ["//old:__subpackages__"])
go_library(
    name = "attribute",
    visibility = ["//old:__subpackages__"],  # keep
)
go_library(
    name = "value",
    visibility = [
        "//old:__subpackages__",  # keep: public API
    ],
)
# keep
go_library(name = "rule", visibility = ["//old:__subpackages__"])
go_library(
    name = "ordinary_comment",
    visibility = ["//old:__subpackages__"],  # we keep this public
)
# keep
filegroup(name = "handwritten", visibility = ["//old:__pkg__"])
filegroup(name = "also_handwritten", visibility = ["//old:__pkg__"])
`))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, rl := range generatedRules(f) {
		names = append(names, rl.Name())
	}
	if !slices.Equal(names, []string{"plain", "ordinary_comment"}) {
		t.Fatalf("generated rules = %q", names)
	}
}

func TestBazelMovedPackages(t *testing.T) {
	m := manifest.Manifest{Kind: manifest.FileRename, Sources: []string{"old/clock"}, Destinations: []string{"internal/clock"}}
	before := []gitx.Entry{{Path: "old/clock/clock.go"}, {Path: "old/clock/BUILD.bazel"}, {Path: "old/clock/sub/BUILD.bazel"}}
	after := []gitx.Entry{{Path: "internal/clock/clock.go"}, {Path: "internal/clock/BUILD.bazel"}, {Path: "internal/clock/sub/BUILD.bazel"}, {Path: "other/BUILD.bazel"}}
	want := []movedPackage{{dir: "internal/clock", old: "old/clock"}, {dir: "internal/clock/sub", old: "old/clock/sub"}}
	if got := movedPackages(m, before, after); !slices.Equal(got, want) {
		t.Fatalf("moved = %v, want %v", got, want)
	}
	if got := movedPackages(m, after, after); len(got) != 0 {
		t.Fatalf("second application moves %v", got)
	}
	m.Kind = manifest.GoDeclExtract
	if got := movedPackages(m, before, after); len(got) != 0 {
		t.Fatalf("extraction moves %v", got)
	}
}

func TestCompareFreshNamesRefusalNamesBothCauses(t *testing.T) {
	const moved = "new/box"
	const fresh = "go_library box\ngo_test box_test\n"
	buildozer := filepath.Join(t.TempDir(), "buildozer")
	if err := os.WriteFile(buildozer, []byte("#!/bin/sh\nexec cat "+moved+"/"+buildFile+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, extra string }{
		{"a rename left out", "go_test pkg_test"},
		{"a handwritten Go rule beside correct renames", "go_test hand_test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkout := t.TempDir()
			rules := filepath.Join(checkout, filepath.FromSlash(moved), buildFile)
			if err := os.MkdirAll(filepath.Dir(rules), 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(listed string) error { return os.WriteFile(rules, []byte(listed), 0o644) }
			if err := write(fresh + tc.extra + "\n"); err != nil {
				t.Fatal(err)
			}
			err := compareFreshNames(t.Context(), bazelTools{"buildozer": buildozer}, checkout, manifest.Manifest{ID: "20261229143000-box"},
				[]movedPackage{{dir: moved, old: "old/pkg"}}, map[string][]byte{moved + "/" + buildFile: {}},
				func([]string) error { return write(fresh) })
			var refusal *refuse.Refusal
			if !errors.As(err, &refusal) || refusal.Kind != "bad-move-map" || !strings.Contains(refusal.Reason, tc.extra) {
				t.Fatalf("compareFreshNames = %v, want a bad-move-map refusal that lists %q", err, tc.extra)
			}
			for _, want := range []string{"bazel_renames entry that is missing or wrong", "carried Go rule that a fresh Gazelle run does not write", "do not show which cause applies"} {
				if !strings.Contains(refusal.Reason, want) {
					t.Errorf("the reason does not say %q:\n%s", want, refusal.Reason)
				}
			}
			for _, want := range []string{"if a bazel_renames entry is missing or wrong, list in bazel_renames", "a rename may not repair", "no tested automatic recovery"} {
				if !strings.Contains(refusal.Next, want) {
					t.Errorf("the next step does not say %q:\n%s", want, refusal.Next)
				}
			}
		})
	}
}

func TestRemoveNestedRemovesAReadOnlyOutputTree(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	locked := filepath.Join(dir, "output-base", "external", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "file"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{locked, filepath.Dir(locked)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeNested(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s after removeNested: %v, want it gone", dir, err)
	}
	if err := removeNested(dir); err != nil {
		t.Fatalf("removeNested of a directory that is gone: %v", err)
	}
}

func TestTheFoldersThatAMergeMovesAreFormatted(t *testing.T) {
	t.Parallel()
	m := manifest.Manifest{Kind: manifest.ModuleMerge, Sources: []string{"old"}, Moves: map[string]string{"old/internal/lib": "internal/lib", "old/gone": "gone"}}
	before := []gitx.Entry{{Path: "old/BUILD.bazel"}, {Path: "old/internal/lib/BUILD.bazel"}, {Path: "old/internal/lib/sub/BUILD.bazel"}}
	after := []gitx.Entry{{Path: "gone/BUILD.bazel"}, {Path: "internal/lib/BUILD.bazel"}, {Path: "internal/lib/lib.go"}, {Path: "internal/lib/sub/BUILD.bazel"}, {Path: "old/BUILD.bazel"}}
	want := []movedPackage{{dir: "internal/lib", old: "old/internal/lib"}, {dir: "internal/lib/sub", old: "old/internal/lib/sub"}}
	if got := movedPackages(m, before, after); !slices.Equal(got, want) {
		t.Errorf("the packages to format are %v; want %v", got, want)
	}
}
