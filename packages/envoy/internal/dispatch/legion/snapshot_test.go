package legion

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// snapshotRequestSeen is one snapshot request the rig's responder took (answerSnapshots): its
// project, its id and its requestedAt as its payload names them, its envelope, the message id the
// stream stored it under (Nats-Msg-Id), and whether the responder has answered it: the stream
// holds every message of its answer by then, which is none for a request the rig declines.
type snapshotRequestSeen struct {
	project, id, requestedAt string
	envelope                 contracts.Envelope
	msgID                    string
	answered                 bool
}

// answerSnapshots starts the rig's snapshot responder, which stands in for the daemon of every
// project whose release answers snapshot requests: a subscription on the rig's publisher to every
// project's request subject (contracts.LegionStateRequestedSubject), which takes each request the
// rig's intakes publish, records it, publishes on the project's state lane, through the listener's
// publish route as the daemon does (publishSnapshot), the messages answer gives for it, in order,
// and then records it answered. answer gives nil for a daemon that answers no request, as one of
// an earlier release does, which the rig declines (decline), so its read reads the address once
// the rig has moved its clock past the accept bound (passDeclined); and an empty answer for a
// daemon that answers nothing yet, whose answer the test publishes (mustPublishSnapshot) or whose
// bound it passes itself. It answers a reading of the requests taken, in the order taken. Start it
// before the intake whose reads it answers: with no responder, the rig declines every request as
// it is published. It runs until the test ends, and its cleanup waits for an answer it is
// publishing. A request or an answer it cannot handle fails the test, unless the test has ended.
func (r *intakeRig) answerSnapshots(answer func(snapshotRequestSeen) []map[string]any) func() []snapshotRequestSeen {
	r.t.Helper()
	var mu sync.Mutex
	var taken []snapshotRequestSeen
	var answering sync.WaitGroup
	r.mu.Lock()
	r.responding = true
	r.mu.Unlock()
	sub, err := r.publisher.Connection().Subscribe(contracts.LegionStateRequestedSubject("*"), func(msg *natsgo.Msg) {
		answering.Add(1)
		defer answering.Done()
		seen := snapshotRequestSeen{msgID: msg.Header.Get(natsgo.MsgIdHdr)}
		var request snapshotRequest
		if err := json.Unmarshal(msg.Data, &seen.envelope); err != nil {
			r.t.Errorf("the responder took a snapshot request whose envelope does not decode: %v", err)
			return
		}
		if err := json.Unmarshal([]byte(seen.envelope.Payload), &request); err != nil {
			r.t.Errorf("the responder took a snapshot request whose payload does not decode: %v", err)
			return
		}
		seen.project, seen.id, seen.requestedAt = request.Project, request.RequestID, request.RequestedAt
		mu.Lock()
		at := len(taken)
		taken = append(taken, seen)
		mu.Unlock()
		r.changes.signal()
		messages := answer(seen)
		if messages == nil {
			r.decline(seen.id)
		}
		if err := r.publishSnapshot(seen.project, messages...); err != nil && r.t.Context().Err() == nil {
			r.t.Errorf("the responder could not answer %s's snapshot request %s: %v", seen.project, seen.id, err)
		}
		mu.Lock()
		taken[at].answered = true
		mu.Unlock()
		r.changes.signal()
	})
	if err != nil {
		r.t.Fatalf("subscribe the snapshot responder: %v", err)
	}
	r.t.Cleanup(func() {
		_ = sub.Unsubscribe()
		answering.Wait()
	})
	if err := r.publisher.Connection().Flush(); err != nil {
		r.t.Fatalf("flush the snapshot responder's subscription: %v", err)
	}
	return func() []snapshotRequestSeen {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(taken)
	}
}

// silentAnswer is a daemon's answer that says nothing yet: the test publishes the answer
// (mustPublishSnapshot), or moves the rig's clock past the read's accept bound itself, which the rig
// does not do for it (answerSnapshots).
func silentAnswer(snapshotRequestSeen) []map[string]any {
	return []map[string]any{}
}

// rigRequest is one snapshot request an intake of the rig published (rigRequests): the intake whose
// read waits for its answer; the moment the rig's clock read as the publish began, at or after the
// moment the read's accept bound runs from (fetchSnapshot); that bound; whether no daemon answers
// it (declined); and whether the rig has moved its clock past that bound since (passed).
type rigRequest struct {
	intake           *Intake
	at               time.Time
	bound            time.Duration
	declined, passed bool
}

// rigRequests is the requestPublisher of each intake the rig starts (begin): the intake's own, with
// each request recorded on the rig as its publish begins (intakeRig.requests), and declined once
// published where no responder runs, since no daemon then answers it (decline).
type rigRequests struct {
	requestPublisher
	rig    *intakeRig
	intake *Intake
}

func (p rigRequests) publish(ctx context.Context, topic string, envelope contracts.Envelope, id string) error {
	r := p.rig
	r.mu.Lock()
	r.requests[id] = &rigRequest{intake: p.intake, at: r.clock.peek(), bound: p.intake.acceptBound}
	r.mu.Unlock()
	err := p.requestPublisher.publish(ctx, topic, envelope, id)
	r.mu.Lock()
	responding := r.responding
	r.mu.Unlock()
	if !responding {
		r.decline(id)
	}
	return err
}

// decline records that no daemon answers the snapshot request id, so the rig moves its clock past
// that request's accept bound (passDeclined), and signals the rig's changes.
func (r *intakeRig) decline(id string) {
	r.mu.Lock()
	if request := r.requests[id]; request != nil {
		request.declined = true
	}
	r.mu.Unlock()
	r.changes.signal()
}

