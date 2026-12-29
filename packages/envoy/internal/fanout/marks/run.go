package marks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"
)

var workers = [16][]class{
	{background, change, wake}, {wake, change, background}, {wake, change, background}, {wake, change, background},
	{wake, change, background}, {wake, change, background}, {wake, change, background}, {wake, change, background},
	{change, wake}, {wake, change}, {wake, change}, {wake, change},
	{wake, change}, {wake, change}, {wake, change}, {wake},
}

// Run works on each mark that is due, on up to 16 of them side by side, and compares all marks every CompareEvery. It
// returns once ctx has ended and no call to the slice is under way: from then on nothing asks the slice. One that
// failed is tried again within a second. failed is told of each failure, from several goroutines, and at each look at a
// mark that nobody can read or at an answer that this release cannot decode (ErrUndecodable): both wrap
// bus.ErrUnreadableSubject. It is told of such an answer before anything is written over it.
func (m *Marks) Run(ctx context.Context, failed func(error)) {
	var all sync.WaitGroup
	for _, order := range workers {
		all.Go(func() { m.works(ctx, order, failed) })
	}
	again, compare := time.NewTicker(triesAgainEvery), time.NewTicker(m.CompareEvery)
	defer again.Stop()
	defer compare.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-again.C:
			m.triesAgain()
		case <-compare.C:
			m.compares()
		}
	}
	all.Wait()
}

func (m *Marks) works(ctx context.Context, order []class, failed func(error)) {
	for ctx.Err() == nil {
		m.findsReady()
		of, as, idle := m.next(order)
		if idle != nil {
			select {
			case <-ctx.Done():
			case <-idle:
			}
			continue
		}
		tells := func(err error) {
			if err != nil && ctx.Err() == nil {
				failed(fmt.Errorf("the mark of %s under %s: %w", of.Session, of.Owner, err))
			}
		}
		found := m.settle(ctx, of, as, tells)
		m.finish(of, as, found)
		tells(errors.Join(found.unreadable, found.err))
	}
}

func (m *Marks) triesAgain() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for of, as := range m.failed {
		m.makeDue(of, as)
	}
	clear(m.failed)
}

func (m *Marks) findsReady() {
	waiting := m.takesWaiting()
	maps.DeleteFunc(waiting, func(of Name, known mark) bool { return !m.isReady(of, known) })
	for of := range waiting {
		m.waitsNoLonger(of)
	}
}

func (m *Marks) takesWaiting() map[Name]mark {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasProgressed {
		return nil
	}
	m.hasProgressed = false
	waiting := make(map[Name]mark, len(m.waiting))
	for of := range m.waiting {
		waiting[of] = *m.sessions[of.Session][of.Owner]
	}
	return waiting
}

func (m *Marks) isReady(of Name, known mark) bool {
	if !known.hasPassed {
		return m.slice.Passed(of.Session, known.waitsFor)
	}
	_, isKnown := m.slice.Newest(of.Session)
	return isKnown
}

func (m *Marks) waitsNoLonger(of Name) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if as, isWaiting := m.waiting[of]; isWaiting {
		delete(m.waiting, of)
		m.makeDue(of, as)
	}
}

func (m *Marks) next(order []class) (of Name, as class, idle <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasStarted {
		return Name{}, background, m.idle
	}
	for _, as := range order {
		for of := range m.due[as] {
			if _, isBusy := m.busy[of]; isBusy {
				continue
			}
			delete(m.due[as], of)
			delete(m.failed, of)
			delete(m.unread, of)
			delete(m.waiting, of)
			m.busy[of] = as
			return of, as, nil
		}
	}
	return Name{}, background, m.idle
}

// finish keeps a wake that is owed before all others until it is written. Anything else that has failed is tried again
// after what is due, and a mark that nobody could read is read as what asked for it, at most as a change. What came for
// a mark while it was worked on is due already, and goes before others for what is owed since.
func (m *Marks) finish(of Name, as class, found outcome) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.busy, of)
	again := background
	if found.owesWake {
		again = wake
	}
	switch {
	case found.isStale:
		m.makeDue(of, max(again, min(as, change)))
	case found.isUnread:
		m.unread[of] = max(again, min(as, change))
	case found.err != nil:
		m.failed[of] = again
	}
	for _, due := range m.due {
		if _, isDue := due[of]; isDue {
			m.makeDue(of, background)
			break
		}
	}
	m.signal()
}
