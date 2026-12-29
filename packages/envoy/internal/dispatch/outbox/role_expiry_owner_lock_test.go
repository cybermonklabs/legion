package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type endWindow struct {
	deps            Deps
	event           int64
	issue, document string
}

func (w endWindow) owner() store.Owner {
	if w.document != "" {
		return store.ArtifactOwner(w.document)
	}
	return store.IssueOwner(w.issue)
}

func TestAnUndeliveredEndWaitsForTheOwnerOfItsCommentHoldingNoTransactionID(t *testing.T) {
	alice := model.Actor{Kind: "user", ID: "alice"}
	cannotKeep := func(t *testing.T, rig *roleRig, role string, event int64) Deps {
		owedExpiry(t, rig.database, event, role, 1, 999991, nil)
		return rig.withIssueMessages(t, rig.publisherOn(failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrRefused}))
	}
	for _, row := range []struct {
		name, role string
		ready      func(t *testing.T, rig *roleRig, role string) endWindow
	}{
		{"the notice of the last keep", "end-waits-last-notice", func(t *testing.T, rig *roleRig, role string) endWindow {
			deps := rig.withIssueMessages(t, rig.deps())
			return endWindow{deps: deps, event: keptToTheLastNotice(t, rig, holding(t, deps), role).ID, issue: "T-1"}
		}},
		{"a copy that cannot be kept again", "end-waits-cannot-keep", func(t *testing.T, rig *roleRig, role string) endWindow {
			event := rig.routedEvent(t, "T-1", role, alice).ID
			return endWindow{deps: cannotKeep(t, rig, role, event), event: event, issue: "T-1"}
		}},
		{"a copy of a project document's event that cannot be kept again", "end-waits-document", func(t *testing.T, rig *roleRig, role string) endWindow {
			event, _, document := projectDocumentAnswer(t, rig, role)
			return endWindow{deps: cannotKeep(t, rig, role, event), event: event, document: document}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			window := row.ready(t, rig, row.role)
			window.deps.Store = storetest.SingleConnection(t, rig.database)
			outbox := holding(t, window.deps)
			var pid uint32
			if err := window.deps.Store.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the outbox's backend: %v", err)
			}
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other writer: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			owner := window.owner().LockKey()
			if err := store.LockOwner(ctx, holder, window.owner()); err != nil {
				t.Fatalf("hold the lock of %s: %v", owner, err)
			}

			passed := make(chan bool, 1)
			go func() {
				_, failed := outbox.passKeptExpiries(ctx, unfenced{})
				passed <- failed
			}()
			if failed, early := storetest.WaitForQueuedBehind(t, holder, pid, passed); early {
				t.Fatalf("the pass ended (failed: %t) while this test held the lock of %s", failed, owner)
			}
			holds, err := storetest.HoldsTransactionID(ctx, rig.database, pid)
			if err != nil {
				t.Fatal(err)
			}
			if holds {
				t.Fatalf("the end waits for %s, the owner of its comment, with a transaction id already open", owner)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the lock of %s: %v", owner, err)
			}

			if failed := testwait.Receive(t, "the pass to end once "+owner+" was released", passed); failed {
				t.Fatalf("the pass failed once %s was released", owner)
			}
			if outcome, _ := lastExpiry(t, rig.database, window.event, row.role); outcome != expiryUndelivered {
				t.Fatalf("event %d's last expiry is settled %q, want %s", window.event, outcome, expiryUndelivered)
			}
			if comments := undeliveredComments(t, rig.database); len(comments) != 1 ||
				comments[0].issue != window.issue || comments[0].document != window.document {
				t.Fatalf("the outbox's comments are %+v, want one on %s", comments, owner)
			}
		})
	}
}
