package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// A process that failed keeps nothing. So a test that fails in every run, as for want of a program that this machine lacks, would make its
// neighbours run each time. One that failed in two runs after each other gets a process of its own, and the others are kept without it. Once it
// passes there, it has to pass in one process with them too before it counts as passed: else a test that fails only because of what another
// one left would look healed. Those that run alone as well are in that process, because two tests can each fail only because of the other.
// From the next run on it shares the process of the others again.

// failsAlone is how many runs after each other a test has to fail for that. After one failure somebody mostly repairs something, and then
// everything would run once more for the parting and once more for the return.
const failsAlone = 2

// fails are how often each test of a program failed in the last runs: before this plug-in began, by which the list goes, and by now.
type fails struct{ before, now map[string]int }

func (p *plugin) failsFile(name string) string { return filepath.Join(p.notes(name), "fails.json") }

// failed gives the fails of a program. Where nobody can read them, no test is parted from the others, which costs time alone.
func (p *plugin) failed(name string) *fails {
	p.failing.Lock()
	defer p.failing.Unlock()
	known, ok := p.fails[name]
	if !ok {
		known = &fails{before: map[string]int{}}
		data, err := os.ReadFile(p.failsFile(name))
		if err == nil {
			err = json.Unmarshal(data, &known.before)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "gotests: which tests of %s failed before is not known: %v\n", name, err)
			known.before = map[string]int{}
		}
		known.now = maps.Clone(known.before)
		p.fails[name] = known
	}
	return known
}

// part divides the tests of one process into those that share it and those that get one of their own.
func (p *plugin) part(name string, tests []string) (together, alone []string) {
	if len(tests) == 1 {
		return tests, nil
	}
	before := p.failed(name).before
	for _, test := range tests {
		if before[test] >= failsAlone {
			alone = append(alone, test)
		} else {
			together = append(together, test)
		}
	}
	return together, alone
}

// noteFails counts for the next run which tests failed in this one, and forgets those that passed and those that are no more.
func (p *plugin) noteFails(of listed, passed, failed []string) {
	known := p.failed(of.Name)
	p.failing.Lock()
	defer p.failing.Unlock()
	now := map[string]int{}
	maps.Copy(now, known.now)
	for _, test := range passed {
		delete(now, test)
	}
	for _, test := range failed {
		now[test] = min(now[test]+1, failsAlone)
	}
	maps.DeleteFunc(now, func(test string, _ int) bool { return !slices.Contains(of.Tests, test) })
	if maps.Equal(now, known.now) {
		return
	}
	known.now = now
	data, err := json.Marshal(now)
	if err == nil {
		err = errors.Join(os.MkdirAll(p.notes(of.Name), 0o755), replace(p.failsFile(of.Name), data))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "gotests: the next run does not know which tests of %s failed in this one: %v\n", of.Name, err)
	}
}

// runTests runs the tests of a unit and says what they used.
func (p *plugin) runTests(ctx context.Context, w work, r *ran) error {
	if len(w.beside) == 0 {
		passed, failed, err := p.process(ctx, w, w.tests, r)
		p.noteFails(w.of, passed, failed)
		return err
	}
	// The record is that of the last process, in which the test ran too.
	test, alone, whole := w.tests[0], *r, *r
	if _, failed, err := p.process(ctx, w, w.tests, &alone); err != nil {
		p.noteFails(w.of, nil, failed)
		return err
	}
	isApart := func(other string) bool { return other != test && slices.Contains(w.apart, other) }
	passed, failed, err := p.process(ctx, w, w.beside, &whole)
	if err == nil {
		*r = whole
	} else if slices.Contains(passed, test) && !slices.ContainsFunc(failed, func(other string) bool { return !isApart(other) }) {
		// It passes beside those that still fail, and each of them says so itself. A process in which a test failed leaves no record.
		_, _, err = p.process(ctx, w, slices.DeleteFunc(slices.Clone(w.beside), isApart), r)
	}
	if err != nil {
		return fmt.Errorf("%s passes alone, and not in one process with its neighbours: %w", test, err)
	}
	p.noteFails(w.of, w.tests, nil)
	return nil
}
