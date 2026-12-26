package store

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

// The lease pool has one connection per caller that can be inside a lease or a hold statement at
// the same moment, and the reservations are what holds the two together: exactly
// duty.LeasePoolSize callers pass, one more (a leased loop added without a connection) and one
// fewer (a connection added without a caller) fail, so neither can be merged in silently.
func TestTheLeasePoolIsCompleteOnlyAtOneCallerPerConnection(t *testing.T) {
	t.Parallel()
	short := leaseCallersOfANewPool(t)
	reserveLeaseCallers(t, short, duty.LeasePoolSize-1)
	if err := short.Complete(); err == nil {
		t.Errorf("%d callers of a lease pool of %d passed the check: a connection nothing reserved is one the process opens and nothing uses", duty.LeasePoolSize-1, duty.LeasePoolSize)
	}

	exact := leaseCallersOfANewPool(t)
	reserveLeaseCallers(t, exact, duty.LeasePoolSize)
	if err := exact.Complete(); err != nil {
		t.Errorf("%d callers of a lease pool of %d failed the check: %v", duty.LeasePoolSize, duty.LeasePoolSize, err)
	}

	over := leaseCallersOfANewPool(t)
	names := reserveLeaseCallers(t, over, duty.LeasePoolSize+1)
	err := over.Complete()
	if err == nil {
		t.Fatalf("%d callers of a lease pool of %d passed the check: the one without a connection waits for one for as long as the longest pass", duty.LeasePoolSize+1, duty.LeasePoolSize)
	}
	// The error says how many callers reserved a connection, how many the pool has, and which
	// callers they are, so whoever reads it can tell the caller that was added from the ones
	// the count was taken for.
	for _, want := range []string{strconv.Itoa(duty.LeasePoolSize + 1), strconv.Itoa(duty.LeasePoolSize)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %s", err, want)
		}
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q does not name the caller %q", err, name)
		}
	}
}

// Two callers cannot share one connection, so a name already reserved is refused: a second
// reservation under one name would count two callers as one.
func TestTheLeasePoolRefusesACallerNameTwice(t *testing.T) {
	t.Parallel()
	callers := leaseCallersOfANewPool(t)
	if _, err := callers.For("document compaction"); err != nil {
		t.Fatalf("reserve the first caller: %v", err)
	}
	if _, err := callers.For("document compaction"); err == nil {
		t.Error("the lease pool reserved one name twice")
	} else if !strings.Contains(err.Error(), "document compaction") {
		t.Errorf("the refusal %q does not name the caller reserved twice", err)
	}
}

// Every reservation of one registry is a connection of the one lease pool it opened, so each
// caller's connection counts against that pool's size: For and ForAll hand every caller the pool
// the purpose pool opened, and the registry of a closed pool refuses to open.
func TestTheLeasePoolHandsEveryCallerItsOnePool(t *testing.T) {
	t.Parallel()
	leases := NewPurposePool(openTestStore(t).Pool, testLeasePurpose)
	t.Cleanup(leases.Close)
	callers, err := NewLeaseCallers(leases, duty.LeasePoolSize)
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	opened, err := leases.Open()
	if err != nil {
		t.Fatalf("read the lease pool: %v", err)
	}
	first, err := callers.For("the first caller")
	if err != nil {
		t.Fatalf("reserve a caller: %v", err)
	}
	group, err := callers.ForAll("a hold's holder", "its renewal")
	if err != nil {
		t.Fatalf("reserve a group of callers: %v", err)
	}
	if first.pool != opened || group != opened {
		t.Errorf("the reservations hand out %p and %p, want the lease pool %p", first.pool, group, opened)
	}
	if got := callers.Reserved(); len(got) != 3 {
		t.Errorf("the registry holds %q, want the three reservations taken", got)
	}
	leases.Close()
	if _, err := NewLeaseCallers(leases, duty.LeasePoolSize); err == nil {
		t.Error("a registry of a closed lease pool opened, want ErrPoolClosed")
	}
}

// leaseCallersOfANewPool opens a database of its own and returns its lease pool's registry, so a
// test can reserve a set of callers that no other set is counted with.
func leaseCallersOfANewPool(t *testing.T) *LeaseCallers {
	t.Helper()
	leases := NewPurposePool(openTestStore(t).Pool, testLeasePurpose)
	t.Cleanup(leases.Close)
	callers, err := NewLeaseCallers(leases, duty.LeasePoolSize)
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	return callers
}
