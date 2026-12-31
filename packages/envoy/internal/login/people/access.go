package people

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/accesswire"
)

// Access reads the applied list within the statements of a sign-in, so that it costs no trip of its own.
// It keeps the list that it opened last, and a statement sends the list's bytes only where they are other
// ones. No sign-in is judged by a list whose hash its own statement did not answer. Keys are Dispatch's,
// and CutOn is that of Store.
//
// A broker without a hub cuts nothing, so its CutOn is false also where the copies at the hub cut. It then
// counts the contact from the newest answer, and they from the newest whose cuts have begun. A listener's
// question can tell the two apart for seconds alone: once the older time is ten minutes old, the next
// round of a copy at the hub stores that the contact is lost (Store.ExpireContact), and that counts for both.
//
// A nil Access is a stack without a Dispatch: its statements are the same, and give no State.
type Access struct {
	Keys  accesswire.Keys
	CutOn bool
	last  atomic.Pointer[Source]
}

// Reading is what one statement reads of the applied list, by SelectReading.
type Reading struct {
	access          *Access
	kept            *Source
	epoch           *int64
	hash, signed    *string
	body            []byte
	lost            *bool
	at, begunAt     *time.Time
	left, begunLeft *time.Duration
}

const countedHash = `case when fresh_after is null then coalesce(hash, '') else '' end`

// SelectReading is the select of a Reading, for a statement to read beside its own rows. known is the
// statement's parameter for Reading.Known. It locks nothing, so no sign-in waits for Apply. It has no row
// where the state has none, so the statement has to join it to a row of its own. It names the row's key,
// since the login's pools refuse table scans: PostgreSQL before 18 counts one as so costly that it compiles
// the statement at every sign-in.
func SelectReading(schema, known string) string {
	other := `nullif(` + countedHash + `, '') <> ` + known + `::text`
	return `select epoch, ` + countedHash + ` as hash,
			signed_record, case when ` + other + ` then body end as body,
			lost, contact_at, begun_contact_at, contact_at + ` + contactLasts + ` - clock_timestamp() as contact_left,
			begun_contact_at + ` + contactLasts + ` - clock_timestamp() as begun_contact_left
		from ` + Store{Schema: schema}.table() + ` where one`
}

// Reading begins the reading of one statement.
func (a *Access) Reading() *Reading {
	r := &Reading{access: a}
	if a != nil {
		r.kept = a.last.Load()
	}
	return r
}

// Known is the hash of the list that the statement need not send, and nil where it is to send none.
func (r *Reading) Known() *string {
	if r.access == nil {
		return nil
	}
	known := ""
	if r.kept != nil {
		known = r.kept.Record.Hash()
	}
	return &known
}

// Into is where to scan the columns of SelectReading, in their order.
func (r *Reading) Into() []any {
	return []any{&r.epoch, &r.hash, &r.signed, &r.body, &r.lost, &r.at, &r.begunAt, &r.left, &r.begunLeft}
}

// State is the applied list as the statement read it, nil for a nil Access.
func (r *Reading) State() *State {
	switch {
	case r.access == nil:
		return nil
	case r.epoch == nil:
		return &State{Unread: ErrNoState}
	}
	at, left := r.at, r.left
	if r.access.CutOn {
		at, left = r.begunAt, r.begunLeft
	}
	state := &State{Epoch: *r.epoch, Hash: *r.hash}
	if at != nil {
		state.ContactAt = *at
	}
	if state.Hash == "" {
		return state
	}
	source := r.kept
	if source == nil || source.Record.Hash() != state.Hash {
		opened, err := OpenSource(*r.signed, r.body, r.access.Keys)
		if err != nil {
			state.Hash = ""
			state.Unread = err
			return state
		}
		source = &opened
		r.access.last.Store(source)
	}
	if source.Record.String() != *r.signed {
		record, err := accesswire.ParseRecord(*r.signed)
		if err == nil {
			err = r.access.Keys.VerifyRecord(record)
		}
		if err == nil && record.Hash() != state.Hash {
			err = ErrSource
		}
		if err != nil {
			state.Hash = ""
			state.Unread = fmt.Errorf("%w: %w", ErrSource, err)
			return state
		}
		updated := *source
		updated.Record = record
		source = &updated
		r.access.last.Store(source)
	}
	state.Source = *source
	if left != nil && !*r.lost {
		state.Left = max(*left, 0)
	}
	state.Usable = state.Left > 0
	return state
}

// Changed says that a sign-in was judged by another list than the one that is applied now, and that
// nothing of it is stored. It has to be judged again, by State.
type Changed struct{ State State }

func (*Changed) Error() string {
	return "people: Dispatch's access list has changed since the sign-in was judged"
}
