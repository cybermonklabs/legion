// Package records reads the lists of fan-out's sessions in the form in which the read service stores them:
// the entries on a session's list subject in the log, and the session's record of its newest two.
package records

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Decoder is the slice.ListDecoder of the stored form.
type Decoder struct{}

type rights struct {
	context string
	scope   native.CanonicalScope
}

func (r rights) Context() string    { return r.context }
func (r rights) Projects() []string { return r.scope.Projects }

// ReaderOf says what the rights of an entry open, as route.NewVisibility asks it. Rights that Decoder did
// not read open nothing.
func ReaderOf(session string, of route.Rights) visible.Reader {
	stated, _ := of.(rights)
	return visible.ReaderOf(session, stated.scope)
}

// DecodeList reads an entry without its number and its stored time, which the message has.
func (Decoder) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	stored, err := listentry.Decode(header, body)
	if err != nil {
		return route.ListEntry{}, err
	}
	entry, err := entryOf(strings.TrimPrefix(subject, native.SessionListPrefix), stored.List)
	entry.WriteID, entry.WriteBefore = stored.Write, stored.WriteBefore
	return entry, err
}

// ListOrigin reads what an entry says of its own origin.
func (Decoder) ListOrigin(_ string, header map[string][]string, body []byte) (slice.ListOrigin, error) {
	stored, err := listentry.Decode(header, body)
	if err != nil {
		return slice.ListOrigin{}, err
	}
	origin := originOf(stored.List)
	origin.Before = stored.Before
	return origin, nil
}

func originOf(list listentry.List) slice.ListOrigin {
	origin := slice.ListOrigin{FirstWrite: list.FirstWrite, RestsOn: orZero(list.RestsOn)}
	if from := list.From; from != nil {
		origin.From = look.Known{LogID: from.LogID, Seq: from.LogSeq}
	}
	return origin
}

func entryOf(session string, list listentry.List) (route.ListEntry, error) {
	entry := route.ListEntry{
		Session: session, Kind: kindOf(list), Topics: list.Topics, Change: orZero(list.CameBy), FirstSeq: orZero(list.FirstSeq),
	}
	if list.Handover != nil {
		entry.Successor = list.Handover.To
	}
	stated := rights{context: list.ContextID}
	if err := json.Unmarshal(list.Scope, &stated.scope); err != nil {
		return route.ListEntry{}, fmt.Errorf("records: the scope of a list of %s: %w", session, err)
	}
	entry.Rights = stated
	return entry, nil
}

func kindOf(list listentry.List) string {
	switch (listentry.Entry{List: list}).Kind() {
	case listentry.OwnEnd:
		return route.EntryOwnEnd
	case listentry.MoveEnd:
		return route.EntryMoveBackEnd
	case listentry.Handover:
		return route.EntryHandover
	default:
		return route.EntryList
	}
}

func orZero(n *uint64) uint64 { return *cmp.Or(n, new(uint64)) }