// passDeclined moves the rig's clock, from a goroutine of the rig's own until the test ends, past
// the accept bound of each snapshot request no daemon answers (declined): a production read waits
// that bound out on the wall clock, and a read of the rig's waits it out at a move of the rig's
// clock, so no read of the rig's waits for an answer that cannot come. It moves the clock only once
// every other request a read waits for has its answer begun (snapshotWait.started), since the move
// fires every bound due by then, and an answer on its way would lose its read to the address. It
// moves the clock to the latest of those requests' bounds, each counted from the moment the rig
// recorded its request, at or after the moment its read armed it from. It asks again at each change
// the rig signals, and every 5 ms while a declined request waits for another's answer to begin,
// since the intake signals nothing as an answer begins.
func (r *intakeRig) passDeclined() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		for {
			changed := r.changes.next()
			target, pass, waiting := r.declinedBound()
			if pass {
				r.clock.Fake.Advance(max(target.Sub(r.clock.peek()), 0))
				continue
			}
			var poll <-chan time.Time
			if waiting {
				poll = time.After(5 * time.Millisecond)
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-poll:
			}
		}
	}()
}

// declinedBound is the moment past the accept bound of every declined request the rig has not
// moved its clock past yet, each marked passed, and pass true where the rig may move the clock
// there now (passDeclined); waiting is whether such a request waits for another request's answer
// to begin. It forgets each request no read waits for any more (snapshotWaitFor).
func (r *intakeRig) declinedBound() (target time.Time, pass, waiting bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var due []*rigRequest
	answering := false
	for id, request := range r.requests {
		switch wait := request.intake.snapshotWaitFor(id); {
		case wait == nil:
			delete(r.requests, id)
		case request.declined:
			if !request.passed {
				due = append(due, request)
			}
		case !wait.begun():
			answering = true
		}
	}
	if len(due) == 0 || answering {
		return time.Time{}, false, len(due) > 0
	}
	for _, request := range due {
		request.passed = true
		if end := request.at.Add(request.bound); end.After(target) {
			target = end
		}
	}
	return target, true, false
}

// begun reports whether a message of w's answer has come, which ends the wait for its first
// message (answered).
func (w *snapshotWait) begun() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started
}

// passSpan waits for the rig's intakes to have armed more than before deadlines of span d on the
// rig's clock (intakeClock.spans), and then moves the clock d on, past the newest of them: a bound
// of a snapshot's answer that nothing ends, the transfer bound of an answer whose last part never
// comes among them. what names the bound, for a failure.
func (r *intakeRig) passSpan(d time.Duration, before int, what string) {
	r.t.Helper()
	r.waitFor(20*time.Second, func() bool { return r.clock.spans(d) > before }, func() string {
		return fmt.Sprintf("%s was not armed on the rig's clock within 20 s", what)
	})
	r.clock.advance(d)
}

// awaitRequests waits for the responder to have taken want requests at the least (taken, which
// answerSnapshots answered) and answered the first want of them, and answers every one taken by
// then. The responder publishes its answer from its subscription's goroutine, and the test
// publishes from its own, so only this wait puts what the test publishes next, the body of an
// answer the responder accepted among them, behind that answer on the stream, as a daemon's body
// parts come behind the part 0 it published first. A body part ahead of its part 0 fails the read
// (snapshotWait.take).
func (r *intakeRig) awaitRequests(taken func() []snapshotRequestSeen, want int) []snapshotRequestSeen {
	r.t.Helper()
	var seen []snapshotRequestSeen
	answered := func() (n int) {
		for _, request := range seen[:min(want, len(seen))] {
			if request.answered {
				n++
			}
		}
		return n
	}
	r.waitFor(20*time.Second, func() bool {
		seen = taken()
		return len(seen) >= want && answered() == want
	}, func() string {
		return fmt.Sprintf("the responder took %d snapshot requests and answered %d of the first %d, want %d answered", len(seen), answered(), want, want)
	})
	return seen
}

// publishSnapshot publishes messages, the payloads of a daemon's snapshot answer, on project's
// state lane, as the daemon's listener publishes them (publishEnvelope), each with an id and a
// dedupe key of its own. It touches no field of the rig a test goroutine writes, so the responder
// calls it from its subscription.
func (r *intakeRig) publishSnapshot(project string, messages ...map[string]any) error {
	for _, message := range messages {
		payload, err := json.Marshal(message)
		if err != nil {
			return fmt.Errorf("encode the snapshot message: %w", err)
		}
		id := uuid.NewString()
		if err := r.publishEnvelope(contracts.Envelope{
			EventID: id, Source: "agent", SourceEventID: id,
			Topic:          contracts.LegionStateSubject(strings.ToLower(project)),
			DedupeKey:      "legion-state-snapshot:" + id,
			IssuedAt:       time.Now().UnixMilli(),
			PayloadSummary: project + " state snapshot",
			Payload:        string(payload),
			TraceID:        id,
		}); err != nil {
			return err
		}
	}
	return nil
}

// mustPublishSnapshot is publishSnapshot for the test's own goroutine, which fails the test where a
// publish fails.
func (r *intakeRig) mustPublishSnapshot(project string, messages ...map[string]any) {
	r.t.Helper()
	if err := r.publishSnapshot(project, messages...); err != nil {
		r.t.Fatalf("publish %s's snapshot messages: %v", project, err)
	}
}

// otherRun is a daemon run other than the rig's, whose answer to a request is a second answer.
const otherRun = "8d1e5b2a-6c3f-4a97-b0e4-2f7c9a1d5e63"

