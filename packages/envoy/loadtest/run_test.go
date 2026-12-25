package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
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

func TestRunRestartTargetsTheCommandRootsStack(t *testing.T) {
	isolatePG(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		root             string
		selected         string
		redirectMetadata bool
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			root, other := filepath.Join(dir, "root"), filepath.Join(dir, "other")
			for _, path := range []string{root, other} {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			stack := testStack()
			stack.Root = root
			data, err := json.Marshal(stack)
			if err != nil {
				t.Fatal(err)
			}
			rootStack, otherStack := filepath.Join(root, "stack.json"), filepath.Join(other, "stack.json")
			if err := os.WriteFile(otherStack, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.redirectMetadata {
				if err := os.Symlink(otherStack, rootStack); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(rootStack, data, 0o600); err != nil {
				t.Fatal(err)
			}
			rootAlias := filepath.Join(dir, "root-alias")
			if err := os.Symlink(root, rootAlias); err != nil {
				t.Fatal(err)
			}
			commandRoot := root
			switch tc.root {
			case "relative":
				commandRoot, err = filepath.Rel(wd, root)
				if err != nil {
					t.Fatal(err)
				}
			case "symlink":
				commandRoot = rootAlias
			case "missing":
				commandRoot = filepath.Join(dir, "missing-root")
			}
			t.Setenv("LOADTEST_ROOT", commandRoot)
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
			args := []string{
				"-events", "0", "-requests", "0", "-sessions", "1",
				"-duration", "2s", "-out", out, "-seed", seed,
			}
			if !tc.noRestart {
				args = append(args, "-restart-at", "1s")
			}
			selected := ""
			switch tc.selected {
			case "root":
				selected = rootStack
			case "relative":
				selected, err = filepath.Rel(wd, rootStack)
				if err != nil {
					t.Fatal(err)
				}
			case "directory symlink":
				selected = filepath.Join(rootAlias, "stack.json")
			case "file symlink":
				selected = filepath.Join(dir, "selected.json")
				if err := os.Symlink(rootStack, selected); err != nil {
					t.Fatal(err)
				}
			case "other":
				selected = otherStack
			case "copy":
				selected = filepath.Join(dir, "copied.json")
				if err := os.WriteFile(selected, data, 0o600); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				selected = filepath.Join(dir, "hardlink.json")
				if err := os.Link(rootStack, selected); err != nil {
					t.Fatal(err)
				}
			}
			if selected != "" {
				args = append(args, "-stack", selected)
			}
			err = runLoad(args)
			switch {
			case tc.refuse:
				if err == nil || !strings.Contains(err.Error(), "-restart-at") || !strings.Contains(err.Error(), "-stack") {
					t.Errorf("restart using %q with LOADTEST_ROOT=%q answered %v, want a restart target identity refusal", selected, commandRoot, err)
				}
			case tc.noScript && !tc.noRestart:
				if err == nil || !strings.Contains(err.Error(), "-restart-at restarts the local stack's Dispatch") {
					t.Errorf("restart without its inherited command answered %v, want the local-only refusal", err)
				}
			default:
				if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "read seed:") || !strings.Contains(err.Error(), seed) {
					t.Errorf("compatible stack selection answered %v, want the missing seed %q after preflight", err, seed)
				}
			}
			if got := os.Getenv("LOADTEST_ROOT"); got != commandRoot {
				t.Errorf("run changed LOADTEST_ROOT to %q, want %q", got, commandRoot)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("preflight created output %q: %v", out, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("preflight reached the restart command: %v", err)
			}
		})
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
