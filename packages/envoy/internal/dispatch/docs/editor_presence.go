package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/poolguard"
)

// Editor presence is how every envoy-dispatch process learns how many people edit a document on
// any of them: each process writes, for each room it holds, one
// document_room_editors row for each distinct actor holding an editing socket there
// (roomConnection.editing), and EditorCount reads the rows of every process. The writer is
// state-based: a change of a room's editors marks the room dirty, and the writer's one loop
// writes each dirty room's whole set in one statement. A statement-level trigger on the table
// announces each document whose rows an insert or a delete touched on dispatch_document_editors
// (migration 20261204154738), which wakes the document's watches (WatchDocument).
const (
	// editorHeartbeat is how often the presence writer stamps seen_at on every row of this
	// process.
	editorHeartbeat = 5 * time.Second
	// editorLiveWindow is how fresh a row's seen_at must be for EditorCount to count it, and how
	// often the presence writer writes every room's whole set again, which repairs a row the
	// database lost, and prunes while it holds editors or rows.
	editorLiveWindow = 15 * time.Second
	// editorPruneAge is how old a row's seen_at must be, whichever process wrote it, before the
	// presence writer deletes it: what a process killed without its Shutdown left behind.
	editorPruneAge = 10 * time.Minute
	// editorFlushLinger is how long the writer waits after a room turns dirty before it writes, so
	// the joins and leaves of one moment, a reconnect's leave and join above all, are one write.
	editorFlushLinger = 50 * time.Millisecond
	// editorRetryFirst and editorRetryMost bound the wait before a room whose write failed is
	// tried again, each room on a backoff of its own, doubling from the first to the most with
	// each failure of that room's write.
	editorRetryFirst = time.Second
	editorRetryMost  = 30 * time.Second
	// editorStatementTimeout bounds each statement of the writer, so a database that stopped
	// answering costs a try and not the loop.
	editorStatementTimeout = 5 * time.Second
)

// countEditorsSQL is EditorCount's one query: null while a live process of an earlier build
// serves - a server_processes row with no row in server_process_room_editors - else the distinct
// actors of the document's fresh rows. $2 is processes.LiveWindow and $3 editorLiveWindow, each
// in seconds, on the database's clock.
const countEditorsSQL = `
	select case when exists (
		select from server_processes p
		where p.heartbeat_at > now() - make_interval(secs => $2)
			and not exists (select from server_process_room_editors r where r.instance = p.instance)
	) then null else (
		select count(*)::int from (
			select distinct actor_kind, actor_id from document_room_editors
			where artifact_id = $1 and seen_at > now() - make_interval(secs => $3)
		) as editors
	) end`

// EditorCount is how many people edit artifactID's document on any process. It is nil, not
// known, while any server_processes row whose heartbeat is within processes.LiveWindow of the
// database's now() has no row in server_process_room_editors: a process of an earlier build,
// which reports no editors, since the statement that admits a process of this build writes that
// row beside its server_processes row (processes' admit, migration 20261204154738); else
// count(distinct (actor_kind, actor_id)) over the document's document_room_editors rows whose
// seen_at is within editorLiveWindow of now(). An empty fleet, a service with no registration,
// counts as complete. It is one query.
func (s *Service) EditorCount(ctx context.Context, artifactID string) (*int, error) {
	if s.store == nil {
		return nil, errors.New("count a document's editors: the document service has no store")
	}
	var count *int
	if err := s.queryFrom(ctx).QueryRow(ctx, countEditorsSQL, artifactID,
		processes.LiveWindow.Seconds(), editorLiveWindow.Seconds()).Scan(&count); err != nil {
		return nil, fmt.Errorf("count the editors of document %s: %w", artifactID, err)
	}
	return count, nil
}

// roomEditors is the set the presence writer writes for room on this process: the distinct
// actors of its editing sockets (roomState.editors), sorted by actor. A room with no record here
// has none.
func (s *Service) roomEditors(room string) []model.Actor {
	return s.actorsOf(room, (*roomState).editors)
}

func (s *Service) hasEditors(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	for _, connection := range state.connected {
		if connection.editing() {
			return true
		}
	}
	return false
}

// noteEditorsLocked marks room dirty for the presence writer when one of its connections went
// from editing to not, or back (roomConnection.editing). The caller holds the room's state.
func (s *Service) noteEditorsLocked(room string, was, is bool) {
	if was != is {
		s.presence.markDirty(room)
	}
}

