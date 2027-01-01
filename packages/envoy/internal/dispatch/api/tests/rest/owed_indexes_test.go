//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const indexBuildFailedLine = "dispatch: an index build failed"

func markedIndexBuild(index, on string) string {
	return "-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";"
}

func owingStores(t *testing.T, files map[string]string, opts ...store.OpenOption) (earlier, later *store.Store) {
	t.Helper()
	earlier = storetest.Open(t)
	return earlier, owingStoreAt(t, earlier.Pool.Config().ConnString(), files, opts...)
}

func owingStoreAt(t *testing.T, databaseURL string, files map[string]string, opts ...store.OpenOption) *store.Store {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, text := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(text)}
	}
	later, err := store.Open(context.Background(), databaseURL,
		append([]store.OpenOption{store.WithLargeTableBytes(1), store.WithExtraMigrations(fsys)}, opts...)...)
	if err != nil {
		t.Fatalf("open the later build's store: %v", err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the later build's pool to come back, so the pool closes", later.Pool.Close)
	})
	if err := later.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the later build's set: %v", err)
	}
	return later
}

func owedHoursAgo(t *testing.T, database *store.Store, version int64, hours int) time.Time {
	t.Helper()
	ctx := context.Background()
	var applied time.Time
	if err := database.Pool.QueryRow(ctx, `update schema_migrations set applied_at = now() - make_interval(hours => $2)
		where version = $1 returning applied_at`, version, hours).Scan(&applied); err != nil {
		t.Fatalf("move the applied_at of %d back %d hours: %v", version, hours, err)
	}
	if _, err := database.Pool.Exec(ctx, `update index_build_declarations set owed_since = $2 where version = $1`, version, applied); err != nil {
		t.Fatalf("move the owed_since of %d's declaration back %d hours: %v", version, hours, err)
	}
	return applied
}

func attrOf(record slog.Record, key string) (slog.Value, bool) {
	var value slog.Value
	var found bool
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == key {
			value, found = attr.Value, true
			return false
		}
		return true
	})
	return value, found
}

func linesFor(lines []slog.Record, index string) []slog.Record {
	var of []slog.Record
	for _, line := range lines {
		if value, ok := attrOf(line, "index"); ok && value.String() == index {
			of = append(of, line)
		}
	}
	return of
}

type ownedBuild = func(context.Context, func(store.IndexName) bool, []store.IndexName) ([]store.IndexName, error)

func recordedBuild(database *store.Store) (build ownedBuild, lasts <-chan []store.IndexName) {
	calls := make(chan []store.IndexName, 16)
	return func(ctx context.Context, leftAlone func(store.IndexName) bool, last []store.IndexName) ([]store.IndexName, error) {
		calls <- slices.Clone(last)
		return database.BuildOwedIndexes(ctx, leftAlone, last)
	}, calls
}

func startOwedIndexBuild(t *testing.T, fake *clocktest.Fake, build ownedBuild, retry time.Duration, serving <-chan struct{}) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		platform.RunOwedIndexBuildOnForTest(ctx, fake, build, retry, serving)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the owed index build's loop to end with the test", done)
	})
}

func startOverdueCheck(t *testing.T, fake *clocktest.Fake, database *store.Store, every, after time.Duration) (stop func()) {
	t.Helper()
	return startOverdueCheckOn(t, fake, database.SettleFirstTries, platform.OwedIndexBuildReadsForTest(database), every, after)
}

func startOverdueCheckOn(t *testing.T, fake *clocktest.Fake, settle func(context.Context) error, reads []func(context.Context) ([]store.OwedIndex, error), every, after time.Duration) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		platform.RunIndexBuildOverdueCheckOnForTest(ctx, fake, settle, reads, every, after)
	}()
	stop = func() {
		cancel()
		testwait.Receive(t, "the overdue check to end", done)
	}
	testcleanup.Add(t, stop)
	return stop
}

// A unique owed build over rows that share its key fails for good: the loop writes the failed line
// once, with the index and its table as schema.name, SQLSTATE 23505 and the error, runs its next
// round at once, and builds that index no more: on a fake clock moved through three retries it
// writes no second failed line and starts no second build, so one building line names the index.
// The failed build left no INVALID index.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestTheOwedIndexBuildWritesTheFailedLineOnceAndLeavesTheIndexAlone(t *testing.T) {
	_, later := owingStores(t, uniqueOwedBuild)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	fake.AwaitArmed(t, "the loop's wait after the failed round and the round it ran at once", 1)
	for range 3 {
		fake.Advance(retry)
		fake.AwaitArmed(t, "the loop's wait after a later round", 1)
	}
	for round := 1; round <= 5; round++ {
		testwait.Receive(t, fmt.Sprintf("round %d's call", round), lasts)
	}
	select {
	case last := <-lasts:
		t.Fatalf("the loop ran a sixth round (last %q); want the failed round, the one at once and three retries", last)
	default:
	}
	failed := requireOneUniqueFailedLine(t, records, "the unique build")
	if value, ok := attrOf(failed, "error"); !ok || !store.ReadSQLState(errorOf(value)).Is(pgerrcode.UniqueViolation) {
		t.Errorf("the failed line's error is %v (present %t); want the build's SQLSTATE 23505", value, ok)
	}
	if building := linesFor(apitest.LinesOf(records, slog.LevelInfo, "dispatch: building an owed index"), "public.u.k"); len(building) != 1 {
		t.Errorf("%d building lines name public.u.k; want 1", len(building))
	}
	if found, _ := apitest.IndexStands(t, later, `"u.k"`); found {
		t.Error("an INVALID u.k stands after the loop's rounds; want the failed build's index dropped")
	}
}

