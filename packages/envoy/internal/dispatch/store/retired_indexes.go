package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An index a release retires is one no statement of the release reads any longer. A build of the
// release before may still read it, and two builds serve one database while a release rolls, so
// the index is dropped only by the release after the one that stopped reading it, and only once
// every process of the earlier builds has stopped: what the deployment proves before that release
// deploys (store/README.md, "Retired indexes"). A rollback onto a build that reads it first drops
// whatever index of that name stands and builds it again, as that section writes.
//
// embeddings_cosine, which migration 0072 builds, is the HNSW graph of the vectors of every kind in
// embeddings. No statement of this build reads it: the issue, ask and message meaning arms walk
// the graph of their own kind (migrations 20261206023335 to 20261206023337), and no meaning
// statement holds a comment or document arm, which no other graph serves (api's
// searchMeaningUnindexedKinds, and a search at a past time finds those kinds by their words alone).
// Each write of a vector still inserts into it, and its vacuum and rebuilds read all of it.
//
// The drop runs after the process serves, in the background (RetireIndexes), and never in a
// migration: a DROP INDEX CONCURRENTLY waits for every transaction that holds a lock on the table,
// and for a SHARE UPDATE EXCLUSIVE lock that a vacuum or a concurrent rebuild of the table holds
// for hours, so in a migration it could hold a boot past its rollout. Migration 0072 still builds
// the graph on a new database, so the test harnesses and the seed retire it after their
// migrations, as a booted server does.
//
// <partition>_hnsw is the HNSW graph of every kind on a partition of meaning_vectors. No statement
// of this build reads it: each meaning arm walks the partition's graph of its own kind
// (MeaningGraphKinds). It is retired in the release that stops reading it, against the rule above,
// since no deployed database holds one that a running build reads: the release before builds it only
// once the meaning_vectors fill is done and reads none, and production's fill has not finished. It
// is found through pg_inherits by its partition's name, never by a pattern on its own: in LIKE, _
// matches any character, so meaning_vectors_p_%_hnsw would match each graph of one kind too.

// retiredIndex is one index a release retires: its table, its name, and the definition by which
// RetireIndexes knows a leftover of a concurrent rebuild of it.
type retiredIndex struct {
	schema, table, name string
	// definition is pg_get_indexdef's text of the index with %I where its name stands, which
	// format() fills with the name of the index it is compared with: a leftover of REINDEX
	// CONCURRENTLY (<name>_ccnew, <name>_ccold) is the index under another name.
	definition string
	// build is the text after the table of the statement that builds the index: the access
	// method, the column and its operator class, and the predicate, as the migration wrote them.
	build string
}

// retiredIndexes is every index this release retires.
var retiredIndexes = []retiredIndex{{
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_cosine",
	definition: "CREATE INDEX %I ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)",
	build:      "using hnsw (embedding vector_cosine_ops) where embedding is not null",
}}

// retiredPartitionIndex is an index a release retires on each partition of a partitioned table:
// the index named for its partition, the partition's name followed by suffix.
type retiredPartitionIndex struct {
	schema, parent, suffix string
	// partitions matches the name of each partition the parent's rows can be in, by which
	// IndexRetired, which reads no catalog, knows a retired index by its name alone.
	partitions *regexp.Regexp
	// definition is retiredIndex.definition with %s where the partition's name stands.
	definition string
}

// retiredPartitionIndexes is every index this release retires on each partition of a table.
var retiredPartitionIndexes = []retiredPartitionIndex{{
	schema:     "public",
	parent:     "meaning_vectors",
	suffix:     MeaningVectorGraphSuffix,
	partitions: regexp.MustCompile(`^meaning_vectors_p_[a-z][a-z0-9]{1,9}$`),
	definition: "CREATE INDEX %I ON public.%s USING hnsw (embedding_prefix halfvec_cosine_ops) WITH (m='48', ef_construction='400')",
}}

// on is r's index on partition, as a retiredIndex.
func (r retiredPartitionIndex) on(partition string) retiredIndex {
	return retiredIndex{schema: r.schema, table: partition, name: partition + r.suffix, definition: strings.Replace(r.definition, "%s", partition, 1)}
}

