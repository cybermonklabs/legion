package legion

// whole_read.go holds the intake's whole read of a daemon's state (dispatch://INFRA-3931, the
// plan's D9): the reasons a read is made, how soon the next one may be and why a read the daemon
// answered fails all the same (ReadReason, ReadRetryAfter, the Err values); the read as it is
// fetched and judged (wholeRead, Intake.fetchWhole, wholeRead.judge; the snapshot over the bus it
// asks for first is in snapshot.go); its record and its log lines (finishWhole, recordWhole,
// lockRecord, wholeReadLine, cutReadLine); and the read made on a project's runner
// (Intake.readWhole, Intake.makeRead, Intake.reads, readCut) and made for a caller outside the
// intake (ReadWhole). What a read's record leaves on the cursor is in cursor.go (cursor.afterRead,
// owedSince).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadRetryAfter is how long a project's whole read waits after the one before it began, for
// every reason, the starting read included (read-rule-cases v11). The cursor keeps the start of the
// project's newest whole read (last_read_started_at), and a write of the setting does not reset
// it. What a call for a read inside the minute does, and which message holds the read until it is
// due, is the read rule's (cursor.readFor). No recurring timer makes a read. A project with no
// read yet has no read to wait after.
const ReadRetryAfter = time.Minute

// The reasons a whole read is made, which legion_reads.reason records and the whole read's log
// line names. There are no others: no recurring timer reads a daemon. A reason that calls for a
// read while one is owed joins the owed read (cursor.readReasons), and the read is recorded under
// the first reason it was owed for and logged with every one it joined (owedRead).
const (
	// ReadReasonStart is a project whose cursor does not follow its read source (ReadSource): no
	// cursor, or one that follows another daemon than the source names, or none at all, as a write
	// of the setting leaves it (settingWritten). It is read at the intake's take-over (which covers
	// the durable's first creation) for a project with an address or whose cursor follows
	// BusIdentity, on a settings change, and at the project's next message that calls for it
	// (judge), so a project with no address is recorded from its first message, at none of them
	// while startBlocked blocks it. Where a message holds it, the redelivery of that message makes
	// it, and neither a take-over nor a settings change does (cursor.readFor). It is due
	// ReadRetryAfter after the project's newest whole read began, as every read is.
	ReadReasonStart = "start"
	// ReadReasonBoot is a boot event that does not follow the cursor: its sequence is not the next
	// one, or it is at or below the cursor under another run (a daemon whose counter went back).
	ReadReasonBoot = "boot"
	// ReadReasonSchema is a boot event above the cursor whose schemaVersion is not the one the
	// cursor holds: the boot moved the store's schema, and a migration may have rewritten what
	// Dispatch observes outside the writes that publish events. No sequence gap stands, so a read
	// made for it, alone or with ReadReasonAddress, whose snapshot is past the cursor keeps the
	// cursor where it stands and its observations pending (cursor.keeps): the events above the
	// cursor are taken from the stream in their order, and the observations are recorded after
	// those at or below the snapshot's sequence, so what lands of them is the migration's rewrites
	// alone (applyBatch). Such a read that fails is owed again for its own reasons, not for
	// ReadReasonRetry (cursor.afterRead), and one that the messages behind it would push past
	// stateMaxWaiting is cut short and owed again (Intake.readWhole, stateKeepWaiting), so it never
	// turns into a catch-up read that records its snapshot over those messages.
	ReadReasonSchema = "schema"
	// ReadReasonGap is a message whose first sequence is past the next one: events the stream no
	// longer holds. A message that does not continue the parts of a split transaction the intake
	// holds (part) is one too, since the transaction cannot be completed.
	ReadReasonGap = "gap"
	// ReadReasonRetry is a read owed since the last one failed. A failed read made for
	// ReadReasonAddress or ReadReasonSchema and no other reason is owed again for its own reasons
	// instead (cursor.afterRead).
	ReadReasonRetry = "retry"
	// ReadReasonStore is a message whose stateId is not the cursor's: it is counted in another
	// store than the one the starting point read, so its sequences say nothing of the cursor's.
	// The read finds the store the daemon the setting names counts in now.
	ReadReasonStore = "store"
	// ReadReasonRefused is a message the database refused for good (refusedForGood): it is not
	// applied, and the read puts the project's observations at the daemon's state. The message is
	// acknowledged, or goes back to the stream where it holds the owed read (cursor.readFor).
	ReadReasonRefused = "refused"
	// ReadReasonAddress is a project whose address is typed (ReadSource.typed), read at a boot of
	// its daemon above the cursor (judge) and at each take-over (Intake.startingPoint): the daemon
	// may run a release that answers the snapshot request, whose good answer retires the address
	// (recordWhole). Where it is not due, a message's call holds it as every read is held, and a
	// take-over's defers one call for when it is due (readAnswer.later), so it is never dropped.
	// No sequence gap stands, so a read made for it, alone or with ReadReasonSchema, keeps the
	// cursor where it stands as a schema read does (cursor.keeps); its pending observations are
	// what the events bring, and recording them after the events writes nothing. As a schema read,
	// such a read that fails is owed again for its own reasons, not for ReadReasonRetry
	// (cursor.afterRead), and one cut short for the messages behind it is owed again
	// (Intake.readWhole), so the address never retires through a read that records its snapshot
	// over moves the stream holds past the cursor.
	ReadReasonAddress = "address"
)

