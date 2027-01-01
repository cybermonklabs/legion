// Package copywrite writes ordered, conditional copies into session mailboxes.
package copywrite

import (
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Outcome says whether the server stored or refused a write. Its zero value says that nothing settled it.
type Outcome int

const (
	Unknown Outcome = iota
	Stored
	Refused
)

// Answer holds how a copy ended, and for Stored the sequence of the entry that stands.
type Answer struct {
	Outcome Outcome
	Seq     uint64
}

var (
	errLaterStay = errors.New("copywrite: a copy of a later stay stands in the mailbox; recovery is required")
	errHeld      = errors.New("copywrite: an earlier copy of the session did not come to stand; the session is held")
)

// Config sets the mailbox identity, brake and the limit of each request.
type Config struct {
	MailboxID      string
	QuietOpen      int
	Stream         string
	RequestTimeout time.Duration
	Owned          func(session string) error
	Noted          func(session string, note unanswered.Note)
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
	own    bool
}

type request struct {
	copy    route.Copy
	message route.Message
	done    func(Result)
}

type session struct {
	name string
	position
	queue      []request
	busy, held bool
}

type position struct {
	seq      uint64
	at       int64
	known    uint64
	unread   uint64
	looked   bool
	otherLog bool
	read     entries
}

func (p *position) overtaken(req request) bool {
	return slices.ContainsFunc(p.read, func(e Result) bool {
		return !e.own && e.Answer.Seq > p.known && e.stay() == req.stay() && (e.isGap() || e.isRemoval() && e.number() == req.message.Seq)
	})
}

// Writer serializes each session while writing independent sessions concurrently.
type Writer struct {
	js       jetstream.JetStream
	reads    nats.JetStreamContext
	leader   bus.JetStreamAPI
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
	return &Writer{
		js: js, reads: reads, readErr: err, cfg: cfg, ctx: ctx, cancel: cancel, sessions: make(map[string]*session), drained: drained,
		leader: bus.JetStreamAPI{Requests: limited{ctx: ctx, conn: js.Conn(), limit: cfg.RequestTimeout}},
	}
}

type limited struct {
	ctx   context.Context
	conn  *nats.Conn
	limit time.Duration
}

func (l limited) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	return unanswered.Ask(l.ctx, l.limit, func(ctx context.Context) (*nats.Msg, error) { return l.conn.RequestWithContext(ctx, subject, data) })
}

// Known sets what the caller knows of a session with nothing under way, and ends its hold. It reports
// false, and changes nothing, while a copy of the session has no result yet.
func (w *Writer) Known(name string, seq uint64, at int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[name]
	if s == nil {
		s = &session{name: name}
		w.sessions[name] = s
	}
	if len(s.queue) > 0 {
		return false
	}
	s.position, s.held = position{seq: seq, at: at, known: seq, unread: seq}, false
	return true
}

// Send queues a copy after this session's earlier copies; the caller retains immutable inputs. A held
// session's copy ends in its turn, unwritten.
func (w *Writer) Send(c route.Copy, m route.Message, done func(Result)) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		done(Result{Copy: c, Answer: Answer{Outcome: Unknown}, Err: errors.New("copywrite: writer is closed")})
		return
	}
	s := w.sessions[c.Session]
	if s == nil {
		s = &session{name: c.Session}
		w.sessions[c.Session] = s
	}
	if w.pending == 0 {
		w.drained = make(chan struct{})
	}
	w.pending++
	s.queue = append(s.queue, request{copy: c, message: m, done: done})
	if len(s.queue) == 1 && !s.busy {
		w.ready = append(w.ready, s)
	}
	w.startLocked()
	w.mu.Unlock()
}

func (w *Writer) startLocked() {
	kept := w.ready[:0]
	for _, s := range w.ready {
		quiet := !s.held && (s.at == 0 || time.Since(time.Unix(0, s.at)) > 2*time.Minute)
		if quiet && w.quiet >= w.cfg.QuietOpen {
			kept = append(kept, s)
			continue
		}
		s.busy = true
		if quiet {
			w.quiet++
		}
		go w.run(s, quiet)
	}
	clear(w.ready[len(kept):])
	w.ready = kept
}

