package nativeclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func newRequestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

type unfit struct {
	field string
	bytes int
}

func (u *unfit) Error() string {
	return fmt.Sprintf("the presence's %s, of %d bytes, does not fit", u.field, u.bytes)
}

func (s *Session) heartbeat(end bool) (id string, body []byte, was mailBeat, err error) {
	request := native.HeartbeatRequest{RequestID: newRequestID()}
	if end {
		request.End = s.cfg.ClientInstanceID
	} else {
		presence, bad := s.presence()
		if bad != nil {
			return "", nil, mailBeat{}, bad
		}
		request.Presence = &presence
		if s.mail != nil {
			s.shows(&presence)
			request.Mail, was = s.mail.beat()
		}
	}
	body, err = native.EncodeHeartbeatRequest(request)
	return request.RequestID, body, was, err
}

func (s *Session) shows(p *native.Presence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastShown = p
}

func (s *Session) shownPresence() *native.Presence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastShown
}

func (s *Session) presence() (native.Presence, *unfit) {
	var p native.Presence
	s.callsHost("Presence", func() { p = s.cfg.Presence() })
	p.SessionID, p.ClientInstanceID = s.cfg.Session, s.cfg.ClientInstanceID
	given := p.Title
	p.Title = fittingTitle(given)
	s.repaired("title", &unfit{"title", len(given)}, p.Title != given)
	bad := misfit(p)
	noPlace := bad != nil && strings.HasPrefix(bad.field, placeField)
	s.repaired(placeField, bad, noPlace)
	if noPlace {
		p.TmuxPlace, bad = nil, nil
	}
	return p, bad
}

func (s *Session) repaired(part string, bad *unfit, now bool) {
	s.mu.Lock()
	first := now && !s.repairs[part]
	s.repairs[part] = now
	s.mu.Unlock()
	if first {
		s.log.Warn("a field of the session's presence does not fit, so it goes out changed or not at all", "field", bad.field, "bytes", bad.bytes)
	}
}

func fittingTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, title)
	if len(title) <= native.PresenceTitleMaxBytes {
		return title
	}
	end := native.PresenceTitleMaxBytes
	for !utf8.RuneStart(title[end]) {
		end--
	}
	return title[:end]
}

const placeField = "tmux_place"

func misfit(p native.Presence) *unfit {
	grown := native.Presence{SessionID: p.SessionID, ClientInstanceID: p.ClientInstanceID}
	fits := func() bool {
		_, err := native.EncodePresence(grown)
		return err == nil
	}
	type text struct {
		field, value string
		in           *string
	}
	first := func(texts ...text) *unfit {
		for _, t := range texts {
			if *t.in = t.value; !fits() {
				return &unfit{t.field, len(t.value)}
			}
		}
		return nil
	}
	if bad := first(
		text{"plugin", p.Plugin, &grown.Plugin},
		text{"plugin_version", p.PluginVersion, &grown.PluginVersion},
		text{"machine_id", p.MachineID, &grown.MachineID},
		text{"host", p.Host, &grown.Host},
		text{"machine_label", p.MachineLabel, &grown.MachineLabel},
		text{"dir", p.Dir, &grown.Dir},
		text{"title", p.Title, &grown.Title},
	); bad != nil {
		return bad
	}
	if grown.Capabilities = p.Capabilities; !fits() {
		return &unfit{"capabilities", len(strings.Join(p.Capabilities, ""))}
	}
	if p.TmuxPlace == nil {
		return nil
	}
	const some = "x"
	place := &native.TmuxPlace{Socket: some, ServerPID: some, SessionName: some, WindowID: some, PaneID: some}
	grown.TmuxPlace = place
	if bad := first(
		text{placeField + ".socket", p.TmuxPlace.Socket, &place.Socket},
		text{placeField + ".server_pid", p.TmuxPlace.ServerPID, &place.ServerPID},
		text{placeField + ".session_name", p.TmuxPlace.SessionName, &place.SessionName},
		text{placeField + ".window_id", p.TmuxPlace.WindowID, &place.WindowID},
		text{placeField + ".window_name", p.TmuxPlace.WindowName, &place.WindowName},
		text{placeField + ".pane_id", p.TmuxPlace.PaneID, &place.PaneID},
		text{placeField + ".layout", p.TmuxPlace.Layout, &place.Layout},
	); bad != nil {
		return bad
	}
	if grown = p; !fits() {
		return &unfit{placeField, 0}
	}
	return nil
}

