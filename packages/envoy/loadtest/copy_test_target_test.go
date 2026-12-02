package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeTestCopyTarget is the test target that ONLY tests backed by storetest can build: it lives
// in a _test.go file, takes a *store.Store, and its guard refuses any database whose
// current_database() carries neither storetest's "dispatch_test_" prefix nor that of its
// templates, "dispatch_template_" (a fixture copied once per test binary, storetest.OpenFrom).
// There is no CLI flag or production code path that can construct it.
type storeTestCopyTarget struct {
	database *store.Store
}

func newStoreTestCopyTarget(t testing.TB, database *store.Store) copyTarget {
	t.Helper()
	if database == nil || database.Pool == nil {
		t.Fatal("newStoreTestCopyTarget requires a non-nil storetest.Open database")
	}
	return storeTestCopyTarget{database: database}
}

func (t storeTestCopyTarget) targetKind() string          { return "storetest" }
func (t storeTestCopyTarget) targetDSN() string           { return "" }
func (t storeTestCopyTarget) existingStore() *store.Store { return t.database }

func (t storeTestCopyTarget) guard(ctx context.Context, probe copyTargetProbe) (copyTargetInfo, error) {
	curDB, err := probe.currentDatabase(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	if !strings.HasPrefix(curDB, "dispatch_test_") && !strings.HasPrefix(curDB, "dispatch_template_") {
		return copyTargetInfo{}, fmt.Errorf("refusing storetest target: current_database() %q has neither prefix \"dispatch_test_\" nor \"dispatch_template_\"", curDB)
	}
	pgVer, err := probe.serverVersion(ctx)
	if err != nil {
		return copyTargetInfo{}, err
	}
	return copyTargetInfo{
		Instance:        "storetest",
		Tier:            "storetest",
		PostgresVersion: pgVer,
		DatabaseName:    curDB,
	}, nil
}
