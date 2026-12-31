//go:build testhooks

package store

import (
	"context"
	"net/url"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestTheTestHooksListenerNamesItsConnection(t *testing.T) {
	dsn, err := url.Parse(testDatabaseURL(t))
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	t.Setenv("PGAPPNAME", "")
	identity := uuid.New()
	for _, row := range []struct {
		name, base string
		identity   uuid.UUID
		want       string
	}{
		{"bare", "", uuid.Nil, "dispatch-test-hooks"},
		{"prefixed", "x", uuid.Nil, "x/dispatch-test-hooks"},
		{"of a named process", "x", identity, "x/dispatch-test-hooks " + identity.String()},
	} {
		t.Run(row.name, func(t *testing.T) {
			q := dsn.Query()
			q.Del("application_name")
			if row.base != "" {
				q.Set("application_name", row.base)
			}
			configured := *dsn
			configured.RawQuery = q.Encode()
			conn, err := openRolePoolStore(t, configured.String(), WithIdentity(row.identity)).Pool.TestHooksListener(t.Context())
			if err != nil {
				t.Fatalf("TestHooksListener: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			checkSessionApplicationName(t, row.want, conn.QueryRow)
		})
	}
}

func TestConnectionsForAllIsConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	if got := ConnectionsFor(roles.All, DefaultPoolSizes(roles.All)); got != ConnectionsPerProcess {
		t.Errorf("all roles need %d connections, but ConnectionsPerProcess is %d", got, ConnectionsPerProcess)
	}
	if got := LeaseCallersFor(roles.All); got != LeasePoolSize {
		t.Errorf("all roles declare %d lease callers, but LeasePoolSize is %d", got, LeasePoolSize)
	}
	if got := (PoolSizes{}).effective(roles.All).limits(); got != productionPoolSizes {
		t.Errorf("all roles open their pools at %+v by default, but a test budget scales from %+v", got, productionPoolSizes)
	}
}

func TestATestBudgetHoldsEachPoolOfARoleSetToTheLesserSize(t *testing.T) {
	t.Parallel()
	scaled, err := ScaledPoolSizes(MinBudget() + 10)
	if err != nil {
		t.Fatal(err)
	}
	ceiling := scaled.fields()
	for _, tc := range []struct {
		set   roles.Set
		sizes PoolSizes
	}{
		{roles.All, PoolSizes{}},
		{roles.Of(roles.Rooms), PoolSizes{}},
		{roles.Of(roles.Worker), PoolSizes{Shared: new(10), Leases: new(40)}},
		{roles.Of(roles.API), PoolSizes{Rooms: new(1)}},
	} {
		t.Run(tc.set.String(), func(t *testing.T) {
			full := tc.sizes.effective(tc.set)
			held := full.within(scaled)
			limits := held.limits()
			got := limits.fields()
			for i, kind := range limitKinds {
				want := min(full[kind], int(*ceiling[i]))
				if held[kind] != want || int(*got[i]) != want {
					t.Errorf("%s: held at %d (Sizes %d), want the lesser of %d and the budget's %d",
						poolTable[kind].Name, held[kind], *got[i], full[kind], *ceiling[i])
				}
			}
			for kind := range poolKindCount {
				if !slices.Contains(limitKinds[:], kind) && held[kind] != full[kind] {
					t.Errorf("%s: a budget changed a fixed row from %d to %d", poolTable[kind].Name, full[kind], held[kind])
				}
			}
		})
	}
}
