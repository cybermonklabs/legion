package store

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles/rolestest"
)

// reserveLeaseCallers reserves count callers of the lease pool, each under a name of its own, and
// returns the names it reserved.
func reserveLeaseCallers(t *testing.T, callers *LeaseCallers, count int) []string {
	t.Helper()
	names := make([]string, 0, count)
	for i := range count {
		name := "caller " + strconv.Itoa(i)
		if _, err := callers.For(name); err != nil {
			t.Fatalf("reserve %s: %v", name, err)
		}
		names = append(names, name)
	}
	return names
}

// A default all-role lease pool has one connection for each declared caller.
func TestTheLeasePoolIsCompleteOnlyAtOneCallerPerConnection(t *testing.T) {
	t.Parallel()
	declared := make([]string, LeasePoolSize)
	for i := range declared {
		declared[i] = "caller " + strconv.Itoa(i)
	}
	for _, count := range []int{LeasePoolSize - 1, LeasePoolSize, LeasePoolSize + 1} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			callers := NewLeaseCallers(roles.All)
			names := reserveLeaseCallers(t, callers, count)
			err := callers.Complete(declared)
			if (err == nil) != (count == len(declared)) {
				t.Fatalf("Complete with %d reservations and %d declared: %v", count, len(declared), err)
			}
			if err != nil {
				checkLeaseRefusal(t, err, roles.All, names, declared)
			}
		})
	}
}

func TestCompleteRefusesReservationsThatDifferFromTheDeclaredCallers(t *testing.T) {
	t.Parallel()
	set := rolestest.Of(roles.API, roles.Rooms)
	for _, tc := range []struct {
		name               string
		reserved, declared []string
		missing, extra     []string
	}{
		{name: "reordered", reserved: []string{"renewal", "hold"}, declared: []string{"hold", "renewal"}},
		{name: "duplicate declaration", reserved: []string{"hold"}, declared: []string{"hold", "hold"}},
		{name: "missing", reserved: []string{"hold"}, declared: []string{"hold", "renewal"}, missing: []string{"renewal"}},
		{name: "extra", reserved: []string{"hold", "cleanup"}, declared: []string{"hold"}, extra: []string{"cleanup"}},
		{name: "substitution", reserved: []string{"hold", "cleanup"}, declared: []string{"hold", "renewal"}, missing: []string{"renewal"}, extra: []string{"cleanup"}},
		{name: "empty"},
		{name: "nothing declared", reserved: []string{"cleanup"}, extra: []string{"cleanup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callers := NewLeaseCallers(set)
			if len(tc.reserved) != 0 {
				if _, err := callers.ForAll(tc.reserved...); err != nil {
					t.Fatalf("reserve %q: %v", tc.reserved, err)
				}
			}
			err := callers.Complete(tc.declared)
			if len(tc.missing)+len(tc.extra) == 0 {
				if err != nil {
					t.Errorf("Complete refused matching sets: %v", err)
				}
				return
			}
			checkLeaseRefusal(t, err, set, tc.reserved, tc.declared,
				fmt.Sprintf("missing: %q", tc.missing), fmt.Sprintf("undeclared: %q", tc.extra))
		})
	}
}

func checkLeaseRefusal(t *testing.T, err error, set roles.Set, reserved, declared []string, parts ...string) {
	t.Helper()
	parts = append(parts, fmt.Sprintf("roles %s", set),
		fmt.Sprintf("%d reserved, %d declared", len(reserved), len(declared)), fmt.Sprintf("reserved: %q", reserved))
	if err == nil {
		t.Fatalf("Complete accepted %q with declared callers %q", reserved, declared)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("refusal %q does not contain %q", err, part)
		}
	}
}

// Two callers cannot share one connection, so a name already reserved is refused: a second
// reservation under one name would count two callers as one.
func TestTheLeasePoolRefusesACallerNameTwice(t *testing.T) {
	t.Parallel()
	callers := NewLeaseCallers(roles.All)
	if _, err := callers.For("document compaction"); err != nil {
		t.Fatalf("reserve the first caller: %v", err)
	}
	if _, err := callers.For("document compaction"); err == nil {
		t.Error("the lease pool reserved one name twice")
	} else if !strings.Contains(err.Error(), "document compaction") {
		t.Errorf("the refusal %q does not name the caller reserved twice", err)
	}
}

// Every call returns the one registry the pool keeps, so a caller that asks for the lease pool
// where it is wired is counted beside every other caller's reservation.
func TestTheLeasePoolKeepsOneRegistryPerPool(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	if _, err := first.For("the first caller"); err != nil {
		t.Fatalf("reserve a caller: %v", err)
	}
	second, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool again: %v", err)
	}
	if first != second {
		t.Fatal("Leases returned a different registry")
	}
	if got := second.Reserved(); len(got) != 1 || got[0] != "the first caller" {
		t.Errorf("the second registry holds %q, want the reservation the first took", got)
	}
}
