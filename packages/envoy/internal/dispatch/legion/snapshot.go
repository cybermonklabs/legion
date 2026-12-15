package legion

// snapshot.go holds the whole read's snapshot over the bus. A whole read (fetchWhole) asks the
// project's daemon for its observed state with a request on Dispatch's own lane
// (contracts.LegionStateRequestedSubject), which the intake publishes on its own bus client
// (Intake.publishRequest), and the daemon answers on its state lane, which the intake's durable
// reads (snapshotMessage): part 0 accepts the request, parts 1 to parts carry the gzip of the body
// `GET /legion/v1/state?view=observed` serves, cut into pieces, and an error answers in their
// place. The intake keys each message of an answer apart from the project's state messages
// (snapshotKey) and hands it in memory to the read that waits for it (snapshotWait,
// Intake.deliverPart), which joins the pieces, decompresses them under ResponseLimit and decodes
// the body as an HTTP read decodes its answer (snapshotWait.state). A read whose request no daemon
// accepts within the accept bound reads the project's address in its place (Intake.unaccepted): a
// daemon of a release that does not answer requests never accepts one. This file also holds the
// bound on the whole reads in flight at once, which keeps the durable's window open for the parts
// those reads wait for (stateMaxReads, Intake.takeRead).

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The transport a whole read took its state by (wholeRead.transport), which its log line names
// (wholeReadLine): the daemon's snapshot over the bus, or the project's address over HTTP
// (Client.State). A read that took no state names the snapshot unless it called the address.
const (
	transportSnapshot = "snapshot"
	transportAddress  = "address"
)

// stateMaxReads is how many whole reads the intake has in flight at once, every project's
// together (Intake.takeRead); a read past them is a failed read at once, owed again as every
// failed read is (ErrReadsInFlight, cursor.afterRead). It is what leaves the durable's window room
// for the parts a read waits for. A read is in flight from before its request's publish until its
// fetch returns, at its last part, its error or the end of the address read in its place
// (endRead), and holds its project's runner then and after, while it replays and records
// (Intake.readWhole); the parts reach it through the same durable, behind every message the stream
// holds before them. A project with a read in flight holds at most stateMaxWaiting messages
// waiting on its runner and one message beside it that holds the read after (judgeCrowded,
// inFlight): 17 of the window's stateMaxAckPending, 256. A read made where no sequence gap stands
// is cut short once stateKeepWaiting of its project's messages are keyed to its runner and
// unfinished, the message that made the read among them (Intake.cutCrowded), and the crowded key
// still takes a message only at stateMaxWaiting, so the bound is the same for it; the late wait for
// a cut read's answer holds no read in flight and no message (Intake.awaitLate). So the reads in
// flight hold at most 8 × 17 = 136 messages of the window, whatever the number of projects, and
// 120 are left; a part is acknowledged as soon as it is handed to its read (deliverPart), so the
// parts need one free slot at a time, and no read in flight holds the slots its parts need.
// The bound keeps none of those 120 free for the parts, though: every other message holds a slot
// until it is acknowledged. A project that owes a read and has none in flight holds one, the
// message that holds its read (cursor.readFor); a runner with messages and no read in flight holds
// up to 17, as while it replays and records a read whose fetch has returned or while it fills
// (Intake.fill), and more while the database holds its writes. None of these waits for a part, so
// each ends and frees its slots, but meanwhile they can take the 120, and the parts then wait: 8
// projects in a fetch and 8 replaying would hold 16 × 17 = 272 messages, past the window's 256. A
// read whose part 0 waits past the accept bound reads the project's address in its place, or fails
// where the project names none, and one whose last part waits past the transfer bound fails, owed
// again as every failed read is.
// With fewer than nine projects the bound refuses no read; past that, a take-over that reads every
// project reads eight at once, and the reads past them fail and are owed.
const stateMaxReads = 8

// snapshotKeyPrefix begins each project's snapshot key (snapshotKey). As crowdedKeyPrefix's, its
// first byte is not UTF-8, so no project, no subject and no crowded key begins with it.
const snapshotKeyPrefix = "\xffsnapshot:"

