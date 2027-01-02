package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// GiveEmbeddings is facts.GiveEmbeddings for a test outside the package store.
func GiveEmbeddings(t testing.TB, database *store.Store) {
	t.Helper()
	facts.GiveEmbeddings(t, database.Pool)
}
