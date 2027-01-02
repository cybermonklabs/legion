package records

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	sessionReads = 16
	passReads    = 64
	// processReads is how many sessions all slices of a process read at one time. A store has 120 places for such reads,
	// and one that waits a second for a place fails the whole pass. The rest is for the questions around a pass.
	processReads = 96
)

// State reads the places, the rows, the marks and the loss values; *state.State is one.
type State interface {
	slice.Losses
	ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error)
	ReadRow(ctx context.Context, slice int, session string) (native.FanoutRow, uint64, error)
	Behind(ctx context.Context, slice int) ([]string, error)
	ReadBehind(ctx context.Context, slice int, session string) (native.FanoutBehind, uint64, error)
}

// Config is what a Reader reads from. Records and LogLists give a store for one call each, on the servers of
// the session records and on those of the log. All readers of a process share its Handovers.
type Config struct {
	Records, LogLists func() (*stores.Store, error)
	Log               *look.StreamLeader
	State             State
	Handovers         *Handovers
}

// Reader gives a slice the entries that it starts from (slice.Entries), and a walk back through old lists
// what it reads (oldlog.Stores).
type Reader struct{ cfg Config }

// reading is a store of the session records, or one pass over them.
type reading interface {
	ReadListCopy(ctx context.Context, session string) (stores.Record, stores.ListCopy, error)
	ReadReplaced(ctx context.Context, session string) (stores.Record, stores.Replaced, error)
}

// New reads nothing. Without Handovers the reader has its own.
func New(cfg Config) *Reader {
	if cfg.Handovers == nil {
		cfg.Handovers = NewHandovers()
	}
	return &Reader{cfg: cfg}
}

// UnreadError names the sessions of a slice for which Entries misses an entry, each with the cause.
type UnreadError struct{ Sessions map[string]error }

func (e *UnreadError) Error() string {
	return fmt.Sprintf("records: the lists of %d sessions cannot be read: %v", len(e.Sessions), errors.Join(slices.Collect(maps.Values(e.Sessions))...))
}

// Unread are the sessions.
func (e *UnreadError) Unread() []string { return slices.Sorted(maps.Keys(e.Sessions)) }

// stored is an entry of a session. It is open where the record does not tell which entry stands before it, and its
// stored time is 0 where the record does not tell when the log took it.
type stored struct {
	slice.StoredList
	logID string
	open  bool
}

func (s stored) listed() oldlog.Listed {
	return oldlog.Listed{Entry: s.Entry, LogID: s.logID, Before: s.Origin.Before, From: s.Origin.From}
}

// unreadable tells whether a record stands that no try can read: its value does not decode, or the leader lists it and
// cannot return it.
func unreadable(record stores.Record, err error) bool {
	return err != nil && (record.Value.Data != nil || errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, bus.ErrBrokenHeader))
}

// damaged is unreadable for a value of fan-out's own store.
func damaged(revision uint64, err error) bool {
	return err != nil && (revision != 0 || errors.Is(err, bus.ErrUnreadableSubject))
}

// recorded reads the entries in a session's record, and before them the log's newest one where the record's writer has
// begun another and the log holds a later one. What lies between the two is then found in the log. A record from before
// the session records came back can be older than the log, and one that is gone says nothing of it, so for both it gives
// ErrNotCompared.
func (r *Reader) recorded(ctx context.Context, from reading, session string) (entries []stored, err error) {
	record, held, err := from.ReadListCopy(ctx, session)
	if unreadable(record, err) {
		err = fmt.Errorf("%w: the record of %s: %w", oldlog.ErrListUnreadable, session, err)
	}
	if err == nil && (record.Value.Data == nil || held.RecordsID != record.StoreID) {
		err = ErrNotCompared
	}
	if err != nil {
		return nil, err
	}
	if held.Writing != nil {
		later, err := r.begun(ctx, session, *held.Writing)
		if err != nil {
			return nil, err
		}
		if later != nil {
			entries = append(entries, *later)
			if held.Newest != nil && later.Entry.WriteBefore != held.Newest.Write {
				return entries, nil
			}
		}
	}
	written := record.Value.StoredAt.UnixMilli()
	for _, of := range []struct{ entry, before *stores.FinishedList }{{held.Newest, held.Before}, {held.Before, nil}} {
		if of.entry == nil {
			continue
		}
		entry, err := finished(session, of.entry, of.before, written)
		if err != nil {
			return nil, fmt.Errorf("%w: the record of %s: %w", oldlog.ErrListUnreadable, session, err)
		}
		entry.logID = held.LogID
		entries = append(entries, entry)
	}
	return entries, nil
}

