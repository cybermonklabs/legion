package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ledgerAnnouncement struct {
	artifactID string
	head       persistence.Version
}

func (l *Ledger) deferAnnouncement(artifactID string, version persistence.Version) {
	for index := range l.announced {
		if l.announced[index].artifactID == artifactID {
			l.announced[index].head = version
			return
		}
	}
	l.announced = append(l.announced, ledgerAnnouncement{artifactID: artifactID, head: version})
}

func (l *Ledger) replacedHistory(tx pgx.Tx, artifactID string) {
	if l == nil || l.tx != tx {
		return
	}
	l.announced = slices.DeleteFunc(l.announced, func(announced ledgerAnnouncement) bool {
		return announced.artifactID == artifactID
	})
}

func (l *Ledger) announceAppends(ctx context.Context) error {
	if len(l.announced) == 0 {
		return nil
	}
	rooms := make([]string, 0, len(l.announced))
	heads := make([]int64, 0, len(l.announced))
	for _, announced := range l.announced {
		rooms = append(rooms, announced.artifactID)
		heads = append(heads, int64(announced.head))
	}
	l.announced = nil
	return write(ctx, l.tx, func(b *store.WriteBatch) error {
		b.Queue(writeRoomStateWhat+" of the documents the transaction appended to", announceAppendsStatement,
			rooms, heads).Query(func(rows pgx.Rows) error {
			var room string
			var generation, head int64
			_, err := pgx.ForEachRow(rows, []any{&room, &generation, &head}, func() error {
				l.signals = append(l.signals, headSignal(room, generation, head))
				return nil
			})
			return err
		})
		return nil
	})
}

const announceAppendsStatement = `
	with announced as (
		select room, head, position
		from unnest($1::text[], $2::bigint[]) with ordinality as appended(room, head, position)
	), state as (
		insert into doc_room_state (artifact_id, head)
		select room::uuid, head from announced
		on conflict (artifact_id) do update set head = excluded.head
		returning artifact_id, generation, head
	)
	select announced.room, state.generation, state.head
	from announced join state on state.artifact_id = announced.room::uuid
	order by announced.position`

// Commit runs the queue, commits with the written documents' rooms locked, and publishes the
// documents and the events. A write that fails rolls back the whole transaction and publishes
// nothing.
//
// The write then gives its owners back (store.LeaveOwners), and Commit reads each document again to
// tell whether the written text is still there (LostOps). It returns once it knows.
//
// A step that the transaction takes just before its COMMIT (store.BeforeCommit, the Legion fence's
// among them) can refuse the transaction. Then no COMMIT was sent, so the outcome is known: Commit
// returns the *store.BeforeCommitError that holds the step's error, the live writes are dropped, and
// no room fails. Where COMMIT itself fails without proof that nothing is stored
// (store.CommitStoredNothing), a room that went on without the write could contradict the stored
// history, so its rooms fail and load again. They fail before Commit lets go of their state: the
// rollback has already let go of the documents' locks, and a request that waited for one must not
// read a room that holds what was not stored.
func (l *Ledger) Commit(ctx context.Context) error {
	return l.CommitReading(ctx, nil)
}

// CommitReading is Commit with a last read of the written transaction before it commits. appended is the events that the
// ledger appended for its documents and publishes once it committed, each with the id that the queue gave it. An answer that
// names the events of the write names these too.
func (l *Ledger) CommitReading(ctx context.Context, read func(ctx context.Context, tx pgx.Tx, appended []model.Event) error) error {
	defer store.HoldTurn(l.tx)()
	if err := CheckTransactionSchema(ctx); err != nil {
		_ = l.writes.Tx().Rollback(ctx)
		l.Discard()
		return err
	}
	var last func(context.Context, pgx.Tx) error
	if read != nil {
		last = func(ctx context.Context, tx pgx.Tx) error { return read(ctx, tx, slices.Clone(l.events)) }
	}
	if err := l.writes.CommitReading(ctx, last); err != nil {
		return err
	}
	l.afterPublish = slices.Insert(l.afterPublish, 0, func() { events.ObserveCommitted(ctx, l.events...) })
	l.publish()
	return nil
}

// AfterPublish adds a step that Commit takes once the documents and the events of the ledger are
// published, while the write still has its turn. A write whose text is checked publishes its own events
// in a step: Commit gives the owner back before that check, so an event published after Commit could go
// out after those of the owner's next write.
func (l *Ledger) AfterPublish(step func()) {
	l.afterPublish = append(l.afterPublish, step)
}

