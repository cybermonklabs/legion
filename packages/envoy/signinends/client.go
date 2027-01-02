package signinends

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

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
)

// ErrMalformed is the error of a signed reply that breaks the rules of the list.
var ErrMalformed = signinclient.ErrMalformed

// MaxRecordID is the most bytes that the ID of a record has. An entry with a longer one puts the list in doubt,
// since an end that a program cannot store is an end that it cannot hold to.
const MaxRecordID = signinclient.MaxRecordIDBytes

// MaxPlaceID is the most bytes that the ID of a history or of an entry has. A caller finds a Seen by both, and an
// index of PostgreSQL takes 2,704 bytes. A longer one puts the list in doubt.
const MaxPlaceID = 1024

// mostKindsNamed bounds the text of an UnsupportedKindError, which a caller stores and logs.
const mostKindsNamed = 5

// UnsupportedKindError is a checked reply with Count entries of kinds that the request did not name. Kinds are those
// kinds, each once, and Known are its other entries. Latest is the position that the reply is signed for. Kinds and
// Latest are zero where the client does not say them.
type UnsupportedKindError struct {
	Count  int
	Kinds  []Kind
	Known  []Entry
	Latest Position
	Wait   time.Duration
}

func (e *UnsupportedKindError) Error() string {
	text := fmt.Sprintf("the sign-in service ended %d records of a kind that this program does not know", e.Count)
	for i, kind := range e.Kinds {
		switch i {
		case 0:
			text += fmt.Sprintf(": %.40s", kind)
		case mostKindsNamed:
			return text + fmt.Sprintf(", and %d more", len(e.Kinds)-i)
		default:
			text += fmt.Sprintf(", %.40s", kind)
		}
	}
	return text
}

// Client asks the sign-in service and checks the signature of each reply. Changes waits at the service until
// there is an entry after the position, or for about a second. highest is the highest position that the service has
// signed so far, and zero before the first one. Where the list is behind it, has another entry at its number or has
// another history, the answer is a RestartError with no entry.
type Client interface {
	Changes(ctx context.Context, after, highest Position) (Changes, error)
	Snapshot(ctx context.Context, from Cursor, highest Position) (Page, error)
}

// Authority is the Client that asks a sign-in service over HTTP.
type Authority struct{ Client *signinclient.Client }

// Changes is the one of Client.
func (a Authority) Changes(ctx context.Context, after, highest Position) (Changes, error) {
	changes, err := a.Client.Changes(ctx, after)
	if err != nil {
		return Changes{}, translated(highest, err)
	}
	if reason := Against(highest, changes.Position); reason != "" {
		return Changes{}, &RestartError{Reason: reason, Latest: changes.Position, Wait: changes.Wait}
	}
	return changes, nil
}

// Snapshot is the one of Client.
func (a Authority) Snapshot(ctx context.Context, from Cursor, highest Position) (Page, error) {
	page, err := a.Client.Snapshot(ctx, from)
	if err != nil {
		return Page{}, translated(highest, err)
	}
	if reason := Against(highest, page.Position); reason != "" {
		return Page{}, &RestartError{Reason: reason, Latest: page.Position, Wait: page.Wait}
	}
	return page, nil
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

func translated(highest Position, err error) error {
	var restart *RestartError
	var unsupported *signinclient.UnsupportedKindError
	switch {
	case errors.As(err, &restart):
		return &RestartError{Reason: cmp.Or(Against(highest, restart.Latest), restart.Reason), Latest: restart.Latest, Wait: restart.Wait}
	case errors.As(err, &unsupported):
		return &UnsupportedKindError{Count: unsupported.Count, Known: unsupported.Known, Wait: unsupported.Wait}
	}
	return err
}
