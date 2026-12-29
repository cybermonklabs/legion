package api

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
)

const socketAccessRefreshInterval = 5 * time.Second

type socketOpennessState int

const (
	socketsUnjudged socketOpennessState = iota
	socketsOpen
	socketsRestricted
)

// socketOpenness is what the last answer said of whether anything is restricted, kept past the time for which
// Deps.PrivacyAnswer holds it.
type socketOpenness struct {
	mu    sync.Mutex
	state socketOpennessState
	// unread says that a socket kept its viewer because a read of it failed, so it can lack a new project.
	unread bool
}

func (s *server) startSocketAccessRefresh(ctx context.Context) {
	ticker := clock.NewTicker(cmp.Or(s.deps.SocketAccessClock, s.clock()), socketAccessRefreshInterval, false)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C():
				ticker.Took()
				s.refreshSocketAccess(ctx)
				ticker.Next()
			}
		}
	}()
}

// refreshSocketAccess ends every socket's kept access, which makes a lost notice of an access change good. While
// nothing is restricted there is no restriction to miss, and a refresh would only put every open socket at the mercy of
// one read, so none happens. Once the last open answer is too old to rely on, one read for the whole process decides:
// where it fails too, the sockets go on with the access they have until a read or a check answers.
func (s *server) refreshSocketAccess(ctx context.Context) {
	answer := s.deps.PrivacyAnswer
	if answer == nil {
		s.socketAccess.Invalidate()
		return
	}
	openness := &s.socketOpenness
	openness.mu.Lock()
	held, wasRestricted, unread := answer.HeldOpen(), openness.state == socketsRestricted, openness.unread
	switch {
	case held:
		openness.state = socketsOpen
	case openness.state == socketsUnjudged:
		openness.state = socketsRestricted
	}
	open := openness.state == socketsOpen
	openness.mu.Unlock()
	if open && !wasRestricted {
		if held && !unread {
			return
		}
		check, cancel := s.socketReadContext(ctx)
		defer cancel()
		required, err := privacyanswer.Required(check, s.deps.System.Pool)
		if err != nil {
			return
		}
		if required {
			s.restrictSocketAccess()
			return
		}
	}
	openness.mu.Lock()
	openness.unread = false
	openness.mu.Unlock()
	s.socketAccess.Invalidate()
}

// restrictSocketAccess ends every socket's kept access, and lets none go on with it where the next read fails.
func (s *server) restrictSocketAccess() {
	s.socketOpenness.mu.Lock()
	s.socketOpenness.state = socketsRestricted
	s.socketOpenness.mu.Unlock()
	s.socketAccess.Invalidate()
}

// hearAccessChange takes a notice of an access change. A restriction commits only once no process holds an open answer
// (privacyanswer.Guard), so a notice that finds one held tells of something else, and any other may tell of one.
func (s *server) hearAccessChange(string) {
	if answer := s.deps.PrivacyAnswer; answer != nil && !answer.HeldOpen() {
		s.restrictSocketAccess()
		return
	}
	s.socketAccess.Invalidate()
}

// keepsSocketAccess reports whether a socket may go on with viewer where no read of it succeeds: nothing was private in
// it, its person was not limited, and no restriction has been found since.
func (s *server) keepsSocketAccess(viewer *model.Viewer) bool {
	answer := s.deps.PrivacyAnswer
	if answer == nil || viewer == nil || !access.SeesEveryRow(*viewer) {
		return false
	}
	if answer.HeldOpen() {
		return true
	}
	s.socketOpenness.mu.Lock()
	defer s.socketOpenness.mu.Unlock()
	return s.socketOpenness.state == socketsOpen
}

// keepSocketAccess answers the epoch in which a socket goes on with viewer after a read of it failed, or false where it
// may not (keepsSocketAccess).
func (s *server) keepSocketAccess(viewer *model.Viewer) (<-chan struct{}, bool) {
	// Taken before the answer, so that a restriction found after the answer ends this epoch.
	epoch := s.socketAccess.Epoch()
	if !s.keepsSocketAccess(viewer) {
		return nil, false
	}
	s.socketOpenness.mu.Lock()
	s.socketOpenness.unread = true
	s.socketOpenness.mu.Unlock()
	return epoch, true
}

// eventReaderViewer answers the viewer that an event is judged for: read afresh, except where nothing is restricted.
func (s *server) eventReaderViewer(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	if !s.keepsSocketAccess(caller.Viewer) {
		return s.resolveSocketViewer(ctx, caller)
	}
	if s.deps.PrivacyAnswer.HeldOpen() {
		return *caller.Viewer, nil
	}
	viewer, err := s.resolveSocketViewer(ctx, caller)
	if err != nil && ctx.Err() == nil && s.keepsSocketAccess(caller.Viewer) {
		return *caller.Viewer, nil
	}
	return viewer, err
}
