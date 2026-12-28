package nativeclient

import (
	"time"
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
	// ReasonHost: the host has an item of the role, or has put one off.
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

// stillness is what was said of a role that does not move.
type stillness struct {
	service bool // the host was told that nothing is answered
	at      time.Time
	host    bool // the log says that the host does not answer
	next    time.Time
}

// unanswered is the call that has waited longest for an answer, or nil. A look at the lease that goes with
// a heartbeat counts only once its answer is late.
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

// watch says it once when the role has stood still for long, and once when it moves again. It also
// writes the role's status.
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
	waitsFor := "a connection"
	noRights := !h.online && h.offline.IsZero()
	c := h.unanswered(now)
	if noRights {
		c = nil
	}
	paused := c != nil && c.paused
	switch {
	case c != nil:
		since, waitsFor = c.since, "an answer to "+c.verb
		if !h.offline.IsZero() && h.offline.Before(since) && !h.movedAt.After(h.offline) {
			since = h.offline
		}
		if paused {
			waitsFor = "a pause that the service named for " + c.verb
		}
	case !h.online && h.wanted && !h.forbidden:
		since = h.offline
	}
	still := over(since)
	if h.still.service && (c != nil || !h.online) && !h.movedAt.After(h.still.at) {
		still = true
	}
	if still != h.still.service && !noRights {
		h.still.service, h.still.at = still, now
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
	asked := h.row.oldest()
	if still := over(asked); still != h.still.host {
		h.still.host = still
		if still {
			h.log().Info("the role stands still", "waits_for", "the host", "since", asked)
		} else {
			h.log().Info("the role moves again")
		}
	}
	h.report(now, c, paused, asked)
}

func (h *holder) report(now time.Time, c *call, paused bool, asked time.Time) {
	s := RoleStatus{
		Role: h.role, Held: h.held, Epoch: h.epoch, HeldSince: h.heldSince, Reason: ReasonNothing, Since: now,
		LastCall: h.lastCall.verb, LastAnswer: h.lastCall.answer, LastAt: h.lastCall.at,
		WithHost: h.row.opened(), Unconfirmed: len(h.ends), NewerFormat: len(h.newer),
	}
	if !h.held {
		s.Epoch, s.HeldSince = 0, time.Time{}
	}
	switch {
	case !h.online && h.offline.IsZero() && h.wanted:
		s.Reason = ReasonNoRights
	case h.forbidden && !h.held:
		s.Reason = ReasonNotAllowed
	case h.pending:
		s.Reason = ReasonPending
	case paused:
		s.Reason, s.Since = ReasonPause, c.since
	case c != nil && (c.tries > 1 || !h.online):
		s.Reason, s.Since = ReasonNoAnswer, c.since
	case !h.online && h.wanted && !h.forbidden:
		s.Reason, s.Since = ReasonNoAnswer, h.offline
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
	case !h.online:
	case c != nil:
		s.NextTry = h.due(c)
	case h.claimDue && h.wanted:
		s.NextTry = h.claimAt
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.Reason == h.status.Reason && s.Since.Equal(now) {
		s.Since = h.status.Since
	}
	h.status = s
}

func (h *holder) currentStatus() RoleStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}
