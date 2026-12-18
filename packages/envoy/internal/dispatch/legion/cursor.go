package legion

// cursor.go holds the intake's cursor of one project: the cursor type, which is
// legion_event_cursors' row, and what it says of a message and of a read (follows, forgets, drops,
// finishesUnapplied, marks, holdsStore, ofRun, ofOtherRun, sharesRun, heldBy, releases, passedRun,
// skips and the rest); the cursor a whole read leaves (cursor.afterRead), and the one a write of
// the setting resets it to (cursor.reset, resetCursor), with the helpers of the row's arrays
// (with, marked, without, owedSince); and the row's columns, its reads and its writes
// (cursorColumns, cursorQuery, lockedCursorQuery, scanCursor, writeCursor and the narrow writes
// beside it, endHold, writeSkipped and writeReadStart; readPosition, Intake.position,
// lockPosition, lockCursor, and moveCursor, the one move of where the cursor stands). The read
// rule every call for a whole read decides by, what it owes on the row, and what a whole read
// comes to on the cursor (cursor.outcomeOf, cursor.keeps) are in read_rule.go.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// cursor is one project's legion_event_cursors row: how far its observations have followed its
// daemon (migration 20261118212431). exists is false for a project with no row.
type cursor struct {
	exists   bool
	stateURL string
	run      *string
	lastSeq  *int64
	// streamSeq is a sequence of the notification stream such that every state message of the
	// cursor's store past lastSeq is stored after it (migration 20261212184321), from which the
	// intake reads those messages back in their order (Intake.fill), and nil where the cursor names
	// none: a batch that moves the cursor with a message at stream sequence q moves it to q where it
	// stands below (takeMessage, moveCursor), and a whole read that moves the cursor sets it to the
	// latest of the read's floor, the least stream end the project's reads read before their requests
	// since the baseline last moved (wholeRead.floor), the last message its replay recorded or passed
	// as the snapshot's (replayResult.floor) and, in the same store, the position the cursor had, nil
	// where none of them is known (afterRead). A write of the setting that resets the cursor clears
	// it (reset), and so does the column's trigger for a write of an earlier build that takes
	// lastSeq back or changes the store or the daemon followed with no word of streamSeq; a write of
	// this build that names the position the trigger cleared writes it again (writeCursor).
	// streamSubject is the state lane the cursor's store publishes on, the subject of the message
	// that set streamSeq last, which a fill no message calls for reads (Intake.startingPoint); nil
	// for none, where such a fill reads every state lane. A good read that moves the cursor keeps it
	// only where it finds the daemon and the store the cursor held.
	streamSeq     *int64
	streamSubject *string
	// unplacedSeq is the stream position a whole read's replay gave a cursor whose baseline the
	// stream did not place, as it recorded a message under that baseline (cursorMove.unplaced;
	// migration 20261215052812), nil for none. It counts while streamSeq equals it (marked,
	// baselineUnplaced). Every move of the cursor writes it (moveCursor), so a move never leaves it
	// on a position it did not mark. A whole read that moves the cursor clears it (afterRead), as a
	// write of the setting that resets the cursor does (reset), and the trigger of migration
	// 20261215052812 clears it where a write of an earlier build, which never names it, moves the
	// baseline.
	unplacedSeq *int64
	// readReasons is every reason a whole read is owed for, in the order they called for it (owe),
	// and empty while none is owed (readOwed); what a read's record leaves in it is afterRead's
	// rule. lastReadStartedAt is when the project's newest whole read began, whatever its reason
	// and whatever it came to: the next read waits ReadRetryAfter after it (readDueIn). Every whole
	// read writes it before it calls the daemon (Intake.readWhole), so a read that a stop of the
	// intake cuts short keeps its start, and the read's record writes it again (recordWhole). A
	// write of the setting does not reset it, so it holds across a write's reset of the cursor. It
	// is nil only for a project with no whole read begun since its cursor was created.
	// readHolder is the stream sequence of the message that holds the owed read (readFor), and nil
	// where no message holds it. readHolds is how many times that message has gone back holding the
	// read (stateMaxHolds), and 0 where no message holds it.
	readReasons       []string
	lastReadStartedAt *time.Time
	readHolder        *int64
	readHolds         int
	// skippedStateIDs and skippedSeqs are, pair by pair, a store and the highest sequence of a
	// message of that store that judgeCrowded acknowledged unapplied past stateMaxWaiting (skips),
	// the store skipped last at the end, maxSkippedStores at the most. Every whole read empties
	// both as it begins (writeReadStart), and every write that resets the cursor empties them
	// (reset). What a read's record owes for what they hold, and whether it empties them, is
	// afterRead's rule.
	skippedStateIDs []string
	skippedSeqs     []int64
	// stateID is the store the cursor's sequence is counted in: nil until a good read sets it, and
	// again once a write of the setting clears it (reset). schemaVersion is the store's schema
	// version as the cursor last saw it, nil for none. previousStateID and previousStateURL are the
	// store of the daemon the setting named before a write that named another daemon, or before a
	// delete of the setting, and the URL the cursor followed then, nil for none: reset sets and
	// clears the pair, and afterRead clears it.
	// foreignStateIDs is each store that is no daemon of the project, the newest last,
	// maxForeignStores at the most: marking says which steps add a store, afterRead takes out the
	// store a good read finds, and reset empties it. The cursor forgets a store in either
	// (forgets), and drops says what a message of such a store does.
	stateID          *string
	schemaVersion    *int64
	previousStateID  *string
	previousStateURL *string
	foreignStateIDs  []string
	// releasedHolders is the stream sequence of each message whose hold of the owed read a write of
	// the setting that named another URL, or a delete of the setting, ended (settingWritten): the
	// newest last, maxReleasedHolders at the most, and empty, never nil, for none. reset holds the
	// rule of when a record is added and when it goes; endHold takes one out.
	releasedHolders []int64
}

// maxForeignStores is how many stores a cursor marks as no daemon of its project
// (foreignStateIDs). Past it the oldest mark goes, and that store's next message makes one store
// read again, at most once a ReadRetryAfter.
const maxForeignStores = 8

// maxReleasedHolders is how many records of released holders a cursor keeps (releasedHolders, by
// the rule cursor.reset holds).
const maxReleasedHolders = 8

