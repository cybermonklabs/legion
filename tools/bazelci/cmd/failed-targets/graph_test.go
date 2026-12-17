package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestFailedInputsDiscardsFailedQueryOutput(t *testing.T) {
	dump, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, program string }{
		{"fails after valid output", "#!/bin/sh\ncat '" + dump + "'\nexit 7\n"},
		{"partial JSON", "#!/bin/sh\nprintf '{\"rule\":'\n"},
		{"cannot start", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			if tc.program == "" {
				if err := os.Remove(f.bazel); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureWrite(t, f.bazel, []byte(tc.program))
				if err := os.Chmod(f.bazel, 0755); err != nil {
					t.Fatal(err)
				}
			}
			got := f.requireRun(t)
			if got.Complete || !strings.Contains(strings.ToLower(got.Reason), "query") || len(got.Targets) != 0 {
				t.Fatalf("failed query trusted: %+v", got)
			}
		})
	}
}

func TestFailedInputsQuotesQueryLabels(t *testing.T) {
	for _, tc := range []struct{ label, expression string }{
		{`//pkg:quote"test`, `deps(set('//pkg:quote"test'))`},
		{`//pkg:quote'test`, `deps(set("//pkg:quote'test"))`},
		{`//pkg:quote'"test`, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			f := newWriterFixture(t, "failure", "//:fail_test\n")
			fixtureWrite(t, f.bazel, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+f.calls+"'\n"))
			if err := os.Chmod(f.bazel, 0755); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			_, err := queryGraph(t.Context(), f.bazel, nil, nil, f.root, []string{tc.label}, &stderr, time.Hour)
			if tc.expression == "" {
				if err == nil {
					t.Fatal("label holding both quotes accepted")
				}
				if _, err := os.Stat(f.calls); !os.IsNotExist(err) {
					t.Fatalf("refused query ran: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(f.calls)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != "query\n--output=streamed_jsonproto\n"+tc.expression+"\n" {
				t.Fatalf("arguments %q", raw)
			}
		})
	}
}