func (l *Ledger) publishEvents() {
	if len(l.events) > 0 {
		l.service.events.PublishAt(l.committedAt, l.events...)
	}
}

// CommittedAt is events.Broker.CommitReturned at the answer of the ledger's commit, for the publish of
// the events that a caller queued on the ledger: Commit returns only after the documents' rooms took
// their updates. It is zero before the commit.
func (l *Ledger) CommittedAt() time.Time { return l.committedAt }

func (l *Ledger) commitConsuming(ctx context.Context, commit func(context.Context) error) error {
	captures := make([]roomCapture, 0, len(l.versions)+len(l.flushes)+len(l.order))
	for _, written := range l.versions {
		captures = append(captures, roomCapture{room: written.artifactID, capture: written.capture})
	}
	for _, flush := range l.flushes {
		captures = append(captures, flushCapture(flush))
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		l.service.serviceSeams.runCheckRenderingAtCommit(write)
		if len(write.updates) > 0 {
			captures = append(captures, roomCapture{room: artifactID, capture: authorCapture{state: write.state}, shadow: write.newShadow()})
		}
	}
	for index := range l.closing {
		prepared := &l.closing[index]
		captures = append(captures, roomCapture{room: prepared.settlement.room, capture: authorCapture{state: prepared.settlement.state}, close: prepared})
	}
	defer func() {
		resolveInFlightRuns(l.inFlight, false)
		l.inFlight = nil
	}()
	l.takeRoomCursors()
	err := l.service.commitConsuming(ctx, l.stampingCommit(l.service.hooks.loseAnswer(l.order, commit)), captures, func(err error) []roomFailure {
		if store.CommitStoredNothing(err) || errors.Is(err, pgx.ErrTxCommitRollback) || IsTransactionSchemaChanged(err) {
			l.forgetOwnerTakes()
		}
		l.ownerTakes = nil
		l.endRebuilds()
		return l.failures(err)
	})
	if err == nil {
		resolveInFlightRuns(l.inFlight, true)
		l.inFlight = nil
	}
	l.service.serviceSeams.runAfterLiveCommit(l.order, err)
	l.versions = nil
	if err != nil {
		switch {
		case IsTransactionSchemaChanged(err):
			_ = l.tx.Rollback(ctx)
			l.release()
		case store.CommitStoredNothing(err):
			l.release()
		default:
			l.finishLiveWrites()
		}
		l.flushes = nil
		return err
	}
	for _, flush := range l.flushes {
		if flush.storedContentChange() {
			l.service.scheduleSettleAfterAppend(flush.room)
		}
	}
	l.noteAppended()
	l.publishSignals()
	l.countLeftIndexes()
	l.flushes = nil
	l.creditRooms()
	l.logUploads()
	for _, prepared := range l.closing {
		prepared.settlement.reconciliation.logWritten(l.service, prepared.settlement.room)
	}
	return nil
}

func (l *Ledger) stampingCommit(commit func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := commit(ctx); err != nil {
			return err
		}
		l.committedAt = l.service.events.CommitReturned()
		return nil
	}
}

type uploadOrphans struct {
	artifactID string
	orphans    int
}

func (l *Ledger) uploaded(artifactID string, orphans int) {
	if l == nil {
		return
	}
	l.uploads = append(l.uploads, uploadOrphans{artifactID: artifactID, orphans: orphans})
}

func (l *Ledger) logUploads() {
	uploads := l.uploads
	l.uploads = nil
	for _, upload := range uploads {
		l.service.log().Info("dispatch: an upload orphaned the open anchors of blocks its comparisons' bounds left undecided",
			"artifact", upload.artifactID, "orphans", upload.orphans)
	}
}

func (l *Ledger) noteAppended() {
	for _, artifactID := range l.order {
		if versions := l.live[artifactID].versions; len(versions) > 0 {
			l.service.noteStoredUpdates(artifactID, int64(versions[len(versions)-1]))
		}
	}
	for _, flush := range l.flushes {
		if appended := flush.appended(nil); len(appended) > 0 {
			l.service.noteStoredUpdates(flush.room, int64(appended[len(appended)-1]))
		}
	}
}

func (l *Ledger) takeRoomCursors() {
	for _, flush := range l.flushes {
		l.inFlight = recordInFlightRun(l.inFlight, flush.cursor, flush.appended(nil), inFlightHeld)
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.point.cursor != nil && write.point.cursor.historyGeneration() == write.generation {
			l.inFlight = recordInFlightRun(l.inFlight, write.point.cursor, write.versions, inFlightUnpublished)
		}
		l.inFlight = append(l.inFlight, l.service.tookResidentVersions(artifactID, write.generation, write.versions)...)
	}
}

