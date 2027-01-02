package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// unitUntested is the unit of all packages that have no tests. go test compiles them, and is red where one does not compile. Most of them are in a test
// program too, and then that program says so, but nobody imports a command.
const unitUntested = "packages without tests"

// runUntested compiles the packages without tests, and says what they are made of. The compiler keeps what it made, so after an edit it makes only what
// that changed.
func (p *plugin) runUntested(ctx context.Context, w work, r *ran) error {
	p.builds <- struct{}{}
	defer func() { <-p.builds }()
	began := time.Now()
	o := p.options.analysis("")
	settings, err := p.settle(ctx, &o)
	if err != nil {
		return err
	}
	source, err := analysis.Compiled(ctx, p.root, w.packages, o)
	if err != nil {
		return err
	}
	args := slices.Concat([]string{"test", "-vet=off", "-buildvcs=false", "-run=^$"}, p.options.args(), w.packages)
	if _, err := commandWith(ctx, []string{workspace(settings)}, p.root, "go", args...); err != nil {
		return errors.New(notCompiled(err.Error()))
	}
	r.Asked, r.Complete = p.restsWith(ctx, source, settings, began)
	r.Asked = append(r.Asked, fact{own(kindMembers, r.Unit), membersOf(w)})
	if why := changedSince(source, began); why != "" {
		r.Complete = why
	}
	fmt.Fprintf(os.Stderr, "gotests: compiled %d packages without tests in %.1f s\n", len(w.packages), time.Since(began).Seconds())
	return nil
}

// notCompiled puts the packages that go test calls red before what it said.
func notCompiled(said string) string {
	var bad []string
	for line := range strings.Lines(said) {
		if rest, ok := strings.CutPrefix(line, "FAIL\t"); ok {
			name, _, _ := strings.Cut(strings.TrimSpace(rest), " ")
			bad = append(bad, name)
		}
	}
	if len(bad) == 0 {
		return said
	}
	return strings.Join(bad, ", ") + ": not compiled\n" + said
}
