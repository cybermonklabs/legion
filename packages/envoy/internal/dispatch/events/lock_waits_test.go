package events

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// An append of an owned event in a transaction that took no lock of that owner before it waits
// for the owner's lock past the role's default statement_timeout: the append's own owner lock
// (lockEventOwner, store.QueueLockOwner) is then that transaction's first wait for the lock, and
// another writer of the owner holds it to its commit. Request writers append so: a project's spec
// and architecture sources (api/checks/spec_source.go putSpecSourceFrom and deleteSpecSource,
// api/checks/architecture_source.go), a decision's keep on its issue (api/issues/decisions.go
// WriteDecisionKeep), and the architecture importer's synced and failed events
// (architecture/importer.go) (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestAnOwnedEventsAppendWaitsForItsOwnersLockPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PP', 'Project', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PP-1', 'PP', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
	broker := NewBroker()
	holdOwner := func(owner store.Owner) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, owner) }
	}
	appendEvent := func(e model.Event) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := broker.Append(ctx, tx, e)
			return err
		}
	}
	appendRun := func(e model.Event) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				appends := broker.OwnerAppends(batch)
				for range 2 {
					if err := appends.Queue(e, func(model.Event) {}); err != nil {
						return err
					}
				}
				return nil
			})
		}
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{
			Name: "an issue's event (decision.kept)",
			Hold: holdOwner(store.IssueOwner("PP-1")),
			Wait: appendEvent(model.Event{IssueKey: new("PP-1"), Type: "decision.kept", Actor: actor, Payload: model.DecisionKeptEventPayload{}}),
		},
		{
			Name: "a project's event (settings.spec_source.updated)",
			Hold: holdOwner(store.ProjectOwner("PP")),
			Wait: appendEvent(model.Event{ProjectKey: new("PP"), Type: "settings.spec_source.updated", Actor: actor, Payload: model.SpecSourceEventPayload{}}),
		},
		{
			Name: "an issue's event run",
			Hold: holdOwner(store.IssueOwner("PP-1")),
			Wait: appendRun(model.Event{IssueKey: new("PP-1"), Type: "comment.anchor_refreshed", Actor: actor, Payload: model.CommentEventPayload{}}),
		},
		{
			Name: "a project's event run",
			Hold: holdOwner(store.ProjectOwner("PP")),
			Wait: appendRun(model.Event{ProjectKey: new("PP"), Type: "settings.spec_source.updated", Actor: actor, Payload: model.SpecSourceEventPayload{}}),
		},
	})
}
