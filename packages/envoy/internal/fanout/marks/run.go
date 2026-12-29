package marks

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"
)

// Run works on each mark that is due, on up to 8 of them side by side, and compares all marks every CompareEvery. It
// returns once ctx has ended and no call to the slice is under way: from then on nothing asks the slice. One that
// failed is tried again within a second. failed is told of each failure, from several goroutines.
func (m *Marks) Run(ctx context.Context, failed func(error)) {
	var all sync.WaitGroup
	for range workers {
		all.Go(func() { m.works(ctx, failed) })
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

func (m *Marks) works(ctx context.Context, failed func(error)) {
	for ctx.Err() == nil {
		m.findsReady()
		of, isDue := m.next()
		if !isDue {
			select {
			case <-ctx.Done():
			case <-m.wake:
			}
			continue
		}
		isUnread, err := m.settle(ctx, of)
		m.finish(of, isUnread, err)
		if err != nil && ctx.Err() == nil {
			failed(fmt.Errorf("the mark of %s under %s: %w", of.Session, of.Owner, err))
		}
	}
}

func (m *Marks) triesAgain() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range m.failed {
		m.makeDue(of)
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
	delete(m.waiting, of)
	m.makeDue(of)
}

func (m *Marks) next() (Name, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasStarted {
		return Name{}, false
	}
	for _, from := range [...]map[Name]struct{}{m.woken, m.due} {
		for of := range from {
			if _, isBusy := m.busy[of]; isBusy {
				continue
			}
			delete(m.woken, of)
			delete(m.due, of)
			delete(m.failed, of)
			m.busy[of] = struct{}{}
			return of, true
		}
	}
	return Name{}, false
}

func (m *Marks) finish(of Name, isUnread bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.busy, of)
	switch {
	case isUnread:
		m.unread[of] = struct{}{}
	case err != nil:
		m.failed[of] = struct{}{}
	}
}
