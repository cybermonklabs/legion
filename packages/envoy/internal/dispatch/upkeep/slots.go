package upkeep

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Slot is the source of an embedding item. An issue uses its key; a window uses the
// part of its id before '#', shared by every window of the same owner.
type Slot struct{ Kind, Owner string }

// ItemSlot returns the slot shared by an item's vector, queue row and text writers.
func ItemSlot(kind, id string) Slot {
	if kind != "issue" {
		id, _, _ = strings.Cut(id, "#")
	}
	return Slot{Kind: kind, Owner: id}
}

type slotWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// LockSlots touches each distinct slot in slot order. Call it after the owner locks
// and before reading or writing the vectors or queue; it holds the slots to commit.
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

// LockIssues takes the owner lock of each issue of keys (store.LockOwners), then its slot
// (LockSlots), in that order, as every writer of an issue's vectors and queue row does. It takes
// nothing for no keys.
func LockIssues(ctx context.Context, tx pgx.Tx, keys []string) error {
	owners, slots := make([]store.Owner, len(keys)), make([]Slot, len(keys))
	for i, key := range keys {
		owners[i], slots[i] = store.IssueOwner(key), ItemSlot("issue", key)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	return LockSlots(ctx, tx, slots...)
}
