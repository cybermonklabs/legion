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

	"github.com/sjawhar/envoy/signinclient"
)

// ErrBroken is the error of a Read whose last Reply was a Broken or a Doubted: the whole list gave no place to
// go on from either.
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
//
// Seen says that the service has signed Position, which is not applied yet, or an entry of another ID than the one
// before at its number. It goes over before anything else of its reply, and is stored beside the applied position and
// each other Seen: it moves neither that position nor the time of the last confirmation. So a list that has lost or
// replaced entries is found also where the caller had applied none of them, and after a restart of it. Two stored
// entries of one number are a stop as that of a Doubted, and a Start with them says Doubted. A reply that contradicts
// one of them leaves only its entry of another ID. Where nothing is applied it can leave its own position too, since a
// Doubted has nothing to stop there, and the doubt has to last when the service names the former entries again.
//
// Current follows on the applied position: its Ends, Position and Signed are stored with Start.Asked, and from then
// on the list counts as read at that time. It ends the stop of a CaughtUp, and is void during each other one. The
// stored Seen up to Position are deleted with it. Each of them has to be in Reply.Seen, and the reply is void where one
// is not.
//
// Broken says that entries are missing after that position. Nobody may be let in by the list from then on, also
// after a restart of the caller, so the stop is stored, and somebody has to be told. The next CaughtUp ends it.
//
// Doubted says that the list has gone back, contradicts itself or has begun another history. It is stored as a Broken
// is, and no other stop takes its place. No reply ends it, not even one of a new history: somebody looks at the
// service, and then has the caller forget its position and each Seen. It goes over once: a Read that starts
// with it says ErrBroken alone. It goes over before the ends of its reply, since a caller can wait long until the
// closing of their connections has begun.
//
// From a zero Position there is nothing that a Broken or a Doubted could stop, since nobody gets in without a
// position, and somebody has to be told all the same.
//
// Whole brings each end of the list from its start, or those of one reply whose only fault is an ID that no caller can
// store. Only these are stored, and no position: nothing in the Reply proves one. A reply that contradicts a position
// which is applied or stored brings none, since an end is for good.
//
// CaughtUp follows on a Whole. It is stored as a Current is, with a stop that lasts until the next Current. It
// is void where a Doubted is stored.
//
// Unknown brings the ends of a reply that also had Reply.Unknown ends of kinds that the caller does not know.
// Its Ends are stored, and neither a position nor a time. It is no stop and ends none: the list counts until its last
// confirmation is too old, and a caller that knows the kinds goes on from its position. It brings no ends where the
// first reply of its Read left a doubt, as one that contradicts what is stored or is malformed does: nobody can read the
// list behind such a kind, so nothing shows that the ends before it are good.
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
// stand in, and empty where the service did not name it. Position is set for Seen, and with Signed and Seen for
// Current and CaughtUp, Unknown for Unknown alone, and Why for Broken, Doubted and Unknown. Seen is each position that
// the Read has found in the list, so one that another copy has stored meanwhile is in it where the list has it.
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
// from or where start has a stop. It hands each reply to apply and answers how long the service asks its caller
// to wait before the next Read.
//
// During a stop it asks for what follows first too: a page with an end of an unknown kind does not say where the
// next one begins, so only that reply brings the known ends behind it.
//
// The next request of a Read tells the service that the reply before it is applied. So apply returns only
// once the ends are stored and the closing of their connections has begun, and an error of it ends the Read.
func (r Reader) Read(ctx context.Context, start Start, apply func(context.Context, Reply) error) (time.Duration, error) {
	t := turn{client: r.Client, start: start, apply: apply, highest: start.Position, seen: slices.Clone(start.Seen), doubted: start.Doubted}
	for _, seen := range start.Seen {
		if seen.Number >= t.highest.Number {
			t.highest = seen
		}
	}
	if start.Position != (Position{}) {
		stopped := start.Broken || start.Doubted
		changes, fault, err := t.changes(ctx, start.Position, !stopped)
		t.refuted = fault != nil && fault.doubt && !fault.rest
		switch {
		case err != nil:
			return changes.Wait, err
		case fault == nil && !stopped:
			return changes.Wait, t.move(ctx, Current, changes)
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
	changes, fault, err := t.changes(ctx, at, true)
	switch {
	case err != nil:
		return changes.Wait, err
	case fault != nil:
		return changes.Wait, t.fail(ctx, fault)
	}
	return changes.Wait, t.move(ctx, CaughtUp, changes)
}

// turn is one Read. refuted says that its first reply left a doubt other than an ID that no caller can store, so the
// whole list leaves its ends only where it was read to its last page.
type turn struct {
	client  Client
	start   Start
	apply   func(context.Context, Reply) error
	highest Position
	seen    []Position
	found   []Position
	doubted bool
	refuted bool
}

// flaw is what is wrong with a reply. rest says that its only fault is an ID that no caller can store, so its other
// ends count. other is an entry that has taken the place of another one, and is still to be stored.
type flaw struct {
	why         string
	doubt, rest bool
	other       Position
}

func unstored(format string, args ...any) *flaw {
	fault := doubt(format, args...)
	fault.rest = true
	return fault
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
	if !fault.doubt {
		return t.hand(ctx, Reply{Step: Broken, Why: fault.why})
	}
	if other := fault.other; other != (Position{}) {
		fault.other = Position{}
		if err := t.hand(ctx, Reply{Step: Seen, Position: other}); err != nil {
			return err
		}
	}
	if t.doubted {
		return nil
	}
	t.doubted = true
	return t.hand(ctx, Reply{Step: Doubted, Why: fault.why})
}

func (t *turn) fail(ctx context.Context, fault *flaw) error {
	if err := t.tell(ctx, fault); err != nil {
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

// against finds fault with a position that is not one of a list which was at the highest before.
func (t *turn) against(at Position) *flaw {
	if !named(at.History) || at.Number > 0 && !named(at.EntryID) {
		return unstored("the service names a position whose history or entry is empty or no text")
	}
	if most := max(len(at.History), len(at.EntryID)); most > MaxPlaceID {
		return unstored("the service names a position whose history or entry has an ID of %d bytes, and the most is %d", most, MaxPlaceID)
	}
	switch Against(t.highest, at) {
	case signinclient.ReasonHistory:
		return doubt("the service has begun another history")
	case signinclient.ReasonConflict:
		if at.Number == t.highest.Number {
			return changedID(at)
		}
		return doubt("the list has gone back from entry %d to entry %d", t.highest.Number, at.Number)
	}
	return nil
}

// see is against for a position that is not applied at once, and has a higher one stored.
func (t *turn) see(ctx context.Context, at Position) (*flaw, error) {
	if fault := t.against(at); fault != nil || at == t.highest {
		return fault, nil
	}
	if err := t.hand(ctx, Reply{Step: Seen, Position: at}); err != nil {
		return nil, err
	}
	t.highest, t.seen = at, append(t.seen, at)
	return nil, nil
}

func changedID(at Position) *flaw {
	fault := doubt("entry %d has another ID than before", at.Number)
	fault.other = at
	return fault
}

// changed finds the first entry that contradicts a position which is applied or stored. Two of these can have one
// number, and each entry there contradicts one of them.
func (t *turn) changed(history string, entries []Entry) *flaw {
	stored := map[int64][]string{}
	for _, at := range append([]Position{t.start.Position}, t.seen...) {
		if at.History == history {
			stored[at.Number] = append(stored[at.Number], at.EntryID)
		}
	}
	for _, entry := range entries {
		ids := stored[entry.Number]
		if !slices.ContainsFunc(ids, func(id string) bool { return id != entry.ID }) {
			continue
		}
		fault := changedID(Position{History: history, Number: entry.Number, EntryID: entry.ID})
		if slices.Contains(ids, entry.ID) || !named(entry.ID) || len(entry.ID) > MaxPlaceID {
			fault.other = Position{}
		}
		return fault
	}
	return nil
}

// changes asks for what follows on after. applies says whether the caller applies a reply without a fault at once. The
// highest position can be another entry at the number of after, and no client takes that one.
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
		return Changes{Wait: unsupported.Wait}, nil, t.unknown(ctx, after.History, nil, nil, unsupported)
	case err != nil:
		return Changes{}, nil, fmt.Errorf("signinends: ask for the changes of the list: %w", err)
	}
	if fault := t.changed(after.History, changes.Entries); fault != nil {
		return changes, fault, nil
	}
	fault := t.follows(after, changes)
	if fault == nil && applies {
		return changes, nil, nil
	}
	seen, err := t.see(ctx, changes.Position)
	if err != nil || fault == nil {
		return changes, seen, err
	}
	if ends, _ := storable(changes.Entries); fault.rest && len(ends) > 0 {
		if err := t.tell(ctx, fault); err != nil {
			return changes, nil, err
		}
		return changes, fault, t.hand(ctx, Reply{Step: Whole, History: after.History, Ends: ends})
	}
	return changes, fault, nil
}

func (t *turn) follows(after Position, changes Changes) *flaw {
	last, ids := after, entryIDs{after.EntryID: true}
	if fault := cmp.Or(advance(&last, ids, changes.Entries), short(last, changes.Position)); fault != nil {
		return fault
	}
	_, unstorable := storable(changes.Entries)
	return cmp.Or(t.against(changes.Position), unstorable)
}

// refused keeps the position of a conflict only where nothing is applied, since no stop can be stored there.
func (t *turn) refused(ctx context.Context, restart *RestartError) (*flaw, error) {
	if restart.Reason != signinclient.ReasonGap && t.start.Position != (Position{}) {
		fault := cmp.Or(t.against(restart.Latest), doubt("%v", restart))
		fault.rest = false
		return fault, nil
	}
	fault, err := t.see(ctx, restart.Latest)
	if restart.Reason == signinclient.ReasonGap {
		return cmp.Or(fault, gap("%v", restart)), err
	}
	return cmp.Or(fault, doubt("%v", restart)), err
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
	history = cmp.Or(history, clean(unsupported.Latest.History))
	if fault := t.changed(history, unsupported.Known); fault != nil {
		return t.fail(ctx, fault)
	}
	var seen *flaw
	if latest := unsupported.Latest; latest != (Position{}) && !t.refuted {
		var err error
		if seen, err = t.see(ctx, latest); err != nil {
			return err
		}
	}
	known, unstorable := storable(unsupported.Known)
	ends, fault := slices.Concat(before, known), cmp.Or(seen, earlier, unstorable)
	if t.refuted {
		ends, fault = nil, nil
	}
	if fault != nil && !fault.rest {
		return t.fail(ctx, fault)
	}
	if fault != nil {
		if err := t.tell(ctx, fault); err != nil {
			return err
		}
	}
	if err := t.hand(ctx, Reply{Step: Unknown, History: history, Ends: ends, Unknown: unsupported.Count, Why: clean(unknownKinds(unsupported))}); err != nil {
		return err
	}
	if fault != nil {
		return t.fail(ctx, fault)
	}
	if t.doubted {
		return fmt.Errorf("signinends: %w: it is in doubt until somebody has looked at the service: %w", ErrBroken, unsupported)
	}
	return fmt.Errorf("signinends: %w", unsupported)
}

// mostKindsNamed bounds the text of an Unknown, which a caller stores and logs.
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

// storable leaves out each entry that no caller can store, and fault is that of the first one.
func storable(entries []Entry) (ends []Entry, fault *flaw) {
	for _, entry := range entries {
		if unstorable := unstorable(entry); unstorable != nil {
			fault = cmp.Or(fault, unstorable)
			continue
		}
		ends = append(ends, entry)
	}
	return ends, fault
}

func unstorable(entry Entry) *flaw {
	switch {
	case !named(entry.ID):
		return unstored("entry %d has an ID that is empty or no text", entry.Number)
	case len(entry.ID) > MaxPlaceID:
		return unstored("entry %d has an ID of %d bytes, and the most is %d", entry.Number, len(entry.ID), MaxPlaceID)
	case !named(entry.RecordID):
		return unstored("the record of entry %d has an ID that is empty or no text", entry.Number)
	case len(entry.RecordID) > MaxRecordID:
		return unstored("the record of entry %d has an ID of %d bytes, and the most is %d", entry.Number, len(entry.RecordID), MaxRecordID)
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
	var unkept *flaw
	var at, last Position
	ids := entryIDs{}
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
			return Position{}, t.unknown(ctx, at.History, ends, unkept, unsupported)
		case errors.Is(err, ErrMalformed):
			return Position{}, t.fail(ctx, doubt("%v", err))
		case err != nil:
			return Position{}, fmt.Errorf("signinends: ask for the whole list: %w", err)
		}
		if fault := t.changed(page.Position.History, page.Entries); fault != nil {
			return Position{}, t.fail(ctx, fault)
		}
		if from == (Cursor{}) {
			var err error
			fault := t.against(page.Position)
			if fault == nil && !t.doubted {
				fault, err = t.see(ctx, page.Position)
			}
			if err != nil {
				return Position{}, err
			}
			if fault != nil {
				return Position{}, t.fail(ctx, fault)
			}
			at, last.History = page.Position, page.Position.History
		}
		if fault := follow(&last, ids, at, page); fault != nil {
			return Position{}, t.fail(ctx, fault)
		}
		kept, fault := storable(page.Entries)
		ends, unkept = append(ends, kept...), cmp.Or(unkept, fault)
		from, more = page.Next, !page.Last
	}
	if unkept != nil {
		if err := t.tell(ctx, unkept); err != nil {
			return Position{}, err
		}
	}
	if err := t.hand(ctx, Reply{Step: Whole, History: at.History, Ends: ends}); err != nil {
		return Position{}, err
	}
	if unkept != nil {
		return Position{}, t.fail(ctx, unkept)
	}
	if t.doubted {
		return Position{}, fmt.Errorf("signinends: %w: it is in doubt until somebody has looked at the service", ErrBroken)
	}
	t.find(at.History, ends)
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
