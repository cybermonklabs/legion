package mergestate

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

func (p *loadProcess) MergeStates(ctx context.Context, _ int64, pulls []PullRequest) (Read, error) {
	began := time.Now()
	answers, err := p.ask(ctx, pulls)
	return Read{Answers: answers, Sent: true, Took: time.Since(began)}, err
}

const loadHoldLasts, loadHoldRenews, loadHoldMargin = 45 * time.Second, 5 * time.Second, 5 * time.Second

type loadShared struct {
	mu     sync.Mutex
	holder *loadHold
	until  time.Time
}

type loadHold struct {
	shared   *loadShared
	dead     func() bool
	deadline time.Time
	lost     chan struct{}
	stop     context.CancelFunc
}

func (s *loadShared) take(dead func() bool) Hold {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.until) {
		return nil
	}
	ctx, stop := context.WithCancel(context.Background())
	h := &loadHold{shared: s, dead: dead, lost: make(chan struct{}), stop: stop}
	s.holder = h
	h.renew()
	go func() {
		for loadWait(ctx, loadHoldRenews) == nil {
			s.mu.Lock()
			if s.holder != h || dead() {
				s.mu.Unlock()
				return
			}
			h.renew()
			s.mu.Unlock()
		}
	}()
	return h
}

func (h *loadHold) renew() {
	h.shared.until, h.deadline = time.Now().Add(loadHoldLasts), time.Now().Add(loadHoldLasts-loadHoldMargin)
}

func (h *loadHold) Deadline() time.Time {
	h.shared.mu.Lock()
	defer h.shared.mu.Unlock()
	return h.deadline
}

func (h *loadHold) Lost() <-chan struct{} { return h.lost }

func (h *loadHold) Release(context.Context) error {
	h.stop()
	h.shared.mu.Lock()
	defer h.shared.mu.Unlock()
	if h.shared.holder == h && !h.dead() {
		h.shared.holder, h.shared.until = nil, time.Time{}
	}
	return nil
}

func (p *loadProcess) isDead() bool {
	p.load.mu.Lock()
	defer p.load.mu.Unlock()
	return p.dead
}

// runLoadReader runs a reader as Dispatch does: woken by each write that wakes it (WatchWrites).
func runLoadReader(ctx context.Context, p *loadProcess, shared *loadShared) {
	reader := &Reader{Bucket: func() (Bucket, error) { return p, nil }, GitHub: p, Installation: byOwner, Log: slog.New(slog.DiscardHandler),
		Wake: p.load.bucket.writes.Changed}
	reader.Run(ctx, func(context.Context) (Hold, error) { return shared.take(p.isDead), nil })
}