// Why a whole read the daemon answered is a failed read all the same. Each leaves the read owed;
// all but the first record the read's observations, since the state is the project's own.
var (
	// ErrStateOfAnotherProject is a state whose daemon.project is not the setting's project.
	ErrStateOfAnotherProject = errors.New("the daemon serves another project's state")
	// ErrNoStateSeq is a state with no daemon.stateSeq: a daemon without state events.
	ErrNoStateSeq = errors.New("the daemon serves no daemon.stateSeq, so it publishes no state events")
	// ErrStateSeqZero is a state whose daemon.stateSeq is 0: a daemon that has committed no state
	// event, which a daemon with a workflow never serves, since its boot event commits first.
	ErrStateSeqZero = errors.New("the daemon serves daemon.stateSeq 0: it has published no state event")
	// ErrNoDispatchURL is a state whose settings carry no dispatch_url: a daemon that runs no
	// workflow now, so it publishes no state events, whatever it published before. A daemon that
	// never ran one serves daemon.stateSeq 0 too, and this is the reason its read names.
	ErrNoDispatchURL = errors.New("the daemon's settings carry no dispatch_url: it runs no workflow, so it publishes no state events")
	// ErrNoStateID is a state with a daemon.stateSeq and no daemon.stateId: no message can be
	// matched to the store that sequence is counted in.
	ErrNoStateID = errors.New("the daemon serves no daemon.stateId, so its state messages cannot be matched to its store")
)

// wholeReadLine is the log line of each whole read the intake records, at INFO (finishWhole), which
// names the transport the read took its state by (transport: snapshot or address), the project, the
// stateId and the stateRun it read, and the snapshot request it made (request, none for none). A
// read whose source moved before its record logs another line there and records nothing, a read
// the intake cut short for the messages behind it logs cutReadLine and records nothing, and a read
// that a stop of the intake cuts short logs none of them (readWhole).
const wholeReadLine = "legion intake: whole read"

// cutReadLine is the log line of a whole read made where no sequence gap stands (owedRead.noGap)
// that the intake cut short because stateKeepWaiting of its project's messages waited on the
// runner behind it (readWhole, readCut), at INFO, naming the project, every reason the read was
// made for (reasons, comma-separated), how many messages waited (waiting) and the snapshot request
// it made (request, none for none). Nothing of the read is recorded: the cursor owes it again, and
// the messages behind it run in their order.
const cutReadLine = "legion intake: a whole read that keeps the cursor was cut short so the messages behind it run in their order"

// readCut is the cause a whole read made where no sequence gap stands is cut short with
// (readInFlight.cut): waiting of its project's messages wait on the runner behind it, at least
// stateKeepWaiting (Intake.messageKey).
type readCut struct {
	waiting int
}

func (c readCut) Error() string {
	return fmt.Sprintf("%d of the project's messages wait on its runner behind the read", c.waiting)
}

