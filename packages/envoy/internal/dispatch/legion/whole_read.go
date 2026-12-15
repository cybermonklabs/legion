package legion

// whole_read.go holds the intake's whole read of a daemon's state: the reasons a read is made,
// how soon the next one may be and why a read the daemon answered fails all the same (ReadReason,
// ReadRetryAfter, the Err values); the read as it is fetched and judged (wholeRead,
// Intake.fetchWhole, wholeRead.judge; the snapshot over the bus it asks for first is in
// snapshot.go); what the read comes to on the cursor, decided once (readOutcome, cursor.outcomeOf,
// cursor.keeps); its record and its log lines (finishWhole, recordWhole, beginRecord,
// recordAndRetire, wholeReadLine, cutReadLine); the read made on a project's runner
// (Intake.readWhole, fetchedRead, Intake.makeRead, Intake.reads, readCut), the wait for a
// snapshot's answer on the intake's clock (Intake.awaitAnswer, Intake.awaitClock), and the late
// answer of one the intake cut short (Intake.awaitLate, Intake.finishLate, recordLate,
// Intake.unanswered, unansweredLine); and the read made for a caller outside the intake
// (ReadWhole). The replay of the messages the stream holds past the cursor, before a read's
// record, is in replay.go (Intake.replaySnapshot). What a read's record leaves on the cursor is in
// cursor.go (cursor.afterRead, owedSince).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadRetryAfter is how long a project's whole read waits after the one before it began, for
// every reason, the starting read included. The cursor keeps the start of the project's newest
// whole read (last_read_started_at), and a write of the setting does not reset it. What a call for
// a read inside the minute does, and which message holds the read until it is due, is the read
// rule's (cursor.readFor). No recurring timer makes a read. A project with no read yet has no read
// to wait after.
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
	// stateMaxWaiting is cut short and owed again, its answer recorded once it comes, kept pending
	// where it is still past the cursor (Intake.readWhole, Intake.awaitLate, recordLate), so it
	// never turns into a catch-up read that records its snapshot over those messages.
	ReadReasonSchema = "schema"
	// ReadReasonGap is a message past the next sequence or acknowledged unapplied past the cap.
	// Before any whole read it is among the reasons of, the intake fills from retained messages.
	// A completed fill removes the gap reason. A remaining hole requires a good snapshot to
	// authorize replay across missing sequences, not to merge later retained moves: replaySnapshot
	// writes those separately before recording observations. Failed stream requests are retried.
	// A split transaction whose continuation is absent also calls for this read; the good snapshot
	// authorizes recording its surviving committed parts.
	ReadReasonGap = "gap"
	// ReadReasonRetry is a read owed since the last one failed. Failed address, schema, store and
	// refused reads retain their own reasons instead, so their later read still keeps the cursor.
	ReadReasonRetry = "retry"
	// ReadReasonStore is a message whose stateId is not the cursor's: it is counted in another
	// store than the one the starting point read, so its sequences say nothing of the cursor's.
	// The read finds the store the daemon the setting names counts in now.
	ReadReasonStore = "store"
	// ReadReasonRefused is a message whose events the database refused for good. Its cursor
	// advances without those events, but later retained transitions are applied individually.
	// The read keeps its observations pending while its stateSeq is above the cursor.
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
	// (cursor.afterRead), and one cut short for the messages behind it is owed again, its answer
	// recorded once it comes (Intake.awaitLate); where no daemon answers the cut read's request
	// within the accept bound, the address read is owed no more until the next boot or take-over
	// (Intake.unanswered). The address retires at the daemon's first good snapshot read, whatever
	// its reason. Retained moves remain separate changes: the intake fills before a moving read
	// and replays its verified prefix before recording it (Intake.fill, Intake.replaySnapshot).
	ReadReasonAddress = "address"
)

// Why a whole read the daemon answered is a failed read all the same. Each leaves the read owed;
// all but the first record the read's observations, since the state is the project's own, but for
// a read the intake's replay places nothing against (recordWhole): one made where the intake reads
// the stream, of the source the cursor follows, while the cursor holds a baseline and names no
// stream position. A failed starting read of a new project records them.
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
// stateId and the stateRun it read, and the snapshot request it made (request, none for none). The
// late answer of a read the intake cut short logs it too, with late and pending (finishLate). A
// read whose source moved before its record logs sourceMovedLine and records nothing, a read the
// intake cut short for the messages behind it logs cutReadLine and records nothing, and a read that
// a stop of the intake cuts short logs none of them (readWhole).
const wholeReadLine = "legion intake: whole read"

// sourceMovedLine is the log line of a whole read, or of the late answer of one the intake cut
// short, whose project's source names another daemon than the one read when it lands, after a write
// or a delete of the setting, at INFO, naming the project and the read's reason: it is not recorded
// (finishWhole, finishLate).
const sourceMovedLine = "legion intake: the Legion setting changed during a whole read; it is not recorded"

// cutReadLine is the log line of a whole read made where no sequence gap stands (owedRead.noGap)
// that the intake cut short because stateKeepWaiting of its project's messages were keyed to its
// runner and unfinished, the message that made the read among them (readWhole, readCut), at INFO,
// naming the project, every reason the read was made for (reasons, comma-separated), how many
// messages waited (waiting) and the snapshot request it made (request, none for a read cut as it
// registered, which makes none). Nothing of the read is recorded then: the cursor owes it again,
// the messages behind it run in their order, and an answer to its request is recorded once it comes
// (awaitLate, finishLate).
const cutReadLine = "legion intake: a whole read that keeps the cursor was cut short so the messages behind it run in their order"