// begun is the log's newest entry where the log took it after this writing began, and nil else. The writer can have ended
// before the record said so, or can have gone on since the record was read.
func (r *Reader) begun(ctx context.Context, session string, writing stores.WritingList) (*stored, error) {
	newest, err := r.cfg.Log.Newest(ctx, native.SessionListPrefix+session)
	if errors.Is(err, nats.ErrMsgNotFound) || err == nil && newest.Seq <= writing.After {
		return nil, nil
	}
	list, err := decoded(newest, err)
	if err != nil {
		return nil, err
	}
	return &stored{StoredList: list, logID: writing.LogID}, nil
}

func finished(session string, entry, before *stores.FinishedList, written int64) (stored, error) {
	list, err := listentry.DecodeList(entry.List)
	if err != nil {
		return stored{}, err
	}
	s := stored{StoredList: slice.StoredList{Raw: entry.List, Origin: originOf(list)}}
	if s.Entry, err = entryOf(session, list); err != nil {
		return stored{}, err
	}
	s.Entry.Seq, s.Entry.WriteID = entry.Seq, entry.Write
	if entry.LoggedAt != written {
		s.Entry.StoredAt = entry.LoggedAt * 1e6
	}
	switch {
	case entry.Count == 1:
	case before != nil && before.Count+1 == entry.Count:
		s.Entry.WriteBefore, s.Origin.Before = before.Write, before.Seq
	default:
		s.open = true
	}
	return s, nil
}

// atNumber reads an entry from the log, and gives nats.ErrMsgNotFound where no message stands. A message that is
// no list names no session.
func (r *Reader) atNumber(ctx context.Context, seq uint64) (slice.StoredList, error) {
	return decoded(r.cfg.Log.Get(ctx, seq))
}

// decoded takes what a read of the log gave. A message that stands and that no server can read is as unreadable as one
// that is no list.
func decoded(m route.Message, err error) (list slice.StoredList, _ error) {
	if err == nil {
		list, err = slice.DecodeList(Decoder{}, m)
	} else if !errors.Is(err, bus.ErrUnreadableSubject) {
		return slice.StoredList{}, err
	}
	if err != nil {
		return slice.StoredList{}, fmt.Errorf("%w: message %d: %w", oldlog.ErrListUnreadable, m.Seq, err)
	}
	return list, nil
}

// closed finds out which entry stands before one whose record does not say it, and when the log took one whose
// record does not say that. Where the log has ended the entry by its age, the one before it has ended too: the
// number right below then stands for it, and the time at which the log still kept it at the latest for its own.
func (r *Reader) closed(ctx context.Context, s stored) (stored, error) {
	if !s.open && s.Entry.StoredAt != 0 {
		return s, nil
	}
	list, err := r.atNumber(ctx, s.Entry.Seq)
	switch {
	case err == nil && list.Entry.Session == s.Entry.Session && list.Entry.WriteID == s.Entry.WriteID:
		s.StoredList = list
	case err == nil, errors.Is(err, nats.ErrMsgNotFound):
		if s.open {
			s.Origin.Before = s.Entry.Seq - 1
		}
		if s.Entry.StoredAt == 0 {
			first, err := r.First(ctx)
			if err != nil {
				return s, err
			}
			if s.Entry.Seq < first {
				s.Entry.StoredAt = time.Now().Add(-look.Kept).UnixNano()
			}
		}
	default:
		return s, err
	}
	s.open = false
	return s, nil
}

func (r *Reader) before(ctx context.Context, s stored) (before stored, stands bool, err error) {
	if s.Entry.WriteBefore == "" || s.Origin.Before >= s.Entry.Seq {
		return stored{}, false, nil
	}
	list, err := r.atNumber(ctx, s.Origin.Before)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return stored{}, false, nil
	}
	return stored{StoredList: list, logID: s.logID}, err == nil && list.Entry.Session == s.Entry.Session && list.Entry.WriteID == s.Entry.WriteBefore, err
}

func (r *Reader) inRow(ctx context.Context, session, logID string) ([]stored, error) {
	row, err := r.Row(ctx, session)
	if err != nil || row.List == nil || row.List.LogID != logID {
		return nil, err
	}
	list, err := r.atNumber(ctx, row.List.LogSeq)
	if err == nil && (list.Entry.Session != session || list.Entry.WriteID != row.List.WriteID) || errors.Is(err, nats.ErrMsgNotFound) {
		return nil, nil
	}
	return []stored{{StoredList: list, logID: logID}}, err
}

