// Package copywrite writes ordered, conditional copies into session mailboxes.
package copywrite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

const (
	missingTries = 20
	missingWait  = 100 * time.Millisecond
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

type damagedEntry struct{ seq uint64 }

func (e *damagedEntry) Error() string {
	return fmt.Sprintf("copywrite: entry %d stands, and nobody can read it", e.seq)
}

func (e *damagedEntry) Unwrap() error { return nats.ErrMsgNotFound }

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
	// RefusedLong is how long the server refuses one copy again and again before the log names its session: 10 seconds.
	RefusedLong time.Duration
}

// Result is the settled result of one queued copy. Damaged is the number of an entry that the session's copies
// went past although the leader, which lists it, never gave it out; only the caller can tell the session of it, so
// it comes with the first copy that stands.
type Result struct {
	Copy    route.Copy
	Answer  Answer
	Before  uint64
	At      int64
	Header  native.CopyHeader
	Gap     native.FanoutGap
	Damaged uint64
	Cause   Cause
	Err     error
	own     bool
}

type request struct {
	over    unanswered.Publisher
	copy    route.Copy
	message route.Message
	done    func(Result)
}

type session struct {
	name string
	position
	queue      []request
	busy, held bool
	writing    bool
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
	damaged        uint64
}

func knownAt(seq, condition uint64, at int64) position {
	return position{seq: seq, condition: condition, at: at, known: seq, unread: condition}
}

func (p *position) lower(seq uint64) bool { return seq < p.seq && seq != p.condition }

func (p *position) pastDamage(seq uint64) { p.damaged = max(p.damaged, seq) }

func (p *position) endsAt(err error) bool {
	if damaged := (*damagedEntry)(nil); errors.As(err, &damaged) {
		p.pastDamage(damaged.seq)
	}
	return errors.Is(err, nats.ErrMsgNotFound)
}

func (p *position) overtaken(req request) bool {
	return slices.ContainsFunc(p.read, func(e Result) bool {
		return !e.own && e.Answer.Seq > p.known && e.stay() == req.stay() && (e.isGap() || e.number() >= req.message.Seq)
	})
}

// Writer serializes each session while writing independent sessions concurrently.
type Writer struct {
	js       jetstream.JetStream
	mail     Mailboxes
	cfg      Config
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	sessions map[string]*session
	ready    []*session
	missing  sync.Map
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
	if cfg.RefusedLong <= 0 {
		cfg.RefusedLong = 10 * time.Second
	}
	if cfg.Stream == "" {
		cfg.Stream = "ENVOY_MAILBOXES"
	}
	ctx, cancel := context.WithCancel(context.Background())
	mail, err := NewMailboxes(js, cfg.Stream, cfg.RequestTimeout)
	drained := make(chan struct{})
	close(drained)
	return &Writer{js: js, mail: mail, readErr: err, cfg: cfg, ctx: ctx, cancel: cancel, sessions: make(map[string]*session), drained: drained}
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

// Missing says that the caller counts entry seq as missing, although the leader may list it: the way down a
// mailbox ends there, as it does at an entry that is gone, and no longer with RecoveryRequired.
func (w *Writer) Missing(seq uint64) { w.missing.Store(seq, true) }

func (w *Writer) at(seq uint64) (*nats.RawStreamMsg, error) {
	if _, isMissing := w.missing.Load(seq); isMissing {
		return nil, nats.ErrMsgNotFound
	}
	entry, err := w.readOut(seq)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		w.Missing(seq)
		return nil, &damagedEntry{seq: seq}
	}
	return entry, err
}

func (w *Writer) resume(name string, place func(*session)) bool {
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
	damaged := s.damaged
	place(s)
	s.held, s.damaged = false, damaged
	return true
}

// Send queues a copy after this session's earlier copies; the caller retains immutable inputs. A held
// session's copy ends in its turn, unwritten.
func (w *Writer) Send(c route.Copy, m route.Message, done func(Result)) { w.SendOver(w.js, c, m, done) }

