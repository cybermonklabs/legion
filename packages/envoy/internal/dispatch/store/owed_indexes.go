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

// OwedIndexLockKey is the session-level advisory key BuildOwedIndexes holds, on the one connection
// its builds and drops run on, for as long as it builds: "OWEDIDXB" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process, or a second
// call, that finds it held builds nothing (ErrOwedIndexBuildHeld). Held on the builds' own
// connection, it outlives a process that stopped in mid-build, as SearchIndexLockKey does, so the
// next process leaves that build alone. The two builds of a roll read the same key, so it never
// changes.
const OwedIndexLockKey int64 = 0x4F57454449445842

const owedIndexKeyName = "the owed index build's advisory lock"

// ErrOwedIndexBuildHeld is what BuildOwedIndexes answers, having built nothing, where another
// session holds OwedIndexLockKey: another process's job, or the backend of a build that outlived its
// process, which builds on to the build's end.
var ErrOwedIndexBuildHeld = errors.New("another session holds the owed index build's advisory lock (store.OwedIndexLockKey), so this process builds nothing now")

// ErrIndexBuildDeferred is what BuildOwedIndexes, BuildSearchIndexes and BuildMeaningVectorIndexes
// answer, joined to why, where they left an index for a later round: a migration run or a search
// index build holds its key, another session builds a partial or expression index, an index build
// of the owed index's table is in progress, the drop of its leftover was refused or timed out, or
// an INVALID index of its name arrived after the job's earlier read.
// Their other callers (cmd/dispatch-seed, cmd/dispatch-freeze-test, processestest, storetest) take
// it as any other failure: in their own databases no other session builds a partial index.
var ErrIndexBuildDeferred = errors.New("an index build is deferred to a later round")

const owedIndexBuildLockTimeout = 2147483647 * time.Millisecond

const (
	owedIndexBuildingLine = "dispatch: building an owed index"
	owedIndexBuiltLine    = "dispatch: built an owed index"
)

// OwedIndex is an index the store's set owes: an OwableIndex whose version schema_migrations
// records, whose table stands, and of whose name the catalog reads no index on that table
// (pg_index.indrelid) as built (pgmigrate.BuiltIndexSQL), the test by which the job's build skips
// it: so a valid index of the name on another table hides no owed build, and neither does a valid
// index of a unique build's name that is not unique, each of which the job's build refuses.
// OwedSince is the version's applied_at, and Age is now() less applied_at, on the database's clock.
// Building reports that pg_stat_progress_create_index lists a build of the index on its table
// (relid) in the current database.
type OwedIndex struct {
	OwableIndex
	OwedSince time.Time
	Age       time.Duration
	Building  bool
}

// DeclaredIndex is a row of index_build_declarations of whose index the catalog reads no index on
// the row's own table as built, by the row's unique_build (pgmigrate.BuiltIndexSQL).
type DeclaredIndex struct {
	Version              int
	Schema, Table, Index string
	OwedSince            time.Time
	Age                  time.Duration
	Building             bool
}

// IndexBuildFailure is an owed build's failure that no retry fixes: SQLSTATE class 22, 23, 42 or
// 54, 0A000, or the runner's refusal of a relation of the index's name that is not the index it
// would build (*pgmigrate.IndexNameTakenError), for which SQLState is the zero SQLState. Index and
// Table name the index and its table as "schema.name", as the failed line writes them.
// LifecycleName is its lossless IndexLifecycleName, separate from those display fields.
type IndexBuildFailure struct {
	Index, Table  string
	LifecycleName string
	SQLState      SQLState
	Err           error
}

func (f *IndexBuildFailure) Error() string {
	return fmt.Sprintf("the build of the owed index %s on %s failed in a way no retry fixes: %v", f.Index, f.Table, f.Err)
}

func (f *IndexBuildFailure) Unwrap() error { return f.Err }

