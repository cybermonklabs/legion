package deliverytest

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// Seed, whose only change is testdbcost's measurement, does the same database work with the
// recorder set and unset (packages/envoy/testdbcost/setunset): the same values and errors, and the
// same statements in the same order. In each copy of the binary the scenario migrates a database of
// its own and seeds one day of the delivery history from a fixed seed. It prints the Fixture.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"seed deliverytest"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			database, err := store.Open(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "delivery_setunset"))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			fixture := Seed(t, database.Pool, deliveryseed.Spec{Days: 1, Seed: 7830})
			text, err := json.Marshal(fixture)
			setunset.Value(t, "Seed: %s; encoding: %v", text, err)
			if err != nil {
				t.Fatal(err)
			}
		},
	})
}