func (w *Writer) run(s *session, quiet bool) {
	w.mu.Lock()
	for {
		req := s.queue[0]
		result := Result{Copy: req.copy, Err: errHeld}
		if !s.held {
			pos := s.position
			w.mu.Unlock()
			pos.read = pos.read.upTo(req)
			result, pos = w.write(req, pos)
			pos.read = pos.read.pruned()
			w.mu.Lock()
			s.position, s.held = pos, result.Answer.Outcome != Stored
		}
		s.queue[0] = request{}
		s.queue = s.queue[1:]
		if len(s.queue) == 0 {
			s.queue = nil
		}
		w.mu.Unlock()
		req.done(result)
		w.mu.Lock()
		w.pending--
		if !s.held || len(s.queue) == 0 {
			break
		}
	}
	s.busy = false
	if quiet {
		w.quiet--
	}
	if len(s.queue) > 0 {
		w.ready = append(w.ready, s)
	}
	if w.pending == 0 {
		close(w.drained)
	}
	w.startLocked()
	w.mu.Unlock()
}

type entries []Result

type stay struct {
	logID  string
	change uint64
}

func (r *Result) stay() stay { return stay{logID: r.Header.LogID, change: r.Header.Change} }

func (req request) stay() stay { return stay{logID: req.message.LogID, change: req.copy.Change} }

func (r *Result) isGap() bool { return r.Header.Kind == native.SessionLiveGap }

func (r *Result) isRemoval() bool { return r.Header.Kind == native.SessionMailCopyKindProjectRemoved }

func (r *Result) number() uint64 {
	if r.isGap() {
		return r.Gap.LastLostLogSeq
	}
	return r.Header.LogSeq
}

func (r *Result) proves(req request) bool {
	own, removal := r.Header.MessageID == req.copy.MessageID, req.copy.Kind == native.SessionMailCopyKindProjectRemoved
	switch {
	case removal && r.isRemoval() && own:
		return true
	case r.stay() != req.stay():
		return false
	case req.copy.Kind == native.SessionLiveGap:
		return r.isGap() && own
	case removal:
		return r.number() > req.message.Seq
	}
	return r.number() >= req.message.Seq
}

func (r *Result) laterStay(req request) bool {
	return r.Header.LogID == req.message.LogID && r.Header.Change > req.copy.Change
}

func (e entries) covering(req request) (Result, bool) {
	var nearest *Result
	for i := range e {
		if e[i].proves(req) && (nearest == nil || e[i].number() < nearest.number()) {
			nearest = &e[i]
		}
	}
	if nearest == nil {
		return Result{}, false
	}
	result := *nearest
	result.Copy = req.copy
	return result, true
}

func (e entries) upTo(req request) entries {
	if req.copy.Kind == native.SessionLiveGap {
		return e
	}
	return slices.DeleteFunc(e, func(r Result) bool { return r.Header.Change != req.copy.Change && !r.laterStay(req) && !r.isRemoval() })
}

