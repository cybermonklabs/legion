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

// MaxRecordID is the most bytes that the ID of a record has. An entry with a longer one puts the list in doubt,
// since an end that a program cannot store is an end that it cannot hold to.
const MaxRecordID = signinclient.MaxRecordIDBytes

// MaxPlaceID is the most bytes that the ID of a history or of an entry has. A caller finds a Seen by both, and an
// index of PostgreSQL takes 2,704 bytes. A longer one puts the list in doubt.
const MaxPlaceID = 1024

// Client is a signinclient.Client or the one of a test. Changes waits at the service until there is an entry after the
// position, or for about a second. highest is the highest position that the service has signed so far, and zero before
// the first one. Where the list is behind it, has another entry at its number or has another history, the answer is a
// RestartError with no entry.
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
