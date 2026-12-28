//go:build !testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func withTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

func WithTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

func WithBuildDeadline(database *store.Store) *store.Store { return database }
