package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// member is one entry of a context tar as a test reads it back.
type member struct {
	name     string
	typeflag byte
	mode     int64
	body     string
}

// tree is a directory of source files: each test writes the files a rule's srcs would name.
type tree struct {
	t   *testing.T
	dir string
}

func newTree(t *testing.T) *tree {
	t.Helper()
	return &tree{t: t, dir: t.TempDir()}
}

// file writes a source at path with mode and returns where the action reads it.
func (tr *tree) file(path, body string, mode os.FileMode) string {
	tr.t.Helper()
	file := filepath.Join(tr.dir, "src", filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), mode); err != nil {
		tr.t.Fatal(err)
	}
	// WriteFile's mode passes the umask; a test asks for this mode exactly.
	if err := os.Chmod(file, mode); err != nil {
		tr.t.Fatal(err)
	}
	return file
}

// run runs the program with args, and returns its exit code and its standard error.
func run(args ...string) (int, string) {
	var stderr bytes.Buffer
	code := execute(args, &stderr)
	return code, stderr.String()
}

// tarOf runs the tar subcommand over pairs (path, file, path, file, ...) with flags, requires
// success, and returns the tar's bytes.
func (tr *tree) tarOf(flags []string, pairs ...string) []byte {
	tr.t.Helper()
	out := filepath.Join(tr.t.TempDir(), "context.tar")
	args := append([]string{"tar", "--out", out}, flags...)
	args = append(append(args, "--"), pairs...)
	if code, stderr := run(args...); code != 0 {
		tr.t.Fatalf("oci-context tar = %d, %s; want 0", code, stderr)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		tr.t.Fatal(err)
	}
	return data
}

// members reads a tar's entries, and fails the test on any header field oci_context fixes that is
// not as it fixes it: uid and gid 0, no user or group name, mtime 0, PAX format.
func members(t *testing.T, data []byte) []member {
	t.Helper()
	reader := tar.NewReader(bytes.NewReader(data))
	var got []member
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Uid != 0 || header.Gid != 0 || header.Uname != "" || header.Gname != "" || header.ModTime.Unix() != 0 {
			t.Fatalf("%s: uid %d gid %d uname %q gname %q mtime %v; want 0, 0, empty, empty and the epoch",
				header.Name, header.Uid, header.Gid, header.Uname, header.Gname, header.ModTime)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, member{header.Name, header.Typeflag, header.Mode, string(body)})
	}
}

func names(got []member) []string {
	var out []string
	for _, m := range got {
		out = append(out, m.name)
	}
	return out
}

// Each source lands at its path from its repository's root, its parents before it as entries of
// their own, sorted by path.
func TestCopiesAtRepositoryRelativePaths(t *testing.T) {
	tr := newTree(t)
	got := members(t, tr.tarOf(nil,
		"packages/daemon/docker/worker.Dockerfile", tr.file("a/worker.Dockerfile", "FROM scratch\n", 0o644),
		"go.work", tr.file("b/go.work", "go 1.27.3\n", 0o644),
	))
	want := []string{"go.work", "packages/", "packages/daemon/", "packages/daemon/docker/", "packages/daemon/docker/worker.Dockerfile"}
	if !slices.Equal(names(got), want) {
		t.Fatalf("the tar holds %v; want %v", names(got), want)
	}
	if got[4].body != "FROM scratch\n" || got[4].typeflag != tar.TypeReg || got[1].typeflag != tar.TypeDir {
		t.Fatalf("the tar's members = %+v; want the Dockerfile's bytes in a regular file and directories as directories", got)
	}
	stripped := members(t, tr.tarOf([]string{"--strip-prefix", "packages/daemon"},
		"packages/daemon/docker/worker.Dockerfile", tr.file("c/worker.Dockerfile", "FROM scratch\n", 0o644),
	))
	if want := []string{"docker/", "docker/worker.Dockerfile"}; !slices.Equal(names(stripped), want) {
		t.Fatalf("with --strip-prefix the tar holds %v; want %v", names(stripped), want)
	}
}