// OwedIndexRetry is an owed build's failure that a later round may not meet: a lock timeout, a
// cancel, a broken connection, any failure but an IndexBuildFailure. Index names the index as
// "schema.name"; LifecycleName is its lossless identity for the loop's retry order.
type OwedIndexRetry struct {
	Index         string
	LifecycleName string
	Err           error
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

func partialIndexBuildDeferral() error {
	return deferredIndexBuild{reasons: []error{errors.New("another session of the database builds a partial or expression index, whose table scan this build's last wait would wait for")}}
}

const partialIndexBuildsSQL = `select format('pid %s, %s', p.pid, coalesce(p.phase, 'phase unreadable'))
	from pg_stat_progress_create_index p left join pg_index i on i.indexrelid = p.index_relid
	where p.datid = (select oid from pg_database where datname = current_database())
	  and p.pid <> pg_backend_pid()
	  and (p.relid is null or i.indexrelid is null or i.indpred is not null or i.indexprs is not null)`

func partialIndexBuildInProgress(ctx context.Context, q pgmigrate.Querier) (bool, error) {
	var building bool
	if err := q.QueryRow(ctx, `select exists (`+partialIndexBuildsSQL+`)`).Scan(&building); err != nil {
		return false, fmt.Errorf("read whether another session builds a partial or expression index: %w", err)
	}
	return building, nil
}

var owedIndexOnTable = `join pg_namespace n on n.nspname = w.schema
	join pg_class t on t.relnamespace = n.oid and t.relname = w.table_name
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

const deleteGoneDeclarationsSQL = `delete from public.index_build_declarations d
	where not exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = d.schema and c.relname = d.table_name)
		or exists (select from unnest($1::text[], $2::text[]) gone(schema, index_name)
			where gone.schema = d.schema and gone.index_name = d.index_name)`

var declaredIndexesSQL = `select w.version, w.schema, w.table_name, w.index_name, w.owed_since,
		(extract(epoch from now() - w.owed_since) * 1000000)::bigint, coalesce(x.building, false)
	from public.index_build_declarations w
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
	schemas, names := s.noLongerOwedIndexNames()
	if _, err := s.Pool.Exec(ctx, deleteGoneDeclarationsSQL, schemas, names); err != nil {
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
	texts := &setTexts{set: set}
	return slices.DeleteFunc(declared, func(index DeclaredIndex) bool {
		return IndexRetired(IndexLifecycleName(index.Schema, index.Index)) || droppedAfter(texts, index.Version, index.Schema, index.Index)
	}), nil
}

