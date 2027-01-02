// Package signinends reads the signed list of what has ended at a sign-in service: tokens, credentials,
// sign-ins, registrations, bindings, persons and services. A program that lets agents in by that service's
// word reads it, refuses what has ended and ends the connections that stand.
//
// The package imports nothing of such a program, keeps no state and reads no clock. Its caller gives each Read
// what it has stored and the time just before, and applies each Reply that Read hands over.
package signinends

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MaxRecordID is the most bytes that the ID of a record has. An entry with a longer one puts the list in doubt,
// since an end that a program cannot store is an end that it cannot hold to.
const MaxRecordID = 2048

// ErrBroken is the error of a Read whose last Reply was a Broken or a Doubted: the whole list gave no place to
// go on from either.
var ErrBroken = errors.New("the list of the sign-in service does not go on")

// Start is where a Read begins: what its caller has stored, and the time of its own clock just before the
// Read. The zero Position is that of a caller that has stored none. Broken says that the stop of a Broken or
// an Unknown is stored and that no CaughtUp came after it. Doubted is the Reply.History of a stored Doubted,
// and empty where none is.
type Start struct {
	Position Position
	Broken   bool
	Doubted  string
	Asked    time.Time
}

// Step is what a Reply is for its caller.
type Step string

// A caller stores what each Step brings in one transaction, and only while its stored position is still that of
// Reply.Start: another copy of it can have been faster, and the reply is then void, before anybody is told of it.
//
// Current follows on that position: its Ends, Position and Signed are stored with Start.Asked, and from then on
// the list counts as read at that time. It ends the stop of a CaughtUp, and is void during each other one.
//
// Broken says that entries are missing after that position, or that the service cannot go on from it. Nobody may
// be let in by the list from then on, also after a restart of the caller, so the stop is stored, and somebody
// has to be told. The next CaughtUp ends it.
//
// Doubted says that the list has gone back or contradicts itself, in Reply.History. It is stored as a Broken is,
// and no Broken and no Unknown takes its place. No number of good replies ends it: only a CaughtUp of another
// history does, or somebody who has looked at the service and has the caller forget its position.
//
// A Doubted goes over once for a history: a Read that starts with it says ErrBroken alone.
//
// From a zero Position there is nothing that a Broken or a Doubted could stop, since nobody gets in without a
// position, and somebody has to be told all the same.
//
// Whole brings each end of the list from its start, or those that stand in one reply with an entry that nobody can
// store. Only these are stored, and no position: nothing in the Reply proves one.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current. It
// is void where a Doubted is stored that Start.Doubted did not name.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Its Ends are stored with a stop as that of a Broken, and neither a position nor a time.
const (
	Current  Step = "current"
	Broken   Step = "broken"
	Doubted  Step = "doubted"
	Whole    Step = "whole"
	CaughtUp Step = "caught_up"
	Unknown  Step = "unknown"
)

// Reply is one checked reply of the service, whole. Start is that of the Read. History is the one that Ends
// stand in or that a Doubted is about, and empty where the service did not name it: a first page with an end of
// an unknown kind tells none. Position and Signed are set for Current and CaughtUp alone, Unknown for Unknown
// alone, and Why for Broken, Doubted and Unknown.
type Reply struct {
	Step     Step
	Start    Start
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
// from or where start has a stop. It hands each reply to apply and answers how long the service asks its caller
// to wait before the next Read.
//
// During a stop it asks for what follows first too: a page with an end of an unknown kind does not say where the
// next one begins, so only that reply brings the known ends behind it.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	t := turn{client: r.Client, start: start, apply: apply, history: start.Position.History, doubted: start.Doubted}
	if start.Position != (Position{}) {
		changes, fault, err := t.changes(ctx, start.Position)
		stopped := start.Broken || start.Doubted != ""
		switch {
		case err != nil:
			return changes.Wait, err
		case fault == nil && !stopped:
			return changes.Wait, t.hand(ctx, following(Current, changes))
		case fault != nil && (fault.doubt || !stopped):
			if err := t.tell(ctx, fault); err != nil {
				return changes.Wait, err
			}
		}
	}
	at, err := t.whole(ctx)
	if err != nil {
		return 0, err
	}
	changes, fault, err := t.changes(ctx, at)
	switch {
	case err != nil:
		return changes.Wait, err
	case fault != nil:
		return changes.Wait, t.fail(ctx, fault)
	}
	return changes.Wait, t.hand(ctx, following(CaughtUp, changes))
}