// retiredLine is the log line of a good snapshot read that retired the project's typed address, at
// INFO, after the read's own line (finishWhole), naming the project, the address and the request
// the daemon answered. The address stays the project's identity and its read's fallback
// (ReadSource), and a reader tells it from a typed one (Settings.RetiredAt).
const retiredLine = "legion intake: the project's daemon answered the snapshot request, so its typed address is retired"

// makeRead makes read, the whole read the attempt's message calls for, outside any transaction
// (readWhole), and answers outcomeAgain, so the attempt is made again on the cursor the read left.
// It sets readMade once readWhole has recorded the read, after which the message calls for no read
// of its own (ownRead), and readGood where the read recorded was a good one. A read readWhole did
// not record, its source moved or the intake cut it short, sets neither, and the message is judged
// again on the cursor as it stands: after a cut, one that owes the read again, not due yet, which
// the message holds or joins as the read rule says (cursor.readFor). applyMessage and readRefused
// call it.
func (in *Intake) makeRead(ctx context.Context, attempt *messageAttempt, read owedRead) (outcome, error) {
	// A read waits the accept bound and then the transfer bound, or RequestTimeout of the address
	// read, at the most (fetchSnapshot), 70 s: the message is still in hand, and this restarts its
	// stateAckWait of two minutes.
	in.inProgress(attempt.msg)
	recorded, err := in.readWhole(ctx, read, &attempt.pending)
	if err != nil {
		return outcomeDone, err
	}
	if recorded != nil {
		attempt.readMade, attempt.readGood = true, recorded.failure == nil
	}
	return outcomeAgain, nil
}

// wholeRead is one whole read of a daemon's state as fetchWhole made it, held until it is recorded
// (recordWhole), so a record the database refuses is made again without reading the daemon again.
// source is the identity of the read source the read was made of (ReadSource.Identity), whichever
// transport took the state: the project's address, or BusIdentity.
type wholeRead struct {
	source string
	// stateSeq is the daemon.stateSeq the state serves, stateID its daemon.stateId, stateRun its
	// daemon.stateRun and schemaVersion its daemon.schemaVersion, each nil for none.
	stateSeq      *int64
	stateID       *string
	stateRun      *string
	schemaVersion *int64
	// observations is what the state observes (State.Observations), recorded where observed is
	// true: the daemon answered with the setting's project's state, failed read or not. bytes is
	// the body's size as the read knows it (Client.State, snapshotWait.state).
	observations []Observation
	observed     bool
	bytes        int64
	// started is Dispatch's clock before the call to the daemon: the read's start, which the next
	// read waits ReadRetryAfter after (last_read_started_at), however long the daemon takes to
	// answer. at is Dispatch's clock when the daemon had answered: the read's time, which its
	// legion_reads row and its observations take. took is how long the call took.
	started time.Time
	at      time.Time
	took    time.Duration
	// failure is why the read is a failed one, nil for a good read.
	failure error
	// transport is how the read took its state (transportSnapshot, transportAddress), request the
	// id of the snapshot request it made, "" for none, and unaccepted why a read that made one read
	// the address in its place: no daemon accepted it (Intake.unaccepted).
	transport, request, unaccepted string
}

// fetchWhole reads source's daemon's state and judges it (wholeRead.judge). It asks the daemon for a
// snapshot over the bus first (fetchSnapshot) and reads the project's address over HTTP only where
// no daemon accepts that request, so a daemon of a release that answers no request is read at its
// address as before, and a project with no address is read from the bus alone. An intake with no
// bus client, ReadWhole's, reads the address alone (readAddress). The read's start is started, the
// intake's clock before the request, and its time the intake's clock once the state has come. A
// call presents no credential: `GET /legion/v1/state` authenticates nobody, and neither does the
// bus. Every Client shares the default transport, so a client per read still reuses the connection
// the last read left; its options are the intake's (Intake.stateOptions), none in a program.
func (in *Intake) fetchWhole(ctx context.Context, source ReadSource, started time.Time) *wholeRead {
	call := time.Now()
	read := &wholeRead{source: source.Identity(), started: started}
	var state State
	var err error
	if in.requests == nil {
		state, err = in.readAddress(ctx, source, read)
	} else {
		state, err = in.fetchSnapshot(ctx, source, started, read)
	}
	read.at, read.took = in.clock.Now().UTC(), time.Since(call)
	read.judge(state, err, source.Project)
	return read
}

