package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pmOwedInsertDeadlock(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `create or replace function public.priority_members_owed() returns trigger
		language plpgsql security definer set search_path=pg_catalog,public as $$
		begin
		 if current_setting('dispatch.priority_member_upkeep',true)='on' then return null;end if;
		 perform pg_advisory_xact_lock(178233,2);
		 if tg_op='UPDATE' then perform public.priority_members_owe(old.issue_key);end if;
		 perform public.priority_members_owe(new.issue_key);
		 return null;
		end $$`)
	gate := pmBegin(t, db)
	pmExec(t, gate, `select pg_advisory_xact_lock(178233,2)`)
	writer := pmBegin(t, db)
	writerPID := backendPID(t, t.Context(), writer)
	written := pmRun(t, func() error {
		_, err := writer.Exec(t.Context(), `update priority_members set issue_key='GAMMA-2' where issue_key='GAMMA-1'`)
		if err != nil {
			return err
		}
		return writer.Commit(t.Context())
	})
	if _, early := storetest.WaitForQueuedBehind(t, gate, writerPID, written); early {
		t.Fatal("writer did not reach the post-row-lock hook")
	}
	debtHolder := pmBegin(t, db)
	pmExec(t, debtHolder, `lock table priority_member_projects_owed in share mode`)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, early := storetest.WaitForQueuedBehind(t, debtHolder, writerPID, written); early {
		t.Fatal("owed insert did not wait for the owed table")
	}
	held := pmRun(t, func() error {
		_, err := debtHolder.Exec(t.Context(), `select from priority_members where issue_key='GAMMA-1' for update`)
		if err != nil {
			return err
		}
		return debtHolder.Commit(t.Context())
	})
	writerErr := testwait.Receive(t, "the owed-insert writer to resolve its deadlock", written)
	holderErr := testwait.Receive(t, "the owed-table holder to resolve its deadlock", held)
	if !((isPGCode(writerErr, "40P01") && holderErr == nil) || (writerErr == nil && isPGCode(holderErr, "40P01"))) {
		t.Fatalf("owed deadlock: writer=%v holder=%v", writerErr, holderErr)
	}
	_ = writer.Rollback(t.Context())
	_ = debtHolder.Rollback(t.Context())
	if writerErr != nil {
		if pmPending(t, db) != 0 {
			t.Fatal("the aborted member change kept its debt")
		}
		pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	} else {
		pmWant(t, db, "GAMMA-2")
		pmDrain(t, db)
	}
}