// unansweredLine is the log line of a whole read made for ReadReasonAddress alone that the intake
// cut short (cutReadLine) and whose snapshot request no daemon answered within the accept bound of
// the read's start (awaitLate), at INFO, naming the project, the request and the bound: no daemon of
// a release that answers the request runs, so the cursor owes the address read no more, and the
// project's next boot or take-over asks again (ReadReasonAddress). It is logged where the cursor
// still followed the daemon read (dropOwed).
const unansweredLine = "legion intake: no daemon answered the snapshot request of a whole read cut short, so the project's address read is owed no more"

// readCut is the cause a whole read made where no sequence gap stands is cut short with
// (readInFlight.cut): waiting of its project's messages are keyed to its runner and unfinished, the
// message that made the read among them, at least stateKeepWaiting (Intake.cutCrowded).
type readCut struct {
	waiting int
}

func (c readCut) Error() string {
	return fmt.Sprintf("%d of the project's messages wait on its runner behind the read", c.waiting)
}

// wasCut reports whether ctx is a fetch the intake cut short (readCut): a whole read's own context
// (readWhole), whose cause a stop of the intake does not replace once the cut came first.
func wasCut(ctx context.Context) bool {
	var cut readCut
	return errors.As(context.Cause(ctx), &cut)
}

// retiredLine is the log line of a good snapshot read that retired the project's typed address, at
// INFO, after the read's own line (finishWhole), naming the project, the address and the request
// the daemon answered. The address stays the project's identity and its read's fallback
// (ReadSource), and a reader tells it from a typed one (Settings.RetiredAt).
const retiredLine = "legion intake: the project's daemon answered the snapshot request, so its typed address is retired"

// makeRead makes read, the whole read the attempt's message calls for, outside any transaction
// (readWhole), and answers outcomeAgain, so the attempt is made again on the cursor the read left.
// It sets readMade once readWhole has recorded the read, after which the message calls for no read
// of its own (ownRead), and readGood where the read recorded was a good one that kept or moved the
// cursor (readOutcome). A read readWhole did not record, its source moved or the intake cut it
// short, sets neither, and the message is judged again on the cursor as it stands: after a cut, one
// that owes the read again, not due yet, which the message holds or joins as the read rule says
// (cursor.readFor). applyMessage and readRefused call it.
func (in *Intake) makeRead(ctx context.Context, attempt *messageAttempt, read owedRead) (outcome, error) {
	// A read waits the accept bound and then the transfer bound, or RequestTimeout of the address
	// read, at the most (fetchSnapshot), 70 s: the message is still in hand, and this restarts its
	// stateAckWait of two minutes.
	in.inProgress(attempt.msg)
	recorded, came, err := in.readWhole(ctx, read, attempt.msg, &attempt.pending)
	if err != nil {
		return outcomeDone, err
	}
	if recorded != nil {
		attempt.readMade, attempt.readGood = true, came == readKept || came == readMoved
	}
	return outcomeAgain, nil
}

// fetchedRead is a whole read fetchWhole made that readWhole has not recorded yet, and what its
// replay answered so far (Intake.replaySnapshot), which a replay of the same read made again goes on
// from: an attempt made again after a refused record records that read, rather than reading the
// daemon again, and names nothing its replay named. The zero value holds no read.
type fetchedRead struct {
	read   *wholeRead
	replay replayResult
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
	// legion_reads row and its observations take. took is how long after its start the daemon had
	// answered, on the same clock.
	started time.Time
	at      time.Time
	took    time.Duration
	// floor is the least stream end observed before a request by the reads of the project since the
	// cursor's baseline last moved, this read's among them (writeReadStart), nil where none was read.
	// It stays fixed: a message of the snapshot's store, or of the cursor's above its sequence, stored
	// after it is observably after the existing cursor's baseline (placer), however many reads a
	// cut or a stop ended before this one.
	floor *int64
	// failure is why the read is a failed one, nil for a good read.
	failure error
	// transport is how the read took its state (transportSnapshot, transportAddress), request the
	// id of the snapshot request it made, "" for none, and unaccepted why a read that made one read
	// the address in its place: no daemon accepted it (Intake.unaccepted).
	transport, request, unaccepted string
	// late is the wait for the answer to the read's snapshot request where the intake cut the read
	// short after that request may have reached the stream (fetchSnapshot), which goes on beside the
	// project's runner (Intake.awaitLate), and nil for every other read but one whose cut came after
	// the address read in its place had answered, which readWhole records as any read.
	late *snapshotWait
}

