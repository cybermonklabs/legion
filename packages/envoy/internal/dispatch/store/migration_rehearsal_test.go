//go:build rehearsal

package store_test

import (
	"bytes"
	"cmp"
	"context"
	"flag"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	rehearseLocks    = flag.String("rehearse-locks", "", "file of table locks sampled in production, one line for every 100 ms (readSampledLocks)")
	rehearseFrom     = flag.Int("rehearse-from", 0, "version of the first migration of the rehearsed release")
	rehearseThrough  = flag.Int("rehearse-through", 0, "version of its last migration; 0 is this tree's newest")
	rehearseReleases = flag.Int("rehearse-releases", 5, "how many times the release runs, each on a database of its own")
	rehearseReads    = flag.Int("rehearse-reads", 2, "how many times the sampled reads run beside themselves")
	rehearseWrites   = flag.Int("rehearse-writes", 2, "how many times the sampled writes run beside themselves")
	rehearseSaves    = flag.Float64("rehearse-saves", 78, "saves a minute that write an event, in place of the sampled writes of events")
	rehearseRead     = flag.Duration("rehearse-read", 15*time.Second, "how long one read holds artifacts, from just before the release's first migration of that table")
	rehearseLongest  = flag.Duration("rehearse-longest", 3500*time.Millisecond, "the longest that one read or save may wait for a lock")
	rehearseVacuum   = flag.Bool("rehearse-vacuum", false, "start the release while an autovacuum works on events; changes settings of the whole server")
	rehearseDatabase = flag.String("rehearse-database", "", "URL of a database at the version before the release, which one release then migrates; without it each release gets a new database")
)

const longestRelease = 400 * time.Second

// TestAReleaseGetsItsLocksBesideItsReadersAndSavers runs the migrations of one release beside the table locks that were
// sampled in production. Each release has to go through within longestRelease. No read and no save may fail, or wait for a
// lock longer than -rehearse-longest. The release then has the schema of one that ran alone. After a release that fails,
// a second run has to finish it and to give that schema too.
//
// The defaults are a usual minute. The busiest hour is -rehearse-reads 4 -rehearse-writes 4 -rehearse-saves 175. A read
// that outlasts the runner's retries, -rehearse-read 4m, shows the release that fails.
//
//	go test -tags rehearsal -run TestAReleaseGetsItsLocksBesideItsReadersAndSavers -v ./internal/dispatch/store \
//	    -rehearse-locks <file> -rehearse-from 20261225163010
func TestAReleaseGetsItsLocksBesideItsReadersAndSavers(t *testing.T) {
	if *rehearseLocks == "" || *rehearseFrom == 0 {
		t.Fatal("name the sampled locks with -rehearse-locks and the first migration with -rehearse-from")
	}
	sampled := readSampledLocks(t, *rehearseLocks)
	releases := *rehearseReleases
	if *rehearseDatabase != "" {
		releases = 1
	}
	for release := range releases {
		t.Run(fmt.Sprintf("release %d", release+1), func(t *testing.T) { rehearseRelease(t, sampled) })
	}
}

type sampledLock struct {
	table, mode string
	after       time.Duration
}

// A sampledTransaction is a transaction of production: when it began in the sample, how long it was seen, and each table
// lock that it held.
type sampledTransaction struct {
	at, open time.Duration
	locks    []sampledLock
	writes   bool
}

type sampledLocks struct {
	transactions []sampledTransaction
	length       time.Duration
}

const samplePause = 100 * time.Millisecond

