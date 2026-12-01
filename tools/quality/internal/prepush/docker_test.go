package prepush

//ci:reads .github/ci-images.yaml TestImageBinaryMatchesCIImage reads the pinned actionlint image's row under ../../../..
//ci:reads .github/workflows/ci-job-lint.yaml TestNoDockerDaemonRequired reads the ShellCheck gate's docker command under ../../../..

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// The test binary is also the image runner: run with QUALITY_DOCKER_SHIM=1, or under a shim's
// name as the quality command is (ShimMain), it is that shim.
// Otherwise the package's tests get a state home and a TMPDIR of their own, so no run leaves an
// execution tree or an invocation directory behind; the fetched tools stay in the real user
// cache.
func TestMain(m *testing.M) {
	if os.Getenv("QUALITY_DOCKER_SHIM") == "1" {
		os.Exit(DockerMain(os.Args[1:], os.Stdout, os.Stderr))
	}
	if filepath.Base(os.Args[0]) == "gh" && os.Getenv(recordsEnv) != "" {
		os.Exit(recordedGHMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if code, ok := ShimMain(os.Args, os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	// Run as a step of an outer prepush run (the tools module's own test step), the package's
	// tests write nothing into that run's files: a shim a test refuses on purpose would otherwise
	// make the outer step incomplete.
	for _, name := range []string{run.IncompleteFile, run.RunIncompleteFile, MissingEnv, gitx.RunTokenEnv} {
		os.Unsetenv(name)
	}
	state, err := os.MkdirTemp("", "prepush-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// The runs' invocation directories go to a TMPDIR of the package's own too.
	tmp, err := os.MkdirTemp("", "prepush-tmp-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("XDG_STATE_HOME", state)
	os.Setenv("TMPDIR", tmp)
	code := m.Run()
	for _, dir := range []string{state, tmp} {
		removeTree(dir, os.Stderr)
	}
	os.Exit(code)
}

const actionlintImage = "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"

// fakeImage is a resolver whose one image is a directory the test fills.
func fakeImage(rootfs string) imageResolver {
	return func(_ context.Context, ref, _ string) (string, fetch.ImageConfig, error) {
		return rootfs, fetch.ImageConfig{Env: []string{"PATH=/usr/local/bin:/usr/bin:/bin"}, Entrypoint: []string{"/usr/local/bin/actionlint"}, WorkingDir: "/"}, nil
	}
}

func TestNoDockerDaemonRequired(t *testing.T) {
	ws := t.TempDir()
	rootfs := t.TempDir()
	for _, p := range []string{"usr/local/bin/actionlint", "usr/local/bin/shellcheck", "bin/sh"} {
		full := filepath.Join(rootfs, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("#!/bin/true\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pinned := map[string]bool{actionlintImage: true}
	env := func(k string) string { return map[string]string{"HOME": "/home/x"}[k] }
	// The ci-filters job's actionlint step, as CI writes it.
	p, err := planDockerRun(context.Background(), []string{"run", "--rm", "-e", "SHELLCHECK_OPTS=--severity=warning", "-v", ws + ":/repo", "-w", "/repo", actionlintImage, "-verbose", "-format", "{{.}}"}, fakeImage(rootfs), pinned, env)
	if err != nil {
		t.Fatal(err)
	}
	if p.dir != ws || p.argv[0] != filepath.Join(rootfs, "usr/local/bin/actionlint") || strings.Join(p.argv[1:], " ") != "-verbose -format {{.}}" {
		t.Fatalf("actionlint plan %+v", p)
	}
	if !contains(p.env, "SHELLCHECK_OPTS=--severity=warning") || !contains(p.env, "PATH="+strings.Join([]string{filepath.Join(rootfs, "usr/local/bin"), filepath.Join(rootfs, "usr/bin"), filepath.Join(rootfs, "bin")}, ":")) {
		t.Fatalf("actionlint env %v", p.env)
	}
	// The lint job's ShellCheck gate: --mount, an entrypoint of sh, and the resource flags.
	p, err = planDockerRun(context.Background(), []string{"run", "--rm", "--cpus", "1", "--mount", "type=bind,src=" + ws + ",dst=/repo", "-w", "/repo", "--entrypoint", "sh", "--memory", "4g", "--memory-swap", "4g", actionlintImage, "-c", "shellcheck x", "sh", "a.sh"}, fakeImage(rootfs), pinned, env)
	if err != nil {
		t.Fatal(err)
	}
	if p.dir != ws || p.argv[len(p.argv)-4] != "-c" || p.argv[len(p.argv)-1] != "a.sh" || !strings.HasSuffix(p.exe, "bin/sh") {
		t.Fatalf("shellcheck plan %+v", p)
	}
	if len(p.ignored) != 3 {
		t.Fatalf("the resource flags read as %v, want --cpus, --memory and --memory-swap named as not applied", p.ignored)
	}
	for _, bad := range [][]string{
		{"pull", actionlintImage},
		{"run", "--rm", "docker.io/library/alpine:3"},
		{"run", "--rm", "ghcr.io/x/y@sha256:" + strings.Repeat("0", 64)},
		{"run", "--privileged", actionlintImage},
		{"run", "-v", "relative:/repo", actionlintImage},
		// A read-only bind, which the shim cannot make read-only.
		{"run", "-v", ws + ":/repo:ro", actionlintImage},
		{"run", "--mount", "type=bind,src=" + ws + ",dst=/repo,readonly", actionlintImage},
		{"run", "--mount", "type=bind,src=" + ws + ",dst=/repo,ro", actionlintImage},
	} {
		if _, err := planDockerRun(context.Background(), bad, fakeImage(rootfs), pinned, env); err == nil {
			t.Errorf("docker %v is accepted", bad)
		}
	}
	// The real gate's command line reads as the planner reads it.
	lint, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/workflows/ci-job-lint.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lint), `sc=(docker run --rm --cpus 1 --mount "type=bind,src=$PWD,dst=/repo" -w /repo --entrypoint sh)`) {
		t.Fatal("the ShellCheck gate no longer runs the docker command this test reads; update the test to the gate's command")
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// The pinned image's actionlint and ShellCheck, run from its extracted filesystem, answer a valid
// and an invalid fixture byte for byte as the same image under Docker does.
func TestImageBinaryMatchesCIImage(t *testing.T) {
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("fetches the pinned CI image; set QUALITY_REQUIRE_TOOLS=1")
	}
	// A repository: actionlint reads the workflows of the repository it runs in.
	ws := testgit.Init(t, map[string]string{
		".github/workflows/ok.yaml":  "on: push\njobs:\n  a:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo \"$HOME\"\n",
		".github/workflows/bad.yaml": "on: push\njobs:\n  a:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo hi\n        if: ${{ nosuch.value }}\n",
		"ok.sh":                      "#!/bin/sh\necho \"$1\"\n",
		"bad.sh":                     "#!/bin/sh\nif [ \"$1\" ]; then\necho x\n",
	})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	check := `for f; do shellcheck --norc --severity=error --format=gcc -- "$f" || { s=$?; [ "$s" = 1 ] || echo "::error file=$f::ShellCheck exited $s on this file"; r=1; }; done; exit "${r:-0}"`
	cases := [][]string{
		{"run", "--rm", "-e", "SHELLCHECK_OPTS=--severity=warning", "-v", ws + ":/repo", "-w", "/repo", actionlintImage, "-version"},
		{"run", "--rm", "-e", "SHELLCHECK_OPTS=--severity=warning", "-v", ws + ":/repo", "-w", "/repo", actionlintImage, "-verbose", "-format", "{{range $err := .}}{{$err.Filepath}}:{{$err.Line}}:{{$err.Column}}: {{$err.Message}} [{{$err.Kind}}]\n{{end}}"},
		{"run", "--rm", "--cpus", "1", "--mount", "type=bind,src=" + ws + ",dst=/repo", "-w", "/repo", "--entrypoint", "sh", "--memory", "4g", "--memory-swap", "4g", actionlintImage, "-c", check, "sh", "ok.sh"},
		{"run", "--rm", "--cpus", "1", "--mount", "type=bind,src=" + ws + ",dst=/repo", "-w", "/repo", "--entrypoint", "sh", "--memory", "4g", "--memory-swap", "4g", actionlintImage, "-c", check, "sh", "bad.sh", "ok.sh"},
		{"run", "--rm", "--entrypoint", "sh", actionlintImage, "-c", "shellcheck --version"},
	}
	// Each case's exit and a line its output must hold: the valid fixtures pass, the invalid
	// ones fail with their findings.
	want := []struct {
		exit int
		has  string
	}{{0, "1.7.12"}, {1, "bad.yaml:7:"}, {0, ""}, {1, "bad.sh:2:1: error"}, {0, "version: 0.11.0"}}
	_, dockerErr := exec.LookPath("docker")
	for i, args := range cases {
		local, err := proc.RunCommand(context.Background(), proc.Command{ID: "shim", Args: append([]string{self}, args...), Env: []string{"QUALITY_DOCKER_SHIM=1", "HOME=" + t.TempDir(), "GITHUB_WORKSPACE=" + repoRoot(t), "PATH=/nonexistent"}})
		if err != nil || local.Incomplete != "" {
			t.Fatalf("docker %v through the image runner: %v %s %s", args, err, local.Incomplete, local.Stderr)
		}
		t.Logf("docker %s: exit %d\n%s%s", strings.Join(args[len(args)-2:], " "), local.ExitCode, local.Stdout, local.Stderr)
		if local.ExitCode != want[i].exit || !strings.Contains(local.Stdout, want[i].has) {
			t.Errorf("case %d: exit %d, stdout %q; want exit %d and %q", i, local.ExitCode, local.Stdout, want[i].exit, want[i].has)
		}
		if dockerErr != nil {
			continue
		}
		ref, err := proc.RunCommand(context.Background(), proc.Command{ID: "docker", Args: append([]string{"docker"}, args...)})
		if err != nil || ref.Incomplete != "" {
			t.Fatalf("docker %v: %v %s", args, err, ref.Incomplete)
		}
		if local.ExitCode != ref.ExitCode || local.Stdout != ref.Stdout {
			t.Errorf("docker %v: the image runner exits %d with\n%s\nand Docker exits %d with\n%s", args, local.ExitCode, local.Stdout, ref.ExitCode, ref.Stdout)
		}
	}
	if dockerErr != nil {
		t.Log("no docker on PATH, so the outputs above are not compared with Docker's here; CI's parity run compares them")
	}
}

// A glibc program from an image runs through the image's loader with the image's own library
// directories, multiarch ones included, and the host's cache of library paths off.
func TestGlibcLoaderReadsTheImagesLibraries(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the fixture is a linux/amd64 glibc program")
	}
	host, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Skip("no /usr/bin/true to copy")
	}
	interp, err := interpreter("/usr/bin/true")
	if err != nil || !strings.Contains(interp, "ld-linux") {
		t.Skipf("/usr/bin/true is no glibc program (%q, %v)", interp, err)
	}
	loader, err := os.ReadFile(interp)
	if err != nil {
		t.Fatal(err)
	}
	rootfs := t.TempDir()
	for p, data := range map[string][]byte{"usr/local/bin/tool": host, strings.TrimPrefix(interp, "/"): loader} {
		full := filepath.Join(rootfs, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pinned := map[string]bool{actionlintImage: true}
	p, err := planDockerRun(context.Background(), []string{"run", "--rm", "--entrypoint", "/usr/local/bin/tool", actionlintImage}, fakeImage(rootfs), pinned, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(p.argv, " ")
	for _, want := range []string{"--inhibit-cache", filepath.Join(rootfs, "lib/x86_64-linux-gnu"), filepath.Join(rootfs, "usr/lib/x86_64-linux-gnu")} {
		if !strings.Contains(argv, want) {
			t.Errorf("the loader's arguments %q hold no %q", argv, want)
		}
	}
}

// A refusal of the shim is written to the run's file too, under the step's job: work a harness
// runs in the background is joined by the harness's completion, which reads no file of the step
// that ran it, so only the run's file makes that work incomplete rather than failed.
func TestDockerRefusalReachesTheRunsFile(t *testing.T) {
	dir := t.TempDir()
	step, runFile := filepath.Join(dir, "step"), filepath.Join(dir, "run")
	cmd := exec.Command(os.Args[0], "pull", actionlintImage)
	cmd.Env = append(os.Environ(), "QUALITY_DOCKER_SHIM=1", run.IncompleteFile+"="+step, run.RunIncompleteFile+"="+runFile, "GITHUB_JOB=lint")
	if err := cmd.Run(); err == nil {
		t.Fatal("docker pull is accepted")
	}
	for path, prefix := range map[string]string{step: "docker pull", runFile: "lint\t"} {
		raw, err := os.ReadFile(path)
		if err != nil || !strings.HasPrefix(string(raw), prefix) {
			t.Errorf("%s holds %q, %v; want a line that starts %q", path, raw, err, prefix)
		}
	}
}

// Run under the name docker, as a prepush run puts it on its steps' PATH, this package's test
// binary is the shim, as the quality command is: the parity driver runs prepush inside it.
func TestTheTestBinaryIsTheShimByName(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, docker); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, "pull", actionlintImage)
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 125 || !strings.Contains(string(out), "quality docker:") {
		t.Fatalf("the test binary run as docker exited %v: %s", cmd.ProcessState, out)
	}
}