// ofSnapshotRun reports whether message is of the run of read's snapshot: of the store the read
// found, under the stateRun it found, or under any run where it found none. It is for a read that
// names a store.
func (read *wholeRead) ofSnapshotRun(message stateMessage) bool {
	return message.StateID == *read.stateID && (read.stateRun == nil || message.Run == *read.stateRun)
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
	read := &wholeRead{source: source.Identity(), started: started}
	var state State
	var err error
	if in.requests == nil {
		state, err = in.readAddress(ctx, source, read)
	} else {
		state, err = in.fetchSnapshot(ctx, source, started, read)
	}
	at := in.clock.Now()
	read.at, read.took = at.UTC(), at.Sub(started)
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
// address alone (fetchWhole), as the project's read source, typed or retired as setting says, and
// reads no stream sequence of its own: a good read it records sets the cursor's stream position
// from a floor an earlier read kept (writeReadStart, wholeRead.floor), or keeps the one the cursor
// had in the same store (cursor.afterRead), and leaves it none otherwise. Its record clears every
// reason the project's cursor owes as it begins, as the record of a read the read rule makes does
// (owedRead.clears). It answers readWhole's error, or the error of the cursor it could not read
// (position).
func ReadWhole(ctx context.Context, pool *store.Pool, setting Settings, reason string) error {
	in := newIntake(pool, nil)
	_, current, _, err := in.position(ctx, setting.Project)
	if err != nil {
		return err
	}
	owed := readOf(ReadSource{Project: setting.Project, StateURL: setting.StateURL, RetiredAt: setting.RetiredAt}, reason)
	owed.clears = current.readReasons
	var pending fetchedRead
	_, _, err = in.readWhole(ctx, owed, nil, &pending)
	return err
}

// readWhole reads the daemon of owed's read source whole and records it, for the delivery of msg,
// nil for none, made for a reason and never on a timer, for owed's reasons, which name the one
// legion_reads records (owedRead): the state through the daemon's snapshot or its address
// (fetchWhole), its observations at one moment, the intake's now or just after the project's newest
// row (recordObservations), a legion_reads row of kind `read` at the intake's now, and the
// project's cursor set to the daemon's own daemon.stateSeq, daemon.stateId and
// daemon.schemaVersion, which takes the cursor back too after a database restore took the daemon's
// counter back, and to its daemon.stateRun where it serves one (recordWhole). A read that fails,
// and one fetchWhole judges failed, records a failed legion_reads row naming why, and its
// observations where the state is the project's own, but where the intake's replay places nothing
// against them (recordWhole), and leaves the read owed. Each read it records is announced on
// StateChannel and logged at INFO with its reasons (finishWhole, wholeReadLine).
//
// Before the record, it replays the messages the stream holds past the cursor (replaySnapshot),
// for msg, which the replay tells NATS is still in hand.
//
// Before it calls the daemon, it reads the notification stream's last sequence on the state lanes
// (streamFloor), which a good read that moves the cursor sets as the cursor's stream position, and
// writes the read's start on the project's cursor and empties the sequences the cursor skipped past
// stateMaxWaiting (writeReadStart), so a read that a stop of the intake cuts short keeps its start.
// From the read's start until readWhole returns, the intake knows that start as the start of the
// read in flight on the project's runner (reading).
//
// A read whose every reason is one made where no sequence gap stands (owedRead.noGap) is fetched
// under a context of its own, which the intake cuts once stateKeepWaiting of the project's messages
// are keyed to its runner and unfinished, the message that made the read among them: as the read
// registers, where they are there already, and as each later message is keyed (readInFlight.cut,
// Intake.cutCrowded). Such a read holds the runner as every read does, and a message past
// stateMaxWaiting is judged beside it and acknowledged unapplied, its events taken from the stream
// afterwards by the fill a message past the cap queues, or the one its redelivery makes
// (judgeCrowded, Intake.fill); the cut keeps the messages behind
// the read running in their order meanwhile. A read cut as it registers makes no fetch, so it
// publishes no request. A read so cut whose fetch failed is neither recorded nor kept in pending:
// the cursor owes every reason it was made for again (cutShort), and readWhole answers nil. The
// read is then owed and not due, since its start was written: the message behind it that the read
// rule names holds it until it is due, and a take-over's or a wake's call defers one call for it
// (cursor.readFor, startingPoint).
// A read cut after its request may have reached the stream keeps its answer: the daemon serves it,
// charged to the project's stream budget, whatever Dispatch does, so the intake still takes it and
// records it as a late read (awaitLate). A read whose fetch ended good before the cut reached it is
// recorded as any read, and no other read is ever cut.
//
// It keeps the read it fetched in pending until it is recorded, beside what the read's replay
// answered (fetchedRead), so an attempt made again after a refused record records that read rather
// than reading the daemon again, and its replay goes on from where the last one ended. It answers
// the read as it was recorded, failed or good, and what it came to on the cursor (readOutcome),
// and nil where it was not recorded: when the project's source moved meanwhile (recordWhole), and
// when the intake cut it short. It answers an error only for a write the database refused, the
// record, the write of the read's start, which empties the skipped sequences, or the reasons a
// read cut short leaves owed, and for a stop that cut the read short.
func (in *Intake) readWhole(ctx context.Context, owed owedRead, msg *natsgo.Msg, pending *fetchedRead) (*wholeRead, readOutcome, error) {
	read := pending.read
	project := owed.source.Project
	if read == nil || read.source != owed.source.Identity() {
		started := in.clock.Now().UTC()
		floor, err := writeReadStart(ctx, in.pool, project, started, in.streamFloor(ctx))
		if err != nil {
			return nil, readFailed, err
		}
		fetch, cut := context.WithCancelCause(ctx)
		defer cut(nil)
		flight := readInFlight{started: started}
		if owed.noGap() {
			flight.cut = cut
		}
		in.reads(project, &flight)
		defer in.reads(project, nil)
		if fetch.Err() == nil {
			read = in.fetchWhole(fetch, owed.source, started)
		} else {
			// Cut as it registered, or stopped: no fetch, so no request goes out.
			read = &wholeRead{source: owed.source.Identity(), started: started, failure: context.Cause(fetch)}
		}
		read.floor = floor
		if read.late != nil {
			// The late wait takes the answer to the cut read's request beside the runner, and ends
			// at once where a stop ended the handling.
			in.awaitLate(ctx, owed, read)
		}
		if err := ctx.Err(); err != nil {
			// The read was cut short by the stop, not by the daemon: nothing is recorded but its
			// start, written above, which the next read waits ReadRetryAfter after.
			return nil, readFailed, err
		}
		var short readCut
		if read.failure != nil && errors.As(context.Cause(fetch), &short) {
			return nil, readFailed, in.cutShort(ctx, owed, read, short)
		}
		*pending = fetchedRead{read: read}
	}
	// A replay that fails part way has recorded what it answers so far: the replay made again goes on
	// from it, past the stream position its commits moved.
	replay, err := in.replaySnapshot(ctx, owed, msg, read, pending.replay)
	pending.replay = replay
	if err != nil {
		return nil, readFailed, err
	}
	if in.replayed != nil {
		in.replayed()
		if err := ctx.Err(); err != nil {
			return nil, readFailed, err
		}
	}
	recorded, came, err := in.finishWhole(ctx, owed, read, replay)
	if err != nil {
		return nil, readFailed, err
	}
	*pending = fetchedRead{}
	return recorded, came, nil
}

// cutShort leaves owed, a whole read the intake cut short with cut (readWhole), owed again on its
// project's cursor: every reason it was made for that the cursor does not owe yet, after those it
// owes, where the cursor still follows the daemon read (oweAgain), with the holder and its count of
// hand-backs as they are. It records nothing of read, and logs cutReadLine.
func (in *Intake) cutShort(ctx context.Context, owed owedRead, read *wholeRead, cut readCut) error {
	project := owed.source.Project
	if err := oweAgain(ctx, in.pool, project, read.source, owed.joined); err != nil {
		return err
	}
	in.logger().Info(cutReadLine, "project", project, "reasons", strings.Join(owed.joined, ","), "waiting", cut.waiting,
		"request", cmp.Or(read.request, "none"))
	return nil
}

// reads records flight as the whole read in flight on project's runner (reading), with no message
// past stateMaxWaiting judged since it began, and cuts it at once where it keeps the cursor and its
// project's runner holds stateKeepWaiting messages already (cutCrowded); nil records no read in
// flight.
func (in *Intake) reads(project string, flight *readInFlight) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if flight == nil {
		delete(in.reading, project)
		return
	}
	in.reading[project] = *flight
	in.cutCrowded(project)
}

