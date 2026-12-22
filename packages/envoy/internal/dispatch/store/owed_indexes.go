package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An owed index is the index of a marked build of the store's set that the release path did not
// leave built: the step recorded it as owed by its table's size or by the budget, its build failed
// or was cancelled since, or a hand drop took it. The background job builds each, one at a time, on
// one session of its own (BuildOwedIndexes), and every process reports an index owed too long, from
// its own owed set (OwedIndexes) and from the declarations of every build (DeclaredIndexes).
// store/README.md, "Background index builds", says how an operator watches and stops a build.

// OwedIndexLockKey is the session-level advisory key BuildOwedIndexes holds, on the one connection
// its builds and drops run on, for as long as it builds: "OWEDIDXB" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process, or a second
// call, that finds it held builds nothing (ErrOwedIndexBuildHeld). Held on the builds' own
// connection, it outlives a process that stopped in mid-build, as SearchIndexLockKey does, so the
// next process leaves that build alone. The two builds of a roll read the same key, so it never
// changes.
const OwedIndexLockKey int64 = 0x4F57454449445842

// owedIndexKeyName is how an error names OwedIndexLockKey.
const owedIndexKeyName = "the owed index build's advisory lock"

// ErrOwedIndexBuildHeld is what BuildOwedIndexes answers, having built nothing, where another
// session holds OwedIndexLockKey: another process's job, or the backend of a build that outlived its
// process, which builds on to the build's end.
var ErrOwedIndexBuildHeld = errors.New("another session holds the owed index build's advisory lock (store.OwedIndexLockKey), so this process builds nothing now")

// ErrIndexBuildDeferred is what BuildOwedIndexes, BuildSearchIndexes and BuildMeaningVectorIndexes
// answer, joined to why, where they left an index for a later round: a migration run or a search
// index build holds its key, another session builds a partial or expression index, an index build
// of the owed index's table is in progress, or the drop of its leftover was refused or timed out.
// Their other callers (cmd/dispatch-seed, cmd/dispatch-freeze-test, processestest, storetest) take
// it as any other failure: in their own databases no other session builds a partial index.
var ErrIndexBuildDeferred = errors.New("an index build is deferred to a later round")

// owedIndexBuildLockTimeout is the lock bound of the job's builds: 2147483647 ms, the largest
// lock_timeout Postgres takes, since a pgmigrate.Locking has no value for no bound. A build that
// waits behind a long transaction keeps its place and its scans rather than start them again.
const owedIndexBuildLockTimeout = 2147483647 * time.Millisecond

// The two INFO lines of each owed build, as an operator and the tests read them.
const (
	owedIndexBuildingLine = "dispatch: building an owed index"
	owedIndexBuiltLine    = "dispatch: built an owed index"
)

// OwedIndex is an index the store's set owes: an OwableIndex whose version schema_migrations
// records, whose table stands, and of whose name the catalog reads no index on that table
// (pg_index.indrelid) as built (pgmigrate.BuiltIndexSQL), the test by which the job's build skips
// it: so a valid index of the name on another table hides no owed build, and neither does a valid
// index of a unique build's name that is not unique, each of which the job's build refuses.
type OwedIndex struct {
	OwableIndex
	OwedSince time.Time     // the version's applied_at
	Age       time.Duration // now() - applied_at, on the database's clock
	Building  bool          // pg_stat_progress_create_index lists a build of it on its table (relid) in the current database
}

// DeclaredIndex is a row of index_build_declarations of whose index the catalog reads no index on
// the row's own table as built, by the row's unique_build (pgmigrate.BuiltIndexSQL).
type DeclaredIndex struct {
	Version              int
	Schema, Table, Index string
	OwedSince            time.Time
	Age                  time.Duration // now() - owed_since, on the database's clock
	Building             bool
}

