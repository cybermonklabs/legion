package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// ownServerProbe answers for a test's database as a server that holds no database of another test.
type ownServerProbe struct {
	pgCopyProbe
	beside []string
}

func (p ownServerProbe) listDatabases(ctx context.Context) ([]string, error) {
	own, err := p.currentDatabase(ctx)
	return append([]string{"cloudsqladmin", "postgres", "template0", "template1", own}, p.beside...), err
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

// publicProjectsFile is an answer of public-projects.sql that lists keys as public at readAt.
func publicProjectsFile(t testing.TB, readAt time.Time, keys ...string) string {
	t.Helper()
	raw, err := json.Marshal(publicProjects{ReadAt: readAt.UTC(), Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "public-projects.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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

func stderrOf(t *testing.T, run func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	func() {
		stderr := os.Stderr
		os.Stderr = f
		defer func() { os.Stderr = stderr }()
		run()
	}()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	logged, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(logged)
}

func copyWithLog(t *testing.T, database *store.Store, opts copyOptions) (rec *copyRecord, logged string, err error) {
	t.Helper()
	logged = stderrOf(t, func() {
		rec, err = copyDatabase(context.Background(), newStoreTestCopyTarget(t, database), opts)
	})
	return rec, logged, err
}
