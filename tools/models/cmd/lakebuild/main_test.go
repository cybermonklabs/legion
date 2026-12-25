package main

import (
	"bytes"
	"os"
	"os/exec"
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

func bashPath(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	return bash
}

func fakeLake(t *testing.T, output string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lake")
	archive := string(deplibstest.Archive(t, deplibstest.Member{Name: "answer.o", Symbol: "answer", Object: deplibstest.DataObject(t, "answer", 42, "rt")}))
	write(t, filepath.Join(filepath.Dir(path), "libfixture_Fixture.a"), archive, 0o644)
	script := `#!/bin/bash
set -euo pipefail
here=$(dirname "$0")
answer() { if [ -f "$here/$1" ]; then cat "$here/$1"; fi; }
case $1 in
build)
  mkdir -p .lake/build/lib .lake/build/ir
  cp "$here/libfixture_Fixture.a" .lake/build/lib/
  printf '{"cwd": "%s", "home": "%s", "lake": "%s"}\n' "$PWD" "$HOME" "$0" > .lake/build/ir/Fixture.setup.json
  printf '%s\n' "$*" > .lake/build/targets
  env > "$here/env"
  touch "$here/built"
  if [ -f "$here/fetch" ]; then mkdir -p "$(cat "$here/fetch")/batteries"; fi
  answer output
  exit "$(answer code)" ;;
query)
  if [ -f "$here/query" ]; then answer query; else echo "$PWD/.lake/build/lib/libfixture_Fixture.a"; fi ;;
env) answer axioms | sed "s|@PWD@|$PWD|g" ;;
esac
`
	write(t, path, script, 0o755)
	answer(t, path, "output", output)
	answer(t, path, "code", strconv.Itoa(code))
	return path
}

func answer(t *testing.T, lake, name, value string) {
	t.Helper()
	write(t, filepath.Join(filepath.Dir(lake), name), value, 0o644)
}

func buildArgs(t *testing.T, lake, out string, srcs []string, extra ...string) []string {
	args := []string{"build", "--lake", lake, "--bash", bashPath(t), "--package", fixturePackage, "--model", "lakebuild-fixture", "--proofs", "Fixture/Proofs.lean", "--verdict", out}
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

func holdsNoPath(t *testing.T, what string, data []byte, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if bytes.Contains(data, []byte(path)) {
			t.Errorf("%s holds the absolute path %s", what, path)
		}
	}
}

func TestBuildRecordsThePassingBuildAndAxiomsOfTheFixture(t *testing.T) {
	lake := realLake(t)
	srcs := executionRoot(t, nil)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out, archive, lakeDir := filepath.Join(dir, "fixture.verdict.json"), filepath.Join(dir, "libFixture.a"), filepath.Join(dir, "lake")
	var stderr bytes.Buffer
	args := buildArgs(t, lake, out, srcs, "--axioms-script", filepath.Join(fixturePackage, "axioms.sh"), "--archive", "Fixture="+archive, "--lake-dir", lakeDir)
	if code := run(t.Context(), args, &stderr); code != 0 {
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
	if v := library.TheoremBuild("Fixture.not_a_theorem"); v.Status != verdict.NoResult {
		t.Errorf("build of a theorem the axioms script did not print: %+v", v)
	}
	if len(library.Inputs) != len(fixtureSources)+1 || library.InputsSHA256 != verdict.InputsDigest(library.Inputs) {
		t.Errorf("inputs %v, digest %s", library.Inputs, library.InputsSHA256)
	}
	if data := read(t, archive); !strings.HasPrefix(data, "!<arch>\n") || !strings.Contains(data, "lean_fixture_answer") {
		t.Errorf("the copied archive is not the fixture's static library (%d bytes)", len(data))
	}
	holdsNoPath(t, "the verdict", []byte(read(t, out)), cwd, os.TempDir())
	if err := filepath.WalkDir(lakeDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		holdsNoPath(t, path, []byte(read(t, path)), cwd, os.TempDir(), filepath.Dir(filepath.Dir(lake)))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBuildFailsAndNamesTheTheoremOfABrokenProof(t *testing.T) {
	lake := realLake(t)
	proofs := "import Fixture.Answer\n\nnamespace Fixture\n\ntheorem answer_adds (n : UInt32) : answer n = n + 40 := rfl\n\nend Fixture\n"
	srcs := executionRoot(t, map[string]string{"Fixture/Proofs.lean": proofs})
	out := filepath.Join(t.TempDir(), "fixture.verdict.json")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, out, srcs), &stderr); code != 1 {
		t.Fatalf("lakebuild build exited %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "lake build of lakebuild-fixture failed: build failed in Fixture.answer_adds") {
		t.Errorf("stderr does not name the theorem:\n%s", stderr.String())
	}
}

func TestBuildRunsLakeWithItsOwnEnvironmentOnTheProofsModule(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	t.Setenv("HOME", "/home/caller")
	t.Setenv("LEAN_PATH", "/caller/lean")
	dir := t.TempDir()
	out, archive, lakeDir := filepath.Join(dir, "fixture.verdict.json"), filepath.Join(dir, "libFixture.a"), filepath.Join(dir, "lake")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, out, srcs, "--archive", "Fixture="+archive, "--allow", "rt", "--lake-dir", lakeDir), &stderr); code != 0 {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
	if got := read(t, filepath.Join(lakeDir, "build", "targets")); got != "build +Fixture.Proofs Fixture:static\n" {
		t.Errorf("lake ran %q, want the proofs module and the archive", got)
	}
	setup := read(t, filepath.Join(lakeDir, "build", "ir", "Fixture.setup.json"))
	if !strings.Contains(setup, `"cwd": "@LAKEBUILD_ROOT@/src/`+fixturePackage+`"`) || !strings.Contains(setup, `"home": "@LAKEBUILD_ROOT@/home"`) || !strings.Contains(setup, `"lake": "@LAKEBUILD_LEAN@/`) {
		t.Errorf("exported setup %s, want the scratch root marked and a scratch home", setup)
	}
	library := readLibrary(t, out)
	if library.Build.Status != verdict.Pass || len(library.Theorems) != 0 {
		t.Errorf("library verdict %+v", library)
	}
	if v := library.TheoremAxioms("Fixture.answer_adds"); v.Status != verdict.NoResult {
		t.Errorf("axioms with no script: %+v", v)
	}
	if n, err := deplibsLeft([]byte(read(t, archive))); err != nil || n != 0 {
		t.Errorf("the copied archive keeps %d dependent-library sections (%v)", n, err)
	}
	env := read(t, filepath.Join(filepath.Dir(lake), "env"))
	for _, want := range []string{"GIT_CONFIG_NOSYSTEM=1\n", "GIT_CONFIG_GLOBAL=" + os.DevNull + "\n", "GIT_CONFIG_KEY_0=protocol.allow\n", "GIT_CONFIG_VALUE_0=never\n", "LAKE_NO_CACHE=1\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("lake ran without %q in its environment:\n%s", want, env)
		}
	}
	if strings.Contains(env, "LEAN_PATH=") || strings.Contains(env, "/home/caller") {
		t.Errorf("lake ran with the caller's environment:\n%s", env)
	}
}

func TestBuildRefusesAGitDependencyBeforeLakeRuns(t *testing.T) {
	srcs := executionRoot(t, nil)
	manifest := filepath.Join(fixturePackage, "lake-manifest.json")
	write(t, manifest, `{"version": "1.1.0", "packagesDir": ".lake/packages", "packages": [{"type": "git", "name": "batteries", "url": "https://example.com/batteries"}]}`, 0o644)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, manifest)), &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "lake-manifest.json requires the git package batteries, which the build may not fetch") {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(lake), "built")); err == nil {
		t.Error("lake ran before the dependency check")
	}
}

