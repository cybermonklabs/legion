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
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Room queries are how one envoy-dispatch process asks every other one about a document room and
// waits for the answers (plan D7): whether it holds the room; to make every update its room
// applied durable (flush); or to hand over the updates its room holds that the store does not
// hold yet, and who is connected to it there (share). They travel, as the rest of room sync does,
// through Postgres alone: a query on documentQueryChannel and each member's answer on
// documentAnswerChannel, both sent through the process's NOTIFY sender (roomSyncSender), so a
// request inside a transaction of the shared pool asks and hears back at once, not at its commit.
//
// Wire format, one JSON object per notification:
//
//	query:  {"id": query id, "s": asking process id, "room": artifact id, "kind": "holds"|"flush"|"share"}
//	        {"id": query id, "s": asking process id, "rooms": [artifact id, ...], "kind": "flush"}
//	answer: {"id": query id, "p": answering process id, "holds": bool, "actors": [actor, ...],
//	         "updates": base64 of a Yjs update, "too_large": bool, "part": n, "last": bool}
//
// Every member but the asker answers every query (roomSyncMembers): a member holding no resident
// room of the document answers {"holds": false} at once, or {"holds": true} to a "holds" query
// while a room of it is still loading there. A "flush" asks the member's room for its pending
// appends at once, so a batch of its keystrokes lingering for more of them goes rather than
// waiting its linger out (askRoomAppends), and is answered only once every update the member's
// room applied before the query arrived has left its room's unstored updates - appended, or
// dropped with a room that failed, whose browsers send it again (roomInstance.unstored) - so
// the asker reads the store knowing it holds them. A "share" is answered at once, appending
// nothing, with "updates": the merge of the member's unstored updates, the one whose append is
// under way included, since an update stays listed until its append has returned
// (StoreUpdateStored). One over roomShareLimit answers "too_large" and no updates. A share's
// answer carries "actors" as well, the distinct actors connected to the member's room, which is
// what names a lost write's participants (lostedit.go); a holds or a flush answer carries none,
// since no asker of those reads them. An answer whose notification would pass
// roomSyncPayloadLimit is split into parts numbered from 0, actors and then the base64 of the
// updates spread across them in order, the last part flagged "last"; the asker puts them back
// together before it reads the answer.
//
// A flush of several documents' rooms, as a close writes them, names them all in "rooms" rather
// than one in "room" (flushRooms): the member asks the appends of each room it holds of them at
// once and answers once, when every one of them has stored what it applied, "holds" saying whether
// it holds any. Rooms more than one notification names go in the fewest queries that fit
// (roomFlushQueries), all sent before the asker waits once for them all.
//
// The asker waits for every member's whole answer for at most roomQueryWait, then goes on with
// what it has and logs a WARN naming the members that did not answer: a member on an older build,
// one that just died, or one whose flush could not finish in time. Nothing an asker decides needs
// every answer to be safe: a flush that was not answered leaves the asker reading the store as it
// stands, which every process's catch-up and the append gate keep correct (plan D3), and a share
// that was not answered judges a write's loss without that member's in-flight updates.
//
// The builds before the flush of several rooms drop a query naming no "room", unanswered. A build
// that answers it says so in the registry of server processes, a row in
// server_process_batched_flush written with its server_processes row (processes.Register). So a
// process asks one only while no live process lacks that row (processes.EarlierBatchedFlush), and
// otherwise asks one flush per room, one after another, as those builds do.

// The kinds of room query (see above).
const (
	roomQueryHolds = "holds"
	roomQueryFlush = "flush"
	roomQueryShare = "share"
)

const (
	roomQueryWait = 500 * time.Millisecond
	// roomShareLimit bounds the updates one member shares (bytes of the merged Yjs update, before
	// base64): more is answered too_large, and the asker judges without them. It is about twelve
	// notifications, and a room holding that much its store does not is a room whose appends are
	// failing, not one a write is racing a person's keystrokes on.
	roomShareLimit = 64 << 10
	// roomFlushPoll is how often a member's flush looks again whether the updates it waits for
	// have left its room's unstored updates.
	roomFlushPoll = 2 * time.Millisecond
)

