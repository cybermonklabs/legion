package graphcensus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachReaderOfARecordedNameReadsBothForms plants one session's copies twice, a published
// fallback copy and a comment event's destination recorded under the session's old-form agent
// subject and again under its form under project TEST, as a build that writes the project-token
// forms records them. The
// census's session row side (recordedSessions) holds the session once, never TEST.<session>, and
// the sizing's bus_delivery and fallback_delivery terms count both copies of each, as the delivered
// graph writes a delivered_to tuple for each.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const session = "session-named"
	at := time.Now().Add(-time.Hour)
	forms := []string{
		contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session),
		contracts.RoleTopicPrefix + "legion-test-x-planner", contracts.RoleSubject("TEST", "legion-test-x-planner"),
		contracts.RoleTopicPrefix + "lead-reviewer", contracts.RoleSubject(contracts.NoProject, "lead-reviewer"),
		contracts.RoleSubject("PRIV", "lead-reviewer"),
	}
	for _, form := range forms {
		comment := uuid.NewString()
		var eventID int64
		if err := database.Pool.QueryRow(ctx, `
			insert into events (type, actor, payload, notify, created_at, published_at, published_destinations, seq)
			values ('comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, $2, $2, array[$3::text], 0)
			returning id
		`, comment, at, form).Scan(&eventID); err != nil {
			t.Fatalf("plant the comment event delivered to %s: %v", form, err)
		}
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
		t.Errorf("the census holds the sessions %q, want %q: the copies in both forms name one session", sessions, want)
	}

	for _, kind := range storeKinds() {
		if kind.Name != "bus_delivery" && kind.Name != "fallback_delivery" {
			continue
		}
		var counted int
		if err := database.Pool.QueryRow(ctx, `select `+kind.count).Scan(&counted); err != nil {
			t.Fatalf("count the %s term: %v", kind.Name, err)
		}
		if counted != len(forms) {
			t.Errorf("the %s term counts %d copies, want all %d historical session and role forms", kind.Name, counted, len(forms))
		}
	}
}
