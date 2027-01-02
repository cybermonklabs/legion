package graphcensus

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// No event names the role or the session, so only the rows that the bridge carried to the comment
// name them.
func TestTheCensusNamesAMovedPostsSessionAndRoleWithTheMessageTablesGone(t *testing.T) {
	const (
		role    = "census-moved-role"
		session = "ses_census_moved_reader"
	)
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice') returning key)
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MOVED-1', key, 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001' from project
	`); err != nil {
		t.Fatalf("write the issue: %v", err)
	}
	var message string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target)
		values ('MOVED-1', '{"kind":"user","id":"alice"}', 'For the role alone.', $1)
		returning id::text
	`, "role:"+role).Scan(&message); err != nil {
		t.Fatalf("write the message to the role: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1::uuid, 1, 'steer', $2, 'sent')
	`, message, session); err != nil {
		t.Fatalf("write the attempt that reached %s: %v", session, err)
	}
	for _, table := range []string{"messages", "message_deliveries", "message_blocks", "message_block_state",
		"message_block_refs", "message_send_request_keys", "user_agent_thread_dismissed"} {
		if _, err := database.Pool.Exec(ctx, `alter table `+table+` rename to hidden_`+table); err != nil {
			t.Fatalf("hide %s: %v", table, err)
		}
	}

	report := storeCensusOf(t, database)
	for kind, at := range map[string]string{
		graphstore.KindSession: "session " + session,
		graphstore.KindRole:    "role " + role,
		graphstore.KindPage:    "page " + graphstore.RolePageID(role),
	} {
		named := ""
		for _, difference := range censusKind(t, report, kind).ReportedRows {
			if difference.At == at {
				named = difference.Cause
			}
		}
		if named != "the row names a node the store does not hold" {
			t.Errorf("the census reads %s as %q, want a row with no node", at, named)
		}
	}
}
