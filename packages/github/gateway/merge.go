package gateway

import (
	"context"
	"errors"
	"sync"
)

// merger runs one fetch for every read of one key that arrives while that fetch is under way, in
// this replica alone: a later repeat costs GitHub nothing anyway, since the validator the fetch
// keeps makes it a 304.
type merger struct {
	mu      sync.Mutex
	flights map[string]*flight
}

type flight struct {
	done      chan struct{}
	result    fetched
	err       error
	followers int
}

var errFetchUnfinished = errors.New("gateway: the fetch this read joined did not finish")

// do runs fetch for key, or waits for the fetch of key under way and takes its result. joined runs
// as a read joins one under way, before it waits, so that what counts merged reads counts each one
// as it joins. The leader, the read whose fetch ran, learns how many joined it; a follower stops
// waiting when its ctx ends.
func (m *merger) do(ctx context.Context, key string, joined func(), fetch func() (fetched, error)) (res fetched, leader bool, followers int, err error) {
	m.mu.Lock()
	if m.flights == nil {
		m.flights = map[string]*flight{}
	}
	if f, ok := m.flights[key]; ok {
		f.followers++
		m.mu.Unlock()
		joined()
		select {
		case <-f.done:
			return f.result, false, 0, f.err
		case <-ctx.Done():
			return fetched{}, false, 0, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{})}
	m.flights[key] = f
	m.mu.Unlock()

	finished := false
	defer func() {
		m.mu.Lock()
		delete(m.flights, key)
		followers = f.followers
		m.mu.Unlock()
		if finished {
			f.result, f.err = res, err
		} else {
			f.err = errFetchUnfinished
		}
		close(f.done)
	}()
	res, err = fetch()
	finished = true
	return res, true, 0, err
}
