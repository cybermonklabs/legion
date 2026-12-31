package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// OwedIndexLockKey is the session-level advisory key BuildOwedIndexes holds, on the one connection
// its builds and drops run on, for as long as it builds: "OWEDIDXB" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process, or a second
// call, that finds it held builds nothing (ErrOwedIndexBuildHeld). Held on the builds' own
// connection, it outlives a process that stopped in mid-build, as SearchIndexLockKey does, so the
// next process leaves that build alone. A search or meaning vector index build, once it holds its
// own key, builds nothing where a session holds this key (ErrIndexBuildDeferred), and the job reads
// their keys only once it holds this key, so of two such builds one always finds the other and
// neither waits for the other's build; a meaning graph build's own key is MeaningGraphBuildsKey,
// which its backend holds past its process's end. A migration run's give-way requires this key or
// one of the other background tasks' keys (pgmigrate.Locking.GiveWayKeys). Two builds of a roll read
// the same key, so it never changes.
const OwedIndexLockKey int64 = 0x4F57454449445842

const owedIndexKeyName = "the owed index build's advisory lock"

// ErrOwedIndexBuildHeld is what BuildOwedIndexes answers, having built nothing, where another
// session holds OwedIndexLockKey: another process's job, or the backend of a build that outlived its
// process, which builds on to the build's end.
var ErrOwedIndexBuildHeld = errors.New("another session holds the owed index build's advisory lock (store.OwedIndexLockKey), so this process builds nothing now")

// ErrIndexBuildDeferred is what BuildOwedIndexes, BuildSearchIndexes and BuildMeaningVectorIndexes
// answer, joined to why, where they left an index for a later round: a search or meaning vector
// index build holds its key, a meaning graph build holds MeaningGraphBuildsKey, which holds back no
// other graph build, a session holds OwedIndexLockKey (for a search index build, by its read
// before the first drop or build of each index, and for a meaning vector index build, by its read
// before each build), the index retirement holds its key (for a search or a meaning vector index
// build), a session holds the key under which a process of the release before this one builds the
// index migrations it defers (for a search index build), another session builds a partial or expression index, by their
// earlier read or their read right before the build's statement, an index waits to be built that
// goes before the meaning graphs (GraphBuildBudget.OwedFirst), an index build of the owed
// index's table is in progress, the drop of its leftover was refused or timed out, an index of its
// name arrived after the job's earlier read, or the job's read of an index it leaves alone, or the
// drop of that index's leftover, fails in a way no retry fixes.
// Their other callers (cmd/dispatch-seed, cmd/dispatch-freeze-test, processestest, storetest) take
// it as any other failure: in their own databases no other session builds a partial index or holds
// OwedIndexLockKey.
var ErrIndexBuildDeferred = errors.New("an index build is deferred to a later round")

const (
	owedIndexBuildLockTimeout   = 2147483647 * time.Millisecond
	owedIndexBuildWatchInterval = time.Minute
)

const (
	owedIndexBuildingLine = "dispatch: building an owed index"
	owedIndexBuiltLine    = "dispatch: built an owed index"
	owedIndexHeldUpLine   = "dispatch: a session holds up an owed index build"
)

// OwedIndex is an index the store's set owes: an OwableIndex whose version schema_migrations
// records and of whose name the catalog reads no index on its table (pg_index.indrelid) as built
// (pgmigrate.BuiltIndexSQL), the test by which the job's build skips it: so a valid index of the
// name on another table hides no owed build, and neither does a valid index of a unique build's
// name that is not unique, each of which the job's build refuses. An index whose table a later
// migration dropped or renamed stays owed, and its build fails (SQLSTATE 42P01) as an
// IndexBuildFailure.
// OwedSince is the version's applied_at, and Age is now() less applied_at, on the database's clock.
// Building reports that pg_stat_progress_create_index lists a build of the index on its table
// (relid) in the current database.
type OwedIndex struct {
	OwableIndex
	OwedSince time.Time
	Age       time.Duration
	Building  bool
}

// IndexBuildFailure is an owed build's failure that no retry fixes: SQLSTATE class 22, 23, 42 or
// 54, 0A000, or the runner's refusal of a relation of the index's name that is not the index it
// would build (*pgmigrate.IndexNameTakenError), for which SQLState is the zero SQLState. A failure
// so classed of the job's read of the index's state, or of its drop of the index's INVALID leftover
// or that drop's last check, is one too, as is a statement whose table the job's session resolves
// to a relation other than the owed index's table, with the zero SQLState: in each, nothing was
// built. Table names the index's table as "schema.table", as the failed line writes it.
type IndexBuildFailure struct {
	Index    IndexName
	Table    string
	SQLState SQLState
	Err      error
	reported sync.Once
}

func (f *IndexBuildFailure) Error() string {
	return fmt.Sprintf("the build of the owed index %s on %s failed in a way no retry fixes: %v", f.Index, f.Table, f.Err)
}

func (f *IndexBuildFailure) Unwrap() error { return f.Err }

