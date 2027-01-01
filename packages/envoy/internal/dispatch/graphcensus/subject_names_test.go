package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms plants one published fallback copy on each form of a
// session's name: its old-form agent subject, its form under project TEST and Dispatch's form. The
// census's session row side (recordedSessions) holds the session once, never TEST.<session>.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const session = "session-named"
	at := time.Now().Add(-time.Hour)
	forms := []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session), native.DispatchAgentPrefix + "TEST." + session}
	plantEvent := func(comment string) int64 {
		t.Helper()
		var eventID int64
		if err := database.Pool.QueryRow(ctx, `
			with written as (
				insert into events (type, actor, payload, notify, created_at, seq)
				values ('comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, $2, 0)
				returning id, created_at
			), delivered as (
				insert into event_delivery_state (id, published_at) select id, created_at from written
			)
			select id from written
		`, comment, at).Scan(&eventID); err != nil {
			t.Fatalf("plant the event of comment %s: %v", comment, err)
		}
		return eventID
	}
	for index, form := range forms {
		comment := fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
		eventID := plantEvent(comment)
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id, created_at, settled_at, published)
			values ($1, $2, $3, $4, $5, $5, true)
		`, comment, form, eventID, session, at); err != nil {
			t.Fatalf("plant the fallback copy published to %s: %v", form, err)
		}
	}

	rows, err := database.Pool.Query(ctx, `select s.id from (`+recordedSessions(censusAuthors)+`) s order by 1`,
		[]string{}, []string{}, []time.Time{})
	if err != nil {
		t.Fatalf("read the census's sessions: %v", err)
	}
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the census's sessions: %v", err)
		}
		sessions = append(sessions, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the census's sessions: %v", err)
	}
	if want := []string{session}; !slices.Equal(sessions, want) {
		t.Errorf("the census holds the sessions %q, want %q: the copies on every form name one session", sessions, want)
	}
}
