package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// capturedFile is a file of tools/bazelci/testdata/bazel, whose command.txt files hold the
// commands that captured each.
func capturedFile(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", "testdata", "bazel"}, parts...)...)
}

// queryDump is tools/bazelci/testdata/bazel/query: a real `bazel query 'deps(//...)'
// --output=streamed_jsonproto` of capture-ws, whose sh_test targets each read their own script.
var queryDump = capturedFile("query", "deps.streamed_jsonproto")

// buildFilesDump is a real `bazel query 'buildfiles(deps(set("//:fail_test")))'
// --output=streamed_jsonproto` of capture-ws: its BUILD file, the defs.bzl and variant.bzl it
// loads, and the files of the external repositories they load. Every test of capture-ws is in its
// one package, so the writer's tests give it as the answer for any of them.
var buildFilesDump = capturedFile("query", "buildfiles-fail_test.streamed_jsonproto")

func capturedGraph(t *testing.T) *Graph {
	t.Helper()
	f, err := os.Open(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := ReadGraph(f)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGraphReadsTheCapturedQuery(t *testing.T) {
	g := capturedGraph(t)
	if g.Rules != 66 || g.SourceFiles != 53 || g.GeneratedFiles != 0 || g.Others != 1 {
		t.Errorf("%d rules, %d source files, %d generated files, %d others; want 66, 53, 0 and 1 (the dump's types)", g.Rules, g.SourceFiles, g.GeneratedFiles, g.Others)
	}
	// A target reads its own sources and its package's BUILD file; the files of @bazel_tools and
	// the other external repositories it holds are no files of the repository.
	for label, want := range map[string][]string{
		"//:pass_test": {"BUILD.bazel", "pass_test.sh"},
		"//:gen":       {"BUILD.bazel"},
	} {
		got, err := g.files(label, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s reads %v, want %v", label, got, want)
		}
	}
	if _, err := g.files("//:absent", nil); err == nil {
		t.Error("a label the graph does not hold reads files")
	}
}