// readAddress reads source's daemon's state at the project's address over HTTP (Client.State), and
// gives read the transport and the size.
func (in *Intake) readAddress(ctx context.Context, source ReadSource, read *wholeRead) (State, error) {
	read.transport = transportAddress
	state, bytes, err := New(source.StateURL, in.stateOptions...).State(ctx)
	read.bytes = bytes
	return state, err
}

// judge gives read the state's daemon block and judges the state, err being why there is none: a
// read the daemon did not answer, or answered with another project's state, or with a state that
// cannot be a starting point (ErrNoDispatchURL, ErrNoStateSeq, ErrStateSeqZero, ErrNoStateID,
// judged in that order), is a failed read, whichever transport took it. A daemon that runs no
// workflow is judged by its settings first, whatever stateSeq it serves: it commits no state event,
// so it serves stateSeq 0 too.
func (read *wholeRead) judge(state State, err error, project string) {
	if state.Daemon != nil {
		read.stateSeq, read.schemaVersion = state.Daemon.StateSeq, state.Daemon.SchemaVersion
		if state.Daemon.StateID != "" {
			read.stateID = &state.Daemon.StateID
		}
		if state.Daemon.StateRun != "" {
			read.stateRun = &state.Daemon.StateRun
		}
	}
	switch {
	case err != nil:
		read.failure = err
		return
	case state.Daemon == nil || state.Daemon.Project != project:
		served := ""
		if state.Daemon != nil {
			served = state.Daemon.Project
		}
		read.failure = fmt.Errorf("%w: it serves %q, and the read is %s's", ErrStateOfAnotherProject, served, project)
		return
	}
	read.observations, read.observed = state.Observations(), true
	switch seq := read.stateSeq; {
	case JSONString(state.Settings["dispatch_url"]) == "":
		read.failure = ErrNoDispatchURL
	case seq == nil:
		read.failure = ErrNoStateSeq
	case *seq == 0:
		read.failure = ErrStateSeqZero
	case read.stateID == nil:
		read.failure = ErrNoStateID
	}
}

// ReadWhole is the intake's whole read (Intake.readWhole) of setting's daemon for reason, made once
// and on Dispatch's wall clock, for a caller that is not on the project's runner. It is the test
// seam of the read's record: the record's tests outside this package (api/legion_board_test.go,
// api/legion_issue_capture_test.go) and this package's own tests drive the intake's own read
// through it, and the intake itself calls readWhole. Its intake is built as NewIntake builds one,
// with every map, but for the durable and the bus client (newIntake), so its read reads setting's
// address alone (fetchWhole), as the project's read source, typed or retired as setting says. Its
// record clears every reason the project's cursor owes as it begins, as the record of a read the
// read rule makes does (owedRead.clears). It answers readWhole's error, or the error of the cursor
// it could not read (position).
func ReadWhole(ctx context.Context, pool *store.Pool, setting Settings, reason string) error {
	in := newIntake(pool, nil)
	_, current, _, err := in.position(ctx, setting.Project)
	if err != nil {
		return err
	}
	owed := readOf(ReadSource{Project: setting.Project, StateURL: setting.StateURL, RetiredAt: setting.RetiredAt}, reason)
	owed.clears = current.readReasons
	var pending *wholeRead
	_, err = in.readWhole(ctx, owed, &pending)
	return err
}

