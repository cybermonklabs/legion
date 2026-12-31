package markstore

import (
	"context"
	"errors"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/marks"
)

const marksFilter = keySubject + native.MarkKindMark + ".>"

// Position is how far a caller has read the store: the store's identity and a number in it. The zero
// Position is before every mark.
type Position struct {
	Store  string
	Number uint64
}

// Entry is the stored value under one session's mark.
type Entry struct {
	Owner, Session string
	Value
}

// Judge concludes from the entry as Reading.Judge does. An entry is a key that the store holds, so it is
// never marks.Absent.
func (e Entry) Judge() (marks.Standing, native.Mark) {
	return Reading{Owner: e.Owner, Session: e.Session, Mark: e.Value}.Judge(nil)
}

// News is what Since read: each mark written after the position that it was asked from, and the
// position to ask from next. IsWhole says that Entries holds every mark of the store, those that the
// server cannot read included, so a mark that the caller knows and that is not in Entries is gone.
type News struct {
	Entries []Entry
	Next    Position
	IsWhole bool
}

// Since reads each mark written after from, at the store's leader. It reads all of them where from is
// the zero Position, names another store, or is above the store's last number, which falls back when
// the servers lose writes that they had confirmed, and where the new marks do not reach that number.
// A caller asks from the zero Position at its start.
func (s *Store) Since(ctx context.Context, from Position) (News, error) {
	const op = "read the new marks"
	summary, err := bus.ReadStreamSummary(ctx, s.api, stream)
	if err != nil {
		return News{}, &Outage{Op: op, Err: err}
	}
	news := News{Next: Position{Store: summary.ID, Number: summary.LastSeq}}
	if from.Number > 0 && from.Store == summary.ID && from.Number <= summary.LastSeq {
		var at uint64
		if news.Entries, at, err = s.walk(ctx, marksFilter, from.Number, summary.LastSeq); err != nil {
			return News{}, &Outage{Op: op, Err: err}
		}
		if at >= summary.LastSeq {
			news.Next.Number = at
			return news, nil
		}
	}
	entries, at, err := s.readAll(ctx, marksFilter, summary.LastSeq)
	if err != nil {
		return News{}, &Outage{Op: op, Err: err}
	}
	return News{Entries: entries, Next: Position{Store: summary.ID, Number: max(at, summary.LastSeq)}, IsWhole: true}, nil
}

// MarksOf reads every mark of owner at the store's leader, those that the server cannot read included.
func (s *Store) MarksOf(ctx context.Context, owner string) ([]Entry, error) {
	op := "read the marks of " + owner
	if _, err := native.CompleteKey(owner); err != nil {
		return nil, &Refused{Op: op, Err: err}
	}
	summary, err := bus.ReadStreamSummary(ctx, s.api, stream)
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	entries, _, err := s.readAll(ctx, keySubject+native.MarkKindMark+"."+owner+".*", summary.LastSeq)
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	return entries, nil
}

func (s *Store) readAll(ctx context.Context, filter string, last uint64) ([]Entry, uint64, error) {
	entries, at, err := s.walk(ctx, filter, 0, last)
	if err != nil {
		return nil, 0, err
	}
	listed, err := bus.ListSubjects(ctx, s.api, stream, filter)
	if err != nil {
		return nil, 0, err
	}
	type name struct{ owner, session string }
	read := make(map[name]struct{}, len(entries))
	for _, entry := range entries {
		read[name{entry.Owner, entry.Session}] = struct{}{}
	}
	for _, subject := range listed {
		entry, ok := entryOf(subject, Value{})
		if _, isRead := read[name{entry.Owner, entry.Session}]; !ok || isRead {
			continue
		}
		if entry.Value, err = s.value(ctx, strings.TrimPrefix(subject, keySubject)); err != nil {
			return nil, 0, err
		}
		s.countUndecodable(entry.Value)
		if entry.IsUnreadable || entry.Data != nil {
			entries = append(entries, entry)
		}
	}
	return entries, at, nil
}

func (s *Store) walk(ctx context.Context, filter string, at, last uint64) ([]Entry, uint64, error) {
	var entries []Entry
	for at < last {
		stored, err := bus.NextValue(ctx, s.api, stream, filter, at+1)
		if errors.Is(err, bus.ErrNoMessage) {
			return entries, at, nil
		}
		if err != nil {
			return nil, 0, err
		}
		at = stored.Seq
		if entry, ok := entryOf(stored.Subject, Value{Data: stored.Data, Revision: stored.Seq}); ok {
			s.countUndecodable(entry.Value)
			entries = append(entries, entry)
		}
	}
	return entries, at, nil
}

func entryOf(subject string, value Value) (Entry, bool) {
	key, ok := native.ParseMarkKey(strings.TrimPrefix(subject, keySubject))
	return Entry{Owner: key.Owner, Session: key.Session, Value: value}, ok
}
