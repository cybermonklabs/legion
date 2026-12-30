// Package copywrite writes ordered, conditional copies into session mailboxes.
package copywrite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome says whether the server stored, refused or did not settle a write, or never got it.
type Outcome int

const (
	Stored Outcome = iota
	Refused
	Unknown
	NotSent
)

// Cause says why a copy was not stored: StoreFull and OtherRefusal come with Refused, the later ones with Unknown.
type Cause int

const (
	NoCause Cause = iota
	StoreFull
	OtherRefusal
	NoAnswer
	RecoveryRequired
	InvalidCopy
	LowerNumber
)

const (
	codeAccountFull jetstream.ErrorCode = 10002
	codeServerFull  jetstream.ErrorCode = 10023
	codeStoreFailed jetstream.ErrorCode = 10077
)

var errReadUnanswered = errors.New("copywrite: the leader did not answer the read of the newest copy")

type lowerNumber struct{ seq, before uint64 }

func (e *lowerNumber) Error() string {
	return fmt.Sprintf("copywrite: the session's newest number is %d, below its own copy %d", e.seq, e.before)
}

// Answer holds a stored sequence, or with LowerNumber the one the session has in the stream now.
type Answer struct {
	Outcome Outcome
	Seq     uint64
}

// Config sets the mailbox identity, brake and deadlines. SettleTimeout bounds one copy's whole
// settling: no publish starts that it would cut short, so each silence lasts a whole RequestTimeout.
type Config struct {
	MailboxID      string
	QuietOpen      int
	Stream         string
	RequestTimeout time.Duration
	SettleTimeout  time.Duration
}

// Result is the settled result of one queued copy.
type Result struct {
	Copy   route.Copy
	Answer Answer
	Before uint64
	At     int64
	Header native.CopyHeader
	Gap    native.FanoutGap
	Cause  Cause
	Err    error

	unanswered bool
}

type request struct {
	copy    route.Copy
	message route.Message
	done    func(Result)
}

type position struct {
	seq, condition uint64
	at             int64
}

func (p position) lower(seq uint64) bool { return seq < p.seq && seq != p.condition }

type session struct {
	name string
	position
	queue         []request
	busy, blocked bool
	mayLand       bool
	keepsPlace    bool
	floors        map[string]*Result
}

// Writer serializes each session while writing independent sessions concurrently.
type Writer struct {
	js       jetstream.JetStream
	reads    nats.JetStreamContext
	cfg      Config
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	sessions map[string]*session
	ready    []*session
	quiet    int
	pending  int
	closed   bool
	drained  chan struct{}
	readErr  error
}

// New creates a writer; zero QuietOpen, RequestTimeout and SettleTimeout use one, 5 s and 11 s.
func New(js jetstream.JetStream, cfg Config) *Writer {
	if cfg.QuietOpen <= 0 {
		cfg.QuietOpen = 1
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 5 * time.Second
	}
	if cfg.SettleTimeout <= 0 {
		cfg.SettleTimeout = 11 * time.Second
	}
	cfg.RequestTimeout = min(cfg.RequestTimeout, cfg.SettleTimeout)
	if cfg.Stream == "" {
		cfg.Stream = "ENVOY_MAILBOXES"
	}
	ctx, cancel := context.WithCancel(context.Background())
	reads, err := bus.JetStreamOn(js.Conn())
	drained := make(chan struct{})
	close(drained)
	return &Writer{js: js, reads: reads, readErr: err, cfg: cfg, ctx: ctx, cancel: cancel, sessions: make(map[string]*session), drained: drained}
}

// Known sets startup or recovered knowledge for an idle or held session and releases its hold.
// While an earlier publish may still land, the next write keeps the lower number as its condition,
// so that the server's refusal finds that copy. The number that the session already has leaves
// Recover's condition as it is.
func (w *Writer) Known(name string, seq uint64, at int64) {
	w.resume(name, seq, func(s *session) {
		if s.mayLand {
			seq = min(seq, s.seq)
		}
		if seq != s.seq {
			s.condition = seq
		}
		s.seq, s.at = seq, at
	})
}

// Recover is Known with two numbers: the next copy names before, the session's own copy, as the one
// before it, and is written on condition: a lower number where that copy has ended, else before.
func (w *Writer) Recover(name string, before uint64, at int64, condition uint64) {
	w.resume(name, before, func(s *session) {
		s.position = position{seq: before, condition: condition, at: at}
	})
}

func (w *Writer) resume(name string, seq uint64, place func(*session)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[name]
	if s == nil {
		s = &session{name: name}
		w.sessions[name] = s
	}
	if s.busy && !s.blocked {
		return
	}
	for logID, floor := range s.floors {
		if seq >= floor.Answer.Seq {
			delete(s.floors, logID)
		}
	}
	place(s)
	if s.keepsPlace {
		s.keepsPlace = false
		w.quiet--
	}
	if s.blocked {
		s.blocked = false
		if len(s.queue) > 0 && !s.busy {
			w.ready = append(w.ready, s)
		}
	}
	w.startLocked()
}

