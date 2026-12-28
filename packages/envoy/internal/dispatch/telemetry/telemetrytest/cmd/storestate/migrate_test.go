package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// The fake server keeps the rows each migration records and answers the read of
// events.legion_schema_versions with them, so a mode that prints versions it did not apply, or
// applies none, fails; a second run finds them all recorded and prints none.
func TestMigrateAppliesAndPrintsEachMigrationTheStoreLacks(t *testing.T) {
	t.Parallel()
	login := telemetry.Login{User: "legion_schema", Password: "schema"}
	var mu sync.Mutex
	var recorded []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-ClickHouse-User") != login.User || r.Header.Get("X-ClickHouse-Key") != login.Password {
			w.Header().Set("X-ClickHouse-Exception-Code", "516")
			http.Error(w, "authentication failed", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		statement := string(body)
		switch {
		case strings.HasPrefix(statement, "INSERT INTO events.legion_schema_versions "):
			_, row, _ := strings.Cut(statement, "\n")
			recorded = append(recorded, row)
		case strings.HasPrefix(statement, "SELECT ") && strings.Contains(statement, " FROM events.legion_schema_versions "):
			_, _ = io.WriteString(w, strings.Join(recorded, "\n"))
		}
	}))
	t.Cleanup(server.Close)

	var first bytes.Buffer
	if err := migrateStore(t.Context(), &first, server.URL, login); err != nil {
		t.Fatalf("migrate an empty store: %v", err)
	}
	var applied []int
	if err := json.Unmarshal(first.Bytes(), &applied); err != nil {
		t.Fatalf("the first run printed %q, not a JSON array: %v", first.String(), err)
	}
	if len(applied) == 0 {
		t.Fatalf("the first run printed %q: no migration applied to an empty store", first.String())
	}
	mu.Lock()
	var stored []int
	for _, row := range recorded {
		var version struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal([]byte(row), &version); err != nil {
			t.Fatalf("recorded row %q: %v", row, err)
		}
		stored = append(stored, version.Version)
	}
	mu.Unlock()
	if !slices.Equal(applied, stored) {
		t.Fatalf("the first run printed %v, but the store records %v", applied, stored)
	}

	var second bytes.Buffer
	if err := migrateStore(t.Context(), &second, server.URL, login); err != nil {
		t.Fatalf("migrate a migrated store: %v", err)
	}
	if second.String() != "[]\n" {
		t.Fatalf("the second run printed %q, want [] since the store records every migration", second.String())
	}

	if err := migrateStore(t.Context(), io.Discard, server.URL, telemetry.Login{User: login.User, Password: "wrong"}); !telemetry.IsCode(err, 516) {
		t.Fatalf("migrate with a wrong password: %v, want ClickHouse's refusal 516", err)
	}
}
