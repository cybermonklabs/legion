package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const privateEvery = 10 * time.Second

type privateList struct {
	conn *nats.Conn
	now  func() followers.Instant

	mu      sync.Mutex
	newest  followers.PrivateList
	names   []string
	refused bool
}

func (p *privateList) list() followers.PrivateList {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.newest
}

func (p *privateList) judged() visible.PrivateList {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.newest.Doubt(p.now()) {
	case "":
		return visible.PrivateList{State: visible.ListWhole, Projects: p.names}
	case native.FanoutIncompletePrivateListUnsynced:
		return visible.PrivateList{State: visible.ListPartial}
	}
	return visible.PrivateList{State: visible.ListUnread}
}

func (s *Service) startPrivateList(life *Life, conn *nats.Conn) *privateList {
	p := &privateList{conn: conn, now: s.now}
	s.readPrivateList(life.ctx, p)
	s.running.Go(func() {
		for s.clock.Sleep(life.ctx, privateEvery) == nil {
			s.readPrivateList(life.ctx, p)
		}
	})
	return p
}

func (s *Service) readPrivateList(ctx context.Context, p *privateList) {
	ctx, cancel := s.clock.WithTimeout(ctx, s.answerWait)
	defer cancel()
	began := s.now()
	read := followers.PrivateList{ReadStart: began}
	store, err := stores.New(stores.Conns{Log: p.conn, Native: p.conn}, s.places, stores.Readiness, new(bus.LeaderAsks))
	if err == nil {
		var held stores.PrivateProjects
		if held, err = store.ReadPrivateProjects(ctx); err == nil {
			read.Readable, read.Synced, read.Projects = true, true, make(map[string]bool, len(held.Projects))
			for _, project := range held.Projects {
				read.Projects[project] = true
			}
		}
	}
	read.Readable = read.Readable || errors.Is(err, stores.ErrPrivateProjectsUnsynced)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil && !p.refused && ctx.Err() == nil {
		s.logger.Warn("fan-out cannot show who may see the text of a private project", "error", err)
	}
	p.refused = err != nil
	if err == nil || !unanswered.Is(err) && ctx.Err() == nil {
		p.newest, p.names = read, slices.Collect(maps.Keys(read.Projects))
	}
}