// IndexBuildFailure is an owed build's failure that no retry fixes: SQLSTATE class 22, 23, 42 or
// 54, 0A000, or the runner's refusal of a relation of the index's name that is not the index it
// would build (*pgmigrate.IndexNameTakenError), for which SQLState is the zero SQLState. Index and
// Table name the index and its table as "schema.name", as the failed line writes them.
type IndexBuildFailure struct {
	Index, Table string
	SQLState     SQLState
	Err          error
}

func (f *IndexBuildFailure) Error() string {
	return fmt.Sprintf("the build of the owed index %s on %s failed in a way no retry fixes: %v", f.Index, f.Table, f.Err)
}

func (f *IndexBuildFailure) Unwrap() error { return f.Err }

// OwedIndexRetry is an owed build's failure that a later round may not meet: a lock timeout, a
// cancel, a broken connection, any failure but an IndexBuildFailure. Index names the index as
// "schema.name", which api's loop builds after the others at its next round.
type OwedIndexRetry struct {
	Index string
	Err   error
}

func (e *OwedIndexRetry) Error() string {
	return fmt.Sprintf("the build of the owed index %s did not finish, and a later round tries it again: %v", e.Index, e.Err)
}

func (e *OwedIndexRetry) Unwrap() error { return e.Err }

// deferredIndexBuild is ErrIndexBuildDeferred joined to the reason for each index left for a later
// round. Its message is built when it is read, so the holders' diagnosis that
// finishIndexBuildSession fills on a *pgmigrate.LockTimeoutError among the reasons reaches it, as
// deferredRetirementError says.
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

// owedDeferral is why the owed index named index waits for a later round, with err, a lock wait
// that timed out, where one did; its message is built when it is read, as deferredIndexBuild's is.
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

// partialIndexBuildDeferral is the deferral of a search or meaning-vector index build while
// partialIndexBuildInProgress reads true.
func partialIndexBuildDeferral() error {
	return deferredIndexBuild{reasons: []error{errors.New("another session of the database builds a partial or expression index, whose table scan this build's last wait would wait for")}}
}

// partialIndexBuildsSQL answers, for each build pg_stat_progress_create_index lists in the current
// database by a backend other than the reader's own, of an index with a predicate (indpred) or an
// expression (indexprs), or of one the reader cannot read (relid null, or an index_relid the
// catalog does not yet show), its backend and phase. A concurrent build waits in its last phase for
// every older snapshot but those of builds of plain indexes (PostgreSQL's PROC_IN_SAFE_IC), so a
// build started beside such a build's table scan holds its own table's SHARE UPDATE EXCLUSIVE lock
// and its connection until that scan ends.
const partialIndexBuildsSQL = `select format('pid %s, %s', p.pid, coalesce(p.phase, 'phase unreadable'))
	from pg_stat_progress_create_index p left join pg_index i on i.indexrelid = p.index_relid
	where p.datid = (select oid from pg_database where datname = current_database())
	  and p.pid <> pg_backend_pid()
	  and (p.relid is null or i.indexrelid is null or i.indpred is not null or i.indexprs is not null)`

// partialIndexBuildInProgress reads, on the caller's own session, whether another backend of the
// current database builds a partial or expression index, or one it cannot read
// (partialIndexBuildsSQL). The search build and the meaning-vector build read it on their build
// session before each index, taking no second connection; the owed build reads the same builds in
// its state read (owedIndexStateSQL).
func partialIndexBuildInProgress(ctx context.Context, q pgmigrate.Querier) (bool, error) {
	var building bool
	if err := q.QueryRow(ctx, `select exists (`+partialIndexBuildsSQL+`)`).Scan(&building); err != nil {
		return false, fmt.Errorf("read whether another session builds a partial or expression index: %w", err)
	}
	return building, nil
}

