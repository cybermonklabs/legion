package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// Of a run that nobody records nothing is kept. It only shows how its tests end. So it takes the binary that go test builds, in which
// nothing marks what a test ran, and that build begins together with the analysis: a test that has to run waits for both.

// notRecorded is why no result of such a run is kept. The engine then does not count it as one of the last runs of a test either, so an
// earlier recorded result holds again once an edit is taken back.
const notRecorded = "nobody recorded it"

// begun is the build of a test binary that began before the analysis of it did.
type begun struct {
	at    time.Time
	taken atomic.Bool
	ended chan struct{}
	// These are there once it has ended.
	binary string
	err    error
	leave  func()
	// over gives its place to another one.
	over func()
}

// begin begins to build the binary of this name. It gives nil where as many as are built at once wait for their tests already: a run of
// many packages has no room for all of their binaries.
func (p *plugin) begin(ctx context.Context, name, path string) *begun {
	select {
	case p.early <- struct{}{}:
	default:
		return nil
	}
	one := &begun{at: time.Now(), ended: make(chan struct{}), leave: func() {}, over: func() { <-p.early }}
	p.mu.Lock()
	p.begun = append(p.begun, one)
	p.mu.Unlock()
	go func() {
		defer close(one.ended)
		var at home
		if at, one.leave, one.err = claim([]string{"plain", name}); one.err != nil {
			one.leave = func() {}
			return
		}
		if one.err = os.Mkdir(string(at), 0o755); one.err != nil {
			return
		}
		one.err = p.inPlace(func() (err error) {
			one.binary, err = compile(ctx, p.root, path, filepath.Join(string(at), "binary"), nil, p.flags.args()...)
			return err
		})
	}()
	return one
}

// take waits for the build and moves its binary into this directory. Only the first one gets it.
func (one *begun) take(work string) (binary string, ok bool) {
	if one == nil || one.taken.Swap(true) {
		return "", false
	}
	<-one.ended
	defer one.over()
	defer one.leave()
	if one.err != nil {
		return "", false
	}
	binary = filepath.Join(work, filepath.Base(one.binary))
	return binary, os.Rename(one.binary, binary) == nil
}

// plain gives the binary of b as go test builds it, in this directory.
func (p *plugin) plain(ctx context.Context, b *analysed, work string) (string, error) {
	in := filepath.Join(work, "binary")
	env, err := b.compiler.apart(b.settings)
	if err != nil {
		return "", err
	}
	// The build can have read a file before an edit, and the analysis the same one after it.
	if one := b.begun; one != nil && env == nil && b.isOlderThan(one.at) {
		if err := os.Mkdir(in, 0o755); err != nil {
			return "", err
		}
		if binary, ok := one.take(in); ok {
			return binary, nil
		}
		if err := os.Remove(in); err != nil {
			return "", err
		}
	}
	var binary string
	err = p.inPlace(func() (err error) {
		binary, err = compile(ctx, p.root, b.Path, in, env, p.flags.args()...)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("the test binary of %s does not build: %w", b.Path, err)
	}
	return binary, nil
}

// inPlace builds something once there is a place for one more build.
func (p *plugin) inPlace(build func() error) error {
	p.building <- struct{}{}
	err := build()
	<-p.building
	p.filled.Do(func() {
		for range cap(p.building) - builders {
			<-p.building
		}
	})
	return err
}

// leaveBegun takes away what was built and not taken.
func (p *plugin) leaveBegun() {
	for _, one := range p.begun {
		if !one.taken.Swap(true) {
			<-one.ended
			one.leave()
		}
	}
}
