//go:build !testhooks

package storetest

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

var withoutOwableIndexes = testdb.RefuseHookSetting("DISPATCH_TEST_WITHOUT_OWABLE_INDEXES")

func dropOwableIndexes(context.Context, *store.Store) error { return nil }

func checkNoOwableIndexStands(context.Context, *store.Store) error { return nil }
