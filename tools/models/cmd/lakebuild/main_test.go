package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/deplibs"
	"github.com/sjawhar/legion/tools/models/internal/deplibs/deplibstest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const fixturePackage = "tools/models/cmd/lakebuild/testdata/fixture"

var fixtureSources = []string{"Axioms.lean", "Fixture.lean", "Fixture/Answer.lean", "Fixture/Proofs.lean", "lakefile.toml"}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func executionRoot(t *testing.T, edits map[string]string) []string {
	t.Helper()
	source, err := filepath.Abs("testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var srcs []string
	for _, name := range append(fixtureSources, "axioms.sh") {
		data, ok := edits[name]
		if !ok {
			data = read(t, filepath.Join(source, name))
		}
		write(t, filepath.Join(root, fixturePackage, name), data, 0o755)
		if name != "axioms.sh" {
			srcs = append(srcs, filepath.Join(fixturePackage, name))
		}
	}
	t.Chdir(root)
	return srcs
}

func deplibsLeft(archive []byte) (int, error) {
	return deplibs.RetypeArchive(bytes.Clone(archive))
}

func realLake(t *testing.T) string {
	t.Helper()
	lake := os.Getenv("MODELS_LAKE")
	if lake == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("MODELS_LAKE is unset under Bazel; the test's tools must include lean")
		}
		t.Skip("no Lean toolchain: MODELS_LAKE is unset")
	}
	abs, err := filepath.Abs(lake)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func fakeLake(t *testing.T, output string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lake")
	archive := string(deplibstest.Archive(t, deplibstest.Member{Name: "answer.o", Symbol: "answer", Object: deplibstest.DataObject(t, "answer", 42, "rt")}))
	write(t, filepath.Join(filepath.Dir(path), "libfixture_Fixture.a"), archive, 0o644)
	script := `#!/usr/bin/env bash
set -euo pipefail
case $1 in
build)
  mkdir -p .lake/build/lib
  cp "$(dirname "$0")/libfixture_Fixture.a" .lake/build/lib/
  printf '%s' "$LAKE_OUTPUT"
  exit "$LAKE_CODE" ;;
query) echo "$PWD/.lake/build/lib/libfixture_Fixture.a" ;;
env) printf '%s\n' "${LAKE_AXIOMS:-}" ;;
esac
`
	write(t, path, script, 0o755)
	t.Setenv("LAKE_OUTPUT", output)
	t.Setenv("LAKE_CODE", strconv.Itoa(code))
	return path
}

func buildArgs(lake, out string, srcs []string, extra ...string) []string {
	args := []string{"build", "--lake", lake, "--package", fixturePackage, "--model", "lakebuild-fixture", "--proofs", "Fixture/Proofs.lean", "--verdict", out}
	return append(append(args, extra...), srcs...)
}

func readLibrary(t *testing.T, path string) verdict.LakeLibrary {
	t.Helper()
	var library verdict.LakeLibrary
	if err := verdict.ReadJSON(path, &library); err != nil {
		t.Fatal(err)
	}
	return library
}

func TestBuildRecordsThePassingBuildAndAxiomsOfTheFixture(t *testing.T) {
	lake := realLake(t)
	srcs := executionRoot(t, nil)
	out, archive := filepath.Join(t.TempDir(), "fixture.verdict.json"), filepath.Join(t.TempDir(), "libFixture.a")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(lake, out, srcs, "--axioms-script", filepath.Join(fixturePackage, "axioms.sh"), "--archive", "Fixture="+archive), &stderr); code != 0 {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
	library := readLibrary(t, out)
	if library.Build.Status != verdict.Pass || library.Model != "lakebuild-fixture" || library.Package != fixturePackage {
		t.Fatalf("library verdict %+v", library)
	}
	if v := library.TheoremBuild("Fixture.answer_adds"); v.Status != verdict.Pass {
		t.Errorf("build of Fixture.answer_adds: %+v", v)
	}
	if v := library.TheoremAxioms("Fixture.answer_adds"); v.Status != verdict.Pass || v.Detail != "Fixture.answer_adds axioms: none" {
		t.Errorf("axioms of Fixture.answer_adds: %+v", v)
	}
	if len(library.Inputs) != len(fixtureSources)+1 || library.InputsSHA256 != verdict.InputsDigest(library.Inputs) {
		t.Errorf("inputs %v, digest %s", library.Inputs, library.InputsSHA256)
	}
	if data := read(t, archive); !strings.HasPrefix(data, "!<arch>\n") || !strings.Contains(data, "lean_fixture_answer") {
		t.Errorf("the copied archive is not the fixture's static library (%d bytes)", len(data))
	}
}