type roomQuery struct {
	ID     string   `json:"id"`
	Sender string   `json:"s"`
	Room   string   `json:"room,omitempty"`
	Rooms  []string `json:"rooms,omitempty"`
	Kind   string   `json:"kind"`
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
	service *Service
	// wait is answerWait's bound, roomQueryWait where it is zero, as it is in production. A test
	// of what an answer holds sets a bound of its own: roomQueryWait is a latency budget, and on a
	// loaded machine an answer can take longer than that to cross Postgres twice.
	wait time.Duration
	// waitEach, where a test sets it, answers answerWait's bound in place of wait each time it is
	// read - at each ask, and at each flush this process answers: a bound read then, such as what
	// is left of the test's own deadline. Nil, as in production, leaves the bound to wait.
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

// roomQueryMembersStatement reads the members (roomSyncMembersStatement), each once: a process
// whose listener redialed while Postgres still keeps its old backend (until TCP keepalive finds the
// dead peer) holds two listener connections, and counted twice it would hide a live process that
// is no member (holdRoomForRebuild). When $2 is true it also reads whether the connection reading
// them holds room $1's advisory lock (lockDocumentRoom, which takes pg_advisory_xact_lock on
// hashtext of the id: Postgres shows that bigint key's high half as the lock's classid and its low
// half as its objid, objsubid 1). One statement, one round trip: a flush reads both from inside
// the asker's transaction.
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

// roomQueryMembersOfStatement is roomQueryMembersStatement of each room of $1 for a flush, in one
// statement: the members, which are the processes' listeners and so the same for every room, and,
// by each room's place in $1, whether the connection that reads them holds that room's advisory
// lock.
const roomQueryMembersOfStatement = `
	select coalesce(array_agg(distinct application_name order by application_name), '{}'),
	       array(
	           select exists (
	               select 1 from pg_locks
	               where locktype = 'advisory' and pid = pg_backend_pid() and granted and objsubid = 1
	                 and classid = ((hashtext(rooms.room)::bigint >> 32) & 4294967295)::oid
	                 and objid = (hashtext(rooms.room)::bigint & 4294967295)::oid)
	           from unnest($1::text[]) with ordinality as rooms(room, place)
	           order by rooms.place)
	` + roomSyncMembership

// readRoomQueryMembersOf is readRoomQueryMembers of each of rooms for a flush, read through q in
// one statement (roomQueryMembersOfStatement), in the rooms' order.
func readRoomQueryMembersOf(ctx context.Context, q store.Queryer, rooms []string) ([]roomMembersRead, error) {
	var names []string
	var locked []bool
	if err := q.QueryRow(ctx, roomQueryMembersOfStatement, rooms).Scan(&names, &locked); err != nil {
		return nil, fmt.Errorf("read the room-sync members: %w", err)
	}
	members := roomSyncMemberIDs(names)
	reads := make([]roomMembersRead, len(rooms))
	for index := range reads {
		reads[index] = roomMembersRead{members: members, locked: locked[index]}
	}
	return reads, nil
}

// roomMembersRead is one read of a room's members (roomQueryMembersStatement): the members, and
// whether the connection that read them held the room's advisory lock.
type roomMembersRead struct {
	members []string
	locked  bool
}

// queueRoomQueryMembers queues in b the read readRoomQueryMembers makes, into read once b has run,
// for a block write's flush, whose members a copies read reads ahead of it (blockWriteReads).
//
// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func queueRoomQueryMembers(b *pgx.Batch, room string, checkLock bool, read *roomMembersRead) {
	b.Queue(roomQueryMembersStatement, room, checkLock).QueryRow(func(row pgx.Row) error {
		var err error
		*read, err = scanRoomQueryMembers(row)
		return err
	})
}

// scanRoomQueryMembers scans row, a row of roomQueryMembersStatement.
func scanRoomQueryMembers(row pgx.Row) (roomMembersRead, error) {
	var names []string
	var read roomMembersRead
	if err := row.Scan(&names, &read.locked); err != nil {
		return roomMembersRead{}, fmt.Errorf("read the room-sync members: %w", err)
	}
	read.members = roomSyncMemberIDs(names)
	return read, nil
}

