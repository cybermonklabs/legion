//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const schemaProbeRole = "schema-probe"

func schemaProbeEnd(event model.Event) rolesend.End {
	return rolesend.End{
		Role: schemaProbeRole, EventID: event.ID,
		Known: rolesend.Account{Arrival: rolesend.NotDelivered, Why: undeliveredAfterEveryKeep, Own: true},
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestASystemCommentRepeatsItsWholeHolderTransactionUntilNoInstallOvertakesIt(t *testing.T) {
	for _, installs := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d installs", installs), func(t *testing.T) {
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
				if checks <= installs {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, checks)); err != nil {
						t.Errorf("install at the holder commit: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
			attempts := 0
			err := inHolderTransaction(ctx, deps, holder.instance, func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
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
			if rows != 1 || attempt != installs+1 || comments != 1 || events != 1 {
				t.Fatalf("caller rows=%d attempt=%d comments=%d events=%d, want 1, %d, 1, 1", rows, attempt, comments, events, installs+1)
			}
		})
	}
}
