package oldlog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrListAged says that a walk back through a session's list entries ended at one that the log ended by age.
var ErrListAged = errors.New("oldlog: an earlier list entry has ended by its age")

// ErrListUnreadable says that such a walk ended at a number where the entry that it looks for does not stand.
var ErrListUnreadable = errors.New("oldlog: an earlier list entry is not readable")

// UnreadError names the sessions whose list at a log number At could not find, each with ErrListAged or
// ErrListUnreadable, beside the entries that it did. The mail of these names stays uncopied, and Session,
// at the end of their chain today, is owed one chain_not_readable gap.
type UnreadError struct {
	Session string
	Names   map[string]error
	// Next is the session's own lowest entry above the number, nil where its list was found or none was read.
	Next *route.ListEntry
}

func (e *UnreadError) Error() string {
	return fmt.Sprintf("oldlog: %d lists of %s's chain cannot be read: %v", len(e.Names), e.Session, errors.Join(e.Unwrap()...))
}

// Unwrap gives the cause of each name.
func (e *UnreadError) Unwrap() []error {
	var causes []error
	for _, cause := range e.Names {
		causes = append(causes, cause)
	}
	return causes
}

// Unread are the sessions that are owed the gap.
func (e *UnreadError) Unread() []string { return []string{e.Session} }

// Listed is one stored entry on a session's list subject. Entry holds its numbers as they are stored: Seq is
// its own under LogID, and FirstSeq is 0 where it names none. Before is the number in its Envoy-List-Before,
// 0 for none, and From the log number from which a moved session is owed its mail.
type Listed struct {
	Entry  route.ListEntry
	LogID  string
	Before uint64
	From   look.Known
}

// Stores are what a Walker reads, each at its leader. An error of any of them is a missing answer, except
// ErrListUnreadable, which says that a value stands and cannot be read.
type Stores interface {
	// Row is a session's stored row, the zero one where none stands.
	Row(ctx context.Context, session string) (native.FanoutRow, error)
	// Recorded are the finished entries in a session's record that count in log. Where the record names entries and none
	// counts, or is not compared with the log yet, they are the log's newest one. They are none where a compared session
	// has no record.
	Recorded(ctx context.Context, session string, log look.Ancestry) ([]Listed, error)
	// Leads are the other sessions whose replacement chain can lead to a session, or could once, and beside
	// ErrListUnreadable those of them that it could read.
	Leads(ctx context.Context, session string) ([]string, error)
	// Marked reads the entry that a mark holds, which does not say when the log stored it.
	Marked(session string, mark native.FanoutBehind) (route.ListEntry, error)
	// Entry reads the list entry at a log number, with nats.ErrMsgNotFound where no message stands.
	Entry(ctx context.Context, seq uint64) (Listed, error)
	// First is the log's first number.
	First(ctx context.Context) (uint64, error)
	// Ancestry is what the log says of the identity before its present one.
	Ancestry(ctx context.Context) (look.Ancestry, error)
}

// Walker is the History that finds each entry in the mark, the row and the session record, and then back
// through the log by the number and the write id that each entry gives of the one before it.
type Walker struct{ stores Stores }

// NewWalker reads nothing.
func NewWalker(stores Stores) *Walker { return &Walker{stores: stores} }

