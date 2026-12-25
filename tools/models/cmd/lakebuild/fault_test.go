package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const faultsDir = "tools/models/cmd/lakebuild/testdata/faults"

func faultRoot(t *testing.T) []string {
	t.Helper()
	source, err := filepath.Abs("testdata/faults")
	if err != nil {
		t.Fatal(err)
	}
	srcs := executionRoot(t, nil)
	for _, name := range []string{"answer-off-by-one.patch", "comment-only.patch", "proof-by-sorry.patch"} {
		write(t, filepath.Join(faultsDir, name), read(t, filepath.Join(source, name)), 0o644)
	}
	return srcs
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

func faultArgs(lake string, lib built, name, out string, srcs []string, extra ...string) []string {
	args := []string{"fault", "--lake", lake, "--bash", "/bin/bash", "--library", lib.verdict, "--warm", lib.lakeDir, "--name", name, "--patch", filepath.Join(faultsDir, name+".patch"),
		"--violates", "answerAdds", "--theorem", "Fixture.answer_adds", "--verdict", out}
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

func TestFaultOfACommentOnlyPatchIsNotCaughtAndNamed(t *testing.T) {
	lake := realLake(t)
	srcs := faultRoot(t)
	lib := library(t, lake, srcs)
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "comment-only", out, srcs), &stderr); code != 1 {
		t.Fatalf("lakebuild fault exited %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "planted fault comment-only was not caught") {
		t.Errorf("stderr does not name the fault:\n%s", stderr.String())
	}
	if f := readFault(t, out); f.Caught() || f.Stage != "axioms" {
		t.Errorf("fault verdict %+v", f)
	}
}

func TestFaultThatBreaksTheTheoremIsCaughtByTheBuild(t *testing.T) {
	lake := realLake(t)
	srcs := faultRoot(t)
	lib := library(t, lake, srcs)
	out := filepath.Join(t.TempDir(), "answer-off-by-one.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "answer-off-by-one", out, srcs), &stderr); code != 0 {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	f := readFault(t, out)
	if !f.Caught() || f.Stage != "build" || !strings.Contains(f.Verdict.Detail, "lake build failed in Fixture.answer_adds") {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
	if want, _ := verdict.FileSHA256(filepath.Join(faultsDir, "answer-off-by-one.patch")); f.PatchSHA256 != want || f.Model != "lakebuild-fixture" || f.Violates != "answerAdds" {
		t.Errorf("fault binding %+v", f)
	}
}

func TestFaultThatProvesBySorryIsCaughtByTheAxioms(t *testing.T) {
	lake := realLake(t)
	srcs := faultRoot(t)
	lib := library(t, lake, srcs)
	out := filepath.Join(t.TempDir(), "proof-by-sorry.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "proof-by-sorry", out, srcs), &stderr); code != 0 {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); !f.Caught() || f.Stage != "axioms" || !strings.Contains(f.Verdict.Detail, "sorryAx") {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
}

func TestFaultTheBuildPassesIsUncaughtUnlessTheAxiomsFail(t *testing.T) {
	srcs := faultRoot(t)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "axioms", "'Fixture.answer_adds' does not depend on any axioms"+"\n")
	lib := library(t, lake, srcs)
	out := filepath.Join(t.TempDir(), "comment-only.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "comment-only", out, srcs), &stderr); code != 1 || !strings.Contains(stderr.String(), "planted fault comment-only was not caught: fault escaped") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	stderr.Reset()
	if code := run(t.Context(), faultArgs(lake, lib, "comment-only", out, srcs, "--record"), &stderr); code != 0 {
		t.Fatalf("lakebuild fault --record exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); f.Caught() || f.Uncaught() != "planted fault comment-only was not caught: fault escaped: Fixture.answer_adds axioms: none" {
		t.Errorf("recorded fault %+v", f)
	}
	answer(t, lake, "axioms", "'Fixture.answer_adds' depends on axioms: [sorryAx]"+"\n")
	stderr.Reset()
	if code := run(t.Context(), faultArgs(lake, lib, "proof-by-sorry", out, srcs), &stderr); code != 0 {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); !f.Caught() || f.Stage != "axioms" {
		t.Errorf("fault verdict %+v", f)
	}
}

func TestFaultTheBuildFailsElsewhereIsNoResult(t *testing.T) {
	srcs := faultRoot(t)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "axioms", "'Fixture.answer_adds' does not depend on any axioms"+"\n")
	lib := library(t, lake, srcs)
	answer(t, lake, "output", "error: Fixture/Answer.lean:4:2: unknown identifier\n")
	answer(t, lake, "code", "1")
	out := filepath.Join(t.TempDir(), "answer-off-by-one.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "answer-off-by-one", out, srcs), &stderr); code != 1 || !strings.Contains(stderr.String(), "planted fault answer-off-by-one was not caught: build error outside Fixture/Proofs.lean") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
	if f := readFault(t, out); f.Stage != "build" || f.Verdict.Status != verdict.NoResult {
		t.Errorf("fault verdict %+v", f.Verdict)
	}
}

func TestFaultRefusesSourcesOtherThanTheLibrarys(t *testing.T) {
	srcs := faultRoot(t)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	lib := library(t, lake, srcs)
	write(t, filepath.Join(fixturePackage, "Fixture/Answer.lean"), "namespace Fixture\nend Fixture\n", 0o644)
	var stderr bytes.Buffer
	if code := run(t.Context(), faultArgs(lake, lib, "comment-only", filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 2 || !strings.Contains(stderr.String(), "are not the library build's") {
		t.Fatalf("lakebuild fault exited %d:\n%s", code, stderr.String())
	}
}
