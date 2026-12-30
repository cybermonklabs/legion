package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	followEntryOpened  = "ask.opened"
	followEntryRemoved = "ask.follower_removed"
)

// FollowEntry is an entry that made a session follow an ask or ended its follow, with the event that recorded it and the
// actor that wrote it.
type FollowEntry struct {
	Event int64
	Type  string
	At    time.Time
	By    model.Actor
}

var followEntriesStatement = `
	select entry.ask_id, entry.session_id, entry.id, entry.type, entry.created_at, entry.by
	from (` + asof.AskFollowEntries(`$1::uuid[]`) + `) entry
	order by entry.id`

// FollowEntries reads each session's entries on the asks, oldest first, by the ask's id and then the session's.
func FollowEntries(ctx context.Context, q store.Queryer, askIDs []string) (map[string]map[string][]FollowEntry, error) {
	rows, err := q.Query(ctx, followEntriesStatement, askIDs)
	if err != nil {
		return nil, fmt.Errorf("read what made the followers of the asks follow them: %w", err)
	}
	entries := map[string]map[string][]FollowEntry{}
	var askID, sessionID string
	var entry FollowEntry
	if _, err := pgx.ForEachRow(rows, []any{&askID, &sessionID, &entry.Event, &entry.Type, &entry.At, &entry.By}, func() error {
		if entries[askID] == nil {
			entries[askID] = map[string][]FollowEntry{}
		}
		entries[askID][sessionID] = append(entries[askID][sessionID], entry)
		entry.By = model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what made the followers of the asks follow them: %w", err)
	}
	return entries, nil
}

// FollowAt is the part of a session's entries on an ask that its follow at the event through rests on: those after it last
// left.
func FollowAt(entries []FollowEntry, through int64) []FollowEntry {
	entries = entriesThrough(entries, through)
	left := -1
	for index, entry := range entries {
		if entry.Type == followEntryRemoved {
			left = index
		}
	}
	return entries[left+1:]
}

// NamedAt is the part of a session's entries on an ask that the list of its followers in the event through rests on: those
// of its follow at that event and, since the list always names who asked, the ask itself.
func NamedAt(entries []FollowEntry, through int64) []FollowEntry {
	follow := FollowAt(entries, through)
	if entries = entriesThrough(entries, through); len(follow) < len(entries) && entries[0].Type == followEntryOpened {
		return append([]FollowEntry{entries[0]}, follow...)
	}
	return follow
}

func entriesThrough(entries []FollowEntry, through int64) []FollowEntry {
	for index, entry := range entries {
		if entry.Event > through {
			return entries[:index]
		}
	}
	return entries
}