// retiredPartitionIndexOwedSQL lists, by name, each partition of the table $1 names, in the schema
// $2, that holds its index of the partition's name followed by $3, or an index that is not valid,
// ready and live whose definition is $4's with its own name and the partition's (format's %I and %s):
// each partition whose retired index retireIndex has work on.
const retiredPartitionIndexOwedSQL = `select c.relname::text from pg_inherits h
	join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
	where h.inhparent = to_regclass($1) and n.nspname = $2
	  and exists (select from pg_index i join pg_class x on x.oid = i.indexrelid where i.indrelid = c.oid
		and (x.relname = c.relname || $3
		  or (not (` + searchIndexReadable + `) and pg_get_indexdef(i.indexrelid) = format($4, x.relname, c.relname))))
	order by c.relname`

// owed is r's index on each partition that holds it or a leftover of it, read through query.
func (r retiredPartitionIndex) owed(ctx context.Context, query func(context.Context, string, ...any) (pgx.Rows, error)) ([]retiredIndex, error) {
	rows, err := query(ctx, retiredPartitionIndexOwedSQL, pgx.Identifier{r.schema, r.parent}.Sanitize(), r.schema, r.suffix, r.definition)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of %s.%s whose retired index stands: %w", r.schema, r.parent, err)
	}
	partitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the partitions of %s.%s whose retired index stands: %w", r.schema, r.parent, err)
	}
	owed := make([]retiredIndex, len(partitions))
	for i, partition := range partitions {
		owed[i] = r.on(partition)
	}
	return owed, nil
}

// qualified is the schema-qualified name of the index name of r's table, as IndexRetired reads one.
func (r retiredIndex) qualified(name string) string {
	return r.schema + "." + name
}

// qualifiedTable is r's table, quoted, schema and table, for a statement or a regclass.
func (r retiredIndex) qualifiedTable() string {
	return pgx.Identifier{r.schema, r.table}.Sanitize()
}

// RetiredIndexes is the schema-qualified name of every index this release retires on a table it
// names (retiredIndexes), in the form IndexRetired reads: the schema and the index as the catalog
// spells them (pg_namespace.nspname and pg_class.relname), unquoted, joined by a dot. A rebuild of
// the database's indexes must rebuild none of them, nor any index IndexRetired names for a
// partition (retiredPartitionIndexes), whose names the database's partitions decide.
func RetiredIndexes() []string {
	names := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		names[i] = index.qualified(index.name)
	}
	return names
}

// IndexRetired reports whether qualifiedName, an index's schema and name as the catalog spells
// them (pg_namespace.nspname and pg_class.relname), unquoted and joined by a dot, names an index
// this release retires: one of RetiredIndexes, or an index of retiredPartitionIndexes, whose name
// is a partition's name followed by its suffix. A rebuild of the database's indexes must rebuild no
// index it answers true for. A name without its schema is no retired index's.
func IndexRetired(qualifiedName string) bool {
	if slices.ContainsFunc(retiredIndexes, func(index retiredIndex) bool {
		return index.qualified(index.name) == qualifiedName
	}) {
		return true
	}
	return slices.ContainsFunc(retiredPartitionIndexes, func(index retiredPartitionIndex) bool {
		partition, inSchema := strings.CutPrefix(qualifiedName, index.schema+".")
		partition, suffixed := strings.CutSuffix(partition, index.suffix)
		return inSchema && suffixed && index.partitions.MatchString(partition)
	})
}

// IndexRetirementLockKey is the session-level advisory key RetireIndexes holds, on the one
// connection its drops run on, for as long as it drops: "RETIREIX" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process that finds it
// held drops nothing (ErrIndexRetirementHeld), so two processes of a roll never drop one index at
// once.
const IndexRetirementLockKey int64 = 0x5245544952454958

// indexRetirementKeyName is how an error names IndexRetirementLockKey.
const indexRetirementKeyName = "the index retirement's advisory lock"

// ErrIndexRetirementHeld is what RetireIndexes answers, having dropped nothing, where another
// session holds IndexRetirementLockKey: another process retiring the same indexes.
var ErrIndexRetirementHeld = errors.New("another session holds the index retirement's advisory lock (store.IndexRetirementLockKey), so this process drops nothing now")