// maxSkippedStores is how many stores a cursor keeps the highest sequence skipped past
// stateMaxWaiting of (skippedStateIDs). During a whole read that may verify a store the cursor does
// not hold, messages of the cursor's store, of the store a write recorded and of the stores marked
// as no daemon of the project can all arrive past the cap, so the cursor keeps several, bounded as
// the marks are (maxForeignStores). Past it the store skipped longest ago goes: a read that then
// finds that store owes no gap read for it, and that store's next message calls for one.
const maxSkippedStores = maxForeignStores

// follows reports whether the cursor follows identity, the daemon of a read source
// (ReadSource.Identity): its address, or BusIdentity. A cursor that is missing, or that follows
// another daemon than the source names, or none at all, as a write of the setting leaves it
// (settingWritten), is no starting point.
func (c cursor) follows(identity string) bool {
	return c.exists && c.stateURL == identity
}

// forgets reports whether a message of the store stateID is one of a daemon the project's source no
// longer names: its store is the one recorded by a write that named another daemon
// (previousStateID), or one marked as no daemon of the project (foreignStateIDs), and the cursor
// holds no store or another store. No message of a daemon the setting named before is applied once
// the setting names another, and what such a message does is drops' rule. A write back to the URL
// recorded with that store clears the record, every write that resets the cursor clears the marks
// (settingWritten), a delete clears the record too (reset), and a good read whose store is that one
// clears the record or the mark (afterRead): the daemon's messages are then the source's daemon's
// again, taken as every message of the cursor's store is.
func (c cursor) forgets(stateID string) bool {
	if c.holdsStore(stateID) {
		return false
	}
	return c.isPrevious(stateID) || c.marks(stateID)
}

// drops reports whether message is one of a daemon the project's source no longer names: a message
// of a store the cursor forgets, but a boot of such a store while the cursor follows identity, the
// source's (ReadSource.Identity), in a store a read verified. Such a boot may say that a redeploy
// started the source's daemon in that store with no write of the setting. A message of another
// store calls for a read so that a daemon whose store was replaced is found again, so the boot is
// judged as a message of another store (ReadReasonStore): on the runner (judge), past
// stateMaxWaiting (judgeCrowded) and when the database refuses it (readRefused).
//
// A dropped message is never applied, and on the project's runner (judge) and when the database
// refuses it (readRefused) it calls for no read of its own, not even a starting read where the
// cursor follows no daemon. It is not finished with no read of its own in two cases:
//   - Where the cursor names it as the owed read's holder (finishesUnapplied), it makes that read
//     once it is due and goes back to the stream as the holder until then (readFor).
//   - On its project's crowded key, while a whole read of the project is in flight or while it is
//     the holder, it owes a read, for a gap or for the boot its position calls for, as any message
//     past the cap does, and it takes the hold of the read after the read in flight where it is
//     the first message past the cap since that read began (judgeCrowded, readFor).
//
// Otherwise it is finished unapplied, and on the project's runner it queues the call for the owed
// read that callRead decides, whatever store the cursor holds.
//
// A project whose source is the bus (BusIdentity, no address) drops no message for its store
// alone being the one recorded as the daemon the setting named before: with no address there is
// no other daemon its messages could be told from, and the daemon a snapshot request reaches is
// the project's own. A delete of this build clears that record (reset); a delete of an earlier
// build kept it, and such a project's next message makes its starting read, so it is recorded
// again with no write. A store marked as no daemon of the project is still dropped.
func (c cursor) drops(message stateMessage, identity string) bool {
	forgets := c.forgets(message.StateID)
	if forgets && identity == BusIdentity && !c.marks(message.StateID) {
		forgets = false
	}
	return forgets && !(message.boots() && c.follows(identity) && c.stateID != nil)
}

// finishesUnapplied reports, for message at stream sequence seq, whether the cursor finishes it
// unapplied with no read of its own (finishes), and whether it drops it (dropped, drops).
// finishes is dropped but for the owed read's holder (heldBy), which is never finished unapplied
// while it holds the read, whatever store it is of, since a held read is made by its holder's
// redelivery. applyBatch, judgeCrowded and readRefused decide by finishes, so no caller checks
// the holder beside drops. dropped is drops' answer alone, for the two callers that need it beside
// finishes: judgeCrowded, which owes no store read for a message the cursor drops, and
// readRefused, whose holder of a store the cursor drops calls for no reason.
func (c cursor) finishesUnapplied(message stateMessage, identity string, seq int64) (finishes, dropped bool) {
	dropped = c.drops(message, identity)
	return dropped && !c.heldBy(seq), dropped
}

// marks reports whether the cursor marks the store stateID as no daemon of the project
// (foreignStateIDs).
func (c cursor) marks(stateID string) bool {
	return slices.Contains(c.foreignStateIDs, stateID)
}

// holdsStore reports whether the cursor's sequence is counted in the store stateID.
func (c cursor) holdsStore(stateID string) bool {
	return c.stateID != nil && *c.stateID == stateID
}

// ofRun reports whether message is of the cursor's run: of the store the cursor holds, under the
// run it names. A cursor that names no run has no message of its run, nor of another run
// (ofOtherRun): a message of its store is then neither.
func (c cursor) ofRun(message stateMessage) bool {
	return c.holdsStore(message.StateID) && c.run != nil && message.Run == *c.run
}

// ofOtherRun reports whether message is of the store the cursor holds under another run than the
// one the cursor names, and false where the cursor names no run (ofRun).
func (c cursor) ofOtherRun(message stateMessage) bool {
	return c.holdsStore(message.StateID) && c.run != nil && message.Run != *c.run
}

// lowerRun reports whether message is of another run of the cursor's store (ofOtherRun) at or
// below the cursor's sequence: a lower counter of another run, which the cursor alone cannot
// order against its baseline (Intake.fillOne, judgeDelivery).
func (c cursor) lowerRun(message stateMessage) bool {
	return c.ofOtherRun(message) && c.lastSeq != nil && message.Seq <= *c.lastSeq
}

// owns reports whether message is the cursor's own: of its run, at its sequence. The stream places
// the cursor's baseline there, so every message stored after it was stored after the baseline
// (retained.own, stepOwn). A cursor that names no run owns no message.
func (c cursor) owns(message stateMessage) bool {
	return c.ofRun(message) && c.lastSeq != nil && message.Seq == *c.lastSeq
}