// readSampledLocks reads the lines "REL|<oid>|<table>" and "S|<epoch>|<oid>~<transaction>~<pid>~<mode>~<g or w> …", one S
// for each sample, with modes as in pg_locks and without their ending Lock. It leaves out what never waits behind a
// migration, the exclusive lock with which a vacuum cuts the end of a table, and the writes of events, which the saves of
// the rehearsal replace.
func readSampledLocks(t *testing.T, path string) sampledLocks {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]string{}
	type held struct{ table, mode string }
	type span struct{ first, last int }
	seen := map[string]map[held]span{}
	samples := 0
	for line := range strings.Lines(string(text)) {
		fields := strings.Split(strings.TrimSpace(line), "|")
		switch {
		case fields[0] == "REL" && len(fields) == 3:
			tables[fields[1]] = fields[2]
		case fields[0] == "S" && len(fields) == 3:
			for _, lock := range strings.Fields(fields[2]) {
				parts := strings.Split(lock, "~")
				if len(parts) != 5 || parts[4] != "g" || parts[3] == "AccessExclusive" || tables[parts[0]] == "" {
					continue
				}
				if seen[parts[1]] == nil {
					seen[parts[1]] = map[held]span{}
				}
				lock := held{tables[parts[0]], parts[3]}
				if at, ok := seen[parts[1]][lock]; ok {
					seen[parts[1]][lock] = span{at.first, samples}
				} else {
					seen[parts[1]][lock] = span{samples, samples}
				}
			}
			samples++
		}
	}
	all := sampledLocks{length: time.Duration(samples) * samplePause}
	for _, locks := range seen {
		first, last := samples, 0
		for _, at := range locks {
			first, last = min(first, at.first), max(last, at.last)
		}
		if _, saves := locks[held{"events", "RowExclusive"}]; saves {
			continue
		}
		transaction := sampledTransaction{at: time.Duration(first) * samplePause, open: time.Duration(last-first+1) * samplePause}
		for lock, at := range locks {
			transaction.writes = transaction.writes || lock.mode != "AccessShare" && lock.mode != "RowShare"
			transaction.locks = append(transaction.locks, sampledLock{lock.table, lock.mode, time.Duration(at.first-first) * samplePause})
		}
		all.transactions = append(all.transactions, transaction)
	}
	if len(all.transactions) == 0 {
		t.Fatalf("%s holds no sampled transaction", path)
	}
	slices.SortFunc(all.transactions, func(a, b sampledTransaction) int { return cmp.Compare(a.at, b.at) })
	return all
}

type lockWait struct {
	table, mode string
	at          time.Time
	waited      time.Duration
}

type rehearsal struct {
	saver   *store.Store
	replay  *pgxpool.Pool
	broker  *events.Broker
	issues  []string
	names   map[string]string
	stop    chan struct{}
	running sync.WaitGroup

	mu       sync.Mutex
	counts   map[string]int
	waits    []lockWait
	failures []string
}

const (
	rehearsedProject    = "REHEARSE"
	rehearsedPartitions = 30
	migratorName        = "rehearsal-migrator"
)

func rehearseRelease(t *testing.T, sampled sampledLocks) {
	ctx := context.WithoutCancel(t.Context())
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	through, before := cmp.Or(*rehearseThrough, migrations[len(migrations)-1].Version), 0
	for _, m := range migrations {
		if m.Version < *rehearseFrom {
			before = m.Version
		}
	}
	databaseURL := *rehearseDatabase
	if databaseURL == "" {
		databaseURL = emptyRehearsalDatabase(t)
	}
	migrator := prepareRehearsal(t, ctx, databaseURL, before)
	r := &rehearsal{
		saver: rehearsalStore(t, databaseURL, "rehearsal-saver"), replay: replayPool(t, ctx, databaseURL),
		broker: events.NewBroker(), stop: make(chan struct{}), counts: map[string]int{},
	}
	r.issues = rehearsalIssues()
	recorded, ahead := pendingBeforeArtifacts(t, ctx, r.saver, migrations, through)
	r.names = tableNames(t, ctx, r.saver, sampled)
	if *rehearseVacuum {
		startSlowVacuum(t, ctx, r.saver)
	}

	from := time.Duration(rand.Int64N(int64(sampled.length)))
	for i := range *rehearseReads {
		r.replaySample(ctx, sampled, false, from+sampled.length*time.Duration(i)/time.Duration(*rehearseReads))
	}
	for i := range *rehearseWrites {
		r.replaySample(ctx, sampled, true, from+sampled.length*time.Duration(i)/time.Duration(*rehearseWrites))
	}
	r.save(ctx)
	r.pause(2 * time.Second)

	logged := captureWarnings(t)
	read := sync.OnceFunc(func() { r.readArtifacts(ctx) })
	if ahead == 0 {
		read()
	}
	watched := watchRelease(t, ctx, r.saver, recorded, func(commits int) {
		if commits >= ahead {
			read()
		}
	})
	began := time.Now()
	runErr := migrator.MigrateThrough(ctx, through)
	took := time.Since(began)
	release := watched()
	r.pause(time.Second)
	close(r.stop)
	testwait.Returns(t, "the savers and readers to end", r.running.Wait)

	t.Logf("result: ended %t after %.1f s, %d migrations, tries lost %d, locks held %d ms at most (by %s), saves %d, sampled reads %d, sampled writes %d, failed %d",
		runErr == nil, took.Seconds(), len(release.commits), strings.Count(logged(), "after its pause"), release.longest.Milliseconds(), release.migrationAt(release.longestAt),
		r.counts["save"], r.counts["read"], r.counts["write"], len(r.failures))
	r.reportWaits(t, release, began)
	reportMigrations(t, release, began, logged())
	if len(r.failures) > 0 {
		t.Errorf("%d reads and saves failed, the first: %s", len(r.failures), r.failures[0])
	}
	if took > longestRelease {
		t.Errorf("the release took %s, want at most %s", took, longestRelease)
	}
	if runErr != nil {
		t.Errorf("the release did not go through: %v", runErr)
		if err := migrator.MigrateThrough(ctx, through); err != nil {
			t.Fatalf("a second run did not finish the release: %v", err)
		}
		t.Log("a second run finished the release")
	}
	if *rehearseVacuum {
		if _, err := r.saver.Pool.Exec(ctx, "alter table events reset (autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold, autovacuum_vacuum_cost_delay, autovacuum_vacuum_cost_limit)"); err != nil {
			t.Fatal(err)
		}
	}
	if *rehearseDatabase == "" {
		requireUndisturbedSchema(t, ctx, databaseURL, before, through)
	}
}