func TestBuildFailsAndNamesTheTheoremOfABrokenProof(t *testing.T) {
	lake := realLake(t)
	proofs := "import Fixture.Answer\n\nnamespace Fixture\n\ntheorem answer_adds (n : UInt32) : answer n = n + 40 := rfl\n\nend Fixture\n"
	srcs := executionRoot(t, map[string]string{"Fixture/Proofs.lean": proofs})
	out := filepath.Join(t.TempDir(), "fixture.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(lake, out, srcs), &stderr); code != 1 {
		t.Fatalf("lakebuild build exited %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "build failed in answer_adds") {
		t.Errorf("stderr does not name the theorem:\n%s", stderr.String())
	}
	if v := readLibrary(t, out).TheoremBuild("Fixture.answer_adds"); v.Status != verdict.Fail {
		t.Errorf("build of Fixture.answer_adds: %+v", v)
	}
}

func TestBuildRecordsWhatLakeAnswers(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "✔ [2/2] Built Fixture\nBuild completed successfully (2 jobs).\n", 0)
	out, archive := filepath.Join(t.TempDir(), "fixture.verdict.json"), filepath.Join(t.TempDir(), "libFixture.a")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(lake, out, srcs, "--archive", "Fixture="+archive), &stderr); code != 0 {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
	library := readLibrary(t, out)
	if library.Build.Status != verdict.Pass || library.Axioms != nil {
		t.Errorf("library verdict %+v", library)
	}
	if v := library.TheoremAxioms("Fixture.answer_adds"); v.Status != verdict.NoResult {
		t.Errorf("axioms with no script: %+v", v)
	}
	data := []byte(read(t, archive))
	if n, err := deplibsLeft(data); err != nil || n != 0 {
		t.Errorf("the copied archive keeps %d dependent-library sections (%v)", n, err)
	}
}

func TestBuildFailsNamingTheTheoremLakesErrorsFallIn(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "error: Fixture/Proofs.lean:5:57: type mismatch\nerror: build failed\n", 1)
	out := filepath.Join(t.TempDir(), "fixture.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(lake, out, srcs, "--archive", "Fixture="+filepath.Join(t.TempDir(), "libFixture.a")), &stderr); code != 1 {
		t.Fatalf("lakebuild build exited %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "lake build of lakebuild-fixture failed: build failed in answer_adds") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
	if library := readLibrary(t, out); library.Build.Status == verdict.Pass || len(library.Failing) != 1 || library.Failing[0] != "answer_adds" {
		t.Errorf("library verdict %+v", library)
	}
}

func TestBuildRefusesASourceOutsideTheExecutionRoot(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, "../outside.lean")), &stderr); code != 2 {
		t.Fatalf("lakebuild build exited %d, want 2:\n%s", code, stderr.String())
	}
}

func TestRetypeCopiesAnArchiveWithoutItsDependentLibraries(t *testing.T) {
	dir := t.TempDir()
	original := deplibstest.Archive(t, deplibstest.Member{Name: "rt.o", Symbol: "rt", Object: deplibstest.DataObject(t, "rt", 1, "rt")})
	write(t, filepath.Join(dir, "libc++.a"), string(original), 0o644)
	var stderr bytes.Buffer
	if code := run(t.Context(), []string{"retype", filepath.Join(dir, "libc++.a"), filepath.Join(dir, "copy.a")}, &stderr); code != 0 {
		t.Fatalf("lakebuild retype exited %d:\n%s", code, stderr.String())
	}
	if n, err := deplibsLeft([]byte(read(t, filepath.Join(dir, "copy.a")))); err != nil || n != 0 {
		t.Errorf("the copy keeps %d dependent-library sections (%v)", n, err)
	}
	if n, err := deplibsLeft([]byte(read(t, filepath.Join(dir, "libc++.a")))); err != nil || n != 1 {
		t.Errorf("the original has %d dependent-library sections (%v), want 1", n, err)
	}
}
