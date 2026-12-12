package store_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type pmPolicyOutcome struct {
	rows int64
	code string
}

func pmOutcome(tag pgconn.CommandTag, err error) pmPolicyOutcome {
	if err == nil {
		return pmPolicyOutcome{rows: tag.RowsAffected()}
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pmPolicyOutcome{code: pgErr.Code}
	}
	return pmPolicyOutcome{code: err.Error()}
}

// Removing only the added SELECT policy keeps every other current-base trigger and permission.
// The transaction rolls back both that catalog change and the statement under comparison.
func pmBasePolicyOutcome(t *testing.T, db *store.Store, sql string) pmPolicyOutcome {
	t.Helper()
	tx := pmBegin(t, db)
	pmExec(t, tx, `drop policy viewer_project on priority_members;
		set local role dispatch_app;
		select set_config('dispatch.viewer_sees','ACME,BETA,GAMMA',true),
		set_config('dispatch.viewer_open','true',true),set_config('dispatch.viewer_private','true',true)`)
	tag, err := tx.Exec(t.Context(), sql)
	outcome := pmOutcome(tag, err)
	_ = tx.Rollback(t.Context())
	return outcome
}

func pmCompositeKeys(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited)
		values ('ab:c','d',true,false),('ab','c:d',true,false)`)
	pmCorrupt(t, db, "d", []string{"ACME"})
	pmCorrupt(t, db, "c:d", []string{"ACME"})
	holder := pmBegin(t, db)
	pmExec(t, holder, `select from priority_members where priority_id='ab:c' and issue_key='d' for update`)
	_, rewritten, skipped, err := pmBatch(t, db, false)
	if err != nil || rewritten != 1 || skipped != 1 {
		t.Fatalf("colliding flattened keys: rewritten=%d skipped=%d err=%v", rewritten, skipped, err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	n, err := db.FillPriorityMemberProjects(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("retry lost a composite key: rewritten=%d err=%v", n, err)
	}
	var right bool
	if err := db.Pool.QueryRow(t.Context(), `select count(*)=2 and bool_and(rule_projects is null and own and not inherited)
		from priority_members where (priority_id,issue_key) in (('ab:c','d'),('ab','c:d'))`).Scan(&right); err != nil {
		t.Fatal(err)
	}
	if !right {
		t.Fatal("copy upkeep merged or dropped distinct composite keys")
	}
}