// snapshotKey is the runner key of every message of project's snapshot answers, snapshot:<project>:
// a key of its own beside the project's runner, so a part never waits behind the read that waits
// for it, nor behind the state messages that wait behind that read. A message on it is never
// counted among the project's waiting messages (messageKey) and never judged (judgeCrowded): it is
// handed to its read and acknowledged (deliverPart).
func snapshotKey(project string) string {
	return snapshotKeyPrefix + project
}

// Why a snapshot read is a failed read. Each leaves the read owed, as every failed read does, and
// none reads the project's address: a read reads the address only where no daemon accepted its
// request (Intake.unaccepted). Each wraps ErrUnavailable, as a failed HTTP read does, but
// ErrReadsInFlight, for which no daemon was asked.
var (
	// ErrSnapshotNotAccepted is a read whose request no daemon accepted within the accept bound,
	// of a project that names no address to read in its place.
	ErrSnapshotNotAccepted = errors.New("no daemon accepted the snapshot request and the project names no address")
	// ErrSnapshotIncomplete is an answer whose part 0 came and whose last part did not within the
	// transfer bound. It names the part due.
	ErrSnapshotIncomplete = errors.New("the snapshot's last part did not come within the transfer bound")
	// ErrSnapshotAnswerError is an answer that is an error (snapshotPart.Error): ErrSnapshotBusy,
	// ErrSnapshotBudget or a reason in words, which it names.
	ErrSnapshotAnswerError = errors.New("the daemon answered the snapshot request with an error")
	// ErrSnapshotBusy is the error busy: another snapshot of the daemon was in flight.
	ErrSnapshotBusy = errors.New(contracts.LegionStateSnapshotBusy + ": another snapshot of the daemon is in flight")
	// ErrSnapshotBudget is the error budget: the daemon's snapshots took their stream budget, which
	// the daemon alone counts. The read logs the project and the reason (budgetLine).
	ErrSnapshotBudget = errors.New(contracts.LegionStateSnapshotBudget + ": the daemon's snapshots took their stream budget")
	// ErrSnapshotPartOutOfOrder is a part that came where another was due: a body part before part
	// 0, or a body part whose number is past the next one, so a part is missing or out of order. It
	// names the part that came and the part due.
	ErrSnapshotPartOutOfOrder = errors.New("a snapshot part came out of its order")
	// ErrSnapshotSecondAnswer is a part of a second answer to one request: a part of another run or
	// store than the answer's first message, part 0 among them, or a body part that names another
	// body than the parts before it. It names the part. A part of the answer delivered a second
	// time is none (snapshotWait.take).
	ErrSnapshotSecondAnswer = errors.New("a part of a second answer to the snapshot request came")
	// ErrSnapshotUndecodable is an answer whose message, gzip or body does not decode.
	ErrSnapshotUndecodable = errors.New("the snapshot does not decode")
	// ErrReadsInFlight is a read made while stateMaxReads whole reads are in flight.
	ErrReadsInFlight = errors.New("the most whole reads the intake makes at once are in flight")
)

// latePartLine is the log line of a message of a snapshot answer that no read waits for, at INFO,
// once per project per dropLogEvery (reportEvery): a part that came after its read ended, or once
// its read had expired and read the address in its place (snapshotWait.expire), that a stopped
// intake left unacknowledged and the take-over delivered again, or a part of an answer to a
// request this process never made. It is acknowledged, and nothing of it is recorded.
const latePartLine = "legion intake: a snapshot part no whole read waits for is acknowledged"

// budgetLine is the log line of a read whose daemon answered budget (ErrSnapshotBudget), at WARN,
// with the project and the reason: no address is read for it, and the read stays owed.
const budgetLine = "legion intake: the project's daemon answered the snapshot request budget, so the whole read stays owed and no address is read"

// unpublishedLine is the log line of a snapshot request the bus refused, at WARN: no daemon can
// accept it, so the read reads the project's address where it names one (Intake.unaccepted).
const unpublishedLine = "legion intake: publish a snapshot request; no daemon can accept it"