type turn struct {
	client           Client
	start            Start
	apply            func(context.Context, Reply) error
	history, doubted string
}

type flaw struct {
	why   string
	doubt bool
}

func gap(format string, args ...any) *flaw { return &flaw{why: clean(fmt.Sprintf(format, args...))} }

func doubt(format string, args ...any) *flaw {
	return &flaw{why: clean(fmt.Sprintf(format, args...)), doubt: true}
}

// clean is for the words of a client's error, which the caller stores: a database refuses a zero byte and damaged
// text.
func clean(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "?")
}

func (t *turn) hand(ctx context.Context, reply Reply) error {
	reply.Start = t.start
	return t.apply(ctx, reply)
}

func (t *turn) tell(ctx context.Context, fault *flaw) error {
	switch {
	case !fault.doubt:
		return t.hand(ctx, Reply{Step: Broken, Why: fault.why})
	case t.doubted != "" && t.doubted == t.history:
		return nil
	}
	t.doubted = t.history
	return t.hand(ctx, Reply{Step: Doubted, History: t.history, Why: fault.why})
}

func (t *turn) fail(ctx context.Context, fault *flaw) error {
	if err := t.tell(ctx, fault); err != nil {
		return err
	}
	return fmt.Errorf("signinends: %w: %s", ErrBroken, fault.why)
}

func following(step Step, changes Changes) Reply {
	return Reply{Step: step, History: changes.Position.History, Ends: changes.Entries, Position: changes.Position, Signed: changes.Signed}
}

func (t *turn) changes(ctx context.Context, after Position) (Changes, *flaw, error) {
	changes, err := t.client.Changes(ctx, after)
	var restart *RestartError
	var unsupported *UnsupportedKindError
	switch {
	case errors.As(err, &restart):
		t.history = cmp.Or(restart.Latest.History, t.history)
		return Changes{Wait: restart.Wait}, refusal(after, restart), nil
	case errors.Is(err, ErrMalformed):
		return Changes{}, doubt("%v", err), nil
	case errors.As(err, &unsupported):
		return Changes{Wait: unsupported.Wait}, nil, t.unknown(ctx, after.History, nil, nil, unsupported)
	case err != nil:
		return Changes{}, nil, fmt.Errorf("signinends: ask for the changes of the list: %w", err)
	}
	last, ids := after, entryIDs{after.EntryID: true}
	if fault := advance(&last, ids, changes.Entries); fault != nil {
		return changes, fault, nil
	}
	if fault := short(last, changes.Position); fault != nil {
		return changes, fault, nil
	}
	ends, fault := storable(changes.Entries)
	if fault == nil || len(ends) == 0 {
		return changes, fault, nil
	}
	return changes, fault, t.hand(ctx, Reply{Step: Whole, History: after.History, Ends: ends})
}

func refusal(after Position, restart *RestartError) *flaw {
	latest := restart.Latest
	switch {
	case latest.History != after.History || latest.Number > after.Number:
		return gap("%v", restart)
	case latest.Number < after.Number:
		return doubt("the list has gone back from entry %d to entry %d", after.Number, latest.Number)
	case latest.EntryID != after.EntryID:
		return doubt("entry %d, which was applied, has another ID now", after.Number)
	}
	return gap("%v", restart)
}

func short(last, at Position) *flaw {
	switch {
	case at == last:
		return nil
	case at.History == last.History && at.Number > last.Number:
		return gap("the entries end at %d, and the list is at %d", last.Number, at.Number)
	}
	return doubt("the entries end at %d, and the reply says %d with another ID or in another history", last.Number, at.Number)
}

func (t *turn) unknown(ctx context.Context, history string, before []Entry, earlier *flaw, unsupported *UnsupportedKindError) error {
	known, fault := storable(unsupported.Known)
	if err := t.hand(ctx, Reply{
		Step: Unknown, History: history, Ends: slices.Concat(before, known), Unknown: unsupported.Count, Why: unsupported.Error(),
	}); err != nil {
		return err
	}
	if fault := cmp.Or(earlier, fault); fault != nil {
		return t.fail(ctx, fault)
	}
	return fmt.Errorf("signinends: %w", unsupported)
}

