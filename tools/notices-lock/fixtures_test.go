package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testContext bounds a test's wait for what it started.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// captureDockerfile declares the pins as worker.Dockerfile declares them, at the versions it pinned
// when testdata/ls-remote was captured, and then, as a stage does, each name again with no value. It
// also pins ARG NODE_VERSION, the image's own Node.js, which no request reads.
const captureDockerfile = `ARG BUN_VERSION=1.4.4
ARG MISE_VERSION=v2026.8.12
ARG JJ_TOOL=github:sjawhar/jj@0.46.0-sami.20261209-063922
ARG GH_TOOL=gh@2.98.0
ARG GH_STACK_TOOL=github:github/gh-stack@0.3.0
ARG BAZELISK_VERSION=1.31.0
ARG BAZEL_VERSION=8.9.0
ARG GO_VERSION=1.27.3
ARG GOPLS_VERSION=0.23.0
ARG UV_VERSION=0.13.5
ARG NODE_VERSION=24.22.1
ARG AWS_CLI_VERSION=2.38.4
ARG KUBECTL_VERSION=1.35.9
ARG YQ_VERSION=4.54.1
ARG AGENT_BROWSER_VERSION=0.45.0
FROM scratch AS notices
ARG BUN_VERSION
ARG MISE_VERSION
ARG JJ_TOOL
ARG GH_TOOL
ARG GH_STACK_TOOL
ARG UV_VERSION
ARG AWS_CLI_VERSION
ARG KUBECTL_VERSION
ARG YQ_VERSION
ARG AGENT_BROWSER_VERSION
ARG GO_VERSION
ARG GOPLS_VERSION
ARG BAZELISK_VERSION
ARG BAZEL_VERSION
`

// captureOmpPin is .omp-pin as it stood at the capture.
const captureOmpPin = "github:cybermonklabs/oh-my-pi@18.18.6-sami.20261209-063202\n"

// captureCodegraphPackage is the CodeGraph package.json as it stood at the capture, but for its
// description.
const captureCodegraphPackage = `{
  "name": "legion-worker-codegraph",
  "private": true,
  "dependencies": {
    "@colbymchenry/codegraph": "1.6.4"
  }
}
`

// testNodeVersion is a CodeGraph Node.js version file of the tests' own, which names a version no
// capture names: the real file comes from a build of worker.Dockerfile's plugin-deps stage.
const testNodeVersion = "v1.2.3\n"

// pinFiles are the texts of the files the pins are read from: the checkout's worker.Dockerfile,
// .omp-pin and CodeGraph package.json, and the CodeGraph Node.js version file.
type pinFiles struct{ dockerfile, ompPin, codegraphPackage, nodeVersion string }

// absent is the text of a file that write leaves out.
const absent = "\x00absent"

// capturePinFiles are the pin files of the capture, beside the tests' CodeGraph Node.js version
// file.
func capturePinFiles() pinFiles {
	return pinFiles{captureDockerfile, captureOmpPin, captureCodegraphPackage, testNodeVersion}
}

