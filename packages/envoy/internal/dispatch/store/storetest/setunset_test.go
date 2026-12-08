package storetest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// The keys of the templates the set-and-unset scenario makes through OpenFrom and OpenFilled.
const (
	setUnsetFromKey    = "the set-and-unset scenario's template (TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset)"
	setUnsetFailingKey = "the set-and-unset scenario's failing template (TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset)"
)

// setUnsetFilled is the filled template the set-and-unset scenario clones.
var setUnsetFilled = Filled{
	Key: "the set-and-unset scenario's filled template (TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset)",
	Fill: func(ctx context.Context, database *store.Store) error {
		_, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SUN', 'Set and unset', 'alice@example.com')`)
		return err
	},
}

// The harness's helpers, whose only change is testdbcost's measurement, do the same database work
// with the recorder set and unset (packages/envoy/testdbcost/setunset): the same values and errors,
// and the same statements in the same order. In each copy of the binary TestMain finds Open's
// template, the server's, which this test's own binary resolved before it (serverTemplate's reused
// path). The scenario then builds a server template of a scheme of its own with this tree's runner
// (serverTemplate's build path: buildUnderLock's drop of an invalid template of its name, the drop
// of an unfinished build it planted (dropUnfinishedBuilds), the build (makeBuild,
// migrateWithThisTree), the rename, and the sweep of an unheld template of the scheme it planted
// (sweepEach)), and has a second template connection find it (the reused path). It makes a clone
// of Open's template (createTestDatabase), Empty's database, an OpenFrom template (makeTemplate)
// and its clone, an OpenFrom template whose migrate fails, a clone of a template that is not
// there, and a filled template (makeFilled) and its clone; each step's database is dropped by its
// test's cleanup (dropDatabase, goDrop, dropThenForce), and the scenario drops three of the
// templates the way Run does and leaves Open's, the server's, which Run never drops. It prints
// what each helper gave: the database's migrations, settings and rows, each failure's text, and
// whether each database is gone after its drop.
//
// Each step waits for the drops its cleanups started (shared.drops) before the next, so the admin
// pool runs one statement at a time in one order in both modes. Before a step ends it closes its
// connections and waits on a connection of its own to the server itself (setunset.Upstream), which
// the comparison does not read, until the server has ended their backends: a drop that met one
// would be refused (55006) and tried again a number of times the clock decides.
//
// The build's runner runs with its lock watch left out (migrateWithThisTreeOn), on a
// clocktest.Fake that nothing moves, in both modes: whether the watch dials a connection of its
// own, and what it reads on it, depends on timing, which the recorder moves
// (store.SetLockingClockForTest says how). pgmigrate's own tests cover the watch instead:
// TestACancelAfterTheLockWaitEndedIsNoLockTimeout,
// TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout,
// TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish,
// TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout and
// TestObserveNamesOnlyAHolderTheLatestReadingsSupport.
//
// In both copies every pool the harness opens pings each connection on every acquire
// (store.PingEveryAcquireForTest, which runPackage makes shared.pools in a copy before TestMain
// resolves Open's template): the admin pool, the store of the build's migrate, each clone's store
// and the Fill's pools. Under pgxpool's own policy, which every other run of the binary keeps, a
// pool pings a connection only where it sat idle more than a second, so whether an acquire pinged
// would turn on each copy's timing (store.PingEveryAcquireForTest says why). Every ping is still
// sent and compared.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{DatabaseURLEnv},
		Spans: []string{
			"create storetest.makeTemplate",
			"create storetest.serverTemplate",
			"migrate storetest.migrateWithThisTree",
			"rename storetest.serverTemplate",
			"drop storetest.invalidTemplate",
			"drop storetest.dropUnfinishedBuilds",
			"drop storetest.sweep",
			"create storetest.clone",
			"create storetest.Empty",
			"prepare storetest.OpenFrom",
			"seed storetest.Fill",
			"drop storetest.dropThenForce",
		},
		Run: helpersScenario,
	})
}