// inLog gives the newest entry that the log or the session's row names. The row of a session of another slice can
// name an older one, and a search of the log can miss one. A row that cannot be read hides nothing of the log.
func (r *Reader) inLog(ctx context.Context, session, logID string) ([]stored, error) {
	named, unread := r.inRow(ctx, session, logID)
	if unread != nil && !errors.Is(unread, oldlog.ErrListUnreadable) {
		return nil, unread
	}
	newest, err := r.cfg.Log.Newest(ctx, native.SessionListPrefix+session)
	if errors.Is(err, nats.ErrMsgNotFound) || err == nil && unread == nil && len(named) > 0 && named[0].Entry.Seq >= newest.Seq {
		return named, unread
	}
	list, err := decoded(newest, err)
	if err != nil {
		return nil, err
	}
	return []stored{{StoredList: list, logID: logID}}, nil
}

// counting gives the entries of the session's record that count in log. Where the record is not compared with the log
// yet, or names entries of which none counts, as after two new identities in a row, it gives the log's newest one.
func (r *Reader) counting(ctx context.Context, from reading, session string, log look.Ancestry) ([]stored, error) {
	entries, err := r.recorded(ctx, from, session)
	named := len(entries) > 0
	entries = slices.DeleteFunc(entries, func(s stored) bool {
		of, _ := look.ParseIdentity(s.logID)
		through, counts := log.Bound(of)
		return !counts || s.Entry.Seq > through
	})
	if errors.Is(err, ErrNotCompared) || err == nil && named && len(entries) == 0 {
		return r.inLog(ctx, session, log.Now.String())
	}
	return entries, err
}

// upTo gives the session's entries down to the one that counts at the place. A record that no try can read comes as the
// error beside what the log itself holds, so that the session gets its mail and hears that its record is unreadable.
func (r *Reader) upTo(ctx context.Context, from reading, session string, log look.Ancestry, place uint64) (lists []slice.StoredList, err error) {
	entries, err := r.counting(ctx, from, session, log)
	var unread error
	if errors.Is(err, oldlog.ErrListUnreadable) {
		unread = err
		entries, err = r.inLog(ctx, session, log.Now.String())
	}
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(entries); i++ {
		if entries[i], err = r.closed(ctx, entries[i]); err != nil {
			return lists, err
		}
		lists = append(lists, entries[i].StoredList)
		if entries[i].Entry.Seq <= place {
			break
		}
		if i+1 < len(entries) {
			continue
		}
		before, stands, err := r.before(ctx, entries[i])
		if err != nil {
			return lists, err
		}
		if stands {
			entries = append(entries, before)
		}
	}
	return lists, unread
}

type onceRead struct {
	once  sync.Once
	lists []slice.StoredList
	err   error
}

// Entries implements slice.Entries. A handover of a session is followed to the names to which it leads, whatever
// slice they are of, since only their entries say whether it leads anywhere. A session that can be read by no try
// comes in an *UnreadError.
func (r *Reader) Entries(ctx context.Context, of int, logID string, place uint64) ([]slice.StoredList, error) {
	log, err := r.Ancestry(ctx)
	if err != nil {
		return nil, err
	}
	if log.Now.String() != logID {
		return nil, slice.ErrStoreChanged
	}
	index, err := r.cfg.LogLists()
	if err != nil {
		return nil, err
	}
	sessions, err := index.ListedSessions(ctx)
	if err != nil {
		return nil, err
	}
	leading, err := r.cfg.Handovers.leading(ctx, r)
	if err != nil {
		return nil, err
	}
	store, err := r.cfg.Records()
	if err != nil {
		return nil, err
	}
	pass, err := store.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	reads, unread := map[string]*onceRead{}, map[string]error{}
	read := func(ctx context.Context, name string) *onceRead {
		mu.Lock()
		one := reads[name]
		if one == nil {
			one = &onceRead{}
			reads[name] = one
		}
		mu.Unlock()
		one.once.Do(func() { one.lists, one.err = r.upTo(ctx, pass, name, log, place) })
		return one
	}
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(passReads)
	for _, session := range sessions {
		if topology.FanoutSliceOf(session) != of {
			continue
		}
		gets.Go(func() error {
			select {
			case r.cfg.Handovers.reads <- struct{}{}:
				defer func() { <-r.cfg.Handovers.reads }()
			case <-at.Done():
				return at.Err()
			}
			names, err := r.leads(at, pass, session, leading)
			var failed []error
			if err != nil {
				failed = append(failed, err)
			}
			ahead := []string{session}
			for i := 0; i < len(ahead); i++ {
				for _, list := range read(at, ahead[i]).lists {
					if to := list.Entry.Successor; to != "" && !slices.Contains(ahead, to) {
						ahead = append(ahead, to)
					}
				}
			}
			for _, name := range append(names, ahead...) {
				if err := read(at, name).err; err != nil {
					failed = append(failed, err)
				}
			}
			for _, err := range failed {
				if !errors.Is(err, oldlog.ErrListUnreadable) {
					return err
				}
			}
			if len(failed) > 0 {
				mu.Lock()
				defer mu.Unlock()
				unread[session] = errors.Join(failed...)
			}
			return nil
		})
	}
	if err := gets.Wait(); err != nil {
		return nil, err
	}
	if err := pass.End(ctx); err != nil {
		return nil, err
	}
	var lists []slice.StoredList
	for _, one := range reads {
		lists = append(lists, one.lists...)
	}
	if len(unread) > 0 {
		return lists, &UnreadError{Sessions: unread}
	}
	return lists, nil
}