// snapshotOf is a message of an answer to request by run, of the rig's store, written now,
// carrying snapshot.
func snapshotOf(request snapshotRequestSeen, run string, snapshot map[string]any) map[string]any {
	return map[string]any{"project": request.project, "run": run, "stateId": rigStateID,
		"at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), "snapshot": snapshot}
}

// partZero is part 0 of run's answer to request, which accepts it.
func partZero(request snapshotRequestSeen, run string) map[string]any {
	return snapshotOf(request, run, map[string]any{"requestId": request.id, "part": 0})
}

// errorAnswer is run's answer to request that is the error word.
func errorAnswer(request snapshotRequestSeen, run, word string) map[string]any {
	return snapshotOf(request, run, map[string]any{"requestId": request.id, "error": word})
}

// gzipPieces is the standard base64 of the gzip of what body reads, cut at multiples of 4
// characters into parts pieces, each of which decodes on its own, as the daemon cuts its answer.
func gzipPieces(t *testing.T, body io.Reader, parts int) []string {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := io.Copy(writer, body); err != nil {
		t.Fatalf("gzip the snapshot's body: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip the snapshot's body: %v", err)
	}
	text := base64.StdEncoding.EncodeToString(compressed.Bytes())
	size := (len(text)/4 + parts - 1) / parts * 4
	var pieces []string
	for start := 0; start < len(text); start += size {
		pieces = append(pieces, text[start:min(start+size, len(text))])
	}
	if len(pieces) != parts {
		t.Fatalf("the snapshot's %d characters of base64 cut into %d pieces, want %d", len(text), len(pieces), parts)
	}
	return pieces
}

// bodyMessages are run's body parts of an answer to request, one for each of pieces, of a body of
// size bytes at state sequence seq, all written at one moment, as the daemon writes them.
func bodyMessages(request snapshotRequestSeen, run string, pieces []string, size, seq int) []map[string]any {
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	messages := make([]map[string]any, 0, len(pieces))
	for index, piece := range pieces {
		message := snapshotOf(request, run, map[string]any{"requestId": request.id, "part": index + 1, "parts": len(pieces),
			"bytes": size, "seq": seq, "gzip": piece})
		message["at"] = at
		messages = append(messages, message)
	}
	return messages
}

// TestTheSnapshotWireTable is the snapshot's wire, row by row, each against the in-process NATS
// server's own answers: a whole read of each row's project (fetchWhole) publishes its request on
// Dispatch's lane, the rig's responder answers as the row's daemon, and the parts reach the read
// through the intake's durable. A read takes the state from a whole answer in one part or in
// several, and from one whose part 0 or a body part comes a second time, as JetStream may deliver
// it, right after itself or after later parts, with no late part logged; a body past
// ResponseLimit, by its length or by what it decompresses to, a missing part, parts out of their
// order, parts of a second answer (of another run, or an earlier part of another body), an error
// (busy, budget, or a reason) and a snapshot of another project are each a failed read that names
// why, and none reads the address; with no part 0 within the accept bound the read reads the
// address where the project names one, in one HTTP read after that bound, and fails naming that no
// daemon accepted otherwise; part 0 and then no last part within the transfer bound is a failed
// read naming the part due, with no address read; and a part that comes once its read has ended is
// acknowledged and logged once for its project. Each request is an Envoy envelope of source
// dispatch whose event id and message id are the request's id. Every part is acknowledged by the
// end.
func TestTheSnapshotWireTable(t *testing.T) {
	t.Parallel()
	const long, short = 20 * time.Second, 300 * time.Millisecond
	rig := newIntakeRig(t)
	daemons := rig.snapshotDaemons()
	rig.start()

	state := func(project string) string { return daemonState(project, 30, planning(project)) }
	// The pieces each row's answer carries are cut here, on the test's goroutine, which may fail the
	// test; the answers are given on the responder's.
	compressedPastTheCap := gzipPieces(t, io.LimitReader(stuffing{}, ResponseLimit+1), 1)
	twiceBody := state("WIRETWICE")
	twicePieces := gzipPieces(t, strings.NewReader(twiceBody), 2)
	anotherBody := daemonState("ANOTHER", 30, planning("ANOTHER"))
	anotherPieces := gzipPieces(t, strings.NewReader(anotherBody), 1)
	otherBody := state("WIREOTHERBODY")
	otherBodyPieces := gzipPieces(t, strings.NewReader(otherBody), 3)
	// whole checks a good read of project's whole state at the snapshot's 30 that logged no part
	// of project as late: the read took each part that came a second time.
	whole := func(project string) func(t *testing.T, read *wholeRead) {
		return func(t *testing.T, read *wholeRead) {
			if read.stateSeq == nil || *read.stateSeq != 30 || read.bytes != int64(len(state(project))) || !read.observed {
				t.Errorf("%s: the read is at %s with %d bytes (observed %t), want the snapshot's 30 and its %d bytes",
					project, orNone(read.stateSeq), read.bytes, read.observed, len(state(project)))
			}
			if late := slices.DeleteFunc(rig.logRecords(latePartLine), func(line map[string]any) bool { return line["project"] != project }); len(late) != 0 {
				t.Errorf("%s: the parts of its answer logged as late %v, want none: the read takes a part that comes a second time", project, late)
			}
		}
	}
	type row struct {
		name, project string
		address       bool
		// accept and transfer are the read's bounds, long for 0.
		accept, transfer time.Duration
		answer           snapshotAnswer
		// fails is each failure the read wraps, none for a good read; transport is the one it names;
		// served is how many reads the project's address served.
		fails     []error
		transport string
		served    int
		check     func(t *testing.T, read *wholeRead)
	}
	rows := []row{
		{name: "one part", project: "WIREONE", address: true, answer: wholeAnswer(t, state("WIREONE"), 30, 1), transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if read.stateSeq == nil || *read.stateSeq != 30 || read.bytes != int64(len(state("WIREONE"))) || !read.observed {
					t.Errorf("one part: the read is at %s with %d bytes (observed %t), want the snapshot's 30 and its %d bytes",
						orNone(read.stateSeq), read.bytes, read.observed, len(state("WIREONE")))
				}
			}},
		{name: "many parts", project: "WIREMANY", answer: wholeAnswer(t, state("WIREMANY"), 30, 5), transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if read.stateSeq == nil || *read.stateSeq != 30 {
					t.Errorf("many parts: the read is at %s, want the snapshot's 30", orNone(read.stateSeq))
				}
			}},
		{name: "part 0 delivered twice", project: "WIREZEROTWICE", address: true,
			answer: partsAnswer(t, state("WIREZEROTWICE"), 30, 3, 0, 0, 0, 1, 2, 3), transport: transportSnapshot, check: whole("WIREZEROTWICE")},
		{name: "a body part delivered twice in a row", project: "WIREPARTTWICE", address: true,
			answer: partsAnswer(t, state("WIREPARTTWICE"), 30, 3, 0, 0, 1, 1, 2, 3), transport: transportSnapshot, check: whole("WIREPARTTWICE")},
		{name: "an earlier body part delivered again after a later one", project: "WIREPARTAGAIN", address: true,
			answer: partsAnswer(t, state("WIREPARTAGAIN"), 30, 3, 0, 0, 1, 2, 1, 3), transport: transportSnapshot, check: whole("WIREPARTAGAIN")},
		{name: "part 0 delivered again after body parts", project: "WIREZEROAGAIN", address: true,
			answer: partsAnswer(t, state("WIREZEROAGAIN"), 30, 3, 0, 0, 1, 2, 0, 3), transport: transportSnapshot, check: whole("WIREZEROAGAIN")},
		{name: "bytes past ResponseLimit", project: "WIRELARGE", address: true, answer: partsAnswer(t, state("WIRELARGE"), 30, 2, ResponseLimit+1, 0, 1, 2),
			fails: []error{ErrUnavailable, ErrResponseTooLarge}, transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if read.bytes != ResponseLimit+1 {
					t.Errorf("bytes past ResponseLimit: the read records %d bytes, want the %d the parts name", read.bytes, ResponseLimit+1)
				}
			}},
		{name: "a body that decompresses past ResponseLimit", project: "WIREBOMB", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				return append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, compressedPastTheCap, ResponseLimit, 30)...)
			},
			fails: []error{ErrUnavailable, ErrResponseTooLarge}, transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if read.bytes != ResponseLimit+1 {
					t.Errorf("a body that decompresses past ResponseLimit: the read records %d bytes, want the %d its decompression stopped at", read.bytes, ResponseLimit+1)
				}
			}},
		{name: "a missing part", project: "WIREMISSING", address: true, answer: partsAnswer(t, state("WIREMISSING"), 30, 3, 0, 0, 1, 3),
			fails: []error{ErrUnavailable, ErrSnapshotPartOutOfOrder}, transport: transportSnapshot},
		{name: "parts out of order", project: "WIREORDER", address: true, answer: partsAnswer(t, state("WIREORDER"), 30, 2, 0, 0, 2, 1),
			fails: []error{ErrUnavailable, ErrSnapshotPartOutOfOrder}, transport: transportSnapshot},
		{name: "parts of two answers to one request", project: "WIRETWICE", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				first, second := bodyMessages(request, rigRun, twicePieces, len(twiceBody), 30), bodyMessages(request, otherRun, twicePieces, len(twiceBody), 30)
				return []map[string]any{partZero(request, rigRun), partZero(request, otherRun), first[0], second[0], first[1], second[1]}
			},
			fails: []error{ErrUnavailable, ErrSnapshotSecondAnswer}, transport: transportSnapshot},
		{name: "an earlier body part of another body", project: "WIREOTHERBODY", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				first, other := bodyMessages(request, rigRun, otherBodyPieces, len(otherBody), 30), bodyMessages(request, rigRun, otherBodyPieces, len(otherBody), 31)
				return []map[string]any{partZero(request, rigRun), first[0], first[1], other[0], first[2]}
			},
			fails: []error{ErrUnavailable, ErrSnapshotSecondAnswer}, transport: transportSnapshot},
		{name: "an error", project: "WIREERROR", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, "the state route answered 500 Internal Server Error")}
			},
			fails: []error{ErrUnavailable, ErrSnapshotAnswerError}, transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if errors.Is(read.failure, ErrSnapshotBusy) || errors.Is(read.failure, ErrSnapshotBudget) {
					t.Errorf("an error: the read failed with %v, want the daemon's reason, neither busy nor budget", read.failure)
				}
			}},
		{name: "busy", project: "WIREBUSY", address: true, answer: busyAnswer,
			fails: []error{ErrUnavailable, ErrSnapshotAnswerError, ErrSnapshotBusy}, transport: transportSnapshot},
		{name: "budget, with an address", project: "WIREBUDGET", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, contracts.LegionStateSnapshotBudget)}
			},
			fails: []error{ErrUnavailable, ErrSnapshotAnswerError, ErrSnapshotBudget}, transport: transportSnapshot,
			check: func(t *testing.T, read *wholeRead) {
				if !slices.ContainsFunc(rig.logRecords(budgetLine), func(line map[string]any) bool {
					return line["project"] == "WIREBUDGET" && line["level"] == "WARN" && line["request"] == read.request
				}) {
					t.Errorf("budget: no budget line names WIREBUDGET and its request %s: %v", read.request, rig.logRecords(budgetLine))
				}
			}},
		{name: "a snapshot of another project", project: "WIREOTHER", address: true,
			answer: func(request snapshotRequestSeen) []map[string]any {
				return append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, anotherPieces, len(anotherBody), 30)...)
			},
			fails: []error{ErrStateOfAnotherProject}, transport: transportSnapshot},
		{name: "no part 0 within the accept bound, with an address", project: "WIRESILENT", address: true, accept: short,
			transport: transportAddress, served: 1,
			check: func(t *testing.T, read *wholeRead) {
				if read.took < short || read.unaccepted == "" || read.stateSeq == nil || *read.stateSeq != 5 {
					t.Errorf("no part 0 with an address: the read took %s, names %q as why it read the address and is at %s, want the address's 5 read after the accept bound of %s",
						read.took, read.unaccepted, orNone(read.stateSeq), short)
				}
			}},
		{name: "no part 0 within the accept bound, without an address", project: "WIRENOWHERE", accept: short,
			fails: []error{ErrUnavailable, ErrSnapshotNotAccepted}, transport: transportSnapshot},
		{name: "part 0 and then no last part within the transfer bound", project: "WIRESLOW", address: true, transfer: short,
			answer: partsAnswer(t, state("WIRESLOW"), 30, 2, 0, 0, 1), fails: []error{ErrUnavailable, ErrSnapshotIncomplete}, transport: transportSnapshot},
		{name: "a late part", project: "WIRELATE", address: true, accept: short, transport: transportAddress, served: 1,
			check: func(t *testing.T, read *wholeRead) {
				request := snapshotRequestSeen{project: "WIRELATE", id: read.request}
				body := state("WIRELATE")
				rig.mustPublishSnapshot("WIRELATE", append([]map[string]any{partZero(request, rigRun)},
					bodyMessages(request, rigRun, gzipPieces(t, strings.NewReader(body), 2), len(body), 30)...)...)
				rig.settled()
				late := slices.DeleteFunc(rig.logRecords(latePartLine), func(line map[string]any) bool { return line["project"] != "WIRELATE" })
				if len(late) != 1 || late[0]["request"] != read.request {
					t.Errorf("a late part: the late parts of WIRELATE logged %v, want one line naming its request %s", late, read.request)
				}
			}},
	}
	for _, row := range rows {
		source := ReadSource{Project: row.project}
		var daemon *fakeDaemon
		if row.address {
			daemon = newFakeDaemon(t, daemonState(row.project, 5, planning(row.project)))
			source.StateURL = daemon.URL
		}
		daemons.answer(row.project, row.answer)
		rig.intake.acceptBound, rig.intake.transferBound = cmp.Or(row.accept, long), cmp.Or(row.transfer, long)
		// A row of no part 0 waits its accept bound out at the rig's move of its clock
		// (passDeclined); a row of no last part has its transfer bound passed here, once its read
		// has armed it.
		armed := rig.clock.spans(row.transfer)
		fetched := make(chan *wholeRead, 1)
		go func() { fetched <- rig.intake.fetchWhole(t.Context(), source, time.Now().UTC()) }()
		if row.transfer != 0 {
			rig.passSpan(row.transfer, armed, row.name+": the transfer bound")
		}
		read := testwait.Receive(t, row.name+": the read", fetched)
		for _, want := range row.fails {
			if !errors.Is(read.failure, want) {
				t.Errorf("%s: the read failed with %v, want it to wrap %v", row.name, read.failure, want)
			}
		}
		if row.fails == nil && read.failure != nil {
			t.Errorf("%s: the read failed with %v, want a good read", row.name, read.failure)
		}
		if read.transport != row.transport {
			t.Errorf("%s: the read names transport %q, want %q", row.name, read.transport, row.transport)
		}
		if daemon != nil && daemon.served() != row.served {
			t.Errorf("%s: the project's address served %d reads, want %d", row.name, daemon.served(), row.served)
		}
		requests := daemons.requestsOf(row.project)
		if len(requests) != 1 || requests[0].id != read.request {
			t.Errorf("%s: the responder took %v, want the read's one request %q", row.name, requests, read.request)
		} else if request, envelope := requests[0], requests[0].envelope; envelope.Source != "dispatch" || envelope.EventID != request.id ||
			envelope.SourceEventID != request.id || envelope.DedupeKey != request.id || envelope.TraceID != request.id ||
			envelope.Topic != contracts.LegionStateRequestedSubject(row.project) || request.msgID != request.id || envelope.Validate() != nil {
			t.Errorf("%s: the request's envelope is %+v under message id %q, want an Envoy envelope of source dispatch on %s whose ids are %s",
				row.name, envelope, request.msgID, contracts.LegionStateRequestedSubject(row.project), request.id)
		} else if _, err := time.Parse(time.RFC3339Nano, request.requestedAt); err != nil {
			t.Errorf("%s: the request's requestedAt %q is no RFC 3339 time: %v", row.name, request.requestedAt, err)
		}
		if row.check != nil {
			row.check(t, read)
		}
	}
	rig.settled()
}