// At implements History for a mark whose LogID is the log's present identity. A mark without a list asks
// for the session's entry too. An entry whose own number is mark.LogSeq is left to the reading that starts
// there, which compares it with the one before it. A name without any entry is left out, and the names whose
// entry cannot be found come as an *UnreadError beside the others' entries.
func (w *Walker) At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	leads, unreadLeads := w.stores.Leads(ctx, session)
	if unreadLeads != nil && !errors.Is(unreadLeads, ErrListUnreadable) {
		return nil, unreadLeads
	}
	ancestry, err := w.stores.Ancestry(ctx)
	if err != nil {
		return nil, err
	}
	var entries []route.ListEntry
	unread := &UnreadError{Session: session, Names: make(map[string]error)}
	if unreadLeads != nil {
		unread.Names[session] = unreadLeads
	}
	ahead := []string{session}
	for i := 0; i < len(ahead)+len(leads); i++ {
		var name string
		if i < len(ahead) {
			name = ahead[i]
		} else if name = leads[i-len(ahead)]; slices.Contains(ahead, name) {
			continue
		}
		follow := func(entry route.ListEntry) {
			if i < len(ahead) && entry.Kind == route.EntryHandover && !slices.Contains(ahead, entry.Successor) {
				ahead = append(ahead, entry.Successor)
			}
		}
		v := &walk{stores: w.stores, ancestry: ancestry, name: name, at: mark.LogSeq, logID: mark.LogID}
		if name == session && len(mark.List) > 0 && mark.ListLogSeq != mark.LogSeq && mark.ListCountFrom <= mark.LogSeq && v.applies(mark.ListLogID, mark.ListLogSeq) {
			entry, err := w.stores.Marked(session, mark)
			if err != nil {
				return nil, err
			}
			if err := v.readKnown(ctx); err != nil && !errors.Is(err, ErrListUnreadable) {
				return nil, err
			}
			if entry.StoredAt, err = v.markedAt(ctx, mark); errors.Is(err, ErrListAged) {
				if unread.Names[name] = err; v.above != nil {
					unread.Next = &v.above.Entry
				}
				continue
			} else if err != nil {
				return nil, err
			}
			entry.FirstSeq, entry.Seq, entry.OwnSeq = cmp.Or(entry.FirstSeq, mark.ListLogSeq), mark.ListCountFrom, mark.ListLogSeq
			entries = append(entries, entry)
			follow(entry)
			continue
		}
		entry, err := v.find(ctx)
		switch {
		case errors.Is(err, ErrListAged), errors.Is(err, ErrListUnreadable):
			unread.Names[name] = err
			if name == session && v.above != nil {
				unread.Next = &v.above.Entry
			}
		case err != nil:
			return nil, err
		case entry != nil:
			entries = append(entries, *entry)
			follow(*entry)
		}
	}
	if len(unread.Names) > 0 {
		return entries, unread
	}
	return entries, nil
}

type walk struct {
	stores   Stores
	ancestry look.Ancestry
	name     string
	logID    string
	at       uint64

	row   native.FanoutRow
	known []Listed
	above *Listed
}

func (w *walk) applies(logID string, seq uint64) bool {
	if logID == w.logID {
		return true
	}
	id, _ := look.ParseIdentity(logID)
	through, known := w.ancestry.Bound(id)
	return known && seq <= through
}

func (w *walk) find(ctx context.Context) (*route.ListEntry, error) {
	if err := w.readKnown(ctx); err != nil {
		return nil, err
	}
	if w.nearest(); w.above == nil {
		if len(w.known) == 0 {
			return nil, nil
		}
		return inForce(w.known[0], w.known[0].Entry.Seq), nil
	}
	for {
		before, err := w.before(ctx, *w.above)
		start, moved := w.start(*w.above, before)
		switch {
		case (err != nil || before == nil) && w.above.Entry.Seq == w.at && first(*w.above) < w.at:
			return inForce(*w.above, w.above.Entry.Seq), nil
		case err != nil:
			return nil, err
		case moved:
			return inForce(*w.above, start), nil
		case before == nil:
			return nil, nil
		case w.counts(*before):
			return inForce(*before, before.Entry.Seq), nil
		}
		w.above = before
	}
}

func (w *walk) nearest() {
	for i := range w.known {
		if w.counts(w.known[i]) {
			return
		}
		w.above = &w.known[i]
	}
}

// markedAt is when the log stored the entry of a mark, which the mark does not say. Where neither the log nor the
// session's row tells it, the entry counts up to the next one that names it, and the time is 0. Without such a next one
// it has ended by its age.
func (w *walk) markedAt(ctx context.Context, mark native.FanoutBehind) (int64, error) {
	if i := slices.IndexFunc(w.known, func(e Listed) bool { return e.Entry.WriteID == mark.ListWriteID }); i >= 0 {
		return w.known[i].Entry.StoredAt, nil
	}
	entry, err := w.stores.Entry(ctx, mark.ListLogSeq)
	if err == nil && entry.Entry.WriteID == mark.ListWriteID {
		return entry.Entry.StoredAt, nil
	}
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return 0, err
	}
	for _, named := range []*native.FanoutListEntry{w.row.List, w.row.PreviousList} {
		if named != nil && named.WriteID == mark.ListWriteID {
			return named.StoredAt, nil
		}
	}
	for w.nearest(); w.above != nil; {
		if w.above.Entry.WriteBefore == mark.ListWriteID {
			return 0, nil
		}
		before, err := w.before(ctx, *w.above)
		switch {
		case errors.Is(err, ErrListAged), errors.Is(err, ErrListUnreadable), err == nil && before == nil, err == nil && w.counts(*before):
			return 0, ErrListAged
		case err != nil:
			return 0, err
		}
		w.above = before
	}
	return 0, ErrListAged
}