// ask sends a kind query about room to every other member, read through q, and returns the whole
// answers that arrive within answerWait on the service's clock. asked says whether any other
// member was there to ask. It is askMembers without the members it read and those that did not
// answer.
func (r *roomQueries) ask(ctx context.Context, q store.Queryer, room, kind string) (answers []roomAnswer, asked bool, err error) {
	answers, members, _, err := r.askMembers(ctx, q, room, kind)
	self := r.service.processID
	return answers, slices.ContainsFunc(members, func(member string) bool { return member != self }), err
}

// askMembers is ask, and also answers the members it read, this process among them while its
// listener is connected, and names each other member whose whole answer did not arrive
// (unanswered), for a caller that may not go on without every answer (holdRoomForRebuild).
// A query this process could not send, or whose answers it could not hear - its own listener is
// not connected, so it is no member - is logged and answered by nobody, so every other member is
// unanswered; only a failed read of the members, which leaves a transaction q belongs to aborted,
// is an error.
//
// A flush is never sent while q's connection holds room's advisory lock: every member's append
// waits for that lock, so no member could answer before the wait ran out. A caller that asks for a
// flush holding it is a mistake in this package's lock order (see joinLiveWrite), logged at ERROR,
// and the flush is skipped.
func (r *roomQueries) askMembers(ctx context.Context, q store.Queryer, room, kind string) (answers []roomAnswer, members, unanswered []string, err error) {
	read, err := readRoomQueryMembers(ctx, q, room, kind == roomQueryFlush)
	if err != nil {
		return nil, nil, nil, err
	}
	return r.askRead(ctx, read, room, kind)
}

// askRead is askMembers over read, the members a read in the caller's transaction found, with,
// for a flush, whether that transaction held the room's lock, as it still does or does not when
// this asks: a read made ahead of the flush is dropped once the transaction takes that lock
// (blockWriteReads, lockDocumentRoom).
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
	answers, unanswered, err = r.exchange(ctx, []roomQuery{{ID: uuid.NewString(), Sender: self, Room: room, Kind: kind}}, others, "room", room, "kind", kind)
	if err != nil {
		return nil, members, unanswered, err
	}
	for _, answer := range answers {
		if answer.tooLarge {
			r.service.log().Warn("dispatch: another process's room holds more not-yet-stored updates than one query shares; judging without them",
				"room", room, "process", answer.process, "limit_bytes", roomShareLimit)
		}
	}
	return answers, members, unanswered, nil
}

// flushRooms is a flush of each of rooms (askRead) over reads, the read of their members and
// locks readRoomQueryMembersOf made through q in rooms' order, with one wait, for at most
// answerWait in all: one flush query naming every room, or the fewest that fit
// (roomFlushQueries). A room whose read says the caller held its advisory lock is left out of it,
// as askRead skips it. Where another member is there to ask, it first reads through q whether a
// live process of a build that answers no flush of several rooms serves
// (processes.EarlierBatchedFlush); while one does, each room is flushed with a query of its own
// instead, one after another, every room waiting for its own answers. Only a failed read of the
// fleet, a query it could not encode, or ctx's end is an error.
func (r *roomQueries) flushRooms(ctx context.Context, q store.Queryer, rooms []string, reads []roomMembersRead) error {
	self := r.service.processID
	members := reads[0].members
	others := slices.DeleteFunc(slices.Clone(members), func(member string) bool { return member == self })
	if len(others) == 0 {
		return nil
	}
	earlier, err := processes.EarlierBatchedFlush(ctx, q)
	if err != nil {
		return err
	}
	if earlier {
		for index, room := range rooms {
			if _, _, _, err := r.askRead(ctx, reads[index], room, roomQueryFlush); err != nil {
				return err
			}
		}
		return nil
	}
	flushed := make([]string, 0, len(rooms))
	for index, room := range rooms {
		if reads[index].locked {
			r.service.log().Error("dispatch: a document room flush was asked for while holding the document's advisory lock, which every other process's append waits on; the flush is skipped",
				"room", room)
			continue
		}
		flushed = append(flushed, room)
	}
	if len(flushed) == 0 {
		return nil
	}
	if !slices.Contains(members, self) {
		r.service.log().Warn("dispatch: this process's room-sync listener is not connected, so it cannot hear the other processes answer a document room query; it goes on without them",
			"rooms", flushed, "kind", roomQueryFlush, "members", others)
		return nil
	}
	queries, err := roomFlushQueries(self, flushed)
	if err != nil {
		return err
	}
	_, _, err = r.exchange(ctx, queries, others, "rooms", flushed, "kind", roomQueryFlush)
	return err
}

