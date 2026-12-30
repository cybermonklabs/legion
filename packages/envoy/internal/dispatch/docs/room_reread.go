package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	roomRereadInterval = 10 * time.Second
	roomWorkLimit      = 1_024
	lockWaitPlaces     = 8
	lockRetryPlaces    = 6
	lockWaitSlice      = 10 * time.Millisecond
	lockWaitSliceMax   = 2 * time.Second
)

const currentRoomsStatement = `
	select room.id::text,
	       a.id is not null
	           and not exists (select 1 from artifact_deletions d where d.artifact_id = room.id and d.deleted_at is not null)
	           and not exists (select 1 from artifact_retirements r where r.artifact_id = room.id),
	       i.closed_at is null,
	       coalesce(checkpoint.ceiling, (select max(u.version) from doc_updates u where u.artifact_id = room.id), 0),
	       coalesce(state.generation, 0),
	       coalesce(state.owner::text, ''),
	       coalesce(state.owner_fence, 0),
	       coalesce((select min(u.version) from doc_updates u where u.artifact_id = room.id), 0)
	from unnest($1::uuid[]) as room(id)
	left join artifacts a on a.id = room.id
	left join issues i on i.key = a.issue_key
	left join doc_room_state state on state.artifact_id = room.id
	left join doc_checkpoints checkpoint on checkpoint.artifact_id = room.id`

type currentRoom struct {
	roomowner.Standing
	stands  bool
	open    bool
	history historyHead
	oldest  int64
}

type roomWorkKey struct {
	room  string
	issue string
}

type roomWork struct {
	removed bool
	behind  bool
	folded  bool
	head    int64
	read    issueRead
}

func mergeRoomWork(waiting, next roomWork) roomWork {
	merged := roomWork{
		removed: waiting.removed || next.removed,
		behind:  waiting.behind || next.behind,
		folded:  waiting.folded || next.folded,
		head:    max(waiting.head, next.head),
		read:    waiting.read,
	}
	if next.read.at.After(waiting.read.at) {
		merged.read = next.read
	}
	return merged
}

type roomReread struct {
	service   *Service
	asked     chan struct{}
	started   atomic.Bool
	work      *roomwork.Queue[roomWorkKey, roomWork]
	keeper    *roomKeeper
	lockWaits *semaphore.Weighted
	retries   *semaphore.Weighted
}

func newRoomReread(service *Service) *roomReread {
	r := &roomReread{
		service: service, asked: make(chan struct{}, 1), keeper: newRoomKeeper(service),
		lockWaits: semaphore.NewWeighted(lockWaitPlaces),
		retries:   semaphore.NewWeighted(lockRetryPlaces),
	}
	r.work = roomwork.New(roomWorkLimit, mergeRoomWork, r.perform)
	return r
}

func (r *roomReread) start() (run func(ctx context.Context)) {
	r.started.Store(true)
	ticker := clock.NewTicker(r.service.clock, roomRereadInterval, false)
	return func(ctx context.Context) {
		defer ticker.Stop()
		var working sync.WaitGroup
		defer working.Wait()
		working.Go(func() { r.work.Run(ctx) })
		working.Go(func() { r.keeper.run(poolguard.ForConcurrentWorker(ctx)) })
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.asked:
				r.pass(ctx)
			case <-ticker.C():
				ticker.Took()
				r.pass(ctx)
				ticker.Next()
			}
		}
	}
}

func (r *roomReread) ask() {
	select {
	case r.asked <- struct{}{}:
	default:
	}
}

func (r *roomReread) issueChanged(_ context.Context, issue string) {
	r.put(roomWorkKey{issue: issue}, roomWork{})
}

func (r *roomReread) roomRemoved(_ context.Context, room string) {
	r.put(roomWorkKey{room: room}, roomWork{removed: true})
}

func (r *roomReread) put(key roomWorkKey, work roomWork) {
	if !r.work.Put(key, work) {
		r.ask()
	}
}

func (r *roomReread) pass(ctx context.Context) {
	service := r.service
	if service.roomFaults.RereadOff() {
		return
	}
	started := time.Now()
	rooms, err := service.readCurrentRooms(ctx, service.store.Pool, service.currentRoomNames())
	if err != nil {
		if ctx.Err() == nil {
			service.log().Error("dispatch: reread the stored state of this process's document rooms; the next interval tries again", "error", err)
		}
		return
	}
	r.keeper.reread(slices.Clone(rooms))
	for _, room := range rooms {
		work, due := service.roomWorkOf(room, started)
		if !due {
			continue
		}
		if err := r.work.PutWait(ctx, roomWorkKey{room: room.Room}, work); err != nil {
			return
		}
	}
}