// editorPresence is this process's writer of its document_room_editors rows: the set of rooms
// marked dirty since their last write, and the loop that writes them (run). New starts it and
// Shutdown stops it, then deletes this process's rows (stop). A service with no store has none,
// and every method is a no-op on nil.
type editorPresence struct {
	service *Service
	mu      sync.Mutex
	dirty   map[string]struct{}
	stopped bool
	// wake holds a token while dirty may hold a room the loop has not taken.
	wake chan struct{}
	// written is the rooms whose last write that landed left this process rows, which the
	// heartbeat stamps and the resync writes again; only the loop reads and writes it.
	written map[string]struct{}
	// failing is the rooms whose last write failed, each with its own backoff and the timer that
	// marks it dirty again once that backoff's wait has passed (retryLater); only the loop reads
	// and writes it.
	failing  map[string]*roomRetry
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

// roomRetry is a room whose last write failed: the backoff of its next try, and the timer that
// marks it dirty for that try.
type roomRetry struct {
	backoff duty.Backoff
	timer   *time.Timer
}

// startEditorPresence starts service's presence writer, unless the service has no store to write
// to.
func startEditorPresence(service *Service) *editorPresence {
	if service.store == nil || service.store.Pool == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	presence := &editorPresence{
		service: service,
		dirty:   make(map[string]struct{}),
		written: make(map[string]struct{}),
		failing: make(map[string]*roomRetry),
		wake:    make(chan struct{}, 1),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go presence.run(ctx)
	return presence
}

// markDirty has the writer write room's whole set again. A stopped writer takes no room.
func (p *editorPresence) markDirty(room string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.dirty[room] = struct{}{}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// run is the writer's loop until ctx ends: it writes the dirty rooms editorFlushLinger after the
// first of them turned dirty, stamps this process's rows every editorHeartbeat, and every
// editorLiveWindow marks every room it holds editors of or has rows of dirty and, where it marked
// one, prunes the rows every process left editorPruneAge ago. A process that holds no editor and
// no row makes no statement. A room whose write failed is tried again at its retry (retryLater)
// or at its next change, whichever comes first, and the other rooms are written as they turn
// dirty meanwhile.
func (p *editorPresence) run(ctx context.Context) {
	defer close(p.done)
	defer func() {
		for _, retry := range p.failing {
			retry.timer.Stop()
		}
	}()
	heartbeat := time.NewTicker(editorHeartbeat)
	defer heartbeat.Stop()
	resync := time.NewTicker(editorLiveWindow)
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			p.stamp(ctx)
			continue
		case <-resync.C:
			if p.markHeldRooms() {
				p.prune(ctx)
			}
		case <-p.wake:
			linger := time.NewTimer(editorFlushLinger)
			select {
			case <-ctx.Done():
				linger.Stop()
				return
			case <-linger.C:
			}
		}
		p.flush(ctx)
	}
}

// flush writes every dirty room's whole set, each in a statement of its own. A room whose write
// failed is tried again later (retryLater), and one whose write landed is no longer failing.
func (p *editorPresence) flush(ctx context.Context) {
	p.mu.Lock()
	rooms := p.dirty
	p.dirty = make(map[string]struct{})
	p.mu.Unlock()
	for room := range rooms {
		holds, err := p.write(ctx, room)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.service.log().Warn("dispatch: write a document room's editors; the room is written again at its retry or its next change",
				"room", room, "error", err)
			p.retryLater(room)
			continue
		}
		if retry := p.failing[room]; retry != nil {
			retry.timer.Stop()
			delete(p.failing, room)
		}
		if holds {
			p.written[room] = struct{}{}
		} else {
			delete(p.written, room)
		}
	}
}

// retryLater marks room dirty again once the wait of its own backoff has passed: editorRetryFirst
// after its first failure, doubling with each failure after to editorRetryMost. A change of the
// room before then has it written at once (markDirty), and a failure of that write moves the
// retry on by the next wait.
func (p *editorPresence) retryLater(room string) {
	retry := p.failing[room]
	if retry == nil {
		retry = &roomRetry{backoff: duty.Backoff{First: editorRetryFirst, Max: editorRetryMost}}
		p.failing[room] = retry
	} else {
		retry.timer.Stop()
	}
	retry.timer = time.AfterFunc(retry.backoff.Next(), func() { p.markDirty(room) })
}

// writeRoomEditorsSQL writes one room's whole set for one process in one statement: it deletes
// the process's rows of the room the set does not hold and inserts the ones it lacks, leaving a
// row it keeps as it stands, its seen_at the heartbeat's to move. $1 is the room, $2 the process,
// and $3 and $4 the set's kinds and ids.
const writeRoomEditorsSQL = `
	with editors as (
		select editor.kind, editor.id from unnest($3::text[], $4::text[]) as editor(kind, id)
	), gone as (
		delete from document_room_editors kept
		where kept.artifact_id = $1::uuid and kept.process = $2::uuid
			and not exists (select from editors where editors.kind = kept.actor_kind and editors.id = kept.actor_id)
	)
	insert into document_room_editors (artifact_id, process, actor_kind, actor_id)
	select $1::uuid, $2::uuid, editors.kind, editors.id from editors
	on conflict (artifact_id, process, actor_kind, actor_id) do nothing`