// pendingBeforeArtifacts reads which migrations the database has recorded, and counts those that the release applies
// ahead of its first one that names artifacts.
func pendingBeforeArtifacts(t *testing.T, ctx context.Context, s *store.Store, migrations []pgmigrate.Migration, through int) (recorded []int, ahead int) {
	t.Helper()
	rows, err := s.Pool.Query(ctx, "select version from schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version > through || slices.Contains(recorded, m.Version) {
			continue
		}
		if slices.ContainsFunc(pgmigrate.TouchedTables(m.SQL), func(table string) bool { return strings.TrimPrefix(table, "public.") == "artifacts" }) {
			break
		}
		ahead++
	}
	return recorded, ahead
}

func emptyRehearsalDatabase(t *testing.T) string {
	t.Helper()
	admin, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	admin.Path = "/postgres"
	return testdb.DatabaseOn(t, admin.String(), "", "dispatch_rehearsal")
}

func rehearsalIssues() []string {
	issues := make([]string, 40)
	for i := range issues {
		issues[i] = fmt.Sprintf("%s-%d", rehearsedProject, i+1)
	}
	return issues
}

// prepareRehearsal brings a database to the version before the release, with the project of the saves and a partition of
// meaning_vectors for each of rehearsedPartitions projects.
func prepareRehearsal(t *testing.T, ctx context.Context, databaseURL string, before int) *store.Store {
	t.Helper()
	migrator := rehearsalStore(t, databaseURL, migratorName)
	if err := migrator.MigrateThrough(ctx, before); err != nil {
		t.Fatalf("migrate through %d: %v", before, err)
	}
	seedProjectAndIssues(t, ctx, migrator, rehearsedProject, rehearsalIssues()...)
	if _, err := migrator.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		select $1 || n, $1 || n, 'alice' from generate_series(2, $2::integer) n`, rehearsedProject, rehearsedPartitions); err != nil {
		t.Fatal(err)
	}
	if err := migrator.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	return migrator
}

func requireUndisturbedSchema(t *testing.T, ctx context.Context, databaseURL string, before, through int) {
	t.Helper()
	undisturbedURL := emptyRehearsalDatabase(t)
	if err := prepareRehearsal(t, ctx, undisturbedURL, before).MigrateThrough(ctx, through); err != nil {
		t.Fatalf("migrate a database alone: %v", err)
	}
	var dumps [2]string
	for i, databaseURL := range []string{databaseURL, undisturbedURL} {
		dump, err := dbcompare.SchemaDump(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		dumps[i] = dump
	}
	if dumps[0] == dumps[1] {
		t.Logf("the schema is that of a release that ran alone (%d bytes)", len(dumps[0]))
		return
	}
	beside, alone := strings.Split(dumps[0], "\n"), strings.Split(dumps[1], "\n")
	for i := range min(len(beside), len(alone)) {
		if beside[i] != alone[i] {
			t.Errorf("line %d of the schema is %q, and %q after a release that ran alone", i+1, beside[i], alone[i])
			return
		}
	}
	t.Errorf("the schema has %d lines, and %d after a release that ran alone", len(beside), len(alone))
}

func rehearsalStore(t *testing.T, databaseURL, name string) *store.Store {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("application_name", name)
	parsed.RawQuery = query.Encode()
	s, err := store.Open(context.WithoutCancel(t.Context()), parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, name+"'s pool to close", s.Pool.Close) })
	s.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return s
}

func replayPool(t *testing.T, ctx context.Context, databaseURL string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 300
	config.ConnConfig.RuntimeParams["application_name"] = "rehearsal-replay"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the replay's pool to close", pool.Close) })
	return pool
}

// tableNames finds each sampled table in the rehearsed database. The partitions have other names there, so each sampled
// one stands for one of the rehearsal's.
func tableNames(t *testing.T, ctx context.Context, s *store.Store, sampled sampledLocks) map[string]string {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `select relname from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v')`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	const partition = "meaning_vectors_p_"
	partitions := slices.DeleteFunc(slices.Clone(found), func(name string) bool { return !strings.HasPrefix(name, partition) })
	if len(partitions) < rehearsedPartitions {
		t.Fatalf("meaning_vectors has %d partitions, want %d", len(partitions), rehearsedPartitions)
	}
	names, missing := map[string]string{}, map[string]bool{}
	for _, transaction := range sampled.transactions {
		for _, lock := range transaction.locks {
			switch _, here := slices.BinarySearch(found, lock.table); {
			case here:
				names[lock.table] = pgx.Identifier{"public", lock.table}.Sanitize()
			case strings.HasPrefix(lock.table, partition):
				hash := fnv.New32()
				_, _ = hash.Write([]byte(lock.table))
				names[lock.table] = pgx.Identifier{"public", partitions[int(hash.Sum32())%len(partitions)]}.Sanitize()
			default:
				missing[lock.table] = true
			}
		}
	}
	t.Logf("%d sampled transactions in %s on %d tables; %d sampled tables are not in this database", len(sampled.transactions), sampled.length, len(names), len(missing))
	return names
}

