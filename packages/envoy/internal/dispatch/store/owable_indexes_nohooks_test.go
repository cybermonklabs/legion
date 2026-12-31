//go:build !testhooks

package store

import (
	"context"
	"testing"
)

const withoutOwableIndexes = false

func dropOwableIndexesOfTemplate(*testing.T, *Store) {}

func checkNoOwableIndexStands(context.Context, *Store) error { return nil }
