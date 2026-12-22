package ratelimit

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The bulk and targeted lanes are two pools, each at the size a process's budget gives its
// Purpose: production's GraphQLLanePoolSize under no budget, and one connection each at the
// smallest budget, so a lane never takes a connection of the other's.
func TestTheLanesAreTwoPoolsAtTheSizesTheBudgetGivesThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	smallest, err := store.NewBudget(store.MinBudget(0, TargetedGraphQLPurpose, BulkGraphQLPurpose), 0, TargetedGraphQLPurpose, BulkGraphQLPurpose)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		budget store.Budget
		want   int32
	}{
		{"no budget", store.Budget{}, GraphQLLanePoolSize},
		{"the smallest budget", smallest, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			lanes := NewGraphQLLanes(database.Pool, row.budget)
			t.Cleanup(lanes.Close)
			targeted, err := lanes.pools[graphQLTargetedLane].Open()
			if err != nil {
				t.Fatal(err)
			}
			bulk, err := lanes.pools[graphQLBulkLane].Open()
			if err != nil {
				t.Fatal(err)
			}
			if bulk == targeted {
				t.Fatal("bulk and targeted GraphQL reads share one connection pool")
			}
			for name, size := range map[string]int32{"targeted": targeted.Config().MaxConns, "bulk": bulk.Config().MaxConns} {
				if size != row.want {
					t.Errorf("the %s lane's pool holds at most %d connections, want %d", name, size, row.want)
				}
			}
		})
	}
}

// From the moment Close begins, a slot of either lane is refused, also while the close of the
// targeted lane's pool waits for a slot that holds one of its connections: the bulk lane takes no
// new slot that the close would then wait for.
func TestASlotAskedForWhileTheLanesCloseIsRefused(t *testing.T) {
	t.Parallel()
	lanes := NewGraphQLLanes(storetest.Open(t).Pool, store.Budget{})
	ctx := testwait.Context(t)
	release, err := lanes.TakeGraphQLSlot(ctx, 7, false)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		lanes.Close()
		close(closed)
	}()
	// A slot asked for as the close begins can open its lane's pool just before and meet the pool's
	// close at its acquire, which refuses it with an error of the pool's own; the next slot is
	// refused at the open (store.ErrPoolClosed).
	var last error
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the last bulk slot asked for answered %v", last)
		}
	})
	testwait.Eventually(t, "a bulk slot refused with store.ErrPoolClosed while the targeted lane's close waits", func() bool {
		bulk, err := lanes.TakeGraphQLSlot(ctx, 8, true)
		if err == nil {
			bulk()
		}
		last = err
		return errors.Is(err, store.ErrPoolClosed)
	})
	select {
	case <-closed:
		t.Fatal("the lanes' close returned while the targeted slot still held its connection")
	default:
	}
	release()
	testwait.Receive(t, "the lanes' close once the targeted slot is released", closed)
}
