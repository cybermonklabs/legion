package textcheck

import (
	"strings"
	"testing"
)

// Every seed a shared helper writes is timed. A test helper package, one whose name ends in test
// and which only test files import (deliverytest, legiontest, storetest), shares its fixtures
// across packages, and an exported function of it that writes a test's rows through the database
// it is handed, named for a seed (Seed, Write, Fill, or one of them followed by what it writes),
// or that calls deliveryseed.Write, records a testdbcost.Start span of kind "seed", or calls a
// function of its package that does (legiontest's Seed calls Write).
func TestEverySharedSeedIsTimed(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := inventory.untimedSeeds; len(offences) > 0 {
		t.Fatalf("%d shared seeds are not timed:\n\t%s\n"+
			"time each with testdbcost.Start(t, \"seed\", <key>, testdbcost.DB(name)) around its writes (packages/envoy/testdbcost)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