// A failure no retry fixes that carries no SQLSTATE, as the runner's refusal of a relation of the
// index's name, writes the failed line with an empty sqlstate, and the round the loop runs at once
// after it leaves that index alone. The rounds are the test's own, so the loop meets that failure
// with no database.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestTheOwedIndexBuildWritesAnEmptySQLStateForAFailureThatCarriesNone(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	refusal := errors.New("a relation of the index's name stands that is not the index the build would make")
	leftAlone := make(chan bool, 2)
	calls := 0
	ibX := store.IndexName{Schema: "public", Index: "ib_x"}
	build := func(_ context.Context, alone func(store.IndexName) bool, _ []store.IndexName) ([]store.IndexName, error) {
		calls++
		leftAlone <- alone(ibX)
		if calls == 1 {
			return nil, &store.IndexBuildFailure{Index: ibX, Table: "public.t", Err: refusal}
		}
		return nil, nil
	}
	fake := clocktest.New(time.Now())
	serving := make(chan struct{})
	close(serving)
	startOwedIndexBuild(t, fake, build, time.Minute, serving)
	fake.AwaitArmed(t, "the loop's wait after the failed round and the round it ran at once", 1)
	first := testwait.Receive(t, "the failed round", leftAlone)
	second := testwait.Receive(t, "the round run at once", leftAlone)
	if first || !second {
		t.Errorf("the failed round left public.ib_x alone %t and the round after it %t; want false, then true", first, second)
	}
	failed := apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine)
	if len(failed) != 1 {
		t.Fatalf("the loop wrote %d failed lines; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "sqlstate"); !ok || value.Kind() != slog.KindString || value.String() != "" {
		t.Errorf("the failed line's sqlstate is %v (present %t); want an empty string", value, ok)
	}
	if value, ok := attrOf(failed[0], "error"); !ok || !errors.Is(errorOf(value), refusal) {
		t.Errorf("the failed line's error is %v (present %t); want the refusal", value, ok)
	}
}

// A stop that ends the drop of the INVALID index a failed build left still gets the failed line:
// the store classifies the failure while ctx is live and returns it once the stop has ended that
// drop, and the loop writes the line before it ends. The test's round returns its failure only
// after the test stops the loop, as such a round does.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestTheOwedIndexBuildWritesTheFailedLineOfARoundTheStopEnds(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ibX := store.IndexName{Schema: "public", Index: "ib_x"}
	inRound := make(chan struct{})
	build := func(ctx context.Context, _ func(store.IndexName) bool, _ []store.IndexName) ([]store.IndexName, error) {
		close(inRound)
		<-ctx.Done()
		return nil, &store.IndexBuildFailure{Index: ibX, Table: "public.t", Err: errors.New("the test's build fails for good")}
	}
	stop, done := stoppableOwedIndexBuild(t, build)
	testwait.Receive(t, "the loop's first round", inRound)
	stop()
	testwait.Receive(t, "the loop to end once stopped", done)
	failed := apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine)
	if len(failed) != 1 {
		t.Fatalf("the loop wrote %d failed lines for the round the stop ended; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "index"); !ok || value.String() != "public.ib_x" {
		t.Errorf("the failed line's index is %v (present %t); want public.ib_x", value, ok)
	}
}

// A stop that lands once Postgres has answered an owed build with a failure no retry fixes, while
// the runner restores the build session's settings, still gets the failed line: the job waits for
// that restore, which the stop does not end, and tells the failure it received. The test's proxy
// holds the first message the build's session sends after u.k's statement, which fails with
// SQLSTATE 23505: the first statement of that restore. The test stops the loop, then lets the
// restore through, and the loop writes one failed line, with SQLSTATE 23505, before it ends.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestTheOwedIndexBuildWritesTheFailedLineOfAnAnswerTheStopFollows(t *testing.T) {
	later, proxy := proxiedOwingStore(t, uniqueOwedBuild)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	proxy.afterStatement.arm(uniqueOwedStatement)
	stop, done := stoppableOwedIndexBuild(t, later.BuildOwedIndexes)
	testwait.Receive(t, "the proxy to hold the first message the build's session sends after its statement", proxy.afterStatement.held)
	stop()
	close(proxy.afterStatement.released)
	testwait.Receive(t, "the loop to end once stopped", done)
	requireOneUniqueFailedLine(t, records, "the build the stop followed")
}

// A stop that lands after Postgres has sent an owed build's error and before its ReadyForQuery,
// while pgx holds the error and the statement has not returned, still gets the failed line: the
// build outlives the job, and once its statement returns a failure no retry fixes, the store
// writes that failure's line. The test's proxy holds the ReadyForQuery after u.k's SQLSTATE 23505;
// the test stops the loop, which ends while that message is held, then lets it through, and the
// ERROR line that follows is the one failed line, with SQLSTATE 23505.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the build's lines.
func TestAnOwedBuildThatOutlivesTheStopWritesTheFailedLineOfItsError(t *testing.T) {
	later, proxy := proxiedOwingStore(t, uniqueOwedBuild)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	proxy.readyAfterError.arm(uniqueOwedStatement)
	stop, done := stoppableOwedIndexBuild(t, later.BuildOwedIndexes)
	testwait.Receive(t, "the proxy to hold the ReadyForQuery after the build's error", proxy.readyAfterError.held)
	stop()
	testwait.Receive(t, "the loop to end while the build's ReadyForQuery is held, the build outliving it", done)
	close(proxy.readyAfterError.released)
	testwait.Until(t, "an ERROR line once the outlived build's statement returns", func() (struct{}, bool) {
		return struct{}{}, slices.ContainsFunc(records.Records(), func(record slog.Record) bool { return record.Level == slog.LevelError })
	})
	requireOneUniqueFailedLine(t, records, "the build that outlived the stop")
}

