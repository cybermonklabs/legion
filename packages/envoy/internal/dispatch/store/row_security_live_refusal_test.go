package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestARoleUndeliveredEventRefusesAMissingSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	event := seedLiveNote(t, database)
	const insert = `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'role.undelivered', '{"kind":"system","id":"dispatch"}', jsonb_build_object('event_id', $1::bigint, 'role', 'reviewer'), false, $2)`
	if _, err := database.Pool.Exec(t.Context(), insert, event+1000000, 2); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("an undelivered event of a source that does not exist = %v, want SQLSTATE 23503", err)
	}
	if _, err := database.Pool.Exec(t.Context(), insert, event, 2); err != nil {
		t.Fatalf("an undelivered event of a source that exists: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set payload = jsonb_set(payload, '{event_id}', to_jsonb($1::bigint))
		where type = 'role.undelivered'`, event+1000000); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("an undelivered event changed to a source that does not exist = %v, want SQLSTATE 23503", err)
	}
}
