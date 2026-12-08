package main

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// loopTestDBAt, whose only change is testdbcost's measurement, does the same database work with
// the recorder set and unset (packages/envoy/testdbcost/setunset): the same values and errors, and
// the same statements in the same order. In each copy of the binary the scenario makes the
// database, reads its name and its JIT setting through the pool and connects through the URL the
// helper answered; the database is dropped by the helper's cleanup when its subtest ends. It prints
// the URL's parts: the proxy's address (<proxy>), the database's name (normalized) and each query
// pair, connect_timeout as whether it is a whole number of seconds above 0, since it is what is
// left of the copy's own deadline (testdb.WithConnectDeadline), which no two copies share.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"create loadtest.loopTestDBAt", "drop loadtest.loopTestDBAt"},
		Run: func(t *testing.T) {
			t.Run("loopTestDBAt", func(t *testing.T) {
				ctx := context.Background()
				pool, dsn := loopTestDBAt(t, testdb.PingEveryAcquireForTest)
				parsed, err := url.Parse(dsn)
				if err != nil {
					t.Fatal("loopTestDBAt's URL does not parse")
				}
				query := parsed.Query()
				keys := slices.Sorted(maps.Keys(query))
				pairs := make([]string, 0, len(keys))
				for _, key := range keys {
					value := query.Get(key)
					if key == "connect_timeout" {
						seconds, err := strconv.Atoi(value)
						value = "a whole number of seconds above 0: " + strconv.FormatBool(err == nil && seconds > 0)
					}
					pairs = append(pairs, key+"="+value)
				}
				setunset.Value(t, "loopTestDBAt URL: %s://%s@%s%s, %q", parsed.Scheme, parsed.User.Username(), parsed.Host, setunset.Normalize(parsed.Path), pairs)
				var name, jit string
				err = pool.QueryRow(ctx, "select current_database(), current_setting('jit')").Scan(&name, &jit)
				setunset.Value(t, "loopTestDBAt pool: %s, jit %s, %v", setunset.Normalize(name), jit, err)
				if err != nil {
					t.Fatal(err)
				}
				conn, err := pgx.Connect(ctx, dsn)
				setunset.Value(t, "connect through loopTestDBAt's URL: %v", err)
				if err != nil {
					t.Fatal(err)
				}
				conn.Close(ctx)
			})
			setunset.Value(t, "loopTestDBAt cleanup finished")
		},
	})
}