// sharesRun reports whether read's daemon may have served the cursor's run: its stateRun is the
// cursor's run, or either names none, which tells nothing against it. It reads no store.
func (c cursor) sharesRun(read *wholeRead) bool {
	return read.stateRun == nil || c.run == nil || *read.stateRun == *c.run
}

// holdsBaseline reports whether the cursor follows identity, the daemon of a read source
// (ReadSource.Identity), from a baseline: a sequence in a store that a good read verified. A whole
// read's replay places the stream's messages against that baseline, and replays nothing for a
// cursor that holds none (Intake.replaySnapshot).
func (c cursor) holdsBaseline(identity string) bool {
	return c.follows(identity) && c.stateID != nil && c.lastSeq != nil
}

// isPrevious reports whether stateID is the store that a write of the setting recorded as the
// store of the daemon the setting named before (previousStateID).
func (c cursor) isPrevious(stateID string) bool {
	return c.previousStateID != nil && *c.previousStateID == stateID
}

// marking is the cursor's marks (foreignStateIDs) with the store stateID marked as no daemon of
// the project, as the newest (marked). The cursor's own store and the store a write recorded
// (isPrevious) are never marked: for either of them, marking is the marks without stateID. Two
// steps mark a store. A good store read that finds the cursor's store unchanged marks the store of
// the message that called for it (afterRead). The message whose hold a write of the setting ended
// marks its own store at its next delivery (endHold).
func (c cursor) marking(stateID string) []string {
	if c.holdsStore(stateID) || c.isPrevious(stateID) {
		return without(c.foreignStateIDs, stateID)
	}
	return marked(c.foreignStateIDs, stateID, maxForeignStores)
}

// releases reports whether the message at stream sequence seq is among the cursor's released
// holders (releasedHolders, by the rule cursor.reset holds). 0, a message with no JetStream
// metadata, is none.
func (c cursor) releases(seq int64) bool {
	return seq != 0 && slices.Contains(c.releasedHolders, seq)
}

// heldBy reports whether the message at stream sequence seq is the one that holds the owed read
// (readHolder). 0, a message with no JetStream metadata, holds none.
func (c cursor) heldBy(seq int64) bool {
	return seq != 0 && c.readHolder != nil && *c.readHolder == seq
}

// passedRun reports whether message, at stream sequence seq, is of another run of the cursor's
// store (ofOtherRun) at or below its stream position: the fill that set the position passed it,
// having taken the cursor's own run, so its delivery calls for no read of its own (applyBatch,
// judgeCrowded). 0, a message with no JetStream metadata, is none.
func (c cursor) passedRun(message stateMessage, seq int64) bool {
	return seq > 0 && c.streamSeq != nil && seq <= *c.streamSeq && c.ofOtherRun(message)
}

// passedByFill reports whether message, at stream sequence seq, is finished with nothing owed and
// nothing written, on the project's runner (applyBatch) as beside it (judgeCrowded): the cursor
// follows identity, the fill that set its stream position passed the message (passedRun), and the
// message holds no read. A message so passed that holds the owed read still makes or holds that
// read (judgeDelivery, judgeCrowded), or no delivery would.
func (c cursor) passedByFill(message stateMessage, identity string, seq int64) bool {
	return c.follows(identity) && c.passedRun(message, seq) && !c.heldBy(seq)
}

// skippedAbove reports whether a message of the store stateID that the intake acknowledged
// unapplied past stateMaxWaiting carried a sequence above seq (skippedStateIDs, skippedSeqs).
func (c cursor) skippedAbove(stateID string, seq int64) bool {
	i := slices.Index(c.skippedStateIDs, stateID)
	return i >= 0 && c.skippedSeqs[i] > seq
}

// skippedElsewhere reports whether the cursor's skipped record holds a store other than the one
// left holds that left does not drop (forgets): left is the cursor a good read leaves.
func (c cursor) skippedElsewhere(left cursor) bool {
	return slices.ContainsFunc(c.skippedStateIDs, func(stateID string) bool {
		return !left.holdsStore(stateID) && !left.forgets(stateID)
	})
}

// with is reasons with each of more after it that it does not hold yet, in more's order.
func with(reasons []string, more ...string) []string {
	out := slices.Clone(reasons)
	for _, reason := range more {
		if !slices.Contains(out, reason) {
			out = append(out, reason)
		}
	}
	return out
}

// skips is the cursor's skipped sequences with seq skipped in the store stateID: that store's
// highest, at the end as the store skipped last, and once. Past maxSkippedStores the stores
// skipped longest ago go. Never nil: the array columns are not null.
func (c cursor) skips(stateID string, seq int64) (stateIDs []string, seqs []int64) {
	stateIDs, seqs = make([]string, 0, len(c.skippedStateIDs)+1), make([]int64, 0, len(c.skippedSeqs)+1)
	for i, one := range c.skippedStateIDs {
		if one == stateID {
			seq = max(seq, c.skippedSeqs[i])
			continue
		}
		stateIDs, seqs = append(stateIDs, one), append(seqs, c.skippedSeqs[i])
	}
	stateIDs, seqs = append(stateIDs, stateID), append(seqs, seq)
	if n := len(stateIDs); n > maxSkippedStores {
		stateIDs, seqs = stateIDs[n-maxSkippedStores:], seqs[n-maxSkippedStores:]
	}
	return stateIDs, seqs
}

// marked is values with value as the newest: at the end, and once. Past limit the oldest go. A
// cursor so keeps the stores it marks as no daemon of its project (foreignStateIDs,
// maxForeignStores) and the messages it records as released (releasedHolders, maxReleasedHolders).
func marked[T comparable](values []T, value T, limit int) []T {
	kept := without(values, value)
	kept = append(kept, value)
	if n := len(kept); n > limit {
		kept = kept[n-limit:]
	}
	return kept
}

// without is values without value, in their order and never nil: the array columns
// foreign_state_ids, released_holders and read_reasons are not null.
func without[T comparable](values []T, value T) []T {
	kept := make([]T, 0, len(values)+1)
	for _, one := range values {
		if one != value {
			kept = append(kept, one)
		}
	}
	return kept
}