// awaitLate waits, beside the project's runner, for the answer to the snapshot request of read, a
// whole read made for owed that the intake cut short after that request may have reached the
// stream (readWhole, wholeRead.late), under the bounds its fetch had, on the intake's clock
// (awaitAnswer): the answer's first message within the accept bound of the read's start, the
// request's requestedAt, and its end within the transfer bound of that message, or of the cut where
// that message came before it, an answer that has not ended by then given up as a failed one
// (snapshotWait.giveUp). An answer that ends, good or failed, queues its record on the project's
// runner (finishLate), and a request no message answered within the accept bound queues the drop
// of the address read where the read was made for ReadReasonAddress alone (unanswered); either
// reads no address. It forgets the request once it has done one or the other, and at ctx's end,
// the stop of the subscription the read ran under, after which it queues nothing; a call it queues
// at a stop is dropped (delivery.HeldDurable.Queue), so nothing of it writes once the intake has
// stopped. It is the one place that forgets a request a read cut short handed over. It holds none
// of the reads in flight (takeRead): the daemon serves the answer whatever Dispatch does, and the
// late wait only takes it.
func (in *Intake) awaitLate(ctx context.Context, owed owedRead, read *wholeRead) {
	project, wait := owed.source.Project, read.late
	go func() {
		defer in.forgetSnapshot(read.request)
		accept, stop := in.clock.WithTimeout(ctx, read.started.Add(in.acceptBound).Sub(in.clock.Now()))
		defer stop()
		switch in.awaitAnswer(ctx, wait, accept) {
		case answerStopped:
			return
		case acceptPassed:
			if slices.Equal(owed.joined, []string{ReadReasonAddress}) {
				in.durable.Queue(project, func(ctx context.Context) { in.unanswered(ctx, owed, read) })
			}
			return
		case transferPassed:
			wait.giveUp(in.transferBound)
		}
		in.durable.Queue(project, func(ctx context.Context) { in.finishLate(ctx, owed, read) })
	}()
}

// answerEnd is which end the wait for the answer to a snapshot request came to (awaitAnswer).
type answerEnd int

