package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

// requireValidConstraint fails where the copy could have set the named check aside: it does so with
// one that is not valid, and a test's check that is set aside tests nothing.
func requireValidConstraint(t *testing.T, ctx context.Context, pool *store.Pool, name string) {
	t.Helper()
	var valid bool
	if err := pool.QueryRow(ctx, `select convalidated from pg_constraint where conname = $1`, name).Scan(&valid); err != nil || !valid {
		t.Errorf("the check %s is valid: %t, %v", name, valid, err)
	}
}

func copyProtocolRead(t *testing.T, handler http.Handler, path, person string, out any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Dispatch-User", person)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET %s -> %d: %s", path, answer.Code, answer.Body.String())
	}
	if err := json.Unmarshal(answer.Body.Bytes(), out); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
}
