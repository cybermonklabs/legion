package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The staging identities of the fixtures, UUIDv7s as the bot writes them.
const (
	stagingA = "01a28ee0-18e1-7a18-a035-eb9d57684edd"
	stagingB = "01a290ad-3933-7af7-b011-d1e34fd61cba"
	stagingC = "01a290dd-8d07-7a03-ab00-02db0f8dd6f3"
)

// origin is a bare repository served over file://, as the runner's Origin and Repo name it.
type origin struct {
	root string
	repo string
}

func (o origin) dir() string { return filepath.Join(o.root, o.repo+".git") }

func (o origin) url() string { return "file://" + o.root }

func gitEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"}
}

func runGit(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, gitEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newOrigin makes a bare repository whose main holds commits commits, the first of them with
// files, and lets partial clones filter its blobs.
func newOrigin(t *testing.T, files map[string]string, commits int) origin {
	t.Helper()
	o := origin{root: t.TempDir(), repo: "owner/name"}
	if err := os.MkdirAll(o.dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, o.dir(), nil, "init", "--quiet", "--bare", "--initial-branch=main")
	runGit(t, o.dir(), nil, "config", "uploadpack.allowFilter", "true")
	var stream bytes.Buffer
	for n := 1; n <= commits; n++ {
		fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\ncommitter CI <ci@example.com> %d +0000\n", n, 946684800+n)
		writeData(&stream, fmt.Sprintf("main %d", n))
		if n > 1 {
			fmt.Fprintf(&stream, "from :%d\n", n-1)
		} else {
			for path, content := range files {
				mode := "100644"
				if strings.HasSuffix(path, ".sh") || strings.HasSuffix(path, ".py") || strings.HasPrefix(content, "#!") {
					mode = "100755"
				}
				fmt.Fprintf(&stream, "M %s inline %s\n", mode, path)
				writeData(&stream, content)
			}
		}
		fmt.Fprintf(&stream, "M 100644 inline counter.txt\n")
		writeData(&stream, fmt.Sprintf("%d\n", n))
	}
	runGit(t, o.dir(), stream.Bytes(), "fast-import", "--quiet")
	return o
}

func writeData(b *bytes.Buffer, data string) {
	fmt.Fprintf(b, "data %d\n%s\n", len(data), data)
}

// commit makes a commit on parent that writes files, at ref, and answers its id.
func (o origin) commit(t *testing.T, ref, parent string, files map[string]string) string {
	t.Helper()
	var stream bytes.Buffer
	fmt.Fprintf(&stream, "commit refs/heads/%s\ncommitter CI <ci@example.com> %d +0000\n", ref, time.Now().Unix())
	writeData(&stream, "on "+parent)
	fmt.Fprintf(&stream, "from %s\n", parent)
	for path, content := range files {
		fmt.Fprintf(&stream, "M 100644 inline %s\n", path)
		writeData(&stream, content)
	}
	runGit(t, o.dir(), stream.Bytes(), "fast-import", "--quiet", "--force")
	return runGit(t, o.dir(), nil, "rev-parse", "refs/heads/"+ref)
}

func (o origin) tip(t *testing.T, ref string) string {
	t.Helper()
	return runGit(t, o.dir(), nil, "rev-parse", "refs/heads/"+ref)
}

// script is a file of this checkout, which the runfiles of the package's tests hold at the same
// path from the package.
func script(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// hostArch is the architecture the runner's settings name for this host.
func hostArch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "x86_64"
}

// openRunner opens the runner of s, and ends its run in flight before the test's directories go:
// a run that outlived its test would write into a directory its cleanup is removing.
func openRunner(t *testing.T, s Settings) *Runner {
	t.Helper()
	r, err := Open(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

// testSettings are a runner's settings over o, with a workdir of the test's, an operator's file
// that names the executor's identities, and bazel the client.
func testSettings(t *testing.T, o origin, bazel string) Settings {
	t.Helper()
	rc := filepath.Join(t.TempDir(), "operator.bazelrc")
	if err := os.WriteFile(rc, []byte("build:remote --remote_executor=grpc://executor.internal.example:8980\ntest:remote --test_env=LEGION_RUNNER_TOOLS=tools-1 --test_env=LEGION_SERVICE_IMAGES=images-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The bazelisk home the image seeds: the pinned Bazel's bytes under its own digest, and the
	// metadata file that names that digest for its version.
	home := t.TempDir()
	pinned := []byte("#!/bin/sh\necho the pinned Bazel\n")
	sum := sha256.Sum256(pinned)
	digest := hex.EncodeToString(sum[:])
	for _, dir := range []string{filepath.Dir(SeededBazel(home, digest)), filepath.Dir(BazelMetadata(home, testBazelVersion, hostArch()))} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.WriteFile(SeededBazel(home, digest), pinned, 0o600), os.WriteFile(BazelMetadata(home, testBazelVersion, hostArch()), []byte(digest), 0o600)); err != nil {
		t.Fatal(err)
	}
	return Settings{Repo: o.repo, Origin: o.url(), Workdir: t.TempDir(), Bazelrc: rc, Arch: hostArch(), RunBound: time.Hour, DetectBound: 2 * time.Minute, Bazel: bazel, Path: os.Getenv("PATH"), BazeliskHome: home, BazelDigest: digest,
		BazelVersion: testBazelVersion, URLKey: []byte(testURLKey), PublicURL: "https://" + strings.ReplaceAll(hostArch(), "_", "-") + ".archives.example.invalid", SpoolLimit: 1 << 30}
}

// testBazelVersion is the version of the test runners' seeded Bazel, which the fixture origins'
// .bazelversion names.
const testBazelVersion = "8.9.0"

// testURLKey signs the test runners' archive URLs.
const testURLKey = "0123456789abcdef0123456789abcdef"

// testRequest asks for the push n of staging at sha on ref's shape, with base its request base.
func testRequest(run, refPrefix, staging string, push int, sha, base string) Request {
	return Request{Run: run, Repo: "owner/name", Staging: staging, Push: push, SHA: sha, Base: base,
		Ref: fmt.Sprintf("%s/%s/%d", refPrefix, staging, push), Access: StageAccess{Token: "token-that-must-not-leak"}}
}

// newTestPass is a pass of r over req, its working directory made.
func newTestPass(t *testing.T, r *Runner, req Request) *pass {
	t.Helper()
	rec := &record{Request: req, access: req.Access}
	p := r.newPass(rec)
	if err := p.fresh(); err != nil {
		t.Fatal(err)
	}
	return p
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}