func (w *walk) readKnown(ctx context.Context) error {
	var err error
	if w.row, err = w.stores.Row(ctx, w.name); err != nil {
		return err
	}
	recorded, err := w.stores.Recorded(ctx, w.name, w.ancestry)
	if err != nil {
		return err
	}
	for _, entry := range recorded {
		if w.applies(entry.LogID, entry.Entry.Seq) {
			w.known = append(w.known, entry)
		}
	}
	for _, named := range []*native.FanoutListEntry{w.row.List, w.row.PreviousList} {
		if named == nil || !w.applies(named.LogID, named.LogSeq) || slices.ContainsFunc(w.known, func(e Listed) bool { return e.Entry.Seq == named.LogSeq }) {
			continue
		}
		entry, err := w.stores.Entry(ctx, named.LogSeq)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return err
		}
		if err == nil && entry.Entry.WriteID == named.WriteID {
			w.known = append(w.known, entry)
		}
	}
	slices.SortFunc(w.known, func(a, b Listed) int { return cmp.Compare(b.Entry.Seq, a.Entry.Seq) })
	return nil
}

func (w *walk) counts(e Listed) bool { return first(e) <= w.at && e.Entry.Seq != w.at }

// start is the number from which a moved session's first list counts. A session that comes back after that list has ended
// can name the same start again, and its new list counts from its own number.
func (w *walk) start(e Listed, before *Listed) (uint64, bool) {
	if taken := w.row.FromListLogSeq; taken != 0 && (taken < first(e) || taken > e.Entry.Seq) {
		return 0, false
	}
	if e.From.LogID == "" || e.Entry.Seq == w.at || w.row.FromChange != e.Entry.Change || before != nil && before.Entry.Change == e.Entry.Change {
		return 0, false
	}
	id, _ := look.ParseIdentity(e.From.LogID)
	through, known := w.ancestry.Bound(id)
	start := min(e.From.Seq, through) + 1
	return start, known && start <= w.at
}

func (w *walk) before(ctx context.Context, e Listed) (*Listed, error) {
	list, previous := w.row.List, w.row.PreviousList
	accepted := list != nil && previous != nil && list.LogSeq == e.Entry.Seq && list.WriteID == e.Entry.WriteID
	for i := range w.known {
		known := &w.known[i]
		if known.Entry.Seq == e.Before && known.Entry.WriteID == e.Entry.WriteBefore || accepted && known.Entry.Seq == previous.LogSeq && known.Entry.WriteID == previous.WriteID {
			return known, nil
		}
	}
	if e.Before == 0 && e.Entry.WriteBefore == "" {
		return nil, nil
	}
	if e.Before == 0 || e.Before >= e.Entry.Seq {
		return nil, fmt.Errorf("%w: the one before message %d", ErrListUnreadable, e.Entry.Seq)
	}
	before, err := w.stores.Entry(ctx, e.Before)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		first, err := w.stores.First(ctx)
		if err != nil {
			return nil, err
		}
		if e.Before < first {
			return nil, fmt.Errorf("%w: message %d", ErrListAged, e.Before)
		}
		return nil, fmt.Errorf("%w: message %d", ErrListUnreadable, e.Before)
	case err != nil:
		return nil, err
	case before.Entry.Session != w.name || before.Entry.WriteID != e.Entry.WriteBefore:
		return nil, fmt.Errorf("%w: message %d is another one", ErrListUnreadable, e.Before)
	}
	return &before, nil
}

func first(e Listed) uint64 { return cmp.Or(e.Entry.FirstSeq, e.Entry.Seq) }

func inForce(e Listed, from uint64) *route.ListEntry {
	entry := e.Entry
	entry.FirstSeq, entry.OwnSeq = first(e), e.Entry.Seq
	entry.Seq = min(from, entry.FirstSeq)
	return &entry
}