// TestAnAnswerThatComesWhileTheAddressIsReadIsOneNoReadWaitsFor: a read whose request no daemon
// accepts within the accept bound reads the project's address in its place, and no read waits for
// an answer to that request from then on. INFRA's address is typed, and its daemon answers no
// snapshot request: the take-over's starting read publishes its request and, once the accept bound
// has passed with no part 0, reads the address, which the test holds. The request is not
// registered while the address is read. The daemon's answer then comes, part 0 and two body parts
// of a snapshot at 30: each part is acknowledged, and they are logged once as parts no whole read
// waits for, naming the request. Once the address answers, the read records the address's state,
// a good read at 10 of transport address; nothing of the answer is recorded, the address stays
// typed, and the request is still not registered.
//
// A request left registered through the address read would hand the answer to the read that reads
// the address: its parts acknowledged with no line, so nothing says the daemon spent its budget on
// them, and their gzip held until the address answers.
func TestAnAnswerThatComesWhileTheAddressIsReadIsOneNoReadWaitsFor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	release := daemon.holds(t)
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	daemon.awaitServed(t, "INFRA's starting read to read its address once no daemon accepted its request", 1)
	requests := daemons.requestsOf("INFRA")
	if len(requests) != 1 {
		t.Fatalf("INFRA's daemon was asked %d times, want the starting read's request alone", len(requests))
	}
	request := requests[0]
	if rig.intake.snapshotWaitFor(request.id) != nil {
		t.Errorf("INFRA's request %s is registered while the address is read in its place, want it forgotten", request.id)
	}

	body := daemonState("INFRA", 30, inPhase("implementing"))
	rig.mustPublishSnapshot("INFRA", append([]map[string]any{partZero(request, rigRun)},
		bodyMessages(request, rigRun, gzipPieces(t, strings.NewReader(body), 2), len(body), 30)...)...)
	stored := rig.storedSeq()
	rig.waitFor(10*time.Second, func() bool { return ackedPast(rig, stored) },
		func() string { return fmt.Sprintf("the answer's parts are not acknowledged: %+v", rig.consumerInfo()) })
	rig.waitFor(10*time.Second, func() bool { return len(rig.logRecords(latePartLine)) > 0 }, func() string {
		return fmt.Sprintf("the answer's parts are acknowledged, and none is logged as a part no whole read waits for (request %s)", request.id)
	})
	if late := rig.logRecords(latePartLine); len(late) != 1 || late[0]["project"] != "INFRA" || late[0]["request"] != request.id ||
		late[0]["part"] != "part 0" {
		t.Errorf("the answer's parts logged %v, want one line naming INFRA, the request %s and its part 0", late, request.id)
	}

	release()
	requireWholeRead(t, rig.awaitWholeReadsOf("INFRA", 1)[0], ReadReasonStart, true)
	if line := rig.wholeReadLinesOf("INFRA", 1)[0]; line["transport"] != transportAddress || line["request"] != request.id ||
		line["stateSeq"] != float64(10) {
		t.Errorf("the starting read's line = %v, want transport %s, the request %s and the address's 10", line, transportAddress, request.id)
	}
	rig.drained("INFRA")
	requireLastSeq(t, rig.database, "INFRA", 10)
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"planning"` {
		t.Errorf("INFRA-1's phase is %s, want the address's planning: nothing of the answer is recorded", phase)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Errorf("INFRA's address is retired, want it typed: the read took the address's state")
	}
	if rig.intake.snapshotWaitFor(request.id) != nil {
		t.Errorf("INFRA's request %s is registered once its read has returned, want it forgotten", request.id)
	}
}

// TestABodyLengthItsGzipDoesNotCarryIsNotAllocated: the body length an answer's first body part
// names is the publisher's word, and any user that may publish on a state lane can name
// ResponseLimit over a gzip of a few bytes. A read takes an answer whose part 0 accepts and whose
// one body part names a body of ResponseLimit bytes and carries the gzip of the 2 bytes `{}`, a
// state document that decodes. The read's state (snapshotWait.state) is then a failed read,
// undecodable, that records the 2 bytes the gzip decompressed to: the body is not as long as its
// part names. And the call allocates less than 4 MiB.
//
// A decompression buffer started at the length the part names allocates ResponseLimit, 64 MiB,
// for each such read, and 512 MiB with stateMaxReads of them in flight.
func TestABodyLengthItsGzipDoesNotCarryIsNotAllocated(t *testing.T) {
	// Not parallel: it measures the process's allocations (runtime.ReadMemStats, TotalAlloc), which a parallel test's would add to.
	const body, most = `{}`, 4 << 20
	request := snapshotRequestSeen{project: "INFRA", id: uuid.NewString()}
	wait := newSnapshotWait(request.project)
	pieces := gzipPieces(t, strings.NewReader(body), 1)
	for _, message := range append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, pieces, ResponseLimit, 30)...) {
		payload, err := json.Marshal(message)
		if err != nil {
			t.Fatalf("encode the snapshot message: %v", err)
		}
		decoded, err := decodeSnapshotMessage(&contracts.Envelope{Payload: string(payload)}, nil)
		if err != nil {
			t.Fatalf("control: the snapshot message %s does not decode: %v", payload, err)
		}
		if !wait.take(decoded, nil) {
			t.Fatalf("control: the read did not take %s", decoded.Snapshot)
		}
	}
	select {
	case <-wait.ended:
	default:
		t.Fatal("control: the answer's one body part did not end it")
	}

	read := &wholeRead{}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := wait.state(read)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrSnapshotUndecodable) || read.bytes != int64(len(body)) {
		t.Errorf("the read failed with %v and records %d bytes, want an undecodable answer that records the %d bytes its gzip decompressed to",
			err, read.bytes, len(body))
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= most {
		t.Errorf("the read's state allocated %d bytes for an answer whose %d characters of gzip in base64 name a body of %d bytes, want less than %d",
			allocated, len(pieces[0]), ResponseLimit, most)
	}
}

// TestASnapshotPartIsKeyedApartFromItsProject: a snapshot read waits on its project's runner, and
// the parts of its answer reach it while the project's state messages wait behind it. INFRA's
// starting read asks for a snapshot, and its daemon accepts the request at once (part 0) and holds
// the body back. INFRA then publishes three state messages, which wait on INFRA's runner behind
// the read: three messages counted there and not acknowledged, part 0 acknowledged. The daemon then
// publishes the body in three parts on the same lane, each keyed apart from INFRA's runner
// (snapshotKey), so the read takes them and records a good snapshot read at 30; the three messages
// then run on the cursor it left, at or below 30, and write nothing, and every message is
// acknowledged. The address INFRA's setting names is never read.
//
// A part keyed to INFRA's runner would wait behind the three messages, which wait behind the read
// that waits for it: the read would fail at its transfer bound with its parts never taken.
func TestASnapshotPartIsKeyedApartFromItsProject(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound, rig.transferBound = 20*time.Second, 20*time.Second
	daemon := newFakeDaemon(t, daemonState("INFRA", 5, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	taken := rig.answerSnapshots(heldAnswer)
	rig.start()
	request := rig.awaitRequests(taken, 1)[0]
	for seq := 11; seq <= 13; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("phase", "testing")))
	}
	rig.waitFor(20*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.Delivered.Stream >= rig.storedSeq() && rig.waitingOn("INFRA") == 3 && info.NumAckPending == 3
	}, func() string {
		return fmt.Sprintf("INFRA's three messages do not wait on its runner behind the read with part 0 acknowledged: %d waiting, %+v",
			rig.waitingOn("INFRA"), rig.consumerInfo())
	})
	if reads := readRecords(t, rig.database, "INFRA"); len(reads) != 0 {
		t.Fatalf("INFRA's reads before the body's parts are %v, want none: the read waits for its parts", reads)
	}

	body := strings.Replace(daemonState("INFRA", 30, planning("INFRA")), `"planning"`, `"implementing"`, 1)
	rig.mustPublishSnapshot("INFRA", bodyMessages(request, rigRun, gzipPieces(t, strings.NewReader(body), 3), len(body), 30)...)
	rig.awaitWholeReads(1)
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 1 {
		t.Fatalf("INFRA's reads are %v, want the starting read alone", reads)
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
	if line := rig.awaitLogRecords(wholeReadLine, 1)[0]; line["transport"] != transportSnapshot || line["request"] != request.id {
		t.Errorf("the starting read's line = %v, want transport %s and request %s", line, transportSnapshot, request.id)
	}
	rig.settled()
	requireLastSeq(t, rig.database, "INFRA", 30)
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"implementing"` {
		t.Errorf("INFRA-1's phase is %s, want the snapshot's implementing, which the messages at or below 30 leave as it is", phase)
	}
	if served := daemon.served(); served != 0 {
		t.Errorf("INFRA's address served %d reads, want none: its daemon accepted the request", served)
	}
}

