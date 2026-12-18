package legion

// read_record.go holds the record of a whole read in Postgres: what a record wrote and what the
// read came to (recordResult); the record of a read the intake made (recordWhole) and of the late
// answer of one it cut short (recordLate); and the steps both take, the transaction that holds the
// project's position (beginRecord, lockRecord) and the write of the read's row, its observations
// and the retirement of a typed address (recordAndRetire, wholeRead.retires). What a read comes to
// on the cursor is the read rule's (cursor.outcomeOf, in read_rule.go), and the cursor it leaves is
// cursor.afterRead's (cursor.go). The runner's steps around a record, a refused record and the log
// lines are in whole_read.go (Intake.finishWhole, Intake.finishLate, Intake.recordOrRefuse).

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordResult is what the record of a whole read wrote, and what the read came to on the cursor
// (recordWhole, recordLate), which Intake.recordOrRefuse answers to the step that logs the read.
type recordResult struct {
	// recorded is false where the record wrote nothing of the read: the project's source names
	// another daemon than the one read, as a write or a delete of the setting during the read
	// leaves it, or the key is no Dispatch project.
	recorded bool
	// came is what the read came to on the cursor, readFailed where nothing was recorded.
	came readOutcome
	// written is how many observations the record wrote, and retired whether it retired the
	// project's typed address (recordAndRetire).
	written int64
	retired bool
}

