package store

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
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

func TestTheLeasePoolIsCompleteOnlyAtTheCallersItsRolesCount(t *testing.T) {
	t.Parallel()
	for _, set := range []roles.Set{roles.All, roles.Of(roles.Worker), roles.Of(roles.API, roles.Rooms)} {
		counted := LeaseCallersFor(set)
		for _, reserved := range []int{counted - 1, counted, counted + 1} {
			if reserved < 0 {
				continue
			}
			t.Run(fmt.Sprintf("%s/%d", set, reserved), func(t *testing.T) {
				callers := NewLeaseCallers(set)
				names := reserveLeaseCallers(t, callers, reserved)
				err := callers.Complete()
				if reserved == counted {
					if err != nil {
						t.Fatalf("Complete with the %d callers the roles count: %v", counted, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("Complete accepted %d callers where the roles count %d", reserved, counted)
				}
				for _, part := range []string{fmt.Sprintf("roles %s:", set), fmt.Sprintf("%d reserved, %d counted", reserved, counted), fmt.Sprintf("reserved: %q", names)} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("refusal %q does not contain %q", err, part)
					}
				}
			})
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