// write writes room's whole set (roomEditors) and reports whether it left the room any row. A room
// whose name is no document's id, which no document socket opens, holds no editor and has no row
// to write.
func (p *editorPresence) write(ctx context.Context, room string) (holds bool, err error) {
	if _, err := uuid.Parse(room); err != nil {
		return false, nil
	}
	editors := p.service.roomEditors(room)
	kinds, ids := make([]string, 0, len(editors)), make([]string, 0, len(editors))
	for _, editor := range editors {
		kinds, ids = append(kinds, editor.Kind), append(ids, editor.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, editorStatementTimeout)
	defer cancel()
	if _, err := p.service.store.Pool.Exec(ctx, writeRoomEditorsSQL, room, p.service.processID, kinds, ids); err != nil {
		return false, err
	}
	return len(editors) > 0, nil
}

// stamp is the heartbeat: every row of this process is seen now. A process whose writes left it
// no row has none to stamp.
func (p *editorPresence) stamp(ctx context.Context) {
	if len(p.written) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, editorStatementTimeout)
	defer cancel()
	if _, err := p.service.store.Pool.Exec(ctx,
		`update document_room_editors set seen_at = now() where process = $1::uuid`, p.service.processID); err != nil && ctx.Err() == nil {
		p.service.log().Warn("dispatch: stamp this process's document editor rows", "error", err)
	}
}

// markHeldRooms marks dirty every room this process holds an editor of and every room its writes
// left rows of, so the next pass writes each one's whole set again: a row the database lost comes
// back, and a row of a room that has no editor here any more goes. A room whose write failed is
// left to its retry (retryLater). It reports whether it marked any room.
func (p *editorPresence) markHeldRooms() bool {
	marked := false
	p.service.rooms.Range(func(key, _ any) bool {
		if room := key.(string); p.failing[room] == nil && p.service.hasEditors(room) {
			p.markDirty(room)
			marked = true
		}
		return true
	})
	for room := range p.written {
		if p.failing[room] == nil {
			p.markDirty(room)
			marked = true
		}
	}
	return marked
}

// prune deletes every row, whichever process wrote it, last seen editorPruneAge ago. A process
// prunes at each editorLiveWindow while it holds an editor or a row (markHeldRooms), whether or
// not a stale row stands, so it reads first and deletes only once the read finds one: a prune with
// nothing to delete writes nothing. A process with neither prunes nothing and reads nothing, so an
// idle one makes no statement: the rows a killed process left stop counting once editorLiveWindow
// passes (EditorCount), and go at the next prune of a process that holds an editor or a row.
func (p *editorPresence) prune(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, editorStatementTimeout)
	defer cancel()
	age := editorPruneAge.Seconds()
	var stale bool
	err := p.service.store.Pool.QueryRow(ctx,
		`select exists (select from document_room_editors where seen_at < now() - make_interval(secs => $1))`, age).Scan(&stale)
	if err == nil && stale {
		_, err = p.service.store.Pool.Exec(ctx,
			`delete from document_room_editors where seen_at < now() - make_interval(secs => $1)`, age)
	}
	if err != nil && ctx.Err() == nil {
		p.service.log().Warn("dispatch: prune the document editor rows of processes gone", "error", err)
	}
}

// editorShutdownTimeout bounds Shutdown's delete of this process's rows, which runs whether or not
// Shutdown's own deadline has passed: rows left behind count for editorLiveWindow more.
const editorShutdownTimeout = 2 * time.Second

// stop ends the writer's loop, waits for it, and deletes every row of this process: a graceful
// stop's editors leave the count at once. A process whose writes left it no row has none to
// delete. It is Shutdown's, and only its first call does anything.
func (p *editorPresence) stop(ctx context.Context) {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		p.mu.Lock()
		p.stopped = true
		p.mu.Unlock()
		p.cancel()
		<-p.done
		if len(p.written) == 0 {
			return
		}
		deleting, cancel := context.WithTimeout(context.WithoutCancel(ctx), editorShutdownTimeout)
		defer cancel()
		if _, err := p.service.store.Pool.Exec(deleting,
			`delete from document_room_editors where process = $1::uuid`, p.service.processID); err != nil {
			p.service.log().Warn("dispatch: delete this process's document editor rows at shutdown", "error", err)
		}
	})
}