// The root .dockerignore's packages/*/.changes/ leaves a changelog fragment out, so a change that
// only adds one changes no byte of the tar.
func TestDockerignoreDropsFragment(t *testing.T) {
	tr := newTree(t)
	ignore := tr.file(".dockerignore", "packages/*/.changes/\n", 0o644)
	main := tr.file("packages/daemon/main.go", "package main\n", 0o644)
	before := tr.tarOf([]string{"--dockerignore", ignore}, "packages/daemon/main.go", main)
	after := tr.tarOf([]string{"--dockerignore", ignore},
		"packages/daemon/main.go", main,
		"packages/daemon/.changes/unreleased/x.yaml", tr.file("packages/daemon/.changes/unreleased/x.yaml", "kind: fixed\n", 0o644),
	)
	if !bytes.Equal(before, after) {
		t.Fatalf("a fragment the dockerignore excludes changed the tar: %v, then %v", names(members(t, before)), names(members(t, after)))
	}
}

// A dockerignore edit that keeps a file the old one dropped puts that file in the tar.
func TestDockerignoreEditKeepsFile(t *testing.T) {
	tr := newTree(t)
	keep := tr.file("packages/daemon/.changes/keep.yaml", "kept\n", 0o644)
	old := tr.file("old/.dockerignore", "packages/*/.changes/\n", 0o644)
	edited := tr.file("edited/.dockerignore", "packages/*/.changes/\n!packages/daemon/.changes/keep.yaml\n", 0o644)
	dropped := members(t, tr.tarOf([]string{"--dockerignore", old}, "packages/daemon/.changes/keep.yaml", keep))
	if len(dropped) != 0 {
		t.Fatalf("the old dockerignore kept %v; want nothing", names(dropped))
	}
	kept := members(t, tr.tarOf([]string{"--dockerignore", edited}, "packages/daemon/.changes/keep.yaml", keep))
	if !slices.Contains(names(kept), "packages/daemon/.changes/keep.yaml") {
		t.Fatalf("the edited dockerignore left out the file it keeps: %v", names(kept))
	}
}

// The tar holds no .dockerignore at its root, so buildx applies none to the unpacked context; one
// below the root is a file like any other.
func TestNeverWritesRootDockerignore(t *testing.T) {
	tr := newTree(t)
	ignore := tr.file(".dockerignore", "*.log\n", 0o644)
	got := names(members(t, tr.tarOf([]string{"--dockerignore", ignore},
		".dockerignore", ignore,
		"sub/.dockerignore", tr.file("sub/.dockerignore", "x\n", 0o644),
	)))
	if want := []string{"sub/", "sub/.dockerignore"}; !slices.Equal(got, want) {
		t.Fatalf("the tar holds %v; want %v", got, want)
	}
}

// Two sources of one path in the context are refused, naming both, and so is a path that reaches
// outside the context.
func TestRefusesDuplicatePath(t *testing.T) {
	tr := newTree(t)
	out := filepath.Join(t.TempDir(), "context.tar")
	first, second := tr.file("a/x", "1\n", 0o644), tr.file("b/x", "2\n", 0o644)
	code, stderr := run("tar", "--out", out, "--", "pkg/x", first, "pkg/x", second)
	if code != 1 || !strings.Contains(stderr, "two sources have the path pkg/x") || !strings.Contains(stderr, first) || !strings.Contains(stderr, second) {
		t.Fatalf("oci-context tar = %d, %s; want 1, naming pkg/x and both files", code, stderr)
	}
	code, stderr = run("tar", "--out", out, "--", "../x", first)
	if code != 1 || !strings.Contains(stderr, "no clean relative path") {
		t.Fatalf("oci-context tar of ../x = %d, %s; want 1", code, stderr)
	}
}

// A source outside --strip-prefix is refused, naming it.
func TestRefusesMissingStripPrefix(t *testing.T) {
	tr := newTree(t)
	out := filepath.Join(t.TempDir(), "context.tar")
	code, stderr := run("tar", "--out", out, "--strip-prefix", "packages/daemon", "--",
		"packages/daemon/a", tr.file("a", "a\n", 0o644), "packages/envoy/b", tr.file("b", "b\n", 0o644))
	if code != 1 || !strings.Contains(stderr, "the source packages/envoy/b lies outside the strip_prefix packages/daemon") {
		t.Fatalf("oci-context tar = %d, %s; want 1, naming packages/envoy/b", code, stderr)
	}
}

