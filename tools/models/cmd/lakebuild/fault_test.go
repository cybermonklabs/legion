package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const faultsDir = "tools/models/cmd/lakebuild/testdata/faults"

func faultRoot(t *testing.T) []string {
	t.Helper()
	patches, err := filepath.Glob("testdata/faults/*.patch")
	if err != nil || len(patches) == 0 {
		t.Fatalf("no fault patches: %v", err)
	}
	for i, patch := range patches {
		if patches[i], err = filepath.Abs(patch); err != nil {
			t.Fatal(err)
		}
	}
	srcs := executionRoot(t, nil)
	for _, patch := range patches {
		write(t, filepath.Join(faultsDir, filepath.Base(patch)), read(t, patch), 0o644)
	}
	return srcs
}

func gitPath(t *testing.T) string {
	t.Helper()
	git := os.Getenv("LEGION_TEST_GIT")
	if git == "" {
		var err error
		if git, err = exec.LookPath("git"); err != nil {
			t.Fatal(err)
		}
	}
	abs, err := filepath.Abs(git)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

type built struct{ verdict, lakeDir string }

func library(t *testing.T, lake string, srcs []string) built {
	t.Helper()
	dir := t.TempDir()
	b := built{filepath.Join(dir, "fixture.verdict.json"), filepath.Join(dir, "lake")}
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, b.verdict, srcs, "--axioms-script", filepath.Join(fixturePackage, "axioms.sh"), "--lake-dir", b.lakeDir), &stderr); code != 0 {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
	return b
}

func faultArgs(t *testing.T, lake string, lib built, name, out string, srcs []string, extra ...string) []string {
	args := []string{"fault", "--lake", lake, "--bash", bashPath(t), "--git", gitPath(t), "--library", lib.verdict, "--warm", lib.lakeDir, "--name", name,
		"--patch", filepath.Join(faultsDir, name+".patch"), "--violates", "answerAdds", "--theorem", "Fixture.answer_adds", "--verdict", out}
	return append(append(args, extra...), srcs...)
}

