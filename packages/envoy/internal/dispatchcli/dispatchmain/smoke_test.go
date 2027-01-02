package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/dispatchwire/tools"
)

type binaryRun struct {
	code   int
	stdout string
	stderr string
	took   time.Duration
}

func runDispatch(t *testing.T, bin string, env []string, args ...string) binaryRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	base := []string{"PATH=/usr/bin:/bin"}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR"} {
		base = append(base, name+"="+t.TempDir())
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(base, env...)
	cmd.Dir = t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	err := cmd.Run()
	r := binaryRun{stdout: stdout.String(), stderr: stderr.String(), took: time.Since(started)}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		r.code = exit.ExitCode()
	case err != nil:
		t.Fatalf("dispatch %q did not run: %v", args, err)
	}
	return r
}

// TestBinarySmoke runs the dispatch binary that main builds. --version prints its name and
// release. help --json prints the catalogue, with each leaf of the core manifest and each tool
// declaration of dispatchwire/tools. auth view with no credential exits 1 before any request, with
// nothing on stdout and the NOT_SIGNED_IN problem on stderr.
func TestBinarySmoke(t *testing.T) {
	bin := dispatchBinary(t)
	t.Run("version", func(t *testing.T) {
		r := runDispatch(t, bin, nil, "--version")
		if r.code != 0 || !regexp.MustCompile(`^dispatch \S+\n$`).MatchString(r.stdout) || r.stderr != "" {
			t.Fatalf("dispatch --version: exit %d, stdout %q, stderr %q; want exit 0, one line \"dispatch RELEASE\" and no stderr", r.code, r.stdout, r.stderr)
		}
		t.Logf("dispatch --version: %q", r.stdout)
	})
	t.Run("help json", func(t *testing.T) {
		r := runDispatch(t, bin, nil, "help", "--json")
		var catalogue struct {
			Schema   string `json:"schema"`
			Commands []struct {
				Path []string `json:"path"`
			} `json:"commands"`
			Tools []struct {
				Tool string `json:"tool"`
			} `json:"tools"`
		}
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("dispatch help --json: exit %d, stderr %q; want exit 0 and no stderr", r.code, r.stderr)
		}
		if err := json.Unmarshal([]byte(r.stdout), &catalogue); err != nil || len(catalogue.Commands) == 0 {
			t.Fatalf("dispatch help --json printed no catalogue commands (%v): UNKNOWN", err)
		}
		if catalogue.Schema != "legion-cli-catalogue/v1" {
			t.Errorf("the catalogue names schema %q, want legion-cli-catalogue/v1", catalogue.Schema)
		}
		var paths []string
		for _, command := range catalogue.Commands {
			paths = append(paths, strings.Join(command.Path, " "))
		}
		for _, leaf := range coreManifest(t).Leaves {
			if !slices.Contains(paths, leaf) {
				t.Errorf("the catalogue lacks %q, a leaf of the core manifest", leaf)
			}
		}
		if want := tools.All(); len(catalogue.Tools) != len(want) || len(want) == 0 {
			t.Errorf("the catalogue prints %d tools, and dispatchwire/tools declares %d", len(catalogue.Tools), len(want))
		}
		t.Logf("dispatch help --json lists %d commands and %d tools", len(catalogue.Commands), len(catalogue.Tools))
	})
	t.Run("auth view with no credential", func(t *testing.T) {
		recorder := clitest.NewRecorder(t)
		r := runDispatch(t, bin, []string{"DISPATCH_URL=" + recorder.URL()}, "auth", "view", "--json")
		var problem struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal([]byte(r.stderr), &problem); err != nil {
			t.Fatalf("dispatch auth view --json wrote no problem on stderr (%v): %q", err, r.stderr)
		}
		if r.code != 1 || r.stdout != "" || problem.Code != "NOT_SIGNED_IN" {
			t.Fatalf("dispatch auth view --json with no credential: exit %d, stdout %q, problem %+v; want exit 1, no stdout and NOT_SIGNED_IN", r.code, r.stdout, problem)
		}
		if requests := recorder.Requests(); len(requests) != 0 {
			t.Fatalf("dispatch auth view with no credential sent %q, want no request", requests)
		}
		t.Logf("dispatch auth view with no credential: %s", strings.TrimSpace(r.stderr))
	})
}