// roomFlushQueries is the fewest flush queries from sender that name rooms between them, in their
// order, each whose notification stays within roomSyncPayloadLimit.
func roomFlushQueries(sender string, rooms []string) ([]roomQuery, error) {
	next := func() (roomQuery, int, error) {
		query := roomQuery{ID: uuid.NewString(), Sender: sender, Kind: roomQueryFlush}
		bare, err := json.Marshal(query)
		return query, len(bare) + len(`,"rooms":[]`), err
	}
	query, size, err := next()
	if err != nil {
		return nil, fmt.Errorf("encode a document room query: %w", err)
	}
	var queries []roomQuery
	for _, room := range rooms {
		name, err := json.Marshal(room)
		if err != nil {
			return nil, fmt.Errorf("encode a document room query: %w", err)
		}
		if len(query.Rooms) > 0 && size+len(",")+len(name) > roomSyncPayloadLimit {
			queries = append(queries, query)
			if query, size, err = next(); err != nil {
				return nil, fmt.Errorf("encode a document room query: %w", err)
			}
		}
		if len(query.Rooms) > 0 {
			size += len(",")
		}
		query.Rooms = append(query.Rooms, room)
		size += len(name)
	}
	return append(queries, query), nil
}

// exchange sends each of queries to others through the process's NOTIFY sender and waits, for at
// most answerWait on the service's clock in all, for every one of them to answer each whole. It
// returns the whole answers that arrived and the members that left any of them unanswered
// (missing), and logs a WARN naming those with what, the queries' attributes, and how long it
// waited. A query it could not send is logged and leaves every member missing; only one it could
// not encode, or ctx's end, is an error.
func (r *roomQueries) exchange(ctx context.Context, queries []roomQuery, others []string, what ...any) (answers []roomAnswer, missing []string, err error) {
	payloads := make([]string, len(queries))
	for index, query := range queries {
		payload, err := json.Marshal(query)
		if err != nil {
			return nil, others, fmt.Errorf("encode a document room query: %w", err)
		}
		payloads[index] = string(payload)
	}
	pendings := make([]*pendingRoomQuery, len(queries))
	r.mu.Lock()
	for index, query := range queries {
		pending := &pendingRoomQuery{waiting: make(map[string]*roomAnswerParts, len(others)), done: make(chan struct{})}
		for _, member := range others {
			pending.waiting[member] = &roomAnswerParts{parts: make(map[int]roomAnswerPart), last: -1}
		}
		r.pending[query.ID] = pending
		pendings[index] = pending
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		for _, query := range queries {
			delete(r.pending, query.ID)
		}
		r.mu.Unlock()
	}()
	started := r.service.clock.Now()
	for _, payload := range payloads {
		if err := r.service.roomSyncSender.Notify(ctx, documentQueryChannel, payload); err != nil {
			if ctx.Err() != nil {
				return nil, others, ctx.Err()
			}
			r.service.log().Warn("dispatch: send a document room query to the other processes; going on without their answers",
				slices.Concat(what, []any{"error", err})...)
			return nil, others, nil
		}
	}
	timer := r.service.clock.NewTimer(r.answerWait())
	defer timer.Stop()
waiting:
	for _, pending := range pendings {
		select {
		case <-pending.done:
		case <-timer.C():
			break waiting
		case <-ctx.Done():
			return nil, others, ctx.Err()
		}
	}
	unanswered := make(map[string]struct{})
	r.mu.Lock()
	for _, pending := range pendings {
		answers = append(answers, pending.answers...)
		for member := range pending.waiting {
			unanswered[member] = struct{}{}
		}
	}
	r.mu.Unlock()
	missing = slices.Sorted(maps.Keys(unanswered))
	if len(missing) > 0 {
		r.service.log().Warn("dispatch: other processes did not answer a document room query in time; going on without them",
			slices.Concat(what, []any{"members", missing, "waited", r.service.clock.Now().Sub(started)})...)
	}
	return answers, missing, nil
}

