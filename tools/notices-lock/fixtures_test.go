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

// captureCITools holds the rows of .github/ci-tools.yaml the pins read, at the versions they pinned
// when testdata/ls-remote was captured, and the fields beside them a reader passes over. The bazel
// row takes its version from .bazelversion, as the manifest's does.
const captureCITools = `registry: ghcr.io/example/ci

tools:
  - name: jj
    version: 0.46.0-sami.20261209-063922
    digest: c014ba367efa7c7af98ae9237dcd653a8ca7c71f45855bc27894659ac278ce1c
    primary: https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261209-063922/jj.tar.gz
  - name: mise
    version: 2026.8.12
    primary: https://github.com/jdx/mise/releases/download/v2026.8.12/mise-v2026.8.12-linux-x64.tar.gz
  - name: uv
    version: 0.13.5
    primary: https://github.com/astral-sh/uv/releases/download/0.13.5/uv-x86_64-unknown-linux-gnu.tar.gz
  - name: bazelisk
    version: 1.31.0
    primary: https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
  - name: bazel
    version_file: .bazelversion
    primary: https://github.com/bazelbuild/bazel/releases/download/{version}/bazel-{version}-linux-x86_64
  - name: jq
    version: 1.7.1
    primary: https://github.com/jqlang/jq/releases/download/jq-1.7.1/jq-linux-amd64
  - name: gh
    version: 2.107.0
    primary: https://github.com/cli/cli/releases/download/v2.107.0/gh_2.107.0_linux_amd64.tar.gz
  - name: gh-stack
    version: 0.3.0
    primary: https://github.com/github/gh-stack/releases/download/v0.3.0/linux-amd64
  - name: yq
    version: 4.55.1
    primary: https://github.com/mikefarah/yq/releases/download/v4.55.1/yq_linux_amd64
  - name: agent-browser
    version: 0.45.0
    primary: https://github.com/vercel-labs/agent-browser/releases/download/v0.45.0/agent-browser-linux-x64

no_second_source:
  - url: https://github.com/${owner}/${repo}/releases/download/${tag}/omp-${tag}-linux-x64.tar.gz
    pin: .omp-pin
`

// captureImageModule holds the kubectl and AWS CLI rows of image.MODULE.bazel as they stood at the
// capture, beside a row the pins pass over.
const captureImageModule = `http_file = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")

http_file(
    name = "kubectl_linux_amd64",
    downloaded_file_path = "1.35.9/kubectl",
    executable = True,
    sha256 = "3cfeaf80be482b435b0aa214aff6e0b2c312ee23c0ff20810c75517b6004c6eb",
    urls = ["https://dl.k8s.io/release/v1.35.9/bin/linux/amd64/kubectl"],
)

http_archive(
    name = "aws_cli_linux_amd64",
    build_file_content = 'genrule(name = "version", outs = ["VERSION"], cmd = "echo 2.38.4 > $@")',
    sha256 = "10ab32a95b27138d7cc1c1ac4ebb4d3acab60cd0a0df2fc37c4e2c440ed40bce",
    urls = ["https://awscli.amazonaws.com/awscli-exe-linux-x86_64-2.38.4.zip"],
)

http_file(
    name = "corepack_yarn",
    downloaded_file_path = "1.22.22/yarn-1.22.22.tgz",
    sha256 = "c17d3797fb9a9115bf375e31bfd30058cac6bc9c3b8807a3d8cb2094794b51ca",
    urls = ["https://registry.npmjs.org/yarn/-/yarn-1.22.22.tgz"],
)
`

// captureGoplsModule is the module that pins gopls, as it stood at the capture, but for its comments.
const captureGoplsModule = `module github.com/sjawhar/legion/tools/pinned/gopls

go 1.26.0

tool golang.org/x/tools/gopls

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	golang.org/x/tools/gopls v0.23.0 // indirect
)
`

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

// homeFiles are the texts of the homes the pins are read from, by their path from the checkout's
// root.
type homeFiles map[string]string

// absent is the text of a file that write leaves out.
const absent = "\x00absent"

// captureHomes are the homes of the capture.
func captureHomes() homeFiles {
	return homeFiles{
		ciToolsPath:          captureCITools,
		bazelPinPath:         "8.9.0\n",
		bunPinPath:           "1.4.4\n",
		goWorkPath:           "go 1.27.3\n\nuse (\n\t./packages/daemon\n)\n",
		ompPinPath:           "github:cybermonklabs/oh-my-pi@18.18.6-sami.20261216-034156\n",
		imageModulePath:      captureImageModule,
		goplsModulePath:      captureGoplsModule,
		codegraphPackagePath: captureCodegraphPackage,
	}
}

// edit answers the homes with the text of path passed through replace's pairs, each of which must
// be found.
func (h homeFiles) edit(t *testing.T, path string, replace ...string) homeFiles {
	t.Helper()
	edited := maps.Clone(h)
	for i := 0; i+1 < len(replace); i += 2 {
		if !strings.Contains(edited[path], replace[i]) {
			t.Fatalf("%s holds no %q to replace", path, replace[i])
		}
		edited[path] = strings.Replace(edited[path], replace[i], replace[i+1], 1)
	}
	return edited
}

// write writes the homes under a new checkout root and answers it.
func (h homeFiles) write(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for path, text := range h {
		if text == absent {
			continue
		}
		file := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// capturePins are the pins read from the capture's homes.
func capturePins(t *testing.T) pins {
	t.Helper()
	p, err := readPins(captureHomes().write(t))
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

// rowsWriter is a writer that reads these sources.
func (s *sources) rowsWriter() *writer {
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

// earlierRows is the rows file of an earlier run.
const earlierRows = "# an earlier run's rows\n"

// writeEarlierRows writes the earlier rows file in a directory of its own and answers its path.
func writeEarlierRows(t *testing.T) string {
	t.Helper()
	rows := filepath.Join(t.TempDir(), "notices.MODULE.bazel")
	if err := os.WriteFile(rows, []byte(earlierRows), 0o644); err != nil {
		t.Fatal(err)
	}
	return rows
}

// rowsAlone answers the text of the rows file, and fails the test where its directory holds any
// other file.
func rowsAlone(t *testing.T, rows string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(rows))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != 1 || names[0] != filepath.Base(rows) {
		t.Fatalf("the rows file's directory holds %q, want %s alone", names, filepath.Base(rows))
	}
	return readFile(t, rows)
}
