//go:build testhooks

package outbox

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const schemaProbeRole = "schema-probe"

func schemaProbeEnd(event model.Event) rolesend.End {
	return rolesend.End{
		Role: schemaProbeRole, EventID: event.ID,
		Known: rolesend.Account{Arrival: rolesend.NotDelivered, Why: undeliveredAfterEveryKeep, Own: true},
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASystemCommentSchemaRetryRepeatsItsWholeHolderTransaction(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newRoleRig(t)
	event := rig.routedEvent(t, "T-1", schemaProbeRole, model.Actor{Kind: "user", ID: "alice"})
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
	err := inHolderTransaction(ctx, deps, holder.instance, roleCopySubject(event.ID, schemaProbeRole), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		attempts++
		if _, err := tx.Exec(ctx, `insert into schema_holder_probe values ($1)`, attempts); err != nil {
			return holderWrite{}, err
		}
		commit, err := deps.Undelivered.Queue(ctx, tx, schemaProbeEnd(event))
		return holderWrite{commitComment: commit}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows, attempt, comments, events int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from schema_holder_probe), (select min(attempt) from schema_holder_probe),
		(select count(*) from comments where author ->> 'kind' = $1 and author ->> 'id' = $2),
		(select count(*) from events where type = 'comment.created' and actor ->> 'kind' = $1 and actor ->> 'id' = $2)`,
		graphWriter.Kind, graphWriter.ID).Scan(&rows, &attempt, &comments, &events); err != nil {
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
	event := rig.routedEvent(t, "T-1", schemaProbeRole, model.Actor{Kind: "user", ID: "alice"})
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
	err := inHolderTransaction(ctx, deps, holder.instance, roleCopySubject(event.ID, schemaProbeRole), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if _, err := tx.Exec(ctx, `insert into schema_holder_probe values (1)`); err != nil {
			return holderWrite{}, err
		}
		commit, err := deps.Undelivered.Queue(ctx, tx, schemaProbeEnd(event))
		return holderWrite{commitComment: commit}, err
	})
	if !errors.Is(err, docs.ErrSchemaChangedDuringWrite) {
		t.Fatalf("holder refusal=%v, want retryable schema refusal", err)
	}
	var rows, comments, events int
	if err := rig.database.Pool.QueryRow(ctx, `select
		(select count(*) from schema_holder_probe),
		(select count(*) from comments where author ->> 'kind' = $1 and author ->> 'id' = $2),
		(select count(*) from events where type = 'comment.created' and actor ->> 'kind' = $1 and actor ->> 'id' = $2)`,
		graphWriter.Kind, graphWriter.ID).Scan(&rows, &comments, &events); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || comments != 0 || events != 0 {
		t.Fatalf("caller rows=%d comments=%d events=%d, want none", rows, comments, events)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAHolderWriteWithoutACommentRunsOnceWhenASchemaInstallFollowsItsCommit(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newRoleRig(t)
	deps := rig.withIssueMessages(t, rig.deps())
	afterCommit := new(storetest.AfterCommit)
	deps.Store = storetest.Reopened(t, rig.database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = afterCommit })
	holder := holding(t, deps)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `create table schema_holder_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	served := pmdoc.ServedSchema()
	afterCommit.Arm(func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Errorf("install after the holder commit: %v", err)
		}
	})
	attempts := 0
	err := inHolderTransaction(ctx, deps, holder.instance, "a write without a comment", func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		attempts++
		_, err := tx.Exec(ctx, `insert into schema_holder_probe values ($1)`, attempts)
		return holderWrite{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if pmdoc.ServedSchema() == served {
		t.Fatal("no schema was installed after the commit")
	}
	var rows int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from schema_holder_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || rows != 1 {
		t.Fatalf("attempts=%d rows=%d, want one of each", attempts, rows)
	}
}
