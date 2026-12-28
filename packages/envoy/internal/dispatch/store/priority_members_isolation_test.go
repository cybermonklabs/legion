package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// A writer of priority_members waits for the writer before it and then reads what that one committed. A snapshot from
// before the wait does not hold it, so the members would be computed from issues that no longer stand so.
func TestPriorityMembersRefuseAFixedSnapshot(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('PMFS', 'Priority snapshot', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PMFS-1', 'PMFS', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001'),
			('PMFS-2', 'PMFS', 2, 'Child', '{"kind":"user","id":"alice"}', '00000002')`); err != nil {
		t.Fatalf("seed a parent and a child: %v", err)
	}
	for _, write := range []struct{ name, statement string }{
		{"the recompute", `select public.priority_members_recompute(array['PMFS-1'])`},
		{"a trigger that writes members", `select public.priority_members_trigger_lock('a trigger', true)`},
		{"a trigger that reads members", `select public.priority_members_trigger_lock('a trigger', false)`},
		{"a move of an issue under another", `update public.issues set parent_key = 'PMFS-1' where key = 'PMFS-2'; set constraints all immediate`},
	} {
		for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable, pgx.ReadCommitted} {
			tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: isolation})
			if err != nil {
				t.Fatalf("begin %s: %v", isolation, err)
			}
			_, err = tx.Exec(t.Context(), write.statement)
			_ = tx.Rollback(t.Context())
			refused := ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState)
			if want := isolation != pgx.ReadCommitted; refused != want || !want && err != nil {
				t.Errorf("%s under %s: refused %t (%v), want refused %t", write.name, isolation, refused, err, want)
			}
		}
	}
}
