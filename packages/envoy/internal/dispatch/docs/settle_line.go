package docs

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const settleIssueWait = 5 * time.Second

type settleLines struct {
	mu      sync.Mutex
	lines   map[string]*settleLine
	waiting map[string]int
	reading chan struct{}
}

type settleLine struct {
	turn  chan struct{}
	users int
}

func (l *settleLines) take(ctx context.Context, owner string) (leave func(), err error) {
	l.mu.Lock()
	line := l.lines[owner]
	if line == nil {
		line = &settleLine{turn: make(chan struct{}, 1)}
		l.lines[owner] = line
	}
	line.users++
	l.mu.Unlock()
	quit := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if line.users--; line.users == 0 {
			delete(l.lines, owner)
		}
	}
	if err := takeTurn(ctx, line.turn); err != nil {
		quit()
		return nil, err
	}
	return func() { <-line.turn; quit() }, nil
}

func takeTurn(ctx context.Context, turn chan<- struct{}) error {
	select {
	case turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *settleLines) countWaiting(room string, change int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting[room] += change; l.waiting[room] == 0 {
		delete(l.waiting, room)
	}
}

func (l *settleLines) waits(room string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting[room] > 0
}

func (s *Service) takeSettleLine(room string) (leave func(), err error) {
	s.settleLines.countWaiting(room, 1)
	defer s.settleLines.countWaiting(room, -1)
	issue, err := s.issueToSettle(room)
	if err != nil {
		return nil, err
	}
	return s.settleLines.take(s.serving, cmp.Or(issue, room))
}

func (s *Service) issueToSettle(room string) (issue string, err error) {
	if err := takeTurn(s.serving, s.settleLines.reading); err != nil {
		return "", err
	}
	defer func() { <-s.settleLines.reading }()
	err = store.Within(s.serving, s.log(), s.settleIssueWait, "the issue of a document to settle", func(ctx context.Context) error {
		return s.store.Pool.QueryRow(ctx, `select coalesce((select issue_key from artifacts where id = $1), '')`, room).Scan(&issue)
	})
	return issue, err
}