// owedIndexOnTable joins, to each row w of an owed or a declared index (its schema, table_name,
// index_name and unique_build), t, its table's pg_class row, which leaves out a row whose table is
// gone, and x, the index of its name on that table (pg_index.indrelid): whether the build reads
// that index as built (pgmigrate.BuiltIndexSQL, unique where unique_build), and whether
// pg_stat_progress_create_index lists a build of it in the current database. It keeps only the
// rows of which no such index is built.
var owedIndexOnTable = `join pg_namespace n on n.nspname = w.schema
	join pg_class t on t.relnamespace = n.oid and t.relname = w.table_name
	left join lateral (select ` + pgmigrate.BuiltIndexSQL("i", "w.unique_build") + ` as built,
			exists (select from pg_stat_progress_create_index p
				where p.datid = (select oid from pg_database where datname = current_database())
				  and p.relid = t.oid and p.index_relid = i.indexrelid) as building
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = t.oid and c.relname = w.index_name) x on true
	where not coalesce(x.built, false)`

// owedIndexesSQL reads the owable indexes $1 to $5 (version, schema, table, index, unique) whose
// version is recorded, in their order, with the version's applied_at, the age in microseconds on
// the database's clock, and whether a build of each is in progress (owedIndexOnTable).
var owedIndexesSQL = `select w.place, m.applied_at, (extract(epoch from now() - m.applied_at) * 1000000)::bigint,
		coalesce(x.building, false)
	from unnest($1::bigint[], $2::text[], $3::text[], $4::text[], $5::boolean[]) with ordinality as w (version, schema, table_name, index_name, unique_build, place)
	join ` + versionTable + ` m on m.version = w.version
	` + owedIndexOnTable + `
	order by w.place`

