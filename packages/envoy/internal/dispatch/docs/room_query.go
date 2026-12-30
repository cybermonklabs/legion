package docs

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	process  string
	holds    bool
	actors   []model.Actor
	updates  []byte
	tooLarge bool
}

type roomQueries struct {
	service  *Service
	wait     time.Duration
	waitEach func() time.Duration
	mu       sync.Mutex
	pending  map[string]*pendingRoomQuery
}

func (r *roomQueries) answerWait() time.Duration {
	if r.waitEach != nil {
		return r.waitEach()
	}
	return cmp.Or(r.wait, roomQueryWait)
}

type pendingRoomQuery struct {
	waiting map[string]*roomAnswerParts
	answers []roomAnswer
	done    chan struct{}
}

type roomAnswerParts struct {
	parts map[int]roomAnswerPart
	last  int
}

func newRoomQueries(service *Service) *roomQueries {
	return &roomQueries{service: service, pending: make(map[string]*pendingRoomQuery)}
}

const roomQueryMembersStatement = `
	select coalesce(array_agg(distinct application_name order by application_name), '{}'),
	       $2::boolean and exists (
	           select 1 from pg_locks
	           where locktype = 'advisory' and pid = pg_backend_pid() and granted and objsubid = 1
	             and classid = ((hashtext($1)::bigint >> 32) & 4294967295)::oid
	             and objid = (hashtext($1)::bigint & 4294967295)::oid)
	` + roomSyncMembership

func readRoomQueryMembers(ctx context.Context, q store.Queryer, room string, checkLock bool) (roomMembersRead, error) {
	return scanRoomQueryMembers(q.QueryRow(ctx, roomQueryMembersStatement, room, checkLock))
}

type roomMembersRead struct {
	members []string
	locked  bool
}

// kept for one release: stored-ask-state
func queueRoomQueryMembers(b *pgx.Batch, room string, checkLock bool, read *roomMembersRead) {
	b.Queue(roomQueryMembersStatement, room, checkLock).QueryRow(func(row pgx.Row) error {
		var err error
		*read, err = scanRoomQueryMembers(row)
		return err
	})
}

func scanRoomQueryMembers(row pgx.Row) (roomMembersRead, error) {
	var names []string
	var read roomMembersRead
	if err := row.Scan(&names, &read.locked); err != nil {
		return roomMembersRead{}, fmt.Errorf("read the room-sync members: %w", err)
	}
	read.members = roomSyncMemberIDs(names)
	return read, nil
}

func (r *roomQueries) ask(ctx context.Context, q store.Queryer, room, kind string) (answers []roomAnswer, asked bool, err error) {
	answers, members, _, err := r.askMembers(ctx, q, room, kind)
	self := r.service.processID
	return answers, slices.ContainsFunc(members, func(member string) bool { return member != self }), err
}

func (r *roomQueries) askMembers(ctx context.Context, q store.Queryer, room, kind string) (answers []roomAnswer, members, unanswered []string, err error) {
	read, err := readRoomQueryMembers(ctx, q, room, kind == roomQueryFlush)
	if err != nil {
		return nil, nil, nil, err
	}
	return r.askRead(ctx, read, room, kind)
}

