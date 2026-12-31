//go:build !testhooks

package storetest

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const withoutOwableIndexes = false

func dropOwableIndexes(context.Context, *store.Store) error { return nil }

func checkNoOwableIndexStands(context.Context, *store.Store) error { return nil }