func (e entries) pruned() entries {
	if len(e) == 0 {
		return nil
	}
	newest := map[stay]uint64{}
	for i := range e {
		newest[e[i].stay()] = max(newest[e[i].stay()], e[i].number())
	}
	return slices.DeleteFunc(e, func(r Result) bool { return !r.isGap() && !r.isRemoval() && r.number() < newest[r.stay()] })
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

func (w *Writer) write(req request, pos position) (Result, position) {
	r := Result{Copy: req.copy, Before: pos.seq}
	subject, err := native.SessionMailboxSubject(req.copy.Session, req.copy.Context)
	if err != nil {
		r.Err = err
		return r, pos
	}
	if w.readErr != nil {
		r.Err = w.readErr
		return r, pos
	}
	if req.copy.Kind == native.SessionLiveGap {
		r.Gap, err = native.DecodeFanoutGap(req.copy.Body)
		if err != nil {
			r.Err = err
			return r, pos
		}
	}
	wait := unanswered.Wait{What: "copy"}
	if w.cfg.Noted != nil {
		wait.Note = func(n unanswered.Note) { w.cfg.Noted(req.copy.Session, n) }
	}
	defer wait.End()
	var failed error
	for {
		if covered, ok := pos.read.covering(req); ok {
			return covered, pos
		}
		later := slices.ContainsFunc(pos.read, func(e Result) bool { return e.laterStay(req) })
		removal := req.copy.Kind == native.SessionMailCopyKindProjectRemoved
		toTheEnd := later || removal && pos.overtaken(req)
		if (removal || req.copy.Kind == native.SessionLiveGap) && pos.unread != 0 && (toTheEnd || !pos.looked) {
			read, err := answered(w, &wait, req.copy.Session, func() (entries, error) { return w.standing(req, pos.unread, toTheEnd) })
			if err != nil {
				r.Err = err
				return r, pos
			}
			pos.unread, pos.looked, pos.read = 0, true, append(pos.read, read...)
			if len(read) > 0 {
				last := read[len(read)-1]
				pos.unread, pos.looked = last.Before, !last.proves(req)
			}
			continue
		}
		if later {
			r.Err = errors.Join(w.owned(req.copy.Session), errLaterStay)
			return r, pos
		}
		if failed != nil {
			if r.Answer.Outcome, r.Err = w.again(&wait, req.copy.Session, failed); r.Err != nil {
				return r, pos
			}
		}
		r.Before = pos.seq
		r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: pos.seq, LogID: req.message.LogID, LogSeq: req.message.Seq, ListSeq: req.copy.ListSeq, MessageID: req.copy.MessageID, Kind: req.copy.Kind, LogTime: req.message.StoredAt, Change: req.copy.Change}
		if req.copy.Kind == native.SessionLiveGap {
			r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: pos.seq, LogID: req.message.LogID, MessageID: req.copy.MessageID, Change: req.copy.Change, Kind: native.SessionLiveGap}
		}
		lines, err := r.Header.Encode()
		if err != nil {
			r.Err = err
			return r, pos
		}
		msg := &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: req.copy.Body}
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(pos.seq, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, mailbox(req.copy.Session)+"*")
		sent := time.Now()
		r.At = sent.UnixNano()
		ack, err := unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*jetstream.PubAck, error) {
			return w.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
		})
		if err == nil {
			err = unanswered.Acked(ack, w.cfg.Stream, pos.seq)
		}
		if err == nil {
			r.Answer = Answer{Outcome: Stored, Seq: ack.Sequence}
			pos.seq, pos.at = ack.Sequence, r.At
			if r.isRemoval() {
				own := r
				own.Copy, own.own = route.Copy{}, true
				pos.read = append(pos.read, own)
			}
			return r, pos
		}
		if unanswered.Is(err) {
			wait.Missed(sent, err)
		}
		failed = err
		read, err := answered(w, &wait, req.copy.Session, func() (entries, error) { return w.settle(req.copy.Session, pos.seq, failed) })
		if err != nil {
			r.Err = errors.Join(failed, err)
			return r, pos
		}
		if len(read) > 0 {
			pos.seq, pos.at = read[0].Answer.Seq, read[0].At
			first := &read[len(read)-1]
			first.own = first.Before == r.Before && first.stay() == req.stay() && first.Header.MessageID == req.copy.MessageID
		}
		pos.read = append(pos.read, read...)
		pos.otherLog = pos.otherLog || slices.ContainsFunc(read, func(e Result) bool { return e.Answer.Seq > r.Before && e.Header.LogID != req.message.LogID })
		if pos.otherLog {
			if err := w.owned(req.copy.Session); err != nil {
				r.Err = errors.Join(failed, err)
				return r, pos
			}
		}
	}
}

func (w *Writer) again(wait *unanswered.Wait, session string, failed error) (Outcome, error) {
	var refusal *jetstream.APIError
	switch {
	case unanswered.Is(failed):
		return Unknown, w.pause(wait, session)
	case wrongLast(failed):
		select {
		case <-w.ctx.Done():
			return Unknown, w.ctx.Err()
		case <-time.After(10 * time.Millisecond):
			return Unknown, nil
		}
	case errors.As(failed, &refusal):
		return Refused, failed
	}
	return Unknown, failed
}

func answered(w *Writer, wait *unanswered.Wait, session string, read func() (entries, error)) (entries, error) {
	for {
		sent := time.Now()
		found, err := read()
		if !unanswered.Is(err) {
			return found, err
		}
		wait.Missed(sent, err)
		if err := w.pause(wait, session); err != nil {
			return nil, err
		}
	}
}

func (w *Writer) pause(wait *unanswered.Wait, session string) error {
	if err := wait.Pause(w.ctx); err != nil {
		return err
	}
	return w.owned(session)
}

func (w *Writer) owned(session string) error {
	if w.cfg.Owned == nil {
		return nil
	}
	return w.cfg.Owned(session)
}

