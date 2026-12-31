package docs

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	roomQueryHolds = "holds"
	roomQueryFlush = "flush"
	roomQueryShare = "share"
)

const (
	roomQueryWait  = 500 * time.Millisecond
	roomShareLimit = 64 << 10
)

type roomQuery struct {
	ID     string `json:"id"`
	Sender string `json:"s"`
	Room   string `json:"room"`
	Kind   string `json:"kind"`
}

type roomAnswerPart struct {
	ID       string        `json:"id"`
	Process  string        `json:"p"`
	Holds    bool          `json:"holds"`
	Actors   []model.Actor `json:"actors,omitempty"`
	Updates  string        `json:"updates,omitempty"`
	TooLarge bool          `json:"too_large,omitempty"`
	Part     int           `json:"part"`
	Last     bool          `json:"last"`
}

type roomAnswer struct {
	process     string
	holds       bool
	hearsRemote bool
	actors      []model.Actor
	updates     []byte
	tooLarge    bool
}

type roomQueries struct {
	service  *Service
	wait     time.Duration
	waitEach func() time.Duration
}

func (r *roomQueries) answerWait() time.Duration {
	if r.waitEach != nil {
		return r.waitEach()
	}
	return cmp.Or(r.wait, roomQueryWait)
}

func newRoomQueries(service *Service) *roomQueries {
	return &roomQueries{service: service}
}

func (r *roomQueries) query(ctx context.Context, payload string) {
	var query roomQuery
	if err := json.Unmarshal([]byte(payload), &query); err != nil || query.ID == "" || query.Room == "" {
		r.service.log().Debug("dispatch: drop a document room query that does not parse", "error", err)
		return
	}
	if query.Sender == r.service.processID {
		return
	}
	s := r.service
	live := s.srv.GetDoc(query.Room)
	if live == nil {
		r.send(ctx, query, roomAnswerPart{Holds: query.Kind == roomQueryHolds && s.roomHeld(query.Room)}, nil, nil)
		return
	}
	answer := roomAnswerPart{Holds: true}
	switch query.Kind {
	case roomQueryShare:
		updates, err := s.backgroundRoomShare(ctx, query.Room)
		if err == nil && len(updates) > 0 {
			updates, err = deletionsOf(updates)
		}
		if err != nil {
			r.service.log().Warn("dispatch: merge a document room's not-yet-stored updates to share with another process; sharing none",
				"room", query.Room, "error", err)
			updates = nil
		}
		if len(updates) > roomShareLimit {
			answer.TooLarge, updates = true, nil
		}
		r.send(ctx, query, answer, kindsAndIDsOf(s.connectedActors(query.Room)), updates)
	case roomQueryFlush:
		classes := s.unstoredSnapshot(query.Room, live)
		s.hooks.releaseFlushHold(query.Room)
		done := s.askRoomAppends(query.Room)
		go func() {
			defer done()
			flushed, cancel := s.clock.WithTimeout(ctx, r.answerWait())
			defer cancel()
			if err := awaitStored(flushed, s.instanceOf(live), classes); err != nil {
				r.service.log().Warn("dispatch: a document room's updates were not stored in time to answer another process's flush; it is left unanswered",
					"room", query.Room, "asker", query.Sender, "waiting", len(classes), "error", err)
				return
			}
			r.send(ctx, query, answer, nil, nil)
		}()
	default:
		r.send(ctx, query, answer, nil, nil)
	}
}

func (s *Service) backgroundRoomShare(ctx context.Context, room string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, store.ServerTransactionBound)
	defer cancel()
	live, err := s.residentRoomWithHead(ctx, room, s.readBackgroundRoomHeadAndDeletes)
	if err != nil || live == nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.unstoredShare(room, live)
}

