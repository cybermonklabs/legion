package upkeep

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Slot struct{ Kind, Owner string }

func ItemSlot(kind, id string) Slot {
	if kind != "issue" {
		id, _, _ = strings.Cut(id, "#")
	}
	return Slot{Kind: kind, Owner: id}
}

type slotWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func LockSlots(ctx context.Context, tx slotWriter, slots ...Slot) error {
	if len(slots) == 0 {
		return nil
	}
	args := make([]string, 2*len(slots))
	kinds, owners := args[:len(slots)], args[len(slots):]
	for i, slot := range slots {
		kinds[i], owners[i] = slot.Kind, slot.Owner
	}
	_, err := tx.Exec(ctx, `select public.search_upkeep_touch_slots(array(
		select public.search_upkeep_slot(kind, owner) from unnest($1::text[], $2::text[]) as k(kind, owner)))`, kinds, owners)
	if err != nil {
		return fmt.Errorf("lock search upkeep slots: %w", err)
	}
	return nil
}

// LockIssues takes the owner lock of each issue in keys that no other transaction holds, without
// waiting, then the search upkeep slots of the issues it took, and returns their keys in order.
// A caller applies only those issues and leaves the others for a later pass: waiting for one
// owner lock while it holds others would queue every write to those issues behind it.
func LockIssues(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.IssueOwner(key)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	held := owners
	taken, slots := make([]string, len(held)), make([]Slot, len(held))
	for i, owner := range held {
		taken[i], slots[i] = owner.Key, ItemSlot("issue", owner.Key)
	}
	slices.Sort(taken)
	return taken, LockSlots(ctx, tx, slots...)
}
