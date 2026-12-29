package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms plants one session's copies on each form of its name,
// a published fallback copy and a comment event's destination on each: its old-form agent subject,
// its form under project TEST and Dispatch's form. The census's session row side (recordedSessions)
// holds the session once, never TEST.<session>, and the sizing's bus_delivery and fallback_delivery
// terms count every copy, as the delivered graph writes a delivered_to tuple for each. A role's topic
// is counted where the graph writes a tuple for it: by the claim it names, and by the length of that
// claim, not of the name under its project.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const session = "session-named"
	at := time.Now().Add(-time.Hour)
	forms := []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session), native.DispatchAgentPrefix + "TEST." + session}
	for index, form := range forms {
		comment := fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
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
		t.Errorf("the census holds the sessions %q, want %q: the copies on every form name one session", sessions, want)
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
			t.Errorf("the %s term counts %d copies, want %d, one on each form", kind.Name, counted, len(forms))
		}
	}

	longest := strings.Repeat("r", graphstore.MaxAddressBytes)
	for _, role := range []struct {
		topic string
		want  bool
	}{
		{contracts.RoleTopicPrefix + "legion-test-x-planner", true},
		{contracts.RoleSubject("TEST", "legion-test-x-planner"), true},
		{contracts.RoleSubject("PRIV", "lead-reviewer"), true},
		{contracts.RoleSubject(contracts.NoProject, longest), true},
		{contracts.RoleSubject(contracts.NoProject, longest+"r"), false},
		{contracts.RoleTopicPrefix + "*", false},
		{contracts.RoleTopicPrefix, false},
	} {
		var reaches bool
		if err := database.Pool.QueryRow(ctx, `select `+reachesANode("$1::text"), role.topic).Scan(&reaches); err != nil {
			t.Fatalf("read whether the sizing counts a copy to %.60s: %v", role.topic, err)
		}
		claim, named := subjectnames.RoleClaim(role.topic)
		if written := named && graphstore.AddressFits(claim); reaches != role.want || written != role.want {
			t.Errorf("a copy to the role topic %.60s of %d bytes: the sizing counts it %t and the delivered graph writes it %t, want %t",
				role.topic, len(role.topic), reaches, written, role.want)
		}
	}
}