// readWhole reads the daemon of owed's read source whole and records it (D9's whole read, made for a
// reason and never on a timer), for owed's reasons, which name the one legion_reads records
// (owedRead): the state through the daemon's snapshot or its address (fetchWhole), its
// observations at one moment, the intake's now or just after the project's newest row
// (recordObservations), a legion_reads row of kind `read` at the intake's now, and the project's
// cursor set to the daemon's own
// daemon.stateSeq, daemon.stateId and daemon.schemaVersion, which takes the cursor back too after a
// database restore took the daemon's counter back, and to its daemon.stateRun where it serves one
// (recordWhole). A read that fails, and one fetchWhole judges failed, records a failed legion_reads
// row naming why, its observations where the state is the project's own, and leaves the read owed.
// Each read it records is announced on StateChannel and logged at INFO with its reasons
// (finishWhole, wholeReadLine).
//
// Before it calls the daemon, it writes the read's start on the project's cursor and empties the
// sequences the cursor skipped past stateMaxWaiting (writeReadStart, read-rule-cases row 7.6), so
// a read that a stop of the intake cuts short keeps its start. From the read's start until
// readWhole returns, the intake knows that start as the start of the read in flight on the
// project's runner (reading).
//
// A read whose every reason is one made where no sequence gap stands (owedRead.noGap) is fetched
// under a context of its own, which the intake cuts once stateKeepWaiting of the project's
// messages wait on the runner behind it (readInFlight.cut, Intake.messageKey). Such a read holds
// the runner as every read does, and a message past stateMaxWaiting would be judged beside it,
// acknowledged unapplied, and leave a gap read owed that records its snapshot over the moves the
// read keeps the cursor for (judgeCrowded, cursor.afterRead). A read so cut whose fetch failed is
// neither recorded nor kept in pending: the cursor owes every reason it was made for again
// (cutShort), and readWhole answers nil. The read is then owed and not due, since its start was
// written: the message behind it that the read rule names holds it until it is due, and a
// take-over's or a wake's call defers one call for it (cursor.readFor, startingPoint). A read
// whose fetch ended good before the cut reached it is recorded as any read, and no other read is
// ever cut.
//
// It keeps the read it fetched in pending until it is recorded, so an attempt made again after a
// refused record records that read rather than reading the daemon again. It answers the read as it
// was recorded, failed or good, and nil where it was not recorded: when the project's source moved
// meanwhile (recordWhole), and when the intake cut it short. It answers an error only for a write
// the database refused, the record, the write of the read's start, which empties the skipped
// sequences, or the reasons a read cut short leaves owed, and for a stop that cut the read short.
func (in *Intake) readWhole(ctx context.Context, owed owedRead, pending **wholeRead) (*wholeRead, error) {
	read := *pending
	project := owed.source.Project
	if read == nil || read.source != owed.source.Identity() {
		started := in.clock.Now().UTC()
		if err := writeReadStart(ctx, in.pool, project, started); err != nil {
			return nil, err
		}
		fetch, cut := context.WithCancelCause(ctx)
		defer cut(nil)
		flight := readInFlight{started: started}
		if owed.noGap() {
			flight.cut = cut
		}
		in.reads(project, &flight)
		defer in.reads(project, nil)
		read = in.fetchWhole(fetch, owed.source, started)
		if err := ctx.Err(); err != nil {
			// The read was cut short by the stop, not by the daemon: nothing is recorded but its
			// start, written above, which the next read waits ReadRetryAfter after (row 7.6).
			return nil, err
		}
		var short readCut
		if read.failure != nil && errors.As(context.Cause(fetch), &short) {
			return nil, in.cutShort(ctx, owed, read, short)
		}
		*pending = read
	}
	recorded, err := in.finishWhole(ctx, owed, read)
	if err != nil {
		return nil, err
	}
	*pending = nil
	return recorded, nil
}

// cutShort leaves owed, a whole read the intake cut short with cut (readWhole), owed again on its
// project's cursor: every reason it was made for that the cursor does not owe yet, after those it
// owes (oweAgain), with the holder and its count of hand-backs as they are. It records nothing of
// read, and logs cutReadLine.
func (in *Intake) cutShort(ctx context.Context, owed owedRead, read *wholeRead, cut readCut) error {
	project := owed.source.Project
	if err := oweAgain(ctx, in.pool, project, owed.joined); err != nil {
		return err
	}
	in.logger().Info(cutReadLine, "project", project, "reasons", strings.Join(owed.joined, ","), "waiting", cut.waiting,
		"request", read.loggedRequest())
	return nil
}