// snapshotRequest is the payload of a snapshot request (legionStateRequest): the project, the
// request's id, which is also its envelope's event id and its message id, and the read's start.
type snapshotRequest struct {
	Project     string `json:"project"`
	RequestID   string `json:"requestId"`
	RequestedAt string `json:"requestedAt"`
}

// snapshotMessage is a message of a daemon's answer on its state lane (legionStateSnapshot): the
// project, the run and the store that answer, when the message was written, and its snapshot.
type snapshotMessage struct {
	Project  string       `json:"project"`
	Run      string       `json:"run"`
	StateID  string       `json:"stateId"`
	At       string       `json:"at"`
	Snapshot snapshotPart `json:"snapshot"`
}

// snapshotPart is a message's snapshot, which is one of three: part 0, {requestId, part: 0}; a
// body part, {requestId, part, parts, bytes, seq, gzip}, with 1 ≤ part ≤ parts, bytes the body's
// length, seq its daemon.stateSeq and gzip the standard base64 of one piece of the body's gzip;
// or an error, {requestId, error}.
type snapshotPart struct {
	RequestID string `json:"requestId"`
	Part      *int64 `json:"part"`
	Parts     int64  `json:"parts"`
	Bytes     int64  `json:"bytes"`
	Seq       int64  `json:"seq"`
	Gzip      string `json:"gzip"`
	Error     string `json:"error"`
}

// String names the part in a log line: "part 0", "part <n> of <parts>", "error <error>", or "no
// part" for a message that carries neither a part number nor an error.
func (p snapshotPart) String() string {
	switch {
	case p.Error != "":
		return "error " + p.Error
	case p.Part == nil:
		return "no part"
	case *p.Part == 0:
		return "part 0"
	}
	return fmt.Sprintf("part %d of %d", *p.Part, p.Parts)
}

// decodeSnapshotMessage decodes one message of a snapshot answer: its envelope, unless keying
// decoded it already, and its payload. A message that names no project or no request, or whose
// snapshot is none of the three shapes (snapshotPart), does not decode; the message answers what
// it decoded all the same, so a read that waits for its request fails naming why (deliverPart).
func decodeSnapshotMessage(envelope *contracts.Envelope, data []byte) (snapshotMessage, error) {
	payload, err := envelopePayload(envelope, data)
	if err != nil {
		return snapshotMessage{}, err
	}
	var message snapshotMessage
	if err := json.Unmarshal(payload, &message); err != nil {
		return message, fmt.Errorf("decode the payload: %w", err)
	}
	part := message.Snapshot
	switch {
	case message.Project == "":
		return message, errors.New("the snapshot part names no project")
	case part.RequestID == "":
		return message, errors.New("the snapshot part names no request")
	case part.Error != "" && part.Part != nil:
		return message, errors.New("the snapshot part carries both an error and a part number")
	case part.Error != "":
		return message, nil
	case part.Part == nil:
		return message, errors.New("the snapshot part carries neither a part number nor an error")
	case *part.Part == 0 && (part.Parts != 0 || part.Bytes != 0 || part.Seq != 0 || part.Gzip != ""):
		return message, errors.New("part 0 carries the fields of a body part")
	case *part.Part == 0:
		return message, nil
	case *part.Part < 0 || *part.Part > part.Parts:
		return message, fmt.Errorf("part %d of %d is not a body part", *part.Part, part.Parts)
	case part.Bytes < 1 || part.Seq < 1 || part.Gzip == "":
		return message, fmt.Errorf("part %d of %d names no body length, no sequence or no gzip", *part.Part, part.Parts)
	}
	return message, nil
}

// snapshotHead is what an answer's first body part says of the body every body part carries a
// piece of: how many parts carry it, its length, its daemon.stateSeq and when the parts were
// written. Every body part of one answer names the same.
type snapshotHead struct {
	parts, bytes, seq int64
	at                string
}