const indexBuildFailedLine = "dispatch: an index build failed"

// Report writes the failure's alert line at ERROR once, with its index, table, SQLSTATE and error.
// A received statement error is reported before ReadyForQuery or settings restore; the job's loop
// can report the same failure again without producing a second line.
func (f *IndexBuildFailure) Report() {
	f.reported.Do(func() {
		var sqlstate string
		if pgErr := f.SQLState.PgError(); pgErr != nil {
			sqlstate = pgErr.Code
		}
		slog.Error(indexBuildFailedLine, "index", f.Index.String(), "table", f.Table, "sqlstate", sqlstate, "error", f.Err)
	})
}

// OwedIndexRetry is an owed build's failure that a later round may not meet: a lock timeout, a
// cancel, a broken connection, any failure but an IndexBuildFailure. Index is also the index's
// identity for the loop's retry order.
type OwedIndexRetry struct {
	Index IndexName
	Err   error
}

func (e *OwedIndexRetry) Error() string {
	return fmt.Sprintf("the build of the owed index %s did not finish, and a later round tries it again: %v", e.Index, e.Err)
}

func (e *OwedIndexRetry) Unwrap() error { return e.Err }

type deferredIndexBuild struct{ reasons []error }

func (d deferredIndexBuild) Error() string {
	reasons := make([]string, len(d.reasons))
	for i, reason := range d.reasons {
		reasons[i] = reason.Error()
	}
	return ErrIndexBuildDeferred.Error() + ": " + strings.Join(reasons, "; ")
}

func (d deferredIndexBuild) Unwrap() []error {
	return append([]error{ErrIndexBuildDeferred}, d.reasons...)
}

type owedDeferral struct {
	index, why string
	err        error
}

func (d owedDeferral) Error() string {
	if d.err == nil {
		return d.index + ": " + d.why
	}
	return d.index + ": " + d.why + ": " + d.err.Error()
}

func (d owedDeferral) Unwrap() error { return d.err }

const partialIndexBuildsSQL = `select format('pid %s, %s', p.pid, coalesce(p.phase, 'phase unreadable'))
	from pg_stat_progress_create_index p left join pg_index i on i.indexrelid = p.index_relid
	where p.datid = (select oid from pg_database where datname = current_database())
	  and p.pid <> pg_backend_pid()
	  and (p.relid is null or i.indexrelid is null or i.indpred is not null or i.indexprs is not null)`

var partialIndexBuildsBesideGraphsSQL = partialIndexBuildsSQL + `
	  and not exists (select from pg_locks l where l.pid = p.pid and ` + pgmigrate.AdvisoryKeyHeld("l", strconv.FormatInt(MeaningGraphBuildsKey, 10)) + `)`

func deferToPartialIndexBuilds(ctx context.Context, conn *pgx.Conn) error {
	return deferToPartialBuildsOf(ctx, conn, partialIndexBuildsSQL)
}

func deferToPartialBuildsOf(ctx context.Context, conn *pgx.Conn, builds string) error {
	var building bool
	if err := conn.QueryRow(ctx, `select exists (`+builds+`)`).Scan(&building); err != nil {
		return fmt.Errorf("read whether another session builds a partial or expression index: %w", err)
	}
	if building {
		return deferredIndexBuild{reasons: []error{errors.New("another session of the database builds a partial or expression index, whose table scan this build's last wait would wait for")}}
	}
	return nil
}

func advisoryKeyHeldSQL(key string) string {
	return `exists (select from pg_locks l where l.database = (select oid from pg_database where datname = current_database())
		and ` + pgmigrate.AdvisoryKeyHeld("l", key) + `)`
}

type indexBuildKey struct {
	key  int64
	name string
}

var (
	owedIndexBuildKey           = indexBuildKey{OwedIndexLockKey, "the owed index build's key (store.OwedIndexLockKey)"}
	meaningVectorsIndexBuildKey = indexBuildKey{meaningVectorsIndexLockKey, "the meaning vector index build's key (the advisory key MVECIDXB)"}
	meaningGraphBuildsKey       = indexBuildKey{MeaningGraphBuildsKey, "the meaning graph builds' key (store.MeaningGraphBuildsKey)"}
	searchIndexBuildKey         = indexBuildKey{SearchIndexLockKey, "the search index build's key (store.SearchIndexLockKey)"}
	indexRetirementKey          = indexBuildKey{IndexRetirementLockKey, "the index retirement's key (store.IndexRetirementLockKey)"}
	deferredIndexBuildKey       = indexBuildKey{deferredIndexKey, "the deferred index builds' key of the release before this one (the advisory key INBOXIDX)"}
)

