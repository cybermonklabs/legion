package nativeclient

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Reason says why a role gets no mail at a moment.
type Reason string

const (
	ReasonNotHeld    Reason = "not_held"
	ReasonPending    Reason = "pending"
	ReasonNotAllowed Reason = "not_allowed"
	// ReasonNoRights: the session has no rights to connect under.
	ReasonNoRights Reason = "no_rights"
	// ReasonNoAnswer: a call of the role has no answer yet.
	ReasonNoAnswer Reason = "no_answer"
	// ReasonPause: the service named a time to wait.
	ReasonPause Reason = "pause"
	// ReasonHost: the host has not answered an item of the role, or has not returned from a call for it.
	ReasonHost Reason = "host"
	// ReasonNewerFormat: a message of the role waits for a newer release.
	ReasonNewerFormat Reason = "newer_format"
	// ReasonNothing: the session has nothing to do for the role. It does not say that no mail waits,
	// since the session cannot see mail that its rights hide.
	ReasonNothing Reason = "nothing_to_do"
)

// RoleStatus is what a session knows of one role at a moment.
//
// Epoch and HeldSince are of the present hold. Reason says why the role gets no mail, and Since when that came
// to hold. LastCall is the role's last call that ended, LastAnswer the result that it was answered, "none" or
// "unreadable", and LastAt when. NextTry is when the next call goes, the zero time for none. WithHost is how
// many items the host has, Unconfirmed how many answers of the host the service has not confirmed, and
// NewerFormat how many messages wait for a newer release.
type RoleStatus struct {
	Role        Role
	Held        bool
	Epoch       uint64
	HeldSince   time.Time
	Reason      Reason
	Since       time.Time
	LastCall    string
	LastAnswer  string
	LastAt      time.Time
	NextTry     time.Time
	WithHost    int
	Unconfirmed int
	NewerFormat int
}

type stillness struct {
	service bool
	paused  bool
	key     string
	at      time.Time
	host    bool
	next    time.Time
}

func (h *holder) unanswered(now time.Time) (oldest *call) {
	look := func(c *call) {
		if c != nil && c.why == atHeartbeat && now.Sub(c.since) < h.s.times.Repeat {
			return
		}
		if c != nil && !c.since.IsZero() && (oldest == nil || c.since.Before(oldest.since)) {
			oldest = c
		}
	}
	look(h.asking)
	look(h.reading)
	if h.held {
		for _, c := range h.ends {
			look(c)
		}
	}
	return oldest
}

func (h *holder) watch(now time.Time) {
	limit := h.s.times.Still
	h.still.next = time.Time{}
	over := func(since time.Time) bool {
		if since.IsZero() {
			return false
		}
		if at := since.Add(limit); now.Before(at) {
			if h.still.next.IsZero() || at.Before(h.still.next) {
				h.still.next = at
			}
			return false
		}
		return true
	}

	var since time.Time
	var key string
	waitsFor := "a connection"
	noRights := h.link == nil && h.offline.IsZero()
	c := h.unanswered(now)
	if noRights {
		c = nil
	}
	paused := c != nil && c.paused
	switch {
	case c != nil:
		since, key, waitsFor = c.since, c.key, "an answer to "+c.verb
		if waits := h.waitsForAConnection(); !waits.IsZero() && waits.Before(since) && !h.movedAt.After(waits) {
			since = waits
		}
		if paused {
			waitsFor = "a pause that the service named for " + c.verb
		}
	case h.lacksAConnection():
		since = h.waitsForAConnection()
	}
	if mail := h.silent[native.RoleCallVerbCatchup]; !mail.IsZero() && !noRights && (since.IsZero() || mail.Before(since)) {
		since, key, waitsFor = mail, native.RoleCallVerbCatchup, "an answer to "+native.RoleCallVerbCatchup
	}
	still := over(since)
	if h.still.service && (!h.movedAt.After(h.still.at) || !h.silent[h.still.key].IsZero()) {
		still = true
	}
	if still != h.still.service && !noRights {
		h.still.service, h.still.paused, h.still.key, h.still.at = still, still && paused, key, now
		switch {
		case !still:
			h.log().Info("the role is answered again")
			h.row.say(Word{Kind: WordMoves, Role: h.role})
		case paused:
			h.log().Warn("the role stands still", "waits_for", waitsFor, "since", since)
		default:
			h.log().Error("the role stands still", "waits_for", waitsFor, "since", since)
		}
		if still {
			h.row.say(Word{Kind: WordStill, Role: h.role, Since: since})
		}
	}
	if since := h.unheard[h.still.key]; h.still.paused && !paused && over(since) {
		h.still.paused = false
		h.log().Error("the role stands still", "waits_for", waitsFor, "since", since)
	}
	asked := h.row.oldest()
	if still := over(asked); still != h.still.host {
		h.still.host = still
		if still {
			level := slog.LevelInfo
			if h.row.refusesAGap() {
				level = slog.LevelError
			}
			h.log().Log(h.s.ctx, level, "the role stands still", "waits_for", "the host", "since", asked)
		} else {
			h.log().Info("the role moves again")
		}
	}
	h.report(now, c, paused, asked)
}

func (h *holder) lacksAConnection() bool {
	return h.link == nil && (h.wanted && !h.forbidden || h.releasing != 0)
}

func (h *holder) waitsForAConnection() time.Time {
	if h.wantedAt.After(h.offline) && !h.offline.IsZero() {
		return h.wantedAt
	}
	return h.offline
}

func (h *holder) report(now time.Time, c *call, paused bool, asked time.Time) {
	s := RoleStatus{
		Role: h.role, Held: h.held, Epoch: h.epoch, HeldSince: h.heldSince, Reason: ReasonNothing,
		LastCall: h.lastCall.verb, LastAnswer: h.lastCall.answer, LastAt: h.lastCall.at,
		WithHost: h.row.opened(), Unconfirmed: len(h.ends), NewerFormat: len(h.newer),
	}
	if !h.held {
		s.Epoch, s.HeldSince = 0, time.Time{}
	}
	switch {
	case h.link == nil && h.offline.IsZero() && (h.wanted || h.releasing != 0):
		s.Reason = ReasonNoRights
	case h.forbidden && !h.held:
		s.Reason = ReasonNotAllowed
	case h.pending:
		s.Reason = ReasonPending
	case paused:
		s.Reason, s.Since = ReasonPause, c.since
	case c != nil && (c.tries > 1 || h.link == nil):
		s.Reason, s.Since = ReasonNoAnswer, c.since
	case h.lacksAConnection():
		s.Reason, s.Since = ReasonNoAnswer, h.waitsForAConnection()
	case !h.held && c == nil:
		s.Reason = ReasonNotHeld
	case !asked.IsZero() || h.row.holds():
		s.Reason = ReasonHost
		if !asked.IsZero() {
			s.Since = asked
		}
	case c != nil:
		s.Reason, s.Since = ReasonNoAnswer, c.since
	case len(h.newer) > 0:
		s.Reason = ReasonNewerFormat
	}
	switch {
	case h.link == nil:
	case c != nil:
		s.NextTry = h.due(c)
	case h.claimDue && h.wanted:
		s.NextTry = h.claimAt
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.Since.IsZero() {
		s.Since = now
		if s.Reason == h.status.Reason {
			s.Since = h.status.Since
		}
	}
	h.status = s
}

func (h *holder) currentStatus() RoleStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}