// OwedIndexes reads the store's owed set (OwedIndex), in version order, in one statement over
// OwableIndexes on a connection of the shared pool.
func (s *Store) OwedIndexes(ctx context.Context) ([]OwedIndex, error) {
	owable, err := s.OwableIndexes()
	if err != nil || len(owable) == 0 {
		return nil, err
	}
	versions, uniques := make([]int64, len(owable)), make([]bool, len(owable))
	schemas, tables, names := make([]string, len(owable)), make([]string, len(owable)), make([]string, len(owable))
	for i, index := range owable {
		versions[i], schemas[i], tables[i], names[i], uniques[i] = int64(index.Version), index.Schema, index.Table, index.Index, index.Unique
	}
	rows, err := s.Pool.Query(ctx, owedIndexesSQL, versions, schemas, tables, names, uniques)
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

// deleteGoneDeclarationsSQL deletes each row of index_build_declarations whose table is gone, or
// whose index, as "schema.name", $1 lists.
const deleteGoneDeclarationsSQL = `delete from index_build_declarations d
	where not exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = d.schema and c.relname = d.table_name)
		or d.schema || '.' || d.index_name = any($1::text[])`

// declaredIndexesSQL reads each row of index_build_declarations of whose index no index stands
// built on the row's table, by the row's unique_build (owedIndexOnTable), with its age in
// microseconds on the database's clock.
var declaredIndexesSQL = `select w.version, w.schema, w.table_name, w.index_name, w.owed_since,
		(extract(epoch from now() - w.owed_since) * 1000000)::bigint, coalesce(x.building, false)
	from index_build_declarations w
	` + owedIndexOnTable + `
	order by w.version, w.schema, w.index_name`

// DeclaredIndexes first deletes each declaration whose table is gone or which this build's
// NoLongerOwedIndexes lists, in one statement, then returns the rows of whose index the catalog
// reads no index on the declaration's own table (pg_index.indrelid) as built, by the row's
// unique_build (pgmigrate.BuiltIndexSQL), less the names this build's set drops later or retires.
// A row never goes because its index is built, so a hand drop makes it read again; and the reads
// answer an index only a later build declared, which this build's job does not build
// (store/README.md, "Background index builds").
func (s *Store) DeclaredIndexes(ctx context.Context) ([]DeclaredIndex, error) {
	if _, err := s.Pool.Exec(ctx, deleteGoneDeclarationsSQL, s.noLongerOwedIndexes()); err != nil {
		return nil, fmt.Errorf("delete the declarations whose table is gone or whose index is no longer owed: %w", err)
	}
	rows, err := s.Pool.Query(ctx, declaredIndexesSQL)
	if err != nil {
		return nil, fmt.Errorf("read the declared index builds: %w", err)
	}
	var declared []DeclaredIndex
	var row DeclaredIndex
	var version, age int64
	if _, err := pgx.ForEachRow(rows, []any{&version, &row.Schema, &row.Table, &row.Index, &row.OwedSince, &age, &row.Building}, func() error {
		row.Version, row.Age = int(version), time.Duration(age)*time.Microsecond
		declared = append(declared, row)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the declared index builds: %w", err)
	}
	if len(declared) == 0 {
		return nil, nil
	}
	set, err := s.migrationSet()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(declared, func(index DeclaredIndex) bool {
		return IndexRetired(index.Schema+"."+index.Index) || droppedAfter(set, index.Version, index.Schema, index.Index)
	}), nil
}

// droppedAfter says whether a migration of set after version drops the index schema.name, read as
// owableAt reads a drop: by the name as the statement reader keeps it, public as no schema.
func droppedAfter(set []pgmigrate.Migration, version int, schema, name string) bool {
	if schema == migrationSchema {
		schema = ""
	}
	index := pgmigrate.RelationName{Schema: schema, Name: name}
	for _, migration := range set {
		if migration.Version > version && slices.ContainsFunc(indexReadings.get(migration.SQL, readIndexes).drops, index.Same) {
			return true
		}
	}
	return false
}

// owedRound is what the builds and drops of one BuildOwedIndexes share: the job's one session,
// which holds OwedIndexLockKey and carries IndexBuildApplication; the Locking of its builds and of
// its drops; and the store's set, in version order.
type owedRound struct {
	pooled *pgxpool.Conn
	conn   *pgx.Conn
	build  pgmigrate.Locking
	drop   pgmigrate.Locking
	set    []pgmigrate.Migration
}

// owedOutcome is how one owed index's turn of a round ended, where it returned no error.
type owedOutcome struct {
	built    bool
	outlived bool
	deferred error
}

// BuildOwedIndexes builds the store's owed indexes, one at a time, and answers the name of each it
// built. leftAlone, last, IndexBuildFailure.Index and OwedIndexRetry.Index name an owed index as
// "schema.name" (OwableIndex's Schema and Index), as NoLongerOwedIndexes, the declarations' key and
// the overdue check do.
//
// It reads OwedIndexes; with none owed it answers at once and takes no key. Otherwise it tries
// OwedIndexLockKey once on a connection of the shared pool (acquireIndexBuildSession), answering
// ErrOwedIndexBuildHeld where another session holds it, and on that session alone sets
// application_name to IndexBuildApplication, so a migration run's lock watch gives way to it, and
// statement_timeout to 0, whatever a role's default, which its builds and drops keep. It ends that
// session as the search build ends its own (finishIndexBuildSession): the key freed, the connection
// closed and never given back to the pool, so no pooled session carries the name.
//
// It takes the owed indexes in version order, those last names after the others in last's order,
// so an index whose failure comes back each round holds no later owed index behind it. Before each
// index's drop and before its build it reads on its session, in the current database alone, in one
// statement (readOwedIndexState): whether a session holds MigrationRunLockKey, so a build the step
// cancelled does not start again inside the run, or SearchIndexLockKey, since a search build,
// migrate's among them, would otherwise wait in its last phase on the job's partial scan past its
// deadline; whether another session builds a partial or expression index (partialIndexBuildsSQL),
// whose scan the job's last wait would wait on; whether another session builds an index of its
// table; and the index of its name on its table. Any of the first three defers the index; an index
// leftAlone names, one whose build failed for good in this process, is deferred only by a build of
// its table, since its drop waits for no run key and no other table's partial build. An index the
// build reads as built (pgmigrate.BuiltIndexSQL) is skipped; a valid one it does not, one that is
// not unique under a unique build's name, is built, and pgmigrate refuses it
// (*pgmigrate.IndexNameTakenError), a failure no retry fixes.
//
// An INVALID index of its name on its table is dropped first (dropOwedLeftover), so pgmigrate's own
// drop of a leftover finds none; a drop refused or timed out defers the index, which is not built
// that round. An index leftAlone names gets that drop and no build. Any other is built with the
// migration's own statement through pgmigrate.Locking.ExecNonTransactionalOutlivingCancel under
// buildOutlivingContext, so a build whose statement was sent runs on past ctx's end, holding the
// key, and the call answers ctx's error. A failed build is told by buildOwedIndex.
//
// *IndexBuildFailure and *OwedIndexRetry come back unjoined, ahead of a deferral of an earlier index
// in the same call, which the next round reads again; where only deferrals came, the call answers
// ErrIndexBuildDeferred joined to each one's reason.
func (s *Store) BuildOwedIndexes(ctx context.Context, leftAlone func(index string) bool, last []string) (built []string, err error) {
	owed, err := s.OwedIndexes(ctx)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	set, err := s.migrationSet()
	if err != nil {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, OwedIndexLockKey, ErrOwedIndexBuildHeld)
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
	if _, err := round.conn.Exec(ctx, `select set_config('application_name', $1, false), set_config('statement_timeout', '0', false)`,
		pgx.QueryExecModeExec, IndexBuildApplication); err != nil {
		return nil, fmt.Errorf("set the owed index build's session: %w", err)
	}
	round.build.WatchConn, round.drop.WatchConn = s.searchIndexWatchConn, s.searchIndexWatchConn
	round.build.IndexBuildTimeout = cmp.Or(s.owedIndexBuildTimeout, owedIndexBuildLockTimeout)
	round.drop.IndexBuildTimeout = s.owedIndexDropTimeout
	var deferred []error
	for _, index := range inBuildOrder(owed, last) {
		outcome, err := s.buildOwedIndex(ctx, round, index, leftAlone != nil && leftAlone(index.qualified()))
		outlived = outcome.outlived
		if outcome.built {
			built = append(built, index.qualified())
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

// inBuildOrder is owed in version order, but those last names, which come after the others in
// last's order.
func inBuildOrder(owed []OwedIndex, last []string) []OwedIndex {
	ordered := make([]OwedIndex, 0, len(owed))
	for _, index := range owed {
		if !slices.Contains(last, index.qualified()) {
			ordered = append(ordered, index)
		}
	}
	for _, name := range last {
		at := slices.IndexFunc(owed, func(index OwedIndex) bool { return index.qualified() == name })
		if at >= 0 && !slices.ContainsFunc(ordered, func(index OwedIndex) bool { return index.qualified() == name }) {
			ordered = append(ordered, owed[at])
		}
	}
	return ordered
}

// buildOwedIndex takes index's turn of round, as BuildOwedIndexes says, alone where leftAlone named
// it. A build that fails where its table no longer stands, read again after the failure (a later
// release dropped it during the round), is no failure: the index has left the owed set. A failure
// no retry fixes (permanentIndexBuildFailure) answers an *IndexBuildFailure, after the drop of the
// INVALID index it left (dropFailedOwedBuild). Where ctx has ended, the error answers as it is;
// any other comes back as an *OwedIndexRetry.
func (s *Store) buildOwedIndex(ctx context.Context, round owedRound, index OwedIndex, alone bool) (owedOutcome, error) {
	name := index.qualified()
	for dropped := false; ; dropped = true {
		state, err := readOwedIndexState(ctx, round.conn, index)
		if err != nil {
			return owedOutcome{}, owedIndexError(ctx, name, err)
		}
		if !state.tableStands || state.built {
			return owedOutcome{}, nil
		}
		if why := state.deferral(index, alone); why != nil {
			return owedOutcome{deferred: why}, nil
		}
		if state.index == searchIndexLeftover {
			if dropped {
				return owedOutcome{deferred: owedDeferral{index: name, why: "an INVALID index of its name stands again after its drop, so another session is making it"}}, nil
			}
			why, err := s.dropOwedLeftover(ctx, round, index)
			if err != nil {
				return owedOutcome{}, owedIndexError(ctx, name, err)
			}
			if why != nil {
				return owedOutcome{deferred: why}, nil
			}
			if alone {
				return owedOutcome{}, nil
			}
			continue
		}
		if alone {
			return owedOutcome{}, nil
		}
		return s.buildOwed(ctx, round, index)
	}
}

// buildOwed builds index with its migration's own statement on round's session (BuildOwedIndexes
// says how), logging its start and its end.
func (s *Store) buildOwed(ctx context.Context, round owedRound, index OwedIndex) (owedOutcome, error) {
	name, table := index.qualified(), index.qualifiedTable()
	at, found := slices.BinarySearchFunc(round.set, index.Version, func(m pgmigrate.Migration, version int) int { return cmp.Compare(m.Version, version) })
	if !found {
		return owedOutcome{}, &OwedIndexRetry{Index: name, Err: fmt.Errorf("the store's set holds no migration %d", index.Version)}
	}
	migration := round.set[at]
	slog.Info(owedIndexBuildingLine, "index", name, "table", table, "owed_since", index.OwedSince)
	started := time.Now()
	outlived, err := s.buildOutlivingContext(ctx, round.pooled, index.Index, pgx.Identifier{index.Schema, index.Table}.Sanitize(), func(sent func()) error {
		return round.build.ExecNonTransactionalOutlivingCancel(ctx, round.conn, migration, nil, sent)
	})
	if outlived {
		return owedOutcome{outlived: true}, fmt.Errorf("build the owed index %s: %w", name, err)
	}
	if err != nil {
		return owedOutcome{}, s.owedBuildFailed(ctx, round, index, err)
	}
	slog.Info(owedIndexBuiltLine, "index", name, "table", table, "took", time.Since(started).Round(time.Millisecond))
	if err := s.afterStatement(ctx, round.conn); err != nil {
		return owedOutcome{built: true}, owedIndexError(ctx, name, err)
	}
	return owedOutcome{built: true}, nil
}

// owedBuildFailed is the answer to buildErr, the failure of index's build (buildOwedIndex says
// which), nil where its table no longer stands.
func (s *Store) owedBuildFailed(ctx context.Context, round owedRound, index OwedIndex, buildErr error) error {
	name := index.qualified()
	if ctx.Err() != nil {
		return fmt.Errorf("build the owed index %s: %w", name, buildErr)
	}
	var stands bool
	if err := round.conn.QueryRow(ctx, `select to_regclass($1) is not null`, pgx.QueryExecModeExec,
		pgx.Identifier{index.Schema, index.Table}.Sanitize()).Scan(&stands); err != nil {
		return &OwedIndexRetry{Index: name, Err: errors.Join(buildErr, fmt.Errorf("read whether its table %s stands: %w", index.qualifiedTable(), err))}
	}
	if !stands {
		return nil
	}
	if !permanentIndexBuildFailure(buildErr) {
		return &OwedIndexRetry{Index: name, Err: buildErr}
	}
	failure := &IndexBuildFailure{Index: name, Table: index.qualifiedTable(), SQLState: ReadSQLState(buildErr), Err: buildErr}
	if s.afterOwedBuildFailure != nil {
		s.afterOwedBuildFailure(ctx, name)
	}
	s.dropFailedOwedBuild(ctx, round, index)
	return failure
}

// permanentIndexBuildFailure says whether err is an owed build's failure that no retry fixes:
// SQLSTATE class 22, 23, 42 or 54, 0A000, or pgmigrate's refusal of a relation of the index's name
// that is not the index it would build.
func permanentIndexBuildFailure(err error) bool {
	if _, taken := errors.AsType[*pgmigrate.IndexNameTakenError](err); taken {
		return true
	}
	state := ReadSQLState(err)
	return state.DataException() || state.IntegrityConstraintViolation() || state.SyntaxErrorOrAccessRuleViolation() ||
		state.ProgramLimitExceeded() || state.Is(pgerrcode.FeatureNotSupported)
}

// dropFailedOwedBuild drops the INVALID index a build of index that failed for good left on index's
// table, at once and whatever the run key (dropOwedLeftover), and logs what keeps it standing, for a
// later round whose leftAlone names the index to drop.
func (s *Store) dropFailedOwedBuild(ctx context.Context, round owedRound, index OwedIndex) {
	why, err := s.dropOwedLeftover(ctx, round, index)
	switch {
	case err != nil:
		slog.Warn("dispatch: the drop of the INVALID index a failed owed build left failed; a later round drops it",
			"index", index.qualified(), "table", index.qualifiedTable(), "error", err)
	case why != nil:
		slog.Info("dispatch: the INVALID index a failed owed build left waits for a later round's drop",
			"index", index.qualified(), "table", index.qualifiedTable(), "why", why)
	}
}

// owedIndexError is err, a failure of an owed index's turn but its build's, as BuildOwedIndexes
// answers it: as it is where ctx has ended, and otherwise as a retry of the index.
func owedIndexError(ctx context.Context, name string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("the owed index %s: %w", name, err)
	}
	return &OwedIndexRetry{Index: name, Err: err}
}

// dropOwedLeftover drops the INVALID index of index's name on index's table, on round's session,
// through the runner's concurrent drop (pgmigrate.Locking.ExecIndexDrop) under the drop's lock
// bound, so a drop of a valid index or of an index of another table is never sent. Its last check
// of the catalog runs on the drop's session just before the drop is sent (IndexDrop's Before): it
// sends no drop while another session builds an index of the table, since a drop queued behind a
// build ends that build with a deadlock, and answers that as the deferral; where the index of the
// name on the table is no longer INVALID, it sends none and answers nothing. A drop that waited past
// its lock bound answers the deferral too, with its *pgmigrate.LockTimeoutError; any other failure
// answers as err.
func (s *Store) dropOwedLeftover(ctx context.Context, round owedRound, index OwedIndex) (deferred, err error) {
	name, table := index.qualified(), index.qualifiedTable()
	var refused, skipped error
	var started time.Time
	drop := pgmigrate.IndexDrop{Name: "owed index " + name, Schema: index.Schema, Index: index.Index,
		Before: func(ctx context.Context, session *pgx.Conn) error {
			state, err := readOwedIndexState(ctx, session, index)
			if err != nil {
				return fmt.Errorf("its last check before the drop, which sent no drop: %w", err)
			}
			if len(state.tableBuilds) != 0 {
				refused = owedDeferral{index: name, why: fmt.Sprintf("its INVALID index waits for its drop while an index build of %s is in progress (%s)", table, strings.Join(state.tableBuilds, "; "))}
				return refused
			}
			if state.index != searchIndexLeftover {
				skipped = fmt.Errorf("%s is no INVALID index of %s by its last check, which sent no drop", name, table)
				return skipped
			}
			started = time.Now()
			slog.Info("dispatch: dropping the INVALID index of an owed build", "index", name, "table", table)
			return nil
		}}
	err = round.drop.ExecIndexDrop(ctx, round.conn, drop, nil)
	switch {
	case err == nil:
		slog.Info("dispatch: dropped the INVALID index of an owed build", "index", name, "table", table, "took", time.Since(started).Round(time.Millisecond))
		return nil, nil
	case refused != nil && err == refused:
		return refused, nil
	case skipped != nil && err == skipped:
		return nil, nil
	}
	if _, timedOut := errors.AsType[*pgmigrate.LockTimeoutError](err); timedOut {
		return owedDeferral{index: name, why: "the drop of its INVALID index waited past its lock bound", err: err}, nil
	}
	return nil, fmt.Errorf("drop the INVALID index of the owed index %s: %w", name, err)
}

// owedIndexStateSQL reads, in one statement in the current database: whether a session holds the
// advisory key $1 (MigrationRunLockKey) and whether one holds $2 (SearchIndexLockKey), in any mode;
// each partial or expression index build of another session (partialIndexBuildsSQL); each index
// build in progress by another session of the table $3 names, or of a table this login cannot read
// (relid null), with its backend and phase; whether that table stands; whether the index $4 of
// that table, where one stands (pg_index.indrelid), is valid, ready and live; and whether the build
// reads it as built, unique where $5 (pgmigrate.BuiltIndexSQL).
var owedIndexStateSQL = `select
	exists (select from pg_locks l where l.locktype = 'advisory' and l.granted and l.objsubid = 1
		and l.database = (select oid from pg_database where datname = current_database())
		and l.classid = ($1::bigint >> 32)::oid and l.objid = ($1::bigint & 4294967295)::oid),
	exists (select from pg_locks l where l.locktype = 'advisory' and l.granted and l.objsubid = 1
		and l.database = (select oid from pg_database where datname = current_database())
		and l.classid = ($2::bigint >> 32)::oid and l.objid = ($2::bigint & 4294967295)::oid),
	coalesce((select array_agg(b.build order by b.build) from (` + partialIndexBuildsSQL + `) b (build)), '{}'),
	coalesce((select array_agg(format('pid %s, %s', p.pid, coalesce(p.phase, 'phase unreadable')) order by p.pid)
		from pg_stat_progress_create_index p
		where p.datid = (select oid from pg_database where datname = current_database())
		  and p.pid <> pg_backend_pid() and (p.relid is null or p.relid = to_regclass($3))), '{}'),
	to_regclass($3) is not null,
	(select ` + searchIndexReadable + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($3) and c.relname = $4),
	coalesce((select ` + pgmigrate.BuiltIndexSQL("i", "$5::boolean") + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($3) and c.relname = $4), false)`

// owedIndexState is what owedIndexStateSQL reads of an owed index.
type owedIndexState struct {
	runKey, searchKey bool
	// partialBuilds and tableBuilds are the builds of other sessions that defer the index, each
	// with its backend and phase.
	partialBuilds, tableBuilds []string
	tableStands                bool
	index                      searchIndexCondition
	built                      bool
}

// readOwedIndexState reads index's state on conn (owedIndexStateSQL).
func readOwedIndexState(ctx context.Context, conn *pgx.Conn, index OwedIndex) (owedIndexState, error) {
	var state owedIndexState
	var readable *bool
	if err := conn.QueryRow(ctx, owedIndexStateSQL, pgx.QueryExecModeExec, MigrationRunLockKey, SearchIndexLockKey,
		pgx.Identifier{index.Schema, index.Table}.Sanitize(), index.Index, index.Unique).
		Scan(&state.runKey, &state.searchKey, &state.partialBuilds, &state.tableBuilds, &state.tableStands, &readable, &state.built); err != nil {
		return owedIndexState{}, fmt.Errorf("read the state of the owed index %s: %w", index.qualified(), err)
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

// deferral is why state defers index, nil where nothing does: a build of its table by another
// session, and, unless alone, a held run key or search build key or another session's partial or
// expression build.
func (state owedIndexState) deferral(index OwedIndex, alone bool) error {
	name := index.qualified()
	switch {
	case len(state.tableBuilds) != 0:
		return owedDeferral{index: name, why: fmt.Sprintf("an index build of %s is in progress (%s)", index.qualifiedTable(), strings.Join(state.tableBuilds, "; "))}
	case alone:
		return nil
	case state.runKey:
		return owedDeferral{index: name, why: "a migration run holds its key (store.MigrationRunLockKey)"}
	case state.searchKey:
		return owedDeferral{index: name, why: "a search index build holds its key (store.SearchIndexLockKey)"}
	case len(state.partialBuilds) != 0:
		return owedDeferral{index: name, why: fmt.Sprintf("another session builds a partial or expression index, which this build's last wait would wait for (%s)", strings.Join(state.partialBuilds, "; "))}
	}
	return nil
}
