package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// export_test.go lends the external test package store_test the parts of this package's tests
// its rows read. store_test holds the tests that import packages which import this one, such as
// storetest, and so cannot be tests of this package.

// The helpers this package's own tests migrate a database with.
var (
	OpenTestStore                = openTestStore
	OpenEmptyTestStore           = openEmptyTestStore
	OpenMigratedTestStoreForTest = openMigratedTestStore
	MigrateThrough               = migrateThrough
)

// serverTemplate is storetest.ServerTemplate, which a test of this package cannot import: storetest
// imports it. server_template_test.go sets it before the first test.
var serverTemplate func(t testing.TB, prefix, form string, migrate func(databaseURL string) error) string

func SetServerTemplateForTest(find func(t testing.TB, prefix, form string, migrate func(databaseURL string) error) string) {
	serverTemplate = find
}

func LatestMigrationVersionForTest() int { return latestVersion }

const HealthApplicationName = healthApplicationName
const HealthRetirementAllowance = healthRetirementAllowance

// ClassedTextKept is the bound of the texts whose class a process keeps.
const ClassedTextKept = classedTextKept

// ClassCacheForTest is a class cache of a test's own.
type ClassCacheForTest struct{ cache classCache }

func NewClassCacheForTest() *ClassCacheForTest {
	return &ClassCacheForTest{cache: classCache{kept: make(map[string]statementClass)}}
}

func (c *ClassCacheForTest) Class(sql string) Class { return c.cache.of(sql).class }

func (c *ClassCacheForTest) Bytes() int { return c.cache.bytes }

// InnerTxForTest is the transaction of pgx under tx. Its Rollback gives back the connection of a tx
// that lost it, without which the pool of the failed test never closes.
func InnerTxForTest(tx pgx.Tx) pgx.Tx { return tx.(*classedTx).inner }

// FailedTxResultsForTest is what a transaction answers for a batch that it could not send for err.
func FailedTxResultsForTest(err error) pgx.BatchResults {
	return (*Attempt)(nil).results(pgx.FailedBatchResults(&pgx.Batch{}, err))
}

// BackendPID is the backend process id, or zero when tx has no connection.
func BackendPID(tx pgx.Tx) uint32 {
	if conn := pgxConnOf(tx); conn != nil {
		return conn.PgConn().PID()
	}
	return 0
}

func MeasureReleaseMigrationForTest(t *testing.T, ctx context.Context, call string) context.Context {
	t.Helper()
	timing := directPostTiming{}
	var versions []int
	t.Cleanup(func() {
		var clocks []string
		for _, phase := range []string{"planning", "migration", "ledger", "sql", "roles", "nontransactional", "finish"} {
			clock := timing[phase]
			clocks = append(clocks, fmt.Sprintf("%s=%d,%d", phase, clock.calls, clock.total.Nanoseconds()))
		}
		t.Logf("STORE_RELEASE_REPLAY name=%s call=%s versions=%v %s", t.Name(), call, versions, strings.Join(clocks, " "))
	})
	ctx = context.WithValue(ctx, directPostTimingKey{}, timing)
	return context.WithValue(ctx, releaseMigrationVersionsKey{}, &versions)
}
