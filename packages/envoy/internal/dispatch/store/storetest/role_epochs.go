package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequireEpochOfEachRoleSession fails t for each attempt of a post for a role that names a session and no
// epoch of it, but for the attempts of the posts in older, which a test wrote as a build that knows no epoch.
func RequireEpochOfEachRoleSession(t testing.TB, database *store.Store, older ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'comment ' || comment_id || ', attempt ' || attempt || ', ' || session_id from comment_deliveries
		where target like 'role:%' and session_id is not null and holder_epoch is null and comment_id::text <> all($1)
		union all
		select 'message ' || d.message_id || ', attempt ' || d.attempt || ', ' || d.session_id
		from message_deliveries d join messages m on m.id = d.message_id
		where m.target like 'role:%' and d.session_id <> '' and d.holder_epoch is null and d.message_id::text <> all($1)
	`, append([]string{}, older...))
	if err != nil {
		t.Fatalf("read the roles' attempts: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the roles' attempts: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("attempts for a role name a session without its epoch: %q", found)
	}
}
