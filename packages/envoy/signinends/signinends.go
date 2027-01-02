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
	"time"

	"github.com/sjawhar/envoy/signinclient"
)

// ErrBroken is the error of a Read that found no place to go on from, or that began with a Doubted.
var ErrBroken = errors.New("the list of the sign-in service does not go on")

// Start is where a Read begins: what its caller has stored, and the time of its own clock just before the
// Read. The zero Position is that of a caller that has stored none. Seen are the stored positions of each Seen that
// no Current and no CaughtUp has deleted. Broken says that the stop of a Broken is stored and that no CaughtUp came after it,
// and Doubted that the one of a Doubted is.
type Start struct {
	Position Position
	Seen     []Position
	Broken   bool
	Doubted  bool
	Asked    time.Time
}

// Step is what a Reply is for its caller.
type Step string

// A caller stores what each Step brings in one transaction, and only while its stored position is still that of
// Reply.Start: another copy of it can have been faster, and the reply is then void, before anybody is told of it.
// During a stored Doubted each other reply is void too, since an end is for good and such a list proves none.
//
// Seen says that the service has signed Position, which is not applied yet. It goes over before anything else of its
// reply, and is stored beside the applied position and each other Seen: it moves neither that position nor the time of
// the last confirmation. So a list that has lost or replaced entries is found also where the caller had applied none of
// them, and after a restart of it. Two copies can each store another entry of one number, or another history. That is a
// stop as that of a Doubted, and a Start with them says Doubted.
//
// Current follows on the applied position: its Ends, Position and Signed are stored with Start.Asked, and from then
// on the list counts as read at that time. It ends the stop of a CaughtUp, and is void during each other one. The
// stored Seen up to Position are deleted with it. Each of them has to be in Reply.Seen, and the reply is void where one
// is not.
//
// Broken says that the service cannot go on from that position. Nobody may be let in by the list from then on, also
// after a restart of the caller, and each connection that was let in by it has to go. So the stop is stored, and somebody
// has to be told. The whole list follows in the same Read, and the next CaughtUp ends the stop.
//
// Doubted says that the list has gone back, contradicts itself or has begun another history. It is stored as a Broken
// is, and no other stop takes its place. No reply ends it, not even one of a new history: somebody looks at the
// service, and then has the caller forget its position and each Seen. Until then a Read asks the service nothing.
//
// From a zero Position nobody is let in, and a Broken there stops nothing. A Doubted is stored there too, and holds back
// the first CaughtUp.
//
// Whole brings each end of the list from its start. Only these are stored, and no position: nothing in the Reply
// proves one.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Its Ends are stored, and neither a position nor a time. It is no stop and ends none: the list counts until its last
// confirmation is too old, and a caller that knows the kinds goes on from its position. After a Doubted of the same
// reply it brings no ends.
const (
	Seen     Step = "seen"
	Current  Step = "current"
	Broken   Step = "broken"
	Doubted  Step = "doubted"
	Whole    Step = "whole"
	CaughtUp Step = "caught_up"
	Unknown  Step = "unknown"
)

// Reply is one checked reply of the service, whole. Start is that of the Read. History is the one that Ends
// stand in. Position is set for Seen, and with Signed and Seen for Current and CaughtUp, Unknown for Unknown alone,
// and Why for Broken, Doubted and Unknown. Seen is each position that the Read has found in the list, so one that
// another copy has stored meanwhile is in it where the list has it.
type Reply struct {
	Step     Step
	Start    Start
	History  string
	Ends     []Entry
	Position Position
	Signed   []byte
	Seen     []Position
	Unknown  int
	Why      string
}

// Reader reads the list that Client asks for.
type Reader struct{ Client Client }

