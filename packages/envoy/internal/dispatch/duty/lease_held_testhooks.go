//go:build testhooks

package duty

import (
	"context"
	"fmt"
)

// LeaseHeld tells a test whether any session holds the lease named name.
func LeaseHeld(ctx context.Context, db LeaseReader, name string) (bool, error) {
	var held bool
	if err := db.QueryRow(ctx, `select exists (select from pg_locks l where `+LeaseHeldCondition("l", "$1")+`)`, name).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the lease %s is held: %w", name, err)
	}
	return held, nil
}
