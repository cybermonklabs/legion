package signinends

import (
	"context"

	"github.com/sjawhar/envoy/signinclient"
)

// The list in the words of package signinclient, which says what each of them holds.
type (
	Kind         = signinclient.Kind
	Position     = signinclient.Position
	Entry        = signinclient.Entry
	Changes      = signinclient.Changes
	Cursor       = signinclient.Cursor
	Page         = signinclient.Page
	RestartError = signinclient.RestartError

	UnsupportedKindError = signinclient.UnsupportedKindError
)

// ErrMalformed is the error of a signed reply that breaks the rules of the list.
var ErrMalformed = signinclient.ErrMalformed

// MaxPlaceID is the most bytes that the ID of a history or of an entry has. A caller finds a Seen by both, and an
// index of PostgreSQL takes 2,704 bytes. A longer one puts the list in doubt.
const MaxPlaceID = 1024

// Client is a signinclient.Client or the one of a test. Changes waits at the service until there is an entry after the
// position, or for about a second. highest is the highest position that the service has signed so far, and zero before
// the first one. Where the list is behind it, has another entry at its number or has another history, the answer is a
// RestartError with no entry.
//
// A Read rests on what a signinclient.Client has checked of each answer without an error, and of an
// UnsupportedKindError, and a client of a test has to hold to it:
//   - The entries follow one by one on the position or the page before, each with an ID of its own in that answer. A
//     page says where the next one begins, and Changes and the last page end at their Position.
//   - Each page of one list has the same Position. It contains highest, and so does that of Changes.
//   - Each ID, kind and history is text that a database stores, and the ID of a record has
//     signinclient.MaxRecordIDBytes at most.
//
// An answer that breaks one of them is ErrMalformed. Three things are left to Read: an ID of more than MaxPlaceID bytes,
// an entry ID that stands on two pages, and another entry at a stored position below highest.
type Client interface {
	Changes(ctx context.Context, after, highest Position) (Changes, error)
	Snapshot(ctx context.Context, from Cursor, highest Position) (Page, error)
}

// Against says why a list at the position at is not the one that was at highest before, and is empty where it is.
func Against(highest, at Position) signinclient.Reason {
	switch {
	case highest == Position{} || at == highest:
		return ""
	case at.History != highest.History:
		return signinclient.ReasonHistory
	case at.Number <= highest.Number:
		return signinclient.ReasonConflict
	}
	return ""
}