// TestAwaitRequestsAnswersOnceTheStreamHoldsTheAnswer: awaitRequests answers a request only once
// the stream holds every message of the responder's answer to it (answerSnapshots), so the body a
// test publishes next comes behind the part 0 the responder published, as a daemon's body parts
// come behind its part 0. INFRA's starting read asks for a snapshot, and its daemon's answer, part
// 0 alone, is held back on the responder's goroutine. The wait's first reading that holds the
// request is of a request taken and not answered, and only then does the answer go. The wait
// answers the request answered, with part 0 the stream's newest message, and the body the test
// publishes then makes a good snapshot read.
//
// A wait that answered a request as soon as the responder took it would answer that first reading,
// the request not answered, and the test fails there: a body published then can come ahead of part
// 0, which fails the read (snapshotWait.take).
func TestAwaitRequestsAnswersOnceTheStreamHoldsTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	state := daemonState("INFRA", 5, planning("INFRA"))
	daemon := newFakeDaemon(t, state)
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	let := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(let) })
	taken := rig.answerSnapshots(func(request snapshotRequestSeen) []map[string]any {
		<-let
		return heldAnswer(request)
	})
	// The held answer goes before the responder's cleanup waits for it.
	t.Cleanup(letGo)
	rig.start()
	letOnceTaken := func() []snapshotRequestSeen {
		requests := taken()
		if len(requests) > 0 {
			letGo()
		}
		return requests
	}
	request := rig.awaitRequests(letOnceTaken, 1)[0]
	if !request.answered {
		t.Fatalf("awaitRequests answered INFRA's request %s before the responder answered it", request.id)
	}
	if stored, newest := rig.storedSeq(), rig.nextStreamSeq()-1; stored == 0 || stored != newest {
		t.Fatalf("the rig's newest message is at stream sequence %d and the stream's at %d, want both part 0 of the answer to %s", stored, newest, request.id)
	}
	rig.mustPublishSnapshot("INFRA", bodyMessages(request, rigRun, gzipPieces(t, strings.NewReader(state), 1), len(state), 5)...)
	requireWholeRead(t, rig.awaitWholeReadsOf("INFRA", 1)[0], ReadReasonStart, true)
	if served := daemon.served(); served != 0 {
		t.Errorf("INFRA's address served %d reads, want none: its daemon accepted the request", served)
	}
}

