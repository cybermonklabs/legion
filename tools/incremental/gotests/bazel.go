package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/steps"
)

// target is the Bazel target whose result the processes of a package stand for. They then rest also on how Bazel builds and starts it, which
// Bazel says itself (package steps). An edit of a build file that changes nothing there starts nothing.
type target struct {
	label string
	ask   func() (*steps.Answer, error)
}

// targetFlag reads <package>=<label>.
func (p *plugin) targetFlag(text string) error {
	of, label, ok := strings.Cut(text, "=")
	if !ok || !strings.HasPrefix(label, "//") {
		return errors.New("it names no target such as //app/bus:bus_test")
	}
	p.targets[of] = target{label: label}
	return nil
}

// askBazel starts a question to Bazel for each target. It takes seconds, and one Bazel answers them one after the other.
func (p *plugin) askBazel(ctx context.Context, flags []string, runner *regexp.Regexp) {
	var one sync.Mutex
	for of, t := range p.targets {
		t.ask = sync.OnceValues(func() (*steps.Answer, error) {
			one.Lock()
			defer one.Unlock()
			began := time.Now()
			a, err := steps.Ask(ctx, p.root, t.label, steps.Options{Command: []string{"bazel"}, Flags: flags, Keep: filepath.Join(p.keep, "made"), Runner: runner})
			if err != nil {
				return nil, err
			}
			if a.Doubt != "" {
				fmt.Fprintf(os.Stderr, "gotests: an edit of what makes a file for %s counts, whatever it does to the file: %s\n", t.label, a.Doubt)
			}
			fmt.Fprintf(os.Stderr, "gotests: Bazel listed %d steps for %s in %.1f s, and %d more that compile its tests\n", len(a.Lines), t.label, time.Since(began).Seconds(), a.Code)
			if err := p.sayNew(t.label, a.Lines); err != nil {
				fmt.Fprintln(os.Stderr, "gotests:", err)
			}
			return a, nil
		})
		p.targets[of] = t
		go func() { _, _ = t.ask() }()
	}
}

// sayNew says which steps of a target were not there at the last run in this directory, for somebody who asks why its tests run.
func (p *plugin) sayNew(label string, lines []string) error {
	at := filepath.Join(p.keep, "steps", digest(label)[:16])
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		return err
	}
	was, err := os.ReadFile(at)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		old := strings.Split(string(was), "\n")
		for _, line := range lines {
			if !slices.Contains(old, line) {
				fmt.Fprintf(os.Stderr, "gotests: %s has another step: %s\n", label, line)
			}
		}
	}
	return replace(at, []byte(strings.Join(lines, "\n")))
}

// bazelSays answers how Bazel makes and starts a target, or what the files of its tests hold.
func (p *plugin) bazelSays(kind, label string) any {
	for _, t := range p.targets {
		if t.label != label {
			continue
		}
		a, err := t.ask()
		if err != nil {
			return full{Answer: "nobody knows: " + err.Error(), Complete: "Bazel gives no list of its steps"}
		}
		if kind == kindData {
			return a.Data
		}
		return a.Steps
	}
	return false
}
