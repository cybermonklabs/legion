package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestWindowMembershipCompletionRejectsUnfinishedPhasesAndOwnerDebt(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261230225200)
	for _, sql := range []string{
		`update embedding_window_membership_repair set completed_at = now() where id`,
		`update embedding_window_membership_repair set seed_kind = 1 where id`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Fatalf("invalid progress returned %v, want check violation", err)
		}
	}
	switchExec(t, database.Pool, `update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4 where id`)
	switchExec(t, database.Pool, `insert into embedding_window_membership_owed (kind, id) values ('comment', gen_random_uuid())`)
	if _, err := database.Pool.Exec(t.Context(), `update embedding_window_membership_repair set completed_at = now() where id`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("completion with owner debt returned %v, want check violation", err)
	}
	switchExec(t, database.Pool, `update embedding_window_membership_owed set reason = 'it cannot be repaired'`)
	switchExec(t, database.Pool, `update embedding_window_membership_repair set completed_at = now() where id`)
	if _, err := database.Pool.Exec(t.Context(), `insert into embedding_window_membership_owed (kind, id) values ('ask', gen_random_uuid())`); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("debt after completion returned %v, want check violation", err)
	}
}
