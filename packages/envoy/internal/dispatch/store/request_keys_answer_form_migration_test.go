package store

import "testing"

// A kept answer that is in the table before the migration has the empty form, and so has one that the release before
// keeps after it, whose statement names no form.
func TestAKeptAnswerThatNamesNoFormHasTheEmptyOne(t *testing.T) {
	t.Parallel()
	const before, version = 20270101195554, 20270101224121
	database := openMigratedTestStore(t, before)
	keep := func(key string) {
		t.Helper()
		execFixture(t, t.Context(), database, "keep an answer under "+key, `
			insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response)
			values ('alice', $1, 'digest', 'POST', '/api/v2/comments', null, 201, '{}')`, key)
	}
	keep("before the migration")
	if err := database.migrate(t.Context(), migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply the migration: %v", err)
	}
	keep("after the migration")
	var kept, empty int
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where answer_form = '') from request_keys`).Scan(&kept, &empty); err != nil {
		t.Fatalf("read the forms of the kept answers: %v", err)
	}
	if kept != 2 || empty != 2 {
		t.Errorf("%d kept answers, %d of the empty form, want 2 and 2", kept, empty)
	}
}