//nolint:paralleltest // logtest.SetDefault changes the process logger.
func TestAnOwedBuildReportsItsErrorBeforeReadyForQueryOrRestore(t *testing.T) {
	later, proxy := proxiedOwingStore(t, uniqueOwedBuild)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	proxy.readyAfterError.arm(uniqueOwedStatement)
	stop, done := stoppableOwedIndexBuild(t, later.BuildOwedIndexes)
	defer stop()
	defer func() {
		select {
		case <-proxy.readyAfterError.released:
		default:
			close(proxy.readyAfterError.released)
		}
	}()
	testwait.Receive(t, "the error's ReadyForQuery to be held", proxy.readyAfterError.held)
	testwait.Until(t, "the permanent error's failed line while ReadyForQuery is held", func() (bool, bool) {
		found := len(apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine)) != 0
		return found, found
	})
	failed := requireOneUniqueFailedLine(t, records, "the error before ReadyForQuery")
	if failure, ok := attrOf(failed, "error"); !ok {
		t.Fatal("the failed line has no error")
	} else {
		err, ok := failure.Any().(error)
		pgErr := store.ReadSQLState(err).PgError()
		if !ok || pgErr == nil || pgErr.Detail == "" || !strings.Contains(err.Error(), pgErr.Detail) {
			t.Errorf("the failed line's error %v lost the duplicate key's detail", failure)
		}
		if !strings.Contains(fmt.Sprint(err), "delete or change the rows that share a key") {
			t.Errorf("the failed line's error %v lost the duplicate-key remedy", failure)
		}
	}
	stop()
	testwait.Receive(t, "the stopped build loop", done)
	close(proxy.readyAfterError.released)
}

var uniqueOwedBuild = map[string]string{
	"29991231000001_u.up.sql":   "create table u (k integer); insert into u select generate_series(1, 4000); insert into u values (1)",
	"29991231000002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists \"u.k\" on u (k);",
}

const uniqueOwedStatement = `create unique index concurrently if not exists "u.k"`

func proxiedOwingStore(t *testing.T, files map[string]string) (*store.Store, *postgresProxy) {
	t.Helper()
	earlier := storetest.Open(t)
	proxy := newPostgresProxy(t, earlier)
	proxied, err := url.Parse(earlier.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("read the test database's URL: %v", err)
	}
	proxied.Host = proxy.listener.Addr().String()
	query := proxied.Query()
	query.Del("port")
	query.Del("host")
	query.Del("hostaddr")
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()
	return owingStoreAt(t, proxied.String(), files), proxy
}

func stoppableOwedIndexBuild(t *testing.T, build ownedBuild) (func(), <-chan struct{}) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	serving := make(chan struct{})
	close(serving)
	done := make(chan struct{})
	go func() {
		defer close(done)
		platform.RunOwedIndexBuildOnForTest(ctx, clocktest.New(time.Now()), build, time.Minute, serving)
	}()
	return stop, done
}

func requireOneUniqueFailedLine(t *testing.T, records *logtest.Recorder, of string) slog.Record {
	t.Helper()
	failed := apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine)
	if len(failed) != 1 {
		t.Fatalf("%d failed lines were written for %s; want 1", len(failed), of)
	}
	want := map[string]string{"index": "public.u.k", "table": "public.u", "sqlstate": "23505"}
	for key, value := range want {
		if got, ok := attrOf(failed[0], key); !ok || got.String() != value {
			t.Errorf("the failed line's %s is %v (present %t); want %q", key, got, ok, value)
		}
	}
	return failed[0]
}

func TestTheOwedIndexBuildStartsOnceTheProcessServes(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, stop := context.WithCancel(context.Background())
		serving, done := make(chan struct{}), make(chan struct{})
		builds := 0
		build := func(context.Context, func(store.IndexName) bool, []store.IndexName) ([]store.IndexName, error) {
			builds++
			return nil, nil
		}
		go func() {
			defer close(done)
			platform.RunOwedIndexBuildOnForTest(ctx, clock.Real(), build, time.Minute, serving)
		}()
		testwait.Idle(t, 24*time.Hour, "the loop's own retry is a minute, so a timer of its that could start it before the process serves fires within the day")
		if builds != 0 {
			t.Fatalf("the loop called its build %d times in the day before the process served, want none", builds)
		}
		close(serving)
		synctest.Wait()
		if builds != 1 {
			t.Errorf("the loop called its build %d times once the process served, want its first round at once", builds)
		}
		stop()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("the loop still runs once it was stopped")
		}
	})
}

