package mergestate

import (
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
)

// The listeners' heartbeat, and Dispatch's judgment of it on Dispatch's own clock
// (tests/models/stall-notice-envoy/interest_clocks.qnt).
//
// Each listener scan that listed the registry and the records and wrote every interest it changed
// writes HeartbeatKey once. Dispatch's reader reads only the key's revision, never a time from its
// value, so no process compares its clock with another's. The reader keeps, on its own clock, the
// time of its previous look and the time it dates the last revision change it saw to: the look
// before the look that saw the change, the earliest moment the write can have happened. A record
// with Interest Subscribed is readable while less than StopAfter of the reader's clock has passed
// since that time.
const (
	// HeartbeatKey is outside the record key space (IsKey is false), so every release's record
	// listing leaves it out.
	HeartbeatKey = "merge_heartbeat"

	// StopAfter is N, the stopped-listener bound. A listener that scans on time completes scans at
	// most ScanInterval plus the scan's duration d apart, and the reader dates a change at most one
	// gap between its looks g early, so the listener never looks stopped while 30 s + d + g < N:
	// with N = 65 s, while d + g < 35 s. Main's last lease renewal is a scan check at most d = 25 s
	// before that scan's heartbeat and lasts 3*ScanInterval, so N <= 90 s - 25 s keeps every read
	// after a stop inside main's lease. The model checks both edges: 55 s and 70 s each break one.
	StopAfter = 65 * time.Second
)

// heartbeat is the value a scan writes. It names the listener and its scan count for logs only.
type heartbeat struct {
	Listener string `json:"listener"`
	Scans    uint64 `json:"scans"`
}

// beat writes the heartbeat once. A conflict with another listener's write counts as written: the
// revision changed either way.
func (l *Listener) beat() error {
	if l.id == "" {
		l.id = id.New()
	}
	l.scans++
	value, err := json.Marshal(heartbeat{Listener: l.id, Scans: l.scans})
	if err != nil {
		return err
	}
	_, revision, err := l.Bucket.Get(HeartbeatKey)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		_, err = l.Bucket.Create(HeartbeatKey, value)
	case err == nil:
		_, err = l.Bucket.Update(HeartbeatKey, value, revision)
	}
	if bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyExists) {
		return nil
	}
	return err
}

// look is a reader's view of the heartbeat across its passes, on its own clock.
type look struct {
	// at is the time of the reader's last look that read the key, and revision what it read (0:
	// no key). seen is false until the first such look: the first revision a reader reads proves
	// nothing.
	at       time.Time
	revision uint64
	seen     bool
	// change is the time the reader dates the last revision change it saw to, and changed whether
	// it has seen one.
	change  time.Time
	changed bool
}

// look reads the heartbeat's revision and reports whether a subscribed record is readable now: a
// revision change was seen and less than StopAfter of the reader's clock has passed since the
// time it is dated to. A look that cannot read the key leaves the view as it was, so a later
// change is never dated after a look that could not see it.
func (r *Reader) look(b Bucket) bool {
	before := r.now()
	_, revision, err := b.Get(HeartbeatKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		revision, err = 0, nil
	}
	if err != nil {
		r.log().Warn("merge state could not read the listeners' heartbeat", slog.String("error", err.Error()))
	} else {
		// Revisions only rise, so a lower one is a stale read and no scan.
		if revision > r.beat.revision {
			if r.beat.seen {
				r.beat.change, r.beat.changed = r.beat.at, true
			}
			r.beat.revision = revision
		}
		r.beat.at, r.beat.seen = before, true
	}
	return r.alive()
}

// alive reports whether a subscribed record is readable now: a heartbeat change was seen and less
// than StopAfter of the reader's clock, read now, has passed since the time it is dated to. Each
// claim asks again, so neither a slow heartbeat read nor the claims before it stretch StopAfter.
func (r *Reader) alive() bool {
	return r.beat.changed && r.now().Sub(r.beat.change) < StopAfter
}
