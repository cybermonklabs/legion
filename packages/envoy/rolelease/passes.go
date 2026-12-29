package rolelease

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/sessiontiming"
)

// PassesKey is where Passes stands, beside the links.
const PassesKey = "passes"

const passBreak = 3 * time.Minute

// Passes is what all replicas of the role service note together: since when one of them has begun a minute pass
// at least every three minutes, and when the last one began. A service that could not work or sign in says nothing
// of the sessions, which may have been cut off with it.
type Passes struct{ Since, Last time.Time }

// Next is the note of a pass that begins now.
func (p Passes) Next(now time.Time) Passes {
	if p.broken(now) {
		return Passes{Since: now, Last: now}
	}
	return Passes{Since: p.Since, Last: Latest(p.Last, now)}
}

// Unbroken says that the service has run for one live window without a break. Until then an old or missing
// presence is unknown.
func (p Passes) Unbroken(now time.Time) bool {
	return !p.broken(now) && now.Sub(p.Since) >= sessiontiming.LiveWindow
}

func (p Passes) broken(now time.Time) bool {
	return p.Last.IsZero() || now.Sub(p.Last).Abs() > passBreak
}

type passesWire struct {
	V     int    `json:"v"`
	Since *int64 `json:"since"`
	Last  *int64 `json:"last"`
}

func (p Passes) check() error {
	if p.Since.IsZero() || p.Last.Before(p.Since) {
		return fmt.Errorf("a pass began at %s, and they go on since %s", p.Last, p.Since)
	}
	return nil
}

// EncodePasses is the text of the note.
func EncodePasses(p Passes) ([]byte, error) {
	return encodeRecord("the note of the passes", p.check(), passesWire{V: recordVersion, Since: millis(p.Since), Last: millis(p.Last)})
}

// DecodePasses reads the note.
func DecodePasses(raw []byte) (Passes, error) {
	return decodeRecord("the note of the passes", raw, func(wire passesWire) Passes {
		return Passes{Since: instant(wire.Since), Last: instant(wire.Last)}
	}, EncodePasses)
}