// TestABudgetAnswerReadsNoAddressAndLeavesTheReadOwed: a daemon whose snapshots took their stream
// budget answers its request with the error budget, and Dispatch then logs the project and the
// reason, reads no address and keeps the read owed: the daemon holds the budget, and a spent budget
// is no reason to read an address, typed or retired. INFRA's address names a daemon that serves it,
// retired in one row and typed in the other. The take-over's starting read asks for a snapshot,
// which the daemon accepts and then answers budget. The read is recorded as a failed read naming
// the budget, the budget line names INFRA and the reason, the address is never read, INFRA's cursor
// owes the read for retry, and a typed address stays typed: a failed read retires nothing.
func TestABudgetAnswerReadsNoAddressAndLeavesTheReadOwed(t *testing.T) {
	t.Parallel()
	for _, retired := range []bool{true, false} {
		t.Run(fmt.Sprintf("retired=%t", retired), func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			rig.acceptBound = 20 * time.Second
			daemon := newFakeDaemon(t, daemonState("INFRA", 5, planning("INFRA")))
			if retired {
				seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			} else {
				seedTypedProject(t, rig.database, "INFRA", daemon.URL)
			}
			rig.answerSnapshots(func(request snapshotRequestSeen) []map[string]any {
				return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, contracts.LegionStateSnapshotBudget)}
			})
			rig.start()
			rig.awaitWholeReads(1)
			reads := readRecords(t, rig.database, "INFRA")
			if len(reads) != 1 {
				t.Fatalf("INFRA's reads are %v, want the starting read alone", reads)
			}
			requireWholeRead(t, reads[0], ReadReasonStart, false)
			if failure := reads[0].error; failure == nil || !strings.Contains(*failure, ErrSnapshotBudget.Error()) {
				t.Errorf("the starting read is %s, want it failed naming the budget (%q)", reads[0], ErrSnapshotBudget)
			}
			lines := rig.awaitLogRecords(budgetLine, 1)
			if line := lines[0]; line["level"] != "WARN" || line["project"] != "INFRA" || !strings.Contains(fmt.Sprint(line["error"]), ErrSnapshotBudget.Error()) {
				t.Errorf("the budget line = %v, want WARN naming INFRA and the budget", line)
			}
			if line := rig.awaitLogRecords(wholeReadLine, 1)[0]; line["transport"] != transportSnapshot || line["ok"] != false {
				t.Errorf("the starting read's line = %v, want a failed read of transport %s", line, transportSnapshot)
			}
			if served := daemon.served(); served != 0 {
				t.Errorf("INFRA's address served %d reads, want none: a spent budget reads no address", served)
			}
			if c := cursorOf(t, rig.database, "INFRA"); !slices.Contains(c.readReasons, ReadReasonRetry) {
				t.Errorf("INFRA's cursor after the budget answer is %s, want it owing the read for retry", c)
			}
			if setting, err := GetSettings(t.Context(), rig.database.Pool, "INFRA"); err != nil || (setting.RetiredAt != nil) != retired {
				t.Errorf("INFRA's setting after the budget answer is %+v (%v), want it retired %t as it was", setting, err, retired)
			}
		})
	}
}

