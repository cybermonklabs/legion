package docs

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
)

const (
	roomQuestionWindow = 2 * time.Minute
	roomQuestionLimit  = 1024
)

var errRoomQuestionsFull = errors.New("more rebuild queries came than this process remembers, so it cannot tell a repeated one from a new one")

type roomQuestionHistory struct {
	mu     sync.Mutex
	judged map[string]time.Time
	missed time.Time
}

func (h *roomQuestionHistory) judge(id string, now time.Time) (first bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	maps.DeleteFunc(h.judged, func(_ string, at time.Time) bool { return now.Sub(at) > roomQuestionWindow })
	if _, repeated := h.judged[id]; repeated {
		return false, nil
	}
	if len(h.judged) >= roomQuestionLimit {
		h.missed = now
		return false, errRoomQuestionsFull
	}
	if h.judged == nil {
		h.judged = make(map[string]time.Time)
	}
	h.judged[id] = now
	if now.Sub(h.missed) <= roomQuestionWindow {
		return false, errRoomQuestionsFull
	}
	return true, nil
}

func (s *Service) askRoomOwner(ctx context.Context, standing roomowner.Standing, kind roombus.QueryKind) ([]roomAnswer, error) {
	if standing.Owner == "" || standing.Owner == s.processID {
		return nil, nil
	}
	asking, cancel := s.clock.WithTimeout(ctx, s.roomQueries.answerWait())
	defer cancel()
	var answers []roomAnswer
	err := s.roomBus.Ask(asking, standing.Owner, roombus.Query{Room: standing.Room, Kind: kind, Fence: standing.Fence}, func(answer roombus.Answer) {
		answers = append(answers, roomAnswer{
			process: answer.Process, holds: answer.Holds, hearsRemote: answer.HearsRemote,
			actors: answer.Actors, updates: answer.Updates, tooLarge: answer.TooLarge,
		})
		if answer.TooLarge {
			s.log().Warn("dispatch: another process's room holds more not-yet-stored updates than one query shares; judging without them",
				"room", standing.Room, "process", answer.Process, "limit_bytes", roomShareLimit)
		}
	})
	return answers, err
}

const rebuildCloseLimit = 8

type rebuildCloses struct {
	mu    sync.Mutex
	rooms map[string]struct{}
}

func (c *rebuildCloses) enter(room string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, closing := c.rooms[room]; closing || len(c.rooms) >= rebuildCloseLimit {
		return false
	}
	if c.rooms == nil {
		c.rooms = make(map[string]struct{})
	}
	c.rooms[room] = struct{}{}
	return true
}

func (c *rebuildCloses) leave(room string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.rooms, room)
}

func (s *Service) closeThenAnswer(ctx context.Context, room string, answer func()) bool {
	if !s.roomHeld(room) || s.refusesRebuild(room) || !s.rebuildCloses.enter(room) {
		return false
	}
	if !s.admit(&s.evictions) {
		s.rebuildCloses.leave(room)
		return false
	}
	go func() {
		defer s.evictions.Done()
		s.closeForRebuild(ctx, s.store.Pool, room, nil)
		s.rebuildCloses.leave(room)
		answer()
	}()
	return true
}

func (s *Service) Queried(ctx context.Context, query roombus.Query, answer func(roombus.Answer)) {
	reply := func() {
		if judged, ok := s.judgeQuery(ctx, query); ok {
			answer(judged)
		}
	}
	if query.Kind == roombus.QueryHolds && s.closeThenAnswer(ctx, query.Room, reply) {
		return
	}
	reply()
}

func (s *Service) judgeQuery(ctx context.Context, query roombus.Query) (roombus.Answer, bool) {
	owner := query.Owner == s.processID
	held := s.roomHeld(query.Room)
	if !held && !owner {
		return roombus.Answer{}, false
	}
	answer := roombus.Answer{Holds: held}
	switch query.Kind {
	case roombus.QueryHolds:
		answer.HearsRemote = owner && s.awarenessRelay.hearsRemote(query.Room)
		if owner && query.Fence > 0 {
			first, err := s.roomQuestionHistory.judge(query.ID, s.clock.Now())
			if first && !answer.Holds && !answer.HearsRemote {
				err = s.roomOwners.ReleaseIf(ctx, s.store.Pool, query.Room, query.Fence)
			}
			if err != nil {
				s.log().Warn("dispatch: give up the document before answering its rebuild query", "room", query.Room, "error", err)
			}
			answer.Holds = answer.Holds || !first || err != nil
		}
	case roombus.QueryShare:
		answer.Actors = s.connectedActors(query.Room)
		shared, err := s.residentRoom(ctx, query.Room)
		if err == nil && shared != nil {
			answer.Updates, err = s.unstoredShare(query.Room, shared)
		}
		if err != nil {
			s.log().Warn("dispatch: merge a document room's not-yet-stored updates to share with another process; sharing none", "room", query.Room, "error", err)
			answer.Updates = nil
		}
		if len(answer.Updates) > roomShareLimit {
			answer.TooLarge, answer.Updates = true, nil
		}
	}
	return answer, true
}

// QueryRefused counts a holds question that could have given up a document as judged, so that it
// gives up nothing when the bus brings it again.
func (s *Service) QueryRefused(query roombus.Query) {
	if query.Kind == roombus.QueryHolds && query.Fence > 0 {
		_, _ = s.roomQuestionHistory.judge(query.ID, s.clock.Now())
	}
}