const (
	// answerEnded is an answer that ended, whole or failed, within its bounds.
	answerEnded answerEnd = iota
	// acceptPassed is a request no message answered within the accept bound: the wait takes no
	// message from then on (snapshotWait.expire).
	acceptPassed
	// transferPassed is an answer that began and had not ended once the transfer bound passed.
	transferPassed
	// answerStopped is a ctx that ended first.
	answerStopped
)

// awaitAnswer waits on the intake's clock for wait's answer: its first message until accept ends, a
// context of ctx's that ends at the accept bound (Intake.clock's WithTimeout), and then its end
// until the transfer bound has passed (awaitClock) from the moment the first message came, or from
// then where it came before; and answers which end came first. Where accept ends with no message,
// the wait takes none from then on (snapshotWait.expire), unless the first message came as the
// bound passed, and the wait then goes on for the answer's end. The two waits for an answer count
// the accept bound from different moments, and each acts on the end on its own: a fetch reads the
// address in the request's place, or gives the answer up (fetchSnapshot), and a late wait drops
// the address read, or gives the answer up (awaitLate).
func (in *Intake) awaitAnswer(ctx context.Context, wait *snapshotWait, accept context.Context) answerEnd {
	if !awaitBound(wait.answered, accept) {
		if ctx.Err() != nil {
			return answerStopped
		}
		if wait.expire() {
			return acceptPassed
		}
	}
	if !in.awaitClock(ctx, wait.ended, in.transferBound) {
		if ctx.Err() != nil {
			return answerStopped
		}
		return transferPassed
	}
	return answerEnded
}

// awaitClock waits for done to close, for d to pass on the intake's clock or for ctx to end, and
// reports whether done closed by the time it returns. It leaves no deadline armed on the clock.
func (in *Intake) awaitClock(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	bound, stop := in.clock.WithTimeout(ctx, d)
	defer stop()
	return awaitBound(done, bound)
}

