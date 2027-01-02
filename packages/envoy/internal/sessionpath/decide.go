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

// Lack is what an answer lacks: one of NotKnown, or one of NotOld that stands from an earlier read.
type Lack int

const (
	// LacksNothing is an answer that what was read and told now gives.
	LacksNothing Lack = iota
	// LacksRead is a record that cannot be read.
	LacksRead
	// LacksSide is a record whose state is unknown.
	LacksSide
	// LacksMove is a record of the newest move that the sign-in service has counted.
	LacksMove
	// LacksPath is the sign-in service's word on the session's path.
	LacksPath
	// LacksList is the session's list on the new path, which could not be read.
	LacksList
)

// String names what is missing in words for the session's program and its operator.
func (l Lack) String() string {
	switch l {
	case LacksSide:
		return "the record of the session's moves says that its path is unknown"
	case LacksMove:
		return "the sign-in service says that the session has moved, and no record names that move"
	case LacksPath:
		return "the sign-in service does not say now which path serves the session"
	case LacksList:
		return "the list that the session would have on the new path cannot be read now"
	}
	return "the record of the session's moves cannot be read now"
}

const (
	pathLegacy  = "legacy"
	pathNative  = "native"
	pathNone    = "none"
	pathEnded   = "ended"
	pathUnknown = "unknown"
)

// Told is what the token check of the request at hand said about the session's stored path. The zero
// Told is a request without a token, or an answer from a sign-in service that knows no paths.
//
// Moved is the number of the session's newest change, 0 where it never moved and nil where the answer
// names none. TryAgain says that the answer has the problem try_again. OldOnly says, beside the path
// unknown, that no session of the stack can be on the new path. There counts only where Path is empty.
type Told struct {
	Path     string
	Moved    *int64
	TryAgain bool
	OldOnly  bool
	There    There
}

// There is what the new path itself shows of a session. The listener looks at it for a request that names no path,
// since a session that began on the new path has no record of a move.
type There int

const (
	// NothingThere is a list that is missing or that a move back has ended.
	NothingThere There = iota
	// ThereUnread is a list that could not be read.
	ThereUnread
	// ServedThere is a list that stands, or a session without one that reports mail there.
	ServedThere
)

func (t There) side() (side Side, lack Lack) {
	switch t {
	case NothingThere:
		return Old, lack
	case ServedThere:
		return NotOld, lack
	}
	return NotKnown, LacksList
}

func (t *Told) ended() bool { return t != nil && t.Path == pathEnded }

// Found is the kind of what a read of a session's record found.
type Found int

const (
	// Unread is a read without an answer, a record that the leader lists and does not return, and one
	// that this listener cannot read, since it is damaged or has a version on which it does not act.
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

// Read is what one read of a session's record found. The other fields belong to Recorded: Delete says
// that the open record permits the delete of the old consumer, GoesBack that it moves the session to the old
// side, Change is the side of the newest change that was made, "" where none was, and Place is its number.
// Back is set where the session has come back from the new side.
type Read struct {
	Found    Found
	Open     bool
	GoesBack bool
	Delete   bool
	Change   native.Side
	Place    uint64
	Kept     bool
	Back     Return
}

// Return is the stay on the old side of a session that the new side has served: its number, and where the
// old side starts, the last number of the log Log that the new side finished. The zero Return is a session
// that never came back.
type Return struct {
	Stay, Start uint64
	Log         string
}

func (r Read) noChange() bool {
	return r.Found == NoRecord || r.Found == Recorded && !r.Open && r.Change == ""
}

// Seen is what this process knows of a session from its earlier reads.
//
// Last is the last answer about the session that was not NotKnown. Elsewhere says that the session's
// program has named another path than the old one, or that the old one has ended, since its record last
// changed. Record says that a record of the session was seen, also one that could not be read. Whole says
// that the process has had one complete scan of the records. Answered says that the hub has answered this process a read of any
// record: without one, a missing right or bucket counts as no record.
type Seen struct {
	Last      Side
	Elsewhere bool
	Record    bool
	Whole     bool
	Answered  bool
}

// Decide says which side serves a session, and what is missing where that is NotKnown, or is NotOld from an
// earlier read. told is nil where no request of the session's program is at hand: for a repair, for a restart
// and for the relays.
//
// The record comes before the stored path, which names the old side from the first step of a way back
// on, while the new side still delivers. But every record gives way to the word that the session's path has
// ended, which no move records. "Not the old side" stays until another answer is known, since an
// outage of the store would else start what the listener has stopped.
func Decide(read Read, told *Told, seen Seen) (Side, Lack) {
	side, lack := decide(read, told, seen)
	if side == NotKnown && seen.Last == NotOld {
		side = NotOld
	}
	return side, lack
}

func (r Read) after(seen Seen) Read {
	if r.Found == NoStore && !seen.Answered {
		r.Found = NoRecord
	}
	return r
}

func decide(read Read, told *Told, seen Seen) (side Side, lack Lack) {
	read = read.after(seen)
	switch {
	case told.ended():
		return NotOld, lack
	case read.Found == SaysUnknown:
		return NotKnown, LacksSide
	case read.noChange():
		return withoutAChange(told, seen)
	case read.Found != Recorded:
		if neverMoved(told, seen) {
			return Old, lack
		}
		return NotKnown, LacksRead
	case read.Open || read.Change != native.SideLegacy, told == nil && seen.Elsewhere:
		return NotOld, lack
	case told != nil && told.Moved != nil && *told.Moved > 0 && uint64(*told.Moved) > read.Place:
		return NotKnown, LacksMove
	}
	return Old, lack
}

func withoutAChange(told *Told, seen Seen) (side Side, lack Lack) {
	switch {
	case told == nil && seen.Elsewhere:
		return NotOld, lack
	case told == nil:
		return Old, lack
	case told.Path == pathNative:
		return NotOld, lack
	case told.Path == pathUnknown && told.OldOnly:
		return Old, lack
	case told.TryAgain, told.Path == pathUnknown:
		return NotKnown, LacksPath
	case told.Moved != nil && *told.Moved != 0:
		return NotKnown, LacksMove
	case told.Path == "":
		return told.There.side()
	case told.Path == pathLegacy, told.Path == pathNone:
		return Old, lack
	}
	return NotKnown, LacksPath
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
	return told.Path == "" && told.There == NothingThere && seen.Whole
}