type roomCapture struct {
	room    string
	capture authorCapture
	flush   *RoomFlush
	shadow  *roomShadow
	close   *preparedClose
}

func flushCapture(flush *RoomFlush) roomCapture {
	return roomCapture{room: flush.room, capture: authorCapture{state: flush.state}, flush: flush}
}

type roomFailure struct {
	attempt *store.Attempt
	room    string
	state   *roomState
	cause   error
}

func (s *Service) commitConsuming(ctx context.Context, commit func(context.Context) error, captures []roomCapture, ended func(error) []roomFailure) error {
	sorted := slices.Clone(captures)
	slices.SortStableFunc(sorted, func(a, b roomCapture) int { return strings.Compare(a.room, b.room) })
	locked := make([]roomCapture, 0, len(sorted))
	holds := func(state *roomState) bool {
		return slices.ContainsFunc(locked, func(held roomCapture) bool { return held.capture.state == state })
	}
	for _, written := range sorted {
		if state := written.capture.state; state != nil && !holds(state) {
			state.mu.Lock()
			locked = append(locked, written)
		}
	}
	err := commit(ctx)
	var unlanded []*UpdateCredit
	var dropped []*roomShadow
	if err == nil {
		for _, written := range captures {
			written.capture.consumeLocked()
			if written.flush != nil {
				unlanded = append(unlanded, written.flush.markStored(holds)...)
				if state := written.capture.state; state != nil {
					dropped = append(dropped, state.dropDrainedShadowLocked())
				}
			}
			if written.shadow != nil {
				s.installShadowLocked(written.room, written.capture.state, written.shadow)
			}
			if written.close != nil {
				written.close.consumeLocked()
			}
		}
	}
	var replaced []roomFailure
	if ended != nil {
		for _, failure := range ended(err) {
			if !holds(failure.state) || failure.state.released {
				replaced = append(replaced, failure)
				continue
			}
			s.failRoomLockedOf(failure.attempt, failure.room, failure.state, failure.cause)
		}
	}
	for _, held := range locked {
		s.unlockState(held.room, held.capture.state)
	}
	if err != nil {
		for _, held := range locked {
			s.runAfterCommitFailed(held.room)
		}
	}
	for _, failure := range replaced {
		s.failRoomOf(failure.attempt, failure.room, failure.cause)
	}
	for _, shadow := range dropped {
		shadow.release()
	}
	for _, credit := range unlanded {
		credit.landed()
	}
	return err
}

func (l *Ledger) commitWrites(ctx context.Context) error {
	if err := l.recordSettlementCredit(ctx); err != nil {
		return err
	}
	return l.announceAppends(ctx)
}

func (l *Ledger) publish() {
	var published []publishedWrite
	defer func() {
		for _, write := range published {
			if !write.finished {
				l.service.finishPublished(write)
			}
		}
	}()
	for _, artifactID := range l.order {
		if write := l.live[artifactID]; !write.finished {
			if shown, ok := l.service.publishLiveWrite(write); ok {
				published = append(published, shown)
			}
		}
	}
	l.publishEvents()
	for _, room := range l.owedSettlements {
		l.service.scheduleSettle(room)
	}
	for _, step := range l.afterPublish {
		step()
	}
	store.LeaveOwners(l.tx)
	for _, write := range published {
		l.service.checkPublished(write)
	}
}

func (l *Ledger) failures(cause error) []roomFailure {
	if cause == nil || store.CommitStoredNothing(cause) {
		return nil
	}
	var failures []roomFailure
	for _, flush := range l.flushes {
		if write := l.live[flush.room]; len(flush.versions) > 0 && (write == nil || len(write.updates) == 0) {
			failures = append(failures, roomFailure{attempt: l.attempt, room: flush.room, state: flush.state, cause: fmt.Errorf("commit flushed document updates: %w", cause)})
		}
	}
	for _, artifactID := range l.order {
		if write := l.live[artifactID]; len(write.updates) > 0 {
			failures = append(failures, roomFailure{attempt: l.attempt, room: artifactID, state: write.state, cause: fmt.Errorf("commit live document write: %w", cause)})
		}
	}
	return failures
}

func (l *Ledger) finishLiveWrites() {
	for _, artifactID := range l.order {
		l.service.finishLiveWrite(l.live[artifactID])
	}
}