func (r *roomQueries) askRead(ctx context.Context, read roomMembersRead, room, kind string) (answers []roomAnswer, members, unanswered []string, err error) {
	self := r.service.processID
	members = read.members
	others := slices.DeleteFunc(slices.Clone(members), func(member string) bool { return member == self })
	if len(others) == 0 {
		return nil, members, nil, nil
	}
	if read.locked {
		r.service.log().Error("dispatch: a document room flush was asked for while holding the document's advisory lock, which every other process's append waits on; the flush is skipped",
			"room", room)
		return nil, members, others, nil
	}
	if !slices.Contains(members, self) {
		r.service.log().Warn("dispatch: this process's room-sync listener is not connected, so it cannot hear the other processes answer a document room query; it goes on without them",
			"room", room, "kind", kind, "members", others)
		return nil, members, others, nil
	}
	query := roomQuery{ID: uuid.NewString(), Sender: self, Room: room, Kind: kind}
	payload, err := json.Marshal(query)
	if err != nil {
		return nil, members, others, fmt.Errorf("encode a document room query: %w", err)
	}
	pending := &pendingRoomQuery{waiting: make(map[string]*roomAnswerParts, len(others)), done: make(chan struct{})}
	for _, member := range others {
		pending.waiting[member] = &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
	}
	r.mu.Lock()
	r.pending[query.ID] = pending
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, query.ID)
		r.mu.Unlock()
	}()
	started := r.service.clock.Now()
	if err := store.Within(ctx, r.service.log(), roomSyncSendTimeout, "the send that asks the other processes for their edits", func(ctx context.Context) error {
		return r.service.roomSyncSender.Notify(ctx, documentQueryChannel, string(payload))
	}); err != nil {
		if ctx.Err() != nil {
			return nil, members, others, ctx.Err()
		}
		if kind == roomQueryHolds && errors.Is(err, store.ErrLimitReached) {
			return nil, members, others, err
		}
		r.service.log().Warn("dispatch: send a document room query to the other processes; going on without their answers",
			"room", room, "kind", kind, "error", err)
		return nil, members, others, nil
	}
	timer := r.service.clock.NewTimer(r.answerWait())
	defer timer.Stop()
	select {
	case <-pending.done:
	case <-timer.C():
	case <-ctx.Done():
		return nil, members, others, ctx.Err()
	}
	r.mu.Lock()
	answers = pending.answers
	missing := slices.Collect(maps.Keys(pending.waiting))
	r.mu.Unlock()
	if len(missing) > 0 {
		slices.Sort(missing)
		r.service.log().Warn("dispatch: other processes did not answer a document room query in time; going on without them",
			"room", room, "kind", kind, "members", missing, "waited", r.service.clock.Now().Sub(started))
	}
	for _, answer := range answers {
		if answer.tooLarge {
			r.service.log().Warn("dispatch: another process's room holds more not-yet-stored updates than one query shares; judging without them",
				"room", room, "process", answer.process, "limit_bytes", roomShareLimit)
		}
	}
	return answers, members, missing, nil
}

func (r *roomQueries) answer(_ context.Context, payload string) {
	var part roomAnswerPart
	if err := json.Unmarshal([]byte(payload), &part); err != nil || part.ID == "" || part.Part < 0 {
		r.service.log().Debug("dispatch: drop a document room answer that does not parse", "error", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	pending := r.pending[part.ID]
	if pending == nil {
		return
	}
	parts := pending.waiting[part.Process]
	if parts == nil {
		return
	}
	parts.parts[part.Part] = part
	if part.Last {
		parts.last = part.Part
	}
	if parts.last < 0 || len(parts.parts) < parts.last+1 {
		return
	}
	answer, err := parts.assemble()
	if err != nil {
		r.service.log().Debug("dispatch: drop a document room answer that does not decode", "process", part.Process, "error", err)
		return
	}
	delete(pending.waiting, part.Process)
	pending.answers = append(pending.answers, answer)
	if len(pending.waiting) == 0 {
		close(pending.done)
	}
}

func (p *roomAnswerParts) assemble() (roomAnswer, error) {
	answer := roomAnswer{}
	var updates strings.Builder
	for number := 0; number <= p.last; number++ {
		part, ok := p.parts[number]
		if !ok {
			return roomAnswer{}, fmt.Errorf("part %d of %d is missing", number, p.last+1)
		}
		answer.process = part.Process
		answer.holds = answer.holds || part.Holds
		answer.tooLarge = answer.tooLarge || part.TooLarge
		answer.actors = append(answer.actors, part.Actors...)
		updates.WriteString(part.Updates)
	}
	if updates.Len() > 0 {
		decoded, err := base64.StdEncoding.DecodeString(updates.String())
		if err != nil {
			return roomAnswer{}, fmt.Errorf("decode the shared updates: %w", err)
		}
		answer.updates = decoded
	}
	return answer, nil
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
		var updates []byte
		shared, err := s.residentRoom(ctx, query.Room)
		if err == nil && shared != nil {
			updates, err = s.unstoredShare(query.Room, shared)
		}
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