// Send queues a copy after this session's earlier copies; the caller retains immutable inputs.
func (w *Writer) Send(c route.Copy, m route.Message, done func(Result)) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		done(Result{Copy: c, Answer: Answer{Outcome: NotSent}, Err: errors.New("copywrite: writer is closed")})
		return
	}
	if w.pending == 0 {
		w.drained = make(chan struct{})
	}
	w.pending++
	s := w.sessions[c.Session]
	if s == nil {
		s = &session{name: c.Session}
		w.sessions[c.Session] = s
	}
	s.queue = append(s.queue, request{copy: c, message: m, done: done})
	if len(s.queue) == 1 && !s.busy && !s.blocked {
		w.ready = append(w.ready, s)
	}
	w.startLocked()
	w.mu.Unlock()
}

// TakeBack ends each waiting copy of a session once, with NotSent and on the caller's goroutine.
// It leaves the copy being written, and the session's hold, as they are.
func (w *Writer) TakeBack(name string) {
	w.mu.Lock()
	s := w.sessions[name]
	if s == nil || len(s.queue) == 0 {
		w.mu.Unlock()
		return
	}
	taken := s.queue
	s.queue = nil
	w.ready = slices.DeleteFunc(w.ready, func(waiting *session) bool { return waiting == s })
	w.mu.Unlock()
	for _, req := range taken {
		req.done(Result{Copy: req.copy, Answer: Answer{Outcome: NotSent}})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending -= len(taken)
	if w.pending == 0 {
		close(w.drained)
	}
}

func (w *Writer) startLocked() {
	kept := w.ready[:0]
	for _, s := range w.ready {
		quiet := s.at == 0 || time.Since(time.Unix(0, s.at)) > 2*time.Minute
		if quiet && w.quiet >= w.cfg.QuietOpen {
			kept = append(kept, s)
			continue
		}
		s.busy = true
		if quiet {
			w.quiet++
		}
		req := s.queue[0]
		s.queue[0] = request{}
		s.queue = s.queue[1:]
		if len(s.queue) == 0 {
			s.queue = nil
		}
		go w.run(s, quiet, req, s.position)
	}
	clear(w.ready[len(kept):])
	w.ready = kept
}

func (w *Writer) run(s *session, quiet bool, req request, pos position) {
	var result Result
	var observed *Result
	if req.copy.Kind != native.CopyKindGap {
		for logID, floor := range s.floors {
			if floor.Header.Change != req.copy.Change {
				delete(s.floors, logID)
			}
		}
	}
	standing := s.floors[req.message.LogID]
	if covered, ok := coveredResult(req, standing); ok {
		result = covered
	} else {
		result, pos, observed = w.write(req, pos)
	}
	w.mu.Lock()
	s.position = pos
	if observed != nil {
		if s.floors == nil {
			s.floors = make(map[string]*Result)
		}
		logID := observed.Header.LogID
		previous := s.floors[logID]
		if previous == nil || observed.Header.Change != previous.Header.Change || floorLogSeq(observed) > floorLogSeq(previous) || (floorLogSeq(observed) == floorLogSeq(previous) && observed.Answer.Seq > previous.Answer.Seq) {
			s.floors[logID] = observed
		}
	}
	s.blocked = result.Answer.Outcome != Stored
	s.mayLand = result.Answer.Outcome == Refused || result.Cause == NoAnswer
	w.mu.Unlock()
	req.done(result)
	w.mu.Lock()
	s.busy = false
	s.keepsPlace = quiet && s.blocked && result.unanswered
	if quiet && !s.keepsPlace {
		w.quiet--
	}
	w.pending--
	if len(s.queue) > 0 && !s.blocked {
		w.ready = append(w.ready, s)
	}
	if w.pending == 0 {
		close(w.drained)
	}
	w.startLocked()
	w.mu.Unlock()
}

func coveredResult(req request, standing *Result) (Result, bool) {
	if standing == nil || req.copy.Kind == native.CopyKindGap || standing.Header.LogID != req.message.LogID || floorLogSeq(standing) < req.message.Seq {
		return Result{}, false
	}
	result := *standing
	result.Copy = req.copy
	return result, true
}

func floorLogSeq(r *Result) uint64 {
	if r.Header.Kind == native.CopyKindGap {
		return r.Gap.LastLostLogSeq
	}
	return r.Header.LogSeq
}

func storedResult(raw *nats.RawStreamMsg) (Result, error) {
	header, err := native.ParseCopyHeader(raw.Header)
	if err != nil {
		return Result{}, err
	}
	r := Result{Answer: Answer{Outcome: Stored, Seq: raw.Sequence}, Before: header.MailboxBefore, At: raw.Time.UnixNano(), Header: header}
	if header.Kind == native.CopyKindGap {
		r.Gap, err = native.DecodeFanoutGap(raw.Data)
	}
	return r, err
}

func (w *Writer) write(req request, pos position) (Result, position, *Result) {
	r := Result{Copy: req.copy, Answer: Answer{Outcome: Unknown}, Before: pos.seq}
	var standing *Result
	subject, err := native.SessionMailboxSubject(req.copy.Session, req.copy.Context)
	if err != nil {
		r.Cause, r.Err = InvalidCopy, err
		return r, pos, standing
	}
	if w.readErr != nil {
		r.Cause, r.Err = NoAnswer, w.readErr
		return r, pos, standing
	}
	if req.copy.Kind == native.CopyKindGap {
		r.Gap, err = native.DecodeFanoutGap(req.copy.Body)
		if err != nil {
			r.Cause, r.Err = InvalidCopy, err
			return r, pos, standing
		}
	}
	pattern := native.SessionMailboxPrefix + req.copy.Session + ".*"
	last := time.Now().Add(w.cfg.SettleTimeout - w.cfg.RequestTimeout)
	for {
		r.Before = pos.seq
		r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: pos.seq, LogID: req.message.LogID, LogSeq: req.message.Seq, ListSeq: req.copy.ListSeq, MessageID: req.copy.MessageID, Kind: req.copy.Kind, LogTime: req.message.StoredAt, Change: req.copy.Change}
		if req.copy.Kind == native.CopyKindGap {
			r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: pos.seq, LogID: req.message.LogID, MessageID: req.copy.MessageID, Change: req.copy.Change, Kind: native.CopyKindGap}
		}
		lines, err := r.Header.Encode()
		if err != nil {
			r.Cause, r.Err = InvalidCopy, err
			return r, pos, standing
		}
		msg := &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: req.copy.Body}
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(pos.condition, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, pattern)
		r.At = time.Now().UnixNano()
		ctx, cancel := context.WithTimeout(w.ctx, w.cfg.RequestTimeout)
		ack, err := w.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
		cancel()
		answer := classify(ack, err)
		if answer.Outcome == Stored {
			r.Answer = answer
			return r, position{seq: answer.Seq, condition: answer.Seq, at: r.At}, standing
		}
		r.unanswered = answer.Outcome == Unknown || (r.unanswered && inProcess(err))
		var found, newest, fallback *nats.RawStreamMsg
		var settledErr error
		for reading := true; reading; reading = errors.Is(settledErr, errReadUnanswered) && w.pause(last) {
			ctx, cancel = context.WithTimeout(w.ctx, w.cfg.RequestTimeout)
			found, newest, fallback, settledErr = w.settle(ctx, msg, r.Header, pattern, req.message, pos, answer, numberedRefusal(err))
			cancel()
		}
		if settledErr != nil {
			r.Cause, r.Err = RecoveryRequired, errors.Join(err, settledErr)
			var lower *lowerNumber
			switch {
			case errors.As(settledErr, &lower):
				r.Answer.Seq, r.Cause = lower.seq, LowerNumber
			case errors.Is(settledErr, errReadUnanswered):
				r.Cause = NoAnswer
			}
			return r, pos, standing
		}
		if newest != nil && newest.Sequence >= pos.seq {
			pos = position{seq: newest.Sequence, condition: newest.Sequence, at: newest.Time.UnixNano()}
			if answer.Outcome == Refused && pos.seq > r.Before {
				observed, parseErr := storedResult(newest)
				if parseErr != nil {
					r.Cause, r.Err = RecoveryRequired, parseErr
					return r, pos, standing
				}
				if observed.Header.Kind == native.CopyKindGap && observed.Gap.LastLostLogSeq == 0 && observed.Header.Change == req.copy.Change && observed.Header.LogID == req.message.LogID && fallback != nil {
					observed, parseErr = storedResult(fallback)
					if parseErr != nil {
						r.Cause, r.Err = RecoveryRequired, parseErr
						return r, pos, standing
					}
				}
				if observed.Header.Change == req.copy.Change && floorLogSeq(&observed) != 0 {
					standing = &observed
					if covered, ok := coveredResult(req, standing); ok {
						return covered, pos, standing
					}
				}
			}
		}
		if found != nil {
			stored, parseErr := storedResult(found)
			if parseErr != nil {
				r.Cause, r.Err = RecoveryRequired, parseErr
				return r, pos, standing
			}
			stored.Copy = req.copy
			return stored, pos, standing
		}
		cause := refusalCause(err)
		if cause != NoAnswer {
			r.Answer.Outcome, r.Cause, r.Err = Refused, cause, err
			return r, pos, standing
		}
		if !w.pause(last) {
			r.Cause, r.Err = NoAnswer, err
			return r, pos, standing
		}
	}
}