func (r *roomReread) readAtLoad(ctx context.Context, q store.Queryer, room string, issue issueRead) (read issueRead, gone bool, err error) {
	if !r.started.Load() {
		return issue, false, nil
	}
	started := time.Now()
	rooms, err := r.service.readCurrentRooms(ctx, q, []string{room})
	if err != nil {
		if ctx.Err() == nil {
			r.service.log().Warn("dispatch: reread a document's stored state as its room loads; the next interval tries again", "room", room, "error", err)
		}
		return issue, false, nil
	}
	for _, current := range rooms {
		if !current.stands {
			if socketAdmissionOf(ctx) != nil {
				return issue, true, fmt.Errorf("%w: the document was removed or retired while its room loaded", ErrServiceUnavailable)
			}
			gone = true
			continue
		}
		changed := current.open != issue.open
		issue = issueRead{open: current.open, at: started}
		if changed {
			r.put(roomWorkKey{room: room}, roomWork{read: issue})
		}
		r.keeper.loaded(current)
	}
	return issue, gone, nil
}

func (r *roomReread) perform(ctx context.Context, key roomWorkKey, work roomWork) {
	service := r.service
	ctx = poolguard.ForConcurrentWorker(ctx)
	if key.issue != "" {
		service.issueOpenChanged(ctx, key.issue)
		return
	}
	if work.behind {
		service.noteOwnedUpdates(key.room, work.head)
		service.catchUps.catchUpFor(ctx, key.room, catchUpSwept)
	}
	if work.folded {
		service.reviseRoomCharge(ctx, key.room)
	}
	if work.removed {
		service.documentRemoved(ctx, key.room)
	}
	if !work.read.at.IsZero() {
		service.setRoomIssueOpen(ctx, key.room, work.read, false)
	}
}

func (s *Service) documentRemoved(ctx context.Context, room string) {
	if err := s.closeRemovedRoom(ctx, room); err != nil && ctx.Err() == nil {
		s.log().Error("dispatch: close the editor room of a removed document", "artifact", room, "error", err)
	}
}

func (s *Service) closeRemovedRoom(ctx context.Context, room string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.roomHeld(room) {
		return nil
	}
	var owner artifactOwner
	var ownerErr error
	return s.roomReread.underLock(ctx, func(tx pgx.Tx) error {
		owner, _, ownerErr = lockArtifactOwner(ctx, tx, room)
		if errors.Is(ownerErr, pgx.ErrNoRows) {
			return nil
		}
		return ownerErr
	}, func(tx pgx.Tx) error {
		return s.closeDeletedRoomLocked(ctx, tx, room, owner, ownerErr)
	})
}

func (r *roomReread) underLock(ctx context.Context, lock, held func(tx pgx.Tx) error) error {
	return roomwork.Wait(ctx, func() error {
		for wait := lockWaitSlice; ; wait = min(2*wait, lockWaitSliceMax) {
			if locked, err := r.tryUnderLock(ctx, wait, lock, held); locked || err != nil {
				return err
			}
		}
	})
}

func (r *roomReread) tryUnderLock(ctx context.Context, wait time.Duration, lock, held func(tx pgx.Tx) error) (locked bool, err error) {
	if wait > lockWaitSlice {
		if err := r.retries.Acquire(ctx, 1); err != nil {
			return false, err
		}
		defer r.retries.Release(1)
	}
	if err := r.lockWaits.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.lockWaits.Release(1)
	tx, err := r.service.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", wait.Milliseconds())); err != nil {
		return false, fmt.Errorf("bound a wait for a document's lock: %w", err)
	}
	err = lock(tx)
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, held(tx)
}