func TestBuildRefusesAPackageInTheManifestsPackagesDir(t *testing.T) {
	srcs := executionRoot(t, nil)
	manifest := filepath.Join(fixturePackage, "lake-manifest.json")
	write(t, manifest, `{"version": "1.1.0", "packagesDir": "vendor/lake", "packages": []}`, 0o644)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	answer(t, lake, "fetch", "vendor/lake")
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, manifest)), &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "lake fetched a package dependency into vendor/lake") {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
}

func TestBuildRefusesAPathDependencyItDidNotStage(t *testing.T) {
	for dir, want := range map[string]string{
		strings.Repeat("../", 7): "its directory lies outside the staged sources",
		"vendor/dep":             "no staged source lies in its directory",
		"/opt/dep":               "its directory is not a path from the package",
	} {
		t.Run(dir, func(t *testing.T) {
			srcs := executionRoot(t, nil)
			manifest := filepath.Join(fixturePackage, "lake-manifest.json")
			write(t, manifest, `{"version": "1.1.0", "packagesDir": ".lake/packages", "packages": [{"type": "path", "name": "dep", "dir": "`+dir+`"}]}`, 0o644)
			lake := fakeLake(t, "Build completed successfully.\n", 0)
			var stderr bytes.Buffer
			if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, manifest)), &stderr); code != 2 ||
				!strings.Contains(stderr.String(), "lake-manifest.json requires the path package dep from") || !strings.Contains(stderr.String(), want) {
				t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
			}
		})
	}
}

