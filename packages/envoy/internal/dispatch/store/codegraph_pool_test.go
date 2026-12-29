package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestCodegraphSchedulerOpensItsOwnDatabasePool(t *testing.T) {
	t.Parallel()

	role := roles.Of(roles.CodegraphBases)
	callers := NewLeaseCallers(role)
	lease, err := callers.For("scheduler")
	if err != nil {
		t.Fatal(err)
	}
	if err := callers.Complete([]string{"scheduler"}); err != nil {
		t.Fatal(err)
	}
	database := openRolePoolStore(t, testDatabaseURL(t), WithRoles(role), WithLeaseCallers(callers))

	var application string
	if err := database.Pool.QueryRow(t.Context(), "select current_setting('application_name')").Scan(&application); err != nil {
		t.Fatal(err)
	}
	if application != "dispatch-codegraph-bases" {
		t.Fatalf("scheduler statement ran as %q", application)
	}
	held, err := lease.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	if _, err := database.Pool.Rooms(); err == nil {
		t.Fatal("scheduler opened the document rooms pool")
	}
	if _, err := database.Pool.RegistryConfig(); err == nil {
		t.Fatal("scheduler opened the registry pool")
	}
}
