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

const (
	linkAge    = 30 * 24 * time.Hour
	tidyClocks = 20 * time.Second
)

// TidyLease says what the clean-up does with a lease, and gives the lease to write. A lease without a
// holder ends 72 hours after its release and its last gap. One with a holder ends 30 days after the
// clean-up first found the holder gone, and a suspended holder is not gone. That is as long as a link
// stands, since a session can take the holder's place, and inherit its mail, only while a lease names
// it. mailWaits is true also if nobody can say.
func TidyLease(f Facts, mailWaits bool) (Lease, Tidy) {
	l := f.Lease
	if l.Holder == nil {
		if l.over(f.Now) {
			return l, Delete
		}
		return l, Keep
	}
	state := f.state()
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
	case l.over(f.Now) && !mailWaits:
		return l, Delete
	}
	return l, Keep
}

// MayBeGone says whether a lease that was read once can have been deleted since, by what it says itself: it is
// older than a loss of the leases that somebody has noted, or its time came to an end (TidyLease). TidyLease
// itself cannot say so afterwards, since the holder's presence, its mark and its mail can have changed by then.
func (l Lease) MayBeGone(now, lostAt time.Time) bool {
	since := Latest(l.ReleasedAt, l.GapAt)
	if l.Holder != nil {
		since = Latest(l.Holder.ClaimedAt, l.Holder.HandedBackAt)
	} else if l.Epoch > 0 {
		since = Latest(since, time.UnixMicro(int64(l.Epoch)))
	}
	return !since.After(lostAt.Add(tidyClocks)) || l.over(now.Add(tidyClocks))
}

func (l Lease) over(now time.Time) bool {
	ends, age := Latest(l.ReleasedAt, l.GapAt), CopyAge
	if l.Holder != nil {
		ends, age = l.GoneAt, linkAge
	}
	return !ends.IsZero() && now.Sub(ends) >= age
}

// Latest is the later one of two times.
func Latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
