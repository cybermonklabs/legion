package docs

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const settleIssueWait = 5 * time.Second

type settleLines struct {
	places  int
	mu      sync.Mutex
	lines   map[string]*settleLine
	waiting map[string]int
	reading chan struct{}
}

type settleLine struct {
	turn  chan struct{}
	users int
}

func newSettleLines(places int) *settleLines {
	return &settleLines{places: places, lines: make(map[string]*settleLine), waiting: make(map[string]int), reading: make(chan struct{}, 1)}
}

func (l *settleLines) take(ctx context.Context, owner string) (leave func(), err error) {
	l.mu.Lock()
	line := l.lines[owner]
	if line == nil {
		line = &settleLine{turn: make(chan struct{}, l.places)}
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
	return s.takeIssueLine(s.serving, s.settleLines, room)
}

func (s *Service) takeIssueLine(ctx context.Context, lines *settleLines, room string) (leave func(), err error) {
	issue, err := s.readIssueInTurn(ctx, lines, room)
	if err != nil {
		return nil, err
	}
	return lines.take(ctx, cmp.Or(issue, room))
}

func (s *Service) readIssueInTurn(ctx context.Context, lines *settleLines, room string) (issue string, err error) {
	if err := takeTurn(ctx, lines.reading); err != nil {
		return "", err
	}
	defer func() { <-lines.reading }()
	err = store.Within(ctx, s.log(), s.settleIssueWait, "the issue of a document to settle or close", func(ctx context.Context) error {
		return s.store.Pool.QueryRow(ctx, `select coalesce((select issue_key from artifacts where id = $1), '')`, room).Scan(&issue)
	})
	return issue, err
}