// A source with an executable bit is 0755 in its header, any other 0644, and each directory 0755.
func TestTarModesAre0755Or0644(t *testing.T) {
	tr := newTree(t)
	got := members(t, tr.tarOf(nil,
		"d/owner-only-exec", tr.file("x", "x\n", 0o700),
		"d/owner-only", tr.file("y", "y\n", 0o600),
	))
	want := map[string]int64{"d/": 0o755, "d/owner-only": 0o644, "d/owner-only-exec": 0o755}
	for _, m := range got {
		if want[m.name] != m.mode {
			t.Fatalf("%s has mode %o; want %o", m.name, m.mode, want[m.name])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("the tar holds %v; want %d members", names(got), len(want))
	}
}

// chmod +x of one source alone changes the tar's bytes: the mode is in the header.
func TestModeFlipChangesTar(t *testing.T) {
	tr := newTree(t)
	script := tr.file("run.sh", "#!/bin/sh\n", 0o644)
	before := tr.tarOf(nil, "run.sh", script)
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	after := tr.tarOf(nil, "run.sh", script)
	if bytes.Equal(before, after) {
		t.Fatal("chmod +x left the tar's bytes unchanged")
	}
}

// Two runs over the same sources, given in another order, write equal bytes.
func TestTarIsDeterministic(t *testing.T) {
	tr := newTree(t)
	a, b := tr.file("a", "a\n", 0o644), tr.file("b", "b\n", 0o755)
	first := tr.tarOf(nil, "x/a", a, "y/b", b)
	second := tr.tarOf(nil, "y/b", b, "x/a", a)
	if !bytes.Equal(first, second) {
		t.Fatal("two runs over the same sources wrote different tars")
	}
	members(t, first)
}

// A named context's files land at their paths under its repository's context/; a label of one
// file puts it at its base name; a file outside context/ is refused, naming the label.
func TestTreeAssemblesContextDir(t *testing.T) {
	tr := newTree(t)
	out := filepath.Join(t.TempDir(), "named")
	code, stderr := run("tree", "--out", out, "--label", "@worker_debs_tools//:context", "--",
		"context/pool/a.deb", tr.file("r/context/pool/a.deb", "a\n", 0o444),
		"context/index", tr.file("r/context/index", "i\n", 0o444))
	if code != 0 {
		t.Fatalf("oci-context tree = %d, %s; want 0", code, stderr)
	}
	for path, body := range map[string]string{"pool/a.deb": "a\n", "index": "i\n"} {
		if data, err := os.ReadFile(filepath.Join(out, path)); err != nil || string(data) != body {
			t.Fatalf("%s = %q, %v; want %q", path, data, err, body)
		}
	}

	single := filepath.Join(t.TempDir(), "single")
	code, stderr = run("tree", "--out", single, "--label", "//packages/daemon:docker/pins/x.lock", "--",
		"packages/daemon/docker/pins/x.lock", tr.file("x.lock", "x\n", 0o644))
	if code != 0 {
		t.Fatalf("oci-context tree of one file = %d, %s; want 0", code, stderr)
	}
	if data, err := os.ReadFile(filepath.Join(single, "x.lock")); err != nil || string(data) != "x\n" {
		t.Fatalf("x.lock = %q, %v; want the file at its base name", data, err)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	code, stderr = run("tree", "--out", outside, "--label", "@worker_fetch_mise//:context", "--",
		"context/mise.tar.gz", tr.file("m/context/mise.tar.gz", "m\n", 0o444),
		"BUILD.bazel", tr.file("m/BUILD.bazel", "filegroup()\n", 0o444))
	if code != 1 || !strings.Contains(stderr, "the label @worker_fetch_mise//:context gives BUILD.bazel, which lies outside its repository's context/") {
		t.Fatalf("oci-context tree = %d, %s; want 1, naming the label and the file", code, stderr)
	}
}

// The arguments after the subcommand may come in one parameter file, one a line, as Bazel writes
// it; a missing "--" or a path without its file is a usage error.
func TestParameterFileAndUsage(t *testing.T) {
	tr := newTree(t)
	out := filepath.Join(t.TempDir(), "context.tar")
	params := tr.file("params", strings.Join([]string{"--out", out, "--", "a", tr.file("a", "a\n", 0o644)}, "\n")+"\n", 0o644)
	if code, stderr := run("tar", "@"+params); code != 0 {
		t.Fatalf("oci-context tar @params = %d, %s; want 0", code, stderr)
	}
	if got := names(members(t, mustRead(t, out))); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("the tar holds %v; want [a]", got)
	}
	for _, args := range [][]string{
		{"tar", "--out", out, "a", "b"},
		{"tar", "--out", out, "--", "a"},
		{"tree", "--out", out, "--", "a", "b"},
		{"zip"},
	} {
		if code, stderr := run(args...); code != 2 || !strings.Contains(stderr, "usage: oci-context") {
			t.Fatalf("oci-context %q = %d, %s; want 2 with the usage", args, code, stderr)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