// awaitBound waits for done to close or for bound to end, and reports whether done closed by the
// time it returns.
func awaitBound(done <-chan struct{}, bound context.Context) bool {
	select {
	case <-done:
		return true
	case <-bound.Done():
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// finishLate records the answer to the snapshot request of read, a whole read made for owed that the
// intake cut short, once that answer has ended (awaitLate), on the project's runner: the answer
// judged as fetchWhole judges a snapshot, at the intake's clock now, and recorded by recordLate,
// where Postgres refuses that record as a failed read instead, as finishWhole records a read
// (recordOrRefuse). It logs the whole read's line with late, and pending, whether the answer's
// observations were kept pending, and the retirement it made (logRead); an answer that is the error
// budget logs budgetLine as a fetch does (takeAnswer); and one whose project's source moved,
// sourceMovedLine. A database step that fails is tried again in place until the handling ends.
func (in *Intake) finishLate(ctx context.Context, owed owedRead, read *wholeRead) {
	project := owed.source.Project
	late := &wholeRead{source: read.source, started: read.started, transport: transportSnapshot, request: read.request}
	state, err := in.takeAnswer(read.late, project, late)
	late.at = in.clock.Now().UTC()
	late.took = late.at.Sub(late.started)
	late.judge(state, err, project)
	var recorded, retired, kept bool
	record := func(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (bool, int64, bool, error) {
		written, retires, keeps, err := recordLate(ctx, pool, owed, read)
		kept = keeps
		return written, 0, retires, err
	}
	if _, done := in.untilDone(ctx, nil, project, func(ctx context.Context) (outcome, error) {
		var err error
		late, recorded, _, retired, err = in.recordOrRefuse(ctx, owed, late, record)
		return outcomeDone, err
	}); !done || !recorded {
		return
	}
	in.logRead(owed, late, 0, retired, "late", true, "pending", kept)
}

// unanswered takes ReadReasonAddress out of the reasons owed on the project's cursor where no
// message of an answer to the snapshot request of read, a whole read made for that reason alone
// that the intake cut short, came within the accept bound of the read's start (awaitLate): no
// daemon of a release that answers the request runs, so the read would only be made again, and cut
// again while the project's messages keep coming, and the project's next boot or take-over asks
// again. It takes nothing out where a later whole read of the project began since read did, whose
// own outcome stands, or where the cursor no longer follows the daemon read (dropOwed), and logs
// unansweredLine where it took the reason out. It runs on the project's runner; a database step
// that fails is tried again in place until the handling ends.
func (in *Intake) unanswered(ctx context.Context, owed owedRead, read *wholeRead) {
	project := owed.source.Project
	dropped := false
	if _, done := in.untilDone(ctx, nil, project, func(ctx context.Context) (outcome, error) {
		_, current, found, err := in.position(ctx, project)
		if err != nil || !found || (current.lastReadStartedAt != nil && current.lastReadStartedAt.After(read.started)) {
			return outcomeDone, err
		}
		dropped, err = dropOwed(ctx, in.pool, project, read.source, []string{ReadReasonAddress})
		return outcomeDone, err
	}); done && dropped {
		in.logger().Info(unansweredLine, "project", project, "request", read.request, "acceptBound", in.acceptBound)
	}
}

// finishWhole records read, made for owed, after its replay answered replay (recordWhole, which
// announces it on StateChannel), where Postgres refuses that record as a failed read instead
// (recordOrRefuse), then logs it (logRead), with deferred where its replay deferred the cutover
// (readDeferred), and answers the read as it was recorded and what it came to on the cursor. A
// read it does not record, its source moved, it answers as nil. An error is answered only when the
// record is refused as a failed read too: the database itself is failing, and the caller tries the
// record again in place.
func (in *Intake) finishWhole(ctx context.Context, owed owedRead, read *wholeRead, replay replayResult) (*wholeRead, readOutcome, error) {
	var came readOutcome
	record := func(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (bool, int64, bool, error) {
		recorded, written, retired, outcome, err := recordWhole(ctx, pool, owed, read, replay, in.stored != nil)
		came = outcome
		return recorded, written, retired, err
	}
	read, recorded, written, retired, err := in.recordOrRefuse(ctx, owed, read, record)
	if err != nil || !recorded {
		return nil, came, err
	}
	var extra []any
	if came == readDeferred {
		extra = append(extra, "deferred", true)
	}
	in.logRead(owed, read, written, retired, extra...)
	return read, came, nil
}

// recordOrRefuse writes read, made for owed, through record (recordWhole, or a late answer's
// recordLate), and answers the read as it was written, whether record wrote it (recorded: false
// where the project's source moved, which it logs as sourceMovedLine), how many observations it
// wrote and whether it retired the project's typed address. A record Postgres refused is written as
// a failed read instead, its failure `record: <why>` and none of its observations, so the last
// good observations stand and the read is owed rather than its project's runner held on a value
// the database will never take. An error is answered only when that record is refused too.
func (in *Intake) recordOrRefuse(ctx context.Context, owed owedRead, read *wholeRead,
	record func(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (bool, int64, bool, error),
) (recordedAs *wholeRead, recorded bool, rows int64, retired bool, err error) {
	project := owed.source.Project
	recorded, rows, retired, err = record(ctx, in.pool, owed, read)
	if err != nil && ctx.Err() == nil {
		in.logger().Warn("legion intake: record a whole read; recording it as a failed read", "project", project, "reason", owed.reason, "error", err)
		refused := *read
		refused.failure, refused.observed = fmt.Errorf("record: %w", err), false
		if recorded, rows, retired, err = record(ctx, in.pool, owed, &refused); err == nil {
			read = &refused
		}
	}
	if err == nil && !recorded {
		in.logger().Info(sourceMovedLine, "project", project, "reason", owed.reason)
	}
	return read, recorded, rows, retired, err
}

// logRead logs read, made for owed and recorded (finishWhole, finishLate), on the intake's logger
// (wholeReadLine): owed's recorded reason as its reason and every reason it joined as its reasons,
// comma-separated, its transport, its request (none for none), what it read, its size, how long it
// took, its start, whether it was good, rows, the observations its record wrote, why it read the
// address where no daemon accepted its request, and its error where it failed, then extra; and the
// retirement of the project's typed address the record made (retiredLine).
func (in *Intake) logRead(owed owedRead, read *wholeRead, rows int64, retired bool, extra ...any) {
	project := owed.source.Project
	request := cmp.Or(read.request, "none")
	attributes := []any{"project", project, "reason", owed.reason, "reasons", strings.Join(owed.joined, ","),
		"transport", read.transport, "request", request,
		"stateSeq", logValue(read.stateSeq), "stateId", logValue(read.stateID), "stateRun", logValue(read.stateRun),
		"bytes", read.bytes, "duration", read.took, "started", read.started, "ok", read.failure == nil, "rows", rows}
	if read.unaccepted != "" {
		attributes = append(attributes, "unaccepted", read.unaccepted)
	}
	if read.failure != nil {
		attributes = append(attributes, "error", read.failure.Error())
	}
	in.logger().Info(wholeReadLine, append(attributes, extra...)...)
	if retired {
		in.logger().Info(retiredLine, "project", project, "address", read.source, "request", request)
	}
}

// readOutcome is what a whole read comes to on its project's cursor (cursor.outcomeOf), decided
// once, which the read's replay (Intake.replaySnapshot), its record (recordWhole, recordLate), the
// cursor it leaves (cursor.afterRead) and the delivery that made it (Intake.makeRead) act on.
type readOutcome int

const (
	// readFailed is a read that failed (wholeRead.failure): it leaves its reasons owed, and records
	// its observations but where the intake's replay places nothing against them (recordWhole).
	readFailed readOutcome = iota
	// readDeferred is a good read whose replay deferred the cutover (replayResult.deferred): it
	// records its legion_reads row and none of its observations, and leaves the cursor, the pending
	// snapshot and the held parts as they are, with the read owed, until a later snapshot orders
	// both baselines.
	readDeferred
	// readKept is a good read that leaves the cursor where it stands (cursor.keeps): its
	// observations wait pending at its stateSeq (keepPending).
	readKept
	// readMoved is every other good read: its record moves the cursor to its stateSeq (afterRead).
	// A late answer's record moves no cursor, and keeps nothing pending (recordLate).
	readMoved
)

// outcomeOf is what read, made for owed, comes to on the cursor c (readOutcome), after its replay
// answered replay: failed, deferred by its replay, kept where it leaves the cursor where it stands
// (keeps), and moved otherwise. Two facts of the call that neither the cursor nor the read hold
// are its inputs too. noGapOnly is set where only a read made where no sequence gap stands
// (owedRead.noGap) counts as kept: a read whose replay is still to come asks so
// (Intake.replaySnapshot), since only such a read needs no replay, the stream holding every event
// above the cursor. newer is set where a whole read of the project began after this one, whose
// record is the newer word, so this one keeps nothing: a late answer's record asks so
// (recordLate).
func (c cursor) outcomeOf(owed owedRead, read *wholeRead, replay replayResult, noGapOnly, newer bool) readOutcome {
	switch {
	case read.failure != nil:
		return readFailed
	case replay.deferred:
		return readDeferred
	case !newer && (!noGapOnly || owed.noGap()) && c.keeps(owed, read):
		return readKept
	}
	return readMoved
}

// keeps reports whether read, a good read made for owed, leaves the cursor where it stands: a read
// whose every reason leaves the cursor so (owedRead.keepsCursor), of the source the cursor follows,
// in the store the cursor holds, at a stateSeq past the cursor's. Such a read is made at a boot
// that follows the cursor, or at a take-over: to retire a typed address at its daemon's first good
// snapshot answer (ReadReasonAddress), or to take what a migration of the daemon's store rewrote
// outside any event (ReadReasonSchema); or for a message of another store, where the read finds
// the cursor's store unchanged (ReadReasonStore). The stream still holds every event of the store
// above the cursor: the daemon commits each event before it publishes it, and publishes every one.
// A snapshot carries each field at its current value alone (State.Observations), and a cursor
// moved to its stateSeq would drop the events between (eventsAfter), so recording it would keep
// only the last value of each field those events moved. Kept where it stands, the cursor takes
// those events after the read in their order, each move recorded as its own change. Such a read
// records its legion_reads row and the retirement of the address it made, keeps its observations
// pending at its stateSeq (recordWhole, keepPending), and keeps the parts held for the cursor; the
// batch that moves the cursor to that stateSeq records the observations after the events at or
// below it, which writes only what the events did not carry, a migration's rewrites (applyBatch).
// A store read so kept still marks the store of the message that made it (afterRead). A read whose
// stateSeq is the cursor's records its snapshot as every read does: no event stands between. A
// read made where no sequence gap stands that fails is owed again for its own reasons (afterRead),
// and one that the intake cuts short before the messages behind it reach stateMaxWaiting is owed
// again as it was (Intake.readWhole, stateKeepWaiting), its answer recorded once it comes and kept
// pending where it keeps the cursor as the cursor stands then (recordLate), so neither turns into a
// catch-up. A message that passes stateMaxWaiting is taken in order by the fill a message past
// the cap queues, or the one its redelivery makes (judgeCrowded, Intake.fill).
// Other reasons can move the cursor, but first fill retained messages and replay the good
// snapshot's verified prefix across missing intervals (Intake.replaySnapshot), so later retained
// transitions are not merged into the snapshot. A read that keeps the cursor keeps its stream
// position too, which still stands below every message past the cursor (afterRead). A read whose
// daemon serves another run than the cursor's (sharesRun) moves the cursor as any other read.
// What a read comes to on the cursor is outcomeOf's rule, which asks keeps.
func (c cursor) keeps(owed owedRead, read *wholeRead) bool {
	return read.failure == nil && owed.keepsCursor() && c.follows(read.source) && c.lastSeq != nil &&
		read.stateID != nil && c.holdsStore(*read.stateID) && read.stateSeq != nil && *read.stateSeq > *c.lastSeq &&
		c.sharesRun(read)
}

// recordWhole writes read, made for owed, after its replay answered replay, in one transaction that
// holds the project's position (beginRecord): the step every whole read's record takes and the
// retirement of a typed address it makes (recordAndRetire: its observations where it observed
// them, its legion_reads row naming owed's recorded reason, and its announcement), then the cursor
// the read leaves (cursor.afterRead), in one statement (writeCursor). It decides what the read
// comes to on the cursor once (cursor.outcomeOf), answers it as came, and acts on it. The cursor's
// write sets the read's start once more: readWhole wrote it before the call to the daemon, and
// writeCursor keeps the later of the two. A project with no cursor is given one that follows no
// daemon before anything is computed, so a message past stateMaxWaiting that judgeCrowded judges
// while the read is in flight either waits for this record or is seen by it, and nothing it
// recorded is written over. readWhole gave a cursor before the call to every Dispatch project, so
// only a project whose cursor went meanwhile has none here. A good read that moves the cursor
// deletes the project's held parts (part), which its snapshot holds, and so does a read of a cursor
// that followed another daemon. A failed read of the daemon the cursor follows keeps them: the read
// holds none of the events, and a part held is applied whole when its transaction's last part
// arrives.
//
// A failed read records its observations, but where replays is set, the intake reads the stream
// and replays it before the record (Intake.stored, Intake.replaySnapshot), and the cursor holds a
// baseline and names no stream position: such a read places nothing against the messages the
// stream retains past that baseline, so it records nothing over them.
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
// typed retires that address in the same transaction (wholeRead.retires, retireAddress), and
// retired says so. The address stays the project's source, typed or retired, so the retirement
// moves no cursor and the cursor left follows the same daemon. Such a read's transaction opens with
// the project's read-source lock held alone (lockRecord), since the retirement writes the
// setting's row.
//
// recorded is false where the project's source names another daemon than the one read
// (ReadSource.Identity), as a write or a delete of the setting during the read leaves it, and
// where the key is no Dispatch project. Where the source names another daemon, nothing of the read
// is written but its start (last_read_started_at), which readWhole wrote before the call already
// and which this writes again, the later of the two kept: the daemon was read all the same, so the
// read that the change calls for waits ReadRetryAfter after it.
func recordWhole(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead, replay replayResult, replays bool) (
	recorded bool, written int64, retired bool, came readOutcome, err error) {
	project := owed.source.Project
	tx, source, current, err := beginRecord(ctx, pool, project, read)
	if err != nil || tx == nil {
		return false, 0, false, readFailed, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if source.Identity() != read.source {
		if _, err := tx.Exec(ctx, `
			update legion_event_cursors set last_read_started_at = greatest(last_read_started_at, $2) where project = $1
		`, project, read.started); err != nil {
			return false, 0, false, readFailed, fmt.Errorf("record the start of a whole read of %s whose source moved: %w", project, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return false, 0, false, readFailed, fmt.Errorf("commit the start of a whole read of %s whose source moved: %w", project, err)
		}
		return false, 0, false, readFailed, nil
	}
	came = current.outcomeOf(owed, read, replay, false, false)
	placesNothing := replays && current.follows(read.source) && current.stateID != nil && current.lastSeq != nil && current.streamSeq == nil
	observe := came == readMoved || came == readFailed && !placesNothing
	if written, retired, err = recordAndRetire(ctx, tx, project, owed.reason, read, source, observe); err != nil {
		return false, 0, false, came, err
	}
	next := current.afterRead(owed, read, came, replay)
	if err := writeCursor(ctx, tx, project, next); err != nil {
		return false, 0, false, came, fmt.Errorf("set where the Legion events of %s stand: %w", project, err)
	}
	switch {
	case came == readKept:
		if err := keepPending(ctx, tx, project, read); err != nil {
			return false, 0, false, came, err
		}
	case came == readMoved, came == readFailed && !current.follows(read.source):
		if came == readMoved && next.streamSeq != nil {
			// The trigger that serves an earlier build (legion_event_cursors_stream_seq_stale)
			// cannot tell this write's unchanged stream position from an earlier build's write that
			// names none, and clears it where the write takes the cursor back or to another store.
			// The read verified the position, so it moves the cursor there again under the same
			// lock, which the trigger leaves as it is.
			if err := moveCursor(ctx, tx, project, cursorMove{streamSeq: *next.streamSeq, subject: next.streamSubject}); err != nil {
				return false, 0, false, came, err
			}
		}
		if err := dropPending(ctx, tx, project); err != nil {
			return false, 0, false, came, err
		}
		if _, err := tx.Exec(ctx, `delete from legion_event_parts where project = $1`, project); err != nil {
			return false, 0, false, came, fmt.Errorf("delete the held state events of %s: %w", project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, false, came, fmt.Errorf("commit the Legion state read of %s: %w", project, err)
	}
	return true, written, retired, came, nil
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
// a write or a delete of the setting, or the key is no Dispatch project, it writes nothing, and
// recorded is false. Otherwise it writes the step every whole read's record takes, with none of the
// read's observations, and the retirement of the project's address where it is typed, which
// retired says (recordAndRetire), and, for a good answer:
//   - its observations kept pending at its stateSeq (keepPending), which kept says, where it keeps
//     the cursor as the cursor stands now and no whole read of the project began after it, whose
//     record is the newer word (readKept, cursor.outcomeOf: of the daemon the cursor follows, in
//     the store it holds, past its sequence); an answer the cursor has passed keeps nothing, since
//     the events the stream held between have been recorded already, each as its own change;
//   - ReadReasonAddress and ReadReasonSchema taken out of the reasons the cursor owes, and no other
//     reason, a gap a message added meanwhile among them, with the holder and its count cleared
//     where no reason is left owed, where the cursor still follows the daemon read (dropOwed).
//
// A failed answer changes nothing on the cursor: its reasons stay owed since the cut. The cursor's
// sequence, store, run and schema version never move, and its last_read_started_at keeps the
// read's start, which readWhole wrote before the call.
func recordLate(ctx context.Context, pool *store.Pool, owed owedRead, read *wholeRead) (recorded, retired, kept bool, err error) {
	project := owed.source.Project
	tx, source, current, err := beginRecord(ctx, pool, project, read)
	if err != nil || tx == nil {
		return false, false, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if source.Identity() != read.source {
		return false, false, false, nil
	}
	if _, retired, err = recordAndRetire(ctx, tx, project, owed.reason, read, source, false); err != nil {
		return false, false, false, err
	}
	newer := current.lastReadStartedAt != nil && current.lastReadStartedAt.After(read.started)
	switch current.outcomeOf(owed, read, replayResult{}, false, newer) {
	case readFailed:
	case readKept:
		kept = true
		if err := keepPending(ctx, tx, project, read); err != nil {
			return false, false, false, err
		}
		fallthrough
	default:
		if _, err := dropOwed(ctx, tx, project, read.source, []string{ReadReasonAddress, ReadReasonSchema}); err != nil {
			return false, false, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, false, fmt.Errorf("commit a late Legion state read of %s: %w", project, err)
	}
	return true, retired, kept, nil
}
