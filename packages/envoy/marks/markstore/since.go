package markstore

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// roomPercent is how full the store may be when fan-out lets a new mark count. The rest is for the end
// of each mark that stands.
const roomPercent = 90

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

// News is what Since read: each mark written after the position that it was asked from, and the
// position to ask from next. IsWhole says that Entries holds every mark of the store, so a mark that
// the caller knows and that is in neither Entries nor Unreadable is gone. Unreadable names each mark
// that the store lists and cannot read, by its owner and session. Only a whole reading finds one.
// HasRoom says that the store may take a new mark: an end, and a mark that is written again after a
// loss, needs no such room.
type News struct {
	Entries    []Entry
	Unreadable []Entry
	Next       Position
	IsWhole    bool
	HasRoom    bool
}

// Since reads each mark written after from, at the store's leader. It reads all of them where from is
// the zero Position, names another store, or is above the store's last number, which falls back when
// the servers lose writes that they had confirmed, and where the new marks do not reach that number. A
// caller asks from the zero Position at its start and from time to time, to find a mark that was lost
// while the numbers went on, and one that cannot be read.
func (s *Store) Since(ctx context.Context, from Position) (News, error) {
	const op = "read the new marks"
	summary, err := bus.ReadStreamSummary(ctx, s.api, stream)
	if err != nil {
		return News{}, &Outage{Op: op, Err: err}
	}
	news := News{Next: Position{Store: summary.ID, Number: summary.LastSeq},
		HasRoom: summary.MaxBytes <= 0 || summary.Bytes*100 <= uint64(summary.MaxBytes)*roomPercent}
	if from.Number > 0 && from.Store == summary.ID && from.Number <= summary.LastSeq {
		var at uint64
		if news.Entries, at, err = s.walk(ctx, from.Number, summary.LastSeq); err != nil {
			return News{}, &Outage{Op: op, Err: err}
		}
		if at >= summary.LastSeq {
			news.Next.Number = at
			return news, nil
		}
	}
	news.IsWhole = true
	entries, at, err := s.walk(ctx, 0, summary.LastSeq)
	if err != nil {
		return News{}, &Outage{Op: op, Err: err}
	}
	news.Entries, news.Next.Number = entries, max(at, summary.LastSeq)
	if err := s.compare(ctx, &news); err != nil {
		return News{}, &Outage{Op: op, Err: err}
	}
	return news, nil
}

// walk reads the marks after number at, up to number last or the first that the server does not give,
// and returns the number of the last one that it read.
func (s *Store) walk(ctx context.Context, at, last uint64) ([]Entry, uint64, error) {
	var entries []Entry
	for at < last {
		stored, err := bus.NextValue(ctx, s.api, stream, marksFilter, at+1)
		if errors.Is(err, bus.ErrNoMessage) {
			return entries, at, nil
		}
		if err != nil {
			return nil, 0, err
		}
		at = stored.Seq
		if entry, ok := entryOf(stored.Subject, Value{Data: stored.Data, Revision: stored.Seq}); ok {
			entries = append(entries, entry)
		}
	}
	return entries, at, nil
}

// compare adds to a whole reading each mark that the leader's index lists and that walk did not give:
// the walk ends at a value that the server cannot read, as at the last one.
func (s *Store) compare(ctx context.Context, news *News) error {
	listed, err := bus.ListSubjects(ctx, s.api, stream, marksFilter)
	if err != nil {
		return err
	}
	type name struct{ owner, session string }
	read := make(map[name]struct{}, len(news.Entries))
	for _, entry := range news.Entries {
		read[name{entry.Owner, entry.Session}] = struct{}{}
	}
	for _, subject := range listed {
		entry, ok := entryOf(subject, Value{})
		if _, isRead := read[name{entry.Owner, entry.Session}]; !ok || isRead {
			continue
		}
		stored, err := bus.LastValue(ctx, s.api, stream, subject, s.writer)
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			news.Unreadable = append(news.Unreadable, entry)
		case err != nil:
			return err
		case stored.Data != nil:
			entry.Value = Value{Data: stored.Data, Revision: stored.Seq}
			news.Entries = append(news.Entries, entry)
		}
	}
	return nil
}

func entryOf(subject string, value Value) (Entry, bool) {
	key, ok := native.ParseMarkKey(strings.TrimPrefix(subject, keySubject))
	return Entry{Owner: key.Owner, Session: key.Session, Value: value}, ok
}