// ErrIndexRetirementDeferred is what RetireIndexes answers, joined to the reason, where it left a
// retired index or a leftover of one standing for a later try: one of its drops waited past
// pgmigrate.IndexBuildLockTimeout for a lock another session holds (a *pgmigrate.LockTimeoutError,
// which errors.As finds in the answer), or Postgres's deadlock check ended it in a cycle with a
// maintenance backend before its lock watch could cancel that backend (a
// *pgmigrate.DeadlockWithMaintenanceError, which errors.As finds too); an index build of the
// retired index's table is in progress, which may own a leftover the catalog reads as not valid;
// or an index stands again after its drop, being made again by some session.
var ErrIndexRetirementDeferred = errors.New("the retirement of an index is deferred to a later try")

// RetireIndexes drops each index this release retires (retiredIndexes, and retiredPartitionIndexes
// on each partition that holds one) and each verified leftover of one, and answers the
// schema-qualified name of each index it dropped. The server runs it in the
// background once it serves (api.RunIndexRetirement), and storetest's template, processestest's
// databases and the seed run it after their migrations. Where nothing is owed, as on every
// database once retirement has run, it answers after one read of the catalog on a connection of the
// shared pool, taking no key.
//
// Otherwise it runs on one connection of the shared pool under IndexRetirementLockKey, taken as
// the search index build takes its own (acquireIndexBuildSession), and answers
// ErrIndexRetirementHeld, dropping nothing, where another session holds it. It ends that connection
// as the build ends its own (finishIndexBuildSession): it frees the key, closes the connection and
// logs the holders of a lock a drop timed out on.
//
// Each drop is DROP INDEX CONCURRENTLY IF EXISTS, through the migration runner's concurrent-index
// path (pgmigrate.Locking.ExecIndexDrop), which writes no row lock and holds off no read or write of
// the table: it takes SHARE UPDATE EXCLUSIVE on the table, marks the index not valid, waits for
// every transaction that holds a lock on the table, marks it dead, which ends its upkeep by writes,
// waits again and drops it. The runner bounds each of its lock waits by pgmigrate.IndexBuildLockTimeout
// and watches them as it watches a migration's, so a maintenance statement that holds the table, a
// vacuum, holds the drop up for at most that bound; the drop then answers
// ErrIndexRetirementDeferred joined to its *pgmigrate.LockTimeoutError, and the next try drops it.
// A drop that Postgres's deadlock check ends in a cycle with a maintenance backend, before its watch
// could cancel that backend, is deferred the same way, joined to its
// *pgmigrate.DeadlockWithMaintenanceError: it marked nothing, and the next try defers while that
// backend's index build is in progress and drops the index once it has ended.
// A drop that is cut short after it marked the index not valid (a stop of the process, whose end of
// ctx has pgx send the backend a cancel; a lock timeout in its later waits; a restart of the
// database; or a cancel of its backend) leaves the index standing, not valid, and the next try's
// drop of the same name finishes it. A process killed outright sends no cancel, and the session
// reads nothing from its client (acquireIndexBuildSession sets client_connection_check_interval to
// 0), so its backend finishes the drop, then ends and frees IndexRetirementLockKey.
//
// For each retired index it drops the index of the retired name on the retired table whatever the
// catalog reads of it, valid or left not valid by a drop that was cut short. It then drops each
// leftover of a concurrent rebuild of it: an index of the same table, of another name, whose
// definition is the retired index's (pg_get_indexdef, with its own name) and which is not valid,
// ready and live, as REINDEX CONCURRENTLY leaves its new index (<name>_ccnew) where it failed
// before its swap and the old one (<name>_ccold) where it failed after. A name alone identifies no
// leftover: an index of another definition, a per-kind graph or a leftover of one among them, is
// never dropped, and neither is a valid index. And while any index build of the table is in
// progress (pg_stat_progress_create_index, a row whose table this login cannot read counted as
// one), it sends no drop at all, the retired index's own included, and answers
// ErrIndexRetirementDeferred, naming the builds, for a later try: the build may own an index the
// catalog reads as not valid, and a drop queued behind it would end it (retireIndex says how).
func (s *Store) RetireIndexes(ctx context.Context) (dropped []string, err error) {
	owed, err := s.indexRetirementOwed(ctx)
	if err != nil || !owed {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, IndexRetirementLockKey, ErrIndexRetirementHeld)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, IndexRetirementLockKey, indexRetirementKeyName, err)
	}()
	conn := pooled.Conn()
	locking := s.locking
	locking.WatchConn = s.searchIndexWatchConn
	retiring := slices.Clone(retiredIndexes)
	for _, index := range retiredPartitionIndexes {
		owed, err := index.owed(ctx, conn.Query)
		if err != nil {
			return nil, err
		}
		retiring = append(retiring, owed...)
	}
	for _, index := range retiring {
		gone, err := retireIndex(ctx, conn, locking, index, s.retirementHooks)
		dropped = append(dropped, gone...)
		if err != nil {
			return dropped, err
		}
	}
	return dropped, nil
}