// The loop's first round finds the job's key held by another session and writes the wait at INFO
// with why; once the key is free, the round after the fake clock passes retry builds the owed
// index.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestTheOwedIndexBuildTriesAgainUntilTheKeyIsFree(t *testing.T) {
	_, later := owingStores(t, map[string]string{
		"29991231000001_s.up.sql":   "create table s (k integer); insert into s select generate_series(1, 10)",
		"29991231000002_s_k.up.sql": markedIndexBuild("s_k", "s (k)"),
	})
	ctx := context.Background()
	holder := apitest.ConnectOwn(t, later)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.OwedIndexLockKey); err != nil {
		t.Fatalf("hold the owed build's key: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	testwait.Receive(t, "the first round", lasts)
	fake.AwaitArmed(t, "the loop's wait after the round the held key turned away", 1)
	waits := apitest.LinesOf(records, slog.LevelInfo, platform.OwedIndexBuildWaitsLineForTest)
	if len(waits) != 1 {
		t.Fatalf("the loop wrote %d wait lines after the held round; want 1", len(waits))
	}
	if why, ok := attrOf(waits[0], "why"); !ok || !errors.Is(errorOf(why), store.ErrOwedIndexBuildHeld) {
		t.Errorf("the wait line's why is %v (present %t); want store.ErrOwedIndexBuildHeld", why, ok)
	}
	if found, _ := apitest.IndexStands(t, later, "s_k"); found {
		t.Fatal("s_k stands after the held round; want nothing built")
	}
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.OwedIndexLockKey).Scan(&freed); err != nil || !freed {
		t.Fatalf("let the key go: %t, %v", freed, err)
	}
	fake.Advance(retry)
	testwait.Receive(t, "the round after the retry", lasts)
	fake.AwaitArmed(t, "the loop's wait after the round that built", 1)
	if found, valid := apitest.IndexStands(t, later, "s_k"); !found || !valid {
		t.Fatalf("s_k found %t, valid %t after the round once the key was free; want it valid", found, valid)
	}
}

type jobLockWait struct {
	pid      uint32
	relation string
}

