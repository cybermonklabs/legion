package telemetry

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func TestASnapshotStoresEachProjectWhoseVisibilityOrRepositoriesChanged(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	boot := []Visibility{
		{Project: "PB", Visibility: "public", EventID: 7, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 9, Repositories: []string{}},
	}
	stored := Run(t.Context(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock,
		func(context.Context) ([]Visibility, error) { return boot, nil }, clock.Real(), time.Millisecond)
	if stored == nil {
		t.Fatal("Run returned no snapshot, though its first run stored one")
	}
	inserts := func() []string {
		t.Helper()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var rows []string
		for _, statement := range fake.statements {
			if body, ok := strings.CutPrefix(statement, "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"); ok {
				rows = append(rows, body)
			}
		}
		fake.statements = nil
		return rows
	}
	if got := inserts(); len(got) != 1 {
		t.Fatalf("Run inserted the boot snapshot %d times, want once: %q", len(got), got)
	}
	update := func(step string, current []Visibility, want ...string) {
		t.Helper()
		n, err := stored.Update(t.Context(), current)
		if err != nil {
			t.Fatalf("%s: Update: %v", step, err)
		}
		var rows []string
		for _, insert := range inserts() {
			rows = append(rows, strings.Split(strings.TrimSuffix(insert, "\n"), "\n")...)
		}
		if n != len(want) || strings.Join(rows, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: Update stored %d rows %q, want %q", step, n, rows, want)
		}
	}
	update("a read of what the boot stored, with lower event ids", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0},
	})
	update("a private project that names a repository after boot", []Visibility{
		{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":9,"is_snapshot":1,"repositories":["acme/pub"]}`)
	update("a project made private with no event, and a project created after boot", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 0, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PB","visibility":"private","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`,
		`{"project_key":"PN","visibility":"private","event_id":15,"is_snapshot":1,"repositories":["acme/new"]}`)
	update("a newer visibility event that leaves the visibility as stored", []Visibility{
		{Project: "PB", Visibility: "private", EventID: 3, Repositories: []string{"acme/pub"}},
		{Project: "PN", Visibility: "private", EventID: 15, Repositories: []string{"acme/new"}},
		{Project: "PV", Visibility: "private", EventID: 21, Repositories: []string{"acme/pub"}},
	}, `{"project_key":"PV","visibility":"private","event_id":21,"is_snapshot":1,"repositories":["acme/pub"]}`)

	fake.mu.Lock()
	fake.failAt, fake.failures = "INSERT INTO events.project_visibility (", 1
	fake.mu.Unlock()
	refused := []Visibility{{Project: "PB", Visibility: "public", EventID: 3, Repositories: []string{"acme/pub"}}}
	if _, err := stored.Update(t.Context(), refused); err == nil {
		t.Fatal("Update of a change ClickHouse refuses answered no error")
	}
	inserts()
	update("the change ClickHouse refused, read again", refused,
		`{"project_key":"PB","visibility":"public","event_id":7,"is_snapshot":1,"repositories":["acme/pub"]}`)
}