func readFault(t *testing.T, path string) verdict.LakeFault {
	t.Helper()
	var f verdict.LakeFault
	if err := verdict.ReadJSON(path, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func realFault(t *testing.T, name string, want int) (verdict.LakeFault, string) {
	t.Helper()
	lake := realLake(t)
	srcs := faultRoot(t)
	lib := library(t, lake, srcs)
	out := filepath.Join(t.TempDir(), name+".verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, name, out, srcs), &stderr); code != want {
		t.Fatalf("lakebuild fault %s exited %d, want %d:\n%s", name, code, want, stderr.String())
	}
	return readFault(t, out), stderr.String()
}

func TestFaultOfACommentOnlyPatchIsNotCaughtAndNamed(t *testing.T) {
	f, stderr := realFault(t, "comment-only", 1)
	if !strings.Contains(stderr, "planted fault comment-only was not caught") {
		t.Errorf("stderr does not name the fault:\n%s", stderr)
	}
	if f.Caught() || f.Stage != "axioms" {
		t.Errorf("fault verdict %+v", f)
	}
}

func TestFaultThatBreaksTheTheoremIsCaughtByTheBuild(t *testing.T) {
	f, _ := realFault(t, "answer-off-by-one", 0)
	if !f.Caught() || f.Stage != "build" || !strings.Contains(f.Verdict.Detail, "lake build failed in Fixture.answer_adds") {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
	if want, _ := verdict.FileSHA256(filepath.Join(faultsDir, "answer-off-by-one.patch")); f.PatchSHA256 != want || f.Model != "lakebuild-fixture" || f.Violates != "answerAdds" {
		t.Errorf("fault binding %+v", f)
	}
}

func TestFaultThatProvesBySorryIsCaughtByTheAxioms(t *testing.T) {
	if f, _ := realFault(t, "proof-by-sorry", 0); !f.Caught() || f.Stage != "axioms" || !strings.Contains(f.Verdict.Detail, "sorryAx") {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
}

func TestFaultThatBreaksALaterDefinitionIsNotCaught(t *testing.T) {
	f, stderr := realFault(t, "later-def", 1)
	if f.Caught() || f.Stage != "build" || !strings.Contains(stderr, "planted fault later-def was not caught: build error in Fixture/Proofs.lean:7, which lies in no theorem") {
		t.Errorf("fault verdict %+v\n%s", f.Verdict, stderr)
	}
}

func TestFaultThatBreaksTheSameNameInAnotherNamespaceIsNotCaught(t *testing.T) {
	f, stderr := realFault(t, "other-namespace", 1)
	if f.Caught() || f.Stage != "build" || !strings.Contains(stderr, "planted fault other-namespace was not caught: build failed in Other.answer_adds") {
		t.Errorf("fault verdict %+v\n%s", f.Verdict, stderr)
	}
}

func fakeLibrary(t *testing.T, axioms string) (string, built, []string) {
	t.Helper()
	srcs := faultRoot(t)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "axioms", axioms)
	return lake, library(t, lake, srcs), srcs
}

func TestFaultTheBuildPassesIsUncaughtUnlessTheAxiomsFail(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "comment-only", out, srcs), &stderr); code != 1 || !strings.Contains(stderr.String(), "planted fault comment-only was not caught: fault escaped") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	answer(t, lake, "axioms", "'Fixture.answer_adds' depends on axioms: [sorryAx]\n")
	stderr.Reset()
	if code := run(t.Context(), faultArgs(t, lake, lib, "proof-by-sorry", out, srcs), &stderr); code != 0 {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); !f.Caught() || f.Stage != "axioms" {
		t.Errorf("fault verdict %+v", f)
	}
}

func TestOnlyTheControlCommandRecordsAnUncaughtFaultWithoutFailing(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "comment-only", out, srcs, "--record"), &stderr); code != 2 || !strings.Contains(stderr.String(), "flag provided but not defined: -record") {
		t.Fatalf("lakebuild fault --record exited %d:\n%s", code, stderr.String())
	}
	args := faultArgs(t, lake, lib, "comment-only", out, srcs)
	args[0] = "control-fault"
	stderr.Reset()
	if code := run(t.Context(), args, &stderr); code != 0 {
		t.Fatalf("lakebuild control-fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); f.Caught() || f.Uncaught() != "planted fault comment-only was not caught: fault escaped: Fixture.answer_adds axioms: none" {
		t.Errorf("recorded fault %+v", f)
	}
}

func TestFaultOfATheoremWhoseUnpatchedAuditFailsCannotBeJudged(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' depends on axioms: [sorryAx]\n")
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "comment-only", out, srcs), &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "planted fault comment-only cannot be judged: the unpatched Fixture.answer_adds does not pass: Fixture.answer_adds depends on additional axioms: sorryAx") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a fault that cannot be judged wrote a verdict")
	}
}