func (r *rehearsal) stopped() bool {
	select {
	case <-r.stop:
		return true
	default:
		return false
	}
}

func (r *rehearsal) pause(d time.Duration) {
	select {
	case <-r.stop:
	case <-time.After(d):
	}
}

func (r *rehearsal) replaySample(ctx context.Context, sampled sampledLocks, writes bool, from time.Duration) {
	from %= sampled.length
	r.running.Go(func() {
		began := time.Now()
		for cycle := time.Duration(0); ; cycle += sampled.length {
			for _, transaction := range sampled.transactions {
				due := cycle + transaction.at - from
				if transaction.writes != writes || due < 0 {
					continue
				}
				r.pause(time.Until(began.Add(due)))
				if r.stopped() {
					return
				}
				r.running.Go(func() { r.replayOne(ctx, transaction) })
			}
		}
	})
}

var lockModes = map[string]string{
	"AccessShare": "access share", "RowShare": "row share", "RowExclusive": "row exclusive", "ShareUpdateExclusive": "share update exclusive",
	"Share": "share", "ShareRowExclusive": "share row exclusive", "Exclusive": "exclusive",
}

// replayOne takes the locks of one sampled transaction, those of one sample in any order, and holds them as long as they
// were seen. Postgres ends an autovacuum about 1 s after a lock begins to wait for it, so a vacuum's lock stays 1 s at most.
func (r *rehearsal) replayOne(ctx context.Context, transaction sampledTransaction) {
	locks := slices.Clone(transaction.locks)
	rand.Shuffle(len(locks), func(i, j int) { locks[i], locks[j] = locks[j], locks[i] })
	slices.SortStableFunc(locks, func(a, b sampledLock) int { return cmp.Compare(a.after, b.after) })
	kind, open := "read", transaction.open
	if transaction.writes {
		kind = "write"
	}
	if slices.ContainsFunc(locks, func(lock sampledLock) bool { return lock.mode == "ShareUpdateExclusive" }) {
		open = min(open, time.Second)
	}
	r.inTransaction(ctx, kind, func(tx pgx.Tx) error {
		held := time.Duration(0)
		for _, lock := range locks {
			table := r.names[lock.table]
			if table == "" {
				continue
			}
			r.pause(lock.after - held)
			held = max(held, lock.after)
			if err := r.timed(lock.table, lock.mode, func() error {
				_, err := tx.Exec(ctx, "lock table "+table+" in "+lockModes[lock.mode]+" mode")
				return err
			}); err != nil {
				return err
			}
		}
		r.pause(open - held)
		return nil
	})
}

