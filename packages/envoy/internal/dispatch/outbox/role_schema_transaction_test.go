package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestASystemCommentSchemaRetryRepeatsItsWholeHolderTransaction(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newRoleRig(t)
	rig.routedEvent(t, "T-1", "schema-probe", model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	holder := holding(t, deps)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `create table schema_holder_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	checks := 0
	docs.OnTransactionSchemaCheckForTest(func() {
		checks++
		if checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install at the holder commit: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	attempts := 0
	issue := "T-1"
	err := inHolderTransaction(ctx, deps, holder.instance, func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		attempts++
		if _, err := tx.Exec(ctx, `insert into schema_holder_probe values ($1)`, attempts); err != nil {
			return holderWrite{}, err
		}
		commit, err := deps.QueueSystemComment(ctx, tx, model.Actor{Kind: "system", ID: "schema-probe"}, model.SystemComment{IssueKey: &issue, Body: "A system comment and the caller's preceding write commit together."})
		return holderWrite{commitComment: commit}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows, attempt, comments, events int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from schema_holder_probe), (select min(attempt) from schema_holder_probe),
		(select count(*) from comments where author ->> 'id' = 'schema-probe'),
		(select count(*) from events where actor ->> 'id' = 'schema-probe')`).Scan(&rows, &attempt, &comments, &events); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempt != 2 || comments != 1 || events != 1 {
		t.Fatalf("caller rows=%d attempt=%d comments=%d events=%d, want 1, 2, 1, 1", rows, attempt, comments, events)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoSchemaMovesLeaveTheSystemCommentAndHolderWritesUncommitted(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newRoleRig(t)
	rig.routedEvent(t, "T-1", "schema-probe", model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	holder := holding(t, deps)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `create table schema_holder_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	checks := 0
	docs.OnTransactionSchemaCheckForTest(func() {
		checks++
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, checks)); err != nil {
			t.Errorf("install at the holder commit: %v", err)
		}
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	issue := "T-1"
	err := inHolderTransaction(ctx, deps, holder.instance, func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if _, err := tx.Exec(ctx, `insert into schema_holder_probe values (1)`); err != nil {
			return holderWrite{}, err
		}
		commit, err := deps.QueueSystemComment(ctx, tx, model.Actor{Kind: "system", ID: "schema-probe"}, model.SystemComment{IssueKey: &issue, Body: "The caller's row must not outlive the refused comment."})
		return holderWrite{commitComment: commit}, err
	})
	if !errors.Is(err, docs.ErrSchemaChangedDuringWrite) {
		t.Fatalf("holder refusal=%v, want retryable schema refusal", err)
	}
	var rows, comments, events int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from schema_holder_probe),
		(select count(*) from comments where author ->> 'id' = 'schema-probe'),
		(select count(*) from events where actor ->> 'id' = 'schema-probe')`).Scan(&rows, &comments, &events); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || comments != 0 || events != 0 {
		t.Fatalf("caller rows=%d comments=%d events=%d, want none", rows, comments, events)
	}
}