func TestFaultThatChangesOnlyTheAuditDriverIsNotCaught(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	out := filepath.Join(t.TempDir(), "audit-driver-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "audit-driver-only", out, srcs), &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "planted fault audit-driver-only was not caught: fault escaped: Fixture.answer_adds axioms: none") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
}

func TestFaultThatBreaksADefinitionOnTheTheoremsLineIsNotCaught(t *testing.T) {
	f, stderr := realFault(t, "same-line-def", 1)
	if f.Caught() || f.Stage != "build" || !strings.Contains(stderr, "planted fault same-line-def was not caught: build error in Fixture/Proofs.lean:5, which lies in no theorem") {
		t.Errorf("fault verdict %+v\n%s", f.Verdict, stderr)
	}
}

func TestFaultThatBreaksAnIndentedDefinitionIsNotCaught(t *testing.T) {
	f, stderr := realFault(t, "indented-def", 1)
	if f.Caught() || f.Stage != "build" || !strings.Contains(stderr, "planted fault indented-def was not caught: build error in Fixture/Proofs.lean:6, which lies in no theorem") {
		t.Errorf("fault verdict %+v\n%s", f.Verdict, stderr)
	}
}

func TestFaultThatErrorsInAnIndentedCommandIsNotCaught(t *testing.T) {
	f, stderr := realFault(t, "indented-command", 1)
	want := "planted fault indented-command was not caught: build error in Fixture/Proofs.lean:6, which lies after the command #check away from the margin"
	if f.Caught() || f.Stage != "build" || !strings.Contains(stderr, want) {
		t.Errorf("fault verdict %+v\n%s", f.Verdict, stderr)
	}
}

func TestFaultThatAddsAFileTheAuditReadsIsNotCaught(t *testing.T) {
	srcs := executionRoot(t, map[string]string{"axioms.sh": "#!/usr/bin/env bash\nset -euo pipefail\ncd \"$1\"\nif [ -f override ]; then cat override; else lake env lean Axioms.lean; fi\n"})
	override := fixturePackage + "/override"
	write(t, filepath.Join(faultsDir, "added-override.patch"), "diff --git a/"+override+" b/"+override+"\nnew file mode 100644\n--- /dev/null\n+++ b/"+override+"\n@@ -0,0 +1 @@\n+'Fixture.answer_adds' depends on axioms: [sorryAx]\n", 0o644)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "axioms", "'Fixture.answer_adds' does not depend on any axioms\n")
	lib := library(t, lake, srcs)
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "added-override", filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "planted fault added-override was not caught: fault escaped: Fixture.answer_adds axioms: none") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
}

func TestFaultThatAddsAFileUnderLakeTheAuditReadsIsNotCaught(t *testing.T) {
	srcs := executionRoot(t, map[string]string{"axioms.sh": "#!/usr/bin/env bash\nset -euo pipefail\ncd \"$1\"\nif [ -f .lake/audit-override ]; then cat .lake/audit-override; else lake env lean Axioms.lean; fi\n"})
	override := fixturePackage + "/.lake/audit-override"
	write(t, filepath.Join(faultsDir, "lake-override.patch"), "diff --git a/"+override+" b/"+override+"\nnew file mode 100644\n--- /dev/null\n+++ b/"+override+"\n@@ -0,0 +1 @@\n+'Fixture.answer_adds' depends on axioms: [sorryAx]\n", 0o644)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "axioms", "'Fixture.answer_adds' does not depend on any axioms\n")
	lib := library(t, lake, srcs)
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "lake-override", filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "planted fault lake-override was not caught: fault escaped: Fixture.answer_adds axioms: none") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
}

func TestFaultVerdictHoldsNoMachinePath(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	answer(t, lake, "axioms", "error: @PWD@/Axioms.lean:2:0: unknown constant\n")
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "comment-only", out, srcs), &stderr); code != 1 {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	f := readFault(t, out)
	if !strings.Contains(f.Verdict.Detail, "@LAKEBUILD_ROOT@/src/"+fixturePackage+"/Axioms.lean:2:0") || !strings.Contains(stderr.String(), "/src/"+fixturePackage+"/Axioms.lean:2:0") {
		t.Errorf("fault detail %q", f.Verdict.Detail)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	holdsNoPath(t, "the fault verdict", []byte(read(t, out)), cwd, os.TempDir())
}

func TestFaultTheBuildFailsElsewhereIsNoResult(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	answer(t, lake, "output", "error: Fixture/Answer.lean:4:2: unknown identifier\n")
	answer(t, lake, "code", "1")
	out := filepath.Join(t.TempDir(), "answer-off-by-one.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "answer-off-by-one", out, srcs), &stderr); code != 1 || !strings.Contains(stderr.String(), "planted fault answer-off-by-one was not caught: build error outside Fixture/Proofs.lean") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); f.Stage != "build" || f.Verdict.Status != verdict.NoResult {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
}

func TestFaultRefusesSourcesOtherThanTheLibrarys(t *testing.T) {
	lake, lib, srcs := fakeLibrary(t, "'Fixture.answer_adds' does not depend on any axioms\n")
	write(t, filepath.Join(fixturePackage, "Fixture/Answer.lean"), "namespace Fixture\nend Fixture\n", 0o644)
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(t, lake, lib, "comment-only", filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 2 || !strings.Contains(stderr.String(), "are not the library build's") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
}