// indexRetirementOwedSQL answers whether the table $1 names holds the retired index $2 or an index
// whose definition is $3's with its own name that is not valid, ready and live: whether
// retireIndex has work on it. A table that is not there owes nothing.
const indexRetirementOwedSQL = `select exists (
	select from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass($1)
	  and (c.relname = $2
	    or (not (` + searchIndexReadable + `) and pg_get_indexdef(i.indexrelid) = format($3, c.relname))))`

// indexRetirementOwed reads, on a connection of the shared pool, whether any retired index or a
// leftover of one stands.
func (s *Store) indexRetirementOwed(ctx context.Context) (bool, error) {
	for _, index := range retiredIndexes {
		var owed bool
		if err := s.Pool.QueryRow(ctx, indexRetirementOwedSQL, index.qualifiedTable(), index.name, index.definition).Scan(&owed); err != nil {
			return false, fmt.Errorf("read whether the retired index %s stands: %w", index.qualified(index.name), err)
		}
		if owed {
			return true, nil
		}
	}
	for _, index := range retiredPartitionIndexes {
		owed, err := index.owed(ctx, s.Pool.Query)
		if err != nil || len(owed) != 0 {
			return len(owed) != 0, err
		}
	}
	return false, nil
}

// retireIndex drops index and each verified leftover of it on conn, which holds
// IndexRetirementLockKey, under locking (RetireIndexes says which and how), running hooks where a
// test set them.
//
// It picks each drop from a read of the catalog made just before it (readRetirementState), the
// retired index first and then its leftovers, and returns once a read finds nothing owed. A list
// read once would go stale while a drop waits out its lock bound: a rebuild could finish a
// leftover into a valid index that no rule drops, or leave another. A name that stands again once
// its drop has returned is being made again by some session, so it is not chased: the call answers
// ErrIndexRetirementDeferred naming it, and a later try drops it.
//
// While a read finds an index build of the table in progress it sends no drop at all, the retired
// index's own included. A DROP INDEX CONCURRENTLY takes a snapshot before it queues for the
// table's SHARE UPDATE EXCLUSIVE lock, which a concurrent build holds for its whole run, and a
// concurrent build waits in its later phase for every snapshot older than its own: a drop queued
// behind the build would wait for it while the build waited for the drop, and Postgres would end
// the build with "deadlock detected", leaving its index not valid. A build that starts between a
// read and its drop's queueing can still meet that, and so can one that waits for the table's lock
// behind another session, which pg_stat_progress_create_index lists only once it holds that lock;
// the read makes the window one round trip rather than a drop's whole lock bound.
func retireIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, index retiredIndex, hooks retirementHooks) (dropped []string, err error) {
	done := map[string]bool{}
	for {
		state, err := readRetirementState(ctx, conn, index)
		if err != nil {
			return dropped, err
		}
		owed := state.owed(index)
		if len(owed) == 0 {
			return dropped, nil
		}
		if len(state.builds) != 0 {
			return dropped, fmt.Errorf("%w: %s wait while an index build of %s is in progress (%s)",
				ErrIndexRetirementDeferred, strings.Join(qualifiedNames(index, owed), ", "), index.qualifiedTable(), strings.Join(state.builds, "; "))
		}
		next := owed[0]
		if done[next.name] {
			return dropped, fmt.Errorf("%w: %s stands again after its drop, so a session is making it again", ErrIndexRetirementDeferred, index.qualified(next.name))
		}
		done[next.name] = true
		skipped, err := dropRetiredIndex(ctx, conn, locking, index, next, hooks.beforeCheck)
		if err != nil {
			return dropped, err
		}
		if skipped {
			// done now holds next, so a read that owes it again defers it.
			continue
		}
		dropped = append(dropped, index.qualified(next.name))
		if hooks.afterDrop != nil {
			hooks.afterDrop(ctx, index.qualified(next.name))
		}
	}
}

