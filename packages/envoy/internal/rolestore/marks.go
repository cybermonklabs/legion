package rolestore

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/rolelease"
)

const marksLimit = 15 * time.Second

type suspendMarks struct {
	store  *markstore.Store
	owners marks.Owners
}

func (m suspendMarks) reading(ctx context.Context, owner, session string) (markstore.Reading, error) {
	return atLeader(ctx, func(ctx context.Context) (markstore.Reading, error) { return m.store.Read(ctx, owner, session) })
}

func (m suspendMarks) Read(ctx context.Context, name rolelease.MarkName) (rolelease.Mark, error) {
	reading, err := m.reading(ctx, name.Owner, name.Session)
	if err != nil {
		return rolelease.Mark{}, err
	}
	return m.judged(reading), nil
}

// judged takes an end without the store's time for a mark that cannot be read: nobody knows how long its agent has had to
// come back.
func (m suspendMarks) judged(reading markstore.Reading) rolelease.Mark {
	switch standing, mark := reading.Judge(m.owners); standing {
	case marks.Stands:
		return rolelease.Mark{Stands: rolelease.Yes, ID: mark.ID, SetAt: mark.At, OwnerGone: reading.IsOwnerGone()}
	case marks.Ended:
		if reading.Mark.Stored.IsZero() {
			return rolelease.Mark{Spoiled: true}
		}
		return rolelease.Mark{Stands: rolelease.No, ID: mark.ID, EndedAt: mark.At, StoredAt: reading.Mark.Stored, By: &reading}
	case marks.Absent:
		return rolelease.Mark{Stands: rolelease.No, By: &reading}
	default:
		return rolelease.Mark{Spoiled: reading.Mark.IsUnreadable || reading.Mark.Data != nil}
	}
}

// All reads what each owner says of its marks before it lists them. An owner completes its marks last, so none of
// its marks is missing from a list that comes after.
func (m suspendMarks) All(ctx context.Context) (roleservice.AllMarks, error) {
	ctx, cancel := context.WithTimeout(ctx, marksLimit)
	defer cancel()
	complete := map[string]markstore.Value{}
	for owner := range m.owners {
		reading, err := m.reading(ctx, owner, "")
		if err != nil {
			return roleservice.AllMarks{}, err
		}
		complete[owner] = reading.Complete
	}
	listed, err := m.store.Since(ctx, markstore.Position{})
	if err != nil {
		return roleservice.AllMarks{}, err
	}
	all := roleservice.AllMarks{Marks: make(map[rolelease.MarkName]rolelease.Mark, len(listed.Entries))}
	for _, owner := range slices.Sorted(maps.Keys(m.owners)) {
		if !marks.IsCompleteIn(listed.Next.Store, complete[owner].Data) {
			all.Incomplete = append(all.Incomplete, owner)
		}
	}
	for _, entry := range listed.Entries {
		name := rolelease.MarkName{Owner: entry.Owner, Session: entry.Session}
		if entry.Data == nil && !entry.IsUnreadable {
			delete(all.Marks, name)
			continue
		}
		all.Marks[name] = m.judged(markstore.Reading{
			Owner: entry.Owner, Session: entry.Session, Store: listed.Next.Store, Complete: complete[entry.Owner], Mark: entry.Value,
		})
	}
	return all, nil
}
