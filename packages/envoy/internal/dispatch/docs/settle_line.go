package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	settleIssueWait   = 5 * time.Second
	settlementsAtOnce = 4
	settlePlaceTry    = time.Second
)

var (
	errNoFreePlace           = errors.New("each of the places of settlements is taken")
	errStoppedBeforeItsPlace = errors.New("the process stops before the settlement got its place")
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

type settlementPlace struct {
	service *Service
	taken   bool
}

func (p *settlementPlace) takeFree() bool {
	if !p.taken {
		select {
		case p.service.settleLines.places <- struct{}{}:
			p.taken = true
		default:
		}
	}
	return p.taken
}

func (p *settlementPlace) give() {
	if p.taken {
		p.taken = false
		<-p.service.settleLines.places
	}
}

func (p *settlementPlace) await(ctx context.Context, wait *settlementWait) error {
	if p.taken {
		return nil
	}
	waiting, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if !settlesAtStop(ctx) {
		defer context.AfterFunc(p.service.serving, func() { cancel(errStoppedBeforeItsPlace) })()
	}
	if wait != nil {
		if wait.left <= 0 {
			return store.ErrStepWaited
		}
		defer p.service.countWait(wait)()
		var stop context.CancelFunc
		waiting, stop = p.service.clock.WithTimeoutCause(waiting, wait.left, store.ErrStepWaited)
		defer stop()
	}
	if err := takeTurn(waiting, p.service.settleLines.places); err != nil {
		return fmt.Errorf("wait for one of the %d places of settlements: %w", settlementsAtOnce, context.Cause(waiting))
	}
	p.taken = true
	return nil
}

type settlesAtStopKey struct{}

func settlesAtStop(ctx context.Context) bool { return ctx.Value(settlesAtStopKey{}) != nil }

func (s *Service) settleAtStop(ctx context.Context, room string, generation uint64, mayLoad bool) {
	ctx = context.WithValue(ctx, settlesAtStopKey{}, true)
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