// answer is documentAnswerChannel's handler, on room sync's answer lane: it files one part of a
// member's answer under the query this process is waiting on, and closes that query's wait once
// every member's answer is whole. A part for a query nobody waits on any more, or from a process
// not asked, is dropped.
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

// query is documentQueryChannel's handler, on room sync's query lane. This process's own queries
// are dropped, and so is one that names both a room and rooms, or neither, or rooms for a kind
// other than a flush. A holds or share query is answered here; a flush waits for its rooms'
// appends on a goroutine of its own (flush), so a slow flush never holds up the next query. A holds
// query is answered for a room still loading as for a resident one (roomHeld): a load has read
// the history a rebuild would replace (holdRoomForRebuild). A room still loading has no document
// to flush or share from, so those kinds answer it as none.
func (r *roomQueries) query(ctx context.Context, payload string) {
	var query roomQuery
	if err := json.Unmarshal([]byte(payload), &query); err != nil || query.ID == "" ||
		(query.Room == "") == (len(query.Rooms) == 0) || (len(query.Rooms) > 0 && query.Kind != roomQueryFlush) {
		r.service.log().Debug("dispatch: drop a document room query that does not parse", "error", err)
		return
	}
	if query.Sender == r.service.processID {
		return
	}
	if query.Kind == roomQueryFlush {
		r.flush(ctx, query)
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
		// The room's unstored updates are shared through the one door: a stale instance holds what
		// was typed while the document was deleted, which another process's edit must not be judged
		// against, so it shares none. It still answers that it holds a room.
		var updates []byte
		shared, err := s.residentRoom(ctx, query.Room)
		if err == nil && shared != nil {
			updates, err = s.unstoredShare(query.Room, shared)
		}
		if err != nil {
			r.service.log().Warn("dispatch: merge a document room's not-yet-stored updates to share with another process; sharing none",
				"room", query.Room, "error", err)
			updates = nil
		}
		if len(updates) > roomShareLimit {
			answer.TooLarge, updates = true, nil
		}
		r.send(ctx, query, answer, s.connectedActors(query.Room), updates)
	default:
		r.send(ctx, query, answer, nil, nil)
	}
}

// roomFlushWait is one resident room a flush waits for: the updates its instance had applied
// when the query arrived, and done, which ends the flush's ask for the room's appends.
type roomFlushWait struct {
	room     string
	instance *roomInstance
	classes  []*queuedClass
	done     func()
}

// flush answers a flush query, of its one room or of each of its rooms, once, "holds" saying
// whether this process holds a resident room of any of them: at once where it holds none, and
// otherwise on a goroutine of its own once every update each such room had applied when the query
// arrived has left its unstored updates (awaitStored), within answerWait on the service's clock
// for them all. One that does not leave in time leaves the query unanswered.
func (r *roomQueries) flush(ctx context.Context, query roomQuery) {
	s := r.service
	rooms := query.Rooms
	if len(rooms) == 0 {
		rooms = []string{query.Room}
	}
	rooms = rooms[:1]
	var waits []roomFlushWait
	for _, room := range rooms {
		live := s.srv.GetDoc(room)
		if live == nil {
			continue
		}
		classes := s.unstoredSnapshot(room, live)
		s.hooks.releaseFlushHold(room)
		// The room's pending appends are asked for before the wait begins and left asked for
		// until it ends: a batch of this room's keystrokes lingering for more of them
		// (roomAppendLinger) goes at once, so the asker is answered a linger sooner and no
		// update recorded since lingers while the answer waits.
		waits = append(waits, roomFlushWait{room: room, instance: s.instanceOf(live), classes: classes, done: s.askRoomAppends(room)})
	}
	answer := roomAnswerPart{Holds: len(waits) > 0}
	if len(waits) == 0 {
		r.send(ctx, query, answer, nil, nil)
		return
	}
	go func() {
		defer func() {
			for _, wait := range waits {
				wait.done()
			}
		}()
		flushed, cancel := s.clock.WithTimeout(ctx, r.answerWait())
		defer cancel()
		for _, wait := range waits {
			if err := awaitStored(flushed, wait.instance, wait.classes); err != nil {
				r.service.log().Warn("dispatch: a document room's updates were not stored in time to answer another process's flush; it is left unanswered",
					"room", wait.room, "asker", query.Sender, "waiting", len(wait.classes), "error", err)
				return
			}
		}
		r.send(ctx, query, answer, nil, nil)
	}()
}

