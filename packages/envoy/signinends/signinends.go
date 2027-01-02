// Package signinends reads the signed list of what has ended at a sign-in service: tokens, credentials,
// sign-ins, registrations, bindings, persons and services. A program that lets agents in by that service's
// word reads it, refuses what has ended and ends the connections that stand.
//
// The package imports nothing of such a program, keeps no state and reads no clock. Its caller gives each Read
// what it has stored and the time just before, and applies each Reply that Read hands over.
package signinends

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrRewound is the error of a Read that found the list behind the position of its caller, or with another
// entry at that place, in one and the same history. The service can have been restored from a backup without
// a new history, so somebody has to look at it before the list counts again.
var ErrRewound = errors.New("the list of the sign-in service has lost entries that were applied from it")

// Start is where a Read begins: what its caller has stored, and the time of its own clock just before the
// Read. The zero Position is that of a caller that has stored none. Broken says that the stop of a Broken is
// stored and that no CaughtUp came after it.
type Start struct {
	Position Position
	Broken   bool
	Asked    time.Time
}

// Step is what a Reply is for its caller.
type Step string

// A caller stores what each Step brings in one transaction, and only while its stored position is still
// Reply.From: another copy of it can have been faster, and the reply is then void.
//
// Current follows on From: its Ends, Position and Signed are stored with Asked, and from then on the list
// counts as read at Asked. It ends the stop of a CaughtUp, and is void after a Broken.
//
// Broken says that the list does not go on from From. Nobody may be let in by the list from then on, also
// after a restart of the caller, so the stop is stored.
//
// Whole brings each end of the list from its start. Only these are stored, and no position: nothing in the
// Reply proves one.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Only Ends is stored, so the time and the position of the last Current go on counting.
const (
	Current  Step = "current"
	Broken   Step = "broken"
	Whole    Step = "whole"
	CaughtUp Step = "caught_up"
	Unknown  Step = "unknown"
)

// Reply is one checked reply of the service, whole. From and Asked are those of the Start. History is the one
// that Ends stand in, and empty where the service did not name it: a first page with an end of an unknown kind
// tells none. Position and Signed are set for Current and CaughtUp alone, Unknown for Unknown alone, and Why
// for Broken alone.
type Reply struct {
	Step     Step
	From     Position
	Asked    time.Time
	History  string
	Ends     []Entry
	Position Position
	Signed   []byte
	Unknown  int
	Why      string
}

// Reader reads the list that Client asks for.
type Reader struct{ Client Client }

// Read asks the service once for what follows on start, or for the whole list where that is no place to go on
// from. It hands each reply to apply and answers how long the service asks its caller to wait before the next
// Read.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	t := turn{client: r.Client, start: start, apply: apply}
	if start.Position != (Position{}) && !start.Broken {
		wait, why, err := t.follow(ctx, Current, start.Position)
		if err != nil || why == "" {
			return wait, err
		}
		if err := t.hand(ctx, Reply{Step: Broken, Why: why}); err != nil {
			return wait, err
		}
	}
	at, err := t.whole(ctx)
	if err != nil {
		return 0, err
	}
	wait, why, err := t.follow(ctx, CaughtUp, at)
	if why != "" {
		err = fmt.Errorf("signinends: the list does not go on from the whole list: %s", why)
	}
	return wait, err
}

type turn struct {
	client Client
	start  Start
	apply  func(context.Context, Reply) error
}

func (t turn) hand(ctx context.Context, reply Reply) error {
	reply.From, reply.Asked = t.start.Position, t.start.Asked
	return t.apply(ctx, reply)
}

func (t turn) follow(ctx context.Context, step Step, after Position) (wait time.Duration, broken string, err error) {
	changes, err := t.client.Changes(ctx, after)
	var restart *RestartError
	switch {
	case errors.As(err, &restart):
		return restart.Wait, restart.Error(), nil
	case err != nil:
		return t.failed(ctx, after.History, nil, err)
	}
	if why := gap(after, changes); why != "" {
		return changes.Wait, why, nil
	}
	return changes.Wait, "", t.hand(ctx, Reply{
		Step: step, History: changes.Position.History, Ends: changes.Entries, Position: changes.Position, Signed: changes.Signed,
	})
}

func (t turn) failed(ctx context.Context, history string, before []Entry, err error) (wait time.Duration, broken string, _ error) {
	var unsupported *UnsupportedKindError
	if !errors.As(err, &unsupported) {
		return 0, "", fmt.Errorf("signinends: ask the sign-in service: %w", err)
	}
	if refused := t.hand(ctx, Reply{
		Step: Unknown, History: history, Ends: slices.Concat(before, unsupported.Known), Unknown: unsupported.Count,
	}); refused != nil {
		return unsupported.Wait, "", refused
	}
	return unsupported.Wait, "", fmt.Errorf("signinends: %w", err)
}

func gap(after Position, changes Changes) string {
	last := after
	for _, entry := range changes.Entries {
		if entry.Number != last.Number+1 {
			return fmt.Sprintf("entry %d follows on entry %d", entry.Number, last.Number)
		}
		last.Number, last.EntryID = entry.Number, entry.ID
	}
	if changes.Position != last {
		return fmt.Sprintf("the entries end at %d and the reply at %d", last.Number, changes.Position.Number)
	}
	return ""
}

func (t turn) whole(ctx context.Context) (at Position, err error) {
	var ends []Entry
	for from, last := (Cursor{}), false; !last; {
		page, err := t.client.Snapshot(ctx, from)
		if err != nil {
			_, _, err = t.failed(ctx, at.History, ends, err)
			return Position{}, err
		}
		if from == (Cursor{}) {
			at = page.Position
		}
		if why := misfit(from, at, page); why != "" {
			return Position{}, fmt.Errorf("signinends: the pages of the list make no whole: %s", why)
		}
		ends, from, last = append(ends, page.Entries...), page.Next, page.Last
	}
	if err := t.hand(ctx, Reply{Step: Whole, History: at.History, Ends: ends}); err != nil {
		return Position{}, err
	}
	if lost(t.start.Position, at, ends) {
		return Position{}, fmt.Errorf("signinends: %w: entry %d of the history %s was applied, and the list is at entry %d",
			ErrRewound, t.start.Position.Number, t.start.Position.History, at.Number)
	}
	return at, nil
}

func misfit(from Cursor, at Position, page Page) string {
	if page.Position != at {
		return fmt.Sprintf("a page at entry %d follows on one at entry %d", page.Position.Number, at.Number)
	}
	last := from.After
	for _, entry := range page.Entries {
		if entry.Number <= last || entry.Number > at.Number || entry.Number == at.Number && entry.ID != at.EntryID {
			return fmt.Sprintf("entry %d follows on entry %d of a list at entry %d", entry.Number, last, at.Number)
		}
		last = entry.Number
	}
	if !page.Last && (page.Next != Cursor{At: at, After: last} || last == from.After) {
		return fmt.Sprintf("the page after entry %d begins after entry %d", last, page.Next.After)
	}
	return ""
}

func lost(applied, at Position, ends []Entry) bool {
	if applied.History != at.History {
		return false
	}
	return at.Number < applied.Number || at.Number == applied.Number && at != applied || slices.ContainsFunc(ends, func(end Entry) bool {
		return end.Number == applied.Number && end.ID != applied.EntryID
	})
}