// retirementHooks are the store's test hooks a retirement runs (Store.retirementHooks), each nil in
// production, each given the qualified name of the index it runs for.
type retirementHooks struct {
	// afterDrop runs once each drop RetireIndexes sends has dropped its index, before the next
	// read of the catalog: a test starts an index build of the table between two drops there.
	afterDrop func(ctx context.Context, index string)
	// beforeCheck runs on the drop's session just before its last check of the catalog, once the
	// session's settings are pinned (pgmigrate.IndexDrop's Before): a test starts an index build of
	// the table there, while the drop's session is being set up.
	beforeCheck func(ctx context.Context, index string)
}

// retirementDrop is one index retireIndex owes a drop: its name and what the log line calls it.
type retirementDrop struct{ name, what string }

// retirementState is what readRetirementState reads of a retired index's table.
type retirementState struct {
	// stands reports that an index of the retired name is on the table, and readable that it is
	// valid, ready and live.
	stands, readable bool
	// leftovers are the verified leftovers of a concurrent rebuild of it (readRetirementStateSQL).
	leftovers []string
	// builds are the index builds in progress on the table, each with its backend.
	builds []string
}

// owed is each drop state holds for index, the retired index first.
func (state retirementState) owed(index retiredIndex) []retirementDrop {
	var owed []retirementDrop
	if state.stands {
		what := "retired index"
		if !state.readable {
			what = "retired index a cut-short drop left not valid"
		}
		owed = append(owed, retirementDrop{index.name, what})
	}
	for _, leftover := range state.leftovers {
		owed = append(owed, retirementDrop{leftover, "leftover of a concurrent rebuild"})
	}
	return owed
}

// qualifiedNames is each drop's index, schema-qualified.
func qualifiedNames(index retiredIndex, drops []retirementDrop) []string {
	names := make([]string, 0, len(drops))
	for _, each := range drops {
		names = append(names, index.qualified(each.name))
	}
	return names
}

