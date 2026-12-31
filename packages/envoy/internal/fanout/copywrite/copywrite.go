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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome says whether the server stored or refused a copy, or never got it. Its zero value says that nothing
// settled it. HeldBack is a message that stands under no log although a later number of its stay does.
type Outcome int

const (
	Unknown Outcome = iota
	Stored
	Refused
	NotSent
	HeldBack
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
	SessionHeld
)

const (
	codeAccountFull jetstream.ErrorCode = 10002
	codeStoreFailed jetstream.ErrorCode = 10077
)

// Answer holds how a copy ended, and a sequence: for Stored that of the entry that stands, for HeldBack that of
// the entry with the highest number, and for LowerNumber the one that the session has in the stream now.
type Answer struct {
	Outcome Outcome
	Seq     uint64
}

var (
	errLaterStay = errors.New("copywrite: a copy of a later stay stands in the mailbox; recovery is required")
	errHeld      = errors.New("copywrite: an earlier copy of the session did not come to stand; the session is held")
)

type lowerNumber struct{ seq, before uint64 }

func (e *lowerNumber) Error() string {
	return fmt.Sprintf("copywrite: the session's newest number is %d, below its own copy %d", e.seq, e.before)
}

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
	Cause  Cause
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
	mayLand    bool
}

type position struct {
	seq, condition uint64
	at             int64
	known          uint64
	unread         uint64
	looked         bool
	otherLog       bool
	read           entries
}

func knownAt(seq, condition uint64, at int64) position {
	return position{seq: seq, condition: condition, at: at, known: seq, unread: condition}
}

func (p *position) lower(seq uint64) bool { return seq < p.seq && seq != p.condition }

func (p *position) overtaken(req request) bool {
	return slices.ContainsFunc(p.read, func(e Result) bool {
		return !e.own && e.Answer.Seq > p.known && e.stay() == req.stay() && (e.isGap() || e.number() >= req.message.Seq)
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
// false, and changes nothing, while a copy of the session has no result yet. While an earlier publish may
// still land, the next write keeps the lower number as its condition, so that the server's refusal finds
// that copy. The number that the session already has leaves Recover's condition as it is.
func (w *Writer) Known(name string, seq uint64, at int64) bool {
	return w.resume(name, func(s *session) {
		if s.mayLand {
			seq = min(seq, s.seq)
		}
		condition := seq
		if seq == s.seq {
			condition = s.condition
		}
		s.position = knownAt(seq, condition, at)
	})
}

// Recover is Known with two numbers: the next copy names before, the session's own copy, as the one
// before it, and is written on condition: a lower number where that copy has ended, else before.
func (w *Writer) Recover(name string, before uint64, at int64, condition uint64) bool {
	return w.resume(name, func(s *session) { s.position = knownAt(before, condition, at) })
}

func (w *Writer) resume(name string, place func(*session)) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.sessions[name]
	if s == nil {
		s = &session{name: name}
		w.sessions[name] = s
	}
	if len(s.queue) > 0 || s.busy && !s.held {
		return false
	}
	place(s)
	s.held = false
	return true
}

// Send queues a copy after this session's earlier copies; the caller retains immutable inputs. A held
// session's copy ends at once, unwritten.
func (w *Writer) Send(c route.Copy, m route.Message, done func(Result)) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		done(Result{Copy: c, Answer: Answer{Outcome: NotSent}, Err: errors.New("copywrite: writer is closed")})
		return
	}
	s := w.sessions[c.Session]
	if s == nil {
		s = &session{name: c.Session}
		w.sessions[c.Session] = s
	}
	if s.held && !s.busy {
		w.mu.Unlock()
		done(Result{Copy: c, Cause: SessionHeld, Err: errHeld})
		return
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
		go w.run(s, quiet, s.next(), s.position)
	}
	clear(w.ready[len(kept):])
	w.ready = kept
}

func (s *session) next() request {
	req := s.queue[0]
	s.queue[0] = request{}
	s.queue = s.queue[1:]
	if len(s.queue) == 0 {
		s.queue = nil
	}
	return req
}

