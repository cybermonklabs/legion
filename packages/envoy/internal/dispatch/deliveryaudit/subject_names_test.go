package deliveryaudit_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms plants a person's comments whose comment.created
// events the outbox recorded as delivered to one name each: a session's agent subject and a role's
// topic in each form, a free-form role's topic under a project, which the listener reads as that
// project's own claim, and names that are nobody's. comments.sql reads each name as the target it
// names, with addressed true, and a name that is nobody's as no target; Dispatch's Go readers
// (subjectnames.AgentSession, RoleClaim) read each the same way.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const session, legion, freeForm = "s-named", "legion-test-x-planner", "lead-reviewer"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('AUD', 'Audit', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('AUD-1', 'AUD', 1, 'Both forms', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("plant the issue: %v", err)
		}
	}
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	rows := []struct {
		destination, target string
	}{
		{contracts.LegacyAgentSubject(session), "session:" + session},
		{contracts.AgentSubject("TEST", session), "session:" + session},
		{contracts.AgentSubject(contracts.NoProject, session), "session:" + session},
		{contracts.AgentTopicPrefix + "*." + session, "session:" + session},
		{native.DispatchAgentPrefix + "TEST." + session, "session:" + session},
		{native.DispatchAgentPrefix + contracts.NoProject + "." + session, "session:" + session},
		{native.DispatchAgentPrefix + "TEST." + session + ".more", ""},
		{native.DispatchAgentPrefix + "test." + session, ""},
		{contracts.AgentTopicPrefix + "infra." + session, ""},
		{contracts.AgentTopicPrefix + "TEST.a.b", ""},
		{contracts.AgentTopicPrefix + "TEST.", ""},
		{contracts.AgentTopicPrefix + ">", ""},
		{contracts.AgentTopicPrefix, ""},
		{contracts.RoleTopicPrefix + legion, "role:" + legion},
		{contracts.RoleSubject("TEST", legion), "role:" + legion},
		{contracts.RoleSubject("OTHER", legion), "role:" + legion},
		{contracts.RoleTopicPrefix + freeForm, "role:" + freeForm},
		{contracts.RoleSubject(contracts.NoProject, freeForm), "role:" + freeForm},
		{contracts.RoleSubject("PRIV", freeForm), "role:PRIV." + freeForm},
		{contracts.RoleSubject("TEST", ">"), ""},
		{contracts.RoleTopicPrefix + "*", ""},
		{contracts.RoleTopicPrefix, ""},
	}
	comments := make([]string, len(rows))
	for index, row := range rows {
		comments[index] = uuid.NewString()
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, issue_key, author, body, created_at)
			values ($1, 'AUD-1', '{"kind":"user","id":"alice"}', 'Over to you.', $2)
		`, comments[index], at); err != nil {
			t.Fatalf("plant the comment delivered to %s: %v", row.destination, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
			values ('AUD-1', $1, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $2::text), true, $3, $3,
			        array['notifications.dispatch.issue.AUD-1.comment.created', $4::text])
		`, index+1, comments[index], at, row.destination); err != nil {
			t.Fatalf("plant the comment event delivered to %s: %v", row.destination, err)
		}
	}

	audited := (&rig{database: database}).audit(t, at.Add(-time.Minute), at.Add(time.Minute))
	for index, row := range rows {
		addressed := strconv.FormatBool(row.target != "")
		found := rowsFor(audited, comments[index])
		if len(found) != 1 || found[0]["target"] != row.target || found[0]["addressed"] != addressed {
			t.Errorf("the audit reads the comment delivered to %s as %v, want one row of target %q addressed %s",
				row.destination, found, row.target, addressed)
		}
		target := ""
		if named, ok := subjectnames.AgentSession(row.destination); ok {
			target = "session:" + named
		} else if claim, ok := subjectnames.RoleClaim(row.destination); ok {
			target = "role:" + claim
		}
		if target != row.target {
			t.Errorf("in Go, %s names %q, want %q", row.destination, target, row.target)
		}
	}
}