// TestReadsInFlightLeaveTheWindowRoomForTheirParts: a whole read that waits for its snapshot's
// parts holds its project's runner, and the parts reach it through the same durable, behind every
// message the stream holds before them, so the window must have room for them however many projects
// call for a read at once (stateMaxReads). A project in a read holds stateMaxWaiting messages
// waiting on its runner and one beside it that holds the read after (judgeCrowded), 17 of the
// window's 256; at most stateMaxReads reads are in flight at once, and a read past them fails at
// once and is owed, so its project holds one message, the one that holds that read.
//
// QUICK's starting read takes its snapshot. Then sixteen projects, twice stateMaxReads, call for
// their starting reads at once: eight reads are in flight, each daemon accepting its request at
// once and holding the parts back, and eight fail naming ErrReadsInFlight. Each of the sixteen
// then publishes 17 messages, 272 in all, past the window: were all sixteen reads in flight, their
// projects would hold 272 messages and NATS would deliver nothing more, the parts among them.
// Every message is delivered, the sixteen projects hold no more than 8 × 17 + 8 messages of the
// window, a message of QUICK is applied in its usual time, and once the daemons publish their
// parts each read in flight records a good snapshot read. No address is read.
func TestReadsInFlightLeaveTheWindowRoomForTheirParts(t *testing.T) {
	t.Parallel()
	const usual = 3 * time.Second
	slow := 2 * stateMaxReads
	held := stateMaxReads*(stateMaxWaiting+1) + (slow - stateMaxReads)
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	quickState := daemonState("QUICK", 10, planning("QUICK"))
	quickPieces := gzipPieces(t, strings.NewReader(quickState), 1)
	taken := rig.answerSnapshots(func(request snapshotRequestSeen) []map[string]any {
		if request.project == "QUICK" {
			return append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, quickPieces, len(quickState), 10)...)
		}
		return []map[string]any{partZero(request, rigRun)}
	})
	quick := newFakeDaemon(t, quickState)
	seedLegionProject(t, rig.database, "QUICK", quick.URL)
	rig.start()
	rig.awaitStartingRead("QUICK")

	projects := make([]string, slow)
	daemons := []*fakeDaemon{quick}
	for i := range slow {
		projects[i] = fmt.Sprintf("SLOW%02d", i+1)
		daemon := newFakeDaemon(t, daemonState(projects[i], 5, planning(projects[i])))
		daemons = append(daemons, daemon)
		seedLegionProject(t, rig.database, projects[i], daemon.URL)
	}
	rig.wakeUp()
	rig.awaitWakes()
	refused := func() (refused []string) {
		for _, project := range projects {
			for _, read := range readRecords(t, rig.database, project) {
				if read.error != nil && strings.Contains(*read.error, ErrReadsInFlight.Error()) {
					refused = append(refused, project)
				}
			}
		}
		return refused
	}
	rig.waitFor(20*time.Second, func() bool { return len(taken()) == 1+stateMaxReads && len(refused()) == slow-stateMaxReads },
		func() string {
			return fmt.Sprintf("the responder took %d requests and %v were refused, want QUICK's and %d more, and %d refused",
				len(taken()), refused(), stateMaxReads, slow-stateMaxReads)
		})

	for _, project := range projects {
		for seq := 11; seq < 11+stateMaxWaiting+1; seq++ {
			rig.publish(project, change(seq, project+"-1", moved("phase", "testing")))
		}
	}
	rig.waitFor(30*time.Second, func() bool {
		info := rig.consumerInfo()
		return info.NumPending == 0 && info.Delivered.Stream >= rig.storedSeq() && info.NumAckPending <= held
	}, func() string {
		return fmt.Sprintf("the %d messages of the sixteen projects were not all delivered with %d of the window held at the most: %+v",
			slow*(stateMaxWaiting+1), held, rig.consumerInfo())
	})

	published := time.Now()
	rig.publish("QUICK", change(11, "QUICK-1", moved("phase", "implementing")))
	if !testwait.Holds(usual, 25*time.Millisecond, func() bool { return lastSeqOf(t, rig, "QUICK") >= 11 }) {
		t.Errorf("QUICK's message was not applied within %s of its publish while the reads in flight waited for their parts: %+v",
			usual, rig.consumerInfo())
	} else {
		t.Logf("QUICK's message was applied %s after its publish", time.Since(published).Round(time.Millisecond))
	}

	waiting := slices.DeleteFunc(rig.awaitRequests(taken, 1+stateMaxReads), func(request snapshotRequestSeen) bool { return request.project == "QUICK" })
	for _, request := range waiting {
		body := daemonState(request.project, 30, planning(request.project))
		rig.mustPublishSnapshot(request.project, bodyMessages(request, rigRun, gzipPieces(t, strings.NewReader(body), 2), len(body), 30)...)
	}
	good := func() []string {
		var good []string
		for _, line := range rig.logRecords(wholeReadLine) {
			if project, _ := line["project"].(string); project != "QUICK" && line["ok"] == true && line["transport"] == transportSnapshot {
				good = append(good, project)
			}
		}
		return good
	}
	rig.waitFor(30*time.Second, func() bool { return len(good()) == stateMaxReads }, func() string {
		return fmt.Sprintf("the reads in flight recorded good snapshot reads of %v, want %d", good(), stateMaxReads)
	})
	for _, request := range waiting {
		if !slices.Contains(good(), request.project) {
			t.Errorf("%s's read in flight recorded no good snapshot read; the good ones are %v", request.project, good())
		}
	}
	for _, daemon := range daemons {
		if served := daemon.served(); served != 0 {
			t.Errorf("an address served %d reads, want none: every read in flight took its snapshot and every other was refused", served)
		}
	}
}

