//go:build !testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func withTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

func withBuildDeadline(database *store.Store) *store.Store { return database }