func wrongLast(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

func refusedAt(err error) (uint64, bool) {
	var api *jetstream.APIError
	if !errors.As(err, &api) || api.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		return 0, false
	}
	text, numbered := strings.CutPrefix(api.Description, "wrong last sequence: ")
	seq, _ := strconv.ParseUint(text, 10, 64)
	return seq, numbered
}

func mailbox(session string) string { return native.SessionMailboxPrefix + session + "." }

func inMailbox(raw *nats.RawStreamMsg, session string) bool {
	context, ok := strings.CutPrefix(raw.Subject, mailbox(session))
	return ok && !strings.Contains(context, ".")
}

func (w *Writer) settle(session string, known uint64, failed error) (entries, error) {
	at, numbered := refusedAt(failed)
	if numbered && at < known {
		return nil, fmt.Errorf("copywrite: refused number %d is below known copy %d; recovery is required", at, known)
	}
	if numbered && at == 0 {
		return nil, bus.ExpectedEmptyRefusal(w.cfg.Stream, mailbox(session)+"*", failed)
	}
	var newest *nats.RawStreamMsg
	var err error
	if numbered {
		newest, err = w.stored(at)
	} else {
		newest, err = unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*nats.RawStreamMsg, error) {
			return w.reads.GetLastMsg(w.cfg.Stream, mailbox(session)+"*", nats.Context(ctx))
		})
		if err == nil && !inMailbox(newest, session) {
			err = fmt.Errorf("%w: the read of %s's newest entry was answered with %s", bus.ErrOtherAnswer, session, newest.Subject)
		}
		if errors.Is(err, nats.ErrMsgNotFound) && known == 0 {
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("copywrite: newest copy is unreadable; recovery is required: %w", err)
	}
	if newest.Sequence == known {
		return nil, nil
	}
	if newest.Sequence < known {
		return nil, fmt.Errorf("copywrite: newest copy %d is below known copy %d; recovery is required", newest.Sequence, known)
	}
	return w.down(session, newest, func(e *Result) (bool, error) {
		if e.Before == known {
			return false, nil
		}
		if e.Before < known {
			return false, errors.New("copywrite: mailbox chain does not reach the known copy; recovery is required")
		}
		return true, nil
	})
}

func (w *Writer) standing(req request, from uint64, toTheEnd bool) (entries, error) {
	newest, err := w.stored(from)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("copywrite: known copy is unreadable; recovery is required: %w", err)
	}
	read, err := w.down(req.copy.Session, newest, func(e *Result) (bool, error) {
		earlier := !e.isGap() && !e.isRemoval() && (e.stay() != req.stay() || e.number() < req.message.Seq)
		return e.Before != 0 && !e.proves(req) && (toTheEnd || !earlier), nil
	})
	if errors.Is(err, nats.ErrMsgNotFound) {
		err = nil
	}
	return read, err
}

func (w *Writer) down(session string, from *nats.RawStreamMsg, on func(*Result) (bool, error)) (entries, error) {
	var read entries
	for raw := from; ; {
		if !inMailbox(raw, session) {
			return nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		entry, err := storedResult(raw)
		if err != nil {
			return nil, err
		}
		read = append(read, entry)
		further, err := on(&entry)
		if err != nil || !further {
			return read, err
		}
		if entry.Before >= entry.Answer.Seq {
			return nil, errors.New("copywrite: mailbox chain does not go down; recovery is required")
		}
		raw, err = w.stored(entry.Before)
		if err != nil {
			return read, fmt.Errorf("copywrite: mailbox chain is unreadable; recovery is required: %w", err)
		}
	}
}

func (w *Writer) stored(seq uint64) (*nats.RawStreamMsg, error) {
	for again := false; ; again = true {
		found, err := unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*nats.RawStreamMsg, error) {
			return w.reads.GetMsg(w.cfg.Stream, seq, nats.Context(ctx))
		})
		if err == nil && found.Sequence != seq {
			err = fmt.Errorf("%w: the read of entry %d was answered with entry %d", bus.ErrOtherAnswer, seq, found.Sequence)
		}
		if !bus.LeaderReturnedNoMessage(err) {
			return found, err
		}
		held, stateErr := bus.HoldsSequence(w.ctx, w.leader, w.cfg.Stream, seq)
		switch {
		case stateErr != nil:
			return nil, stateErr
		case !held:
			return nil, nats.ErrMsgNotFound
		case again:
			return nil, fmt.Errorf("copywrite: the server holds entry %d and cannot read it: %w", seq, bus.ErrUnreadableSubject)
		}
	}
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