func (w *Writer) pause(last time.Time) bool {
	select {
	case <-w.ctx.Done():
		return false
	case <-time.After(10 * time.Millisecond):
		return !time.Now().After(last)
	}
}

func classify(ack *jetstream.PubAck, err error) Answer {
	if err == nil && ack != nil {
		return Answer{Outcome: Stored, Seq: ack.Sequence}
	}
	var api *jetstream.APIError
	if !errors.As(err, &api) {
		return Answer{Outcome: Unknown}
	}
	seq, _ := strconv.ParseUint(strings.TrimPrefix(api.Description, "wrong last sequence: "), 10, 64)
	return Answer{Outcome: Refused, Seq: seq}
}

func refusalCause(err error) Cause {
	var api *jetstream.APIError
	if !errors.As(err, &api) {
		return NoAnswer
	}
	switch api.ErrorCode {
	case jetstream.JSErrCodeStreamWrongLastSequence, jetstream.JSErrCodeStreamWrongLastSequenceConstant:
		return NoAnswer
	case codeAccountFull, codeServerFull:
		return StoreFull
	case codeStoreFailed:
		if api.Description == "maximum bytes exceeded" || api.Description == "maximum messages exceeded" {
			return StoreFull
		}
	}
	return OtherRefusal
}

func inProcess(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

func numberedRefusal(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence && strings.HasPrefix(api.Description, "wrong last sequence: ")
}

func (w *Writer) settle(ctx context.Context, msg *nats.Msg, expected native.CopyHeader, pattern string, source route.Message, pos position, answer Answer, numbered bool) (*nats.RawStreamMsg, *nats.RawStreamMsg, *nats.RawStreamMsg, error) {
	if numbered && pos.lower(answer.Seq) {
		return nil, nil, nil, &lowerNumber{seq: answer.Seq, before: pos.seq}
	}
	var newest *nats.RawStreamMsg
	var err error
	if numbered {
		if answer.Seq == 0 {
			return nil, nil, nil, nil
		}
		newest, err = w.reads.GetMsg(w.cfg.Stream, answer.Seq, nats.Context(ctx))
	} else {
		newest, err = w.reads.GetLastMsg(w.cfg.Stream, pattern, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			if pos.lower(0) {
				return nil, nil, nil, &lowerNumber{before: pos.seq}
			}
			return nil, nil, nil, nil
		}
	}
	if err != nil {
		var api *nats.APIError
		if _, noLeader := bus.ClusterStateAnswer(err); noLeader || !errors.As(err, &api) {
			return nil, nil, nil, fmt.Errorf("%w: %w", errReadUnanswered, err)
		}
		return nil, nil, nil, fmt.Errorf("copywrite: newest copy is unreadable; recovery is required: %w", err)
	}
	if pos.lower(newest.Sequence) {
		return nil, nil, nil, &lowerNumber{seq: newest.Sequence, before: pos.seq}
	}
	prefix := strings.TrimSuffix(pattern, "*")
	var found, fallback *nats.RawStreamMsg
	for raw := newest; raw.Sequence > pos.seq; {
		if !strings.HasPrefix(raw.Subject, prefix) || strings.Contains(raw.Subject[len(prefix):], ".") {
			return nil, nil, nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			return nil, nil, nil, err
		}
		if fallback == nil && header.Kind != native.CopyKindGap && header.Change == expected.Change && header.LogID == source.LogID {
			fallback = raw
		}
		if (raw.Subject == msg.Subject && header == expected && bytes.Equal(raw.Data, msg.Data)) || (expected.Kind != native.CopyKindGap && header.Kind != native.CopyKindGap && header.Change == expected.Change && header.LogID == source.LogID && header.LogSeq == source.Seq) {
			found = raw
		}
		if header.MailboxBefore == pos.seq || header.MailboxBefore == pos.condition {
			return found, newest, fallback, nil
		}
		if pos.lower(header.MailboxBefore) || header.MailboxBefore >= raw.Sequence {
			return nil, nil, nil, errors.New("copywrite: mailbox chain does not reach the known copy; recovery is required")
		}
		raw, err = w.reads.GetMsg(w.cfg.Stream, header.MailboxBefore, nats.Context(ctx))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("copywrite: mailbox chain is unreadable; recovery is required: %w", err)
		}
	}
	return found, newest, fallback, nil
}

// Close stops admission and waits for all queued copies, up to ctx's deadline.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	w.closed = true
	drained := w.drained
	w.mu.Unlock()
	select {
	case <-drained:
		w.cancel()
		return nil
	case <-ctx.Done():
		w.cancel()
		return ctx.Err()
	}
}
