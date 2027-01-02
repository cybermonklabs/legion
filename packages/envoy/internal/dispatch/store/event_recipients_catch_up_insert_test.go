package store

import (
	"slices"
	"testing"
	"time"
)

// RecipientsCatchUpBatchForTest is the catch-up pass's batch size, for the store_test passes that
// span more than one batch.
const RecipientsCatchUpBatchForTest = recipientsCatchUpBatch

// RecipientsCatchUpReadEndForTest is the end of the read of the store's last catch-up pass: while a
// start is hidden and no cursor stands, the next pass reads only what was published after it.
func RecipientsCatchUpReadEndForTest(s *Store) time.Time {
	s.recipientsCatchUp.mu.Lock()
	defer s.recipientsCatchUp.mu.Unlock()
	if s.recipientsCatchUp.readEnd == nil {
		return time.Time{}
	}
	return *s.recipientsCatchUp.readEnd
}

// The catch-up pass reads the events it catches up and inserts their rows in statements of their
// own, so a reset or a truncate can delete an event between the two, and a later append can reuse
// its id. The insert writes a row only for an event that still stands as the pass read it: a row
// of an id no event holds, and one of an id whose event has another created_at, are not written.
func TestTheCatchUpInsertWritesNoRowForAnEventThatNoLongerStandsAsItWasRead(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := t.Context()
	var standing int64
	var createdAt time.Time
	if err := s.Pool.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false)
		returning id, created_at
	`).Scan(&standing, &createdAt); err != nil {
		t.Fatalf("append the event: %v", err)
	}
	rows := catchUpRows{
		eventIDs:   []int64{standing, standing, standing + 1_000_000},
		addressees: []string{"session-standing", "session-reused", "session-deleted"},
		places:     []int64{1, 2, 1},
		eventAts:   []time.Time{createdAt, createdAt.Add(-time.Hour), createdAt},
	}
	written, err := rows.insert(ctx, s.Pool)
	if err != nil {
		t.Fatalf("insert the rows: %v", err)
	}
	var addressees []string
	if err := s.Pool.QueryRow(ctx, `
		select coalesce(array_agg(addressee order by addressee), '{}') from event_recipients
	`).Scan(&addressees); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if written != 1 || !slices.Equal(addressees, []string{"session-standing"}) {
		t.Fatalf("the insert wrote %d row(s) naming %v, want the standing event's row alone", written, addressees)
	}
}