func (r *roomQueries) send(ctx context.Context, query roomQuery, answer roomAnswerPart, actors []model.Actor, updates []byte) {
	answer.ID, answer.Process = query.ID, r.service.processID
	payloads, err := roomAnswerPayloads(r.service.logger, answer, actors, base64.StdEncoding.EncodeToString(updates))
	if err != nil {
		r.service.log().Error("dispatch: encode a document room answer", "room", query.Room, "error", err)
		return
	}
	sending, cancel := r.service.clock.WithTimeout(ctx, max(roomSyncSendTimeout, r.answerWait()))
	defer cancel()
	for _, payload := range payloads {
		if err := r.service.roomSyncSender.Notify(sending, documentAnswerChannel, payload); err != nil {
			if !errors.Is(err, context.Canceled) {
				r.service.log().Warn("dispatch: answer another process's document room query", "room", query.Room, "asker", query.Sender, "error", err)
			}
			return
		}
	}
}

func roomAnswerPayloads(logger *slog.Logger, answer roomAnswerPart, actors []model.Actor, updates string) ([]string, error) {
	var payloads []string
	part := answer
	part.Part, part.Actors, part.Updates, part.Last = 0, nil, "", false
	size := func() (int, error) {
		encoded, err := json.Marshal(part)
		return len(encoded), err
	}
	next := func() error {
		encoded, err := json.Marshal(part)
		if err != nil {
			return err
		}
		payloads = append(payloads, string(encoded))
		part.Part, part.Actors, part.Updates = part.Part+1, nil, ""
		return nil
	}
	for _, actor := range actors {
		part.Actors = append(part.Actors, actor)
		fits, err := size()
		if err != nil {
			return nil, err
		}
		if fits <= roomSyncPayloadLimit {
			continue
		}
		part.Actors = part.Actors[:len(part.Actors)-1]
		if len(part.Actors) > 0 {
			if err := next(); err != nil {
				return nil, err
			}
			part.Actors = []model.Actor{actor}
			if fits, err = size(); err != nil {
				return nil, err
			} else if fits <= roomSyncPayloadLimit {
				continue
			}
			part.Actors = nil
		}
		logTo(logger).Warn("dispatch: drop an actor too large for a document room answer", "kind", actor.Kind, "id", actor.ID)
	}
	const updatesFraming = len(`,"updates":""`)
	for updates != "" {
		used, err := size()
		if err != nil {
			return nil, err
		}
		room := roomSyncPayloadLimit - used - updatesFraming
		if room <= 0 {
			if err := next(); err != nil {
				return nil, err
			}
			continue
		}
		cut := min(room, len(updates))
		part.Updates, updates = updates[:cut], updates[cut:]
		if updates != "" {
			if err := next(); err != nil {
				return nil, err
			}
		}
	}
	part.Last = true
	if err := next(); err != nil {
		return nil, err
	}
	return payloads, nil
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

func kindsAndIDsOf(actors []model.Actor) []model.Actor {
	named := make([]model.Actor, 0, len(actors))
	for _, actor := range actors {
		named = append(named, model.Actor{Kind: actor.Kind, ID: actor.ID})
	}
	return named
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

func deletionsOf(update []byte) ([]byte, error) {
	_, end, err := crdt.ParseUpdateMeta(update)
	if err != nil {
		return nil, fmt.Errorf("read where an update's structs end: %w", err)
	}
	deletions, err := crdt.DiffUpdateV1(update, end)
	if err != nil {
		return nil, fmt.Errorf("cut an update to its deletions: %w", err)
	}
	return deletions, nil
}

func awaitStored(ctx context.Context, instance *roomInstance, classes []*queuedClass) error {
	if instance == nil || len(classes) == 0 {
		return nil
	}
	for {
		instance.unstoredMu.Lock()
		listed := slices.ContainsFunc(classes, func(class *queuedClass) bool { return slices.Contains(instance.unstored, class) })
		var wake <-chan struct{}
		if listed {
			wake = instance.delivery.stored.wait()
		}
		instance.unstoredMu.Unlock()
		if !listed {
			return nil
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