func (r *rehearsal) inTransaction(ctx context.Context, kind string, do func(pgx.Tx) error) {
	err := pgx.BeginFunc(ctx, r.replay, do)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[kind]++
	if err != nil {
		r.failures = append(r.failures, kind+": "+err.Error())
	}
}

func (r *rehearsal) timed(table, mode string, do func() error) error {
	at := time.Now()
	err := do()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, lockWait{table, mode, at, time.Since(at)})
	return err
}

func (r *rehearsal) readArtifacts(ctx context.Context) {
	if *rehearseRead <= 0 {
		return
	}
	r.running.Go(func() {
		r.inTransaction(ctx, "long read", func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "select from artifacts limit 1"); err != nil {
				return err
			}
			r.pause(*rehearseRead)
			return nil
		})
	})
}

// save starts the savers. Each writes an event as the server does, and one other table of a person's save before it or
// after it, so the two orders of its locks both occur.
func (r *rehearsal) save(ctx context.Context) {
	if *rehearseSaves <= 0 {
		return
	}
	others := []string{"artifacts", "comments", "messages", "asks", "issue_links"}
	one := func() {
		other, first := others[rand.IntN(len(others))], rand.IntN(2) == 0
		open := min(time.Duration(float64(30*time.Millisecond)*math.Exp(rand.NormFloat64())), 2*time.Second)
		steps := []func(pgx.Tx) error{
			func(tx pgx.Tx) error {
				return r.timed("events", "a save", func() error {
					_, err := r.broker.Append(ctx, tx, model.Event{IssueKey: &r.issues[rand.IntN(len(r.issues))], Type: "child.status",
						Actor: model.Actor{Kind: "session", ID: "rehearsal"}, Payload: map[string]any{"rehearsed": true}})
					return err
				})
			},
			func(tx pgx.Tx) error {
				return r.timed(other, "RowExclusive", func() error {
					_, err := tx.Exec(ctx, "lock table "+other+" in row exclusive mode")
					return err
				})
			},
		}
		if first {
			slices.Reverse(steps)
		}
		r.inTransaction(ctx, "save", func(tx pgx.Tx) error {
			for _, step := range steps {
				if err := step(tx); err != nil {
					return err
				}
				r.pause(open / 2)
			}
			return nil
		})
	}
	r.running.Go(func() {
		for {
			r.pause(time.Duration(rand.ExpFloat64() / *rehearseSaves * float64(time.Minute)))
			if r.stopped() {
				return
			}
			r.running.Go(one)
		}
	})
}

type committedMigration struct {
	version int
	at      time.Time
}

type watchedRelease struct {
	commits   []committedMigration
	longest   time.Duration
	longestAt time.Time
}

// migrationAt is the migration that ran at a moment: the first that committed after it.
func (w watchedRelease) migrationAt(at time.Time) string {
	for _, commit := range w.commits {
		if !commit.at.Before(at) {
			return strconv.Itoa(commit.version)
		}
	}
	return "after the last commit"
}