// snapshotWait is one read waiting for the answer to its snapshot request: the project read.
// answered is closed at the answer's first message, ended once the answer is whole, refused or
// given up on (end); a wait that expires with no message of the answer closes neither and takes no
// message from then on (expire). Between them it holds, under mu, the run and the store of the
// answer's first message, the first body part's head, which names the body's length as the read
// knows it, the body part due next, the gzip of the pieces taken so far and, once ended, the
// failure, nil for an answer taken whole.
type snapshotWait struct {
	project         string
	answered, ended chan struct{}

	mu           sync.Mutex
	started      bool
	run, stateID string
	head         *snapshotHead
	next         int64
	gzip         []byte
	done         bool
	failure      error
}

func newSnapshotWait(project string) *snapshotWait {
	return &snapshotWait{project: project, answered: make(chan struct{}), ended: make(chan struct{})}
}

// take hands w message, a message of the answer to w's request, or the reason the message did not
// decode (undecodable), and reports whether w took it: false once w has ended or expired, so the
// message is one no read waits for (latePartLine). It runs on the project's snapshot key, which
// hands the parts of one answer to it one at a time, in the stream's order.
//
// The answer's first message, whatever it is, ends the wait for an answer (answered). Part 0
// accepts the request, and the body parts are then due in order from part 1; an error, first or
// after part 0, ends the answer with it. A message of another project, one that does not decode,
// a body part past the one due, a part of a second answer and a body past ResponseLimit each end
// the answer as a failed read, named; the answer's last body part ends it whole. The first body
// part's length is refused past ResponseLimit before any piece is taken, and the pieces taken are
// held under ResponseLimit of gzip.
//
// A part of the answer can reach w a second time while the answer is open: JetStream delivers a
// message at least once, and where NATS refuses deliverPart's acknowledgement the message goes
// back to the stream and comes again at once (delivery's acknowledge). Such a repeated part is a
// part 0 of the answer's own run and store after its part 0, or a body part that names the
// answer's body (snapshotHead) and a number below the one due (takeBody). w takes it, and nothing
// changes: the part it repeats was taken already, and to end the answer for it would fail a good
// read for a message that was its own. A part 0 or a body part that differs, of another run or
// store, of another body or numbered past the one due, ends the answer as above.
func (w *snapshotWait) take(message snapshotMessage, undecodable error) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return false
	}
	first := !w.started
	if first {
		w.started = true
		close(w.answered)
	}
	part := message.Snapshot
	switch {
	case undecodable != nil:
		w.end(fmt.Errorf("%w: %w: %v", ErrUnavailable, ErrSnapshotUndecodable, undecodable))
	case message.Project != w.project:
		w.end(fmt.Errorf("%w: the snapshot names %q, and the read is of %s", ErrStateOfAnotherProject, message.Project, w.project))
	case first:
		w.run, w.stateID = message.Run, message.StateID
		switch {
		case part.Error != "":
			w.end(answeredWith(part.Error))
		case *part.Part != 0:
			w.end(fmt.Errorf("%w: %w: %s came before part 0", ErrUnavailable, ErrSnapshotPartOutOfOrder, part))
		default:
			w.next = 1
		}
	case message.Run != w.run || message.StateID != w.stateID:
		w.end(fmt.Errorf("%w: %w: %s of run %s and store %s came, and the answer began with run %s and store %s",
			ErrUnavailable, ErrSnapshotSecondAnswer, part, message.Run, message.StateID, w.run, w.stateID))
	case part.Error != "":
		w.end(answeredWith(part.Error))
	case *part.Part == 0:
		// The answer's part 0 delivered again: it is taken, and nothing changes.
	default:
		w.takeBody(message)
	}
	return true
}