func TestExportAndImportRelocateEveryTextFileAndRefuseEveryBinaryOne(t *testing.T) {
	scratch := t.TempDir()
	tree := func(root string) *tree {
		return &tree{root: root, dir: filepath.Join(root, "src", "pkg"), sysroot: filepath.Join(scratch, "lean"), execroot: filepath.Join(scratch, "exec")}
	}
	from, to, dest := tree(filepath.Join(scratch, "a")), tree(filepath.Join(scratch, "b")), filepath.Join(scratch, "export")
	binary := "\x00\x01" + rootMark + "\x00"
	script := "GROUP ( " + from.dir + "/lib.a " + from.sysroot + "/lib/libleanrt.a )\n"
	write(t, filepath.Join(from.dir, ".lake/build/ir/M.setup.json"), `{"cwd": "`+from.dir+`", "lean": "`+from.sysroot+`/bin/lean"}`, 0o644)
	write(t, filepath.Join(from.dir, ".lake/build/lib/lean/M.olean"), binary, 0o644)
	write(t, filepath.Join(from.dir, ".lake/build/lib/lean/M.ilean"), `{"path": "`+from.dir+`/M.lean"}`, 0o644)
	write(t, filepath.Join(from.dir, ".lake/build/cgo/libmodellink.a"), script, 0o644)
	if err := from.export(dest); err != nil {
		t.Fatal(err)
	}
	if err := to.importLake(dest); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(to.dir, ".lake/build/ir/M.setup.json")); got != `{"cwd": "`+to.dir+`", "lean": "`+to.sysroot+`/bin/lean"}` {
		t.Errorf("imported setup %s", got)
	}
	if got := read(t, filepath.Join(to.dir, ".lake/build/lib/lean/M.ilean")); got != `{"path": "`+to.dir+`/M.lean"}` {
		t.Errorf("imported ilean %s", got)
	}
	want := "GROUP ( " + to.dir + "/lib.a " + to.sysroot + "/lib/libleanrt.a )\n"
	if got := read(t, filepath.Join(to.dir, ".lake/build/cgo/libmodellink.a")); got != want {
		t.Errorf("imported linker script %q, want %q", got, want)
	}
	if got := read(t, filepath.Join(to.dir, ".lake/build/lib/lean/M.olean")); got != binary {
		t.Errorf("imported binary %q, want it as it was", got)
	}
	// A file whose name says archive but whose bytes are text is relocated above; these two hold the
	// same path and must still be refused, because rewriting one would move the offsets its own
	// header records.
	for name, data := range map[string]string{
		".lake/build/cgo/real.a": "!<arch>\n" + from.dir + "/lib.o/        0           0     0     644     12        `\n",
		".lake/build/bin/model":  "\x7fELF" + from.dir + "/M.lean",
	} {
		write(t, filepath.Join(from.dir, name), data, 0o644)
		if err := from.export(filepath.Join(scratch, "refuse")); err == nil || !strings.Contains(err.Error(), "and is no text file, so it cannot be relocated") {
			t.Errorf("export of %s: %v", name, err)
		}
		if err := os.Remove(filepath.Join(from.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(from.dir, ".lake/build/M.trace"), rootMark, 0o644)
	if err := from.export(filepath.Join(scratch, "export3")); err == nil || !strings.Contains(err.Error(), "holds the marker "+rootMark) {
		t.Errorf("export of text holding a marker: %v", err)
	}
}

func TestBuildRefusesAnArchiveDependencyTheLinkDoesNotName(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(dir, "v.json"), srcs, "--archive", "Fixture="+filepath.Join(dir, "lib.a"), "--allow", "dl"), &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "Fixture:static names the dependent libraries rt, which the link's flags do not name") {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
}

