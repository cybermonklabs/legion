package signinends

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrMalformed is the error of a reply that breaks the rules of the list, such as one behind the position of
// its request.
var ErrMalformed = errors.New("a reply of the sign-in service is malformed")

// Kind says what a record is that has ended, in the sign-in service's spelling.
type Kind string

// Position is a place in the list: the list's history, the number of its last entry there and that entry's
// ID. An empty history has the number 0 and no entry. The zero Position is no place at all.
type Position struct {
	History string
	Number  int64
	EntryID string
}

// Entry is one end. RecordID is the ID of the record that ended, which the client makes from Parts.
type Entry struct {
	Number   int64
	ID       string
	Time     time.Time
	Kind     Kind
	Parts    []string
	RecordID string
}

// Changes is a checked reply with each entry after the position that the request named, up to Position.
// Signed is the reply as the service signed it, which proves Position.
type Changes struct {
	Position Position
	Entries  []Entry
	Wait     time.Duration
	Signed   []byte
}

// Cursor is where the next page of the whole list begins. The zero Cursor asks for the first page.
type Cursor struct {
	At    Position
	After int64
}

// Page is a checked part of the whole list as it stood at Position. Signed proves the page alone, and never
// that somebody has applied the list up to Position.
type Page struct {
	Position Position
	Entries  []Entry
	Next     Cursor
	Last     bool
	Wait     time.Duration
	Signed   []byte
}

// Reason is why the service cannot go on from a position, in its own word.
type Reason string

// RestartError is the service's signed answer that it cannot go on from the position that a request named.
type RestartError struct {
	Reason Reason
	Latest Position
	Wait   time.Duration
}

func (e *RestartError) Error() string {
	return fmt.Sprintf("the sign-in service cannot go on from the position of the request: %v", e.Reason)
}

// UnsupportedKindError is a checked reply with Count entries of kinds that the request did not name. Known
// are its other entries.
type UnsupportedKindError struct {
	Count int
	Known []Entry
	Wait  time.Duration
}

func (e *UnsupportedKindError) Error() string {
	return fmt.Sprintf("the sign-in service ended %d records of a kind that this program does not know", e.Count)
}

// Client asks the sign-in service and checks the signature of each reply. Changes waits at the service until
// there is an entry after the position, or for about a second.
type Client interface {
	Changes(ctx context.Context, after Position) (Changes, error)
	Snapshot(ctx context.Context, from Cursor) (Page, error)
}
