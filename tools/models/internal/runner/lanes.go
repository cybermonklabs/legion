package runner

import (
	"fmt"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/report"
)

type lanes struct {
	mu     sync.Mutex
	parent *session
	order  []*lane
	head   int
}

type lane struct {
	all     *lanes
	pending []func(*session)
	done    bool
}

func (l *lanes) add() *lane {
	ln := &lane{all: l}
	l.order = append(l.order, ln)
	return ln
}

func (ln *lane) write(entry func(*session)) {
	l := ln.all
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.order[l.head] == ln {
		entry(l.parent)
		return
	}
	ln.pending = append(ln.pending, entry)
}

func (ln *lane) finish() {
	l := ln.all
	l.mu.Lock()
	defer l.mu.Unlock()
	ln.done = true
	for l.head < len(l.order) && l.order[l.head].done {
		l.head++
		if l.head < len(l.order) {
			next := l.order[l.head]
			for _, entry := range next.pending {
				entry(l.parent)
			}
			next.pending = nil
		}
	}
}

func (s *session) overlap(stages ...func(*session) error) error {
	l := &lanes{parent: s}
	errs := make([]error, len(stages))
	children := make([]session, len(stages))
	for i := range children {
		children[i] = *s
		children[i].lane = l.add()
	}
	var running sync.WaitGroup
	for i, stage := range stages {
		child := &children[i]
		running.Go(func() {
			defer child.lane.finish()
			errs[i] = stage(child)
		})
	}
	running.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *session) record(row report.Row) {
	if s.lane != nil {
		s.lane.write(func(p *session) { p.record(row) })
		return
	}
	s.results.Record(s.Stdout, row)
}

func (s *session) time(model, stage, bounds string, elapsed *time.Duration, used report.Usage) {
	if s.lane != nil {
		s.lane.write(func(p *session) { p.time(model, stage, bounds, elapsed, used) })
		return
	}
	s.results.Time(model, stage, bounds, elapsed, used)
}

func (s *session) output(text string) {
	if s.lane != nil {
		s.lane.write(func(p *session) { p.output(text) })
		return
	}
	fmt.Fprint(s.Stdout, text)
}

func (s *session) goEvents(events []string) {
	if s.lane != nil {
		s.lane.write(func(p *session) { p.goEvents(events) })
		return
	}
	s.results.GoEvents = append(s.results.GoEvents, events...)
}
