package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGraphSourceLocksWaitForHiddenRowsWithoutChangingTheCaller(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, request := openRequestProbe(t)
	comments := seedGraphLockComments(t, database)
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate", true: "queued"}[queued], func(t *testing.T) {
			callCtx := WithOwnerRules(WithViewer(ctx, Viewer{
				Person: "alice", Session: "source-lock-session", Sees: []string{"PUB"}, HeldTo: "PUB",
			}), "POST /source-lock", []OwnerRule{OwnerStatesDerivedGraph})
			tx, err := request.Begin(callCtx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			before := graphLockCaller(t, callCtx, tx)
			var hidden int
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("hidden source is readable before locking: count=%d error=%v", hidden, err)
			}
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, comments[0]); err != nil {
				t.Fatal(err)
			}
			inputs := GraphSourceLockInputs{
				RefFromKinds: []string{"comment"}, RefFromIDs: []string{comments[0]},
				RefToKinds: []string{""}, RefToIDs: []string{""},
			}
			writer := sessionWriter{name: "hidden graph source lock", tx: tx, pid: tx.Conn().PgConn().PID(), write: func(ctx context.Context, tx pgx.Tx) error {
				if queued {
					return RunWrite(ctx, tx, func(b *WriteBatch) error {
						QueueGraphSourceLocks(b, inputs)
						b.Queue("write public content after the source lock", `insert into rls_probe values (90, 'PUB')`)
						return nil
					})
				}
				return LockGraphSources(ctx, tx, inputs)
			}}
			finish := writer.writeBehind(t, callCtx, database, sessionWriter{name: "hidden comment holder", tx: holder, pid: holderPID})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			finish()
			if after := graphLockCaller(t, callCtx, tx); !reflect.DeepEqual(after, before) || after[0] != RequestRole {
				t.Fatalf("source locking changed caller role/settings: before=%q after=%q", before, after)
			}
			if err := tx.QueryRow(callCtx, `select count(*) from comments where id = $1::uuid`, comments[0]).Scan(&hidden); err != nil || hidden != 0 {
				t.Fatalf("source locking exposed hidden content: count=%d error=%v", hidden, err)
			}
			want := []int{1}
			if queued {
				want = []int{1, 90}
			}
			if got := readProbe(t, callCtx, tx); !slices.Equal(got, want) {
				t.Fatalf("ordinary SQL after locking read %v, want %v", got, want)
			}
			if _, err := tx.Exec(callCtx, `insert into rls_probe values (91, 'PRIV')`); !refusedByPolicy(err) {
				t.Fatalf("source locking permitted a hidden content write: %v", err)
			}
		})
	}
}

func TestGraphSourceLocksRequireDeclaredAuthorityBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "POST /undeclared-source-lock", nil)
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := LockGraphSources(ctx, tx, GraphSourceLockInputs{}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared immediate lock answered %v", err)
	}
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		b.Queue("ordinary write before an undeclared source lock", `insert into rls_probe values (92, 'PUB')`)
		QueueGraphSourceLocks(b, GraphSourceLockInputs{})
		return nil
	}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared queued lock answered %v", err)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatalf("undeclared source-lock batch sent partial writes: %v", got)
	}
	if got := graphLockCaller(t, ctx, tx); got[0] != RequestRole {
		t.Fatalf("refusal changed request role: %q", got)
	}
}

func graphLockCaller(t *testing.T, ctx context.Context, tx pgx.Tx) [6]string {
	t.Helper()
	var got [6]string
	if err := tx.QueryRow(ctx, `select current_user::text,
		current_setting('dispatch.viewer_sees', true), current_setting('dispatch.viewer_person', true),
		current_setting('dispatch.viewer_session', true), current_setting('dispatch.viewer_project', true),
		current_setting('dispatch.viewer_open', true)`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
		t.Fatal(err)
	}
	return got
}