func indexBuildKeysWhere(ctx context.Context, conn *pgx.Conn, predicate string, keys []indexBuildKey) ([]indexBuildKey, error) {
	values := make([]int64, len(keys))
	for i, key := range keys {
		values[i] = key.key
	}
	var matched []int64
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(k), '{}') from unnest($1::bigint[]) k where `+predicate,
		pgx.QueryExecModeExec, values).Scan(&matched); err != nil {
		return nil, err
	}
	var found []indexBuildKey
	for _, key := range keys {
		if slices.Contains(matched, key.key) {
			found = append(found, key)
		}
	}
	return found, nil
}

func heldIndexBuildKeys(ctx context.Context, conn *pgx.Conn, keys ...indexBuildKey) ([]indexBuildKey, error) {
	held, err := indexBuildKeysWhere(ctx, conn, advisoryKeyHeldSQL("k"), keys)
	if err != nil {
		return nil, fmt.Errorf("read whether a session holds another index build's key: %w", err)
	}
	return held, nil
}

func deferToIndexBuildKeys(ctx context.Context, conn *pgx.Conn, keys ...indexBuildKey) error {
	held, err := heldIndexBuildKeys(ctx, conn, keys...)
	if err != nil {
		return err
	}
	return deferredOnKeys(held, "a session holds %s, and this build's last wait would wait for the snapshot of that session's statement")
}

func takeIndexBuildKeys(ctx context.Context, conn *pgx.Conn, keys ...indexBuildKey) ([]indexBuildKey, error) {
	refused, err := indexBuildKeysWhere(ctx, conn, "not pg_try_advisory_lock(k)", keys)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		taken, readErr := indexBuildKeysWhere(cleanup, conn, `exists (select from pg_locks l where l.pid = pg_backend_pid()
			and l.database = (select oid from pg_database where datname = current_database()) and `+pgmigrate.AdvisoryKeyHeld("l", "k")+`)`, keys)
		return taken, errors.Join(fmt.Errorf("take another index build's key: %w", err), readErr)
	}
	var taken []indexBuildKey
	for _, key := range keys {
		if !slices.Contains(refused, key) {
			taken = append(taken, key)
		}
	}
	return taken, deferredOnKeys(refused, "another session holds %s, which this build takes for as long as it builds, so that no build or drop under it queues a statement this build's last wait would wait for")
}

func deferredOnKeys(keys []indexBuildKey, format string) error {
	if len(keys) == 0 {
		return nil
	}
	reasons := make([]error, len(keys))
	for i, key := range keys {
		reasons[i] = fmt.Errorf(format, key.name)
	}
	return deferredIndexBuild{reasons: reasons}
}

var owedIndexOnTable = `left join pg_namespace n on n.nspname = w.schema
	left join pg_class t on t.relnamespace = n.oid and t.relname = w.table_name
	left join lateral (select ` + pgmigrate.BuiltIndexSQL("i", "w.unique_build") + ` as built,
			exists (select from pg_stat_progress_create_index p
				where p.datid = (select oid from pg_database where datname = current_database())
				  and p.relid = t.oid and p.index_relid = i.indexrelid) as building
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = t.oid and c.relname = w.index_name) x on true
	where not coalesce(x.built, false)`

var owedIndexesSQL = `select w.place, m.applied_at, (extract(epoch from now() - m.applied_at) * 1000000)::bigint,
		coalesce(x.building, false)
	from unnest($1::bigint[], $2::text[], $3::text[], $4::text[], $5::boolean[]) with ordinality as w (version, schema, table_name, index_name, unique_build, place)
	join public.` + versionTable + ` m on m.version = w.version
	` + owedIndexOnTable + `
	order by w.place`

// OwedIndexes reads the store's owed set (OwedIndex), in version order, over OwableIndexes on the
// shared pool. A database that no build has migrated owes none.
func (s *Store) OwedIndexes(ctx context.Context) ([]OwedIndex, error) {
	return s.owedIndexesOn(ctx, s.Pool)
}

func (s *Store) owedIndexesOn(ctx context.Context, q Queryer) ([]OwedIndex, error) {
	owable, err := s.OwableIndexes()
	if err != nil || len(owable) == 0 {
		return nil, err
	}
	if stands, err := runnerTableStands(ctx, q, "public."+versionTable); err != nil || !stands {
		return nil, err
	}
	versions, uniques := make([]int64, len(owable)), make([]bool, len(owable))
	schemas, tables, names := make([]string, len(owable)), make([]string, len(owable)), make([]string, len(owable))
	for i, index := range owable {
		versions[i], schemas[i], tables[i], names[i], uniques[i] = int64(index.Version), index.Schema, index.Table, index.Index, index.Unique
	}
	rows, err := q.Query(ctx, owedIndexesSQL, versions, schemas, tables, names, uniques)
	if err != nil {
		return nil, fmt.Errorf("read the owed indexes: %w", err)
	}
	var owed []OwedIndex
	var place int
	var since time.Time
	var age int64
	var building bool
	if _, err := pgx.ForEachRow(rows, []any{&place, &since, &age, &building}, func() error {
		owed = append(owed, OwedIndex{OwableIndex: owable[place-1], OwedSince: since, Age: time.Duration(age) * time.Microsecond, Building: building})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owed indexes: %w", err)
	}
	return owed, nil
}

func runnerTableStands(ctx context.Context, q Queryer, table string) (bool, error) {
	var stands bool
	if err := q.QueryRow(ctx, "select to_regclass($1) is not null", table).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether %s stands: %w", table, err)
	}
	return stands, nil
}

var declaredIndexesSQL = `select w.version, w.schema, w.table_name, w.index_name, w.unique_build, w.owed_since,
		(extract(epoch from now() - w.owed_since) * 1000000)::bigint, coalesce(x.building, false)
	from public.index_build_declarations w
	` + owedIndexOnTable + `
	order by w.version, w.schema, w.index_name`

// DeclaredIndexes answers each row of index_build_declarations of whose index the catalog reads no
// index on the row's own table (pg_index.indrelid) as built, by the row's unique_build
// (pgmigrate.BuiltIndexSQL), as an OwedIndex: its OwableIndex holds the row's Version, Schema,
// Table, Index and Unique, and neither a Migration nor the table as the migration's statement names
// it, which the row does not record, so no build runs from it; its OwedSince is the row's
// owed_since. Where public.index_build_declarations does not stand, as on a database that only a
// build before the table's has migrated, it answers no row and no error and creates nothing: only
// the migration runner creates that table. It leaves out each row whose index the store retires
// (RetiredIndexes, WithRetiredIndexes). Version 0 records a search or meaning-vector build's first
// try rather than a migration: this read deletes those rows once their index is built, so a later
// drop starts a new first try. While meaning graphs wait and none of them has such a row, it writes
// one for their queue, on the table meaning_vectors with an index name that no index has, and
// deletes it once that no longer holds. A migration declaration never goes because its index is
// built, so a hand drop makes it read again. RetireIndexes deletes both kinds for retired indexes.
func (s *Store) DeclaredIndexes(ctx context.Context) ([]OwedIndex, error) {
	if stands, err := runnerTableStands(ctx, s.Pool, declarationsTable); err != nil || !stands {
		return nil, err
	}
	if err := clearBuiltFirstTries(ctx, s.Pool); err != nil {
		return nil, err
	}
	if err := s.settleMeaningGraphFirstTries(ctx); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, declaredIndexesSQL)
	if err != nil {
		return nil, fmt.Errorf("read the declared index builds: %w", err)
	}
	var declared []OwedIndex
	var row OwedIndex
	var version, age int64
	if _, err := pgx.ForEachRow(rows, []any{&version, &row.Schema, &row.Table, &row.Index, &row.Unique, &row.OwedSince, &age, &row.Building}, func() error {
		if s.retires(row.Name()) {
			return nil
		}
		row.Version, row.Age = int(version), time.Duration(age)*time.Microsecond
		declared = append(declared, row)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the declared index builds: %w", err)
	}
	return declared, nil
}

type owedRound struct {
	pooled *pgxpool.Conn
	conn   *pgx.Conn
	build  pgmigrate.Locking
	drop   pgmigrate.Locking
	set    []pgmigrate.Migration
}

type owedOutcome struct {
	built    bool
	outlived bool
	deferred error
}

// BuildOwedIndexes builds the store's owed indexes, one at a time, and answers each index it built,
// by the name leftAlone and last also use.
//
// It reads OwedIndexes; with none owed it answers at once and takes no key. Otherwise it tries
// OwedIndexLockKey once on a session of its own (acquireIndexBuildSession) - in a store whose roles
// include worker a connection of the background index builds' pool (Pool.IndexBuilds), which its
// lock watch reads on too, and in any other a connection of the shared pool - answering
// ErrOwedIndexBuildHeld where another session holds it, and on that session alone sets
// application_name to IndexBuildApplication, so a migration run's lock watch gives way to it, and
// statement_timeout to 0, whatever a role's default. It ends that session as the search build ends
// its own (finishIndexBuildSession): the key freed, the connection closed and never given back to
// the pool, so no pooled session carries the name.
//
// It takes the owed indexes in version order, but two before all others. Until check_states_artifact
// stands, each new document reads all of check_states; its table is small, so its build is short and
// goes first. Until events_pull_request_finalized stands, the first write of a large repository's
// default branch can reach its time limit, with that repository's pull request writes waiting
// behind it. Those last names come after the others in last's order, those two too, so an index
// whose failure comes back each round holds no later owed index behind it. Before each
// index's drop and before its build it reads on its session, in the current database alone, in one
// statement (readOwedIndexState): whether a session holds SearchIndexLockKey, the meaning vector
// index build's key or MeaningGraphBuildsKey, which a graph build's backend holds to its end though
// its process has stopped, since a search build, migrate's among them, or a graph build would
// otherwise wait in its last phase for the snapshot of the job's statement, a search build past its
// lock bound (such a build that takes its key after this read finds OwedIndexLockKey held and
// defers); whether
// another session builds a partial or expression index (partialIndexBuildsSQL),
// whose scan the job's last wait would wait on; whether another session builds an index of its
// table; the index of its name on its table; and the relation the migration's statement names as
// its table, which it resolves through the session's search_path as the statement does. Either of
// the first two defers the index, and so does a build of its table. An index leftAlone names, one
// whose build failed for good in this process, is deferred by a build of its table alone where it
// has no INVALID index to drop; the drop of one takes every deferral, since a search build's last
// wait would wait for the drop's snapshot as for a build's. Only the drop that cleans up after a
// build that failed in the same round (cleanUpFailedOwedBuild) is deferred by a build of its table
// alone: that round read the keys before its build. A migration run takes no key
// the job reads: the job may start a build between two migrations of one run, and the run's
// give-way cancels it where a later migration waits for its table. An index the
// build reads as built (pgmigrate.BuiltIndexSQL) is skipped; a valid one it does not, one that is
// not unique under a unique build's name, is built, and pgmigrate refuses it
// (*pgmigrate.IndexNameTakenError), a failure no retry fixes. A statement whose table resolves to a
// relation other than the owed index's table, and a failure of the read that no retry fixes (as
// for a build: SQLSTATE class 22, 23, 42 or 54, or 0A000), are failures no retry fixes too, with
// nothing built and nothing dropped, or deferrals of an index leftAlone names.
//
// An INVALID index of its name on its table is dropped first (dropOwedLeftover); a drop refused
// or timed out defers the index, which is not built that round. The drop's last check, right before
// its statement, reads the index's state again: a deferral defers the index, and a table that now
// resolves elsewhere fails it, with nothing dropped; a drop, or its last check, that fails in a way
// no retry fixes is such a failure too. An index leftAlone names gets that drop and no build, and
// each of those failures defers it instead. Any other is built with the migration's own statement
// through pgmigrate.Locking.ExecNonTransactionalWith under buildOutlivingContext, so a build whose
// statement was sent and not yet answered runs on past ctx's end, holding the key, and the call
// answers ctx's error; where that build then fails in a way no retry fixes while the process still
// runs, the failure is reported (IndexBuildFailure.Report) in place of the outlived build's line
// (logOutlivedBuildEnd). A build Postgres has answered (pgmigrate.ExecOptions.Answered) waits out
// the executor's bounded settings restore and is told as it would be with ctx live. A failure of a
// class no retry fixes is an *IndexBuildFailure whether or not ctx has ended, since no cancel
// raises such a class. A leftover that arrives at the executor's own read defers the build without
// a drop. Right before the statement, once the executor has set the session up, it reads the
// index's state again (pgmigrate.ExecOptions.Before): a deferral, or an index of its name that
// arrived since the earlier read, defers the build, and a table that now resolves elsewhere fails
// it, with nothing sent. The INVALID index a build left whose statement was sent and failed in a
// way no retry fixes is dropped at once where no other build of its table is in progress
// (cleanUpFailedOwedBuild), else at a later round; a build that failed before its statement was sent
// left none, and nothing is dropped.
//
// *IndexBuildFailure and *OwedIndexRetry come back unjoined, ahead of a deferral of an earlier index
// in the same call, which the next round reads again; where only deferrals came, the call answers
// ErrIndexBuildDeferred joined to each one's reason.
func (s *Store) BuildOwedIndexes(ctx context.Context, leftAlone func(IndexName) bool, last []IndexName) (built []IndexName, err error) {
	owed, err := s.OwedIndexes(ctx)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	set, err := s.migrationSet()
	if err != nil {
		return nil, err
	}
	conns, err := s.backgroundBuildConns()
	if err != nil {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, conns, OwedIndexLockKey, ErrOwedIndexBuildHeld)
	if err != nil {
		return nil, err
	}
	var outlived bool
	defer func() {
		if !outlived {
			err = s.finishIndexBuildSession(ctx, pooled, OwedIndexLockKey, owedIndexKeyName, err)
		}
	}()
	round := owedRound{pooled: pooled, conn: pooled.Conn(), build: s.locking, drop: s.locking, set: set}
	if _, err := round.conn.Exec(ctx, `select set_config('statement_timeout', '0', false)`, pgx.QueryExecModeExec); err != nil {
		return nil, fmt.Errorf("set the owed index build's session: %w", err)
	}
	round.build.WatchConn, round.drop.WatchConn = s.indexBuildWatchConn(conns), s.indexBuildWatchConn(conns)
	round.build.IndexBuildTimeout = cmp.Or(s.owedIndexBuildTimeout, owedIndexBuildLockTimeout)
	round.drop.IndexBuildTimeout = s.owedIndexDropTimeout
	var deferred []error
	for _, index := range inBuildOrder(owed, last) {
		outcome, err := s.buildOwedIndex(ctx, round, index, leftAlone != nil && leftAlone(index.Name()))
		outlived = outcome.outlived
		if outcome.built {
			built = append(built, index.Name())
		}
		if err != nil {
			return built, err
		}
		if outcome.deferred != nil {
			deferred = append(deferred, outcome.deferred)
		}
	}
	if len(deferred) != 0 {
		return built, deferredIndexBuild{reasons: deferred}
	}
	return built, nil
}

var buildFirst = []int{20261229080206, 20261229114100}

func inBuildOrder(owed []OwedIndex, last []IndexName) []OwedIndex {
	place := func(index OwedIndex) int {
		if at := slices.Index(last, index.Name()); at >= 0 {
			return at + 1
		}
		if at := slices.Index(buildFirst, index.Version); at >= 0 {
			return at - len(buildFirst)
		}
		return 0
	}
	ordered := slices.Clone(owed)
	slices.SortStableFunc(ordered, func(a, b OwedIndex) int { return cmp.Compare(place(a), place(b)) })
	return ordered
}

func (s *Store) buildOwedIndex(ctx context.Context, round owedRound, index OwedIndex, alone bool) (owedOutcome, error) {
	name := index.Name().String()
	for dropped := false; ; dropped = true {
		state, err := readOwedIndexState(ctx, round.conn, index)
		if err != nil {
			return owedIndexFailed(ctx, index, alone, err)
		}
		if refusal := state.refusal(index); refusal != nil {
			return owedIndexRefused(index, alone, refusal)
		}
		if state.built {
			return owedOutcome{}, nil
		}
		if why := state.deferral(index, alone && state.index != searchIndexLeftover); why != nil {
			return owedOutcome{deferred: why}, nil
		}
		if state.index == searchIndexLeftover {
			if dropped {
				return owedOutcome{deferred: owedDeferral{index: name, why: "an INVALID index of its name stands again after its drop, so another session is making it"}}, nil
			}
			outcome, err := s.dropOwedLeftover(ctx, round, index, alone, false)
			if err != nil || outcome.deferred != nil || alone {
				return outcome, err
			}
			continue
		}
		if alone {
			return owedOutcome{}, nil
		}
		return s.buildOwed(ctx, round, index)
	}
}

func owedIndexFailed(ctx context.Context, index OwedIndex, alone bool, err error) (owedOutcome, error) {
	if permanentIndexBuildFailure(err) {
		return owedIndexRefused(index, alone, err)
	}
	return owedOutcome{}, owedIndexError(ctx, index, err)
}

func owedIndexRefused(index OwedIndex, alone bool, err error) (owedOutcome, error) {
	if alone {
		return owedOutcome{deferred: owedDeferral{index: index.Name().String(), why: "its build failed for good in this process, and the job's read or drop of it meets a failure no retry fixes", err: err}}, nil
	}
	state := ReadSQLState(err)
	if state.Is(pgerrcode.UniqueViolation) {
		err = fmt.Errorf("%w. The job drops the INVALID index, and this process does not build it again: once the rows differ, restart the worker", err)
	}
	return owedOutcome{}, &IndexBuildFailure{Index: index.Name(), Table: index.qualifiedTable(), SQLState: state, Err: err}
}

func (s *Store) buildOwed(ctx context.Context, round owedRound, index OwedIndex) (owedOutcome, error) {
	name, table := index.Name().String(), index.qualifiedTable()
	at, found := slices.BinarySearchFunc(round.set, index.Version, func(m pgmigrate.Migration, version int) int { return cmp.Compare(m.Version, version) })
	if !found {
		return owedOutcome{}, &OwedIndexRetry{Index: index.Name(), Err: fmt.Errorf("the store's set holds no migration %d", index.Version)}
	}
	migration := round.set[at]
	var refused, deferred error
	var started time.Time
	options := pgmigrate.ExecOptions{DeferLeftover: true, Before: func(ctx context.Context, session *pgx.Conn) error {
		state, err := readOwedIndexState(ctx, session, index)
		if err != nil {
			return fmt.Errorf("its last check before the build, which sent no build: %w", err)
		}
		if refused = state.refusal(index); refused != nil {
			return refused
		}
		if deferred = state.deferral(index, false); deferred != nil {
			return deferred
		}
		if state.index != searchIndexMissing {
			deferred = owedDeferral{index: name, why: "an index of its name arrived after the job's earlier read of it; a later round reads it again"}
			return deferred
		}
		slog.Info(owedIndexBuildingLine, "index", name, "table", table, "owed_since", index.OwedSince)
		started = time.Now()
		return nil
	}}
	var statementFailure *IndexBuildFailure
	receiveError := func(result error) {
		if statementFailure == nil && permanentIndexBuildFailure(result) {
			if index.Unique {
				result = pgmigrate.UniqueBuildError(result, index.Index, true)
			}
			_, failure := owedIndexFailed(ctx, index, false, result)
			statementFailure, _ = errors.AsType[*IndexBuildFailure](failure)
			statementFailure.Report()
		}
	}
	reportFailure := func(_ error) bool {
		if statementFailure != nil {
			statementFailure.Report()
			return true
		}
		return false
	}
	var gotAnswer bool
	var statementErr error
	build := round.build
	build.WatchInterval, build.OnWait = owedIndexBuildWatchInterval, logOwedBuildHolders(migration.Name, name, table)
	var sent bool
	outlived, err := s.buildOutlivingContext(ctx, round.pooled, index.Index, pgx.Identifier{index.Schema, index.Table}.Sanitize(), reportFailure, func(signal, answered func()) error {
		defer delete(round.conn.PgConn().CustomData(), indexBuildErrorObserver)
		if err := build.PinSession(ctx, round.conn); err != nil {
			return fmt.Errorf("pin the owed index build's settings: %w", err)
		}
		options.Answered = func(result error) {
			gotAnswer, statementErr = true, result
			delete(round.conn.PgConn().CustomData(), indexBuildErrorObserver)
			receiveError(result)
			answered()
		}
		options.Sent = func() {
			round.conn.PgConn().CustomData()[indexBuildErrorObserver] = receiveError
			sent = true
			signal()
		}
		return build.ExecNonTransactionalWith(ctx, round.conn, migration, nil, options)
	})
	if outlived {
		return owedOutcome{outlived: true}, fmt.Errorf("build the owed index %s: %w", name, err)
	}
	if gotAnswer && statementErr == nil && err != nil {
		return owedOutcome{built: true}, &OwedIndexRetry{Index: index.Name(), Err: err}
	}
	if statementFailure != nil {
		if sent {
			s.cleanUpFailedOwedBuild(ctx, round, index, statementFailure)
		}
		return owedOutcome{}, statementFailure
	}
	if gotAnswer && statementErr != nil {
		return owedOutcome{}, owedIndexError(ctx, index, err)
	}
	switch {
	case refused != nil && errors.Is(err, refused):
		return owedIndexRefused(index, false, refused)
	case deferred != nil && errors.Is(err, deferred):
		return owedOutcome{deferred: deferred}, nil
	case errors.Is(err, pgmigrate.ErrIndexBuildLeftover):
		return owedOutcome{deferred: owedDeferral{index: name, why: "an INVALID index of its name arrived before the build; a later round checks it before cleanup", err: err}}, nil
	case err != nil:
		outcome, failed := owedIndexFailed(ctx, index, false, err)
		if failure, ok := errors.AsType[*IndexBuildFailure](failed); ok && sent {
			s.cleanUpFailedOwedBuild(ctx, round, index, failure)
		}
		return outcome, failed
	}
	slog.Info(owedIndexBuiltLine, "index", name, "table", table, "took", time.Since(started).Round(time.Microsecond))
	if err := s.afterStatement(ctx, round.conn); err != nil {
		return owedOutcome{built: true}, owedIndexError(ctx, index, err)
	}
	return owedOutcome{built: true}, nil
}

func logOwedBuildHolders(migration, index, table string) func(pgmigrate.LockWait) {
	logged := map[uint32]bool{}
	return func(wait pgmigrate.LockWait) {
		for _, holder := range wait.Holders {
			if logged[holder.PID] {
				continue
			}
			logged[holder.PID] = true
			slog.Info(owedIndexHeldUpLine, "migration", migration, "index", index, "table", table, "mode", wait.Mode, "object", wait.Object, "pid", holder.PID, "holder", holder.String())
		}
	}
}

func (s *Store) cleanUpFailedOwedBuild(ctx context.Context, round owedRound, index OwedIndex, failure *IndexBuildFailure) {
	if s.afterOwedBuildFailure != nil {
		s.afterOwedBuildFailure(ctx, index.Name())
	}
	if failure.SQLState.Is(pgerrcode.UndefinedTable) {
		return
	}
	outcome, err := s.dropOwedLeftover(ctx, round, index, true, true)
	switch {
	case err != nil:
		slog.Warn("dispatch: the drop of the INVALID index a failed owed build left failed; a later round drops it",
			"index", index.Name().String(), "table", index.qualifiedTable(), "error", err)
	case outcome.deferred != nil:
		slog.Info("dispatch: the INVALID index a failed owed build left waits for a later round's drop",
			"index", index.Name().String(), "table", index.qualifiedTable(), "why", outcome.deferred)
	}
}

func permanentIndexBuildFailure(err error) bool {
	if _, taken := errors.AsType[*pgmigrate.IndexNameTakenError](err); taken {
		return true
	}
	state := ReadSQLState(err)
	return state.DataException() || state.IntegrityConstraintViolation() || state.SyntaxErrorOrAccessRuleViolation() ||
		state.ProgramLimitExceeded() || state.Is(pgerrcode.FeatureNotSupported)
}

func owedIndexError(ctx context.Context, index OwedIndex, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("the owed index %s: %w", index.Name(), err)
	}
	return &OwedIndexRetry{Index: index.Name(), Err: err}
}

func (s *Store) dropOwedLeftover(ctx context.Context, round owedRound, index OwedIndex, alone, failedThisRound bool) (owedOutcome, error) {
	name, table := index.Name().String(), index.qualifiedTable()
	var refused, deferred, skipped error
	var started time.Time
	drop := pgmigrate.IndexDrop{Name: "owed index " + name, Schema: index.Schema, Index: index.Index,
		Before: func(ctx context.Context, session *pgx.Conn) error {
			state, err := readOwedIndexState(ctx, session, index)
			if err != nil {
				return fmt.Errorf("its last check before the drop, which sent no drop: %w", err)
			}
			if refused = state.refusal(index); refused != nil {
				return refused
			}
			if deferred = state.deferral(index, failedThisRound); deferred != nil {
				return deferred
			}
			if state.index != searchIndexLeftover {
				skipped = fmt.Errorf("%s is no INVALID index of %s by its last check, which sent no drop", name, table)
				return skipped
			}
			started = time.Now()
			slog.Info("dispatch: dropping the INVALID index of an owed build", "index", name, "table", table)
			return nil
		}}
	err := round.drop.ExecIndexDrop(ctx, round.conn, drop, nil)
	switch {
	case err == nil:
		slog.Info("dispatch: dropped the INVALID index of an owed build", "index", name, "table", table, "took", time.Since(started).Round(time.Millisecond))
		return owedOutcome{}, nil
	case refused != nil && errors.Is(err, refused):
		return owedIndexRefused(index, alone, refused)
	case deferred != nil && errors.Is(err, deferred):
		return owedOutcome{deferred: deferred}, nil
	case skipped != nil && errors.Is(err, skipped):
		return owedOutcome{}, nil
	}
	if _, timedOut := errors.AsType[*pgmigrate.LockTimeoutError](err); timedOut {
		return owedOutcome{deferred: owedDeferral{index: name, why: "the drop of its INVALID index waited past its lock bound", err: err}}, nil
	}
	return owedIndexFailed(ctx, index, alone, fmt.Errorf("drop the INVALID index of the owed index %s: %w", name, err))
}

var owedIndexStateSQL = `select
	` + advisoryKeyHeldSQL("$1") + `,
	` + advisoryKeyHeldSQL("$6") + `,
	` + advisoryKeyHeldSQL("$7") + `,
	coalesce((select array_agg(b.build order by b.build) from (` + partialIndexBuildsSQL + `) b (build)), '{}'),
	coalesce((select array_agg(format('pid %s, %s', p.pid, coalesce(p.phase, 'phase unreadable')) order by p.pid)
		from pg_stat_progress_create_index p
		where p.datid = (select oid from pg_database where datname = current_database())
		  and p.pid <> pg_backend_pid() and (p.relid is null or p.relid = to_regclass($2))), '{}'),
	(select ` + searchIndexReadable + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($2) and c.relname = $3),
	coalesce((select ` + pgmigrate.BuiltIndexSQL("i", "$4::boolean") + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($2) and c.relname = $3), false),
	coalesce((` + statementTableElsewhereSQL("$2", "$5") + `), '')`

type owedIndexState struct {
	searchKey, vectorKey, graphKey bool
	partialBuilds, tableBuilds     []string
	index                          searchIndexCondition
	built                          bool
	elsewhere                      string
}

func readOwedIndexState(ctx context.Context, conn *pgx.Conn, index OwedIndex) (owedIndexState, error) {
	var state owedIndexState
	var readable *bool
	if err := conn.QueryRow(ctx, owedIndexStateSQL, pgx.QueryExecModeExec, SearchIndexLockKey,
		index.statementTable, index.Index, index.Unique, pgx.Identifier{index.Schema, index.Table}.Sanitize(), meaningVectorsIndexLockKey, MeaningGraphBuildsKey).
		Scan(&state.searchKey, &state.vectorKey, &state.graphKey, &state.partialBuilds, &state.tableBuilds, &readable, &state.built, &state.elsewhere); err != nil {
		return owedIndexState{}, fmt.Errorf("read the state of the owed index %s: %w", index.Name(), err)
	}
	switch {
	case readable == nil:
		state.index = searchIndexMissing
	case *readable:
		state.index = searchIndexValid
	default:
		state.index = searchIndexLeftover
	}
	return state, nil
}

func (state owedIndexState) refusal(index OwedIndex) error {
	if state.elsewhere == "" {
		return nil
	}
	return index.elsewhereRefusal(state.elsewhere)
}

func (state owedIndexState) deferral(index OwedIndex, tableBuildsOnly bool) error {
	name := index.Name().String()
	switch {
	case len(state.tableBuilds) != 0:
		return owedDeferral{index: name, why: fmt.Sprintf("an index build of %s is in progress (%s)", index.qualifiedTable(), strings.Join(state.tableBuilds, "; "))}
	case tableBuildsOnly:
		return nil
	case state.searchKey:
		return owedDeferral{index: name, why: "a session holds " + searchIndexBuildKey.name}
	case state.vectorKey:
		return owedDeferral{index: name, why: "a session holds " + meaningVectorsIndexBuildKey.name}
	case state.graphKey:
		return owedDeferral{index: name, why: "a session holds " + meaningGraphBuildsKey.name}
	case len(state.partialBuilds) != 0:
		return owedDeferral{index: name, why: fmt.Sprintf("another session builds a partial or expression index, which this build's last wait would wait for (%s)", strings.Join(state.partialBuilds, "; "))}
	}
	return nil
}
