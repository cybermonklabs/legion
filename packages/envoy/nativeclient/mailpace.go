package nativeclient

import (
	"errors"
	"time"
)

const (
	callsForNothing = 64
	nothingAgain    = time.Minute / 24
)

var errForNothing = errors.New("the answers to the calls before it settled nothing, so it waits")

type mailPace struct {
	until   time.Time
	holds   bool
	settled bool
	seen    map[string]bool
}

func newMailPace() mailPace { return mailPace{seen: map[string]bool{}} }

func (p *mailPace) takes(now time.Time) bool {
	if p.until.Before(now) {
		p.until = now
	}
	if p.holds = p.until.Sub(now) > (callsForNothing-1)*nothingAgain; p.holds {
		return false
	}
	p.until = p.until.Add(nothingAgain)
	return true
}

func (p *mailPace) isFirst(what string) bool {
	if p.seen[what] {
		return false
	}
	p.seen[what] = true
	return true
}

func (p *mailPace) brings(what string) {
	if p.isFirst(what) {
		p.settled = true
	}
}

func (p *mailPace) answered(settles bool) {
	if settles || p.settled {
		p.until = p.until.Add(-nothingAgain)
	}
	p.settled = false
}
