package store

import (
	"context"
	"strings"
	"testing"
)

func TestSessionLockRefusesWrongFamilyBeforeCreatingSlotsOrConnections(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"", "pool-metrics", "going_plan_writes", "going_plan_writes:",
		" going_plan_writes:run", "Going_plan_writes:run", "going_plan_writesx:run", "other:going_plan_writes:run",
	} {
		t.Run(key, func(t *testing.T) {
			var pool Pool
			called := false
			err := pool.WithSessionLock(context.Background(), key, func(context.Context) error {
				called = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "going_plan_writes:<run>") {
				t.Fatalf("key %q returned %v, want the declared-family refusal", key, err)
			}
			if called {
				t.Fatal("the refused key ran its callback")
			}
			if pool.sessionLockSlots != nil || pool.sessionLocks != nil {
				t.Fatal("the refused key created a waiter slot or a connection pool")
			}
		})
	}
}
