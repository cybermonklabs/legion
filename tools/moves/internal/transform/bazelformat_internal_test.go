package transform

import (
	"slices"
	"testing"

	"github.com/bazelbuild/buildtools/build"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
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