// owedSince is reasons, the reasons a cursor owes as a read's record is written, less one of each
// reason in clears, the reasons it owed as the read was decided: the reasons a message added while
// the read was in flight, in the order they were added. Never nil: the column read_reasons is not
// null.
func owedSince(reasons, clears []string) []string {
	left := slices.Clone(clears)
	since := []string{}
	for _, reason := range reasons {
		if index := slices.Index(left, reason); index >= 0 {
			left = slices.Delete(left, index, index+1)
			continue
		}
		since = append(since, reason)
	}
	return since
}

// emptyCursor is a cursor that follows no daemon (an empty stateURL), with every column at its
// empty value: no run, sequence, stream position, reason, read start, holder, store, schema
// version, recorded store, mark, released holder or skipped sequence. Each array is empty and never
// nil, since the array columns are not null. It is the cursor of a project with no row
// (scanCursor), and the base of the cursor that a write of the setting resets a row to
// (cursor.reset).
func emptyCursor() cursor {
	return cursor{readReasons: []string{}, foreignStateIDs: []string{}, releasedHolders: []int64{}, skippedStateIDs: []string{}, skippedSeqs: []int64{}}
}

// cursorColumns is the legion_event_cursors select list scanCursor reads, in scan order.
const cursorColumns = `state_url, run, last_seq, read_reasons, last_read_started_at, read_holder, read_holds, state_id,
	schema_version, previous_state_id, previous_state_url, foreign_state_ids, released_holders, skipped_state_ids, skipped_seqs,
	stream_seq, stream_subject, unplaced_seq`

// cursorQuery selects project's legion_event_cursors row as scanCursor reads it (cursorColumns),
// with no lock: readPosition's read outside any transaction (position).
const cursorQuery = "select " + cursorColumns + " from legion_event_cursors where project = $1"

// lockedCursorQuery is cursorQuery with the row's lock (`for update`), which a transaction that may
// write the cursor takes as it reads it: resetCursor, and readPosition where locked is set
// (lockPosition, lockCursor).
const lockedCursorQuery = cursorQuery + " for update"

// scanCursor decodes one cursorColumns row, or no row as a cursor that does not exist
// (emptyCursor). The array columns are not null, so a row's arrays are never nil either. So no
// caller guards a cursor's array against nil, and no cursor computed from one writes NULL into an
// array column (writeCursor).
func scanCursor(row pgx.Row) (cursor, error) {
	current := cursor{exists: true}
	err := row.Scan(&current.stateURL, &current.run, &current.lastSeq, &current.readReasons, &current.lastReadStartedAt,
		&current.readHolder, &current.readHolds, &current.stateID, &current.schemaVersion, &current.previousStateID,
		&current.previousStateURL, &current.foreignStateIDs, &current.releasedHolders, &current.skippedStateIDs, &current.skippedSeqs,
		&current.streamSeq, &current.streamSubject, &current.unplacedSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return emptyCursor(), nil
	}
	return current, err
}

// writeCursor writes c as project's legion_event_cursors row inside tx: every column of
// cursorColumns from c, but last_read_started_at, which takes the later of the row's value and
// c's, so no write moves the start of the project's newest whole read back. A project with no row
// is given one. recordWhole writes the cursor a read leaves (cursor.afterRead), and resetCursor
// the cursor a write of the setting resets a row to (cursor.reset).
//
// The stream position's trigger (legion_event_cursors_stream_seq_stale) serves an earlier build,
// whose writes name no stream position: it cannot tell c's position, where the row holds it
// already, from such a write, and clears it where c takes the sequence back or names another store
// or daemon. c's position is the one the read that leaves it verified (cursor.afterRead), so
// writeCursor writes it again where the trigger cleared it, 0 included, in a statement that names
// none of the columns the trigger fires on.
func writeCursor(ctx context.Context, tx pgx.Tx, project string, c cursor) error {
	var cleared bool
	if err := tx.QueryRow(ctx, `
		insert into legion_event_cursors (project, state_url, run, last_seq, read_reasons, last_read_started_at, read_holder,
			read_holds, state_id, schema_version, previous_state_id, previous_state_url, foreign_state_ids, released_holders,
			skipped_state_ids, skipped_seqs, stream_seq, stream_subject, unplaced_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		on conflict (project) do update set
			state_url = excluded.state_url, run = excluded.run, last_seq = excluded.last_seq,
			read_reasons = excluded.read_reasons,
			last_read_started_at = greatest(legion_event_cursors.last_read_started_at, excluded.last_read_started_at),
			read_holder = excluded.read_holder, read_holds = excluded.read_holds, state_id = excluded.state_id,
			schema_version = excluded.schema_version, previous_state_id = excluded.previous_state_id,
			previous_state_url = excluded.previous_state_url, foreign_state_ids = excluded.foreign_state_ids,
			released_holders = excluded.released_holders, skipped_state_ids = excluded.skipped_state_ids,
			skipped_seqs = excluded.skipped_seqs, stream_seq = excluded.stream_seq, stream_subject = excluded.stream_subject,
			unplaced_seq = excluded.unplaced_seq
		returning stream_seq is null
	`, project, c.stateURL, c.run, c.lastSeq, c.readReasons, c.lastReadStartedAt, c.readHolder, c.readHolds, c.stateID,
		c.schemaVersion, c.previousStateID, c.previousStateURL, c.foreignStateIDs, c.releasedHolders, c.skippedStateIDs,
		c.skippedSeqs, c.streamSeq, c.streamSubject, c.unplacedSeq).Scan(&cleared); err != nil {
		return err
	}
	if !cleared || c.streamSeq == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `update legion_event_cursors set stream_seq = $2, stream_subject = $3 where project = $1`,
		project, c.streamSeq, c.streamSubject)
	return err
}

