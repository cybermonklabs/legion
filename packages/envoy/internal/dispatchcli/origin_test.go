package dispatchcli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type processClock struct{ bounds []time.Duration }

func (c *processClock) Now() time.Time { return time.Time{} }
func (c *processClock) After(d time.Duration) <-chan time.Time {
	c.bounds = append(c.bounds, d)
	return make(chan time.Time)
}

func TestTmuxDisplayUsesOneSocketAndDeadline(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	clock := &processClock{}
	frame := &runtimeFrame{clock: clock}
	stdout, err := frame.tmuxDisplay(t.Context(), dir, "/tmp/example-tmux", "%4")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-u", "-S", "/tmp/example-tmux", "display-message", "-p", "-t", "%4", "#S:#I.#P #{pane_id}"}
	if args := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n"); !reflect.DeepEqual(args, want) {
		t.Errorf("tmux arguments = %v, want %v", args, want)
	}
	if !reflect.DeepEqual(clock.bounds, []time.Duration{time.Second}) {
		t.Errorf("tmux bounds = %v, want one second", clock.bounds)
	}
}

func TestCwdRepoPrefersJujutsuRemote(t *testing.T) {
	dir := t.TempDir()
	for name, output := range map[string]string{
		"jj":  "upstream https://github.com/elsewhere/copy.git\norigin git@github.com:Example/Work.git\n",
		"git": "https://github.com/other/fallback.git\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf '%s' '"+output+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	clock := &processClock{}
	x := &commandExec{runtimeFrame: &runtimeFrame{clock: clock}}
	if repo, ok := x.CwdRepo(t.Context()); !ok || repo != "example/work" {
		t.Errorf("Working directory repo = %q, %t", repo, ok)
	}
	if err := os.Remove(filepath.Join(dir, "jj")); err != nil {
		t.Fatal(err)
	}
	if repo, ok := x.CwdRepo(t.Context()); !ok || repo != "other/fallback" {
		t.Errorf("Fallback repo = %q, %t", repo, ok)
	}
	if !reflect.DeepEqual(clock.bounds, []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second}) {
		t.Errorf("Repository lookup bounds = %v", clock.bounds)
	}
}
