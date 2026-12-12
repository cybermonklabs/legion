package store_test

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pmRefusalLogs(t *testing.T) {
	for _, drain := range []bool{false, true} {
		for _, row := range []struct{ table, held, transaction, mode string }{
			{"priority_members", "share", "write", "row exclusive"},
			{"priority_tuples", "access exclusive", "read", "access share"},
			{"issues", "access exclusive", "read", "access share"},
			{"priority_member_projects_owed", "share", "write", "row exclusive"},
		} {
			t.Run(fmt.Sprintf("drain=%t/%s", drain, row.table), func(t *testing.T) {
				db := pmOpen(t)
				pmDue(t, db, "GAMMA-1")
				one := storetest.SingleConnection(t, db)
				var pid uint32
				var originalTimeout string
				if err := one.Pool.QueryRow(t.Context(), `select pg_backend_pid(),current_setting('lock_timeout')`).Scan(&pid, &originalTimeout); err != nil {
					t.Fatal(err)
				}
				recorder := &logtest.Recorder{}
				logtest.SetDefault(t, recorder)
				holder := pmBegin(t, db)
				pmExec(t, holder, `lock table public.`+row.table+` in `+row.held+` mode`)
				attempt := &store.PriorityMemberProjectsAttemptForTest{}
				for range 2 {
					_, _, _, err := store.PriorityMemberProjectsBatchForTest(t.Context(), one, drain, attempt)
					if !isPGCode(err, "55P03") {
						t.Fatalf("expected NOWAIT refusal: %v", err)
					}
					var retained int
					if err := db.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where pid=$1 and relation in ('issues'::regclass,'priority_tuples'::regclass,'priority_members'::regclass,'priority_member_projects_owed'::regclass)`, pid).Scan(&retained); err != nil {
						t.Fatal(err)
					}
					if retained != 0 {
						t.Fatal("a refused batch retained a table lock")
					}
				}
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, _, _, err := store.PriorityMemberProjectsBatchForTest(t.Context(), one, drain, attempt); err != nil {
					t.Fatal(err)
				}
				pmDue(t, db, "GAMMA-1")
				holder = pmBegin(t, db)
				pmExec(t, holder, `lock table public.`+row.table+` in `+row.held+` mode`)
				_, _, _, err := store.PriorityMemberProjectsBatchForTest(t.Context(), one, drain, attempt)
				if !isPGCode(err, "55P03") {
					t.Fatalf("refusal after a commit=%v", err)
				}
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				var tries []int64
				for _, record := range recorder.Records() {
					if record.Message != "dispatch: a priority member projects batch was refused a table lock" {
						continue
					}
					attrs := map[string]slog.Value{}
					record.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value; return true })
					wantTx := row.transaction
					if drain && row.table == "priority_member_projects_owed" {
						wantTx = "read"
					}
					if attrs["table"].String() != row.table || attrs["mode"].String() != row.mode || attrs["transaction"].String() != wantTx {
						t.Fatalf("refusal named the wrong lock: %v", attrs)
					}
					tries = append(tries, attrs["tries"].Int64())
				}
				if !slices.Equal(tries, []int64{1, 2, 1}) {
					t.Fatalf("consecutive refused tries=%v, want [1 2 1]", tries)
				}
				var after string
				if err := one.Pool.QueryRow(t.Context(), `select current_setting('lock_timeout')`).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after != originalTimeout {
					t.Fatalf("batch changed lock_timeout %q to %q", originalTimeout, after)
				}
			})
		}
	}
}

func pmReindexDeadlock(t *testing.T, drain, batchFirst bool) {
	db := pmOpen(t)
	pmDue(t, db, "GAMMA-1")
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	holder := pmBegin(t, db)
	pmExec(t, holder, `reindex index priority_members_pkey`)
	h := pmHoldBatch(t, db, drain, "read_query")
	holderPID := backendPID(t, t.Context(), holder)
	var hand <-chan error
	if batchFirst {
		hand = pmRun(t, func() error {
			_, err := holder.Exec(t.Context(), `lock table priority_tuples in access exclusive mode`)
			if err != nil {
				return err
			}
			return holder.Commit(t.Context())
		})
		pmWaitPID(t, db, holderPID, h.pid, hand)
		h.release()
	} else {
		h.release()
		pmWaitPID(t, db, h.pid, holderPID, h.done)
		hand = pmRun(t, func() error {
			_, err := holder.Exec(t.Context(), `lock table priority_tuples in access exclusive mode`)
			if err != nil {
				return err
			}
			return holder.Commit(t.Context())
		})
	}
	batch := testwait.Receive(t, "the index-deadlock batch to return", h.done)
	handErr := testwait.Receive(t, "the index-deadlock hand transaction to return", hand)
	if !((isPGCode(batch.err, "40P01") && handErr == nil) || (batch.err == nil && isPGCode(handErr, "40P01"))) {
		t.Fatalf("deadlock participants: batch=%v hand=%v", batch.err, handErr)
	}
	if isPGCode(batch.err, "40P01") {
		found := false
		for _, record := range recorder.Records() {
			if record.Message == "dispatch: a priority member projects batch met a deadlock" {
				record.Attrs(func(a slog.Attr) bool {
					if a.Key == "tries" && a.Value.Int64() == 1 {
						found = true
					}
					return true
				})
			}
		}
		if !found {
			t.Fatal("aborted index-deadlock batch logged no first try")
		}
	}
	_ = holder.Rollback(t.Context())
	pmDrain(t, db)
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
}