func (l *link) heartbeat(id string, body []byte, end bool) (Pending, error) {
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, err
	}
	l.s.sending.Lock()
	defer l.s.sending.Unlock()
	l.s.mu.Lock()
	over := !end && (l.s.leaving || l.change != l.s.changes)
	if end {
		l.s.openAtEnd = l.s.openBeat
	}
	l.s.mu.Unlock()
	if over {
		return nil, errOver
	}
	pending, err := l.conn.Send(subject, nil, body, id)
	if err == nil {
		l.s.mu.Lock()
		l.s.shown = true
		if end {
			l.s.saidEnd = true
		} else {
			l.s.openBeat = make(chan struct{})
		}
		l.s.mu.Unlock()
	}
	return pending, err
}

func beaten(ctx context.Context, pending Pending, id string) (answer native.HeartbeatAnswer, unanswered bool) {
	raw, err := pending.Answer(ctx)
	if err != nil {
		return native.HeartbeatAnswer{}, true
	}
	answer, err = native.DecodeHeartbeatAnswer(raw)
	if err != nil || answer.RequestID != id {
		return native.HeartbeatAnswer{}, true
	}
	return answer, answer.Refusal != nil && answer.Refusal.Code == native.HeartbeatRefusalUnavailable
}

func (s *Session) beat(ctx context.Context, l *link, sent chan<- struct{}) {
	tries, regular := 0, time.Time{}
	for ctx.Err() == nil {
		at := s.clock.Now()
		if !at.Before(regular) {
			regular = at.Add(s.times.Heartbeat)
			if s.mail != nil {
				s.mail.beatGoes()
			}
		}
		var pending Pending
		id, body, was, err := s.heartbeat(false)
		if err == nil {
			pending, err = l.heartbeat(id, body, false)
		}
		if errors.Is(err, errOver) {
			break
		}
		if sent != nil {
			close(sent)
			sent = nil
		}
		var bad *unfit
		if errors.As(err, &bad) {
			s.refused(bad.field, "a field of the session's presence does not fit, so the session is not present", "field", bad.field, "bytes", bad.bytes)
			_ = s.clock.Sleep(ctx, s.times.Heartbeat)
			continue
		}
		if err != nil {
			l.warnOnce("the session's heartbeat cannot go out", err)
		}
		again := err != nil
		var answer native.HeartbeatAnswer
		if err == nil {
			try, cancel := s.clock.WithTimeout(ctx, s.times.HeartbeatAnswer)
			answer, again = beaten(try, pending, id)
			cancel()
			s.mu.Lock()
			close(s.openBeat)
			s.openBeat = nil
			s.mu.Unlock()
		}
		if again {
			s.unheard(at)
		}
		if ctx.Err() != nil {
			break
		}
		if again {
			pause := s.quickWait(tries)
			if r := answer.Refusal; r != nil {
				pause = max(pause, min(waitOf(r.RetryAfterMs).wait, s.times.HeartbeatMost))
			}
			tries++
			_ = s.clock.Sleep(ctx, pause)
			continue
		}
		s.unheard(time.Time{})
		tries = 0
		if r := answer.Refusal; r != nil {
			s.refused(string(r.Code), "the read service refuses the session's heartbeat", "reason", r.Code)
		} else {
			s.refused("", "")
		}
		next := at.Add(s.times.Heartbeat)
		if s.mail != nil && answer.Refusal == nil {
			s.mail.beaten(l, at, was, answer.Mail)
			if mail := answer.Mail; mail != nil && mail.State == native.HeartbeatMailStateUnknown {
				again := s.clock.Now().Add(max(s.times.PauseLeast, namedWait(waitOf(mail.RetryAfterMs).wait, s.spread)))
				if again.Before(next) {
					next = again
				}
			}
		}
		_ = s.clock.Sleep(ctx, next.Sub(s.clock.Now()))
	}
	if sent != nil {
		close(sent)
	}
}

func (s *Session) unheard(at time.Time) {
	s.mu.Lock()
	if at.IsZero() || s.silentSince.IsZero() {
		s.silentSince = at
	}
	s.mu.Unlock()
	select {
	case s.beaten <- struct{}{}:
	default:
	}
}

