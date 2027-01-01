//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// A person creates an issue through Dispatch's routes on a database whose default isolation is
// repeatable read, and the issue is committed: the issue-resolved projection's trigger refuses a
// fixed snapshot (SQLSTATE 55000), and every connection Dispatch opens runs at read committed.
func TestAnIssueCreateOnARepeatableReadDatabaseCommits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := storetest.Open(t)
	url := base.Pool.Config().ConnString()
	if err := storetest.RunScript(ctx, base.Pool, `do $$ begin
		execute format('alter database %I set default_transaction_isolation = %L', current_database(), 'repeatable read');
	end $$`); err != nil {
		t.Fatalf("make repeatable read the database's default: %v", err)
	}
	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	var isolation string
	if err := plain.QueryRow(ctx, "show transaction_isolation").Scan(&isolation); err != nil || isolation != "repeatable read" {
		t.Fatalf("control: a plain connection runs at %q (%v), want repeatable read: else this test reads another default", isolation, err)
	}

	database, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open Dispatch's store on the repeatable-read database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "RR", "name": "Repeatable read",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "RR", "title": "An issue on a repeatable-read database",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	var committed int
	if err := plain.QueryRow(ctx, "select count(*) from issues where key = 'RR-1'").Scan(&committed); err != nil || committed != 1 {
		t.Errorf("another connection finds %d issues RR-1 (%v), want the one committed", committed, err)
	}
}