// endHold finishes, inside tx, the message at stream sequence seq whose hold of project's owed read
// a write of the setting ended (cursor.releases): it takes seq out of released_holders and keeps
// every other message recorded there, each of which its own next delivery finishes; where source,
// the project's read source, names an address (ReadSource.StateURL), it marks stateID, the
// message's store, as no daemon of the project (foreign_state_ids, cursor.marking) unless it is the
// store the write recorded or the cursor's own store; and it commits. A project whose source is
// the bus reads whichever daemon answers its snapshot request, so no store of it is one that is no
// daemon of the project, and the message's store, after a delete, makes the starting read at its
// next message. current is the cursor tx locked, so no other write of the row lands between. The
// message is acknowledged unapplied and holds no read (outcomeReleased).
func endHold(ctx context.Context, tx pgx.Tx, project string, current cursor, seq int64, stateID string, source ReadSource) (outcome, error) {
	marks := current.foreignStateIDs
	if source.StateURL != "" {
		marks = current.marking(stateID)
	}
	if _, err := tx.Exec(ctx, `
		update legion_event_cursors set released_holders = $2, foreign_state_ids = $3 where project = $1
	`, project, without(current.releasedHolders, seq), marks); err != nil {
		return outcomeDone, fmt.Errorf("end the hold of a state message of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return outcomeDone, fmt.Errorf("commit the end of the hold of a state message of %s: %w", project, err)
	}
	return outcomeReleased, nil
}

// writeSkipped writes stateIDs and seqs, pair by pair, as project's skipped record inside tx
// (skipped_state_ids, skipped_seqs): the record that cursor.skips computes for a message that
// judgeCrowded acknowledged unapplied past stateMaxWaiting, so the read in flight leaves the gap
// read or the store read owed where its snapshot does not answer that message (cursor.afterRead).
func writeSkipped(ctx context.Context, tx pgx.Tx, project string, stateIDs []string, seqs []int64) error {
	if _, err := tx.Exec(ctx, `
		update legion_event_cursors set skipped_state_ids = $2, skipped_seqs = $3 where project = $1
	`, project, stateIDs, seqs); err != nil {
		return fmt.Errorf("record the state message of %s skipped past the cap: %w", project, err)
	}
	return nil
}

// writeReadStart writes started, the start of a whole read of project, on project's cursor through
// db, the pool, before the read calls the daemon (readWhole): last_read_started_at takes the later
// of the row's start and started, as every write of the start keeps it (writeCursor). It gives a
// project that has no cursor yet a cursor that follows no daemon, as lockCursor does, and a key
// that is no Dispatch project nothing, since every legion table references projects(key). A
// project whose daemon a delete forgot keeps its cursor, so its start is written as any
// project's. The start is written before the call because a read that a stop of the intake cuts
// short records nothing else. The next holder of the durable finds that start, at its take-over
// and at the redelivery of the message that made the read, and makes no read until ReadRetryAfter
// after it. The same statement empties the sequences the cursor skipped past stateMaxWaiting
// (cursor.skippedStateIDs): the daemon commits each event before it publishes it, so the read
// holds every event of a message published before it began, and only a message skipped while it is
// in flight can be past its snapshot (recordWhole). So a read owes no gap read for a message
// skipped before it, whatever sequence that message claims.
//
// It also keeps on the cursor the least of floor, the stream end the read read before it asks the
// daemon (streamFloor), and the floors of the reads before it since the cursor's baseline last moved
// (read_floor, which the trigger of migration 20261215052812 clears where the baseline moves), and
// answers that least floor, the one the read orders retained messages by (wholeRead.floor): every
// one of those reads began after the baseline was set, so a message stored above any of their
// floors was stored after it, and a read that a cut or a stop ended before it recorded anything
// leaves its floor to the next. A nil floor, a read of the stream end that failed, leaves the stored
// one as it is; nil is answered where neither is known, and for a key that is no Dispatch project.
func writeReadStart(ctx context.Context, db store.Queryer, project string, started time.Time, floor *int64) (*int64, error) {
	var least *int64
	err := db.QueryRow(ctx, `
		insert into legion_event_cursors (project, state_url, last_read_started_at, read_floor)
		select $1, '', $2, $3::bigint
		where exists (select 1 from projects where key = $1)
		on conflict (project) do update set
			last_read_started_at = greatest(legion_event_cursors.last_read_started_at,
				excluded.last_read_started_at),
			read_floor = least(legion_event_cursors.read_floor, excluded.read_floor),
			skipped_state_ids = '{}', skipped_seqs = '{}'
		returning read_floor
	`, project, started, floor).Scan(&least)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("record the start of a whole read of %s and empty the state messages it skipped past the cap: %w", project, err)
	}
	return least, nil
}

// resetCursor is what settingWritten does to project's cursor for a write of stateURL, inside tx,
// where before is the daemon the project's read source named before the write (its address, or
// BusIdentity where it had none) and stateURL is "" for a delete. With cursor.reset it holds the
// whole rule of what a write of the setting, a delete included, does to the cursor: it locks the
// cursor, and then either leaves it where it stands or writes the cursor the write resets it to
// (cursor.reset, writeCursor) and deletes the parts held for it and the pending snapshot of a read
// that kept the cursor where it stood (dropPending), whose events the reset cursor no longer takes.
//   - It writes nothing for a project with no cursor, which has no starting point already. The
//     write took the project's read-source lock before it read the setting (PutSettings,
//     DeleteSettings), so no transaction that inserts a cursor (lockCursor) is open meanwhile: it
//     finds a cursor such a transaction committed.
//   - It leaves the cursor where it stands for a write of the URL the setting named already
//     (before), typed or retired, whoever holds the read and whatever read is in flight: the
//     cursor keeps its sequence, store, run and stream position, its reasons, its holder and its
//     count of hand-backs, its skipped record, its held parts and its pending snapshot, so no move
//     the stream holds past the cursor is lost. Where the cursor follows that URL, the write owes
//     the read of the address (ReadReasonAddress) once, after the reasons it owes (oweAgain): a
//     message that holds the owed read makes it at its redelivery, a read in flight that lands good
//     answers it (cursor.afterRead), and otherwise the write's wake makes it once it is due or
//     defers one call to the end of the minute (Intake.startingPoint, cursor.readFor). Made for
//     that reason alone, it is a read made where no sequence gap stands, so its snapshot waits for
//     the moves the stream holds past the cursor (cursor.keeps). A cursor that follows no daemon
//     yet still owes its starting read, which reads that URL.
//   - It resets the cursor for every other write: a write of another URL, a write of an address
//     onto a project recorded from a snapshot, and a delete, which forgets the project's daemon
//     whoever held the read. The cursor it leaves follows no daemon, so it is no starting point
//     (cursor.follows), until a whole read of the source the write leaves is recorded: the read the
//     write's wake makes once it is due (ReadReasonStart), the read of a message that holds it
//     meanwhile (Intake.startingPoint, cursor.readFor), or a read of that source that was in flight
//     as the write landed, which is recorded as any read (recordWhole). A delete keeps the row with
//     what cursor.reset keeps; its wake queues nothing, since a cursor that follows no daemon is no
//     read source's, and the project's next message makes its starting read, of the bus.
func resetCursor(ctx context.Context, tx pgx.Tx, project, before, stateURL string) error {
	current, err := scanCursor(tx.QueryRow(ctx, lockedCursorQuery, project))
	if err != nil || !current.exists {
		return err
	}
	if stateURL != "" && before == stateURL {
		return oweAgain(ctx, tx, project, stateURL, []string{ReadReasonAddress})
	}
	if err := writeCursor(ctx, tx, project, current.reset(stateURL)); err != nil {
		return err
	}
	if err := dropPending(ctx, tx, project); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project)
	return err
}

