package logtest

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type Buffer struct {
	mu      sync.Mutex
	written strings.Builder
	partial []byte
	lines   testwait.Stream[string]
	changed chan struct{}
	observers []func(line string)
}

func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rest := p
	for {
		line, after, complete := bytes.Cut(rest, []byte{'\n'})
		b.partial = append(b.partial, line...)
		if !complete {
			break
		}
		completed := string(b.partial)
		b.lines.Add(completed)
		for _, observe := range b.observers {
			observe(completed)
		}
		b.partial, rest = b.partial[:0], after
	}
	n, err := b.written.Write(p)
	b.notify()
	return n, err
}

func (b *Buffer) Stream() *testwait.Stream[string] {
	return &b.lines
}

func (b *Buffer) Observe(observe func(line string)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for line := range strings.Lines(b.written.String()) {
		if complete, ok := strings.CutSuffix(line, "\n"); ok {
			observe(complete)
		}
	}
	b.observers = append(b.observers, observe)
}

func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.written.String()
}

func (b *Buffer) Snapshot() (string, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.written.String(), b.changed
}

func (b *Buffer) Notify() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notify()
}

func (b *Buffer) notify() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.written.Len()
}

func (b *Buffer) Lines(substring string) string {
	var matched strings.Builder
	for line := range strings.Lines(b.String()) {
		if strings.Contains(line, substring) {
			matched.WriteString(line)
		}
	}
	return matched.String()
}

func AwaitLogged(t testing.TB, logs *Buffer, what string, wants ...string) {
	t.Helper()
	testwait.Until(t, what, func() (lacked, bool) {
		logged := logs.String()
		for _, want := range wants {
			if !strings.Contains(logged, want) {
				return lacked{want: want, logged: logged}, false
			}
		}
		return lacked{}, true
	})
}

type lacked struct {
	want, logged string
}

func (l lacked) String() string {
	return fmt.Sprintf("no %q in the log %q", l.want, l.logged)
}