// Row implements oldlog.Stores.
func (r *Reader) Row(ctx context.Context, session string) (native.FanoutRow, error) {
	row, revision, err := r.cfg.State.ReadRow(ctx, topology.FanoutSliceOf(session), session)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return native.FanoutRow{}, nil
	case damaged(revision, err):
		err = fmt.Errorf("%w: the row of %s: %w", oldlog.ErrListUnreadable, session, err)
	}
	return row, err
}

// Recorded implements oldlog.Stores. An older entry that cannot be read hides no newer one: a walk that needs it asks
// the log for it.
func (r *Reader) Recorded(ctx context.Context, session string, log look.Ancestry) ([]oldlog.Listed, error) {
	store, err := r.cfg.Records()
	if err != nil {
		return nil, err
	}
	entries, err := r.counting(ctx, store, session, log)
	if err != nil {
		return nil, err
	}
	var listed []oldlog.Listed
	for _, entry := range entries {
		entry, err := r.closed(ctx, entry)
		if len(listed) > 0 && errors.Is(err, oldlog.ErrListUnreadable) {
			break
		}
		if err != nil {
			return nil, err
		}
		listed = append(listed, entry.listed())
	}
	return listed, nil
}

// Leads implements oldlog.Stores with the names that the session replaced, and with those that these replaced. One whose
// own record cannot be read hides none of the others, and leads to those that the log names.
func (r *Reader) Leads(ctx context.Context, session string) ([]string, error) {
	leading, err := r.cfg.Handovers.leading(ctx, r)
	if err != nil {
		return nil, err
	}
	store, err := r.cfg.Records()
	if err != nil {
		return nil, err
	}
	return r.leads(ctx, store, session, leading)
}

func (r *Reader) leads(ctx context.Context, from reading, session string, leading map[string][]string) ([]string, error) {
	names := []string{session}
	var unread error
	for i := 0; i < len(names); i++ {
		record, held, err := from.ReadReplaced(ctx, names[i])
		if err != nil && !unreadable(record, err) {
			return nil, err
		}
		if err != nil {
			unread = errors.Join(unread, fmt.Errorf("%w: the names that %s replaced: %w", oldlog.ErrListUnreadable, names[i], err))
		}
		behind := slices.Clone(leading[names[i]])
		for _, name := range held.Sessions {
			behind = append(behind, name.Session)
		}
		for _, name := range behind {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names[1:], unread
}

// Marked implements oldlog.Stores.
func (r *Reader) Marked(session string, mark native.FanoutBehind) (route.ListEntry, error) {
	list, err := listentry.DecodeList(mark.List)
	if err != nil {
		return route.ListEntry{}, fmt.Errorf("records: the list in the mark of %s: %w", session, err)
	}
	entry, err := entryOf(session, list)
	entry.WriteID = mark.ListWriteID
	return entry, err
}

// Entry implements oldlog.Stores. It names no log identity, since the walk asks for numbers of the present one.
func (r *Reader) Entry(ctx context.Context, seq uint64) (oldlog.Listed, error) {
	list, err := r.atNumber(ctx, seq)
	return stored{StoredList: list}.listed(), err
}

// First implements oldlog.Stores.
func (r *Reader) First(ctx context.Context) (uint64, error) {
	info, err := r.cfg.Log.Info(ctx)
	return info.First, err
}

// Ancestry implements oldlog.Stores.
func (r *Reader) Ancestry(ctx context.Context) (look.Ancestry, error) {
	return slice.ReadLogAncestry(ctx, r.cfg.Log, r.cfg.State)
}

var (
	_ slice.Entries = (*Reader)(nil)
	_ oldlog.Stores = (*Reader)(nil)
)
