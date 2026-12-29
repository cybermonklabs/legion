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

// Config sets the mailbox identity, brake and request deadline.
type Config struct {
	MailboxID      string
	QuietOpen      int
	Stream         string
	RequestTimeout time.Duration
}

// Result is the settled result of one queued copy.
type Result struct {
	Copy   route.Copy
	Answer Answer
	Before uint64
	// At is the writer's publish-start time, a conservative lower bound on stored time.
	At     int64
	Header native.CopyHeader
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
	standing      *Result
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

// New creates a writer; zero QuietOpen and RequestTimeout use one and five seconds.
func New(js jetstream.JetStream, cfg Config) *Writer {
	if cfg.QuietOpen <= 0 {
		cfg.QuietOpen = 1
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 5 * time.Second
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
	s.standing = nil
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
	standing := s.standing
	if covered, ok := coveredResult(req, standing); ok {
		result = covered
	} else {
		var observed *Result
		result, known, at, observed = w.write(req, seq, storedAt)
		if observed != nil {
			standing = observed
		}
	}
	w.mu.Lock()
	s.seq, s.at = known, at
	s.standing = standing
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
	if standing == nil || req.copy.Kind == native.CopyKindGap || standing.Header.LogID != req.message.LogID || standing.Header.LogSeq < req.message.Seq {
		return Result{}, false
	}
	result := *standing
	result.Copy = req.copy
	return result, true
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
	pattern := native.SessionMailboxPrefix + req.copy.Session + ".*"
	for {
		r.Before = known
		r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, Before: known, LogID: req.message.LogID, LogSeq: req.message.Seq, ListSeq: req.copy.ListSeq, MessageID: req.copy.MessageID, Kind: req.copy.Kind, LogTime: req.message.StoredAt, Change: req.copy.Change}
		if req.copy.Kind == native.CopyKindGap {
			r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, Before: known, Kind: native.CopyKindGap}
		}
		msg := &nats.Msg{Subject: subject, Header: nats.Header(r.Header.Lines()), Data: req.copy.Body}
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(known, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, pattern)
		r.At = time.Now().UnixNano()
		ctx, cancel := context.WithTimeout(w.ctx, w.cfg.RequestTimeout)
		ack, err := w.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
		cancel()
		answer := classify(ack, err)
		if answer.Outcome == Stored {
			r.Answer = answer
			return r, answer.Seq, r.At, standing
		}
		ctx, cancel = context.WithTimeout(w.ctx, w.cfg.RequestTimeout)
		found, newest, settledErr := w.settle(ctx, msg, r.Header, pattern, req.message, known, answer, numberedRefusal(err))
		cancel()
		if settledErr != nil {
			r.Err = errors.Join(err, settledErr)
			return r, known, at, standing
		}
		if newest != nil {
			known, at = newest.Sequence, newest.Time.UnixNano()
			if answer.Outcome == Refused {
				header, parseErr := native.ParseCopyHeader(newest.Header)
				if parseErr != nil {
					r.Err = parseErr
					return r, known, at, standing
				}
				if header.Kind != native.CopyKindGap {
					standing = &Result{Answer: Answer{Outcome: Stored, Seq: newest.Sequence}, Before: header.Before, At: newest.Time.UnixNano(), Header: header}
					if covered, ok := coveredResult(req, standing); ok {
						return covered, known, at, standing
					}
				}
			}
		}
		if found != nil {
			header, parseErr := native.ParseCopyHeader(found.Header)
			if parseErr != nil {
				r.Err = parseErr
				return r, known, at, standing
			}
			r.Answer, r.Before, r.At, r.Header = Answer{Outcome: Stored, Seq: found.Sequence}, header.Before, found.Time.UnixNano(), header
			return r, known, at, standing
		}
		select {
		case <-w.ctx.Done():
			r.Err = w.ctx.Err()
			return r, known, at, standing
		case <-time.After(10 * time.Millisecond):
		}
	}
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

func (w *Writer) settle(ctx context.Context, msg *nats.Msg, expected native.CopyHeader, pattern string, source route.Message, known uint64, answer Answer, numbered bool) (*nats.RawStreamMsg, *nats.RawStreamMsg, error) {
	if numbered && answer.Seq < known {
		return nil, nil, fmt.Errorf("copywrite: refused number %d is below known copy %d; recovery is required", answer.Seq, known)
	}
	var newest *nats.RawStreamMsg
	var err error
	if numbered {
		if answer.Seq == 0 {
			return nil, nil, nil
		}
		newest, err = w.reads.GetMsg(w.cfg.Stream, answer.Seq, nats.Context(ctx))
	} else {
		newest, err = w.reads.GetLastMsg(w.cfg.Stream, pattern, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) && known == 0 {
			return nil, nil, nil
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("copywrite: newest copy is unreadable; recovery is required: %w", err)
	}
	if newest.Sequence < known {
		return nil, nil, fmt.Errorf("copywrite: newest copy %d is below known copy %d; recovery is required", newest.Sequence, known)
	}
	prefix := strings.TrimSuffix(pattern, "*")
	var found *nats.RawStreamMsg
	for raw := newest; raw.Sequence > known; {
		if !strings.HasPrefix(raw.Subject, prefix) || strings.Contains(raw.Subject[len(prefix):], ".") {
			return nil, nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			return nil, nil, err
		}
		if (raw.Subject == msg.Subject && header == expected && bytes.Equal(raw.Data, msg.Data)) || (header.Kind != native.CopyKindGap && header.LogID == source.LogID && header.LogSeq == source.Seq) {
			found = raw
		}
		if header.Before == known {
			return found, newest, nil
		}
		if header.Before < known || header.Before >= raw.Sequence {
			return nil, nil, errors.New("copywrite: mailbox chain does not reach the known copy; recovery is required")
		}
		raw, err = w.reads.GetMsg(w.cfg.Stream, header.Before, nats.Context(ctx))
		if err != nil {
			return nil, nil, fmt.Errorf("copywrite: mailbox chain is unreadable; recovery is required: %w", err)
		}
	}
	return found, newest, nil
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