// takeBody takes a body part of the answer, after part 0: the first one's head, refused where its
// body is over ResponseLimit (the head kept all the same, for the length the read records), and
// then each part whose head is the first one's and whose number is the next one, its piece of gzip
// decoded and kept, until the last part ends the answer whole. A part whose head is the first
// one's and whose number is below the next one is a part taken already that the stream delivered
// again (take): it is taken, and nothing changes. Runs under w.mu.
func (w *snapshotWait) takeBody(message snapshotMessage) {
	part := message.Snapshot
	head := snapshotHead{parts: part.Parts, bytes: part.Bytes, seq: part.Seq, at: message.At}
	switch {
	case w.head == nil && part.Bytes > ResponseLimit:
		w.head = &head
		w.end(fmt.Errorf("%w: the snapshot: %w", ErrUnavailable, responseTooLarge{size: part.Bytes, declared: true}))
		return
	case w.head == nil:
		w.head = &head
	case head != *w.head:
		w.end(fmt.Errorf("%w: %w: %s names a body of %d bytes at sequence %d written at %s, and the parts before it one of %d bytes at sequence %d in %d parts written at %s",
			ErrUnavailable, ErrSnapshotSecondAnswer, part, part.Bytes, part.Seq, message.At, w.head.bytes, w.head.seq, w.head.parts, w.head.at))
		return
	case *part.Part < w.next:
		// A part taken already, delivered again (take): nothing changes.
		return
	}
	if *part.Part != w.next {
		w.end(fmt.Errorf("%w: %w: %s came where part %d was due", ErrUnavailable, ErrSnapshotPartOutOfOrder, part, w.next))
		return
	}
	joined, err := base64.StdEncoding.AppendDecode(w.gzip, []byte(part.Gzip))
	if err != nil {
		w.end(fmt.Errorf("%w: %w: %s carries no standard base64: %v", ErrUnavailable, ErrSnapshotUndecodable, part, err))
		return
	}
	if int64(len(joined)) > ResponseLimit {
		w.end(fmt.Errorf("%w: the snapshot's parts carry more than %d bytes of gzip: %w", ErrUnavailable, ResponseLimit, ErrResponseTooLarge))
		return
	}
	w.gzip = joined
	if *part.Part == part.Parts {
		w.end(nil)
		return
	}
	w.next++
}

// giveUp ends w's answer as incomplete once the transfer bound has passed from its part 0, naming
// the part due, unless the answer has ended already.
func (w *snapshotWait) giveUp(bound time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return
	}
	due := "part 1"
	if w.head != nil {
		due = fmt.Sprintf("part %d of %d", w.next, w.head.parts)
	}
	w.end(fmt.Errorf("%w: %w: %s did not come within %s of part 0", ErrUnavailable, ErrSnapshotIncomplete, due, bound))
}

// expire ends w's wait for an answer where no message of the answer has come once the accept bound
// has passed (fetchSnapshot): w takes no message from then on, so each is one no read waits for
// (latePartLine), and neither answered nor ended closes. It reports whether it expired w, and
// false, w unchanged, where the answer's first message came first: take and expire decide under
// w.mu, so a first message that reaches w as the bound passes is either taken, the read then
// waiting for the answer's end, or one no read waits for.
func (w *snapshotWait) expire() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		return false
	}
	w.done = true
	return true
}

// end ends w's answer with failure, nil for an answer taken whole, and lets go of the pieces of a
// failed one. Runs under w.mu, once.
func (w *snapshotWait) end(failure error) {
	w.done, w.failure = true, failure
	if failure != nil {
		w.gzip = nil
	}
	if !w.started {
		w.started = true
		close(w.answered)
	}
	close(w.ended)
}

// snapshotBufferRatio is how many bytes the decompression's buffer of an answer starts with, at
// the most, for each byte of gzip the answer carried (snapshotWait.state).
const snapshotBufferRatio = 8