func (s *Service) waitRoomSettlement(ctx context.Context, room string) error {
	return s.roomReread.underLock(ctx, func(tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(pgx.Tx) error { return nil })
}

type roomKeeper struct {
	service *Service
	wake    chan struct{}

	mu       sync.Mutex
	arriving map[string]currentRoom
	held     []currentRoom
	full     bool
}

func newRoomKeeper(service *Service) *roomKeeper {
	return &roomKeeper{service: service, wake: make(chan struct{}, 1), arriving: map[string]currentRoom{}}
}

func (k *roomKeeper) loaded(room currentRoom) {
	k.mu.Lock()
	if len(k.arriving) < roomWorkLimit {
		k.arriving[room.Room] = room
	}
	k.mu.Unlock()
	k.signal()
}

func (k *roomKeeper) reread(rooms []currentRoom) {
	k.mu.Lock()
	k.held, k.full = rooms, true
	k.mu.Unlock()
	k.signal()
}

func (k *roomKeeper) signal() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *roomKeeper) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-k.wake:
		}
		k.mu.Lock()
		arriving, held, full := k.arriving, k.held, k.full
		k.arriving, k.held, k.full = map[string]currentRoom{}, nil, false
		k.mu.Unlock()
		if len(arriving) > 0 {
			k.keep(ctx, slices.Collect(maps.Values(arriving)), func(string) bool { return true })
		}
		if full {
			held = slices.DeleteFunc(held, func(room currentRoom) bool {
				return !room.stands || k.service.srv.GetDoc(room.Room) == nil
			})
			k.keep(ctx, held, func(room string) bool {
				return k.service.roomLoadedHere(room) || k.service.compacting(room)
			})
		}
	}
}

func (k *roomKeeper) keep(ctx context.Context, rooms []currentRoom, busy func(room string) bool) {
	heads := make(map[string]int64, len(rooms))
	standings := make([]roomowner.Standing, 0, len(rooms))
	for _, room := range rooms {
		heads[room.Room] = room.history.head
		standings = append(standings, room.Standing)
	}
	taken, err := k.service.roomOwners.Keep(ctx, k.service.store.Pool, standings, busy)
	for _, room := range taken {
		k.service.noteStoredUpdates(room, heads[room])
	}
	if err != nil && ctx.Err() == nil {
		k.service.log().Warn("dispatch: keep the ownership of this process's document rooms; the next interval tries again", "error", err)
	}
}

func (s *Service) noteOwnedUpdates(room string, head int64) {
	if s.roomOwners.Owns(room) {
		s.noteStoredUpdates(room, head)
	}
}

func (s *Service) compacting(room string) bool {
	q := s.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.current != nil && q.current.room == room
}

func (s *Service) roomWorkOf(room currentRoom, started time.Time) (work roomWork, due bool) {
	if !room.stands {
		return roomWork{removed: true}, s.roomHeld(room.Room)
	}
	work = roomWork{behind: s.roomOff(room), folded: s.foldedSinceCharged(room.Room, room.oldest), head: room.history.head}
	if read := (issueRead{open: room.open, at: started}); !s.recordStandingIssue(room.Room, read) {
		work.read = read
	}
	return work, work.behind || work.folded || !work.read.at.IsZero()
}

func (s *Service) recordStandingIssue(room string, read issueRead) (stands bool) {
	value, recorded := s.rooms.Load(room)
	if !recorded {
		return true
	}
	state := value.(*roomState)
	if !state.mu.TryLock() {
		return false
	}
	if state.released {
		state.mu.Unlock()
		return false
	}
	defer s.unlockState(room, state)
	if state.closed == read.open {
		return false
	}
	for _, admission := range state.issueAdmissions {
		if admission.open != read.open {
			return false
		}
	}
	state.recordIssueLocked(read)
	return true
}

func (s *Service) roomOff(room currentRoom) bool {
	live := s.srv.GetDoc(room.Room)
	if live == nil {
		return false
	}
	cursor := s.cursorOf(live)
	return cursor != nil && roomOffHistory(cursor.stand(), room.history)
}

func (s *Service) currentRoomNames() []string {
	names := map[string]struct{}{}
	for _, room := range s.residentLoadedRooms() {
		names[room] = struct{}{}
	}
	s.rooms.Range(func(key, _ any) bool {
		names[key.(string)] = struct{}{}
		return true
	})
	return slices.Collect(maps.Keys(names))
}

func (s *Service) readCurrentRooms(ctx context.Context, q store.Queryer, names []string) ([]currentRoom, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, currentRoomsStatement, names)
	if err != nil {
		return nil, fmt.Errorf("read the current rooms' stored state: %w", err)
	}
	rooms, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (currentRoom, error) {
		var room currentRoom
		err := row.Scan(&room.Room, &room.stands, &room.open, &room.history.head, &room.history.generation, &room.Owner, &room.Fence, &room.oldest)
		return room, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the current rooms' stored state: %w", err)
	}
	return rooms, nil
}