// recordWhole writes read, made for owed, after its replay answered replay, in one transaction that
// holds the project's position (beginRecord): the step every whole read's record takes and the
// retirement of a typed address it makes (recordAndRetire: its observations where it observed
// them, its legion_reads row naming owed's recorded reason, and its announcement), then the cursor
// the read leaves (cursor.afterRead, writeCursor). What the read comes to on the cursor is the read
// rule's (cursor.outcomeOf), but for a good read whose replay deferred the cutover, which comes to
// readDeferred; the record acts on it and answers it (recordResult). The cursor's write sets the
// read's start once more: readWhole wrote it before the call to the daemon, and writeCursor keeps
// the later of the two. A project with no cursor is given one that follows no daemon before
// anything is computed, so a message past stateMaxWaiting that judgeCrowded judges while the read
// is in flight either waits for this record or is seen by it, and nothing it recorded is written
// over. readWhole gave a cursor before the call to every Dispatch project, so only a project whose
// cursor went meanwhile has none here. A good read that moves the cursor deletes the project's held
// parts (part), which its snapshot holds, and so does a read of a cursor that followed another
// daemon. A failed read of the daemon the cursor follows keeps them: the read holds none of the
// events, and a part held is applied whole when its transaction's last part arrives.
//
// A failed read records its observations, but where its replay met a cursor whose baseline the
// stream does not place, with no stream position or a marked one (replayResult.baselineUnplaced):
// such a read places nothing against the messages the stream retains past that baseline, so it
// records nothing over them. A read the intake made with no replay, as ReadWhole's, records them.
//
// A read that leaves the cursor where it stands (readKept), one made where no sequence gap stands
// whose snapshot is past the cursor, records none of its observations: it keeps them pending at the
// snapshot's sequence (keepPending), over any a read before it kept, and keeps the held parts. The
// events above the cursor are taken from the stream after it, and the batch that moves the cursor
// to the snapshot's sequence records the observations after the events at or below it
// (applyBatch). A read whose replay deferred the cutover (readDeferred) records none of its
// observations either, and keeps the pending snapshot and the held parts as they are. Every other
// good read, and every read of a cursor that followed another daemon, drops the pending snapshot
// unrecorded (dropPending): its own record is the newer word.
//
// A good read the daemon answered over the bus (transportSnapshot) of a project whose address is
// typed retires that address in the same transaction (wholeRead.retires, retireAddress). The
// address stays the project's source, typed or retired, so the retirement moves no cursor and the
// cursor left follows the same daemon. Such a read's transaction opens with the project's
// read-source lock held alone (lockRecord), since the retirement writes the setting's row.
//
// Where the project's source names another daemon than the one read (ReadSource.Identity), nothing
// of the read is written but its start (last_read_started_at), which readWhole wrote before the
// call already and which this writes again, the later of the two kept: the daemon was read all the
// same, so the read that the change calls for waits ReadRetryAfter after it.
func recordWhole(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead, replay replayResult) (recordResult, error) {
	project := owed.source.Project
	tx, source, current, err := beginRecord(ctx, pool, project, read)
	if err != nil || tx == nil {
		return recordResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if source.Identity() != read.source {
		if _, err := tx.Exec(ctx, `
			update legion_event_cursors set last_read_started_at = greatest(last_read_started_at, $2) where project = $1
		`, project, read.started); err != nil {
			return recordResult{}, fmt.Errorf("record the start of a whole read of %s whose source moved: %w", project, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return recordResult{}, fmt.Errorf("commit the start of a whole read of %s whose source moved: %w", project, err)
		}
		return recordResult{}, nil
	}
	came := current.outcomeOf(owed, read)
	if came != readFailed && replay.deferred {
		came = readDeferred
	}
	observe := came == readMoved || came == readFailed && !replay.baselineUnplaced
	written, retired, err := recordAndRetire(ctx, tx, project, owed.reason, read, source, observe)
	if err != nil {
		return recordResult{}, err
	}
	if err := writeCursor(ctx, tx, project, current.afterRead(owed, read, came, replay)); err != nil {
		return recordResult{}, fmt.Errorf("set where the Legion events of %s stand: %w", project, err)
	}
	switch {
	case came == readKept:
		if err := keepPending(ctx, tx, project, read); err != nil {
			return recordResult{}, err
		}
	case came == readMoved, came == readFailed && !current.follows(read.source):
		if err := dropPending(ctx, tx, project); err != nil {
			return recordResult{}, err
		}
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return recordResult{}, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return recordResult{}, fmt.Errorf("commit the Legion state read of %s: %w", project, err)
	}
	return recordResult{recorded: true, came: came, written: written, retired: retired}, nil
}

// beginRecord opens the transaction tx of read's record of project (recordWhole, recordLate) and
// locks the project's position in it (lockRecord), the read-source lock taken alone where read's
// record may retire the project's address (wholeRead.retires). It answers a nil tx, rolled back
// already, for a key that is no Dispatch project and with an error; the caller rolls back any
// other.
func beginRecord(ctx context.Context, pool *store.Pool, project string, read *wholeRead) (tx pgx.Tx, source ReadSource, current cursor, err error) {
	tx, err = pool.Begin(ctx)
	if err != nil {
		return nil, ReadSource{}, cursor{}, fmt.Errorf("open the transaction of the Legion state read of %s: %w", project, err)
	}
	source, current, found, err := lockRecord(ctx, tx, project, read.retires())
	if err != nil || !found {
		_ = tx.Rollback(ctx)
		return nil, ReadSource{}, cursor{}, err
	}
	return tx, source, current, nil
}

// retires reports whether read's record may retire the project's typed address: a good read the
// daemon answered over the bus (transportSnapshot) of a source with an address. Its record takes
// the project's read-source lock alone (beginRecord), and retires the address where the source's
// is typed still (recordAndRetire).
func (read *wholeRead) retires() bool {
	return read.failure == nil && read.transport == transportSnapshot && read.source != BusIdentity
}

// recordAndRetire writes inside tx the step every whole read's record takes (recordRead: read's
// observations where observe is set, its legion_reads row naming reason, and its announcement),
// and retires the project's address where read's record may (wholeRead.retires) and source's
// address is typed still (retireAddress), which retired says: what recordWhole and recordLate
// write of read, beside the cursor's own.
func recordAndRetire(ctx context.Context, tx pgx.Tx, project, reason string, read *wholeRead, source ReadSource, observe bool) (written int64, retired bool, err error) {
	if written, err = recordRead(ctx, tx, project, reason, read, observe); err != nil {
		return 0, false, err
	}
	if read.retires() && source.typed() {
		if retired, err = retireAddress(ctx, tx, project); err != nil {
			return 0, false, err
		}
	}
	return written, retired, nil
}

// lockRecord locks project's position inside tx, a whole read's record (beginRecord), as
// lockCursor does, and where retires is set, a good read over the bus of a project with an
// address, whose record may retire it (retireAddress), it first takes the project's read-source
// lock alone (lockReadSourceWrite), as a write of the setting does. lockCursor reads the address's
// row `for share`, and a retirement updates that row after the cursor is locked, which needs a
// stronger lock of it. A message judged beside the runner (judgeCrowded) opens with lockCursor too:
// had it taken the read-source lock shared and the row `for share` while the record held the
// cursor, it would wait on the cursor and the record on the row, and Postgres would end the
// deadlock by aborting one of them. With the read-source lock held alone, each transaction that
// reads the project's source under that lock (lockPosition) either waits at it, before it holds
// anything the retirement needs, or holds it shared already, and then the record waits for it to
// end before the record locks anything else. Every other record opens as lockCursor does, with
// the read-source lock shared. A read of the bus retires nothing, so its record never takes it
// alone.
func lockRecord(ctx context.Context, tx pgx.Tx, project string, retires bool) (source ReadSource, current cursor, found bool, err error) {
	if retires {
		if err := takeReadSourceLock(ctx, tx, lockReadSourceWrite, project); err != nil {
			return ReadSource{}, cursor{}, false, err
		}
	}
	return lockCursor(ctx, tx, project)
}

// recordLate writes read, the late answer to the snapshot request of a whole read made for owed
// that the intake cut short (Intake.finishLate, awaitLate), in one transaction opened as any
// record's (beginRecord). Where the project's source names another daemon than the one read, after
// a write or a delete of the setting, or the key is no Dispatch project, it writes nothing.
// Otherwise it writes the step every whole read's record takes, with none of the read's
// observations, and the retirement of the project's address where it is typed (recordAndRetire),
// and, for a good answer:
//   - its observations kept pending at its stateSeq (keepPending), where it keeps the cursor as the
//     cursor stands now (readKept: of the daemon the cursor follows, in the store it holds, past its
//     sequence) and no whole read of the project began after it, whose record is the newer word;
//     an answer the cursor has passed keeps nothing, since the events the stream held between have
//     been recorded already, each as its own change, and comes to readMoved, as does one a newer
//     read passed;
//   - ReadReasonAddress and ReadReasonSchema taken out of the reasons the cursor owes, and no other
//     reason, a gap a message added meanwhile among them, with the holder and its count cleared
//     where no reason is left owed, where the cursor still follows the daemon read (dropOwed).
//
// A failed answer changes nothing on the cursor: its reasons stay owed since the cut. The cursor's
// sequence, store, run and schema version never move, and its last_read_started_at keeps the
// read's start, which readWhole wrote before the call.
func recordLate(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (recordResult, error) {
	project := owed.source.Project
	tx, source, current, err := beginRecord(ctx, pool, project, read)
	if err != nil || tx == nil {
		return recordResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if source.Identity() != read.source {
		return recordResult{}, nil
	}
	_, retired, err := recordAndRetire(ctx, tx, project, owed.reason, read, source, false)
	if err != nil {
		return recordResult{}, err
	}
	came := current.outcomeOf(owed, read)
	if came == readKept && current.readBeganAfter(read.started) {
		came = readMoved
	}
	switch came {
	case readFailed:
	case readKept:
		if err := keepPending(ctx, tx, project, read); err != nil {
			return recordResult{}, err
		}
		fallthrough
	default:
		if _, err := dropOwed(ctx, tx, project, read.source, []string{ReadReasonAddress, ReadReasonSchema}); err != nil {
			return recordResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return recordResult{}, fmt.Errorf("commit a late Legion state read of %s: %w", project, err)
	}
	return recordResult{recorded: true, came: came, retired: retired}, nil
}