func droppedAfter(texts *setTexts, version int, schema, name string) bool {
	if schema == migrationSchema {
		schema = ""
	}
	index := pgmigrate.RelationName{Schema: schema, Name: name}
	for i, migration := range texts.set {
		if migration.Baseline == nil && migration.Version > version && texts.dropsIndex(i, index) {
			return true
		}
	}
	return false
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

// BuildOwedIndexes builds the store's owed indexes, one at a time, and answers each build's
// IndexLifecycleName. leftAlone and last use the same lossless identities as lifecycle lists;
// IndexBuildFailure.Index and OwedIndexRetry.Index keep the raw display used in log fields.
//
// It reads OwedIndexes; with none owed it answers at once and takes no key. Otherwise it tries
// OwedIndexLockKey once on a connection of the shared pool (acquireIndexBuildSession), answering
// ErrOwedIndexBuildHeld where another session holds it, and on that session alone sets
// application_name to IndexBuildApplication, so a migration run's lock watch gives way to it, and
// statement_timeout to 0, whatever a role's default. It ends that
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
// An INVALID index of its name on its table is dropped first (dropOwedLeftover); a drop refused
// or timed out defers the index, which is not built that round. An index leftAlone names gets that
// drop and no build. Any other is built with the migration's own statement through
// pgmigrate.Locking.ExecNonTransactionalOutlivingCancelDeferringLeftover under buildOutlivingContext,
// so a build whose statement was sent runs on past ctx's end, holding the key, and the call answers
// ctx's error. A leftover that arrives at the executor's own read defers the build without a drop.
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
		outcome, err := s.buildOwedIndex(ctx, round, index, leftAlone != nil && leftAlone(IndexLifecycleName(index.Schema, index.Index)))
		outlived = outcome.outlived
		if outcome.built {
			built = append(built, IndexLifecycleName(index.Schema, index.Index))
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

func inBuildOrder(owed []OwedIndex, last []string) []OwedIndex {
	ordered := make([]OwedIndex, 0, len(owed))
	for _, index := range owed {
		if !slices.Contains(last, IndexLifecycleName(index.Schema, index.Index)) {
			ordered = append(ordered, index)
		}
	}
	for _, name := range last {
		at := slices.IndexFunc(owed, func(index OwedIndex) bool { return IndexLifecycleName(index.Schema, index.Index) == name })
		if at >= 0 && !slices.ContainsFunc(ordered, func(index OwedIndex) bool { return IndexLifecycleName(index.Schema, index.Index) == name }) {
			ordered = append(ordered, owed[at])
		}
	}
	return ordered
}

func (s *Store) buildOwedIndex(ctx context.Context, round owedRound, index OwedIndex, alone bool) (owedOutcome, error) {
	name := index.qualified()
	for dropped := false; ; dropped = true {
		state, err := readOwedIndexState(ctx, round.conn, index)
		if err != nil {
			return owedOutcome{}, owedIndexError(ctx, index, err)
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
			why, err := s.dropOwedLeftover(ctx, round, index, alone)
			if err != nil {
				return owedOutcome{}, owedIndexError(ctx, index, err)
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

func (s *Store) buildOwed(ctx context.Context, round owedRound, index OwedIndex) (owedOutcome, error) {
	name, table := index.qualified(), index.qualifiedTable()
	at, found := slices.BinarySearchFunc(round.set, index.Version, func(m pgmigrate.Migration, version int) int { return cmp.Compare(m.Version, version) })
	if !found {
		return owedOutcome{}, &OwedIndexRetry{Index: name, LifecycleName: IndexLifecycleName(index.Schema, index.Index), Err: fmt.Errorf("the store's set holds no migration %d", index.Version)}
	}
	migration := round.set[at]
	slog.Info(owedIndexBuildingLine, "index", name, "table", table, "owed_since", index.OwedSince)
	started := time.Now()
	outlived, err := s.buildOutlivingContext(ctx, round.pooled, index.Index, pgx.Identifier{index.Schema, index.Table}.Sanitize(), func(sent func()) error {
		if err := round.build.PinSession(ctx, round.conn); err != nil {
			return fmt.Errorf("pin the owed index build's settings: %w", err)
		}
		if err := refuseAnotherSchema(ctx, round.conn); err != nil {
			return fmt.Errorf("index build refused: %w", err)
		}
		return round.build.ExecNonTransactionalOutlivingCancelDeferringLeftover(ctx, round.conn, migration, nil, sent)
	})
	if outlived {
		return owedOutcome{outlived: true}, fmt.Errorf("build the owed index %s: %w", name, err)
	}
	if errors.Is(err, pgmigrate.ErrIndexBuildLeftover) {
		return owedOutcome{deferred: owedDeferral{index: name, why: "an INVALID index of its name arrived before the build; a later round checks it before cleanup", err: err}}, nil
	}
	if err != nil {
		return owedOutcome{}, s.owedBuildFailed(ctx, round, index, err)
	}
	slog.Info(owedIndexBuiltLine, "index", name, "table", table, "took", time.Since(started).Round(time.Millisecond))
	if err := s.afterStatement(ctx, round.conn); err != nil {
		return owedOutcome{built: true}, owedIndexError(ctx, index, err)
	}
	return owedOutcome{built: true}, nil
}

func (s *Store) owedBuildFailed(ctx context.Context, round owedRound, index OwedIndex, buildErr error) error {
	name := index.qualified()
	if ctx.Err() != nil {
		return fmt.Errorf("build the owed index %s: %w", name, buildErr)
	}
	var stands bool
	if err := round.conn.QueryRow(ctx, `select to_regclass($1) is not null`, pgx.QueryExecModeExec,
		pgx.Identifier{index.Schema, index.Table}.Sanitize()).Scan(&stands); err != nil {
		return &OwedIndexRetry{Index: name, LifecycleName: IndexLifecycleName(index.Schema, index.Index), Err: errors.Join(buildErr, fmt.Errorf("read whether its table %s stands: %w", index.qualifiedTable(), err))}
	}
	if !stands {
		return nil
	}
	if !permanentIndexBuildFailure(buildErr) {
		return &OwedIndexRetry{Index: name, LifecycleName: IndexLifecycleName(index.Schema, index.Index), Err: buildErr}
	}
	failure := &IndexBuildFailure{Index: name, Table: index.qualifiedTable(), LifecycleName: IndexLifecycleName(index.Schema, index.Index), SQLState: ReadSQLState(buildErr), Err: buildErr}
	if s.afterOwedBuildFailure != nil {
		s.afterOwedBuildFailure(ctx, name)
	}
	s.dropFailedOwedBuild(ctx, round, index)
	return failure
}

func permanentIndexBuildFailure(err error) bool {
	if _, taken := errors.AsType[*pgmigrate.IndexNameTakenError](err); taken {
		return true
	}
	state := ReadSQLState(err)
	return state.DataException() || state.IntegrityConstraintViolation() || state.SyntaxErrorOrAccessRuleViolation() ||
		state.ProgramLimitExceeded() || state.Is(pgerrcode.FeatureNotSupported)
}

func (s *Store) dropFailedOwedBuild(ctx context.Context, round owedRound, index OwedIndex) {
	why, err := s.dropOwedLeftover(ctx, round, index, true)
	switch {
	case err != nil:
		slog.Warn("dispatch: the drop of the INVALID index a failed owed build left failed; a later round drops it",
			"index", index.qualified(), "table", index.qualifiedTable(), "error", err)
	case why != nil:
		slog.Info("dispatch: the INVALID index a failed owed build left waits for a later round's drop",
			"index", index.qualified(), "table", index.qualifiedTable(), "why", why)
	}
}

func owedIndexError(ctx context.Context, index OwedIndex, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("the owed index %s: %w", index.qualified(), err)
	}
	return &OwedIndexRetry{Index: index.qualified(), LifecycleName: IndexLifecycleName(index.Schema, index.Index), Err: err}
}

func (s *Store) dropOwedLeftover(ctx context.Context, round owedRound, index OwedIndex, alone bool) (deferred, err error) {
	name, table := index.qualified(), index.qualifiedTable()
	var refused, skipped error
	var started time.Time
	drop := pgmigrate.IndexDrop{Name: "owed index " + name, Schema: index.Schema, Index: index.Index,
		Before: func(ctx context.Context, session *pgx.Conn) error {
			state, err := readOwedIndexState(ctx, session, index)
			if err != nil {
				return fmt.Errorf("its last check before the drop, which sent no drop: %w", err)
			}
			if why := state.deferral(index, alone); why != nil {
				refused = why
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

type owedIndexState struct {
	runKey, searchKey          bool
	partialBuilds, tableBuilds []string
	tableStands                bool
	index                      searchIndexCondition
	built                      bool
}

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