func awaitJobLockWait(t *testing.T, database *store.Store) jobLockWait {
	t.Helper()
	return testwait.Until(t, "the owed build's session to wait for a relation lock", func() (jobLockWait, bool) {
		var wait jobLockWait
		err := database.Pool.QueryRow(context.Background(), `select pid, (select l.relation::regclass::text from pg_locks l
				where l.pid = pg_stat_activity.pid and l.locktype = 'relation' and not l.granted limit 1)
			from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("relation"),
			store.IndexBuildApplication).Scan(&wait.pid, &wait.relation)
		return wait, err == nil
	})
}

// A retryable failure is written at WARN and tried again after retry, its index built after the
// others until a round builds it. H holds a and b in share mode, so each build waits for its table
// lock with no bound, and at each wait the test cancels the job's session (SQLSTATE 57014) or ends
// it (57P01), neither a permanent class; the build's lock bound is a store field this package
// cannot reach. The first round meets a_k, in version order; the second, with a_k last, meets b_k;
// the third, with [a_k, b_k] last, meets a_k; so the fourth is given [b_k, a_k] last and, H
// committed, builds b_k first and then a_k; the fifth is given no last. Each ended round wrote one
// WARN line with the retry's error, and no round wrote a failed line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestARetryableOwedBuildFailureIsLoggedAtWarnAndTriedAgain(t *testing.T) {
	_, later := owingStores(t, map[string]string{
		"29991231000001_tables.up.sql": "create table a (k integer); insert into a select generate_series(1, 10); create table b (k integer); insert into b select generate_series(1, 10)",
		"29991231000002_a_k.up.sql":    markedIndexBuild("a_k", "a (k)"),
		"29991231000003_b_k.up.sql":    markedIndexBuild("b_k", "b (k)"),
	})
	ctx := context.Background()
	holder := apitest.ConnectOwn(t, later)
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Exec(ctx, "lock table a, b in share mode"); err != nil {
		t.Fatalf("H's lock of a and b: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, retry, serving)
	aK, bK := store.IndexName{Schema: "public", Index: "a_k"}, store.IndexName{Schema: "public", Index: "b_k"}
	for round, want := range []struct {
		last       []store.IndexName
		table      string
		end, state string
	}{
		{nil, "a", "pg_cancel_backend", pgerrcode.QueryCanceled},
		{[]store.IndexName{aK}, "b", "pg_terminate_backend", pgerrcode.AdminShutdown},
		{[]store.IndexName{aK, bK}, "a", "pg_cancel_backend", pgerrcode.QueryCanceled},
	} {
		if round > 0 {
			fake.Advance(retry)
		}
		if last := testwait.Receive(t, fmt.Sprintf("round %d's call", round+1), lasts); !slices.Equal(last, want.last) {
			t.Fatalf("round %d was given last %q; want %q", round+1, last, want.last)
		}
		wait := awaitJobLockWait(t, later)
		if wait.relation != want.table {
			t.Fatalf("round %d's build waits to lock %s; want %s", round+1, wait.relation, want.table)
		}
		if _, err := later.Pool.Exec(ctx, "select "+want.end+"($1)", wait.pid); err != nil {
			t.Fatalf("%s of the job's session %d: %v", want.end, wait.pid, err)
		}
		fake.AwaitArmed(t, fmt.Sprintf("the loop's wait after round %d", round+1), 1)
		warned := apitest.LinesOf(records, slog.LevelWarn, platform.OwedIndexBuildRetryLineForTest)
		if len(warned) != round+1 {
			t.Fatalf("after round %d the loop wrote %d WARN lines; want %d", round+1, len(warned), round+1)
		}
		value, _ := attrOf(warned[round], "error")
		var retried *store.OwedIndexRetry
		if !errors.As(errorOf(value), &retried) || retried.Index != (store.IndexName{Schema: "public", Index: want.table + "_k"}) || !store.ReadSQLState(retried).Is(want.state) {
			t.Fatalf("round %d's WARN line has the error %v; want the *store.OwedIndexRetry of public.%s_k with SQLSTATE %s", round+1, value, want.table, want.state)
		}
	}
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(retry)
	if last := testwait.Receive(t, "round 4's call", lasts); !slices.Equal(last, []store.IndexName{bK, aK}) {
		t.Fatalf("round 4 was given last %q; want [public.b_k public.a_k]", last)
	}
	fake.AwaitArmed(t, "the loop's wait after round 4", 1)
	fake.Advance(retry)
	if last := testwait.Receive(t, "round 5's call", lasts); len(last) != 0 {
		t.Fatalf("round 5 was given last %q; want none, since round 4 built both", last)
	}
	fake.AwaitArmed(t, "the loop's wait after round 5", 1)
	var started []string
	for _, line := range apitest.LinesOf(records, slog.LevelInfo, "dispatch: building an owed index") {
		value, _ := attrOf(line, "index")
		started = append(started, value.String())
	}
	if want := []string{"public.a_k", "public.b_k", "public.a_k", "public.b_k", "public.a_k"}; !slices.Equal(started, want) {
		t.Errorf("the job started builds of %q; want %q", started, want)
	}
	for _, index := range []string{"a_k", "b_k"} {
		if found, valid := apitest.IndexStands(t, later, index); !found || !valid {
			t.Errorf("%s found %t, valid %t after round 4; want it valid", index, found, valid)
		}
	}
	if failed := apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine); len(failed) != 0 {
		t.Errorf("the loop wrote %d failed lines; want none", len(failed))
	}
}

// A cut of the network between the job and Postgres while a build runs is no failure of the index:
// the round writes one WARN line and no failed line. Postgres goes on with the statement, whose
// session keeps the job's key, so the job's next rounds find the key held or the index built, and
// a_k is valid once H, whose lock the build waits for, has committed.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the loop's lines.
func TestAnOwedBuildWhoseConnectionIsCutIsLoggedAtWarnAndBuilt(t *testing.T) {
	later, proxy := proxiedOwingStore(t, map[string]string{
		"29991231000001_a.up.sql":   "create table a (k integer); insert into a select generate_series(1, 10)",
		"29991231000002_a_k.up.sql": markedIndexBuild("a_k", "a (k)"),
	})
	ctx := testwait.Context(t)
	config := later.Pool.Config().ConnConfig.Copy()
	config.DialFunc = proxy.dialPostgres
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect H beside the proxy: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	h, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Exec(ctx, "lock table a in share mode"); err != nil {
		t.Fatalf("H's lock of a: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	serving := make(chan struct{})
	close(serving)
	build, lasts := recordedBuild(later)
	startOwedIndexBuild(t, fake, build, time.Minute, serving)
	testwait.Receive(t, "round 1's call", lasts)
	awaitJobLockWait(t, later)
	proxy.cut()
	fake.AwaitArmed(t, "the loop's wait after the round whose connection was cut", 1)
	warned := apitest.LinesOf(records, slog.LevelWarn, platform.OwedIndexBuildRetryLineForTest)
	if len(warned) != 1 {
		t.Fatalf("the round whose connection was cut wrote %d WARN lines; want 1", len(warned))
	}
	value, _ := attrOf(warned[0], "error")
	var retried *store.OwedIndexRetry
	if !errors.As(errorOf(value), &retried) || retried.Index.String() != "public.a_k" {
		t.Errorf("the WARN line has the error %v; want the *store.OwedIndexRetry of public.a_k", value)
	}
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "a_k to be valid once H has committed", func() (struct{}, bool) {
		var valid bool
		err := holder.QueryRow(ctx, "select indisvalid from pg_index where indexrelid = to_regclass('a_k')").Scan(&valid)
		return struct{}{}, err == nil && valid
	})
	fake.Advance(time.Minute)
	testwait.Receive(t, "the round after the retry", lasts)
	fake.AwaitArmed(t, "the loop's wait after that round", 1)
	if failed := apitest.LinesOf(records, slog.LevelError, indexBuildFailedLine); len(failed) != 0 {
		t.Errorf("the loop wrote %d failed lines; want none", len(failed))
	}
}

func errorOf(value slog.Value) error {
	err, _ := value.Any().(error)
	return err
}

func requireOverdueLines(t *testing.T, records *logtest.Recorder, index, table string, since time.Time, building bool, want int, when string) {
	t.Helper()
	lines := linesFor(apitest.LinesOf(records, slog.LevelError, platform.IndexBuildOverdueLineForTest), index)
	if len(lines) != want {
		t.Fatalf("%s the check wrote %d overdue lines for %s; want %d", when, len(lines), index, want)
	}
	for _, line := range lines {
		if value, ok := attrOf(line, "table"); !ok || value.String() != table {
			t.Errorf("%s an overdue line of %s names the table %v; want %s", when, index, value, table)
		}
		if value, ok := attrOf(line, "owed_since"); !ok || value.Kind() != slog.KindTime || (!since.IsZero() && !value.Time().Equal(since)) {
			t.Errorf("%s an overdue line of %s has owed_since %v; want %v", when, index, value, since)
		}
		if value, ok := attrOf(line, "building"); !ok || value.Kind() != slog.KindBool || value.Bool() != building {
			t.Errorf("%s an overdue line of %s has building %v; want %t", when, index, value, building)
		}
	}
}

// The check writes the overdue line at each read for each index owed past after: t1_k, owed 7
// hours, gets one line at the first read, with owed_since its version's applied_at and building
// false, and one more at the read after the fake clock moves an hour; t2_k, owed 1 hour, gets none;
// t3_k, owed 7 hours, whose build another session holds in its table scan, gets one at each read
// with building true.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckWritesTheOverdueLineAtEachRead(t *testing.T) {
	_, later := owingStores(t, map[string]string{
		"29991231000001_tables.up.sql": `create table t1 (k integer); insert into t1 select generate_series(1, 10);
			create table t2 (k integer); insert into t2 select generate_series(1, 10);
			create table t3 (id integer); insert into t3 select generate_series(1, 6000)`,
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
		"29991231000003_t2_k.up.sql": markedIndexBuild("t2_k", "t2 (k)"),
		"29991231000004_t3_k.up.sql": markedIndexBuild("t3_k", "t3 (id)"),
	})
	t1Since := owedHoursAgo(t, later, 29991231000002, 7)
	owedHoursAgo(t, later, 29991231000003, 1)
	owedHoursAgo(t, later, 29991231000004, 7)
	apitest.StartPartialIndexScan(t, later, "t3_k", "t3")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, later, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", t1Since, false, 1, "at the first read")
	requireOverdueLines(t, records, "public.t2_k", "public.t2", time.Time{}, false, 0, "at the first read")
	requireOverdueLines(t, records, "public.t3_k", "public.t3", time.Time{}, true, 1, "at the first read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", t1Since, false, 2, "at the second read")
	requireOverdueLines(t, records, "public.t2_k", "public.t2", time.Time{}, false, 0, "at the second read")
	requireOverdueLines(t, records, "public.t3_k", "public.t3", time.Time{}, true, 2, "at the second read")
}

// A failed read is written at ERROR with its error, the other read's lines are still written, and
// the check goes on: the test fails the first read of the declarations, so the first read writes
// the read's failed line and, from the owed set, the overdue line of t1_k, owed 7 hours; the read
// after the fake clock moves an hour writes t1_k's line again and no failed line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckGoesOnAfterAFailedRead(t *testing.T) {
	_, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	readFailure := errors.New("the test's reader fails the first read of the declarations")
	declared := 0
	reads := []func(context.Context) ([]store.OwedIndex, error){later.OwedIndexes, func(ctx context.Context) ([]store.OwedIndex, error) {
		declared++
		if declared == 1 {
			return nil, readFailure
		}
		return later.DeclaredIndexes(ctx)
	}}
	fake := clocktest.New(time.Now())
	startOverdueCheckOn(t, fake, later.SettleFirstTries, reads, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its failed read", 1)
	failed := apitest.LinesOf(records, slog.LevelError, platform.OwedIndexReadFailedLineForTest)
	if len(failed) != 1 {
		t.Fatalf("the check wrote %d read failed lines after the failed read; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "error"); !ok || !errors.Is(errorOf(value), readFailure) {
		t.Errorf("the read failed line's error is %v (present %t); want the reader's", value, ok)
	}
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "after the failed read of the declarations")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 2, "after the second read")
	if failed := apitest.LinesOf(records, slog.LevelError, platform.OwedIndexReadFailedLineForTest); len(failed) != 1 {
		t.Errorf("the check wrote %d read failed lines after the second read; want 1", len(failed))
	}
}

// A clean-up of the first-try rows that fails is logged and hides no declaration: the test refuses
// the delete of a built index's first-try row, 7 hours old, and the earlier build's check, whose set
// lacks t1_k's migration, still writes the overdue line of t1_k from its declaration, which is 7
// hours old too, and none of the built index.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckReportsADeclarationBesideAFailedCleanUp(t *testing.T) {
	earlier, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql": `create table t1 (k integer); insert into t1 select generate_series(1, 10);
			create index t1_built on t1 (k);
			insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values (0, 'public', 't1', 't1_built', now() - interval '7 hours');
			create function refuse_clean_up() returns trigger language plpgsql as $$ begin raise exception 'the test refuses the clean-up'; end $$;
			create trigger refuse_clean_up before delete on index_build_declarations for each row execute function refuse_clean_up()`,
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, earlier, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its first read", 1)
	failed := apitest.LinesOf(records, slog.LevelError, platform.FirstTriesUnsettledLineForTest)
	if len(failed) != 1 {
		t.Fatalf("the check wrote %d lines of the refused clean-up; want 1", len(failed))
	}
	if value, ok := attrOf(failed[0], "error"); !ok || errorOf(value) == nil || !strings.Contains(errorOf(value).Error(), "the test refuses the clean-up") {
		t.Errorf("the line's error is %v (present %t); want the clean-up's", value, ok)
	}
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "beside the refused clean-up")
	requireOverdueLines(t, records, "public.t1_built", "public.t1", time.Time{}, false, 0, "beside the refused clean-up")
}

// A database no migration run of this build has reached has no index_build_declarations, as a
// step-on process finds it while it waits for its release prerequisites: the check reads no
// declaration and fails no read, and writes the overdue line of t1_k, owed 7 hours by the process's
// own set, at each of two reads.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckWithNoDeclarationsTableWritesItsOwnSetsLines(t *testing.T) {
	_, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	if _, err := later.Pool.Exec(context.Background(), "drop table index_build_declarations"); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, later, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "at the first read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 2, "at the second read")
	if failed := apitest.LinesOf(records, slog.LevelError, platform.OwedIndexReadFailedLineForTest); len(failed) != 0 {
		t.Errorf("the check wrote %d read failed lines with no declarations table; want none: %v", len(failed), failed)
	}
}

// An earlier build's check reports an index only a later build declared: the later build's step
// recorded t1_k as owed and declared it, and the earlier build's set lacks t1_k's migration, so
// its owed set does not hold it; with the declaration 7 hours old, the earlier build's check
// writes one overdue line at each of two reads. The later build's check, whose set owes t1_k and
// which reads its declaration too, writes one line at a read, not two.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckReportsADeclarationItsSetLacks(t *testing.T) {
	earlier, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	stop := startOverdueCheck(t, fake, earlier, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the earlier build's check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 1, "at the earlier build's first read")
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the earlier build's check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 2, "at the earlier build's second read")
	stop()
	laterFake := clocktest.New(time.Now())
	startOverdueCheck(t, laterFake, later, time.Hour, 6*time.Hour)
	laterFake.AwaitArmed(t, "the later build's check's wait after its first read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 3, "at the later build's first read")
}

// A declaration of an index the reading build retires writes no overdue line, though its row
// stands until the retirement deletes it: the later build's step declared t1_k, owed 7 hours, and
// a build that retires t1_k (store.WithRetiredIndexes) reads that row at each of two reads and
// reports nothing, and the row still stands after them.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckReportsNoDeclarationOfAnIndexItsBuildRetires(t *testing.T) {
	earlier, later := owingStores(t, map[string]string{
		"29991231000001_t1.up.sql":   "create table t1 (k integer); insert into t1 select generate_series(1, 10)",
		"29991231000002_t1_k.up.sql": markedIndexBuild("t1_k", "t1 (k)"),
	})
	since := owedHoursAgo(t, later, 29991231000002, 7)
	ctx := context.Background()
	retiring, err := store.Open(ctx, earlier.Pool.Config().ConnString(), store.WithRetiredIndexes("public.t1.t1_k"))
	if err != nil {
		t.Fatalf("open the store of a build that retires t1_k: %v", err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the retiring build's pool to come back, so the pool closes", retiring.Pool.Close)
	})
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	startOverdueCheck(t, fake, retiring, time.Hour, 6*time.Hour)
	fake.AwaitArmed(t, "the retiring build's check's wait after its first read", 1)
	fake.Advance(time.Hour)
	fake.AwaitArmed(t, "the retiring build's check's wait after its second read", 1)
	requireOverdueLines(t, records, "public.t1_k", "public.t1", since, false, 0, "after two reads of a build that retires it")
	var rows int
	if err := later.Pool.QueryRow(ctx, `select count(*) from index_build_declarations where schema = 'public' and index_name = 't1_k'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("index_build_declarations holds %d rows of t1_k after the retiring build's reads; want its 1 row still standing, since a read deletes nothing", rows)
	}
}

//nolint:paralleltest // logtest.SetDefault changes the process logger.
func TestTheOverdueCheckKeepsSchemaAndIndexIdentitySeparate(t *testing.T) {
	since := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	first := store.OwedIndex{
		OwableIndex: store.OwableIndex{Schema: "a.b", Table: "first", Index: "c"},
		OwedSince:   since, Age: 7 * time.Hour,
	}
	second := store.OwedIndex{
		OwableIndex: store.OwableIndex{Schema: "a", Table: "second", Index: "b.c"},
		OwedSince:   since, Age: 7 * time.Hour,
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	declared := store.OwedIndex{
		OwableIndex: store.OwableIndex{Schema: first.Schema, Table: first.Table, Index: first.Index},
		OwedSince:   since, Age: first.Age,
	}
	platform.WriteOverdueLinesForTest([]store.OwedIndex{first, second, declared}, 6*time.Hour)
	lines := apitest.LinesOf(records, slog.LevelError, platform.IndexBuildOverdueLineForTest)
	var tables []string
	for _, line := range lines {
		value, ok := attrOf(line, "table")
		if !ok {
			t.Fatal("the overdue line has no table")
		}
		tables = append(tables, value.String())
		if index, ok := attrOf(line, "index"); !ok || index.String() != "a.b.c" {
			t.Errorf("index field = %v, present %t; want the unchanged catalog display a.b.c", index, ok)
		}
	}
	slices.Sort(tables)
	if !slices.Equal(tables, []string{"a.b.first", "a.second"}) {
		t.Errorf("overdue tables = %q; want both distinct indexes once, including one also declared", tables)
	}
}

// TestAMeaningGraphPassLetsTheOwedIndexBuildGoFirst: with OWGR's partition awaiting its graphs and
// t_k owed for an hour, a pass of the meaning graph builds builds nothing and says at INFO that it
// waits for t_k. Once t_k is owed for 7 hours, longer than the overdue alert allows, each pass
// builds one graph and then says the same, so an index that never builds does not stop them.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestAMeaningGraphPassLetsTheOwedIndexBuildGoFirst(t *testing.T) {
	ctx := testwait.Context(t)
	_, database := owingStores(t, map[string]string{
		"29991231000001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"29991231000002_t_k.up.sql": markedIndexBuild("t_k", "t (k)"),
	})
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OWGR', 'Owed', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ hours, graphs int }{{1, 0}, {7, 1}, {7, 2}} {
		owedHoursAgo(t, database, 29991231000002, row.hours)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
		var waits int
		for _, line := range apitest.LinesOf(records, slog.LevelInfo, search.MeaningVectorIndexBuildDeferredLineForTest) {
			if why, ok := attrOf(line, "why"); ok && strings.Contains(why.String(), "public.t_k") {
				waits++
			}
		}
		if waits != 1 {
			t.Errorf("with t_k owed for %d hours the pass wrote %d lines that it waits for it, want 1", row.hours, waits)
		}
		var graphs int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index i join pg_class c on c.oid = i.indexrelid
			where i.indrelid = 'public.meaning_vectors_p_owgr'::regclass and i.indisvalid and c.relname like '%hnsw'`).Scan(&graphs); err != nil || graphs != row.graphs {
			t.Errorf("with t_k owed for %d hours OWGR has %d valid graphs (%v) after the pass, want %d", row.hours, graphs, err, row.graphs)
		}
	}
}

const meaningGraphQueue = "public.meaning_vectors_*_hnsw"

func meaningGraphsAwaited(t *testing.T, project string) (database *store.Store, graphs []string) {
	t.Helper()
	ctx := context.Background()
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range store.MeaningGraphKinds {
		graphs = append(graphs, store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(project), kind.Key))
	}
	return database, graphs
}

func ageFirstTries(t *testing.T, database *store.Store, hours int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update index_build_declarations
		set owed_since = owed_since - make_interval(hours => $1) where version = 0`, hours); err != nil {
		t.Fatal(err)
	}
}

// TestTheOverdueCheckNamesAQueueOfMeaningGraphsThatStandsStill: graphs wait, and none has its turn,
// since each pass finds another session holding the pass's key, or since no worker runs a pass. The
// first check writes a row for the queue. Its owed_since stays the same through every pass and every
// check, so once the queue has stood for 7 hours each check writes one overdue line, which names the
// queue. Once the graphs are built, the next check writes none.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckNamesAQueueOfMeaningGraphsThatStandsStill(t *testing.T) {
	for _, worker := range []bool{true, false} {
		t.Run(fmt.Sprintf("worker %t", worker), func(t *testing.T) {
			ctx := testwait.Context(t)
			database, _ := meaningGraphsAwaited(t, "QSTL")
			holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.MeaningVectorsIndexLockKeyForTest); err != nil {
				t.Fatal(err)
			}
			passes := func() {
				for range 3 {
					if worker {
						search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
					}
				}
			}
			since := func() (at time.Time) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select owed_since from index_build_declarations
					where version = 0 and 'public.' || index_name = $1`, meaningGraphQueue).Scan(&at); err != nil {
					t.Fatalf("read the queue's row: %v", err)
				}
				return at
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			passes()
			fake := clocktest.New(time.Now())
			startOverdueCheck(t, fake, database, time.Hour, 6*time.Hour)
			fake.AwaitArmed(t, "the check's wait after its first read", 1)
			check := func(which string) {
				t.Helper()
				fake.Advance(time.Hour)
				fake.AwaitArmed(t, "the check's wait after its "+which+" read", 1)
			}
			ageFirstTries(t, database, 5)
			first := since()
			passes()
			check("second")
			requireOverdueLines(t, records, meaningGraphQueue, "public.meaning_vectors", time.Time{}, false, 0, "after 5 hours")
			if at := since(); !at.Equal(first) {
				t.Fatalf("the queue's row moved from %s to %s after passes with no turn and a check", first, at)
			}
			ageFirstTries(t, database, 2)
			first = since()
			passes()
			check("third")
			requireOverdueLines(t, records, meaningGraphQueue, "public.meaning_vectors", first, false, 1, "after 7 hours")
			passes()
			check("fourth")
			requireOverdueLines(t, records, meaningGraphQueue, "public.meaning_vectors", first, false, 2, "one more hour on")
			if _, err := holder.Exec(ctx, "select pg_advisory_unlock_all()"); err != nil {
				t.Fatal(err)
			}
			if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
			check("fifth")
			requireOverdueLines(t, records, meaningGraphQueue, "public.meaning_vectors", first, false, 2, "once the graphs are built")
		})
	}
}

// TestTheOverdueCheckIsSilentWhileTheQueueOfMeaningGraphsMoves: one pass builds a project's graphs
// one after another, and each build waits for a snapshot of the test's own while 4 hours pass, so all
// together take 4 hours for each graph and none takes 6. The check at each of these waits writes no
// overdue line. Control: with a first try for every graph from the start of the pass, the graphs at
// the end of the queue get overdue lines while they wait for their turn.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckIsSilentWhileTheQueueOfMeaningGraphsMoves(t *testing.T) {
	for _, everyRowAtTheStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("every row at the start %t", everyRowAtTheStart), func(t *testing.T) {
			ctx := testwait.Context(t)
			database, graphs := meaningGraphsAwaited(t, "QMOV")
			if everyRowAtTheStart {
				for _, graph := range graphs {
					if _, err := database.Pool.Exec(ctx, `insert into index_build_declarations (version, schema, table_name, index_name, owed_since)
						values (0, 'public', 'meaning_vectors_p_qmov', $1, now())`, graph); err != nil {
						t.Fatal(err)
					}
				}
			}
			snapshot := func() (end func()) {
				t.Helper()
				conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { conn.Close(context.Background()) })
				if _, err := conn.Exec(ctx, "begin isolation level repeatable read; select 1"); err != nil {
					t.Fatal(err)
				}
				return func() {
					if _, err := conn.Exec(ctx, "rollback"); err != nil {
						t.Fatal(err)
					}
				}
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			fake := clocktest.New(time.Now())
			startOverdueCheck(t, fake, database, time.Hour, 6*time.Hour)
			fake.AwaitArmed(t, "the check's wait after its first read", 1)
			end := snapshot()
			answered := make(chan error, 1)
			go func() {
				_, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
				answered <- err
			}()
			seen := map[string]bool{}
			for range graphs {
				building := testwait.UntilBeforeAnswer(t, "the next graph to wait for the snapshot", "BuildMeaningVectorIndexes", answered, func() (string, bool) {
					var name string
					err := database.Pool.QueryRow(ctx, `select c.relname from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
						where p.datname = current_database() and p.phase = 'waiting for old snapshots'`).Scan(&name)
					if err != nil && !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
					return name, name != "" && !seen[name]
				})
				seen[building] = true
				ageFirstTries(t, database, 4)
				fake.Advance(time.Hour)
				fake.AwaitArmed(t, "the check's wait after its read beside "+building, 1)
				next := snapshot()
				end()
				end = next
			}
			end()
			if err := testwait.Receive(t, "the pass to end", answered); err != nil {
				t.Fatal(err)
			}
			overdue := apitest.LinesOf(records, slog.LevelError, platform.IndexBuildOverdueLineForTest)
			if everyRowAtTheStart != (len(overdue) != 0) {
				t.Fatalf("the check wrote %d overdue lines while the queue moved, %v", len(overdue), overdue)
			}
		})
	}
}