// helpersScenario is TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset's scenario, run
// in each copy of the binary.
func helpersScenario(t *testing.T) {
	ctx := context.Background()
	server := databaseURL(urlOf(t, setunset.Upstream(t, DatabaseURLEnv)), "postgres")
	observer, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatalf("connect to the server itself: %v", err)
	}
	defer observer.Close(ctx)
	// settled waits until no backend is connected to database.
	settled := func(t *testing.T, database string) {
		t.Helper()
		testwait.Until(t, "the server to end every backend on "+database, func() (int, bool) {
			var backends int
			if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", database).Scan(&backends); err != nil {
				t.Fatalf("count the backends on %s: %v", database, err)
			}
			return backends, backends == 0
		})
	}
	// dropped waits for every drop started so far and prints whether database is gone.
	dropped := func(what, database string) {
		shared.drops.Wait()
		var exists bool
		if err := observer.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", database).Scan(&exists); err != nil {
			t.Fatalf("look for %s: %v", database, err)
		}
		setunset.Value(t, "%s is dropped: %t", what, !exists)
	}
	// described prints what database holds: its migrations, the options of embeddings, its own
	// settings and the projects it holds.
	described := func(t *testing.T, what string, database *store.Store) {
		t.Helper()
		var migrations, projects int
		var options, settings string
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from schema_migrations),
			(select coalesce(array_to_string(reloptions, ','), '') from pg_class where oid = 'embeddings'::regclass),
			(select coalesce(array_to_string(setconfig, ','), '') from pg_db_role_setting
				where setrole = 0 and setdatabase = (select oid from pg_database where datname = current_database())),
			(select count(*) from projects)`).Scan(&migrations, &options, &settings, &projects); err != nil {
			t.Fatalf("describe %s: %v", what, err)
		}
		setunset.Value(t, "%s: %s, %d migrations, embeddings (%s), its settings (%s), %d projects",
			what, setunset.Normalize(database.Pool.Config().ConnConfig.Database), migrations, options, settings, projects)
	}
	var name string

	t.Run("the server's template", func(t *testing.T) {
		ready(t)
		// The scheme's names, build lock and hold carry hex after an underscore, which the
		// comparison reads as <hex>, so each copy's random tag compares equal.
		tag := randomHex(t, 4)
		s := scheme{prefix: "storetest_row_" + tag + "_", buildClass: "storetest_row_build_" + tag, holdClass: "storetest_row_hold_" + tag}
		digest, err := openSet.digest()
		if err != nil {
			t.Fatal(err)
		}
		// Planted on the server itself, which the comparison does not read: an unfinished build of
		// the scheme's, and a template of the scheme of another digest that no process holds.
		login := currentLogin(t, observer)
		leftover := randomName(t, s.buildPrefix(login))
		other := s.templateName(strings.Repeat("0", 64), login)
		createRowDatabase(t, observer, leftover)
		createRowDatabase(t, observer, other)
		testcleanup.Add(t, func() { dropDatabases(t, observer, rowDatabases(t, observer, s.prefix)...) })
		// The build's runner runs on a clock that never moves, so its lock watch never dials.
		unmoved := clocktest.New(time.Unix(0, 0).UTC())
		// endSessionsOn polls until no client session is on the build, a number of times the clock
		// decides: the migrate waits on the server itself until its own sessions have ended, so the
		// first look finds none in both modes.
		migrate := func(databaseURL string) error {
			err := migrateWithThisTreeOn(databaseURL, unmoved)
			build := databaseOf(t, databaseURL)
			testwait.Until(t, "the migrate's sessions on "+build+" to end", func() (int, bool) {
				var sessions int
				if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1 and backend_type = 'client backend'", build).Scan(&sessions); err != nil {
					t.Fatalf("count the sessions on %s: %v", build, err)
				}
				return sessions, sessions == 0
			})
			return err
		}
		// Unbounded, so the wait for the build lock sets no lock_timeout, whose value the clock
		// decides.
		built, made, swept, err := serverTemplate(rowTemplateConn(t, shared.server), s, digest, migrate, time.Time{}, false)
		setunset.Value(t, "serverTemplate, the build path: %s, made %t, swept %s, %v",
			setunset.Normalize(built), made, setunset.Normalize(strings.Join(swept, ",")), err)
		if err != nil {
			t.Fatal(err)
		}
		setunset.Value(t, "the unfinished build is dropped: %t, the unheld template is swept: %t",
			!databaseExists(t, observer, leftover), !databaseExists(t, observer, other))
		copied := cloneRowTemplate(t, observer, s, built)
		conn, err := pgx.Connect(ctx, databaseURL(urlOf(t, setunset.Upstream(t, DatabaseURLEnv)), copied))
		if err != nil {
			t.Fatalf("connect to the clone of the built template: %v", err)
		}
		var migrations int
		var options string
		err = conn.QueryRow(ctx, `select (select count(*) from schema_migrations),
			(select coalesce(array_to_string(reloptions, ','), '') from pg_class where oid = 'embeddings'::regclass)`).Scan(&migrations, &options)
		conn.Close(ctx)
		if err != nil {
			t.Fatalf("describe the clone of the built template: %v", err)
		}
		setunset.Value(t, "the built template: %d migrations, embeddings (%s)", migrations, options)
		found, made, _, err := serverTemplate(rowTemplateConn(t, shared.server), s, digest, migrate, time.Time{}, false)
		setunset.Value(t, "serverTemplate, the reused path: the same template %t, made %t, %v", found == built, made, err)
	})

	t.Run("Open", func(t *testing.T) {
		database := Open(t)
		name = database.Pool.Config().ConnConfig.Database
		described(t, "Open", database)
		database.Pool.Close()
		settled(t, name)
	})
	dropped("Open's database", name)

	t.Run("Empty", func(t *testing.T) {
		databaseURL := Empty(t)
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			t.Fatalf("connect to Empty's database: %v", err)
		}
		name = conn.Config().Database
		var relations int
		var settings string
		if err := conn.QueryRow(ctx, `select (select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
			(select coalesce(array_to_string(setconfig, ','), '') from pg_db_role_setting
				where setrole = 0 and setdatabase = (select oid from pg_database where datname = current_database()))`).Scan(&relations, &settings); err != nil {
			t.Fatalf("describe Empty's database: %v", err)
		}
		setunset.Value(t, "Empty: %s, %d relations in public, its settings (%s)", setunset.Normalize(name), relations, settings)
		conn.Close(ctx)
		settled(t, name)
	})
	dropped("Empty's database", name)

	t.Run("OpenFrom", func(t *testing.T) {
		database := OpenFrom(t, setUnsetFromKey, func(databaseURL string) error {
			conn, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				return err
			}
			defer conn.Close(ctx)
			_, err = conn.Exec(ctx, "create table probe (n int); insert into probe values (1), (2), (3)")
			return err
		})
		name = database.Pool.Config().ConnConfig.Database
		// An empty probe reads as sum 0, a value both copies print, rather than a NULL the scan
		// refuses, which would end the copy before the comparison.
		var rows, sum int
		if err := database.Pool.QueryRow(ctx, "select count(*), coalesce(sum(n), 0) from probe").Scan(&rows, &sum); err != nil {
			t.Fatalf("read the probe: %v", err)
		}
		setunset.Value(t, "OpenFrom: %s, %d probe rows of sum %d", setunset.Normalize(name), rows, sum)
		database.Pool.Close()
		settled(t, name)
	})
	dropped("OpenFrom's database", name)

	t.Run("OpenFrom whose migrate fails", func(t *testing.T) {
		failure := fatalOf(t, func(t testing.TB) {
			OpenFrom(t, setUnsetFailingKey, func(string) error { return errors.New("the scenario's migrate fails") })
		})
		setunset.Value(t, "OpenFrom whose migrate fails: %s", setunset.Normalize(failure))
	})

	t.Run("a clone of no template", func(t *testing.T) {
		failure := fatalOf(t, func(t testing.TB) {
			ready(t)
			clone(t, "storetest_setunset_no_template", nil)
		})
		setunset.Value(t, "a clone of no template: %s", setunset.Normalize(failure))
	})

	t.Run("OpenFilled", func(t *testing.T) {
		database := OpenFilled(t, setUnsetFilled)
		name = database.Pool.Config().ConnConfig.Database
		described(t, "OpenFilled", database)
		database.Pool.Close()
		settled(t, name)
	})
	dropped("OpenFilled's database", name)

	// Three of the templates are dropped here as Run drops each, one at a time; Open's is left to
	// Run's own teardown, after the test.
	for _, key := range []string{setUnsetFromKey, setUnsetFailingKey, setUnsetFilled.Key} {
		templates.Lock()
		entry := templates.byKey[key]
		delete(templates.byKey, key)
		templates.Unlock()
		if entry == nil || entry.name == "" {
			setunset.Value(t, "no template %q was made", key)
			continue
		}
		goDrop(entry.name, true)
		dropped("the template "+key, entry.name)
	}
}

// urlOf is raw as a URL, failing t with a fixed text where it does not parse: url.Parse's error can
// quote the URL's password.
func urlOf(t *testing.T, raw string) url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the server's URL does not parse")
	}
	return *parsed
}
