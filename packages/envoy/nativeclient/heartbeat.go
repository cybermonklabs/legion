package nativeclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func newRequestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// unfit is a field of the presence that the contracts do not allow. It holds no text of the field, which
// can be a person's words.
type unfit struct {
	field string
	bytes int
}

func (u *unfit) Error() string {
	return fmt.Sprintf("the presence's %s, of %d bytes, does not fit", u.field, u.bytes)
}

// heartbeat writes a heartbeat under a new id. end says that this process ends. Its error is an unfit
// where the host's presence cannot be sent.
func (s *Session) heartbeat(end bool) (id string, body []byte, err error) {
	request := native.HeartbeatRequest{RequestID: newRequestID()}
	if end {
		request.End = s.cfg.ClientInstanceID
	} else {
		presence, bad := s.presence()
		if bad != nil {
			return "", nil, bad
		}
		request.Presence = &presence
	}
	body, err = native.EncodeHeartbeatRequest(request)
	return request.RequestID, body, err
}

// presence is the host's, made to fit where that changes only how the session is described: its title is
// repaired, and a tmux place that does not fit is left out. A cut directory would name another one, so it
// is unfit, as is every other field.
func (s *Session) presence() (native.Presence, *unfit) {
	p := s.cfg.Presence()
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

// repaired logs a part of the presence that goes out in another form than the host gave, once until it
// fits again.
func (s *Session) repaired(part string, bad *unfit, now bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now && !s.repairs[part] {
		s.log.Warn("a field of the session's presence does not fit, so it goes out changed or not at all", "field", bad.field, "bytes", bad.bytes)
	}
	s.repairs[part] = now
}

// fittingTitle is title with a space for each control character, U+FFFD for each byte that is no text, as
// strings.Map writes it, and no more whole characters than a presence takes.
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

// misfit is the first field of p that the contracts do not allow, or nil, with the tmux place last. The
// contracts' own encoder decides: it reads a presence that grows by one field at a time.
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

// heartbeat puts a heartbeat on its way. After one that ends the process none with a presence goes, and
// Send keeps the order.
func (l *link) heartbeat(id string, body []byte, end bool) (Pending, error) {
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if !end && l.s.saidEnd {
		return nil, errEnded
	}
	l.s.saidEnd = end
	pending, err := l.conn.Send(subject, nil, body, id)
	if err == nil {
		l.s.shown = true
	}
	return pending, err
}

// beaten waits for the answer to a heartbeat. unanswered says that it has to go again: there was no
// answer, one that cannot be read, or unavailable.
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

// beat keeps the session present while l stands: a heartbeat at once and then every period, and sooner
// where one has no answer. It closes sent once the first one is on its way.
func (s *Session) beat(ctx context.Context, l *link, sent chan<- struct{}) {
	var missing time.Time // since when no heartbeat has an answer
	told := false
	tries := 0
	for ctx.Err() == nil {
		at := s.clock.Now()
		var pending Pending
		id, body, err := s.heartbeat(false)
		if err == nil {
			pending, err = l.heartbeat(id, body, false)
		}
		if errors.Is(err, errEnded) {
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
			if missing.IsZero() {
				missing = at
			}
			if !told && s.clock.Now().Sub(missing) >= s.times.Still {
				told = true
				s.log.Error("the session's heartbeat has no answer", "since", missing)
				s.cfg.Host.Tell(Word{Kind: WordStill, Since: missing})
			}
			_ = s.clock.Sleep(ctx, pause)
			continue
		}
		if told {
			s.log.Info("the session's heartbeat is answered again")
			s.cfg.Host.Tell(Word{Kind: WordMoves})
		}
		told, missing, tries = false, time.Time{}, 0
		if r := answer.Refusal; r != nil {
			s.refused(string(r.Code), "the read service refuses the session's heartbeat", "reason", r.Code)
		} else {
			s.refused("", "")
		}
		_ = s.clock.Sleep(ctx, at.Add(s.times.Heartbeat).Sub(s.clock.Now()))
	}
	if sent != nil {
		close(sent)
	}
}

// refused tells the host why nobody sees the session, once for each reason that comes to hold. An empty
// one says that the heartbeat is taken.
func (s *Session) refused(why, line string, args ...any) {
	s.mu.Lock()
	before := s.beatRefused
	s.beatRefused = why
	s.mu.Unlock()
	if why != "" && why != before {
		s.log.Error(line, args...)
		s.cfg.Host.Tell(Word{Kind: WordHeartbeatRefused, Reason: why})
	}
}

// tick lets each role look at its lease once for each period of the heartbeat.
func (s *Session) tick(ctx context.Context) {
	for s.clock.Sleep(ctx, s.times.Heartbeat) == nil {
		for _, h := range s.holders() {
			h.post(h.beat)
		}
	}
}

// farewell says that this process ends, again until the service has heard it, for d at the longest. No
// heartbeat with a presence goes after it. A session that never showed one has nothing to say.
func (s *Session) farewell(ctx context.Context, d time.Duration) {
	bound, cancel := s.clock.WithTimeout(ctx, d)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	for {
		s.mu.Lock()
		l, shown := s.link, s.shown
		s.mu.Unlock()
		if !shown {
			return
		}
		try, stop := s.clock.WithTimeout(bound, min(time.Second, d/2))
		heard := l != nil && l.farewell(try)
		if !heard {
			<-try.Done()
		}
		stop()
		if heard || bound.Err() != nil {
			return
		}
	}
}

func (l *link) farewell(ctx context.Context) (heard bool) {
	id, body, err := l.s.heartbeat(true)
	if err != nil {
		return false
	}
	pending, err := l.heartbeat(id, body, true)
	if err != nil {
		return false
	}
	answer, again := beaten(ctx, pending, id)
	if r := answer.Refusal; r != nil && !again {
		l.s.log.Warn("the read service refuses the session's goodbye, so the session can look alive for 300 seconds", "reason", r.Code)
	}
	return !again && (answer.Refusal != nil || answer.Presence == native.HeartbeatPresenceEnded)
}
