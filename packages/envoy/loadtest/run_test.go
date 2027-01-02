package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestAForeignRunCannotRestartTheLocalStack(t *testing.T) {
	isolatePG(t)
	dir := t.TempDir()
	t.Setenv("LOADTEST_ROOT", dir)
	marker := filepath.Join(dir, "restarted")
	command := filepath.Join(dir, "restart.sh")
	if err := os.WriteFile(command, []byte("touch -- '"+strings.ReplaceAll(marker, "'", `'\''`)+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOADTEST_STACK_SH", command)
	agent := credentialFileAt(t, "dispatch-token", "fixture\n")
	listener := credentialFileAt(t, "listener-token", "fixture\n")
	err := runLoad([]string{
		"-allow-foreign", "-restart-at", "1s", "-events", "0", "-requests", "0", "-sessions", "1",
		"-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:2",
		"-nats", "nats://127.0.0.1:3", "-nats-mon", "http://127.0.0.1:4",
		"-pprof", "http://127.0.0.1:5", "-pg", "postgres://postgres@127.0.0.1:1/foreign?sslmode=disable",
		"-token-file", agent, "-listener-token-file", listener,
	})
	if err == nil || !strings.Contains(err.Error(), "-restart-at restarts the local stack's Dispatch") {
		t.Fatalf("a foreign restart answered %v, want the local-only refusal", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the refused foreign run reached the local restart command: %v", err)
	}
}

//nolint:paralleltest // isolatePG sets the PG environment and HOME with t.Setenv, which panics in a parallel test.
func TestARestartRunRefusesThePreflightBeforeItReadsItsSeed(t *testing.T) {
	isolatePG(t)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, other := filepath.Join(dir, "root"), filepath.Join(dir, "other")
	stack := testStack()
	stack.PIDs = stackPIDs{}
	stack.Ports.Dispatch, stack.Ports.Listener, stack.Ports.NATSMonitor = port, port, port
	data, err := json.Marshal(stack)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, other} {
		writeRunRootFixture(t, path, "stack.json", string(data))
	}
	writeRunRootFixture(t, root, "seed.json", `{"projects":["FIXTURE"],"issues":[{"key":"FIXTURE-1","project":"FIXTURE"}]}`)
	writeRunRootFixture(t, dir, "routes.txt", "1 cli agent GET /api/v2/projects\n")
	marker := filepath.Join(dir, "restarted")
	writeRunRootFixture(t, dir, "restart.sh", "touch -- '"+strings.ReplaceAll(marker, "'", `'\''`)+"'\n")
	t.Setenv("LOADTEST_ROOT", root)
	t.Setenv("LOADTEST_STACK_SH", filepath.Join(dir, "restart.sh"))
	err = runLoad([]string{
		"-restart-at", "1s", "-preflight-mix", "judged", "-route-mix", filepath.Join(dir, "routes.txt"),
		"-stack", filepath.Join(other, "stack.json"),
	})
	if err == nil || !strings.Contains(err.Error(), "-preflight-mix") || !strings.Contains(err.Error(), "-restart-at") {
		t.Fatalf("a preflight with -restart-at and another root's stack answered %v, want a refusal of -restart-at beside -preflight-mix", err)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the refused preflight sent %d requests to the selected stack's Dispatch", n)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the refused preflight reached the restart command: %v", err)
	}
}

func TestRunRestartTargetsTheCommandRootsStack(t *testing.T) {
	isolatePG(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(wd, "common.sh")
	for _, tc := range []struct {
		name             string
		root             string
		selected         string
		cwd              string
		fallback         string
		input            string
		redirectMetadata bool
		startupOutput    bool
		noRestart        bool
		noScript         bool
		refuse           bool
	}{
		{name: "default"},
		{name: "explicit root stack", selected: "root"},
		{name: "relative selected stack", selected: "relative"},
		{name: "relative command root", root: "relative"},
		{name: "command root directory symlink", root: "symlink"},
		{name: "command root symlink with actual selected file", root: "symlink", selected: "root"},
		{name: "selected directory symlink", selected: "directory symlink"},
		{name: "selected file symlink", selected: "file symlink"},
		{name: "other root", selected: "other", refuse: true},
		{name: "copied metadata", selected: "copy", refuse: true},
		{name: "separate hardlink name", selected: "hardlink", refuse: true},
		{name: "root metadata symlink", redirectMetadata: true, refuse: true},
		{name: "root metadata symlink with selected target", selected: "other", redirectMetadata: true, refuse: true},
		{name: "no restart with other root", selected: "other", noRestart: true},
		{name: "no restart with root metadata symlink", redirectMetadata: true, noRestart: true},
		{name: "no restart without command root or script", root: "missing", selected: "other", noRestart: true, noScript: true},
		{name: "restart without script", noScript: true},
		{name: "physical PWD relative stack", cwd: "physical root", selected: "cwd"},
		{name: "logical PWD relative stack", cwd: "logical root", selected: "cwd"},
		{name: "logical PWD relative root", cwd: "logical root", root: "cwd", selected: "command"},
		{name: "logical PWD relative root and default stack", cwd: "logical root", root: "cwd"},
		{name: "physical PWD relative selected parent", cwd: "physical child", selected: "parent"},
		{name: "logical PWD relative selected parent", cwd: "logical child", selected: "parent"},
		{name: "logical PWD relative root parent", cwd: "logical child", root: "parent", selected: "command"},
		{name: "logical PWD relative root parent and default stack", cwd: "logical child", root: "parent"},
		{name: "relative root refuses physical-only parent", cwd: "logical child", root: "parent", selected: "root", refuse: true},
		{name: "relative stack refuses logical textual parent", cwd: "logical child", root: "logical parent", selected: "parent", refuse: true},
		{name: "absolute selected symlink then parent", selected: "absolute symlink parent"},
		{name: "relative selected symlink then parent", cwd: "fixture", selected: "relative symlink parent"},
		{name: "absolute root symlink then parent", root: "absolute symlink parent", selected: "command"},
		{name: "relative root symlink then parent", cwd: "fixture", root: "relative symlink parent", selected: "command"},
		{name: "absolute root symlink then parent and default stack", root: "absolute symlink parent"},
		{name: "relative root symlink then parent and default stack", cwd: "fixture", root: "relative symlink parent"},
		{name: "absolute selected symlink parent refuses lexical root", root: "fixture", selected: "absolute symlink parent", refuse: true},
		{name: "relative selected symlink parent refuses lexical root", cwd: "fixture", root: "fixture", selected: "relative symlink parent", refuse: true},
		{name: "absolute root symlink parent refuses physical-only stack", root: "absolute symlink parent", selected: "root", refuse: true},
		{name: "relative root symlink parent refuses physical-only stack", cwd: "fixture", root: "relative symlink parent", selected: "root", refuse: true},
		{name: "no restart with logical PWD and another root", cwd: "logical child", root: "parent", selected: "logical parent", noRestart: true},
		{name: "root trailing spaces and tab", root: "whitespace", selected: "command"},
		{name: "root trailing newline follows shell substitution", root: "newline", selected: "command"},
		{name: "root trailing newline default stack", root: "newline"},
		{name: "root trailing newline refuses unstripped stack", root: "newline", selected: "raw", refuse: true},
		{name: "unset root TMPDIR fallback", fallback: "unset", selected: "command"},
		{name: "empty root TMPDIR fallback", fallback: "empty"},
		{name: "unset root relative TMPDIR fallback", cwd: "fixture", root: "relative symlink parent", fallback: "unset", selected: "command"},
		{name: "empty root relative TMPDIR fallback default stack", cwd: "fixture", root: "relative symlink parent", fallback: "empty"},
		{name: "unset root absolute TMPDIR fallback default stack", root: "absolute symlink parent", fallback: "unset"},
		{name: "empty root absolute TMPDIR fallback", root: "absolute symlink parent", fallback: "empty", selected: "command"},
		{name: "relative root default seed", cwd: "fixture", root: "relative symlink parent", selected: "command", input: "default seed"},
		{name: "absolute root default seed", root: "absolute symlink parent", input: "default seed"},
		{name: "logical PWD default seed", cwd: "logical child", root: "parent", input: "default seed"},
		{name: "BASH_ENV startup stdout default seed", cwd: "logical child", root: "parent", input: "default seed", startupOutput: true},
		{name: "unset root fallback default seed", cwd: "fixture", root: "relative symlink parent", fallback: "unset", input: "default seed"},
		{name: "empty root fallback default seed", cwd: "fixture", root: "relative symlink parent", fallback: "empty", input: "default seed"},
		{name: "relative root default polls", cwd: "fixture", root: "relative symlink parent", selected: "command", input: "default polls"},
		{name: "logical PWD default polls", cwd: "logical child", root: "parent", input: "default polls"},
		{name: "no restart logical PWD default seed uses raw root", cwd: "logical child", root: "parent", input: "default seed", noRestart: true},
		{name: "no restart logical PWD default polls uses raw root", cwd: "logical child", root: "parent", input: "default polls", noRestart: true},
		{name: "explicit seed remains selected", cwd: "fixture", root: "relative symlink parent", input: "explicit seed"},
		{name: "explicit polls remains selected", cwd: "fixture", root: "relative symlink parent", input: "explicit polls"},
		{name: "explicit replay inputs and keys remain selected", cwd: "logical child", root: "parent", input: "explicit replay"},
		{name: "explicit replay selected key reaches its event", cwd: "logical child", root: "parent", input: "explicit replay selected key"},
		{name: "explicit replay excluded key skips its event", cwd: "logical child", root: "parent", input: "explicit replay excluded key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			root, other := filepath.Join(dir, "root"), filepath.Join(dir, "other")
			rootChild, logicalParent := filepath.Join(root, "child"), filepath.Join(dir, "logical-parent")
			for _, path := range []string{rootChild, other, logicalParent, filepath.Join(dir, "whitespace \t"), filepath.Join(dir, "whitespace \t\n")} {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			rootAlias := filepath.Join(dir, "root-alias")
			cwdAlias, parentAlias := filepath.Join(logicalParent, "cwd"), filepath.Join(dir, "through-child")
			for path, target := range map[string]string{rootAlias: root, cwdAlias: rootChild, parentAlias: rootChild} {
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			cwds := map[string][2]string{
				"": {wd, wd}, "physical root": {root, root}, "logical root": {root, rootAlias},
				"physical child": {rootChild, rootChild}, "logical child": {rootChild, cwdAlias}, "fixture": {dir, dir},
			}
			cwd, ok := cwds[tc.cwd]
			if !ok {
				t.Fatalf("unknown cwd fixture %q", tc.cwd)
			}
			t.Chdir(cwd[0])
			t.Setenv("PWD", cwd[1])
			relativeRoot, err := filepath.Rel(cwd[0], root)
			if err != nil {
				t.Fatal(err)
			}
			parentRoot := parentAlias + string(os.PathSeparator) + ".."
			roots := map[string]string{
				"": root, "relative": relativeRoot, "symlink": rootAlias, "missing": filepath.Join(dir, "missing-root"),
				"cwd": ".", "parent": "..", "logical parent": logicalParent, "fixture": dir,
				"absolute symlink parent": parentRoot, "relative symlink parent": filepath.FromSlash("through-child/.."),
				"whitespace": filepath.Join(dir, "whitespace \t"), "newline": filepath.Join(dir, "whitespace \t\n"),
			}
			commandRoot, ok := roots[tc.root]
			if !ok {
				t.Fatalf("unknown root fixture %q", tc.root)
			}
			t.Setenv("LOADTEST_ROOT", commandRoot)
			t.Setenv("LOADTEST_SRC", dir)
			if tc.startupOutput {
				writeRunRootFixture(t, dir, "bash-env.sh", "printf '%s' '/startup-output'\n")
				t.Setenv("BASH_ENV", filepath.Join(dir, "bash-env.sh"))
			}
			if tc.fallback != "" {
				t.Setenv("TMPDIR", commandRoot)
				t.Setenv("LOADTEST_ROOT", "")
				switch tc.fallback {
				case "unset":
					if err := os.Unsetenv("LOADTEST_ROOT"); err != nil {
						t.Fatal(err)
					}
				case "empty":
				default:
					t.Fatalf("unknown fallback fixture %q", tc.fallback)
				}
				commandRoot += string(os.PathSeparator) + "dispatch-loadtest"
			}
			for _, path := range []string{root, dir, logicalParent} {
				if err := os.MkdirAll(filepath.Join(path, "dispatch-loadtest"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			oracleRoot := root
			if !tc.noRestart || tc.input != "" {
				oracleRoot = commonCommandRoot(t, common)
			}
			stack := testStack()
			stack.Root = root
			data, err := json.Marshal(stack)
			if err != nil {
				t.Fatal(err)
			}
			rootStack, otherStack := filepath.Join(root, "stack.json"), filepath.Join(other, "stack.json")
			fixtureRoots := []string{
				root, other, dir, logicalParent, oracleRoot, filepath.Join(root, "dispatch-loadtest"),
				filepath.Join(dir, "dispatch-loadtest"), filepath.Join(logicalParent, "dispatch-loadtest"),
				filepath.Join(dir, "whitespace \t"), filepath.Join(dir, "whitespace \t\n"),
			}
			for _, path := range fixtureRoots {
				stackData := data
				if tc.selected == "" && tc.input == "" && !tc.noRestart && !tc.refuse && path != oracleRoot {
					stackData = []byte(`{"non_oracle_stack":`)
				}
				if err := os.WriteFile(filepath.Join(path, "stack.json"), stackData, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.redirectMetadata {
				if err := os.Remove(rootStack); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(otherStack, rootStack); err != nil {
					t.Fatal(err)
				}
			}
			marker := filepath.Join(dir, "restarted")
			command := filepath.Join(dir, "restart.sh")
			if err := os.WriteFile(command, []byte("touch -- '"+strings.ReplaceAll(marker, "'", `'\''`)+"'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.noScript {
				command = ""
			}
			t.Setenv("LOADTEST_STACK_SH", command)
			out, seed := filepath.Join(dir, "output"), filepath.Join(dir, "missing-seed.json")
			replayInput := strings.HasPrefix(tc.input, "explicit replay")
			args := []string{"-events", "0", "-requests", "0", "-duration", "2s", "-out", out}
			if !replayInput {
				args = append(args, "-sessions", "1")
			}
			wantError := "read seed:"
			if tc.input != "" && !replayInput {
				for _, path := range fixtureRoots {
					writeRunRootFixture(t, path, "seed.json", `{"projects":["FIXTURE"],"issues":[{"key":"PHYSICAL-SEED","project":"FIXTURE"}]}`)
					writeRunRootFixture(t, path, "polls-seed.json", `{"qmap_ask":["physical-only-poll"]}`)
				}
			}
			switch tc.input {
			case "":
				args = append(args, "-seed", seed)
			case "default seed", "explicit seed":
				seed = filepath.Join(oracleRoot, "seed.json")
				key := "ORACLE-SEED"
				if tc.noRestart {
					writeRunRootFixture(t, oracleRoot, "seed.json", `{"projects":["FIXTURE"],"issues":[{"key":"ORACLE-SEED","project":"FIXTURE"}]}`)
					seed, key = filepath.Join(root, "seed.json"), "PHYSICAL-SEED"
				}
				if tc.input == "explicit seed" {
					seed, key = filepath.Join(other, "seed.json"), "EXPLICIT-SEED"
					args = append(args, "-seed", seed)
				}
				writeRunRootFixture(t, filepath.Dir(seed), filepath.Base(seed), `{"projects":["FIXTURE"],"issues":[{"key":"`+key+`","project":"FIXTURE"}]}`)
				wantError = "issue " + key + " has no"
			case "default polls", "explicit polls":
				seed = filepath.Join(other, "seed.json")
				writeRunRootFixture(t, other, "seed.json", `{"projects":["FIXTURE"],"issues":[{"key":"FIXTURE-1","project":"FIXTURE"}]}`)
				polls := filepath.Join(oracleRoot, "polls-seed.json")
				if tc.noRestart {
					polls = filepath.Join(root, "polls-seed.json")
				}
				if tc.input == "explicit polls" {
					polls = filepath.Join(other, "polls-seed.json")
					args = append(args, "-polls-seed", polls)
				}
				writeRunRootFixture(t, filepath.Dir(polls), filepath.Base(polls), `{"qmap_doc_blocks":["oracle-poll-document"]}`)
				routes := filepath.Join(dir, "polls-routes.txt")
				writeRunRootFixture(t, dir, "polls-routes.txt", "1 browser person GET /api/v1/references/questions?kind=artifact&id={qmap_doc_blocks}\n")
				args = append(args, "-seed", seed, "-event-mix", "comment=1", "-route-mix", routes, "-editors", "1", "-editor-docs", "2")
				seed, wantError = "", "-editor-docs 2 is more than the seed's 1 specs"
			case "explicit replay", "explicit replay selected key", "explicit replay excluded key":
				for _, path := range fixtureRoots {
					writeRunRootFixture(t, path, "replay-inputs/bundle.meta.json", `{"root_decoy":`)
					writeRunRootFixture(t, path, "replay-keys.txt", "ACME-1\n")
				}
				payload := `{"id":"explicit-replay-message","body":"explicit replay body"}`
				if tc.input != "explicit replay" {
					payload = `{"id":"explicit-replay-message","body":17}`
				}
				const text = "# Explicit replay\n"
				inputs := replayRequestBundle(t, text, []int{len(text)}, captureEvent{kind: "message.created", body: payload})
				keysDir := t.TempDir()
				keys := "ACME-1\n"
				if tc.input == "explicit replay excluded key" {
					keys = "EXCLUDED-1\n"
				}
				writeRunRootFixture(t, keysDir, "replay-keys.txt", keys)
				args = append(args, "-source", "replay", "-replay-inputs", inputs, "-replay-keys-file", filepath.Join(keysDir, "replay-keys.txt"),
					"-replay-rate", "1", "-replay-reads", "0", "-replay-roster", "1", "-replay-to", "2s", "-editors", "1", "-editor-docs", "2")
				seed, wantError = "", "-editor-docs 2 is more than the seed's 0 specs"
				if tc.input == "explicit replay selected key" {
					wantError = "event 1 (message.created): json: cannot unmarshal number"
				}
			default:
				t.Fatalf("unknown input fixture %q", tc.input)
			}
			if !tc.noRestart {
				args = append(args, "-restart-at", "1s")
			}
			relativeStack, err := filepath.Rel(cwd[0], rootStack)
			if err != nil {
				t.Fatal(err)
			}
			selections := map[string]string{
				"": "", "root": rootStack, "command": filepath.Join(oracleRoot, "stack.json"), "relative": relativeStack,
				"directory symlink": filepath.Join(rootAlias, "stack.json"), "file symlink": filepath.Join(dir, "selected.json"),
				"other": otherStack, "copy": filepath.Join(dir, "copied.json"), "hardlink": filepath.Join(dir, "hardlink.json"),
				"cwd": "stack.json", "parent": filepath.FromSlash("../stack.json"), "logical parent": filepath.Join(logicalParent, "stack.json"),
				"fixture": filepath.Join(dir, "stack.json"), "absolute symlink parent": parentRoot + string(os.PathSeparator) + "stack.json",
				"relative symlink parent": filepath.FromSlash("through-child/../stack.json"), "raw": commandRoot + string(os.PathSeparator) + "stack.json",
			}
			selected, ok := selections[tc.selected]
			if !ok {
				t.Fatalf("unknown selected-file fixture %q", tc.selected)
			}
			switch tc.selected {
			case "file symlink":
				err = os.Symlink(rootStack, selected)
			case "copy":
				err = os.WriteFile(selected, data, 0o600)
			case "hardlink":
				err = os.Link(rootStack, selected)
			}
			if err != nil {
				t.Fatal(err)
			}
			if selected != "" {
				args = append(args, "-stack", selected)
			}
			env := os.Environ()
			err = runLoad(args)
			switch {
			case tc.refuse:
				if err == nil || !strings.Contains(err.Error(), "-restart-at") || !strings.Contains(err.Error(), "-stack") {
					t.Errorf("restart using %q with command root %q answered %v, want a restart target identity refusal", selected, commandRoot, err)
				}
			case tc.noScript && !tc.noRestart:
				if err == nil || !strings.Contains(err.Error(), "-restart-at restarts the local stack's Dispatch") {
					t.Errorf("restart without its inherited command answered %v, want the local-only refusal", err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), wantError) || tc.input == "" && !strings.Contains(err.Error(), seed) {
					t.Errorf("compatible stack selection answered %v, want %q from %q after preflight (common.sh root %q)", err, wantError, seed, oracleRoot)
				}
				if tc.input == "" && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("missing explicit seed answered %v, want os.ErrNotExist", err)
				}
			}
			if !slices.Equal(os.Environ(), env) {
				t.Error("run changed the inherited environment")
			}
			for _, path := range []string{out, marker} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("preflight created %q: %v", path, err)
				}
			}
		})
	}
}

func commonCommandRoot(t *testing.T, common string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-c", `set -e; source "$1"; resolve_paths; printf '\0%s\0' "$ROOT"`, "loadtest-root-oracle", common)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("common.sh resolve_paths: %v", err)
	}
	framed, ok := strings.CutSuffix(string(out), "\x00")
	if i := strings.LastIndexByte(framed, 0); ok && i >= 0 {
		if root := framed[i+1:]; filepath.IsAbs(root) {
			owned, err := filepath.EvalSymlinks(os.Getenv("LOADTEST_SRC"))
			if err != nil || os.Getenv("LOADTEST_SRC") == "" {
				t.Fatalf("the command-root oracle needs LOADTEST_SRC as the fixture's owned directory: %v", err)
			}
			if rel, err := filepath.Rel(owned, root); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				t.Fatalf("common.sh resolve_paths returned %q, outside the fixture's owned directory %q", root, owned)
			}
			return root
		}
	}
	t.Fatalf("common.sh resolve_paths returned no absolute root frame: %q", out)
	return ""
}

func writeRunRootFixture(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // testRunRootMetadata changes the process environment and working directory with t.Setenv and t.Chdir.
func TestScheduledRunMetadataUsesTheCommandRoot(t *testing.T) {
	testRunRootMetadata(t, true)
}

//nolint:paralleltest // testRunRootMetadata changes the process environment and working directory with t.Setenv and t.Chdir.
func TestNoRestartRunMetadataUsesTheRawRoot(t *testing.T) {
	testRunRootMetadata(t, false)
}

func testRunRootMetadata(t *testing.T, restart bool) {
	t.Helper()
	isolatePG(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(wd, "common.sh")
	dir := t.TempDir()
	physical := filepath.Join(dir, "physical")
	child := filepath.Join(physical, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	logical := filepath.Join(dir, "logical")
	if err := os.Mkdir(logical, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(logical, "cwd")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	t.Setenv("PWD", alias)
	t.Setenv("LOADTEST_ROOT", "..")
	t.Setenv("LOADTEST_SRC", dir)
	t.Setenv("LOADTEST_STACK_SH", filepath.Join(dir, "must-not-run.sh"))
	t.Setenv("LOADTEST_SERVER_CPUS", "0")
	t.Setenv("LOADTEST_SERVER_CPU_COUNT", "1")
	oracleRoot := commonCommandRoot(t, common)
	decoyRoot := filepath.Join(dir, "metadata-root")
	if oracleRoot == physical || oracleRoot == decoyRoot {
		t.Fatalf("metadata fixture roots overlap: command=%q physical=%q metadata=%q", oracleRoot, physical, decoyRoot)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/varz":
			_, _ = w.Write([]byte(`{"server_name":"loadtest-abc"}`))
		case "/api/v2/projects":
			if r.Header.Get("Authorization") != "Bearer agent-secret" {
				http.Error(w, "wrong agent token", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case "/v1/sessions":
			if r.Header.Get("Authorization") != "Bearer listener-secret" {
				http.Error(w, "wrong listener token", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case ssePath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(": fixture\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	stack := testStack()
	stack.Root, stack.PIDs = decoyRoot, stackPIDs{}
	stack.Ports.Postgres, stack.Ports.Dispatch, stack.Ports.Listener, stack.Ports.NATSMonitor = 1, port, port, port
	data, err := json.Marshal(stack)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{physical, oracleRoot, decoyRoot} {
		writeRunRootFixture(t, root, "stack.json", string(data))
		writeRunRootFixture(t, root, "seed.json", `{"projects":["FIXTURE"],"issues":[{"key":"FIXTURE-1","project":"FIXTURE"}]}`)
	}
	writeRunRootFixture(t, physical, "seed.meta.json", `{"fixture":"physical-only-seed"}`)
	writeRunRootFixture(t, physical, "bin/envoy-dispatch.json", `{"dispatch_commit":"physical-only-build","dispatch_binary_sha256":"physical-sha","fixture":"physical-build-record"}`)
	writeRunRootFixture(t, oracleRoot, "seed.meta.json", `{"fixture":"oracle-seed"}`)
	writeRunRootFixture(t, oracleRoot, "bin/envoy-dispatch.json", `{"dispatch_commit":"oracle-build","dispatch_binary_sha256":"oracle-sha","fixture":"oracle-build-record"}`)
	writeRunRootFixture(t, decoyRoot, "seed.meta.json", `{"fixture":"metadata-root-seed"}`)
	writeRunRootFixture(t, decoyRoot, "bin/envoy-dispatch.json", `{"dispatch_commit":"metadata-root-build","dispatch_binary_sha256":"metadata-root-sha","fixture":"metadata-root-build-record"}`)
	out := filepath.Join(dir, "output")
	env := os.Environ()
	args := []string{
		"-events", "0", "-requests", "0", "-sessions", "1", "-event-mix", "comment=1",
		"-duration", "2s", "-out", out, "-box-busy-before", "0",
		"-build-commit", "explicit-build", "-build-dirty",
	}
	if restart {
		args = append(args, "-restart-at", "1s")
	}
	err = runLoad(args)
	if err == nil || !strings.Contains(err.Error(), "refused before the window: Dispatch runs with GOMAXPROCS") {
		t.Fatalf("run (restart=%t) answered %v, want the GOMAXPROCS refusal after recording metadata", restart, err)
	}
	data, err = os.ReadFile(filepath.Join(out, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta metaFile
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	var seedMeta, buildMeta map[string]string
	if err := json.Unmarshal(meta.SeedMeta, &seedMeta); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(meta.DispatchBuild, &buildMeta); err != nil {
		t.Fatal(err)
	}
	wantSeed, wantCommit, wantSHA, wantRecord := "oracle-seed", "oracle-build", "oracle-sha", "oracle-build-record"
	if !restart {
		wantSeed, wantCommit, wantSHA, wantRecord = "physical-only-seed", "physical-only-build", "physical-sha", "physical-build-record"
	}
	if seedMeta["fixture"] != wantSeed {
		t.Errorf("run (restart=%t) read seed metadata %q, want %q: %s", restart, seedMeta["fixture"], wantSeed, data)
	}
	if meta.DispatchCommit != wantCommit || meta.DispatchBinarySHA256 != wantSHA || buildMeta["fixture"] != wantRecord {
		t.Errorf("run (restart=%t) read build metadata from another root, want commit=%q sha=%q fixture=%q: %s", restart, wantCommit, wantSHA, wantRecord, data)
	}
	if meta.BuildCommit != "explicit-build" || !meta.BuildDirty {
		t.Errorf("explicit build flags changed precedence: build_commit=%q build_dirty=%t", meta.BuildCommit, meta.BuildDirty)
	}
	if !slices.Equal(os.Environ(), env) {
		t.Error("run changed the inherited environment")
	}
}

func TestPrepareReplayMetadataUsesTheCommandRoot(t *testing.T) {
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		if os.Getenv("LOADTEST_PG_TESTS") == "required" {
			t.Fatal("LEGION_TEST_PG_DSN is empty in the required Postgres target")
		}
		t.Skip("LEGION_TEST_PG_DSN is not set")
	}
	isolatePG(t)
	dsn := testdb.DatabaseOn(t, server, "", "loadtest_replay_root")
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open the replay metadata fixture database")
	}
	defer pool.Close()
	if _, err := pool.Exec(t.Context(), replayIDsDDL); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(wd, "common.sh")
	dir := t.TempDir()
	physical, logical := filepath.Join(dir, "physical"), filepath.Join(dir, "logical")
	child := filepath.Join(physical, "child")
	for _, path := range []string{child, logical} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(logical, "cwd")
	if err := os.Symlink(child, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	t.Setenv("PWD", alias)
	t.Setenv("LOADTEST_ROOT", "..")
	t.Setenv("LOADTEST_SRC", dir)
	t.Setenv("LOADTEST_GOMAXPROCS", "3")
	oracleRoot := commonCommandRoot(t, common)
	writeRunRootFixture(t, physical, "replay/last-reset.json", `{"seed_dump_sha256":"physical-dump","checksum":{"md5":"physical-checksum"}}`)
	writeRunRootFixture(t, physical, "bin/envoy-dispatch.json", `{"dispatch_commit":"physical-replay-build"}`)
	writeRunRootFixture(t, oracleRoot, "replay/last-reset.json", `{"seed_dump_sha256":"oracle-dump","checksum":{"md5":"oracle-checksum"}}`)
	writeRunRootFixture(t, oracleRoot, "bin/envoy-dispatch.json", `{"dispatch_commit":"oracle-replay-build"}`)
	env := os.Environ()
	commandRoot, err := resolveCommandRoot()
	if err != nil {
		t.Fatal(err)
	}
	st := &step{
		cfg: runConfig{
			commandRoot: commandRoot, ep: endpoints{pg: dsn},
			replay: &replaySetup{plan: &replayPlan{}, inputs: replayInputs{RateFactor: 0.25}},
		},
		lg: log.New(io.Discard, "", 0),
	}
	if err := st.prepareReplay(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	meta := st.replay.meta
	var reset struct {
		Checksum map[string]string `json:"checksum"`
	}
	if err := json.Unmarshal(meta.LastReset, &reset); err != nil {
		t.Fatal(err)
	}
	if meta.Inputs.SeedDumpSHA256 != "oracle-dump" || meta.Inputs.DispatchCommit != "oracle-replay-build" || reset.Checksum["md5"] != "oracle-checksum" {
		t.Errorf("prepareReplay read another root's metadata: inputs=%+v last_reset=%s", meta.Inputs, meta.LastReset)
	}
	if meta.Inputs.RateFactor != 0.25 || meta.Inputs.GOMAXPROCS != 3 {
		t.Errorf("prepareReplay changed configured replay inputs: %+v", meta.Inputs)
	}
	if !slices.Equal(os.Environ(), env) {
		t.Error("replay preparation changed the inherited environment")
	}
}

func TestAForeignRunsMetaHoldsNoTokenOrPassword(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	isolatePG(t)
	const agent, listener, password, natsToken = "agent-token-7f3a", "listener-token-9c1e", "url-password-51d2", "nats-token-4b2e"
	agentFile, listenerFile := credentialFileAt(t, "dispatch-token", agent+"\n"), credentialFileAt(t, "listener-token", listener+"\n")
	pg, pgRecorded := "postgres://127.0.0.1:1/dispatch?sslmode=disable", "postgres://127.0.0.1:1/dispatch"
	foreignPG := func(pg string) []string {
		return []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-pg", pg}
	}
	recordedPG := func(pg string) []string {
		return []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-pg=" + pg, "-token-file=" + agentFile}
	}
	for _, c := range []struct {
		args, want []string
		secrets    []string
	}{
		{
			args: []string{"-allow-foreign", "-token-file", agentFile, "--listener-token-file=" + listenerFile, "-name", "-token", "-pg", pg},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-name=-token", "-pg=" + pgRecorded, "-token-file=" + agentFile},
		},
		{
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-url", "http://agent:" + password + "@127.0.0.1:1", "-listener", "http://agent:" + password + "@127.0.0.1:2",
				"-nats", "nats://loadgen:" + password + "@127.0.0.1:3", "-nats-mon", "http://monitor:" + password + "@127.0.0.1:4",
				"-pprof", "http://pprof:" + password + "@127.0.0.1:5",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1/dispatch?sslmode=disable&password=" + password,
			},
			want: []string{
				"-allow-foreign=true", "-listener=http://127.0.0.1:2", "-listener-token-file=" + listenerFile,
				"-nats=nats://127.0.0.1:3", "-nats-mon=http://127.0.0.1:4", "-pg=" + pgRecorded,
				"-pprof=http://127.0.0.1:5", "-token-file=" + agentFile, "-url=http://127.0.0.1:1",
			},
		},
		{
			args: []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-nats", "nats://" + natsToken + "@127.0.0.1:3"},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3", "-token-file=" + agentFile},
		},
		{
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-nats", "nats://" + natsToken + "@127.0.0.1:3,nats://loadgen:" + password + "@127.0.0.1:6",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1,127.0.0.1:2/dispatch?sslmode=disable",
			},
			want: []string{
				"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3,nats://127.0.0.1:6",
				"-pg=postgres://127.0.0.1:1,127.0.0.1:2/dispatch", "-token-file=" + agentFile,
			},
		},
		{
			args:    foreignPG("postgres://u:58302917406,zx-9k@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"58302917406", "zx-9k"},
		},
		{
			args:    foreignPG("postgres://h/db?password=Qx7-vv,wk3-tt"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"Qx7-vv", "wk3-tt"},
		},
		{
			args:    foreignPG("postgres://u:zq7-vk3:63019458277,mn5-jd@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"zq7-vk3", "63019458277", "mn5-jd"},
		},
		{
			args:    foreignPG("postgres://u:#hush-6rw3@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"hush-6rw3"},
		},
		{
			args:    foreignPG("postgres://postgres:?Hunter2-vq8z@h:5432/dispatch"),
			want:    recordedPG("postgres://h:5432/dispatch"),
			secrets: []string{"Hunter2-vq8z"},
		},
		{
			args:    foreignPG("postgres://u:74120596338#vr4-mq7@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"74120596338", "vr4-mq7"},
		},
		{
			args:    foreignPG("postgres://h/db?sslmode=disable&password=ws4-kd9;jt6-pb"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"ws4-kd9", "jt6-pb"},
		},
		{
			args:    foreignPG("postgres://h/db?password=rn2-hq5#tb8-xw"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"rn2-hq5", "tb8-xw"},
		},
		{
			args:    foreignPG("postgres://h/db?sslpassword=keypass-m4vq"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"keypass-m4vq"},
		},
	} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		var ef endpointFlags
		ef.register(fs)
		name := fs.String("name", "", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if ef.tokenFile != agentFile || ef.listenerTokenFile != listenerFile || !ef.allowForeign {
			t.Fatalf("%q parsed to token file %q, listener token file %q: the test does not pass the tokens", c.args, ef.tokenFile, ef.listenerTokenFile)
		}
		var logged logtest.Buffer
		cfg := runConfig{
			name: *name, allowForeign: true, boxBusyBefore: 0, args: recordedArgs(fs),
			ep: endpoints{pg: ef.pg, token: agent, listenerToken: listener, pids: map[string]int{}},
		}
		meta, err := json.Marshal(collectMeta(context.Background(), cfg, log.New(&logged, "", 0)))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range append([]string{agent, listener, password, natsToken}, c.secrets...) {
			if strings.Contains(string(meta), secret) || strings.Contains(logged.String(), secret) {
				t.Errorf("%q: meta.json or the log holds %q, a token or a password:\n%s\n%s", c.args, secret, meta, logged.String())
				break
			}
		}
		if !slices.Equal(cfg.args, c.want) {
			t.Errorf("%q recorded as %q, want %q", c.args, cfg.args, c.want)
		}
	}
}

func TestMetaRecordsTheLoopListenersWithoutCredentials(t *testing.T) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.String("loop-listeners", "", "")
	if err := fs.Parse([]string{"-loop-listeners", "http://agent:listener-password-4f1c@127.0.0.1:1, http://127.0.0.1:2"}); err != nil {
		t.Fatal(err)
	}
	got := recordedArgs(fs)
	want := []string{"-loop-listeners=http://127.0.0.1:1,http://127.0.0.1:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("recorded %q, want %q", got, want)
	}
}

func TestRunLoadChecksStepNameBeforeLoadingInputs(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	tokenFile := credentialFileAt(t, "token", "fixture-token\n")
	for _, source := range []string{sourceRequests, sourceReplay} {
		for _, explicit := range []bool{false, true} {
			for _, tc := range []struct {
				name, step, sequence string
				accepted             bool
			}{
				{"boundary", strings.Repeat("s", 184), "", true},
				{"one byte over", strings.Repeat("s", 185), "", false},
				{"reference seq7 clipped at 259 bytes", strings.Repeat("s", 214), "", false},
				{"conditional seq10000 clipped at 257 bytes", strings.Repeat("s", 200), "", false},
				{"conditional seq10 becomes validated", strings.Repeat("s", 214), "10", false},
				{"conditional seq1000 becomes validated", strings.Repeat("s", 212), "1000", false},
				{"space", "two words", "", false},
				{"non-ASCII", "café", "", false},
			} {
				t.Run(fmt.Sprintf("%s/explicit=%t/%s", source, explicit, tc.name), func(t *testing.T) {
					if tc.sequence != "" {
						agent := "loadgen/1 " + tc.step + " " + tc.sequence + " " + conditionalUnvalidatedAgent
						clipped := accesslog.ClipShown(agent)
						_, _, tag, ok := requestAgentParts(clipped)
						if len(agent) != 268 || len(clipped) != 256 || !ok || tag != conditionalAgent {
							t.Fatalf("collision fixture: %d-byte agent clipped to %q, parsed tag %q valid %t", len(agent), clipped, tag, ok)
						}
					}
					dir := t.TempDir()
					out := filepath.Join(dir, tc.step)
					args := []string{"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1",
						"-nats", "nats://127.0.0.1:1", "-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1",
						"-pg", "postgres://postgres@127.0.0.1:1/dispatch", "-token-file", tokenFile, "-listener-token-file", tokenFile,
						"-events", "0", "-requests", "0", "-source", source, "-out", out}
					if explicit {
						out = filepath.Join(dir, "step")
						args = append(args, "-name", tc.step, "-out", out)
					}
					missing := filepath.Join(dir, "absent-copy.json")
					if source == sourceRequests {
						args = append(args, "-sessions", "1")
					}
					args = append(args, "-copy-meta", missing)
					err := runLoad(args)
					if tc.accepted {
						if err == nil || !strings.Contains(err.Error(), missing) {
							t.Fatalf("boundary name did not reach input loading: %v", err)
						}
					} else if err == nil || !strings.Contains(err.Error(), "-name") || !strings.Contains(err.Error(), "184") {
						t.Fatalf("invalid step name: %v, want a -name refusal with the size bound", err)
					}
					if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("launch created its output before refusing: %v", err)
					}
				})
			}
		}
	}
}

const (
	ungroupedReads    = "1 cli agent GET /api/v2/projects"
	equalGroupReads   = "1 loop agent GET /api/v2/projects group=1\n1 loop agent GET /api/v2/issues/{key} group=2"
	unequalGroupReads = "2 loop agent GET /api/v2/issues/{key}/comments\n2 loop agent GET /api/v2/projects group=1\n6 loop agent GET /api/v2/issues/{key} group=2"
	sharedGroupReads  = "2 loop agent GET /api/v2/issues/{key}/comments\n4 loop agent GET /api/v2/projects group=1\n4 loop agent GET /api/v2/issues/{key} group=2"
)

func tenMinuteReadStep(t *testing.T, baselinePerS float64, factors, loopReads string) *step {
	t.Helper()
	sched, err := parseSchedule(factors)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := parseRouteMix("baseline", ungroupedReads)
	if err != nil {
		t.Fatal(err)
	}
	loop, err := parseRouteMix("loop", loopReads)
	if err != nil {
		t.Fatal(err)
	}
	st := newStep(runConfig{bothSeeds: true, sessions: 1, requests: baselinePerS + 50, baselineRequests: baselinePerS,
		warmup: 2 * time.Minute, groupWarmup: 2 * time.Minute, duration: 10 * time.Minute, schedule: sched,
		baselineRoutes: baseline, routes: loop, loop: eventTestSeed(t)}, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	for _, p := range st.pops {
		p.reqs = &requestLoad{}
	}
	return st
}

func TestRequestTargetCountsOnlyTheRateOfJudgedSpans(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		baselinePerS          float64
		factors, loopReads    string
		baseline, loop, total float64
	}{
		{"no group, constant rate", 100, "", ungroupedReads, 100, 50, 150},
		{"no group, changing rate", 100, "1x:4m,0.1x:2m,1x:4m", ungroupedReads, 82, 41, 123},
		{"groups, constant rate", 100, "", sharedGroupReads, 80, 24, 104},
		{"groups, idle baseline", 0, "", sharedGroupReads, 0, 24, 24},
		{"groups, low rate inside the excluded warm-up", 100, "1x:4m,0.1x:2m,1x:4m", equalGroupReads, 80, 20, 100},
		{"groups, high rate inside the excluded warm-up", 100, "1x:4m,3x:2m,1x:4m", equalGroupReads, 80, 20, 100},
		{"groups, low rate in the judged spans", 100, "0.1x:4m,1x:2m,0.1x:4m", equalGroupReads, 8, 2, 10},
		{"groups, rate change inside a judged span", 100, "1x:2m,2x:8m", unequalGroupReads, 140, 44, 184},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := tenMinuteReadStep(t, tc.baselinePerS, tc.factors, tc.loopReads)
			if got := st.requestTarget(); math.Abs(got-tc.total) > 1e-9 {
				t.Errorf("the step's target is %g requests/s, want %g", got, tc.total)
			}
			want := map[string]float64{populationBaseline: tc.baseline, populationLoop: tc.loop}
			for _, p := range st.populationSummaries(nil, nil, nil, nil, 600) {
				if got := p.Requests.TargetPerS; math.Abs(got-want[p.Name]) > 1e-9 {
					t.Errorf("the %s population's target is %g requests/s, want %g", p.Name, got, want[p.Name])
				}
			}
		})
	}
}

func TestAStepShortOfItsJudgedTargetIsBelowTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		baseline, loop int
		below          bool
	}{
		{"90 of 100 requests/s", 72, 18, true},
		{"100 of 100 requests/s", 80, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := tenMinuteReadStep(t, 100, "1x:4m,0.1x:2m,1x:4m", equalGroupReads)
			for i, perS := range []int{tc.baseline, tc.loop} {
				st.pops[i].rs = slices.Repeat([]reqRec{{route: "GET /api/v2/projects", status: 200}}, perS*600)
			}
			step := summarizeRequests(slices.Concat(st.pops[0].rs, st.pops[1].rs), 0, nil, st.requestTarget(), 600)
			if step.BelowTarget != tc.below {
				t.Errorf("the step sent %g of %g requests/s and reports below_target %t, want %t", step.SentPerS, step.TargetPerS, step.BelowTarget, tc.below)
			}
			for _, p := range st.populationSummaries(nil, nil, nil, nil, 600) {
				if q := p.Requests; q.BelowTarget != tc.below {
					t.Errorf("the %s population sent %g of %g requests/s and reports below_target %t, want %t", p.Name, q.SentPerS, q.TargetPerS, q.BelowTarget, tc.below)
				}
			}
		})
	}
}
