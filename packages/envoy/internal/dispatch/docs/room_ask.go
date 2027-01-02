package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	roomQueryWait      = 500 * time.Millisecond
	roomLastQueryWait  = 100 * time.Millisecond
	roomShareLimit     = 64 << 10
	roomQuestionWindow = roombus.ReplayWindow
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

func (h *roomQuestionHistory) knows(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, judged := h.judged[id]
	return judged
}

func (s *Service) askRoomOwner(ctx context.Context, standing roomowner.Standing, kind roombus.QueryKind) ([]roombus.Answer, error) {
	if standing.Owner == "" || standing.Owner == s.processID {
		return nil, nil
	}
	defer accesslog.EditOf(ctx).AskServers()()
	asking, cancel := s.clock.WithTimeout(ctx, s.roomAnswerWait())
	defer cancel()
	var answers []roombus.Answer
	err := s.roomBus.Ask(asking, standing.Owner, roombus.Query{Room: standing.Room, Kind: kind, Fence: standing.Fence}, func(answer roombus.Answer) {
		answers = append(answers, answer)
		s.warnOfLargeAnswer(standing.Room, answer)
	})
	return answers, err
}

func (s *Service) askWhoHolds(ctx context.Context, tx pgx.Tx, write *liveWrite, wait time.Duration) ([]roombus.Answer, error) {
	room := write.artifactID
	if write.owner == nil {
		owner, err := roomowner.Read(ctx, tx, room)
		if err != nil {
			return nil, fmt.Errorf("read the document's owner to judge the write: %w", err)
		}
		write.owner, write.silent = &owner, silentBefore(ctx)
	}
	processes := s.awarenessRelay.processesWithPages(room)
	if owner := write.owner.Owner; owner != "" && owner != s.processID && !slices.Contains(processes, owner) {
		processes = append(processes, owner)
	}
	processes = slices.DeleteFunc(processes, func(process string) bool { return slices.Contains(write.silent, process) })
	if len(processes) == 0 {
		return nil, nil
	}
	defer accesslog.EditOf(ctx).AskServers()()
	asking, cancel := s.clock.WithTimeout(ctx, wait)
	defer cancel()
	var mu sync.Mutex
	var answers []roombus.Answer
	var asked sync.WaitGroup
	for _, process := range processes {
		asked.Go(func() {
			err := s.roomBus.Ask(asking, process, roombus.Query{Room: room, Kind: roombus.QueryShare, Fence: write.owner.Fence}, func(answer roombus.Answer) {
				mu.Lock()
				defer mu.Unlock()
				answers = append(answers, answer)
				s.warnOfLargeAnswer(room, answer)
			})
			if err == nil {
				return
			}
			s.log().Warn("dispatch: judge a write without the changes that another process has not stored yet",
				"room", room, "process", process, "error", err)
			if !errors.Is(err, roombus.ErrOwnerGone) {
				mu.Lock()
				defer mu.Unlock()
				write.silent = append(write.silent, process)
			}
		})
	}
	asked.Wait()
	return answers, nil
}

func (s *Service) warnOfLargeAnswer(room string, answer roombus.Answer) {
	if answer.TooLarge {
		s.log().Warn("dispatch: another process's room holds more not-yet-stored updates than one query shares; judging without them",
			"room", room, "process", answer.Process, "limit_bytes", roomShareLimit)
	}
}

func (s *Service) probeRoomOwner(ctx context.Context, process string) error {
	defer accesslog.EditOf(ctx).AskServers()()
	return s.roomBus.Probe(ctx, process)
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
	if !s.roomHeld(room) || !s.rebuildCloses.enter(room) {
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

// Queried closes the asked document first where a rebuild asks for it and only the time it stays open
// after an agent's edit holds it. It gives up only the ownership fence the asker read, and only the
// first time it judges a question, since the bus can bring a question late or again. It remembers
// each one for twice the minute that a seal opens for, because an asker's clock can be ahead of this
// process's. Past its bound it gives up nothing until it can tell a repeated question from a new one
// again.
func (s *Service) Queried(ctx context.Context, query roombus.Query, answer func(roombus.Answer)) {
	reply := func() {
		if judged, ok := s.judgeQuery(ctx, query); ok {
			answer(judged)
		}
	}
	if query.Kind == roombus.QueryHolds && !s.roomQuestionHistory.knows(query.ID) && s.closeThenAnswer(ctx, query.Room, reply) {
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

func (s *Service) connectedActors(room string) []model.Actor {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	distinct := make(map[string]model.Actor, len(state.connected))
	for _, actor := range state.connected {
		distinct[actorKey(actor)] = actor
	}
	s.unlockState(room, state)
	return actorSlice(distinct)
}

func (s *Service) unstoredSnapshot(room string, live *crdt.Doc) []*queuedClass {
	s.observeRoomDoc(room, live)
	instance := s.instanceOf(live)
	if instance == nil {
		return nil
	}
	return instance.unstoredUpdates()
}

func (s *Service) unstoredShare(room string, live *crdt.Doc) ([]byte, error) {
	classes := s.unstoredSnapshot(room, live)
	if len(classes) == 0 {
		return nil, nil
	}
	updates := make([][]byte, 0, len(classes))
	for _, class := range classes {
		updates = append(updates, class.update)
	}
	return mergeUpdates(updates)
}
