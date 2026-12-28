package nativeclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func newRequestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// heartbeat puts one heartbeat of l on its way, under a new id. end says that this process ends: from
// then on no heartbeat with a presence goes, and Send keeps the order.
func (l *link) heartbeat(end bool) (Pending, string, error) {
	request := native.HeartbeatRequest{RequestID: newRequestID()}
	if end {
		request.End = l.s.cfg.ClientInstanceID
	} else {
		presence := l.s.cfg.Presence()
		presence.SessionID, presence.ClientInstanceID = l.s.cfg.Session, l.s.cfg.ClientInstanceID
		request.Presence = &presence
	}
	body, err := native.EncodeHeartbeatRequest(request)
	if err != nil {
		return nil, "", err
	}
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, l.s.cfg.Session, l.rights.Context)
	if err != nil {
		return nil, "", err
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if !end && l.s.saidEnd {
		return nil, "", errEnded
	}
	l.s.saidEnd = end
	pending, err := l.conn.Send(subject, nil, body)
	if err == nil {
		l.s.shown = true
	}
	return pending, request.RequestID, err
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
		pending, id, err := l.heartbeat(false)
		if errors.Is(err, errEnded) {
			break
		}
		if sent != nil {
			close(sent)
			sent = nil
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
		s.refused(answer.Refusal)
		_ = s.clock.Sleep(ctx, at.Add(s.times.Heartbeat).Sub(s.clock.Now()))
	}
	if sent != nil {
		close(sent)
	}
}

// refused tells the host once that the read service refuses the session's heartbeat, until one stands.
func (s *Session) refused(refusal *native.HeartbeatRefusal) {
	var why native.HeartbeatRefusalCode
	if refusal != nil {
		why = refusal.Code
	}
	s.mu.Lock()
	before := s.beatRefused
	s.beatRefused = why
	s.mu.Unlock()
	if why != "" && before == "" {
		s.log.Error("the read service refuses the session's heartbeat", "reason", why)
		s.cfg.Host.Tell(Word{Kind: WordHeartbeatRefused, Reason: string(why)})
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
	pending, id, err := l.heartbeat(true)
	if err != nil {
		return false
	}
	answer, again := beaten(ctx, pending, id)
	return !again && (answer.Refusal != nil || answer.Presence == native.HeartbeatPresenceEnded)
}