// watchRelease reads when each migration has committed, and how long the migrator's transaction holds a lock that holds up
// a save. It calls committed with the number of migrations that have committed so far.
func watchRelease(t *testing.T, ctx context.Context, s *store.Store, recorded []int, committed func(commits int)) func() watchedRelease {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	var release watchedRelease
	stop, ended := make(chan struct{}), make(chan struct{})
	recorded = slices.Clone(recorded)
	go func() {
		defer close(ended)
		var holder, since time.Time
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Millisecond):
			}
			var versions []int
			var began *time.Time
			at := time.Now()
			if err := conn.QueryRow(ctx, `select array(select version from schema_migrations where version <> all($1) order by version),
				(select min(a.xact_start) from pg_stat_activity a join pg_locks l on l.pid = a.pid
					join pg_class c on c.oid = l.relation and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')
					where a.datname = current_database() and a.application_name = $2 and l.granted
						and l.mode in ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))`, recorded, migratorName).Scan(&versions, &began); err != nil {
				t.Errorf("watch the release: %v", err)
				return
			}
			for _, version := range versions {
				release.commits = append(release.commits, committedMigration{version, at})
				recorded = append(recorded, version)
				committed(len(release.commits))
			}
			switch {
			case began == nil:
				holder = time.Time{}
			case !began.Equal(holder):
				holder, since = *began, at
			case at.Sub(since) > release.longest:
				release.longest, release.longestAt = at.Sub(since), since
			}
		}
	}()
	return func() watchedRelease {
		close(stop)
		<-ended
		_ = conn.Close(context.WithoutCancel(ctx))
		return release
	}
}

func (r *rehearsal) reportWaits(t *testing.T, release watchedRelease, began time.Time) {
	t.Helper()
	slices.SortFunc(r.waits, func(a, b lockWait) int { return cmp.Compare(b.waited, a.waited) })
	for i, wait := range r.waits {
		if i < 8 {
			t.Logf("   wait: %4d ms for %s (%s), %.1f s after the start, during %s", wait.waited.Milliseconds(), wait.table, wait.mode, wait.at.Sub(began).Seconds(), release.migrationAt(wait.at))
		}
		if wait.waited > *rehearseLongest {
			t.Errorf("%s (%s) waited %s during %s, want at most %s", wait.table, wait.mode, wait.waited, release.migrationAt(wait.at), *rehearseLongest)
		}
	}
}

var lostTry = regexp.MustCompile(`after its pause.* migration=(\S+) `)

func reportMigrations(t *testing.T, release watchedRelease, began time.Time, logged string) {
	t.Helper()
	tries := map[string]int{}
	for _, try := range lostTry.FindAllStringSubmatch(logged, -1) {
		version, _, _ := strings.Cut(try[1], "_")
		tries[version]++
	}
	type timed struct {
		version string
		took    time.Duration
	}
	var all []timed
	for _, commit := range release.commits {
		all = append(all, timed{strconv.Itoa(commit.version), commit.at.Sub(began)})
		began = commit.at
	}
	slices.SortStableFunc(all, func(a, b timed) int { return cmp.Compare(b.took, a.took) })
	for _, migration := range all[:min(len(all), 10)] {
		t.Logf("   slowest: %6d ms %s, tries lost %d", migration.took.Milliseconds(), migration.version, tries[migration.version])
	}
}

type lockedLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func captureWarnings(t *testing.T) func() string {
	t.Helper()
	var log lockedLog
	earlier := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(earlier) })
	return func() string {
		log.mu.Lock()
		defer log.mu.Unlock()
		return log.text.String()
	}
}

// startSlowVacuum gives events dead rows and an autovacuum that takes long over them, and waits until it runs.
func startSlowVacuum(t *testing.T, ctx context.Context, s *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, published_at)
			select '` + rehearsedProject + `-1', 1000000 + n, 'child.status', '{"kind":"session","id":"rehearsal"}', jsonb_build_object('body', repeat(md5(n::text), 40)), false, now()
			from generate_series(1, 40000) n`,
		`delete from events where issue_key = '` + rehearsedProject + `-1' and seq % 2 = 0 and seq > 1000000`,
		`alter table events set (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 1, autovacuum_vacuum_cost_delay = 100, autovacuum_vacuum_cost_limit = 1)`,
		`alter system set autovacuum_naptime = '1s'`,
		`select pg_reload_conf()`,
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", strings.Fields(statement)[0], err)
		}
	}
	testwait.Until(t, "an autovacuum to work on events", func() (string, bool) {
		rows, err := s.Pool.Query(ctx, `select query from pg_stat_activity where backend_type = 'autovacuum worker' and datname = current_database()`)
		if err != nil {
			t.Fatal(err)
		}
		queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(queries, "; "), slices.ContainsFunc(queries, func(query string) bool {
			return strings.Contains(query, "VACUUM") && strings.HasSuffix(query, "public.events")
		})
	})
}
