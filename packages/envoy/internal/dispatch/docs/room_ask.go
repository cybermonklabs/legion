package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

func (s *Service) askRoomOwner(ctx context.Context, owner, room string, kind roombus.QueryKind) ([]roomAnswer, error) {
	if owner == "" || owner == s.processID {
		return nil, nil
	}
	asking, cancel := s.clock.WithTimeout(ctx, s.roomQueries.answerWait())
	defer cancel()
	var answers []roomAnswer
	err := s.roomBus.Ask(asking, owner, roombus.Query{Room: room, Kind: kind}, func(answer roombus.Answer) {
		answers = append(answers, roomAnswer{
			process: answer.Process, holds: answer.Holds, hearsRemote: answer.HearsRemote,
			actors: answer.Actors, updates: answer.Updates, tooLarge: answer.TooLarge,
		})
		if answer.TooLarge {
			s.log().Warn("dispatch: another process's room holds more not-yet-stored updates than one query shares; judging without them",
				"room", room, "process", answer.Process, "limit_bytes", roomShareLimit)
		}
	})
	return answers, err
}

// Queried answers a room question, including every question that names this process as the owner.
func (s *Service) Queried(ctx context.Context, query roombus.Query) (roombus.Answer, bool) {
	owner := query.Owner == s.processID
	live := s.srv.GetDoc(query.Room)
	if live == nil && !owner {
		return roombus.Answer{}, false
	}
	answer := roombus.Answer{Holds: live != nil}
	switch query.Kind {
	case roombus.QueryHolds:
		answer.HearsRemote = owner && s.awarenessRelay.hearsRemote(query.Room)
		if owner && !answer.Holds && !answer.HearsRemote {
			if err := s.roomOwners.Release(ctx, s.store.Pool, query.Room); err != nil {
				s.log().Warn("dispatch: give up the document before answering its rebuild query", "room", query.Room, "error", err)
				answer.Holds = true
			}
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