// TestRefusalOnStderrOnEachHost is the stderr part of proposal answer P-clis-52. On each host that
// dispatch tells apart (a terminal, Oh My Pi, Claude Code and Codex, each named by its session
// variables), a refused command writes nothing on stdout and the same refusal on stderr, so each
// host that shows a command's stderr shows it.
func TestRefusalOnStderrOnEachHost(t *testing.T) {
	bin := dispatchBinary(t)
	const session = "0199a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	hosts := []struct {
		name string
		env  []string
	}{
		{"terminal", nil},
		{"Oh My Pi", []string{"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + session}},
		{"Claude Code", []string{"DISPATCH_HOST=claude", "CLAUDE_CODE_SESSION_ID=" + session}},
		{"Codex", []string{"CODEX_THREAD_ID=" + session}},
	}
	var first string
	for _, host := range hosts {
		recorder := clitest.NewRecorder(t)
		r := runDispatch(t, bin, append([]string{"DISPATCH_URL=" + recorder.URL()}, host.env...), "auth", "view")
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "NOT_SIGNED_IN") {
			t.Errorf("%s: dispatch auth view with no credential: exit %d, stdout %q, stderr %q; want exit 1, no stdout and NOT_SIGNED_IN on stderr", host.name, r.code, r.stdout, r.stderr)
			continue
		}
		if first == "" {
			first = r.stderr
		} else if r.stderr != first {
			t.Errorf("%s: stderr %q, and the terminal's is %q; want the same refusal on each host", host.name, r.stderr, first)
		}
		t.Logf("%s: stderr %q", host.name, r.stderr)
	}
}

var initLine = regexp.MustCompile(`^init (\S+) @([0-9.]+) ms, ([0-9.]+) ms clock, (\d+) bytes, (\d+) allocs$`)

// TestStartupTrace is the start-up part of proposal answer P-clis-52, for the pull request's Before
// and after section: it logs the median time of twenty runs of dispatch --version, and the start-up
// trace of GODEBUG=inittrace=1 (each package's init, the slowest first), and gates neither. A trace
// with no init line fails as UNKNOWN.
func TestStartupTrace(t *testing.T) {
	bin := dispatchBinary(t)
	var took []time.Duration
	for range 20 {
		r := runDispatch(t, bin, nil, "--version")
		if r.code != 0 {
			t.Fatalf("dispatch --version exited %d: %q", r.code, r.stderr)
		}
		took = append(took, r.took)
	}
	slices.Sort(took)
	t.Logf("dispatch --version: median of %d runs %v (fastest %v, slowest %v)", len(took), (took[9]+took[10])/2, took[0], took[len(took)-1])
	r := runDispatch(t, bin, []string{"GODEBUG=inittrace=1"}, "--version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "dispatch ") {
		t.Fatalf("GODEBUG=inittrace=1 dispatch --version: exit %d, stdout %q", r.code, r.stdout)
	}
	type initTrace struct {
		pkg    string
		clock  float64
		bytes  int
		allocs int
	}
	var inits []initTrace
	var clock float64
	var allocated, allocs int
	for _, line := range strings.Split(r.stderr, "\n") {
		match := initLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		ms, _ := strconv.ParseFloat(match[3], 64)
		size, _ := strconv.Atoi(match[4])
		count, _ := strconv.Atoi(match[5])
		inits = append(inits, initTrace{match[1], ms, size, count})
		clock, allocated, allocs = clock+ms, allocated+size, allocs+count
	}
	if len(inits) == 0 {
		t.Fatalf("GODEBUG=inittrace=1 printed no init line: UNKNOWN: %q", r.stderr)
	}
	slices.SortFunc(inits, func(a, b initTrace) int { return cmp.Compare(b.clock, a.clock) })
	var slowest []string
	for _, trace := range inits[:min(8, len(inits))] {
		slowest = append(slowest, fmt.Sprintf("%s %.3f ms, %d bytes", trace.pkg, trace.clock, trace.bytes))
	}
	t.Logf("GODEBUG=inittrace=1 dispatch --version: %d package inits, %.3f ms clock, %d bytes, %d allocs; slowest: %s", len(inits), clock, allocated, allocs, strings.Join(slowest, "; "))
}