func (w *Writer) run(s *session, quiet bool, req request, pos position) {
	pos.read = pos.read.upTo(req)
	result, pos := w.write(req, pos)
	pos.read = pos.read.pruned(req)
	w.mu.Lock()
	s.position, s.held = pos, result.Answer.Outcome != Stored
	s.mayLand = result.Answer.Outcome == Refused || result.Cause == NoAnswer
	for {
		w.mu.Unlock()
		req.done(result)
		w.mu.Lock()
		w.pending--
		if !s.held || len(s.queue) == 0 {
			break
		}
		req = s.next()
		result = Result{Copy: req.copy, Cause: SessionHeld, Err: errHeld}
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

func (req request) isRemoval() bool {
	return req.copy.Kind == native.SessionMailCopyKindProjectRemoved
}

func (req request) isMessage() bool {
	return req.copy.Kind != native.SessionLiveGap && !req.isRemoval()
}

func (r *Result) isGap() bool { return r.Header.Kind == native.SessionLiveGap }

func (r *Result) isRemoval() bool { return r.Header.Kind == native.SessionMailCopyKindProjectRemoved }

func (r *Result) isMessage() bool { return !r.isGap() && !r.isRemoval() }

func (r *Result) number() uint64 {
	if r.isGap() {
		return r.Gap.LastLostLogSeq
	}
	return r.Header.LogSeq
}

func (r *Result) proves(req request) bool {
	own := r.Header.MessageID == req.copy.MessageID
	switch {
	case req.isRemoval():
		return r.isRemoval() && own
	case r.isGap():
		return r.stay() == req.stay() && (own || req.isMessage() && r.number() >= req.message.Seq)
	}
	return own && r.number() == req.message.Seq && r.Header.Change == req.copy.Change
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

func (e entries) floor(req request) (Result, bool) {
	var highest *Result
	for i := range e {
		if e[i].stay() == req.stay() && (highest == nil || e[i].number() > highest.number()) {
			highest = &e[i]
		}
	}
	if highest == nil || highest.number() < req.message.Seq {
		return Result{}, false
	}
	result := *highest
	result.Copy, result.Answer.Outcome = req.copy, HeldBack
	return result, true
}

func (e entries) upTo(req request) entries {
	if req.copy.Kind == native.SessionLiveGap {
		return e
	}
	return slices.DeleteFunc(e, func(r Result) bool { return r.Header.Change < req.copy.Change && !r.isRemoval() })
}

func (e entries) pruned(req request) entries {
	if len(e) == 0 {
		return nil
	}
	settled := func(r *Result) bool {
		return r.isMessage() && r.stay() == req.stay() && r.number() <= req.message.Seq
	}
	var newest uint64
	for i := range e {
		if settled(&e[i]) {
			newest = max(newest, e[i].number())
		}
	}
	return slices.DeleteFunc(e, func(r Result) bool { return settled(&r) && r.number() < newest })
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

// Floor is what a session's mailbox holds up to newest: the entry that its log number comes from, and the gaps
// that stand above that one. A word can be written late, and a gap can name no number, so below either the
// number is the highest one down to the next message or numbered gap of the same stay and log. It follows
// Envoy-Mailbox-Before through get, which gives nats.ErrMsgNotFound for an entry that does not stand. The entry
// is nil where nothing gives a number.
func Floor(newest *nats.RawStreamMsg, get func(seq uint64) (*nats.RawStreamMsg, error)) (floor *Result, gaps []Result, err error) {
	entry, err := storedResult(newest)
	if err != nil {
		return nil, nil, err
	}
	session, of := newest.Subject[:strings.LastIndex(newest.Subject, ".")+1], entry.stay()
	for {
		if entry.stay() == of {
			if entry.number() != 0 && (floor == nil || entry.number() > floor.number()) {
				highest := entry
				floor = &highest
			}
			if entry.number() != 0 && !entry.isRemoval() {
				return floor, gaps, nil
			}
			if entry.isGap() {
				gaps = append(gaps, entry)
			}
		}
		if entry.Before == 0 || entry.Before >= entry.Answer.Seq || entry.Header.LogID == of.logID && entry.Header.Change < of.change {
			return floor, gaps, nil
		}
		raw, err := get(entry.Before)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return floor, gaps, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if entry, err = storedResult(raw); err != nil || !strings.HasPrefix(raw.Subject, session) {
			return floor, gaps, nil
		}
	}
}

func (w *Writer) write(req request, pos position) (Result, position) {
	r := Result{Copy: req.copy, Before: pos.seq}
	subject, err := native.SessionMailboxSubject(req.copy.Session, req.copy.Context)
	if err != nil {
		r.Cause, r.Err = InvalidCopy, err
		return r, pos
	}
	if w.readErr != nil {
		r.Cause, r.Err = NoAnswer, w.readErr
		return r, pos
	}
	if req.copy.Kind == native.SessionLiveGap {
		r.Gap, err = native.DecodeFanoutGap(req.copy.Body)
		if err != nil {
			r.Cause, r.Err = InvalidCopy, err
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
		toTheEnd := later || req.isRemoval() && pos.overtaken(req)
		if !req.isMessage() && pos.unread != 0 && (toTheEnd || !pos.looked) {
			read, cause, err := answered(w, &wait, req.copy.Session, func() (entries, error) { return w.standing(req, pos.unread, toTheEnd) })
			if err != nil {
				r.Cause, r.Err = cause, err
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
			r.Cause, r.Err = RecoveryRequired, errors.Join(w.owned(req.copy.Session), errLaterStay)
			return r, pos
		}
		if held, ok := pos.read.floor(req); ok && req.isMessage() {
			return held, pos
		}
		if failed != nil {
			if outcome, cause, err := w.again(&wait, req.copy.Session, failed); err != nil {
				r.Answer.Outcome, r.Cause, r.Err = outcome, cause, err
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
			r.Cause, r.Err = InvalidCopy, err
			return r, pos
		}
		msg := &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: req.copy.Body}
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(pos.condition, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, mailbox(req.copy.Session)+"*")
		sent := time.Now()
		r.At = sent.UnixNano()
		ack, err := unanswered.Ask(w.ctx, w.cfg.RequestTimeout, func(ctx context.Context) (*jetstream.PubAck, error) {
			return w.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
		})
		if answer := classify(ack, err); answer.Outcome == Stored {
			r.Answer = answer
			pos.seq, pos.condition, pos.at = ack.Sequence, ack.Sequence, r.At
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
		read, cause, err := answered(w, &wait, req.copy.Session, func() (entries, error) { return w.settle(req.copy.Session, &pos, failed) })
		if err != nil {
			var lower *lowerNumber
			if errors.As(err, &lower) {
				r.Answer.Seq = lower.seq
			}
			r.Cause, r.Err = cause, errors.Join(failed, err)
			return r, pos
		}
		if len(read) > 0 {
			if read[0].Answer.Seq >= pos.seq {
				pos.seq, pos.condition, pos.at = read[0].Answer.Seq, read[0].Answer.Seq, read[0].At
			}
			first := &read[len(read)-1]
			first.own = first.Before == r.Before && first.stay() == req.stay() && first.Header.MessageID == req.copy.MessageID
		}
		pos.read = append(pos.read, read...)
		pos.otherLog = pos.otherLog || slices.ContainsFunc(read, func(e Result) bool { return e.Answer.Seq > r.Before && e.Header.LogID != req.message.LogID })
		if pos.otherLog {
			if err := w.owned(req.copy.Session); err != nil {
				r.Cause, r.Err = NoAnswer, errors.Join(failed, err)
				return r, pos
			}
		}
	}
}

func (w *Writer) again(wait *unanswered.Wait, session string, failed error) (Outcome, Cause, error) {
	switch {
	case unanswered.Is(failed):
		return Unknown, NoAnswer, w.pause(wait, session)
	case wrongLast(failed):
		select {
		case <-w.ctx.Done():
			return Unknown, NoAnswer, w.ctx.Err()
		case <-time.After(10 * time.Millisecond):
			return Unknown, NoAnswer, nil
		}
	}
	return classify(nil, failed).Outcome, refusalCause(failed), failed
}

func answered(w *Writer, wait *unanswered.Wait, session string, read func() (entries, error)) (entries, Cause, error) {
	for {
		sent := time.Now()
		found, err := read()
		if !unanswered.Is(err) {
			return found, w.readCause(err), err
		}
		wait.Missed(sent, err)
		if err := w.pause(wait, session); err != nil {
			return nil, NoAnswer, err
		}
	}
}

func (w *Writer) readCause(err error) Cause {
	var lower *lowerNumber
	switch {
	case err == nil:
		return NoCause
	case errors.As(err, &lower):
		return LowerNumber
	case w.ctx.Err() != nil || errors.Is(err, nats.ErrConnectionClosed):
		return NoAnswer
	}
	return RecoveryRequired
}

func classify(ack *jetstream.PubAck, err error) Answer {
	if err == nil && ack != nil {
		return Answer{Outcome: Stored, Seq: ack.Sequence}
	}
	var api *jetstream.APIError
	if unanswered.Is(err) || !errors.As(err, &api) {
		return Answer{Outcome: Unknown}
	}
	seq, _ := refusedAt(err)
	return Answer{Outcome: Refused, Seq: seq}
}

func refusalCause(err error) Cause {
	var api *jetstream.APIError
	if unanswered.Is(err) || wrongLast(err) || !errors.As(err, &api) {
		return NoAnswer
	}
	switch api.ErrorCode {
	case codeAccountFull:
		return StoreFull
	case codeStoreFailed:
		if api.Description == "maximum bytes exceeded" || api.Description == "maximum messages exceeded" {
			return StoreFull
		}
	}
	return OtherRefusal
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

func (w *Writer) settle(session string, pos *position, failed error) (entries, error) {
	at, numbered := refusedAt(failed)
	if numbered && pos.lower(at) {
		return nil, &lowerNumber{seq: at, before: pos.seq}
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
		if errors.Is(err, nats.ErrMsgNotFound) {
			if pos.lower(0) {
				return nil, &lowerNumber{before: pos.seq}
			}
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("copywrite: newest copy is unreadable; recovery is required: %w", err)
	}
	if newest.Sequence == pos.condition {
		return nil, nil
	}
	if pos.lower(newest.Sequence) {
		return nil, &lowerNumber{seq: newest.Sequence, before: pos.seq}
	}
	return w.down(session, newest, func(e *Result) (bool, error) {
		if e.Answer.Seq == pos.seq || e.Before == pos.seq || e.Before == pos.condition {
			return false, nil
		}
		if pos.lower(e.Before) {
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
		earlier := e.isMessage() && (e.stay() != req.stay() || e.number() < req.message.Seq)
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
		if context, ok := strings.CutPrefix(raw.Subject, mailbox(session)); !ok || strings.Contains(context, ".") {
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
		if !errors.Is(err, nats.ErrMsgNotFound) {
			return found, err
		}
		held, stateErr := bus.HoldsSequence(w.ctx, w.leader, w.cfg.Stream, seq)
		switch {
		case stateErr != nil:
			return nil, stateErr
		case !held:
			return nil, err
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