// SendOver is Send for a copy that is written over this handle and not over the writer's own. The mailbox is read over
// the writer's own in any case.
func (w *Writer) SendOver(over unanswered.Publisher, c route.Copy, m route.Message, done func(Result)) {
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
	if w.pending == 0 {
		w.drained = make(chan struct{})
	}
	w.pending++
	s.queue = append(s.queue, request{over: over, copy: c, message: m, done: done})
	if len(s.queue) == 1 && !s.busy {
		w.ready = append(w.ready, s)
	}
	w.startLocked()
	w.mu.Unlock()
}

// TakeBack ends each waiting copy of a session once, with NotSent and on the caller's goroutine.
// It leaves the copy being written, and the session's hold, as they are.
func (w *Writer) TakeBack(name string) {
	var taken []request
	w.mu.Lock()
	if s := w.sessions[name]; s != nil {
		waiting := 0
		if s.writing {
			waiting = 1
		}
		taken = slices.Clone(s.queue[waiting:])
		s.queue = slices.Delete(s.queue, waiting, len(s.queue))
		w.ready = slices.DeleteFunc(w.ready, func(waiting *session) bool { return waiting == s })
	}
	w.mu.Unlock()
	if len(taken) == 0 {
		return
	}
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
	for len(s.queue) > 0 {
		req := s.queue[0]
		result := Result{Copy: req.copy, Cause: SessionHeld, Err: errHeld}
		if !s.held {
			pos := s.position
			s.writing = true
			w.mu.Unlock()
			pos.read = pos.read.upTo(req)
			result, pos = w.write(req, pos)
			if result.Answer.Outcome == Stored {
				result.Damaged, pos.damaged = pos.damaged, 0
			}
			pos.read = pos.read.pruned(req)
			w.mu.Lock()
			s.writing = false
			s.position, s.held = pos, result.Answer.Outcome != Stored
			s.mayLand = result.Answer.Outcome == Refused || result.Cause == NoAnswer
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
		if w.pending == 0 {
			close(w.drained)
		}
		if !s.held {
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

func (r *Result) reaches(m route.Message) bool {
	return r.number() >= m.Seq && (!r.isGap() || m.StoredAt <= r.At)
}

func (r *Result) proves(req request) bool {
	own := r.Header.MessageID == req.copy.MessageID
	switch {
	case req.isRemoval():
		return r.isRemoval() && own
	case r.isGap():
		return r.stay() == req.stay() && (own || req.isMessage() && r.reaches(req.message))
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
		if e[i].stay() == req.stay() && e[i].reaches(req.message) && (highest == nil || e[i].number() > highest.number()) {
			highest = &e[i]
		}
	}
	if highest == nil {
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
	if !req.isMessage() {
		return e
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

// Floor is the entry of a session's mailbox up to newest that the session's log number comes from. A word can
// be written late, and a gap can name no number, so below either the number is the highest one down to the next
// message or numbered gap of the same stay and log. It follows Envoy-Mailbox-Before through get, which gives
// nats.ErrMsgNotFound for an entry that does not stand; the mailbox ends there. An entry that cannot be read, or
// that names none of its own mailbox below it, is an error: what lies under it is not known. The entry is nil
// where nothing gives a number.
func Floor(newest *nats.RawStreamMsg, get func(seq uint64) (*nats.RawStreamMsg, error)) (floor *Result, err error) {
	entry, err := storedResult(newest)
	if err != nil {
		return nil, err
	}
	session, of := newest.Subject[:strings.LastIndex(newest.Subject, ".")+1], entry.stay()
	for {
		if entry.stay() == of {
			if entry.number() != 0 && (floor == nil || entry.number() > floor.number()) {
				highest := entry
				floor = &highest
			}
			if entry.number() != 0 && !entry.isRemoval() {
				return floor, nil
			}
		}
		if entry.Before == 0 || entry.Header.LogID == of.logID && entry.Header.Change < of.change {
			return floor, nil
		}
		if entry.Before >= entry.Answer.Seq {
			return nil, errors.New("copywrite: mailbox chain does not go down; recovery is required")
		}
		raw, err := get(entry.Before)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return floor, nil
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(raw.Subject, session) {
			return nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		if entry, err = storedResult(raw); err != nil {
			return nil, err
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
	began, told := time.Now(), false
	var failed error
	for {
		if covered, ok := pos.read.covering(req); ok {
			return covered, pos
		}
		later := slices.ContainsFunc(pos.read, func(e Result) bool { return e.laterStay(req) })
		toTheEnd := later || req.isRemoval() && pos.overtaken(req)
		if !req.isMessage() && pos.unread != 0 && (toTheEnd || !pos.looked) {
			read, cause, err := answered(w, &wait, req.copy.Session, func() (entries, error) { return w.standing(req, &pos, toTheEnd) })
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
		r.Header = native.CopyHeader{MailboxID: w.cfg.MailboxID, MailboxBefore: pos.seq, LogID: req.message.LogID, LogSeq: req.message.Seq, ListSeq: req.copy.ListSeq, MessageID: req.copy.MessageID, Kind: req.copy.Kind, LogTime: req.message.StoredAt, Change: req.copy.Change, FirstSubject: req.copy.FirstSubject}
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
		ack, err := unanswered.Write(w.ctx, req.over, msg, w.cfg.Stream, pos.seq, w.cfg.RequestTimeout)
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
		if !told && wrongLast(err) && time.Since(began) >= w.cfg.RefusedLong {
			told = true
			slog.WarnContext(w.ctx, "fanout: the mailboxes' server refuses a session's next copy again and again", "session", req.copy.Session, "copy", pos.seq, "log_seq", req.message.Seq, "error", err)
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
			pos.pastDamage(read[0].Damaged)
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
	case errors.As(err, &lower), errors.Is(err, errAboveEnd):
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
		newest, err = w.readOut(at)
		if errors.Is(err, bus.ErrUnreadableSubject) {
			return entries{{Answer: Answer{Outcome: Stored, Seq: at}, Before: pos.seq, At: time.Now().UnixNano(), Damaged: at}}, nil
		}
	} else {
		newest, err = w.mail.Newest(w.ctx, session)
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

// readOut reads an entry that the mailboxes' leader lists. It can be one that the leader cannot give out: it counts
// as missing once that leader has said so in twenty tries, and the session's copies go on past it.
func (w *Writer) readOut(seq uint64) (*nats.RawStreamMsg, error) {
	for try := 1; ; try++ {
		entry, err := w.mail.At(w.ctx, seq)
		if try == missingTries || !errors.Is(err, bus.ErrUnreadableSubject) {
			return entry, err
		}
		select {
		case <-w.ctx.Done():
			return nil, w.ctx.Err()
		case <-time.After(missingWait):
		}
	}
}

func (w *Writer) standing(req request, pos *position, toTheEnd bool) (entries, error) {
	newest, err := w.at(pos.unread)
	if pos.endsAt(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("copywrite: known copy is unreadable; recovery is required: %w", err)
	}
	read, err := w.down(req.copy.Session, newest, func(e *Result) (bool, error) {
		comparable := !req.isRemoval() || e.Header.LogID == req.message.LogID
		earlier := e.isMessage() && comparable && (e.stay() != req.stay() || e.number() < req.message.Seq)
		return e.Before != 0 && !e.proves(req) && (toTheEnd || !earlier), nil
	})
	if pos.endsAt(err) {
		err = nil
	}
	return read, err
}

func (w *Writer) parsed(raw *nats.RawStreamMsg) (Result, error) {
	entry, err := storedResult(raw)
	if err != nil {
		w.Missing(raw.Sequence)
		err = fmt.Errorf("%w: %w", &damagedEntry{seq: raw.Sequence}, err)
	}
	return entry, err
}

func (w *Writer) down(session string, from *nats.RawStreamMsg, on func(*Result) (bool, error)) (entries, error) {
	var read entries
	for raw := from; ; {
		if !inMailbox(raw, session) {
			return nil, errors.New("copywrite: mailbox chain reached another session; recovery is required")
		}
		entry, err := w.parsed(raw)
		if err != nil {
			return read, err
		}
		read = append(read, entry)
		further, err := on(&entry)
		if err != nil || !further {
			return read, err
		}
		if entry.Before >= entry.Answer.Seq {
			return nil, errors.New("copywrite: mailbox chain does not go down; recovery is required")
		}
		raw, err = w.at(entry.Before)
		if err != nil {
			return read, fmt.Errorf("copywrite: mailbox chain is unreadable; recovery is required: %w", err)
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

// SetQuietOpen changes how many copies may be open at once for sessions that had none for a while.
func (w *Writer) SetQuietOpen(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cfg.QuietOpen = max(n, 1)
	w.startLocked()
}