func (s *Session) watchHeartbeat() {
	var told time.Time
	for s.ctx.Err() == nil {
		s.mu.Lock()
		since := s.silentSince
		s.mu.Unlock()
		var over <-chan time.Time
		var timer clock.Timer
		switch due := since.Add(s.times.Still); {
		case !told.IsZero() && !since.Equal(told):
			told = time.Time{}
			s.log.Info("the session's heartbeat is answered again")
			s.tell(Word{Kind: WordMoves})
			continue
		case since.IsZero() || !told.IsZero():
		case !s.clock.Now().Before(due):
			told = since
			s.log.Error("the session's heartbeat has no answer", "since", since)
			s.tell(Word{Kind: WordStill, Since: since})
			continue
		default:
			timer = s.clock.NewTimerAt(due)
			over = timer.C()
		}
		select {
		case <-s.beaten:
		case <-over:
		case <-s.ctx.Done():
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (s *Session) refused(why, line string, args ...any) {
	s.mu.Lock()
	before := s.beatRefused
	s.beatRefused = why
	s.mu.Unlock()
	if why != "" && why != before {
		s.log.Error(line, args...)
		s.tell(Word{Kind: WordHeartbeatRefused, Reason: why})
	}
}

func (s *Session) tick(ctx context.Context) {
	for s.clock.Sleep(ctx, s.times.Heartbeat) == nil {
		for _, h := range s.holders() {
			h.post(h.beat)
		}
	}
}

type goodbye struct {
	refused bool
	open    <-chan struct{}
}

const endPauseLeast = 250 * time.Millisecond

func endPause(left time.Duration) time.Duration {
	return min(endPauseMost, max(endPauseLeast, left/4))
}

func (s *Session) farewell(ctx context.Context, share, pause time.Duration) {
	s.mu.Lock()
	if by := s.clock.Now().Add(share); by.Before(s.endsBy) {
		s.endsBy = by
	}
	s.mu.Unlock()
	var tries sync.WaitGroup
	defer tries.Wait()
	bound, cancel := context.WithCancel(ctx)
	defer cancel()
	tries.Go(func() {
		s.within(bound, &s.endsBy, nil)
		cancel()
	})
	answers := make(chan goodbye)
	var newest <-chan struct{}
	for {
		s.mu.Lock()
		l, shown, saidEnd := s.link, s.shown, s.saidEnd
		s.mu.Unlock()
		if !shown {
			return
		}
		isOut := false
		if l != nil {
			var open <-chan struct{}
			if open, isOut = l.sayGoodbye(bound, &tries, answers); isOut {
				newest = open
			}
		}
		var linked <-chan struct{}
		if !isOut && saidEnd {
			linked = s.linked
		}
		next, least := s.clock.NewTimer(pause), s.clock.NewTimer(endPauseLeast)
		over := hearsGoodbye(bound, answers, newest, next.C(), least.C(), linked)
		next.Stop()
		least.Stop()
		if over {
			return
		}
	}
}

func hearsGoodbye(bound context.Context, answers <-chan goodbye, newest <-chan struct{}, again, least <-chan time.Time, linked <-chan struct{}) (over bool) {
	var open <-chan struct{}
	for {
		select {
		case a := <-answers:
			switch {
			case a.refused || a.open == nil:
				return true
			case a.open == newest:
				again, linked, open = nil, nil, a.open
			}
		case <-open:
			again, open = least, nil
		case <-again:
			return false
		case <-linked:
			return false
		case <-bound.Done():
			return true
		}
	}
}

func (l *link) sayGoodbye(ctx context.Context, tries *sync.WaitGroup, answers chan<- goodbye) (open <-chan struct{}, isOut bool) {
	id, body, _, err := l.s.heartbeat(true)
	if err != nil {
		return nil, false
	}
	pending, err := l.heartbeat(id, body, true)
	if err != nil {
		return nil, false
	}
	l.s.mu.Lock()
	said := goodbye{open: l.s.openAtEnd}
	l.s.mu.Unlock()
	tries.Go(func() {
		answer, again := beaten(ctx, pending, id)
		if again || answer.Refusal == nil && answer.Presence != native.HeartbeatPresenceEnded {
			return
		}
		if r := answer.Refusal; r != nil {
			said.refused = true
			l.s.log.Warn("the read service refuses the session's goodbye, so the session can look alive for 300 seconds", "reason", r.Code)
		}
		select {
		case answers <- said:
		case <-ctx.Done():
		}
	})
	return said.open, true
}