// reads records flight as the whole read in flight on project's runner (reading), with no message
// past stateMaxWaiting judged since it began, and nil as no read in flight.
func (in *Intake) reads(project string, flight *readInFlight) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if flight == nil {
		delete(in.reading, project)
		return
	}
	in.reading[project] = *flight
}

// finishWhole records read, made for owed (recordWhole, which announces it on StateChannel), then
// logs it on the intake's logger (wholeReadLine), naming owed's recorded reason as its reason and
// every reason it joined as its reasons, comma-separated, and the retirement of the project's typed
// address the record made (retiredLine), and answers the read as it was recorded. A read it does
// not record, its source moved, it logs with a line of its own and answers as nil. A record
// Postgres refused is recorded as a failed read instead, its failure `record: <why>` and none of
// its observations, so the last good observations stand and the read is owed rather than its
// project's runner held on a value the database will never take. An error is answered only when
// that record is refused too: the database itself is failing, and the caller tries the record
// again in place.
func (in *Intake) finishWhole(ctx context.Context, owed owedRead, read *wholeRead) (*wholeRead, error) {
	project := owed.source.Project
	recorded, written, retired, err := recordWhole(ctx, in.pool, owed, read)
	if err != nil && ctx.Err() == nil {
		in.logger().Warn("legion intake: record a whole read; recording it as a failed read", "project", project, "reason", owed.reason, "error", err)
		refused := *read
		refused.failure, refused.observed = fmt.Errorf("record: %w", err), false
		if recorded, written, retired, err = recordWhole(ctx, in.pool, owed, &refused); err == nil {
			read = &refused
		}
	}
	if err != nil || !recorded {
		if err == nil {
			in.logger().Info("legion intake: the Legion setting changed during a whole read; it is not recorded", "project", project, "reason", owed.reason)
		}
		return nil, err
	}
	request := read.loggedRequest()
	attributes := []any{"project", project, "reason", owed.reason, "reasons", strings.Join(owed.joined, ","),
		"transport", read.transport, "request", request,
		"stateSeq", logValue(read.stateSeq), "stateId", logValue(read.stateID), "stateRun", logValue(read.stateRun),
		"bytes", read.bytes, "duration", read.took, "started", read.started, "ok", read.failure == nil, "rows", written}
	if read.unaccepted != "" {
		attributes = append(attributes, "unaccepted", read.unaccepted)
	}
	if read.failure != nil {
		attributes = append(attributes, "error", read.failure.Error())
	}
	in.logger().Info(wholeReadLine, attributes...)
	if retired {
		in.logger().Info(retiredLine, "project", project, "address", read.source, "request", request)
	}
	return read, nil
}

// loggedRequest is the snapshot request read made as its log lines name it (request): its id, or
// none for none.
func (read *wholeRead) loggedRequest() any {
	if read.request == "" {
		return "none"
	}
	return read.request
}