// readRetirementStateSQL reads, in one statement, on the table $1 names: whether the index $2
// stands and whether it is valid, ready and live; the name of each other index whose definition is
// $3's with its own name and which is not valid, ready and live; and each index build in progress
// in this database on that table, or on a table this login cannot read (relid null), with its
// backend, its phase and the index it builds.
const readRetirementStateSQL = `select
	exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2),
	coalesce((select ` + searchIndexReadable + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2), false),
	coalesce((select array_agg(c.relname::text order by c.relname)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname <> $2
		  and not (` + searchIndexReadable + `)
		  and pg_get_indexdef(i.indexrelid) = format($3, c.relname)), '{}'),
	coalesce((select array_agg(format('pid %s, %s, index %s', p.pid, coalesce(p.phase, 'phase unreadable'),
			coalesce(p.index_relid::regclass::text, 'unreadable')) order by p.pid)
		from pg_stat_progress_create_index p
		where p.datid = (select oid from pg_database where datname = current_database())
		  and (p.relid is null or p.relid = to_regclass($1))), '{}')`

// readRetirementState reads index's table as readRetirementStateSQL says.
func readRetirementState(ctx context.Context, conn *pgx.Conn, index retiredIndex) (retirementState, error) {
	var state retirementState
	if err := conn.QueryRow(ctx, readRetirementStateSQL, index.qualifiedTable(), index.name, index.definition).
		Scan(&state.stands, &state.readable, &state.leftovers, &state.builds); err != nil {
		return retirementState{}, fmt.Errorf("read the catalog's state of the retired index %s: %w", index.qualified(index.name), err)
	}
	return state, nil
}

// dropRetiredIndex drops next, an index of index's table, on conn through the runner's concurrent
// drop (pgmigrate.Locking.ExecIndexDrop), logging its start, as next.what says, and its end with how
// long it took. A lock wait that timed out answers ErrIndexRetirementDeferred joined to the runner's
// *pgmigrate.LockTimeoutError, and a deadlock with a maintenance backend answers it joined to the
// runner's *pgmigrate.DeadlockWithMaintenanceError: neither marked the index, and a later try
// drops it.
//
// Its last check of the catalog runs on the drop's own session once ExecIndexDrop has set it up,
// just before the drop is sent (the IndexDrop's Before), and sends no drop where it fails: while
// an index build of the table is in progress it answers ErrIndexRetirementDeferred, naming the
// builds, and where next is no longer owed a drop (a rebuild finished it, or another session
// dropped it) it answers skipped, so retireIndex reads the catalog again. Only that refusal alone
// is a skip: one joined to an error of the session settings' restore is answered as an error, so
// the restore's failure is not lost. One round trip, the drop's own, is left between that check and
// the drop's snapshot; a build that starts in it, or one that waits for the table's lock behind
// another session, which pg_stat_progress_create_index lists only once it holds that lock, can
// still meet the drop. beforeCheck, when a test sets it, runs at the start of that check.
func dropRetiredIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, index retiredIndex, next retirementDrop, beforeCheck func(context.Context, string)) (skipped bool, err error) {
	qualified := index.qualified(next.name)
	var started time.Time
	var notOwed error
	drop := pgmigrate.IndexDrop{Name: "index retirement " + qualified, Schema: index.schema, Index: next.name,
		Before: func(ctx context.Context, session *pgx.Conn) error {
			if beforeCheck != nil {
				beforeCheck(ctx, qualified)
			}
			state, err := readRetirementState(ctx, session, index)
			if err != nil {
				return fmt.Errorf("its last check before the drop, which sent no drop: %w", err)
			}
			if len(state.builds) != 0 {
				return fmt.Errorf("%w: %s waits while an index build of %s is in progress (%s)",
					ErrIndexRetirementDeferred, qualified, index.qualifiedTable(), strings.Join(state.builds, "; "))
			}
			if !slices.ContainsFunc(state.owed(index), func(owed retirementDrop) bool { return owed.name == next.name }) {
				notOwed = fmt.Errorf("%s is no longer owed a drop by its last check, which sent no drop (a rebuild finished it, or another session dropped it)", qualified)
				return notOwed
			}
			started = time.Now()
			slog.Info(indexRetirementDropLine, "index", qualified, "as", next.what)
			return nil
		}}
	if err := locking.ExecIndexDrop(ctx, conn, drop, nil); err != nil {
		if notOwed != nil && err == notOwed {
			return true, nil
		}
		var timedOut *pgmigrate.LockTimeoutError
		var deadlock *pgmigrate.DeadlockWithMaintenanceError
		if errors.As(err, &timedOut) || errors.As(err, &deadlock) {
			return false, deferredRetirementError(err)
		}
		if errors.Is(err, ErrIndexRetirementDeferred) {
			return false, err
		}
		return false, fmt.Errorf("drop the retired index %s: %w", qualified, err)
	}
	slog.Info(indexRetirementDroppedLine, "index", qualified, "took", time.Since(started).String())
	return false, nil
}

// deferredRetirementError joins ErrIndexRetirementDeferred to the reason a drop was deferred: the
// runner's *pgmigrate.LockTimeoutError, or its *pgmigrate.DeadlockWithMaintenanceError. It renders
// its message when it is read, not when it is made, so the holders' diagnosis that
// DiagnoseLockTimeout fills on a *pgmigrate.LockTimeoutError after the attempt returns
// (finishIndexBuildSession) reaches the message; a fmt.Errorf wrap would write its message once,
// before that diagnosis exists, and leave it out (pgmigrate's DiagnoseLockTimeout doc).
func deferredRetirementError(err error) error {
	return deferredRetirement{err}
}

// deferredRetirement is ErrIndexRetirementDeferred joined to the reason a drop was deferred, whose
// message is built when it is read. Unwrap returns both, so errors.Is finds the sentinel and
// errors.As finds the *pgmigrate.LockTimeoutError or the *pgmigrate.DeadlockWithMaintenanceError.
type deferredRetirement struct{ reason error }

func (d deferredRetirement) Error() string {
	return ErrIndexRetirementDeferred.Error() + ": " + d.reason.Error()
}

func (d deferredRetirement) Unwrap() []error { return []error{ErrIndexRetirementDeferred, d.reason} }

// The two lines RetireIndexes writes for each index it drops: the drop's start and its end.
const (
	indexRetirementDropLine    = "dispatch: dropping a retired index concurrently"
	indexRetirementDroppedLine = "dispatch: dropped a retired index"
)
