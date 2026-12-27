package outbox

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestThePruneKeepsARolesListWhileACopyIsOwed(t *testing.T) {
	t.Parallel()
	rig := newCompatibleRig(t, nil, nil)
	ctx := testwait.Context(t)
	comment := rig.mention(t, "A comment for the issue.", nil)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := store.LoadOrStoreRoleCommentSends(ctx, tx, created, "reviewer", nil); err != nil {
			return err
		}
		return store.RecordKeptDeliveryCopyExpiry(ctx, tx, store.KeptDeliveryExpiry{
			EnvelopeID: "kept-1", Role: "reviewer", PostKind: "comment", PostID: comment,
		}, 1, false)
	}); err != nil {
		t.Fatalf("seed the role's list and a copy's end: %v", err)
	}
	laterExec(t, rig.database, "the 74 hours since", `
		with ended as (update kept_delivery_copy_expiries set recorded_at = recorded_at - interval '74 hours')
		update outbox_role_comment_sends set created_at = created_at - interval '74 hours'
	`)
	left := func() string {
		if _, err := pruneDeliveryRecords(ctx, rig.database, rig.box.instance); err != nil {
			t.Fatalf("prune the delivery records: %v", err)
		}
		return laterString(t, rig.database, "the records left", `
			select concat_ws('/', (select count(*) from outbox_role_comment_sends), (select count(*) from kept_delivery_copy_expiries))
		`)
	}
	if got := left(); got != "1/0" {
		t.Errorf("with the event unpublished the prune left %s, want the role's list and no ended copy, 1/0", got)
	}
	laterExec(t, rig.database, "the event, published", `update events set published_at = now() where id = $1`, created)
	if got := left(); got != "0/0" {
		t.Errorf("with the event published the prune left %s, want neither, 0/0", got)
	}
}
