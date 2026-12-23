package session

import "sync/atomic"

type storedByWriterSeam struct {
	overrides atomic.Pointer[map[string]storedByWriterResult]
}

type storedByWriterResult struct {
	entry   SessionEntry
	written bool
	err     error
}

func (s *storedByWriterSeam) lookup(sessionID string) (storedByWriterResult, bool) {
	installed := s.overrides.Load()
	if installed == nil {
		return storedByWriterResult{}, false
	}
	res, ok := (*installed)[sessionID]
	return res, ok
}

func (s *storedByWriterSeam) set(sessionID string, res *storedByWriterResult) {
	for {
		current := s.overrides.Load()
		next := map[string]storedByWriterResult{}
		if current != nil {
			for key, value := range *current {
				next[key] = value
			}
		}
		if res == nil {
			delete(next, sessionID)
		} else {
			next[sessionID] = *res
		}
		if s.overrides.CompareAndSwap(current, &next) {
			return
		}
	}
}

func (r *SessionRegistry) SetStoredByWriterSeamForTest(sessionID string, entry SessionEntry, written bool, err error) (restore func()) {
	r.leaderSeam.set(sessionID, &storedByWriterResult{entry: entry, written: written, err: err})
	return func() { r.leaderSeam.set(sessionID, nil) }
}
