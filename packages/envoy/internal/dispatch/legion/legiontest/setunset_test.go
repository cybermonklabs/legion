package legiontest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// Write and WriteOneTreeCases, whose only change is testdbcost's measurement, do the same database
// work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same values and
// errors, and the same statements in the same order. In each copy of the binary the scenario writes
// SeedOneTree's history at a fixed moment into a clone of Open's template, joins its trees, writes
// the cases over it, and asks Write again with a context already cancelled. It prints each
// Fixture, the cases and the failure. It waits for the clone's drop to hand its connection back to
// storetest's admin pool (storetest.WaitForDrops) before TestMain drops the template on that pool.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{storetest.DatabaseURLEnv},
		Spans:     []string{"seed legiontest.Write", "seed legiontest.WriteOneTreeCases"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			observer, err := pgx.Connect(ctx, setunset.Upstream(t, storetest.DatabaseURLEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(ctx)
			var name string
			t.Run("history and cases", func(t *testing.T) {
				database := storetest.Open(t)
				name = database.Pool.Config().ConnConfig.Database
				spec := Spec{Now: time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC), Trees: oneTreeTrees, Unobserved: oneTreeUnobserved,
					Queued: true, InBacklogOrIcebox: true, Merged: true, Filings: true, AwaitingChildren: true,
					DeploymentStep: true, PlannedTree: true, CheckedTree: true}
				fixture, err := Write(ctx, database.Pool, spec)
				text, encoded := json.Marshal(fixture)
				setunset.Value(t, "Write: %s, %v; encoding: %v", text, err, encoded)
				if err != nil || encoded != nil {
					t.Fatal("write or encode the history")
				}
				if err := joinTrees(ctx, database.Pool, fixture); err != nil {
					t.Fatal(err)
				}
				cases := WriteOneTreeCases(t, database.Pool, fixture)
				setunset.Value(t, "WriteOneTreeCases: %+v", cases)
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				failed, err := Write(cancelled, database.Pool, spec)
				setunset.Value(t, "Write with a cancelled context: %+v, %v", failed, err)
				database.Pool.Close()
				testwait.Until(t, "the history's backends to end before its drop", func() (int, bool) {
					var n int
					if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", name).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n, n == 0
				})
			})
			storetest.WaitForDrops(t)
			setunset.Value(t, "the history's database is dropped")
		},
	})
}