func TestBuildRefusesAnArchiveOutsideThePackage(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	outside := filepath.Join(filepath.Dir(lake), "libfixture_Fixture.a")
	answer(t, lake, "query", outside+"\n")
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(dir, "v.json"), srcs, "--archive", "Fixture="+filepath.Join(dir, "lib.a"), "--allow", "rt"), &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "lake query Fixture:static names "+outside+", outside the package's .lake") {
		t.Fatalf("lakebuild build exited %d:\n%s", code, stderr.String())
	}
}

func TestBuildFailsNamingTheTheoremLakesErrorsFallIn(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "error: Fixture/Proofs.lean:5:57: type mismatch\nerror: build failed\n", 1)
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 1 {
		t.Fatalf("lakebuild build exited %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "lake build of lakebuild-fixture failed: build failed in Fixture.answer_adds") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

func TestBuildRefusesASourceOutsideTheExecutionRoot(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, "../outside.lean")), &stderr); code != 2 {
		t.Fatalf("lakebuild build exited %d, want 2:\n%s", code, stderr.String())
	}
}

func TestBuildRefusesAStagedFileOfThePackageThatIsNoLeanSource(t *testing.T) {
	srcs := executionRoot(t, nil)
	lake := fakeLake(t, "Build completed successfully.\n", 0)
	stray := filepath.Join(fixturePackage, ".gitignore")
	write(t, stray, "/.lake/\n", 0o644)
	var stderr bytes.Buffer
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), append(srcs, stray)), &stderr); code != 2 ||
		!strings.Contains(stderr.String(), ".gitignore lies in the model's package directory") ||
		!strings.Contains(stderr.String(), "take .gitignore out of the lake_library's srcs") {
		t.Fatalf("a stray .gitignore in srcs exited %d, want a refusal:\n%s", code, stderr.String())
	}
	stderr.Reset()
	if code := run(t.Context(), buildArgs(t, lake, filepath.Join(t.TempDir(), "v.json"), srcs), &stderr); code != 0 {
		t.Fatalf("the same build without the stray file exited %d, want 0:\n%s", code, stderr.String())
	}
}

func TestRetypeCopiesARuntimeArchiveWhoseLibrariesTheLinkNames(t *testing.T) {
	dir := t.TempDir()
	original := deplibstest.Archive(t, deplibstest.Member{Name: "rt.o", Symbol: "rt", Object: deplibstest.DataObject(t, "rt", 1, "rt\x00pthread")})
	write(t, filepath.Join(dir, "libc++.a"), string(original), 0o644)
	var stderr bytes.Buffer
	if code := run(t.Context(), []string{"retype", "--allow", "pthread", filepath.Join(dir, "libc++.a"), filepath.Join(dir, "copy.a")}, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "names the dependent libraries rt, which the link's flags do not name") {
		t.Fatalf("lakebuild retype with rt unnamed exited %d:\n%s", code, stderr.String())
	}
	stderr.Reset()
	if code := run(t.Context(), []string{"retype", "--allow", "pthread", "--allow", "rt", filepath.Join(dir, "libc++.a"), filepath.Join(dir, "copy.a")}, &stderr); code != 0 {
		t.Fatalf("lakebuild retype exited %d:\n%s", code, stderr.String())
	}
	if n, err := deplibsLeft([]byte(read(t, filepath.Join(dir, "copy.a")))); err != nil || n != 0 {
		t.Errorf("the copy keeps %d dependent-library sections (%v)", n, err)
	}
	if n, err := deplibsLeft([]byte(read(t, filepath.Join(dir, "libc++.a")))); err != nil || n != 1 {
		t.Errorf("the original has %d dependent-library sections (%v), want 1", n, err)
	}
}