// reset is the cursor that a write of the setting naming stateURL, "" for a delete, resets c to
// (resetCursor): a cursor that follows no daemon, with every column at its empty value
// (emptyCursor) but these. Among the columns it empties are the marks of stores that are no
// daemon of the project (foreignStateIDs), since a mark says only that its store is no daemon the
// source named before the write.
//   - lastReadStartedAt is c's. Whole reads of one project start ReadRetryAfter apart whatever
//     their reasons, so the starting read after a write within a minute of the project's newest
//     whole read, with a delete between them or none, is made when that minute ends
//     (Intake.startingPoint).
//   - releasedHolders is c's with c's readHolder added as the newest, where a message held the
//     read, and c's otherwise. resetCursor resets a cursor that names a holder only for a write of
//     another URL than the source named, or for a delete, either of which ends that hold whatever
//     daemon c followed, none included. That message is finished unapplied at its next delivery,
//     which takes its own record out and no other, and marks its store as no daemon of the
//     project unless it is the store recorded below, the cursor's own, or the project's source is
//     the bus (cursor.releases, endHold). A take-over's replay can deliver it again after a later
//     write, and that delivery takes the record out (endHold). Past maxReleasedHolders the oldest
//     record goes (marked): that message is judged as any message at its next delivery, which
//     applies nothing of a store other than the cursor's, and it may hold a read again from a
//     count of 1.
//   - previousStateID and previousStateURL are none for a delete: the project's source is the bus
//     from then on, which reads whichever daemon answers its snapshot request, so no store is one
//     of a daemon the source named before, and the next message of the store the cursor held makes
//     a starting read rather than being dropped (drops). They are none too where the write names
//     the URL recorded there: the daemon recorded is the source's again, and its messages are
//     judged as the source's daemon's. They are c's store and the daemon c followed, a URL or
//     BusIdentity, where c followed another daemon than the write's URL and held a store, a write
//     onto a project recorded from a snapshot included, and c's own pair otherwise. The cursor
//     forgets the store recorded there while it holds no store or another store (cursor.forgets,
//     drops), and a good read that gives the cursor that store clears the pair (afterRead). A
//     cursor holds a store only after a good read of its source, whose identity is never "", so the
//     daemon recorded there is never "" either.
func (c cursor) reset(stateURL string) cursor {
	next := emptyCursor()
	next.exists, next.lastReadStartedAt = true, c.lastReadStartedAt
	next.releasedHolders = c.releasedHolders
	if c.readHolder != nil {
		next.releasedHolders = marked(c.releasedHolders, *c.readHolder, maxReleasedHolders)
	}
	next.previousStateID, next.previousStateURL = c.previousStateID, c.previousStateURL
	switch {
	case stateURL == "":
		next.previousStateID, next.previousStateURL = nil, nil
	case c.previousStateURL != nil && *c.previousStateURL == stateURL:
		next.previousStateID, next.previousStateURL = nil, nil
	case c.stateURL != stateURL && c.stateID != nil:
		next.previousStateID, next.previousStateURL = c.stateID, &c.stateURL
	}
	return next
}

// readPosition reads project's read source (readSource) and then its cursor (cursorColumns,
// scanCursor) through db, the pool or a transaction: inside a transaction under the project's
// read-source lock and with the cursor `for update` where locked is set (lockPosition), and
// outside any transaction with no lock otherwise (position). found is false for a key that is no
// Dispatch project.
func readPosition(ctx context.Context, db store.Queryer, project string, locked bool) (source ReadSource, current cursor, found bool, err error) {
	source, found, err = readSource(ctx, db, project, locked)
	if err != nil || !found {
		return ReadSource{}, cursor{}, false, err
	}
	query := cursorQuery
	if locked {
		query = lockedCursorQuery
	}
	current, err = scanCursor(db.QueryRow(ctx, query, project))
	if err != nil {
		return ReadSource{}, cursor{}, false, fmt.Errorf("read where the Legion events of %s stand: %w", project, err)
	}
	return source, current, true, nil
}

// position reads project's read source and its cursor outside any transaction (readPosition), for
// a decision whether to read the daemon whole (startingPoint, readRefused), which the read's record
// checks again under the locks it takes (recordWhole); found is false for a key that is no
// Dispatch project.
func (in *Intake) position(ctx context.Context, project string) (source ReadSource, current cursor, found bool, err error) {
	return readPosition(ctx, in.pool, project, false)
}

// lockPosition reads project's read source under the project's read-source lock and its cursor
// `for update` inside tx (readPosition), which is how each write of the project's observations
// opens (applyBatch, recordWhole): a write of the setting (PutSettings, DeleteSettings) waits for
// the transaction, and so does each other write of the cursor. found is false for a key that is no
// Dispatch project.
func lockPosition(ctx context.Context, tx pgx.Tx, project string) (source ReadSource, current cursor, found bool, err error) {
	return readPosition(ctx, tx, project, true)
}

// cursorMove is where moveCursor moves a project's cursor. seq is the sequence it moves to, with run
// as its run, "" for none, and schemaVersion as its schema version where that is not nil; a nil seq
// moves none of the three. streamSeq is the stream sequence of the message that moves it, with
// subject as the state lane it came on; 0 is a message with no JetStream metadata, which moves no
// stream position. unplaced is whether the position the move leaves does not place the cursor's
// baseline either, which moveCursor marks (unplacedSeq): the replay's move past a message it records
// under a baseline the stream does not place (baselineUnplaced), which it keeps until the read's own
// record (Intake.replayOne), and a fill's move past a message at or below a marked cursor's
// sequence that is not its own (Intake.fillOne).
type cursorMove struct {
	seq, schemaVersion *int64
	run                string
	streamSeq          int64
	subject            *string
	unplaced           bool
}