// send sends answer, to query, with actors and updates, in as many parts as their size takes
// (roomAnswerPayloads), within roomSyncSendTimeout on the service's clock: the real clock in
// production, and in a test a fake the test moves, so a send it holds ends only where it moves it.
func (r *roomQueries) send(ctx context.Context, query roomQuery, answer roomAnswerPart, actors []model.Actor, updates []byte) {
	answer.ID, answer.Process = query.ID, r.service.processID
	payloads, err := roomAnswerPayloads(r.service.logger, answer, actors, base64.StdEncoding.EncodeToString(updates))
	if err != nil {
		r.service.log().Error("dispatch: encode a document room answer", slices.Concat(query.named(), []any{"error", err})...)
		return
	}
	sending, cancel := r.service.clock.WithTimeout(ctx, roomSyncSendTimeout)
	defer cancel()
	for _, payload := range payloads {
		if err := r.service.roomSyncSender.Notify(sending, documentAnswerChannel, payload); err != nil {
			if !errors.Is(err, context.Canceled) {
				r.service.log().Warn("dispatch: answer another process's document room query", slices.Concat(query.named(), []any{"asker", query.Sender, "error", err})...)
			}
			return
		}
	}
}

// named is the room the query names, or its rooms, as the attributes of a line about it.
func (q roomQuery) named() []any {
	if len(q.Rooms) > 0 {
		return []any{"rooms", q.Rooms}
	}
	return []any{"room", q.Room}
}

// roomAnswerPayloads packs answer with actors and updates (base64) into the fewest notification
// payloads each within roomSyncPayloadLimit: the actors first, whole, then the updates cut across
// as many parts as they fill, each part numbered and the last flagged. An actor whose entry alone
// does not fit is dropped with a WARN, to logger, the answering service's (logTo).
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
	// The updates field's own framing, `,"updates":""`; base64 needs no JSON escaping.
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

// unstoredSnapshot is every update live, room's resident instance, applied that has not left its
// unstored updates yet (roomInstance.unstored), after draining the room's update log
// (observeRoomDoc) so every update committed to the room by now is classified, and listed.
func (s *Service) unstoredSnapshot(room string, live *crdt.Doc) []*queuedClass {
	s.observeRoomDoc(room, live)
	instance := s.instanceOf(live)
	if instance == nil {
		return nil
	}
	return instance.unstoredUpdates()
}

// unstoredShare is what a share answers: the merge of every update live, room's resident instance,
// holds that the store may not (unstoredSnapshot), nil for none.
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

// awaitStored returns once none of classes is among instance's unstored updates any more: each
// was appended, or dropped with a room that failed (StoreUpdateStored). It looks every
// roomFlushPoll until ctx ends.
func awaitStored(ctx context.Context, instance *roomInstance, classes []*queuedClass) error {
	if instance == nil || len(classes) == 0 {
		return nil
	}
	ticker := time.NewTicker(roomFlushPoll)
	defer ticker.Stop()
	for {
		listed := instance.unstoredUpdates()
		if !slices.ContainsFunc(classes, func(class *queuedClass) bool { return slices.Contains(listed, class) }) {
			return nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
