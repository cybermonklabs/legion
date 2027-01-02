package conversationnodes

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// FindNode finds the node that op, a state or a pointers op, names for the caller of the write, or
// refuses op where there is none for it.
type FindNode func(ctx context.Context, tx pgx.Tx, op NodeOperation) (FoundNode, error)

// FoundNode is the node of a state or a pointers op: its key in the store, its address, and the
// write of the op, which goes through write at the time at and refuses what the node does not take.
type FoundNode struct {
	Kind, ID, Address string
	Write             func(ctx context.Context, write graphstore.WriteFunc, at time.Time) error
}

// NamesAnyKind reports whether op writes the node that a FindNode finds, whatever its kind, rather
// than a requirement, a check, a supersession or the place of a post.
func (op NodeOperation) NamesAnyKind() bool { return op.Op == OpState || op.Op == OpPointers }

func refuseForeignMembers(op NodeOperation) error {
	ofNode := op.Of != "" || op.Text != "" || op.Under != "" || op.After != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil
	ofPointer := op.Action != "" || op.To != "" || op.From != nil
	switch {
	case op.Op == OpState && (ofNode || ofPointer || op.Kind != ""):
		return refuse(apicode.NodeOperationInput, "state takes node, state and revision alone")
	case op.Op == OpPointers && (ofNode || op.State != ""):
		return refuse(apicode.NodeOperationInput, "pointers takes node, kind, action, to, from and revision alone")
	case !op.NamesAnyKind() && (ofPointer || op.State != ""):
		return refuse(apicode.NodeOperationInput, "only state takes state, and only pointers takes action, to and from")
	}
	return nil
}

func (b *batch) writeFound(ctx context.Context, op NodeOperation) (nodeKey, error) {
	found, err := b.find(ctx, b.tx, op)
	if err != nil {
		return nodeKey{}, err
	}
	key := nodeKey{kind: found.Kind, id: found.ID}
	b.addresses[key] = found.Address
	if op.Revision != "" {
		if err := store.ExecLockWait(ctx, b.tx, graphstore.NodeRowLockSQL, key.kind, key.id); err != nil {
			return key, fmt.Errorf("lock the %s %s: %w", key.kind, key.id, err)
		}
	}
	op.Node = found.Address
	if err := b.refuseOldRevision(ctx, op, key); err != nil {
		return key, err
	}
	return key, found.Write(ctx, b.write, b.at)
}
