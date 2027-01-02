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

// ErrBroken is the error of a Read whose last Reply was a Broken: the whole list gave no place to go on from
// either.
var ErrBroken = errors.New("the list of the sign-in service does not go on")

// Start is where a Read begins: what its caller has stored, and the time of its own clock just before the
// Read. The zero Position is that of a caller that has stored none. Broken says that the stop of a Broken or
// an Unknown is stored and that no CaughtUp came after it.
type Start struct {
	Position Position
	Broken   bool
	Asked    time.Time
}

// Step is what a Reply is for its caller.
type Step string

// A caller stores what each Step brings in one transaction, and only while its stored position is still
// Reply.From: another copy of it can have been faster, and the reply is then void, before anybody is told of it.
//
// Current follows on From: its Ends, Position and Signed are stored with Asked, and from then on the list
// counts as read at Asked. It ends the stop of a CaughtUp, and is void after a Broken and an Unknown.
//
// Broken says that the list does not go on from From, or contradicts itself. Nobody may be let in by the list
// from then on, also after a restart of the caller, so the stop is stored, and somebody has to be told. From a
// zero Position there is nothing to stop, and somebody has to be told all the same.
//
// Whole brings each end of the list from its start. Only these are stored, and no position: nothing in the
// Reply proves one.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Its Ends are stored with a stop as that of a Broken, and neither a position nor a time.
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
// for Broken and Unknown.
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

// Read asks the service once for what follows on start, and for the whole list where that is no place to go on
// from or where start is Broken. It hands each reply to apply and answers how long the service asks its caller
// to wait before the next Read.
//
// A Broken start has it ask for what follows first too: a page with an end of an unknown kind does not say
// where the next one begins, so only that reply brings the known ends behind it.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	t := turn{client: r.Client, start: start, apply: apply}
	if start.Position != (Position{}) {
		changes, why, err := t.changes(ctx, start.Position)
		switch {
		case err != nil:
			return changes.Wait, err
		case start.Broken:
		case why == "":
			return changes.Wait, t.hand(ctx, following(Current, changes))
		default:
			if err := t.hand(ctx, Reply{Step: Broken, Why: why}); err != nil {
				return changes.Wait, err
			}
		}
	}
	at, err := t.whole(ctx)
	if err != nil {
		return 0, err
	}
	changes, why, err := t.changes(ctx, at)
	switch {
	case err != nil:
		return changes.Wait, err
	case why != "":
		return changes.Wait, t.fail(ctx, why)
	}
	return changes.Wait, t.hand(ctx, following(CaughtUp, changes))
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

func (t turn) fail(ctx context.Context, why string) error {
	if err := t.hand(ctx, Reply{Step: Broken, Why: why}); err != nil {
		return err
	}
	return fmt.Errorf("signinends: %w: %s", ErrBroken, why)
}

func following(step Step, changes Changes) Reply {
	return Reply{Step: step, History: changes.Position.History, Ends: changes.Entries, Position: changes.Position, Signed: changes.Signed}
}

func (t turn) changes(ctx context.Context, after Position) (changes Changes, broken string, err error) {
	changes, err = t.client.Changes(ctx, after)
	var restart *RestartError
	var unsupported *UnsupportedKindError
	switch {
	case errors.As(err, &restart):
		return Changes{Wait: restart.Wait}, restart.Error(), nil
	case errors.Is(err, ErrMalformed):
		return Changes{}, err.Error(), nil
	case errors.As(err, &unsupported):
		return Changes{Wait: unsupported.Wait}, "", t.unknown(ctx, after.History, nil, unsupported)
	case err != nil:
		return Changes{}, "", fmt.Errorf("signinends: ask for the changes of the list: %w", err)
	}
	last, ids := after, entryIDs{after.EntryID: true}
	if broken = advance(&last, ids, changes.Entries); broken == "" && changes.Position != last {
		broken = fmt.Sprintf("the entries end at %d and the reply at %d", last.Number, changes.Position.Number)
	}
	return changes, broken, nil
}

func (t turn) unknown(ctx context.Context, history string, before []Entry, unsupported *UnsupportedKindError) error {
	if err := t.hand(ctx, Reply{
		Step: Unknown, History: history, Ends: slices.Concat(before, unsupported.Known), Unknown: unsupported.Count, Why: unsupported.Error(),
	}); err != nil {
		return err
	}
	return fmt.Errorf("signinends: %w", unsupported)
}

type entryIDs map[string]bool

func (ids entryIDs) repeats(entry Entry) bool {
	known := ids[entry.ID]
	ids[entry.ID] = true
	return known
}

func advance(last *Position, ids entryIDs, entries []Entry) (broken string) {
	for _, entry := range entries {
		if entry.Number != last.Number+1 {
			return fmt.Sprintf("entry %d follows on entry %d", entry.Number, last.Number)
		}
		if ids.repeats(entry) {
			return fmt.Sprintf("entry %d has the ID of another entry", entry.Number)
		}
		last.Number, last.EntryID = entry.Number, entry.ID
	}
	return ""
}

func (t turn) whole(ctx context.Context) (Position, error) {
	var ends []Entry
	var at, last Position
	ids := entryIDs{"": true}
	for from, more := (Cursor{}), true; more; {
		page, err := t.client.Snapshot(ctx, from)
		var unsupported *UnsupportedKindError
		switch {
		case errors.As(err, &unsupported):
			return Position{}, t.unknown(ctx, at.History, ends, unsupported)
		case errors.Is(err, ErrMalformed):
			return Position{}, t.fail(ctx, err.Error())
		case err != nil:
			return Position{}, fmt.Errorf("signinends: ask for the whole list: %w", err)
		}
		if from == (Cursor{}) {
			at, last.History = page.Position, page.Position.History
		}
		before := last.Number
		broken := advance(&last, ids, page.Entries)
		switch {
		case broken != "":
		case page.Position != at:
			broken = fmt.Sprintf("a page at entry %d follows on one at entry %d", page.Position.Number, at.Number)
		case page.Last && last != at:
			broken = fmt.Sprintf("the pages end at entry %d of %d", last.Number, at.Number)
		case !page.Last && (page.Next != Cursor{At: at, After: last.Number} || last.Number == before || last.Number > at.Number):
			broken = fmt.Sprintf("the page after entry %d of %d begins after entry %d", last.Number, at.Number, page.Next.After)
		}
		if broken != "" {
			return Position{}, t.fail(ctx, "the pages make no whole list: "+broken)
		}
		ends, from, more = append(ends, page.Entries...), page.Next, !page.Last
	}
	if err := t.hand(ctx, Reply{Step: Whole, History: at.History, Ends: ends}); err != nil {
		return Position{}, err
	}
	if applied := t.start.Position; applied.History == at.History && !holds(at, ends, applied) {
		return Position{}, t.fail(ctx, fmt.Sprintf("the list has lost entries: entry %d of its history was applied, and is not in it", applied.Number))
	}
	return at, nil
}

func holds(at Position, ends []Entry, applied Position) bool {
	return applied.Number == 0 || applied.Number <= at.Number && ends[applied.Number-1].ID == applied.EntryID
}
