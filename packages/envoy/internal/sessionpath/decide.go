// Package sessionpath tells a listener whether it may serve a session: which side serves it, the old
// path or the new one, by the record of the session's moves.
package sessionpath

import (
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Side is the answer to which side serves a session.
type Side int

const (
	// NotKnown closes nothing and makes nothing new. The listener goes by what stands.
	NotKnown Side = iota
	// Old is the path that the listener serves.
	Old
	// NotOld stops what the listener runs for the session.
	NotOld
)

// The stored paths that the sign-in service names in its answer about a token.
const (
	pathLegacy  = "legacy"
	pathNative  = "native"
	pathNone    = "none"
	pathEnded   = "ended"
	pathUnknown = "unknown"
)

// Told is what the token check of the request at hand said about the session's stored path. The zero
// Told is a request without a token, or an answer from a sign-in service that knows no paths.
type Told struct {
	Path string
	// Moved is the number of the session's newest change, 0 where it never moved and nil where the
	// answer names none.
	Moved *int64
	// TryAgain says that the answer has the problem try_again.
	TryAgain bool
	// OldOnly says, beside the path unknown, that no session of the stack can be on the new path.
	OldOnly bool
}

// Found is the kind of what a read of a session's record found.
type Found int

const (
	// Unread is a read without an answer, a record that the leader lists and does not return, and one
	// that does not decode.
	Unread Found = iota
	// NoStore says that the hub refused the right to read the records, or has no bucket for them.
	NoStore
	// NoRecord says that the leader returns no record and lists none.
	NoRecord
	// SaysUnknown is a record whose state is unknown.
	SaysUnknown
	// Recorded is an open or a closed record.
	Recorded
)

// Read is what one read of a session's record found. The other fields belong to Recorded.
type Read struct {
	Found Found
	Open  bool
	// Delete says that the open record permits the delete of the old consumer.
	Delete bool
	// Change is the side of the newest change that was made, and "" where none was.
	Change native.Side
	Kept   bool
}

func (r Read) noChange() bool {
	return r.Found == NoRecord || r.Found == Recorded && !r.Open && r.Change == ""
}

// Seen is what this process knows of a session from its earlier reads.
type Seen struct {
	// Last is the last answer about the session that was not NotKnown.
	Last Side
	// Elsewhere says that the session's program has named another path than the old one since its
	// record last changed.
	Elsewhere bool
	// Record says that a record of the session was seen, also one that could not be read.
	Record bool
	// Whole says that the process has had one complete scan of the records.
	Whole bool
	// Answered says that the hub has answered this process a read of any record.
	Answered bool
}

// Decide says which side serves a session. told is nil where no request of the session's program is at
// hand: for a repair, for a restart and for the relays.
//
// The record comes before the stored path, which names the old side from the first step of a way back
// on, while the new side still delivers. "Not the old side" stays until another answer is known, since
// an outage of the store would else start what the listener has stopped.
func Decide(read Read, told *Told, seen Seen) Side {
	if side := decide(read, told, seen); side != NotKnown {
		return side
	}
	if seen.Last == NotOld {
		return NotOld
	}
	return NotKnown
}

// after is what r says to a process that has seen seen: without one good read before it, a missing right
// or bucket counts as no record.
func (r Read) after(seen Seen) Read {
	if r.Found == NoStore && !seen.Answered {
		r.Found = NoRecord
	}
	return r
}

func decide(read Read, told *Told, seen Seen) Side {
	read = read.after(seen)
	switch {
	case read.Found == SaysUnknown:
		return NotKnown
	case read.noChange():
		return withoutAChange(told, seen)
	case read.Found != Recorded:
		if neverMoved(told, seen) {
			return Old
		}
		return NotKnown
	case !read.Open && read.Change == native.SideLegacy:
		return Old
	}
	return NotOld
}

func withoutAChange(told *Told, seen Seen) Side {
	switch {
	case told == nil && seen.Elsewhere:
		return NotOld
	case told == nil:
		return Old
	case told.Path == pathNative, told.Path == pathEnded:
		return NotOld
	case told.Path == pathUnknown && told.OldOnly:
		return Old
	case told.TryAgain, told.Moved != nil && *told.Moved != 0:
		return NotKnown
	case told.Path == pathLegacy, told.Path == pathNone, told.Path == "":
		return Old
	}
	return NotKnown
}

func neverMoved(told *Told, seen Seen) bool {
	switch {
	case told == nil, seen.Record:
		return false
	case told.Path == pathUnknown:
		return told.OldOnly && seen.Whole
	case told.TryAgain:
		return false
	case told.Path == pathLegacy, told.Path == pathNone:
		if told.Moved != nil {
			return *told.Moved == 0
		}
		return seen.Whole
	}
	return told.Path == "" && seen.Whole
}