// write writes the files under a new directory and answers the checkout's root and the CodeGraph
// Node.js version file's path.
func (f pinFiles) write(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	root, nodeVersion := filepath.Join(dir, "checkout"), filepath.Join(dir, "codegraph-node-version")
	for _, file := range []struct{ path, text string }{
		{filepath.Join(root, dockerfilePath), f.dockerfile},
		{filepath.Join(root, ompPinPath), f.ompPin},
		{filepath.Join(root, codegraphPackagePath), f.codegraphPackage},
		{nodeVersion, f.nodeVersion},
	} {
		if file.text == absent {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file.path, []byte(file.text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, nodeVersion
}

// capturePins are the pins read from the capture's pin files.
func capturePins(t *testing.T) pins {
	t.Helper()
	p, err := readPins(capturePinFiles().write(t))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// twoSources are the requests of the first and of the last source of reqs.
func twoSources(reqs []request) []request {
	first, last := reqs[0].source, reqs[len(reqs)-1].source
	return slices.DeleteFunc(slices.Clone(reqs), func(req request) bool { return req.source != first && req.source != last })
}

// fixtureGit runs git in dir for a fixture and answers its standard output without the final
// newline. It takes the code under test's own fences (gitEnv), home as its home and a fixed identity,
// so no repository, hook or signing key of the machine reaches the fixture.
func fixtureGit(t *testing.T, home, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), "HOME="+home,
		"GIT_AUTHOR_NAME=notices-lock test", "GIT_AUTHOR_EMAIL=notices-lock@example.invalid",
		"GIT_COMMITTER_NAME=notices-lock test", "GIT_COMMITTER_EMAIL=notices-lock@example.invalid")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSuffix(stdout.String(), "\n")
}

// sources stand in for GitHub for the requests of a test. Each repository a request names is a git
// repository at <root>/<owner>/<name>.git, with one commit and a tag for each release the requests
// name, annotated and lightweight in turn. The server answers /<owner>/<name>/<commit>/<path> for a
// commit a tag names, as raw.githubusercontent.com serves a file of a commit, with a body made of
// the three, and it keeps each body it served. An answer set with answerWith goes first.
type sources struct {
	t       *testing.T
	root    string
	home    string
	commits map[source]string
	server  *httptest.Server

	mu     sync.Mutex
	served map[string][]byte
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newSources(t *testing.T, reqs []request) *sources {
	t.Helper()
	s := &sources{t: t, root: t.TempDir(), home: t.TempDir(), commits: map[source]string{}, served: map[string][]byte{}}
	for _, req := range reqs {
		if _, ok := s.commits[req.source]; ok {
			continue
		}
		dir := s.dir(req.repo)
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, s.home, dir, "init", "--quiet")
			fixtureGit(t, s.home, dir, "commit", "--quiet", "--allow-empty", "--message", req.repo)
		}
		commit := fixtureGit(t, s.home, dir, "rev-parse", "HEAD")
		if len(s.commits)%2 == 0 {
			fixtureGit(t, s.home, dir, "tag", "--annotate", "--message", req.tag, req.tag)
			if object := fixtureGit(t, s.home, dir, "rev-parse", "refs/tags/"+req.tag); object == commit {
				t.Fatalf("the annotated tag %s of %s names the commit %s, not a tag object", req.tag, req.repo, commit)
			}
		} else {
			fixtureGit(t, s.home, dir, "tag", req.tag)
		}
		s.commits[req.source] = commit
	}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

// dir is the git repository of repo.
func (s *sources) dir(repo string) string {
	return filepath.Join(s.root, filepath.FromSlash(repo)+".git")
}

// lockWriter is a writer that reads these sources.
func (s *sources) lockWriter() *writer {
	return &writer{gitBase: "file://" + s.root + "/", rawBase: s.server.URL + "/", client: s.server.Client(), log: testLog{s.t}}
}

// path is the server's path of the file of req at the commit its tag names.
func (s *sources) path(req request) string {
	return "/" + req.repo + "/" + s.commits[req.source] + "/" + req.path
}

// answerWith has f answer each request first: a request it answers, it answers true for.
func (s *sources) answerWith(f func(w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// servedBodies are the bodies the server served, by the path it served each at.
func (s *sources) servedBodies() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.served)
}

func (s *sources) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	answer := s.answer
	s.mu.Unlock()
	if answer != nil && answer(w, r) {
		return
	}
	owner, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	name, rest, _ := strings.Cut(rest, "/")
	commit, path, _ := strings.Cut(rest, "/")
	repo := owner + "/" + name
	if r.Method != http.MethodGet || path == "" || !s.tagged(repo, commit) {
		http.NotFound(w, r)
		return
	}
	body := []byte(fmt.Sprintf("%s of %s at %s\r\nno final newline", path, repo, commit))
	s.mu.Lock()
	s.served[r.URL.Path] = body
	s.mu.Unlock()
	_, _ = w.Write(body)
}

// tagged says whether commit is the commit a tag of repo names.
func (s *sources) tagged(repo, commit string) bool {
	for src, tagged := range s.commits {
		if src.repo == repo && tagged == commit {
			return true
		}
	}
	return false
}

// testLog writes each line the writer logs to the test's log.
type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

// earlierLock is the lock of an earlier run.
const earlierLock = "repo\ttag\tcommit\tpath\tsha256\nan earlier run's rows\n"

// writeEarlierLock writes the earlier lock in a directory of its own and answers its path.
func writeEarlierLock(t *testing.T) string {
	t.Helper()
	lock := filepath.Join(t.TempDir(), "notices.lock")
	if err := os.WriteFile(lock, []byte(earlierLock), 0o644); err != nil {
		t.Fatal(err)
	}
	return lock
}

// lockAlone answers the text of the lock, and fails the test where the lock's directory holds any
// other file.
func lockAlone(t *testing.T, lock string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(lock))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != 1 || names[0] != filepath.Base(lock) {
		t.Fatalf("the lock's directory holds %q, want %s alone", names, filepath.Base(lock))
	}
	return readFile(t, lock)
}
