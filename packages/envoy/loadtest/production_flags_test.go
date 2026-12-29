package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testInstanceAnswer is the form of the Admin API's answer for one instance, with made-up names.
const testInstanceAnswer = `{
  "kind": "sql#instance", "name": "example-production", "project": "example-project", "state": "RUNNABLE", "backendType": "SECOND_GEN",
  "connectionName": "example-project:us-west1:example-production", "databaseVersion": "POSTGRES_18", "databaseInstalledVersion": "POSTGRES_18_1",
  "settings": {"kind": "sql#settings", "tier": "db-custom-32-212992", "edition": "ENTERPRISE", "availabilityType": "REGIONAL", "dataDiskSizeGb": "864",
    "databaseFlags": [{"name": "max_wal_size", "value": "8192"}, {"name": "cloudsql.iam_authentication", "value": "on"}, {"name": "wal_compression", "value": "lz4"}],
    "insightsConfig": {"queryInsightsEnabled": true}, "settingsVersion": "41"}}`

func productionFlagsRun(t *testing.T, status int, answer string) (productionFlags, string, error) {
	t.Helper()
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	out := filepath.Join(t.TempDir(), productionFlagsFile)
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	err := productionFlagsCommand(context.Background(), []string{"-project", "example-project", "-instance", "example-production", "-out", out, "-api", srv.URL + "/v1"},
		cloudsqlTestTokens, func() time.Time { return at })
	if want := "GET /v1/projects/example-project/instances/example-production Bearer " + cloudsqlTestToken; asked != want {
		t.Errorf("production-flags asked %q, want %q", asked, want)
	}
	b, readErr := os.ReadFile(out)
	if err != nil {
		if !errors.Is(readErr, fs.ErrNotExist) {
			t.Errorf("a failed production-flags left %s: %s (%v)", out, b, readErr)
		}
		return productionFlags{}, "", err
	}
	var got productionFlags
	if readErr == nil {
		readErr = json.Unmarshal(b, &got)
	}
	if readErr != nil {
		t.Fatalf("production-flags wrote no reading: %v", readErr)
	}
	if !got.ReadAt.Equal(at) {
		t.Errorf("the reading's time is %v, want %v", got.ReadAt, at)
	}
	return got, string(b), nil
}

func TestProductionFlagsWritesTheInstancesFlagsAndMachine(t *testing.T) {
	t.Parallel()
	got, file, err := productionFlagsRun(t, http.StatusOK, testInstanceAnswer)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"max_wal_size": "8192", "cloudsql.iam_authentication": "on", "wal_compression": "lz4"}
	if got.Instance != "example-production" || got.Tier != "db-custom-32-212992" || got.Edition != "ENTERPRISE" || got.DatabaseVersion != "POSTGRES_18" || !maps.Equal(got.Flags, want) {
		t.Errorf("production-flags wrote %+v, want example-production's tier, edition, version and flags %v", got, want)
	}
	for _, key := range []string{`"instance"`, `"read_at"`, `"tier"`, `"edition"`, `"database_version"`, `"flags"`} {
		if !strings.Contains(file, key) {
			t.Errorf("the file holds no %s, which cluster.sh and the records read: %s", key, file)
		}
	}
}

func TestProductionFlagsRefusesAnAnswerWithNoFlags(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status       int
		answer, want string
	}{
		"refused":          {http.StatusForbidden, `{"error": {"code": 403, "message": "example-caller may not get the instance"}}`, "example-caller may not get the instance"},
		"no JSON":          {http.StatusOK, "<html>", "example-production"},
		"another instance": {http.StatusOK, strings.ReplaceAll(testInstanceAnswer, `"name": "example-production"`, `"name": "example-replica"`), "example-replica"},
		"an empty list":    {http.StatusOK, `{"name": "example-production", "settings": {"tier": "db-custom-32-212992", "databaseFlags": []}}`, "example-production"},
		"no list":          {http.StatusOK, `{"name": "example-production", "settings": {"tier": "db-custom-32-212992"}}`, "example-production"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _, err := productionFlagsRun(t, c.status, c.answer); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("production-flags took it as %+v with %v, want an error that holds %q", got, err, c.want)
			}
		})
	}
}