// recordWhole writes read, made for owed, in one transaction that holds the project's position
// (lockRecord): the step every whole read's record takes (recordRead: its observations where it
// observed them, its legion_reads row naming owed's recorded reason, and its announcement), then
// the cursor the read leaves (cursor.afterRead), in one statement (writeCursor). That write sets
// the read's start once more: readWhole wrote it before the call to the daemon (read-rule-cases
// row 7.6), and writeCursor keeps the later of the two. A project with no cursor is given one that
// follows no daemon before anything is computed, so a message past stateMaxWaiting that
// judgeCrowded judges while the read is in flight either waits for this record or is seen by it,
// and nothing it recorded is written over (R3-h, read-rule-cases' second invariant). readWhole
// gave a cursor before the call to every Dispatch project, so only a project whose cursor went
// meanwhile has none here. A good read deletes the project's held parts (part), which its snapshot
// holds, and so does a read of a cursor that followed another daemon. A failed read of the daemon
// the cursor follows keeps them: the read holds none of the events, and a part held is applied
// whole when its transaction's last part arrives.
//
// A read that leaves the cursor where it stands (cursor.keeps), one made where no sequence gap
// stands whose snapshot is past the cursor, records none of its observations: it keeps them
// pending at the snapshot's sequence (keepPending), over any a read before it kept, and keeps the
// held parts. The events above the cursor are taken from the stream after it, and the batch that
// moves the cursor to the snapshot's sequence records the observations after the events at or
// below it (applyBatch). Every other good read, and every read of a cursor that followed another
// daemon, drops the pending snapshot unrecorded (dropPending): its own record is the newer word.
//
// A good read the daemon answered over the bus (transportSnapshot) of a project whose address is
// typed retires that address in the same transaction (retireAddress), and retired says so. The
// address stays the project's source, typed or retired, so the retirement moves no cursor and the
// cursor left follows the same daemon. Such a read's transaction opens with the project's
// read-source lock held alone (lockRecord), since the retirement writes the setting's row.
//
// recorded is false where the project's source names another daemon than the one read
// (ReadSource.Identity), as a write or a delete of the setting during the read leaves it, and
// where the key is no Dispatch project. Where the source names another daemon, nothing of the read
// is written but its start (last_read_started_at), which readWhole wrote before the call already
// and which this writes again, the later of the two kept: the daemon was read all the same, so the
// read that the change calls for waits ReadRetryAfter after it.
func recordWhole(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (recorded bool, written int64, retired bool, err error) {
	project := owed.source.Project
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, 0, false, fmt.Errorf("open the transaction of the Legion state read of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	retires := read.failure == nil && read.transport == transportSnapshot
	source, current, found, err := lockRecord(ctx, tx, project, retires)
	if err != nil || !found {
		return false, 0, false, err
	}
	if source.Identity() != read.source {
		if _, err := tx.Exec(ctx, `
			update legion_event_cursors set last_read_started_at = greatest(last_read_started_at, $2) where project = $1
		`, project, read.started); err != nil {
			return false, 0, false, fmt.Errorf("record the start of a whole read of %s whose source moved: %w", project, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return false, 0, false, fmt.Errorf("commit the start of a whole read of %s whose source moved: %w", project, err)
		}
		return false, 0, false, nil
	}
	kept := current.keeps(owed, read)
	if written, err = recordRead(ctx, tx, project, owed.reason, read, !kept); err != nil {
		return false, 0, false, err
	}
	if retires && source.typed() {
		if retired, err = retireAddress(ctx, tx, project); err != nil {
			return false, 0, false, err
		}
	}
	if err := writeCursor(ctx, tx, project, current.afterRead(owed, read)); err != nil {
		return false, 0, false, fmt.Errorf("set where the Legion events of %s stand: %w", project, err)
	}
	switch {
	case kept:
		if err := keepPending(ctx, tx, project, read); err != nil {
			return false, 0, false, err
		}
	case read.failure == nil || !current.follows(read.source):
		if err := dropPending(ctx, tx, project); err != nil {
			return false, 0, false, err
		}
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return false, 0, false, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, false, fmt.Errorf("commit the Legion state read of %s: %w", project, err)
	}
	return true, written, retired, nil
}

// lockRecord opens the transaction tx of a whole read's record of project (recordWhole) as
// lockCursor does, and where retires is set, a good read over the bus whose record may retire the
// project's typed address (retireAddress), it first takes the project's read-source lock alone
// (lockReadSourceWrite), as a write of the setting does. lockCursor reads the address's row `for
// share`, and a retirement updates that row after the cursor is locked, which needs a stronger
// lock of it. A message judged beside the runner (judgeCrowded) opens with lockCursor too: had it
// taken the read-source lock shared and the row `for share` while the record held the cursor, it
// would wait on the cursor and the record on the row, and Postgres would end the deadlock by
// aborting one of them. With the read-source lock held alone, each transaction that reads the
// project's source under that lock (lockPosition) either waits at it, before it holds anything the
// retirement needs, or holds it shared already, and then the record waits for it to end before
// the record locks anything else. Every other record opens as lockCursor does, with the
// read-source lock shared.
func lockRecord(ctx context.Context, tx pgx.Tx, project string, retires bool) (source ReadSource, current cursor, found bool, err error) {
	if retires {
		if err := takeReadSourceLock(ctx, tx, lockReadSourceWrite, project); err != nil {
			return ReadSource{}, cursor{}, false, err
		}
	}
	return lockCursor(ctx, tx, project)
}