// moveCursor moves project's cursor inside tx, which holds the project's position (lockPosition), to
// to: its sequence, run and schema version where to names a sequence, and its stream position to
// to.streamSeq where it stands below or at none, with to.subject as its lane: the daemon publishes
// its messages in sequence order, so every message past that one is stored after it. It writes the
// cursor's mark on every move (unplacedSeq): the position the move leaves where to.unplaced, and none
// otherwise. It reports whether it moved the stream position, which a scan of a cursor whose
// baseline the stream does not place names its unplaced messages after (Intake.namePlacement), and
// which tells a fill's take from a part held (fillTook). It is the one move of where the cursor
// stands outside writeCursor: of a message taken (takeMessage), refused for good (skipRefused) or
// passed by a fill at or below the cursor (Intake.fillOne); and of a message the replay records
// under the cursor's own baseline, which moves only the stream position (Intake.replayOne). No move
// takes the sequence back or changes the store, so the stream position's trigger
// (legion_event_cursors_stream_seq_stale) leaves it as it is.
func moveCursor(ctx context.Context, tx pgx.Tx, project string, to cursorMove) (bool, error) {
	var moved bool
	err := tx.QueryRow(ctx, `
		with before as (select stream_seq from legion_event_cursors where project = $1)
		update legion_event_cursors
		set last_seq = coalesce($2, last_seq), run = case when $2::bigint is null then run else nullif($3::text, '') end,
			schema_version = coalesce($4, schema_version), stream_seq = greatest(stream_seq, nullif($5::bigint, 0)),
			stream_subject = case when $5::bigint = 0 then stream_subject else $6::text end,
			unplaced_seq = case when $7::boolean then greatest(stream_seq, nullif($5::bigint, 0)) end
		where project = $1
		returning stream_seq is distinct from (select stream_seq from before)
	`, project, to.seq, to.run, to.schemaVersion, to.streamSeq, to.subject, to.unplaced).Scan(&moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("move where the Legion events of %s stand: %w", project, err)
	}
	return moved, nil
}

// marked reports whether the cursor's stream position is the one its mark names (unplacedSeq): a
// position a whole read's replay, or a fill past it, gave the cursor under a baseline the stream
// does not place.
func (c cursor) marked() bool {
	return c.streamSeq != nil && c.unplacedSeq != nil && *c.unplacedSeq == *c.streamSeq
}

// baselineUnplaced reports whether nothing in the stream places the cursor's baseline: it has no
// stream position, or the one it has is marked. A message of its store at or below its sequence,
// of another run, may then be a late publish of a row the baseline holds (storeOrder).
func (c cursor) baselineUnplaced() bool {
	return c.streamSeq == nil || c.marked()
}

// readBeganAfter reports whether a whole read of the project began after started: the cursor's
// newest read start (lastReadStartedAt) is later, so that read's own record is the newer word
// (recordLate, Intake.unanswered).
func (c cursor) readBeganAfter(started time.Time) bool {
	return c.lastReadStartedAt != nil && c.lastReadStartedAt.After(started)
}

// lockCursor is lockPosition for a write that needs the project's cursor row locked whether or not
// the project has one yet (judgeCrowded, lockRecord). Where the project has no cursor, it inserts
// one that follows no daemon (an empty state_url, as a write of the setting leaves it), does
// nothing where another transaction inserted the row first, and locks the row again. So two such
// writes of one project serialize on the row: neither computes what it writes from no row while the
// other inserts one, so no write takes the place of the other. The insert runs under the project's
// read-source lock, which lockPosition took shared and a write of the setting takes alone, so the
// write, which finds no cursor to reset where none is committed, waits for this transaction and
// finds the cursor it inserts (resetCursor).
func lockCursor(ctx context.Context, tx pgx.Tx, project string) (source ReadSource, current cursor, found bool, err error) {
	source, current, found, err = lockPosition(ctx, tx, project)
	if err != nil || !found || current.exists {
		return source, current, found, err
	}
	if _, err := tx.Exec(ctx, `
		insert into legion_event_cursors (project, state_url) values ($1, '') on conflict (project) do nothing
	`, project); err != nil {
		return ReadSource{}, cursor{}, false, fmt.Errorf("start where the Legion events of %s stand: %w", project, err)
	}
	return lockPosition(ctx, tx, project)
}