// Read asks the service once for what follows on start, and for the whole list where that is no place to go on
// from or where start has the stop of a Broken. It hands each reply to apply and answers how long the service asks its
// caller to wait, also beside an error. It ends with the first Doubted, and a start with one asks the service nothing.
//
// During the stop of a Broken it asks for what follows first too: a page with an end of an unknown kind does not say
// where the next one begins, so only that reply brings the known ends behind it.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	if start.Doubted {
		return 0, fmt.Errorf("signinends: %w: it is in doubt until somebody has looked at the service", ErrBroken)
	}
	t := turn{client: r.Client, start: start, apply: apply, highest: start.Position, seen: slices.Clone(start.Seen), ids: entryIDs{}}
	for _, seen := range t.seen {
		if seen.Number >= t.highest.Number {
			t.highest = seen
		}
	}
	var wait time.Duration
	if start.Position != (Position{}) {
		changes, fault, err := t.changes(ctx, start.Position, !start.Broken)
		wait = changes.Wait
		switch {
		case err != nil:
			return wait, err
		case fault == nil && !start.Broken:
			return wait, t.move(ctx, Current, changes)
		case fault != nil && fault.doubt:
			return wait, t.fail(ctx, fault)
		case fault != nil && !start.Broken:
			if err := t.hand(ctx, Reply{Step: Broken, Why: fault.why}); err != nil {
				return wait, err
			}
		}
	}
	at, err := t.whole(ctx)
	if err != nil {
		return wait, err
	}
	changes, fault, err := t.changes(ctx, at, true)
	switch {
	case err != nil:
		return changes.Wait, err
	case fault != nil:
		return changes.Wait, t.fail(ctx, fault)
	}
	return changes.Wait, t.move(ctx, CaughtUp, changes)
}

type turn struct {
	client  Client
	start   Start
	apply   func(context.Context, Reply) error
	highest Position
	seen    []Position
	found   []Position
	ids     entryIDs
}

type flaw struct {
	why   string
	doubt bool
}

func doubt(format string, args ...any) *flaw {
	return &flaw{why: fmt.Sprintf(format, args...), doubt: true}
}

func tooLong(what, id string) *flaw {
	if len(id) <= MaxPlaceID {
		return nil
	}
	return doubt("%s has an ID of %d bytes, and the most is %d", what, len(id), MaxPlaceID)
}

func long(at Position) *flaw {
	return cmp.Or(tooLong("the history of the list", at.History), tooLong(fmt.Sprintf("entry %d", at.Number), at.EntryID))
}

func (t *turn) hand(ctx context.Context, reply Reply) error {
	reply.Start = t.start
	return t.apply(ctx, reply)
}

func (t *turn) fail(ctx context.Context, fault *flaw) error {
	step := Broken
	if fault.doubt {
		step = Doubted
	}
	if err := t.hand(ctx, Reply{Step: step, Why: fault.why}); err != nil {
		return err
	}
	return fmt.Errorf("signinends: %w: %s", ErrBroken, fault.why)
}

func (t *turn) find(history string, entries []Entry) {
	t.found = append(t.found, Position{History: history})
	for _, entry := range entries {
		t.found = append(t.found, Position{History: history, Number: entry.Number, EntryID: entry.ID})
	}
}

func (t *turn) move(ctx context.Context, step Step, changes Changes) error {
	t.find(changes.Position.History, changes.Entries)
	return t.hand(ctx, Reply{
		Step: step, History: changes.Position.History, Ends: changes.Entries, Position: changes.Position, Signed: changes.Signed, Seen: t.found,
	})
}

func (t *turn) against(at Position) *flaw {
	switch Against(t.highest, at) {
	case signinclient.ReasonHistory:
		return doubt("the service has begun another history")
	case signinclient.ReasonConflict:
		if at.Number == t.highest.Number {
			return changedID(at.Number)
		}
		return doubt("the list has gone back from entry %d to entry %d", t.highest.Number, at.Number)
	}
	return nil
}

func (t *turn) see(ctx context.Context, at Position) (*flaw, error) {
	if fault := cmp.Or(t.against(at), long(at)); fault != nil || at == t.highest {
		return fault, nil
	}
	if err := t.hand(ctx, Reply{Step: Seen, Position: at}); err != nil {
		return nil, err
	}
	t.highest, t.seen = at, append(t.seen, at)
	return nil, nil
}

func changedID(number int64) *flaw { return doubt("entry %d has another ID than before", number) }

func (t *turn) changed(history string, entries []Entry) *flaw {
	ids := map[int64]string{}
	for _, at := range append([]Position{t.start.Position}, t.seen...) {
		if at.History == history {
			ids[at.Number] = at.EntryID
		}
	}
	for _, entry := range entries {
		if id, stored := ids[entry.Number]; stored && id != entry.ID {
			return changedID(entry.Number)
		}
		if fault := long(Position{Number: entry.Number, EntryID: entry.ID}); fault != nil {
			return fault
		}
	}
	return nil
}