// state is the state w's answer carries, once it has ended, and the size the read records of it
// (wholeRead.bytes): its failure, with the body length its first body part named where one came,
// or its pieces joined and decompressed, refused past ResponseLimit as an HTTP read refuses an
// answer over it, checked against the body length its parts name, and decoded as Client.State
// decodes an HTTP read's body, loosely, so the judging after it is an HTTP read's
// (wholeRead.judge).
//
// The decompression's buffer starts at that body length or at snapshotBufferRatio bytes for each
// byte of gzip the answer carried, whichever is less, and grows as the body is read, under the
// same ResponseLimit+1. The length is the publisher's word, not a fact, until the body is read:
// any user that may publish on a state lane can name ResponseLimit over a gzip of a few bytes, and
// a buffer started at the length alone would allocate ResponseLimit for each such read in flight.
// A body as long as its parts name is read without growing the buffer where it is no more than
// snapshotBufferRatio times its gzip.
func (w *snapshotWait) state(read *wholeRead) (State, error) {
	w.mu.Lock()
	failure, compressed, head := w.failure, w.gzip, w.head
	w.gzip = nil
	w.mu.Unlock()
	if head != nil {
		read.bytes = head.bytes
	}
	if failure != nil {
		return State{}, failure
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return State{}, fmt.Errorf("%w: %w: its parts joined are no gzip: %v", ErrUnavailable, ErrSnapshotUndecodable, err)
	}
	buffer := bytes.NewBuffer(make([]byte, 0, int(min(head.bytes, snapshotBufferRatio*int64(len(compressed))))+bytes.MinRead))
	_, err = buffer.ReadFrom(io.LimitReader(reader, ResponseLimit+1))
	body := buffer.Bytes()
	read.bytes = int64(len(body))
	switch {
	case read.bytes > ResponseLimit:
		return State{}, fmt.Errorf("%w: the snapshot decompresses to %d bytes at the least: %w", ErrUnavailable, read.bytes, ErrResponseTooLarge)
	case err != nil:
		return State{}, fmt.Errorf("%w: %w: decompress its parts: %v", ErrUnavailable, ErrSnapshotUndecodable, err)
	case read.bytes != head.bytes:
		return State{}, fmt.Errorf("%w: %w: its parts decompress to %d bytes, and they name a body of %d", ErrUnavailable, ErrSnapshotUndecodable, read.bytes, head.bytes)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil {
		return State{}, fmt.Errorf("%w: %w: decode its body: %v", ErrUnavailable, ErrSnapshotUndecodable, err)
	}
	return state, nil
}

// answeredWith is the failure of an answer that is the error word: ErrSnapshotBusy,
// ErrSnapshotBudget, or the daemon's reason in words.
func answeredWith(word string) error {
	switch word {
	case contracts.LegionStateSnapshotBusy:
		return fmt.Errorf("%w: %w: %w", ErrUnavailable, ErrSnapshotAnswerError, ErrSnapshotBusy)
	case contracts.LegionStateSnapshotBudget:
		return fmt.Errorf("%w: %w: %w", ErrUnavailable, ErrSnapshotAnswerError, ErrSnapshotBudget)
	}
	return fmt.Errorf("%w: %w: %s", ErrUnavailable, ErrSnapshotAnswerError, word)
}

// fetchSnapshot takes source's project's state for read as a snapshot over the bus, or from the
// project's address where no daemon accepts the request (unaccepted), and answers the state and
// why it is none; read takes the transport, the request and the size. It takes one of the reads in
// flight first (takeRead), and answers ErrReadsInFlight where none is left.
//
// It registers the request's id, so its parts reach it (awaitSnapshot), and publishes the request
// within the accept bound, which runs from the publish (publishRequest). It then waits, up to that
// bound, for the answer's first message, and once one has come, up to the transfer bound for the
// answer's end (awaitAnswer). Both bounds are armed on the intake's clock (Intake.clock). Where no
// message came, the wait takes none from then on (snapshotWait.expire), and the read reads the
// address in its place (unaccepted), as it does where the bus refused the publish; the request is
// forgotten before the address is read, so an answer that comes meanwhile is one no read waits
// for, acknowledged and logged as it comes (deliverPart), none of its gzip held. A publish whose
// acknowledgement did not come may have reached the stream (errRequestUnacknowledged), so the read
// waits for an answer to it all the same. Once an answer has come it never reads the address: a
// daemon that accepted is not one of an earlier release, so its error, a missing part or a slow
// transfer is a failed read (snapshotWait.giveUp). An answer that is the error budget is logged
// with the project and the reason (takeAnswer). So a read waits the accept bound and then the
// transfer bound, or RequestTimeout of the address read, at the most: 70 s. A ctx that ends
// answers its error.
//
// A ctx the intake cut short (readCut, Intake.cutCrowded) after the request may have reached the
// stream, published or published with no acknowledgement, and before the answer's state was taken
// hands its wait to read (wholeRead.late), for the late wait beside the runner, which forgets the
// request (Intake.awaitLate): the daemon serves the answer whatever Dispatch does. A read cut while
// it waits for the answer leaves the request registered, and the late wait takes the answer; one
// cut while the address is read, and before the address answered, hands a wait that has expired
// and takes no answer, so the late wait ends as for a request no daemon answered within the accept
// bound (Intake.unanswered). fetchSnapshot forgets the request in every other case, at the one
// place where the read is done with it.
func (in *Intake) fetchSnapshot(ctx context.Context, source ReadSource, started time.Time, read *wholeRead) (State, error) {
	read.transport = transportSnapshot
	if !in.takeRead() {
		return State{}, fmt.Errorf("%w: %d of them", ErrReadsInFlight, in.maxReads)
	}
	defer in.endRead()
	request := uuid.NewString()
	read.request = request
	wait := in.awaitSnapshot(source.Project, request)
	// accept ends at the accept bound, which runs from the publish and bounds it too.
	accept, stop := clock.WithShownTimeout(in.clock, ctx, in.acceptBound)
	defer stop()
	// why is why no daemon accepted the request, where none did: a request the bus refused is one
	// no daemon can accept, which reads the address as one no message answered does (acceptPassed).
	var why error
	end, asked := answerStopped, false
	if err := in.publishRequest(accept, source.Project, request, started); err != nil && !errors.Is(err, errRequestUnacknowledged) {
		if ctx.Err() == nil {
			in.logger().Warn(unpublishedLine, "project", source.Project, "request", request, "error", err)
			end, why = acceptPassed, fmt.Errorf("publish the request: %w", err)
		}
	} else {
		asked = true
		if end = in.awaitAnswer(ctx, wait, accept); end == acceptPassed {
			why = fmt.Errorf("no daemon accepted the request within %s", in.acceptBound)
		}
	}
	if end == answerStopped && asked && wasCut(ctx) {
		read.late = wait
		return State{}, ctx.Err()
	}
	in.forgetSnapshot(request)
	switch end {
	case answerStopped:
		return State{}, ctx.Err()
	case acceptPassed:
		state, err := in.unaccepted(ctx, source, read, why)
		if err != nil && asked && wasCut(ctx) {
			read.late = wait
		}
		return state, err
	case transferPassed:
		wait.giveUp(in.transferBound)
	}
	return in.takeAnswer(wait, source.Project, read)
}

// takeAnswer is the state wait's answer carries, once it has ended, for read (snapshotWait.state),
// and logs budgetLine with project and read's request where the daemon answered the error budget:
// a fetch's answer (fetchSnapshot) and a late one (Intake.finishLate) alike.
func (in *Intake) takeAnswer(wait *snapshotWait, project string, read *wholeRead) (State, error) {
	state, err := wait.state(read)
	if errors.Is(err, ErrSnapshotBudget) {
		in.logger().Warn(budgetLine, "project", project, "request", read.request, "error", err.Error())
	}
	return state, err
}

// unaccepted is the state of a read whose request no daemon accepted, for why: the project's
// address, typed or retired, read over HTTP (readAddress) where source names one, and otherwise
// ErrSnapshotNotAccepted naming why. fetchSnapshot has forgotten the request by then: no read waits
// for an answer to it once the address is read in its place.
func (in *Intake) unaccepted(ctx context.Context, source ReadSource, read *wholeRead, why error) (State, error) {
	if source.StateURL == "" {
		return State{}, fmt.Errorf("%w: %w: %v", ErrUnavailable, ErrSnapshotNotAccepted, why)
	}
	read.unaccepted = why.Error()
	return in.readAddress(ctx, source, read)
}

// requestPublisher publishes one snapshot request on Dispatch's lane, as the envelope envelope on
// topic under the stream's message id id, and answers once the stream has stored it or ctx has
// ended: an error that wraps errRequestUnacknowledged where the publish went out and its
// acknowledgement did not come, so the stream may hold it. The intake's bus client is the one in a
// program (busRequests, intake.go).
type requestPublisher interface {
	publish(ctx context.Context, topic string, envelope contracts.Envelope, id string) error
}

// errRequestUnacknowledged is a request whose publish went out and whose acknowledgement did not
// come (requestPublisher): the stream may hold it, so its read waits for an answer to it all the
// same (fetchSnapshot).
var errRequestUnacknowledged = errors.New("the stream did not acknowledge the snapshot request, and may hold it")

// publishRequest publishes the snapshot request request of project's daemon on Dispatch's lane
// (contracts.LegionStateRequestedSubject) through the intake's requestPublisher, and answers once
// the stream has acknowledged it, or ctx has ended. It is an Envoy envelope of source dispatch,
// built as the outbox builds the envelope of each Dispatch event, whose event id, source event id,
// dedupe key and trace id are request, published under the message id request, so the stream
// keeps one copy of it and the daemon hands each id to its answer once. at, the read's start, is
// its requestedAt: the daemon drops a request older than contracts.LegionStateRequestMaxAge when
// it reaches it.
func (in *Intake) publishRequest(ctx context.Context, project, request string, at time.Time) error {
	payload, err := json.Marshal(snapshotRequest{Project: project, RequestID: request, RequestedAt: at.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return fmt.Errorf("encode the request: %w", err)
	}
	topic := contracts.LegionStateRequestedSubject(project)
	envelope := contracts.Envelope{
		EventID:        request,
		Source:         "dispatch",
		SourceEventID:  request,
		Topic:          topic,
		DedupeKey:      request,
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: project + " legion_state.requested",
		Payload:        string(payload),
		TraceID:        request,
	}
	return in.requests.publish(ctx, topic, envelope, request)
}

// deliverPart takes one message of a snapshot answer on its project's snapshot key
// (snapshotKey): it hands the message to the read that waits for its request (snapshotWait.take)
// and acknowledges it. A message no read waits for, its read ended, expired with no answer
// (snapshotWait.expire) or never made by this process, is acknowledged and logged once per project
// per dropLogEvery (latePartLine), and nothing of it is recorded. One that does not decode and that
// no read takes is acknowledged and logged at ERROR, as a state message that does not decode is
// (deliver).
func (in *Intake) deliverPart(m delivery.HeldMessage) {
	message, err := decodeSnapshotMessage(m.Envelope, m.Msg.Data)
	part := message.Snapshot
	switch wait := in.snapshotWaitFor(part.RequestID); {
	case wait != nil && wait.take(message, err):
	case err != nil:
		in.logger().Error("legion intake: decode a snapshot part; acknowledging it", "subject", m.Msg.Subject, "error", err)
	default:
		in.reportEvery(latePartLine, message.Project, "request", part.RequestID, "part", part.String())
	}
	m.Ack()
}

// takeRead takes one of the stateMaxReads whole reads in flight (maxReads), and reports false
// where every one is taken. endRead gives it back.
func (in *Intake) takeRead() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.readsInFlight >= in.maxReads {
		return false
	}
	in.readsInFlight++
	return true
}

func (in *Intake) endRead() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.readsInFlight--
}

// awaitSnapshot registers a read of project that waits for the answer to request (snapshots), so
// deliverPart hands it the answer's messages, until forgetSnapshot.
func (in *Intake) awaitSnapshot(project, request string) *snapshotWait {
	wait := newSnapshotWait(project)
	in.mu.Lock()
	defer in.mu.Unlock()
	in.snapshots[request] = wait
	return wait
}

func (in *Intake) forgetSnapshot(request string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.snapshots, request)
}

// snapshotWaitFor is the read that waits for the answer to request, nil for none.
func (in *Intake) snapshotWaitFor(request string) *snapshotWait {
	if request == "" {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.snapshots[request]
}
