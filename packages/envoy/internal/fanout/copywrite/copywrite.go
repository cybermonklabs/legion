// Package copywrite writes ordered, conditional copies into session mailboxes.
package copywrite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome says whether the server stored, refused or did not settle a write.
type Outcome int

const (
	Stored Outcome = iota
	Refused
	Unknown
)

// Answer holds a stored sequence or the sequence a refusal named.
type Answer struct {
	Outcome Outcome
	Seq     uint64
}

// Config sets the mailbox identity, brake and the limit of each request.
type Config struct {
	MailboxID      string
	QuietOpen      int
	Stream         string
	RequestTimeout time.Duration
	// Owned says, after each pause for a missing answer, whether the session's copies are still this
	// process's to write. Its error ends the copy unwritten. Without it nobody else can take a session.
	Owned func(session string) error
	// Noted hears of each request that ended at its limit and of each whole wait for an answer.
	Noted func(session string, note unanswered.Note)
}

// Result is the settled result of one queued copy.
type Result struct {
	Copy   route.Copy
	Answer Answer
	Before uint64
	At     int64
	Header native.CopyHeader
	Gap    native.FanoutGap
	Err    error
}

type request struct {
	copy    route.Copy
	message route.Message
	done    func(Result)
}

type session struct {
	name          string
	seq           uint64
	at            int64
	queue         []request
	busy, blocked bool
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

// New creates a writer; zero QuietOpen and RequestTimeout use one and the client's own limit.
func New(js jetstream.JetStream, cfg Config) *Writer {
	if cfg.QuietOpen <= 0 {
		cfg.QuietOpen = 1
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = js.Options().DefaultTimeout
	}
	if cfg.Stream == "" {
		cfg.Stream = "ENVOY_MAILBOXES"
	}
	ctx, cancel := context.WithCancel(context.Background())
	reads, err := bus.JetStreamOn(js.Conn())
	drained := make(chan struct{})
	close(drained)
	return &Writer{js: js, reads: reads, readErr: err, cfg: cfg, ctx: ctx, cancel: cancel, sessions: make(map[string]*session), drained: drained}
}

// Known sets startup or recovered knowledge for an idle session and releases its hold.
func (w *Writer) Known(name string, seq uint64, at int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[name]
	if s == nil {
		s = &session{name: name}
		w.sessions[name] = s
	}
	if s.busy {
		return
	}
	s.seq, s.at = seq, at
	for logID, floor := range s.floors {
		if seq >= floor.Answer.Seq {
			delete(s.floors, logID)
		}
	}
	if s.blocked {
		s.blocked = false
		if len(s.queue) > 0 {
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
		done(Result{Copy: c, Answer: Answer{Outcome: Unknown}, Err: errors.New("copywrite: writer is closed")})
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
		go w.run(s, quiet, s.queue[0], s.seq, s.at)
	}
	clear(w.ready[len(kept):])
	w.ready = kept
}

func (w *Writer) run(s *session, quiet bool, req request, seq uint64, storedAt int64) {
	var result Result
	known, at := seq, storedAt
	var observed *Result
	if req.copy.Kind != native.SessionLiveGap {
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
		result, known, at, observed = w.write(req, seq, storedAt)
	}
	w.mu.Lock()
	s.seq, s.at = known, at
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
	s.queue[0] = request{}
	s.queue = s.queue[1:]
	if len(s.queue) == 0 {
		s.queue = nil
	}
	s.blocked = result.Answer.Outcome == Unknown
	w.mu.Unlock()
	req.done(result)
	w.mu.Lock()
	s.busy = false
	if quiet {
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
	if standing == nil || req.copy.Kind == native.SessionLiveGap || standing.Header.LogID != req.message.LogID || floorLogSeq(standing) < req.message.Seq {
		return Result{}, false
	}
	result := *standing
	result.Copy = req.copy
	return result, true
}

func floorLogSeq(r *Result) uint64 {
	if r.Header.Kind == native.SessionLiveGap {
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
	if header.Kind == native.SessionLiveGap {
		r.Gap, err = native.DecodeFanoutGap(raw.Data)
	}
	return r, err
}

func (w *Writer) write(req request, known uint64, at int64) (Result, uint64, int64, *Result) {
	r := Result{Copy: req.copy, Answer: Answer{Outcome: Unknown}, Before: known}
	var standing *Result
	subject, err := native.SessionMailboxSubject(req.copy.Session, req.copy.Context)
	if err != nil {
		r.Err = err
		return r, known, at, standing
	}
	if w.readErr != nil {
		r.Err = w.readErr
		return r, known, at, standing
	}
	if req.copy.Kind == native.SessionLiveGap {
		r.Gap, err = native.DecodeFanoutGap(req.copy.Body)
		if err != nil {
			r.Err = err
			return r, known, at, standing
		}
	}
	pattern := native.SessionMailboxPrefix + req.copy.Session + ".*"
	wait := unanswered.Wait{What: "copy"}
	if w.cfg.Noted != nil {
		wait.Note = func(n unanswered.Note) { w.cfg.Noted(req.copy.Session, n) }
	}
	defer wait.End()
	for {
		r.Before = known
		r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: known, LogID: req.message.LogID, LogSeq: req.message.Seq, ListSeq: req.copy.ListSeq, MessageID: req.copy.MessageID, Kind: req.copy.Kind, LogTime: req.message.StoredAt, Change: req.copy.Change}
		if req.copy.Kind == native.SessionLiveGap {
			r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: known, LogID: req.message.LogID, MessageID: req.copy.MessageID, Change: req.copy.Change, Kind: native.SessionLiveGap}
		}
		lines, err := r.Header.Encode()
		if err != nil {
			r.Err = err
			return r, known, at, standing
		}
		msg := &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: req.copy.Body}
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(known, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, pattern)
		sent := time.Now()
		r.At = sent.UnixNano()
		ack, err := unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*jetstream.PubAck, error) {
			return w.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
		})
		answer := classify(ack, err)
		if answer.Outcome == Stored {
			r.Answer = answer
			return r, answer.Seq, r.At, standing
		}
		silent := answer.Outcome == Unknown && unanswered.Is(err)
		if silent {
			wait.Missed(sent, err)
		}
		sent = time.Now()
		found, newest, fallback, settledErr := w.settle(msg, r.Header, pattern, req.message, known, answer, numberedRefusal(err))
		for unanswered.Is(settledErr) {
			wait.Missed(sent, settledErr)
			if r.Err = w.pause(&wait, req.copy.Session); r.Err != nil {
				return r, known, at, standing
			}
			sent = time.Now()
			found, newest, fallback, settledErr = w.settle(msg, r.Header, pattern, req.message, known, answer, numberedRefusal(err))
		}
		if settledErr != nil {
			r.Err = errors.Join(err, settledErr)
			return r, known, at, standing
		}
		if newest != nil {
			known, at = newest.Sequence, newest.Time.UnixNano()
			if answer.Outcome == Refused {
				observed, parseErr := storedResult(newest)
				if parseErr != nil {
					r.Err = parseErr
					return r, known, at, standing
				}
				if observed.Header.Kind == native.SessionLiveGap && observed.Gap.LastLostLogSeq == 0 && observed.Header.Change == req.copy.Change && observed.Header.LogID == req.message.LogID && fallback != nil {
					observed, parseErr = storedResult(fallback)
					if parseErr != nil {
						r.Err = parseErr
						return r, known, at, standing
					}
				}
				if observed.Header.Change == req.copy.Change && floorLogSeq(&observed) != 0 {
					standing = &observed
					if covered, ok := coveredResult(req, standing); ok {
						return covered, known, at, standing
					}
				}
			}
		}
		if found != nil {
			stored, parseErr := storedResult(found)
			if parseErr != nil {
				r.Err = parseErr
				return r, known, at, standing
			}
			stored.Copy = req.copy
			return stored, known, at, standing
		}
		if silent {
			if r.Err = w.pause(&wait, req.copy.Session); r.Err != nil {
				return r, known, at, standing
			}
			continue
		}
		select {
		case <-w.ctx.Done():
			r.Err = w.ctx.Err()
			return r, known, at, standing
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// pause returns once a request that got no answer may be followed by another of the same copy.
func (w *Writer) pause(wait *unanswered.Wait, session string) error {
	if err := wait.Pause(w.ctx); err != nil {
		return err
	}
	if w.cfg.Owned == nil {
		return nil
	}
	return w.cfg.Owned(session)
}

func classify(ack *jetstream.PubAck, err error) Answer {
	if err == nil && ack != nil {
		return Answer{Outcome: Stored, Seq: ack.Sequence}
	}
	var api *jetstream.APIError
	if errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		seq, _ := strconv.ParseUint(strings.TrimPrefix(api.Description, "wrong last sequence: "), 10, 64)
		return Answer{Outcome: Refused, Seq: seq}
	}
	return Answer{Outcome: Unknown}
}

func numberedRefusal(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence && strings.HasPrefix(api.Description, "wrong last sequence: ")
}

func (w *Writer) settle(msg *nats.Msg, expected native.CopyHeader, pattern string, source route.Message, known uint64, answer Answer, numbered bool) (*nats.RawStreamMsg, *nats.RawStreamMsg, *nats.RawStreamMsg, error) {
	if numbered && answer.Seq < known {
		return nil, nil, nil, fmt.Errorf("copywrite: refused number %d is below known copy %d; recovery is required", answer.Seq, known)
	}
	var newest *nats.RawStreamMsg
	var err error
	if numbered {
		if answer.Seq == 0 {
			return nil, nil, nil, nil
		}
		newest, err = w.stored(answer.Seq)
	} else {
		newest, err = unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*nats.RawStreamMsg, error) {
			return w.reads.GetLastMsg(w.cfg.Stream, pattern, nats.Context(ctx))
		})
		if errors.Is(err, nats.ErrMsgNotFound) && known == 0 {
			return nil, nil, nil, nil
		}
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("copywrite: newest copy is unreadable; recovery is required: %w", err)
	}
	if newest.Sequence < known {
		return nil, nil, nil, fmt.Errorf("copywrite: newest copy %d is below known copy %d; recovery is required", newest.Sequence, known)
	}
	prefix := strings.TrimSuffix(pattern, "*")
	var found, fallback *nats.RawStreamMsg
	for raw := newest; raw.Sequence > known; {
		if !strings.HasPrefix(raw.Subject, prefix) || strings.Contains(raw.Subject[len(prefix):], ".") {
			return nil, nil, nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			return nil, nil, nil, err
		}
		if fallback == nil && header.Kind != native.SessionLiveGap && header.Change == expected.Change && header.LogID == source.LogID {
			fallback = raw
		}
		if (raw.Subject == msg.Subject && header == expected && bytes.Equal(raw.Data, msg.Data)) || (expected.Kind != native.SessionLiveGap && header.Kind != native.SessionLiveGap && header.Change == expected.Change && header.LogID == source.LogID && header.LogSeq == source.Seq) {
			found = raw
		}
		if header.MailboxBefore == known {
			return found, newest, fallback, nil
		}
		if header.MailboxBefore < known || header.MailboxBefore >= raw.Sequence {
			return nil, nil, nil, errors.New("copywrite: mailbox chain does not reach the known copy; recovery is required")
		}
		raw, err = w.stored(header.MailboxBefore)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("copywrite: mailbox chain is unreadable; recovery is required: %w", err)
		}
	}
	return found, newest, fallback, nil
}

func (w *Writer) stored(seq uint64) (*nats.RawStreamMsg, error) {
	return unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*nats.RawStreamMsg, error) {
		return w.reads.GetMsg(w.cfg.Stream, seq, nats.Context(ctx))
	})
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