// TestTheLegionDurableTakesTheStateLaneAndNotTheSnapshotRequest: of the snapshot path's two
// subjects, the Legion intake's durable takes the state lane alone, by nats-server's subject rule:
// its filter (consumerConfig) covers every project's state lane, where a daemon's answer comes,
// and neither covers nor overlaps the request subject on Dispatch's lane, so the intake never takes
// a request it publishes. The delivery intakes' durables take neither subject
// (internal/dispatch/delivery, TestNoDeliveryDurableTakesTheSnapshotSubjects).
func TestTheLegionDurableTakesTheStateLaneAndNotTheSnapshotRequest(t *testing.T) {
	t.Parallel()
	config := consumerConfig()
	filters := slices.DeleteFunc(append([]string{config.FilterSubject}, config.FilterSubjects...), func(filter string) bool { return filter == "" })
	if len(filters) == 0 {
		t.Fatalf("the Legion durable's config %+v names no filter", config)
	}
	for _, token := range []string{"infra", "linux"} {
		lane := contracts.LegionStateSubject(token)
		if !slices.ContainsFunc(filters, func(filter string) bool { return server.SubjectMatchesFilter(lane, filter) }) {
			t.Errorf("the Legion durable's filters %v do not take %s, where the daemon of token %s answers", filters, lane, token)
		}
	}
	for _, filter := range filters {
		if request := contracts.LegionStateRequestedSubject("*"); server.SubjectsCollide(filter, request) {
			t.Errorf("the Legion durable's filter %q overlaps the snapshot request subject %s", filter, request)
		}
		if request := contracts.LegionStateRequestedSubject("INFRA"); server.SubjectMatchesFilter(request, filter) {
			t.Errorf("the Legion durable's filter %q takes INFRA's snapshot request %s", filter, request)
		}
	}
}
