package rolelease

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Tidy is what the clean-up does with a record.
type Tidy uint8

const (
	Keep Tidy = iota
	Write
	Delete
)

const linkAge = 30 * 24 * time.Hour

// TidyLease says what the clean-up does with a lease, and gives the lease to write. A lease without a
// holder ends 72 hours after its release and its last gap. One with a holder ends 30 days after the
// clean-up first found the holder gone, and a suspended holder is not gone. That is as long as a link
// stands, since a session can take the holder's place, and inherit its mail, only while a lease names
// it. mailWaits is true also if nobody can say.
func TidyLease(f Facts, mailWaits bool) (Lease, Tidy) {
	l := f.Lease
	if l.Holder == nil {
		last := Latest(l.ReleasedAt, l.GapAt)
		if !last.IsZero() && f.Now.Sub(last) >= CopyAge {
			return l, Delete
		}
		return l, Keep
	}
	state := f.Presence.State(f.Now)
	switch gone := !l.GoneAt.IsZero(); {
	case f.Mark.Stands == Yes, state == native.HolderLive, state == native.HolderUnresponsive:
		if gone {
			l.GoneAt = time.Time{}
			return l, Write
		}
	case f.Mark.Stands == Unknown, state == "":
	case !gone:
		l.GoneAt = f.Now
		return l, Write
	case f.Now.Sub(l.GoneAt) >= linkAge && !mailWaits:
		return l, Delete
	}
	return l, Keep
}

// Latest is the later one of two times.
func Latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
