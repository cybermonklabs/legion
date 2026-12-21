package runnerserver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/programfile"
)

// client is one of an architecture's warm Bazel clients. Each has an output base of its own, so a
// command on one neither waits behind a command on another nor changes the options it reads: a
// Bazel server runs one command at a time, and a change of options discards its analysis cache.
type client string

const (
	// clientStaging runs a staging's bazel test and its checks' tests, and nothing else.
	clientStaging client = "staging"
	// clientRecord runs a record run of main, its tools too, beside a staging.
	clientRecord client = "record"
	// clientTools runs a staging's `bazel run` tools, which read other .bazelrc lines than bazel
	// test, and each bare `bazel` of a staging's scripts.
	clientTools client = "tools"
	// clientGraph runs the graph checks' Bazel commands (graph-checks.sh's ${BAZEL:-bazel}) with no
	// operator file, as a GitHub leg runs them.
	clientGraph client = "graph"
)

var clients = []client{clientStaging, clientRecord, clientTools, clientGraph}

// startup are c's startup options: an output base of its own and the architecture's one install
// base and output user root, the operator's file but for the graph checks, the runner's own file
// with the fixed repository cache, and no idle limit, so its server stays warm between runs.
func (r *Runner) startup(c client) []string {
	options := []string{
		"--output_base=" + r.archDir("ob", string(c)),
		"--output_user_root=" + r.archDir("bazel", "output_user_root"),
		"--install_base=" + r.archDir("bazel", "install_base"),
	}
	if c != clientGraph {
		options = append(options, "--bazelrc="+r.s.Bazelrc)
	}
	return append(options, "--bazelrc="+r.runnerBazelrc(), "--max_idle_secs=0")
}

// runnerBazelrc is the runner's own file of options: the repository cache at one path on the
// volume, read after ~/.bazelrc, whose cache setup-bazel's home-rc.sh puts under /tmp.
func (r *Runner) runnerBazelrc() string { return r.archDir("bin", "runner.bazelrc") }

// wrapper is the bazel command of c that the run's scripts run.
func (r *Runner) wrapper(c client) string { return r.archDir("bin", "bazel-"+string(c)) }

// pathDir is the directory first on the PATH of a run's scripts, whose bazel is the client a bare
// `bazel` of a staging's scripts reaches, the tools client, or a record run's own client.
func (r *Runner) pathDir(record bool) string {
	if record {
		return r.archDir("bin", "path-record")
	}
	return r.archDir("bin", "path-staging")
}

// writeClients writes the runner's file and each client's wrapper. The staging user reads them and
// writes none of them.
func (r *Runner) writeClients() error {
	for _, dir := range []string{r.pathDir(false), r.pathDir(true)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	rc := "common --repository_cache=" + r.archDir("bazel", "repository_cache") + "\n"
	if err := os.WriteFile(r.runnerBazelrc(), []byte(rc), 0o644); err != nil {
		return err
	}
	for _, c := range clients {
		if err := r.writeWrapper(r.wrapper(c), c); err != nil {
			return err
		}
	}
	if err := r.writeWrapper(filepath.Join(r.pathDir(false), "bazel"), clientTools); err != nil {
		return err
	}
	return r.writeWrapper(filepath.Join(r.pathDir(true), "bazel"), clientRecord)
}

func (r *Runner) writeWrapper(path string, c client) error {
	wrapper := fmt.Sprintf("#!/bin/sh\nexec '%s' %s \"$@\"\n", r.s.Bazel, strings.Join(quoteAll(r.startup(c)), " "))
	return programfile.Write(path, os.O_TRUNC, 0o755, strings.NewReader(wrapper))
}

// serverPID is the process id of c's Bazel server, "" where none runs.
func (r *Runner) serverPID(c client) string {
	data, err := os.ReadFile(filepath.Join(r.archDir("ob", string(c)), "server", "server.pid.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
