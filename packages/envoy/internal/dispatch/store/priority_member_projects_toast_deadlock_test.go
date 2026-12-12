package store_test

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pmToastDeadlock(t *testing.T, drain bool) {
	db := pmOpen(t)
	priority := pmNoise(2600)
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ($1,'MISSING-1',true,false)`, priority)
	pmCorrupt(t, db, "MISSING-1", []string{"ACME"})
	pmExec(t, db.Pool, `truncate priority_member_projects_owed;select priority_members_owe(null)`)
	var index string
	if err := db.Pool.QueryRow(t.Context(), `select indexrelid::regclass::text from pg_index where indrelid=(select reltoastrelid from pg_class where oid='priority_members'::regclass)`).Scan(&index); err != nil {
		t.Fatal(err)
	}
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	holder := pmBegin(t, db)
	pmExec(t, holder, `reindex index `+index)
	h := pmHoldBatch(t, db, drain, "read_query")
	holderPID := backendPID(t, t.Context(), holder)
	h.release()
	pmWaitPID(t, db, h.pid, holderPID, h.done)
	done := pmRun(t, func() error {
		_, err := holder.Exec(t.Context(), `lock table priority_members in access exclusive mode`)
		if err != nil {
			return err
		}
		return holder.Commit(t.Context())
	})
	batch := testwait.Receive(t, "the TOAST-index deadlock batch to finish", h.done)
	handErr := testwait.Receive(t, "the TOAST-index holder to finish", done)
	if !((isPGCode(batch.err, "40P01") && handErr == nil) || (batch.err == nil && isPGCode(handErr, "40P01"))) {
		t.Fatalf("TOAST deadlock participants: batch=%v holder=%v", batch.err, handErr)
	}
	logged := false
	for _, record := range recorder.Records() {
		if record.Message == "dispatch: a priority member projects batch was refused a table lock" {
			t.Fatal("a TOAST-index wait was misreported as a table-lock refusal")
		}
		if record.Message == "dispatch: a priority member projects batch met a deadlock" {
			record.Attrs(func(a slog.Attr) bool {
				if a.Key == "tries" && a.Value.Int64() == 1 {
					logged = true
				}
				return true
			})
		}
	}
	if isPGCode(batch.err, "40P01") && !logged {
		t.Fatal("an aborted TOAST-index batch omitted its retry record")
	}
	_ = holder.Rollback(t.Context())
	pmDrain(t, db)
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pmCopyPair(t, db, priority, "MISSING-1"); len(got) != 0 {
		t.Fatalf("TOAST deadlock retry left %v", got)
	}
}
