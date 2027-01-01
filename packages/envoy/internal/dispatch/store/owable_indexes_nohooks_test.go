//go:build !testhooks

package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

var withoutOwableIndexes = testdb.RefuseHookSetting("DISPATCH_TEST_WITHOUT_OWABLE_INDEXES")

func dropOwableIndexesOfTemplate(*testing.T, *Store) {}

func checkNoOwableIndexStands(context.Context, *Store) error { return nil }
