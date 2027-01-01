package deliveryaudit_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

// TestEachReaderOfARecordedNameReadsBothForms plants a person's comments whose comment.created
// events the outbox recorded as delivered to one name of the one table each. comments.sql, which
// writes the rules of subjectnames a second time, reads each name as the target the table gives,
// with addressed true, and a name that is nobody's as no target.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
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
	names := subjectnamestest.Names()
	comments := make([]string, len(names))
	for index, name := range names {
		comments[index] = uuid.NewString()
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, issue_key, author, body, created_at)
			values ($1, 'AUD-1', '{"kind":"user","id":"alice"}', 'Over to you.', $2)
		`, comments[index], at); err != nil {
			t.Fatalf("plant the comment delivered to %s: %v", name.Subject, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			with written as (
				insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('AUD-1', $1, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $2::text), true, $3)
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, array['notifications.dispatch.issue.AUD-1.comment.created', $4::text] from written
		`, index+1, comments[index], at, name.Subject); err != nil {
			t.Fatalf("plant the comment event delivered to %s: %v", name.Subject, err)
		}
	}

	audited := (&rig{database: database}).audit(t, at.Add(-time.Minute), at.Add(time.Minute))
	for index, name := range names {
		target := ""
		switch {
		case name.Session != "":
			target = "session:" + name.Session
		case name.Claim != "":
			target = "role:" + name.Claim
		}
		addressed := strconv.FormatBool(target != "")
		found := rowsFor(audited, comments[index])
		if len(found) != 1 || found[0]["target"] != target || found[0]["addressed"] != addressed {
			t.Errorf("the audit reads the comment delivered to %s as %v, want one row of target %q addressed %s",
				name.Subject, found, target, addressed)
		}
	}
}