// afterRead is the cursor that read, made for owed, leaves (recordWhole), where it came to came on
// c (readOutcome) after its replay answered replay. c is the cursor as the read's record finds
// it, and read.source is the identity of the read source it was made of: the cursor left follows
// that source's daemon. Every column that the rules below do not name keeps c's value,
// released_holders among them. A read whose replay deferred the cutover (readDeferred) owes its
// reasons again, and each reason a message added while it was in flight, and changes nothing else
// but the read's start.
//
// Every read clears the reasons the cursor owed when it was decided (owed.clears). A failed one
// whose every reason keeps the cursor where a good answer is ahead in the same store
// (owedRead.keepsCursor: a reason made where no sequence gap stands, a store read or a refused
// read) owes those reasons again, in their order, and after them each reason that a message added
// while the read was in flight (owedSince): the read after it is the same read, which keeps the
// cursor where it stands as this one would have (keeps), so no move the stream holds past the
// cursor falls into a snapshot, unless a message added a reason that calls for a catch-up. Every
// other failed read owes the read for retry (ReadReasonRetry), and after it each reason that a
// message added while the read was in flight. A good one clears only the reasons its stateSeq
// answers.
//
// readWhole empties the skipped record as the read begins, so each sequence the record holds is of
// a message that judgeCrowded acknowledged unapplied past stateMaxWaiting while the read was in
// flight:
//   - Where such a message is of the read's store and carried a sequence above its stateSeq
//     (skippedAbove), its events are past the read's snapshot. The gap read stays owed, whatever
//     reasons were owed when the read was decided, and so does each reason added while the read
//     was in flight. The stream still holds those events, and the fill the message queued takes
//     them in their order and takes the gap read out of what is owed (judgeCrowded, Intake.fill).
//   - Where such a message is of another store, one the cursor the read leaves does not drop
//     (skippedElsewhere), it came after the read began, so the read's snapshot does not answer the
//     read it calls for. The store read stays owed, and so does each reason added while the read
//     was in flight.
//   - Otherwise the read clears those reasons too. The messages that added them are at or below
//     its snapshot or of a store the cursor drops, but for the one that holds the read, whose
//     redelivery is then judged as any message.
//
// A good read empties the skipped record once it has so decided, and a failed one keeps it.
//
// Where a good read leaves no reason owed, it clears the message that held the read with its count
// of hand-backs. Where it leaves one owed, the message that holds the read, the first message past
// stateMaxWaiting since the read began (judgeCrowded), holds that reason, so it stays the holder
// with its count. A failed read keeps the message that holds the read with its count: the holder
// comes back to make the read again ReadRetryAfter after this one began, until it has gone back
// stateMaxHolds times (readFor).
//
// A good read sets the cursor to its stateSeq, its stateId and its schemaVersion, but a read that
// keeps the cursor where it stands (readKept), which sets none of the three and no run. A failed
// read keeps the cursor's sequence, store and schema version where c follows the same daemon, and
// sets none where it does not. A good read whose state serves a stateRun sets the cursor's run to
// it: the run of the daemon that served the read, which is the run of every message that daemon run
// publishes. So a boot of that run at or below the read's stateSeq, one that reaches Dispatch after
// the read, is one the read holds and not a daemon whose counter went back
// (stateMessage.unfollowed). Any other read keeps the cursor's run where c follows the same daemon,
// and sets none where it does not.
//
// A good read that moves the cursor to its stateSeq sets the cursor's stream position to the latest
// of the read's floor (wholeRead.floor), the last message its replay recorded or passed as the
// snapshot's (replayResult.floor) and, where the snapshot is of the cursor's store, the position
// the cursor had, nil where none is known: every message past the snapshot was committed after the
// daemon took it, so the stream stores it after the floor, and the intake reads such messages back
// from there (Intake.fill). Its read placed that baseline in the stream, so it clears the position
// a replay gave the cursor under its old one (unplacedSeq), whatever the new baseline's values. A
// read that keeps the cursor, a deferred read and a failed read keep the stream position, and that
// mark, where c follows the same daemon, and a failed read where it does not sets none, as it sets
// no sequence.
// A good read that moves the cursor keeps the state lane the cursor's messages came on
// (streamSubject) only where it finds the daemon and the store c followed, and sets none otherwise:
// its store's messages may come on another lane.
//
// A read that keeps the cursor owes the gap read where a message of the cursor's store skipped past
// stateMaxWaiting carried a sequence above the cursor's, since the read recorded no event, and the
// store read as any good read does. Its observations wait in legion_pending_observations until a
// batch moves the cursor to its stateSeq (recordWhole, applyBatch).
//
// Every read, a good starting read's included, sets last_read_started_at to the read's start, and
// the next read waits ReadRetryAfter after it (readDueIn). readWhole wrote that start before the
// call to the daemon already, so a read that a stop cuts short keeps it too, and writeCursor keeps
// the later of the two. So the minute of a read the daemon is slow to answer, or never answers,
// counts from when the read began and not from when it ended. And a gap or a boot that a message
// calls for right after a good starting read is made when that minute ends, through the delay of
// the message that holds it.
//
// A good read whose store is the one a write recorded (isPrevious) clears that store and its URL
// (previous_state_id, previous_state_url): the setting's daemon is the daemon the setting named
// before, behind another URL, so its messages are taken from the read on as every message of the
// cursor's store is. Every other read keeps both (forgets). A good read takes its own store out of
// the stores marked as no daemon of the project (foreign_state_ids). A good read that a message of
// another store made (owed.store), and that finds the cursor's store unchanged, marks that
// message's store (marking), whose later messages the cursor then judges by drops' rule (drops).
func (c cursor) afterRead(owed owedRead, read *wholeRead, came readOutcome, replay replayResult) cursor {
	next := c
	next.exists, next.stateURL, next.lastReadStartedAt = true, read.source, &read.started
	if !c.follows(read.source) {
		next.run, next.lastSeq, next.stateID, next.schemaVersion = nil, nil, nil, nil
		next.streamSeq, next.streamSubject, next.unplacedSeq = nil, nil, nil
	}
	since := owedSince(c.readReasons, owed.clears)
	switch came {
	case readDeferred:
		next.readReasons = with(owed.joined, since...)
		return next
	case readFailed:
		if owed.keepsCursor() {
			next.readReasons = with(owed.joined, since...)
		} else {
			next.readReasons = append([]string{ReadReasonRetry}, without(since, ReadReasonRetry)...)
		}
		return next
	}
	seq := *read.stateSeq
	if came == readKept {
		seq = *c.lastSeq
	} else {
		next.lastSeq, next.stateID, next.schemaVersion, next.streamSeq = read.stateSeq, read.stateID, read.schemaVersion, read.floor
		next.unplacedSeq = nil
		if replay.floor > 0 && (next.streamSeq == nil || replay.floor > *next.streamSeq) {
			next.streamSeq = &replay.floor
		}
		// A position it had in the same store still bounds it, as after a failed floor read.
		if c.streamSeq != nil && c.holdsStore(*read.stateID) && (next.streamSeq == nil || *c.streamSeq > *next.streamSeq) {
			next.streamSeq = c.streamSeq
		}
		if !c.holdsStore(*read.stateID) {
			next.streamSubject = nil
		}
		if read.stateRun != nil {
			next.run = read.stateRun
		}
	}
	if c.isPrevious(*read.stateID) {
		next.previousStateID, next.previousStateURL = nil, nil
	}
	next.foreignStateIDs = without(c.foreignStateIDs, *read.stateID)
	if owed.store != "" && c.follows(read.source) && c.holdsStore(*read.stateID) {
		next.foreignStateIDs = next.marking(owed.store)
	}
	var more []string
	if c.skippedAbove(*read.stateID, seq) {
		more = append(more, ReadReasonGap)
	}
	if c.skippedElsewhere(next) {
		more = append(more, ReadReasonStore)
	}
	next.readReasons = []string{}
	if len(more) > 0 {
		next.readReasons = with(since, more...)
	}
	if len(next.readReasons) == 0 {
		next.readHolder, next.readHolds = nil, 0
	}
	next.skippedStateIDs, next.skippedSeqs = []string{}, []int64{}
	return next
}