func (t *turn) changes(ctx context.Context, after Position, applies bool) (Changes, *flaw, error) {
	highest := t.highest
	switch {
	case highest.Number == after.Number:
		highest = after
	case highest.EntryID == after.EntryID:
		return Changes{}, doubt("entry %d has the ID of entry %d", highest.Number, after.Number), nil
	}
	changes, err := t.client.Changes(ctx, after, highest)
	var restart *RestartError
	var unsupported *UnsupportedKindError
	switch {
	case errors.As(err, &restart):
		fault, err := t.refused(ctx, restart)
		return Changes{Wait: restart.Wait}, fault, err
	case errors.Is(err, ErrMalformed):
		return Changes{}, doubt("%v", err), nil
	case errors.As(err, &unsupported):
		return Changes{Wait: unsupported.Wait}, nil, t.unknown(ctx, nil, unsupported)
	case err != nil:
		return Changes{}, nil, fmt.Errorf("signinends: ask for the changes of the list: %w", err)
	}
	fault := cmp.Or(t.changed(after.History, changes.Entries), t.ids.repeated(changes.Entries))
	if fault == nil && !applies {
		fault, err = t.see(ctx, changes.Position)
	}
	return changes, fault, err
}

func (t *turn) refused(ctx context.Context, restart *RestartError) (*flaw, error) {
	if restart.Reason != signinclient.ReasonGap {
		return cmp.Or(t.against(restart.Latest), doubt("%v", restart)), nil
	}
	fault, err := t.see(ctx, restart.Latest)
	return cmp.Or(fault, &flaw{why: restart.Error()}), err
}

func (t *turn) unknown(ctx context.Context, before []Entry, unsupported *UnsupportedKindError) error {
	history := unsupported.Latest.History
	fault := cmp.Or(t.changed(history, unsupported.Known), t.ids.repeated(unsupported.Known))
	if fault == nil {
		seen, err := t.see(ctx, unsupported.Latest)
		if err != nil {
			return err
		}
		fault = seen
	}
	reply := Reply{Step: Unknown, History: history, Unknown: unsupported.Count, Why: unknownKinds(unsupported)}
	if fault == nil {
		reply.Ends = slices.Concat(before, unsupported.Known)
		if err := t.hand(ctx, reply); err != nil {
			return err
		}
		return fmt.Errorf("signinends: %w", unsupported)
	}
	broken := t.fail(ctx, fault)
	if !errors.Is(broken, ErrBroken) {
		return broken
	}
	if err := t.hand(ctx, reply); err != nil {
		return err
	}
	return broken
}

const mostKindsNamed = 5

func unknownKinds(unsupported *UnsupportedKindError) string {
	text := fmt.Sprintf("the sign-in service ended %d records of a kind that this program does not know", unsupported.Count)
	for i, kind := range unsupported.Kinds {
		switch i {
		case 0:
			text += fmt.Sprintf(": %.40s", kind)
		case mostKindsNamed:
			return text + fmt.Sprintf(", and %d more", len(unsupported.Kinds)-i)
		default:
			text += fmt.Sprintf(", %.40s", kind)
		}
	}
	return text
}

type entryIDs map[string]bool

func (ids entryIDs) repeated(entries []Entry) *flaw {
	for _, entry := range entries {
		if ids[entry.ID] {
			return doubt("entry %d has the ID of another entry", entry.Number)
		}
		ids[entry.ID] = true
	}
	return nil
}

func (t *turn) whole(ctx context.Context) (Position, error) {
	var ends []Entry
	var at Position
	t.ids = entryIDs{}
	highest := t.highest
	for from, more := (Cursor{}), true; more; {
		page, err := t.client.Snapshot(ctx, from, highest)
		var restart *RestartError
		var unsupported *UnsupportedKindError
		switch {
		case errors.As(err, &restart):
			fault, err := t.refused(ctx, restart)
			if err != nil {
				return Position{}, err
			}
			return Position{}, t.fail(ctx, fault)
		case errors.As(err, &unsupported):
			return Position{}, t.unknown(ctx, ends, unsupported)
		case errors.Is(err, ErrMalformed):
			return Position{}, t.fail(ctx, doubt("%v", err))
		case err != nil:
			return Position{}, fmt.Errorf("signinends: ask for the whole list: %w", err)
		}
		fault := cmp.Or(t.changed(page.Position.History, page.Entries), t.ids.repeated(page.Entries))
		if fault == nil && from == (Cursor{}) {
			at = page.Position
			if fault, err = t.see(ctx, at); err != nil {
				return Position{}, err
			}
		}
		if fault != nil {
			return Position{}, t.fail(ctx, fault)
		}
		ends, from, more = append(ends, page.Entries...), page.Next, !page.Last
	}
	if err := t.hand(ctx, Reply{Step: Whole, History: at.History, Ends: ends}); err != nil {
		return Position{}, err
	}
	t.find(at.History, ends)
	return at, nil
}
