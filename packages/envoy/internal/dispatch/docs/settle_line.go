package docs

import (
	"cmp"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	settleIssueWait   = 5 * time.Second
	settlementsAtOnce = 4
)

type settleLines struct {
	mu      sync.Mutex
	lines   map[string]*settleLine
	waiting map[string]int
	reading chan struct{}
	places  chan struct{}
}

func newSettleLines() settleLines {
	return settleLines{
		lines: make(map[string]*settleLine), waiting: make(map[string]int),
		reading: make(chan struct{}, 1), places: make(chan struct{}, settlementsAtOnce),
	}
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

func (l *settleLines) takePlace(ctx context.Context) (leave func(), err error) {
	if err := takeTurn(ctx, l.places); err != nil {
		return nil, fmt.Errorf("wait for one of the %d places of settlements: %w", cap(l.places), err)
	}
	return func() { <-l.places }, nil
}

func (s *Service) takePlaceWithin(ctx context.Context, wait *settlementWait) (leave func(), err error) {
	if wait.left <= 0 {
		return nil, store.ErrStepWaited
	}
	began := s.clock.Now()
	waiting, cancel := s.clock.WithTimeout(ctx, wait.left)
	defer cancel()
	leave, err = s.settleLines.takePlace(waiting)
	wait.left -= s.clock.Now().Sub(began)
	if err != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: %w", store.ErrStepWaited, err)
	}
	return leave, err
}

func (s *Service) settleAtStop(ctx context.Context, room string, generation uint64, mayLoad bool) {
	leave, err := s.settleLines.takePlace(ctx)
	if err != nil {
		s.followUpSettlement(room, settleOutcome{next: settleOutOfBudget, err: err})
		return
	}
	defer leave()
	s.followUpSettlement(room, s.settleRoomWithin(ctx, room, generation, mayLoad))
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
	leaveLine, err := s.settleLines.take(s.serving, cmp.Or(issue, room))
	if err != nil {
		return nil, err
	}
	leavePlace, err := s.settleLines.takePlace(s.serving)
	if err != nil {
		leaveLine()
		return nil, err
	}
	return func() { leavePlace(); leaveLine() }, nil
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
