package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type retiredIndex struct {
	schema, table, name string
	definition          string
	build               string
}

var retiredIndexes = []retiredIndex{{
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_cosine",
	definition: "CREATE INDEX %I ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)",
	build:      "using hnsw (embedding vector_cosine_ops) where embedding is not null",
}}

func (r retiredIndex) qualified(name string) string {
	return r.schema + "." + name
}

func (r retiredIndex) qualifiedTable() string {
	return pgx.Identifier{r.schema, r.table}.Sanitize()
}

// RetiredIndexes is the schema-qualified name of every index this release retires, in the form
// IndexRetired reads: the schema and the index as the catalog spells them (pg_namespace.nspname and
// pg_class.relname), unquoted, joined by a dot. A rebuild of the database's indexes must rebuild
// none of them.
func RetiredIndexes() []string {
	names := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		names[i] = index.qualified(index.name)
	}
	return names
}

// IndexRetired reports whether qualifiedName, an index's schema and name as the catalog spells
// them (pg_namespace.nspname and pg_class.relname), unquoted and joined by a dot, names an index
// this release retires (RetiredIndexes). A rebuild of the database's indexes must rebuild no index
// it answers true for. A name without its schema is no retired index's.
func IndexRetired(qualifiedName string) bool {
	return slices.ContainsFunc(retiredIndexes, func(index retiredIndex) bool {
		return index.qualified(index.name) == qualifiedName
	})
}

// IndexRetirementLockKey is the session-level advisory key RetireIndexes holds, on the one
// connection its drops run on, for as long as it drops: "RETIREIX" as a 64-bit key, which no
// hashtext key reaches, for the reason processes.registryLock gives. A second process that finds it
// held drops nothing (ErrIndexRetirementHeld), so two processes of a roll never drop one index at
// once.
const IndexRetirementLockKey int64 = 0x5245544952454958

const indexRetirementKeyName = "the index retirement's advisory lock"

// ErrIndexRetirementHeld is what RetireIndexes answers, having dropped nothing, where another
// session holds IndexRetirementLockKey: another process retiring the same indexes.
var ErrIndexRetirementHeld = errors.New("another session holds the index retirement's advisory lock (store.IndexRetirementLockKey), so this process drops nothing now")

// ErrIndexRetirementDeferred is what RetireIndexes answers, joined to the reason, where it left a
// retired index or a leftover of one standing for a later try: one of its drops waited past
// pgmigrate.IndexBuildLockTimeout for a lock another session holds (a *pgmigrate.LockTimeoutError,
// which errors.As finds in the answer); an index build of the retired index's table is in
// progress, which may own a leftover the catalog reads as not valid; or an index stands again
// after its drop, being made again by some session.
var ErrIndexRetirementDeferred = errors.New("the retirement of an index is deferred to a later try")

// RetireIndexes drops each index this release retires (retiredIndexes) and each verified leftover of
// one, and answers the schema-qualified name of each index it dropped. The server runs it in the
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
	for _, index := range retiredIndexes {
		gone, err := retireIndex(ctx, conn, locking, index, s.retirementHooks)
		dropped = append(dropped, gone...)
		if err != nil {
			return dropped, err
		}
	}
	return dropped, nil
}

const indexRetirementOwedSQL = `select exists (
	select from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass($1)
	  and (c.relname = $2
	    or (not (` + searchIndexReadable + `) and pg_get_indexdef(i.indexrelid) = format($3, c.relname))))`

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
	return false, nil
}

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
			continue
		}
		dropped = append(dropped, index.qualified(next.name))
		if hooks.afterDrop != nil {
			hooks.afterDrop(ctx, index.qualified(next.name))
		}
	}
}

type retirementHooks struct {
	afterDrop   func(ctx context.Context, index string)
	beforeCheck func(ctx context.Context, index string)
}

type retirementDrop struct{ name, what string }

type retirementState struct {
	stands, readable bool
	leftovers        []string
	builds           []string
}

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

func qualifiedNames(index retiredIndex, drops []retirementDrop) []string {
	names := make([]string, 0, len(drops))
	for _, each := range drops {
		names = append(names, index.qualified(each.name))
	}
	return names
}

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

func readRetirementState(ctx context.Context, conn *pgx.Conn, index retiredIndex) (retirementState, error) {
	var state retirementState
	if err := conn.QueryRow(ctx, readRetirementStateSQL, index.qualifiedTable(), index.name, index.definition).
		Scan(&state.stands, &state.readable, &state.leftovers, &state.builds); err != nil {
		return retirementState{}, fmt.Errorf("read the catalog's state of the retired index %s: %w", index.qualified(index.name), err)
	}
	return state, nil
}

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
		if errors.As(err, &timedOut) {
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

func deferredRetirementError(err error) error {
	return deferredRetirement{err}
}

type deferredRetirement struct{ reason error }

func (d deferredRetirement) Error() string {
	return ErrIndexRetirementDeferred.Error() + ": " + d.reason.Error()
}

func (d deferredRetirement) Unwrap() []error { return []error{ErrIndexRetirementDeferred, d.reason} }

const (
	indexRetirementDropLine    = "dispatch: dropping a retired index concurrently"
	indexRetirementDroppedLine = "dispatch: dropped a retired index"
)