// storable leaves out each entry that no caller can store, and fault is that of the first one.
func storable(entries []Entry) (ends []Entry, fault *flaw) {
	for _, entry := range entries {
		if unstorable := refused(entry); unstorable != nil {
			fault = cmp.Or(fault, unstorable)
			continue
		}
		ends = append(ends, entry)
	}
	return ends, fault
}

func refused(entry Entry) *flaw {
	switch {
	case !named(entry.ID):
		return doubt("entry %d has an ID that is empty or no text", entry.Number)
	case !named(entry.RecordID):
		return doubt("the record of entry %d has an ID that is empty or no text", entry.Number)
	case len(entry.RecordID) > MaxRecordID:
		return doubt("the record of entry %d has an ID of %d bytes, and the most is %d", entry.Number, len(entry.RecordID), MaxRecordID)
	}
	return nil
}

func named(id string) bool { return id != "" && id == clean(id) }

type entryIDs map[string]bool

func (ids entryIDs) repeats(entry Entry) bool {
	known := ids[entry.ID]
	ids[entry.ID] = true
	return known
}

func advance(last *Position, ids entryIDs, entries []Entry) *flaw {
	for _, entry := range entries {
		switch {
		case entry.Number > last.Number+1:
			return gap("entry %d follows on entry %d", entry.Number, last.Number)
		case entry.Number <= last.Number:
			return doubt("entry %d follows on entry %d", entry.Number, last.Number)
		case entry.ID != "" && ids.repeats(entry):
			return doubt("entry %d has the ID of another entry", entry.Number)
		}
		last.Number, last.EntryID = entry.Number, entry.ID
	}
	return nil
}

func (t *turn) whole(ctx context.Context) (Position, error) {
	var ends []Entry
	var unstored *flaw
	var at, last Position
	ids := entryIDs{}
	for from, more := (Cursor{}), true; more; {
		page, err := t.client.Snapshot(ctx, from)
		var unsupported *UnsupportedKindError
		switch {
		case errors.As(err, &unsupported):
			return Position{}, t.unknown(ctx, at.History, ends, unstored, unsupported)
		case errors.Is(err, ErrMalformed):
			return Position{}, t.fail(ctx, doubt("%v", err))
		case err != nil:
			return Position{}, fmt.Errorf("signinends: ask for the whole list: %w", err)
		}
		if from == (Cursor{}) {
			if !named(page.Position.History) {
				return Position{}, t.fail(ctx, doubt("the whole list has a history that is empty or no text"))
			}
			at, last.History, t.history = page.Position, page.Position.History, page.Position.History
		}
		if fault := follow(&last, ids, at, page); fault != nil {
			return Position{}, t.fail(ctx, fault)
		}
		kept, fault := storable(page.Entries)
		ends, unstored = append(ends, kept...), cmp.Or(unstored, fault)
		from, more = page.Next, !page.Last
	}
	if err := t.hand(ctx, Reply{Step: Whole, History: at.History, Ends: ends}); err != nil {
		return Position{}, err
	}
	applied := t.start.Position
	switch {
	case unstored != nil:
		return Position{}, t.fail(ctx, unstored)
	case t.doubted != "" && (at.History == t.doubted || at.History == applied.History):
		return Position{}, fmt.Errorf("signinends: %w: it was in doubt, and its history is not a new one", ErrBroken)
	case applied.History == at.History && !holds(at, ends, applied):
		return Position{}, t.fail(ctx, doubt("the list has lost entry %d, which was applied", applied.Number))
	}
	return at, nil
}

func follow(last *Position, ids entryIDs, at Position, page Page) *flaw {
	before := last.Number
	if fault := advance(last, ids, page.Entries); fault != nil {
		return fault
	}
	switch {
	case page.Position != at:
		return doubt("a page at entry %d follows on one at entry %d", page.Position.Number, at.Number)
	case page.Last:
		return short(*last, at)
	case page.Next != Cursor{At: at, After: last.Number} || last.Number == before || last.Number > at.Number:
		return doubt("the page after entry %d of %d begins after entry %d", last.Number, at.Number, page.Next.After)
	}
	return nil
}

func holds(at Position, ends []Entry, applied Position) bool {
	return applied.Number == 0 || applied.Number <= at.Number && ends[applied.Number-1].ID == applied.EntryID
}
