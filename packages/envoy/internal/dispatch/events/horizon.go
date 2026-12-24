// # Safe horizon
//
// Event ids come from one sequence, events_id_seq, and a transaction draws its id when it inserts
// its row, which becomes visible only when the transaction commits. Two writes that do not wait
// for each other can therefore commit out of id order: the write that drew id 7 can still be open
// after the write that drew id 8 has committed. A reader that pages the log by a global id cursor
// (id > cursor), read 8 and moved its cursor there would never read 7. Such a reader reads only
// up to the safe horizon H, the highest id at or below which every event is final: committed and
// visible to every later statement, or rolled back for good. A Horizon computes H from Postgres's
// own bookkeeping of the transactions of Dispatch's database that write the event log.
//
// An observation is one transaction of its own, sent as one batch, that runs two statements. The
// first (markSQL) reads A, the newest id visible to its snapshot S, the created_at of the event at
// A (which persisting H stamps it with), and X, the observer's own transaction id, which
// pg_current_xact_id assigns while the statement runs, after S was taken. The second
// (oldestEventWriterSQL), which runs after S, reads the oldest transaction id held by an event
// writer: a transaction of this database that holds RowExclusiveLock on events, including a
// prepared transaction with that lock. It finds none when no such transaction is open.
//
// A is final once no event writer holds a transaction id below X. Take any transaction T that
// owns an id g <= A and had not committed when S was taken. T held its transaction id before
// nextval handed it g: that is the writer invariant. Broker.Append, the transactional migration
// runner (Store.applyMigrationOnce), and legiontest.insertEvents keep it by taking their
// transaction id before the event insert's default runs. nextval handed out g before it handed
// out A, because events_id_seq has CACHE 1, so every backend draws from the one shared counter in
// time order. A's row had committed before S was taken, and X was assigned after S. So xid(T) < X.
// Its insert also locked events, RowExclusiveLock, before its default drew g, and holds it until T
// ends, so T has been an event writer since before S. Postgres releases a transaction's locks only
// after its commit is visible to every later snapshot, or after it has rolled back. So a read of
// the event writers, run after S, that finds none below X shows T had ended: its row is visible
// to every later statement, or it rolled back and g is a gap for good.
//
// The id-draw rule: online event writers draw each event id through the insert's column default;
// nothing else may draw an event id or move events_id_seq, and no event row takes its id any other
// way. Two tests check the migrations for the conditions below, and for no others; semantic review
// covers every other route by which an event id could be drawn, or events_id_seq moved, outside
// that default.
//
// store.TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault reads the migrations the store runs,
// each *.up.sql but a migration baseline (below). It fails when it reads none, and otherwise
// parses each one with libpg_query (eventidtest.Analyze), which reads SQL text as PostgreSQL does
// under its default settings. It walks each statement's tree, with the bodies of SQL and PL/pgSQL
// routines and DO blocks (each PL/pgSQL expression read as SQL), constant EXECUTE strings, the
// statement an EXECUTE's integer format() call (defined below) runs, read with 0 in each %s and
// '0' in each %L, the statement an EXECUTE's session-name format() call (defined below) runs, read
// with each literal as %L writes it and the placeholder text in each %I, and the constant query of
// a direct ts_stat or ts_rewrite call.
// Here a name is a String node of that tree, compared whole: a part of a name list (a type,
// operator, collation or column reference, or an object that a CREATE FUNCTION, DROP, COMMENT or
// other statement names by a name list), an enum label of a CREATE TYPE ... AS ENUM, or an option's
// value written as a word or a string. A called function's name is not a name: the rules below
// match a call by the last part of its name, and read the rest only where they say so. A relation
// held in a RangeVar node (the table of a CREATE TABLE, CREATE VIEW, CREATE SEQUENCE, ALTER TABLE,
// INSERT or FROM, say; a DROP names its objects by name lists), a column definition's or index's
// name, an INSERT or UPDATE target column, a select-list alias, a CREATE EXTENSION's name and an
// option's name are plain fields of their nodes, not names. A string constant is an A_Const string,
// searched as text; a routine or DO block body is parsed and read as code, not searched, but for
// the word alias, which the integer format() rule below searches the whole body for, comments and
// strings included. ALTER TABLE below means every statement libpg_query parses as one: ALTER
// FOREIGN TABLE, ALTER VIEW, ALTER MATERIALIZED VIEW, ALTER INDEX and ALTER SEQUENCE ... OWNER TO
// among them. Each comparison a refusal below rests on ignores case, but for extension names and a
// double-quoted part of a sequence name, which are compared as written; the exempt spellings below
// must match exactly. White space is PostgreSQL's: a space, tab, newline, carriage return, form
// feed or vertical tab (eventidtest's whiteSpace). It refuses:
//   - a call of nextval or setval unless it is spelled bare or as pg_catalog's (what a bare name
//     resolves to is the catalog guard's check) and its first argument is one string constant,
//     with no cast, holding a sequence name with or without its schema, each part a plain
//     identifier (a letter, _ or non-ASCII character, then letters, digits, _, $ or non-ASCII
//     characters) or a double-quoted one (letters, digits, _, ., $, white space and non-ASCII
//     characters), with white space allowed around each part, whose last part, an unquoted one
//     folded to lower case, is not events_id_seq; so an OID, a three-part name, any other
//     character, and events_id_seq in any schema are refused; and a call of currval other than
//     pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'));
//   - nextval or setval as a name, or anywhere in a string constant;
//   - a routine a statement creates or renames under the name format, in any schema: a CREATE
//     FUNCTION, CREATE PROCEDURE or CREATE AGGREGATE of that name, or an ALTER FUNCTION,
//     PROCEDURE, ROUTINE or AGGREGATE ... RENAME TO format;
//   - an ALTER SEQUENCE, an ALTER TABLE, a rename or a SET SCHEMA whose relation is named
//     events_id_seq, in any schema; an ALTER TABLE of events (no schema, or public) that sets or
//     drops column id's default or identity; and every TRUNCATE ... RESTART IDENTITY;
//   - an INSERT, MERGE or COPY FROM into events (no schema, or public) that lists no columns, and
//     an INSERT (its ON CONFLICT DO UPDATE included), MERGE, UPDATE or COPY FROM of events (no
//     schema, or public) that writes column id;
//   - a CREATE TABLE or CREATE FOREIGN TABLE that inherits from events (no schema, or public), is
//     a partition of it or copies it with LIKE; an ALTER TABLE ... INHERIT of it; and an ALTER
//     TABLE of it that attaches a partition;
//   - standard_conforming_strings, backslash_quote or client_encoding
//     (eventidtest.TextReadingSettings) as a name, a called function's name or anywhere in a
//     string constant; RESET ALL; DISCARD ALL; a call of set_config whose first argument is
//     missing or is not one string constant with no cast; set_config as a name or anywhere in a
//     string constant; pg_reload_conf, lo_export and adminpack's pg_file_write, pg_file_rename,
//     pg_file_unlink and pg_file_sync as a name, a called function's name or anywhere in a string
//     constant; any setting or function this bullet names (but adminpack itself), or any function
//     the dblink and query-function bullet below names (but its extensions), as the setting a SET
//     (SET NAMES included), SET LOCAL, RESET, routine SET clause, or ALTER DATABASE, ALTER ROLE,
//     ALTER SYSTEM, ALTER FUNCTION, ALTER PROCEDURE or ALTER ROUTINE ... SET or RESET names; and
//     COPY TO a server file;
//   - an INSERT, UPDATE, DELETE, MERGE or COPY FROM of a relation in pg_catalog or named pg_*, in
//     any schema; and a view, a materialized view or a rule action whose query names one, at any
//     depth;
//   - dblink, dblink_exec, dblink_send_query, dblink_open, query_to_xml, query_to_xmlschema and
//     query_to_xml_and_xmlschema as a name, a called function's name, or a whole identifier in a
//     string constant, that is, with no ASCII letter, digit or _ on either side; ts_stat and
//     ts_rewrite the same, except that a direct call's query is parsed and read when it is one
//     string constant with no cast (ts_rewrite's three-tsquery form runs none and passes); a
//     PL/pgSQL FOR ... IN EXECUTE, OPEN ... FOR EXECUTE or RETURN QUERY EXECUTE whose query is not
//     one string constant with no cast, and an EXECUTE whose query is not that, an integer format()
//     call or a session-name format() call, a query being read as any of them only where it is the
//     one target of a SELECT with nothing else (no FROM, WHERE, GROUP BY, HAVING, WINDOW, ORDER BY,
//     LIMIT, OFFSET, DISTINCT, locking clause or set operation); COPY with PROGRAM; and a CREATE
//     EXTENSION of anything but btree_gin, pg_textsearch and vector. An integer format() call calls
//     format, spelled bare or as pg_catalog's, with no VARIADIC and no aggregate or window clause
//     (ORDER BY, FILTER, WITHIN GROUP, OVER, DISTINCT); its first argument is one string constant
//     with no cast, its template, and it has at least one other, each an integer literal or a
//     variable named by one bare name, where every variable of that name in the routine is declared
//     in a DECLARE section as smallint, integer, bigint or int, written unquoted in ASCII letters
//     of either case with nothing around it but white space (a variable PL/pgSQL declares itself,
//     such as a parameter or a FOR loop's, is not, nor is one declared with %TYPE, whatever type
//     that names), and the routine's body holds no word alias; the rule takes those keywords, which
//     the grammar maps to pg_catalog's int2, int4 and int8 on any search path, to mean those types
//     as Postgres made them: the catalog guard checks them only after the last migration, and a
//     migration that renames a type or domain in pg_catalog, moves one into or out of pg_catalog
//     with SET SCHEMA, or creates one in pg_catalog, and puts the integer types back before the
//     last migration ends, is covered by review, not by either guard; its template holds no $,
//     backslash, -- or /*, and no % but one %s or %L for each other argument, each outside every
//     quote, with the template's edge, white space, ( or , before it and the template's edge, white
//     space, ) or , after it (what a bare format resolves to is kept pg_catalog's by the routine
//     rule above and by the catalog guard). A session-name format() call calls format spelled and
//     shaped as above (bare or as pg_catalog's, no VARIADIC and no aggregate or window clause, a
//     template of one string constant with no cast and at least one other argument), its template
//     following the same rules with one %L or %I in place of each %s or %L, one for each other
//     argument, where a %L writes one string constant with no cast that holds no backslash, as
//     format() does, and a %I writes a name of the session the statement runs in (current_user,
//     session_user, current_role or current_catalog, or current_database() spelled bare or as
//     pg_catalog's, with no argument and no clause); its formatted statement holds the placeholder
//     text eventidtest_session_name where each %I stands, and that text (compared as written)
//     nowhere in its parse tree but as the role or the IN DATABASE database of an ALTER ROLE (or
//     ALTER USER) ... SET or RESET, or as the database of an ALTER DATABASE ... SET or RESET: there
//     the statement changes that name's default while it reads and runs nothing by it, so any name
//     is harmless (why a bare current_database(), which may be a migration's own function, may
//     stand), and the formatted statement is walked as a constant EXECUTE string, which judges the
//     setting it names;
//   - a routine or DO block in a language other than sql or plpgsql, a routine with a
//     SQL-standard body in a language other than sql, or a routine or DO block whose body the
//     guard does not find or libpg_query cannot parse; a constant EXECUTE string, constant query
//     or PL/pgSQL expression libpg_query cannot parse; a PL/pgSQL EXECUTE, FOR ... IN EXECUTE,
//     OPEN or RETURN QUERY node, or the dynamic query of one, of a shape the guard does not
//     expect; a PL/pgSQL record variable (each PLpgSQL_rec with a line number, but a cursor FOR
//     loop's variable) whose line holds no token other than comments, or holds a :=, = or
//     DEFAULT token on that line or, where the line does not end with ';', up to the next ';';
//     the body of a PL/pgSQL routine or DO block with such a variable, where libpg_query's
//     scanner cannot read it though its parser accepted it; and a migration libpg_query cannot
//     parse, or whose parse tree the guard cannot decode, a parser panic in any text it reads
//     included.
//
// store.TestOnlyTheEventsIDDefaultDrawsFromItsSequence reads the catalog the migrations build,
// under search_path pg_catalog, pg_temp, with events and events_id_seq meaning public's, and
// refuses it unless: only events.id's own default depends on events_id_seq in pg_depend (a body
// written as a string, in SQL or PL/pgSQL, a DO block, an operator or a cast records no
// dependency, so this check does not see a draw there); that default's text is
// nextval('public.events_id_seq'::regclass); public.events has no child or partition and is a
// plain table; events_id_seq has CACHE 1, INCREMENT 1 and NO CYCLE; no function but Postgres's
// own has the name, oid or C function of currval, nextval, setval, lastval or
// pg_get_serial_sequence, or the name or C function of set_config, pg_reload_conf, lo_export or
// format; pg_catalog's int2, int4 and int8 are Postgres's own base types (oids 21, 23 and 20); no
// function's SET clause sets one of eventidtest.TextReadingSettings; and each function in a
// language other than sql or plpgsql was made by initdb or belongs to an extension.
//
// Three writers set event ids on purpose, outside these checks. The offline seed copies events
// with explicit ids and setvals events_id_seq past them
// (packages/envoy/cmd/dispatch-seed/write_events.go), into an empty database it migrated, which
// no server is expected to serve while it runs; the seed does not enforce that. The E2E reset
// deletes the events and restarts their sequence between browser scenarios
// (packages/dispatch/e2e/reset.ts). An operator's log reset, truncate events restart identity,
// restarts it the same way, and the readers of packages/envoy/internal/dispatch/events/reset.go
// tell either reset from a quiet log. A migration's down file (*.down.sql) is a rollback an
// operator runs by hand, which the store never runs (pgmigrate keeps it as text alone), so it is
// outside these checks too, and review covers it. A migration baseline (a file whose first line is
// -- pgmigrate:baseline, internal/pgmigrate/baseline.go) is outside
// store.TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault. The store runs its statements only on
// a database whose version table records nothing (Store.executeBaselineWith). They create events
// and events_id_seq in the transaction that records the baseline, so no other transaction sees
// either before it commits; they insert no event; and their setval('public.events_id_seq', 1,
// false) leaves the sequence as its CREATE SEQUENCE made it. The rest is pg_dump's text of what the
// files it covers built, each of which that test reads, with the cut's UPDATE statements and a
// covered file's guard statements. cmd/baseline's proof (baseline_prove_test, in every merge group)
// holds a database the baseline builds equal to one its files build, sequence states included. The
// store package's template ladder (openMigratedTestStore) applies each file and only records the
// baseline, so store.TestOnlyTheEventsIDDefaultDrawsFromItsSequence reads what the files built;
// storetest.Open's template runs the baseline. Go statements must keep the same writer invariant
// and id-draw rule. The Go insert guard
// (api.TestOnlyTheBrokerInsertsEvents) counts INSERT spelling, not COPY or UPDATE; Go review also
// covers indirect writer forms outside the SQL guards' stated coverage. LatestEventID reads the
// insert's currval through pg_catalog's own functions and draws nothing.
//
// Every insert holds RowExclusiveLock even if its transaction also holds a stronger lock; a
// maintenance lock of another mode alone holds no event id. A lock whose transaction id is not
// listed proves nothing when the lock table is read, so that read keeps it as an undated writer
// and answers 0. The fast path below can still pass it: by the writer invariant, a transaction
// with no id has drawn no event id, so one it draws later is above A.
//
// The proof comes from such a read: the observation's own second statement, or a later
// observation's. An observation whose own read finds no event writer below its X proves itself,
// and records H = A at once. One whose read finds one waits for a later observation, which proves
// every pending observation whose X is below the oldest event writer its own read found. H is the
// A of the newest observation so proven, and it only grows until Reset. The check holds whatever
// order observations ran in: an event writer that held an earlier observation back stays in every
// later read until it ends.
//
// X, not the snapshot, bounds the writers that can matter, and the xmax hole is why. A snapshot's
// xmax is one past the newest transaction id that had completed, and a transaction holding an id
// at or above xmax is not listed in its in-progress list at all (Postgres documents that "there
// might be in-progress IDs higher than xmax"). Say T2 takes transaction id 100, T takes 101 and
// inserts event 7, then T2 inserts event 8 and commits. A snapshot taken now has xmin = xmax =
// 101, lists nothing in progress and sees 8, while T is still open holding 7. The observer's own
// X, assigned after the snapshot, is at least 102, so the read finds T, an event writer holding
// 101, below it, and no observation proves 8 until T ends.
//
// # Cadence
//
// An observation whose own read proves it needs no other, so an id a reader sees commit while no
// event write of this database is open is final in the read that saw it. Otherwise it is proven by
// the next observation at the earliest, and only by one whose read found every event writer older
// than the first observer ended. Gap tells a reader which of the two it waits for. When the
// newest observation is the only one unproven (GapUnproven), every event writer that held back the
// ones before it had ended when its read ran, so observing again at once proves it unless an event
// writer older than its observer is still open: the reader observes again at once rather than
// after a delay. When an older observation is still unproven (GapHeld), an event writer older than
// that observation's observer was still open when the newest read ran, and observing again proves
// nothing until that writer ends: the reader waits for a commit to be announced, which every
// event write does (pg_notify on dispatch_events), with a bounded fallback for one that ends
// unannounced, as a rollback does. Await runs the same cadence with its backoff as that fallback.
//
// # Costs
//
// Only Dispatch's own event writes hold H back. A transaction in another database on the Postgres
// instance (another service's on the same Cloud SQL instance, an operator's open psql session, a
// database being dropped) holds no event id, and neither does a transaction of this database that
// only reads or writes other tables: none of them holds H back, whatever transaction id it holds.
// So H trails the longest event write open in Dispatch's database. That delays live readers only;
// it blocks no writer. A pending observation older than five seconds logs a warning naming the
// oldest event writer, so a stall can be found. An observation that fails logs its error, and an
// Await whose every observation has failed for ten seconds returns that error to its caller
// rather than wait on. One whose statements have run ten seconds without an answer
// (horizonObservationBound) is passed over: its callers start another beside it, with a warning
// that names it, and send it no cancel, and what it observes when it ends is dropped.
//
// Each observation consumes one transaction id, which brings anti-wraparound vacuum sooner. Its
// read of the event writers (oldestEventWriterSQL) first reads pg_stat_activity, one row per
// backend of the instance, for the transaction ids this database's backends hold; when none is
// older than the observer, that is the whole read. Any transaction of this database that took
// its transaction id before the observer's and is still open makes the read go on to pg_locks,
// whether it writes the event log or not: a write to any table, a row lock, an open session that
// wrote. That second read copies the whole instance's lock table, each lock-manager partition's
// lock held in shared mode while it does, so its cost grows with every lock held on the instance:
// on PostgreSQL 18.6, with 5,000 locks held in another database, the whole observation took 2 to
// 6.4 ms with that read and under 0.9 ms without it (pull request #4913). A Horizon observes only
// when a caller asks it to (Safe, Await): the relay on each dispatch_events
// notification and, while a gap is open, at once (GapUnproven) or every 10 to 250 ms (GapHeld);
// a references read since a cursor, the suggestion outcome sweep and the keyword fill on their
// own reads. No timer of its own starts one, so a process whose readers are idle observes
// nothing, and concurrent callers share one observation.
//
// # Primary only
//
// Observations, and every read capped at H, run on the primary. A hot standby refuses
// pg_current_xact_id, and a standby that has not yet replayed a committed row would serve a read
// at or below H without it.
//
// # A read at a past time
//
// A Horizon is machinery: it reads the event log as it stands now, also for a read at a past
// time (asof), which bounds its page by H and by the newest event at its cut. So each statement
// here names the log with its schema, public.events, as each deliberate read of the present log
// at a cut does (asof.AsksWordingUnknownStatement, store.TextVersionsAt): the name shows that the
// read is of the present. A shadow is a WITH member of the same name that the store puts in
// front of a statement under a cut (asof.Bind), which a schema-qualified name does not read. The
// caller of a read at a cut waits for H under no cut (asof.WithoutCut): where H observes through
// the shared request pool, that pool refuses under a cut the connection an observation or a mark
// waits for (store.Pool.Acquire).
package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	// horizonPendingLimit bounds the observations waiting for a later one to prove them safe. An
	// entry is 48 bytes, so the list stays under 48 KiB. Writes that overlap without a break keep
	// every observation unproven for D, the length of the open transactions they overlap. While
	// fewer than horizonPendingLimit observations come in D, every one is kept, and H reaches each
	// as soon as a later observation proves it. Past that, thinPending spreads the kept observations
	// evenly over D rather than starve the newest, so H trails by at most about
	// 4D/horizonPendingLimit more.
	horizonPendingLimit = 1024
	// Await's re-observation backoff (horizonBackoff) while an older observation is held (GapHeld),
	// or while observations fail: 10 ms doubling to 250 ms. An unproven newest observation alone
	// (GapUnproven) is observed again at once. horizonBackoffMin, the base, is how soon a reader
	// held by a transaction that ends at once observes again, so such a hold costs it about 10 ms.
	// horizonBackoffMax, the cap, bounds both what a held reader costs the database, one short
	// observation every 250 ms for as long as the transaction stays open, and how late, past that
	// transaction's end, the reader observes the horizon move.
	horizonBackoffMin = 10 * time.Millisecond
	horizonBackoffMax = 250 * time.Millisecond
	// horizonAwaitFailFor is how long Await keeps re-observing while every observation fails
	// before it returns the last one's error; one observation that succeeds starts it again. Its
	// long-lived caller (the event relay, at the start of each generation of it) waits on a
	// lifetime, not a request, so without it an observation that never succeeds (a
	// horizon pool that cannot dial, say) would leave it waiting for ever with no error to log
	// or retry on. Ten seconds is forty retries at Await's longest backoff: long enough to ride
	// out a redial, short enough that the caller's own warning and retry come soon.
	horizonAwaitFailFor = 10 * time.Second
	// A pending observation older than horizonStallAfter logs a warning, at most once every
	// horizonWarnEvery, so a transaction held open for minutes names itself without flooding
	// the log.
	horizonStallAfter = 5 * time.Second
	horizonWarnEvery  = 30 * time.Second
	// StallWarning is the message warnStall logs. A test in another package (cmd/dispatch)
	// matches it to tell "the server is waiting on a transaction" from "the server is wedged",
	// so rewording it is a contract change, which that test catches.
	StallWarning = "dispatch: event horizon held back by an open transaction; live event readers wait for it"
	// horizonDiagnosisTimeout bounds the stall warning's read of the event writers
	// (StallHolderSQL), which runs after the observation and must never hold up a reader for long.
	horizonDiagnosisTimeout = 2 * time.Second
	// horizonPersistEvery bounds how often a Horizon that persists (PersistProven) tries to write
	// its H to event_horizon: at most once a second, by the observation that finds H above what it
	// wrote, whether the last try succeeded or failed.
	horizonPersistEvery = time.Second
	// horizonPersistTimeout bounds one such write.
	horizonPersistTimeout = 2 * time.Second
	// horizonObservationBound is how long an observation's statements may run, from their send,
	// before its callers stop waiting on it and start another (observe). An observation takes
	// under 10 ms (the "Costs" section), so a bound a thousand times that is reached by a
	// connection or a backend that has stopped answering, not by one that load slows: each
	// observation started beside a running one costs a transaction id and holds the horizon pool's
	// other connection. It is no longer than Await rides out failing observations
	// (horizonAwaitFailFor), so a hung observation holds a reader no longer than failing ones do.
	// Passing one over sends it no cancel: its statements run on.
	horizonObservationBound = 10 * time.Second
	// horizonLagEvery bounds how often an observation logs the horizon's lag behind the head
	// (LagMeasurement): at most once a second, so a process under a flood of event notifications
	// records the lag that drives live-reader staleness without a line per observation. A stall
	// over horizonStallAfter is its own warning (StallWarning); this line is the measurement that
	// shows a lag climbing before it crosses that threshold, so a regression like a settler that
	// holds the horizon shows up without a log grep.
	horizonLagEvery = time.Second
	// LagMeasurement is the message an observation logs with the horizon's lag. A dashboard reads
	// its lag_ms field; rewording it is a contract change. A caller that passes over an observation
	// (observe) logs it for that one too, with passed_over=true, so the gauge keeps reporting while
	// observations stop answering.
	LagMeasurement = "dispatch: event horizon lag behind the head"
)

var horizonBackoff = retry.Backoff{Base: horizonBackoffMin, Cap: horizonBackoffMax}

const persistHorizonSQL = `
	insert into event_horizon (id, safe, safe_at)
	select 1, e.id, e.created_at from public.events e where e.id = $1 and e.created_at = $2
	on conflict (id) do update set safe = excluded.safe, safe_at = excluded.safe_at, updated_at = now()
	where event_horizon.safe < excluded.safe
		or not exists (select 1 from public.events e where e.id = event_horizon.safe and e.created_at = event_horizon.safe_at)
`

const persistedHorizonSQL = `
	select coalesce((select h.safe from event_horizon h
		join public.events e on e.id = h.safe and e.created_at = h.safe_at
		where h.id = 1), 0)
`

var StallHolderSQL = "with" + eventWritersFrom("pg_locks", "pg_snapshot_xmax(pg_current_snapshot())") + `
	select kind, pid, started, state, application_name, database, query from (
		select 'backend' as kind, a.pid, a.xact_start as started, coalesce(a.state, '') as state,
			coalesce(a.application_name, '') as application_name, coalesce(a.datname::text, '') as database,
			left(coalesce(a.query, ''), 90) as query, w.xid
		from writers w join pg_stat_activity a on a.pid = w.pid
		union all
		select 'prepared', 0, p.prepared, 'prepared', '', p.database::text,
			left('prepared transaction ' || p.gid || ' owned by ' || p.owner::text, 90), w.xid
		from writers w join pg_prepared_xacts p on p.transaction::text::numeric = mod(w.xid, 4294967296)
		where w.pid is null and p.database = current_database()
	) holder
	order by xid nulls first
	limit 1
`

type HorizonConn interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	Release()
}

type HorizonDB[C HorizonConn] interface {
	Acquire(ctx context.Context) (C, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults  // the persist write
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row // the stall diagnosis, WriterFloor and Persisted
}

type Horizon struct {
	db interface {
		SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
		QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	}
	acquire func(ctx context.Context) (HorizonConn, error)

	// clock is what Await waits on between observations (its backoff, horizonBackoff) and measures
	// horizonAwaitFailFor by, what an observation's bound (horizonObservationBound) runs on, and
	// what each recorded observation's moment, the warnings and the persist interval read;
	// stallAfter, warnEvery and logger are the warnings' thresholds and sink. NewHorizon sets the
	// production values, clock.Real() among them, and a test replaces them: a clocktest.Fake as
	// clock shows the test each wait Await arms and each bound an observation arms, and moves only
	// where the test moves it. A nil logger is slog.Default at the time of the warning.
	clock      clock.Clock
	stallAfter time.Duration
	warnEvery  time.Duration
	logger     *slog.Logger
	// afterObservationParked runs, outside the lock, each time a caller finds an observation
	// already in flight and parks on it rather than starting one of its own, before it waits on
	// it. Nothing in production sets it; the package's tests wait on it instead of sleeping for
	// callers to arrive, and some hold a caller in it, so that it waits only once later
	// observations have ended.
	afterObservationParked func()
	// afterObservationBoundary runs, outside the lock, each time Safe or Await has read the count
	// of observations started at its call (observationBoundary), before it looks for one. Nothing
	// in production sets it; the package's tests hold a caller in it to have it look only after
	// another caller has run an observation to its end.
	afterObservationBoundary func()
	// afterObservationStarted runs, outside the lock, each time a caller has started an
	// observation, before it waits for the whole of its run (finished). Nothing in production
	// sets it; the package's tests release a persist write they hold in it, so that a caller that
	// waited only for its observation's end (done), as each caller that joins one does, would
	// return while that write was still held. Some tests also hold the starter in it until its
	// observation has gone past its bound and ended (startOverdueStarter).
	afterObservationStarted func()
	// beforeOwnRunAwaited runs, outside the lock, each time a caller about to return finds that an
	// observation it started stood as h.ended and its run has not ended, before it waits for that run
	// (finished). Nothing in production sets it; the package's tests wait on it to know the caller
	// holds its return for a persist write they hold.
	beforeOwnRunAwaited func()

	mu sync.Mutex
	// generation counts Resets. An observation records only into the generation it started in,
	// so one in flight across a Reset cannot bring back what the Reset forgot; it never stands as
	// h.ended, and Safe answers no H from it.
	generation uint64
	// started counts observations ever started and is never reset: an observation's number is
	// its order, and Safe and Await each wait for one numbered above the count when called.
	// inFlight is the one a caller joins: the newest started, until it ends or a caller passes
	// over it (observe).
	started  uint64
	inFlight *horizonFlight
	// ended is the newest observation of this generation to have ended, recorded or failed, nil
	// before the first. run sets it only to one that ended while it still stood in h.inFlight, the
	// newest started then, so it is the highest numbered of those; never to one passed over, one
	// its starter abandoned or one of an earlier generation. Reset clears it. A caller takes it
	// when it is numbered above the count the caller waits past (observe).
	ended *horizonFlight
	// safe is H. safeThrough is the number of the newest observation H covers: proven safe, or
	// with an A at or below H when recorded or later. Both are this generation's.
	safe        int64
	safeThrough uint64
	// safeAt is the created_at of the event at safe, as the observation that saw it read it.
	safeAt time.Time
	// newest is the highest A observed this generation (Gap), and recorded the number of the newest
	// observation recorded this generation, which tells GapUnproven from GapHeld.
	newest   int64
	recorded uint64
	// pending holds the observations still waiting for a later one to prove them safe, oldest
	// first, each with an A above safe.
	pending []horizonObservation
	// warnedAt is when the last stall warning was logged, failWarnedAt when the last failed
	// observation was, and passWarnedAt when a caller last logged passing over an observation
	// past its bound.
	warnedAt     time.Time
	failWarnedAt time.Time
	passWarnedAt time.Time
	// lagLoggedAt is when an observation last logged the horizon's lag (LagMeasurement), so the
	// line comes at most once every horizonLagEvery.
	lagLoggedAt time.Time
	// diagnosing is whether a warnStall is in flight. Its read of the event writers runs on h.db,
	// which for a server is the horizon pool (horizonPoolSize, store/pool.go): the two
	// connections the horizon's own observations use. One diagnosis is bounded by
	// horizonDiagnosisTimeout and cannot overlap the next at the production warnEvery, but a
	// test process runs warnEvery an order of magnitude below that bound, and several
	// diagnoses at once would queue for those two connections, each queued acquire burning
	// its context into a diagnosis_error warning that names no holder, with the horizon's own
	// observation - the one the waiting reader needs - behind them. So one at a time.
	diagnosing bool
	// name is what the lag line (LagMeasurement) carries as horizon=, so a reader tells this
	// Horizon's lines from another's; NewHorizon sets "events" and Named changes it.
	name string
	// persist is whether H is written to event_horizon as it advances (PersistProven);
	// persistedSafe is the H last written this generation, persistedAt when the last write was
	// tried, succeeded or failed, and persisting whether a write is under way. persistWarnedAt is
	// when a failed write was last logged.
	persist         bool
	persistedSafe   int64
	persistedAt     time.Time
	persisting      bool
	persistWarnedAt time.Time
}

type horizonObservation struct {
	number uint64
	newest int64
	// newestAt is the created_at of the event at newest as the observation read it, zero when the
	// log was empty: what persisting an H of it stamps (persistHorizonSQL).
	newestAt   time.Time
	xid        uint64
	selfProven bool
	at         time.Time
}

func NewHorizon[C HorizonConn](db HorizonDB[C]) *Horizon {
	return &Horizon{
		db: db,
		acquire: func(ctx context.Context) (HorizonConn, error) {
			conn, err := db.Acquire(ctx)
			if err != nil {
				return nil, err
			}
			return conn, nil
		},
		clock:      clock.Real(),
		stallAfter: horizonStallAfter,
		warnEvery:  horizonWarnEvery,
		name:       "events",
	}
}

func (h *Horizon) Named(name string) *Horizon {
	h.name = name
	return h
}

type Gap int

const (
	GapNone Gap = iota
	GapUnproven
	GapHeld
)

func (h *Horizon) PersistProven() { h.persist = true }

func (h *Horizon) SetStallWarning(stallAfter, warnEvery time.Duration) {
	if stallAfter > 0 {
		h.stallAfter = stallAfter
	}
	if warnEvery > 0 {
		h.warnEvery = warnEvery
	}
}

func (h *Horizon) Persisted(ctx context.Context) (int64, error) {
	var safe int64
	if err := h.db.QueryRow(ctx, persistedHorizonSQL).Scan(&safe); err != nil {
		return 0, fmt.Errorf("read the persisted event horizon: %w", err)
	}
	return safe, nil
}

func (h *Horizon) Safe(ctx context.Context) (int64, error) {
	return h.safeOf(ctx, &ownRuns{})
}

func (h *Horizon) safeOf(ctx context.Context, own *ownRuns) (int64, error) {
	after := h.observationBoundary()
	for {
		number, generation, err := h.observe(ctx, after, own)
		if err != nil {
			return 0, err
		}
		h.mu.Lock()
		current, safe := generation == h.generation, h.safe
		h.mu.Unlock()
		if current {
			return safe, nil
		}
		after = number
	}
}

func (h *Horizon) Await(ctx context.Context) (int64, error) {
	return h.awaitOf(ctx, &ownRuns{})
}

func (h *Horizon) AwaitWithin(ctx, wait context.Context) (int64, error) {
	own := &ownRuns{}
	safe, err := h.awaitOf(wait, own)
	if err != nil && ctx.Err() == nil {
		safe, err = h.safeOf(ctx, own)
	}
	if ctx.Err() != nil {
		return 0, fmt.Errorf("await event horizon: %w", ctx.Err())
	}
	return safe, err
}

func (h *Horizon) awaitOf(ctx context.Context, own *ownRuns) (int64, error) {
	after := h.observationBoundary()
	taken := after
	var wait time.Duration
	var failed error
	var failingSince time.Time
	for {
		number, _, err := h.observe(ctx, taken, own)
		taken = max(taken, number)
		again := false
		if err == nil {
			failed = nil
			h.mu.Lock()
			proven, safe, gap := h.safeThrough > after, h.safe, h.gapLocked()
			if h.ended != nil {
				taken = max(taken, h.ended.number)
			}
			h.mu.Unlock()
			if proven {
				return safe, nil
			}
			again = gap == GapUnproven
		} else if ctx.Err() == nil {
			now := h.clock.Now()
			if failed == nil {
				failingSince = now
			}
			failed = err
			if failingFor := now.Sub(failingSince); failingFor >= horizonAwaitFailFor {
				return 0, fmt.Errorf("await event horizon: every observation failed for %s: %w", failingFor, err)
			}
		}
		if !again && ctx.Err() == nil {
			wait = horizonBackoff.Next(wait)
			_ = h.clock.Sleep(ctx, wait)
		}
		if ctx.Err() != nil {
			if failed != nil {
				return 0, fmt.Errorf("await event horizon: %w (last observation: %v)", ctx.Err(), failed)
			}
			return 0, fmt.Errorf("await event horizon: %w", ctx.Err())
		}
	}
}

func (h *Horizon) SafeOrAwait(ctx context.Context) (int64, error) {
	safe, err := h.Safe(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the event log's safe horizon: %w", err)
	}
	if safe > 0 {
		return safe, nil
	}
	if safe, err = h.Await(ctx); err != nil {
		return 0, fmt.Errorf("await the event log's safe horizon: %w", err)
	}
	return safe, nil
}

func (h *Horizon) Gap() Gap {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gapLocked()
}

func (h *Horizon) gapLocked() Gap {
	switch {
	case h.newest <= h.safe:
		return GapNone
	case len(h.pending) == 1 && h.pending[0].number == h.recorded:
		return GapUnproven
	}
	return GapHeld
}

func (h *Horizon) Proven() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe
}

func (h *Horizon) ProvenEvent() (int64, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe, h.safeAt
}

func (h *Horizon) Newest() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newest
}

func (h *Horizon) HeldBack(safe int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gapLocked() != GapNone || h.safe > safe
}

type Mark struct {
	Newest   int64
	NewestAt time.Time
	Xid      uint64
}

const markSQL = `
	select coalesce(newest.id, 0), newest.created_at, pg_current_xact_id()::text
	from (select 1) one
	left join lateral (select id, created_at from public.events order by id desc limit 1) newest on true
`

func (h *Horizon) Mark(ctx context.Context) (Mark, error) {
	conn, err := h.acquire(ctx)
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	type answer struct {
		mark Mark
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		mark, err := h.mark(context.WithoutCancel(ctx), conn)
		answered <- answer{mark, err}
	}()
	select {
	case got := <-answered:
		return got.mark, got.err
	case <-ctx.Done():
		return Mark{}, fmt.Errorf("mark the event log: %w", ctx.Err())
	}
}

func (h *Horizon) mark(ctx context.Context, conn HorizonConn) (Mark, error) {
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(markSQL)
	batch.Queue(`commit`)
	results := conn.SendBatch(ctx, batch)
	var mark Mark
	var newestAt *time.Time
	var xidText string
	_, err := results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = results.QueryRow().Scan(&mark.Newest, &newestAt, &xidText)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return Mark{}, fmt.Errorf("mark the event log: %w", err)
	}
	if newestAt != nil {
		mark.NewestAt = *newestAt
	}
	if mark.Xid, err = strconv.ParseUint(xidText, 10, 64); err != nil {
		return Mark{}, fmt.Errorf("mark the event log: parse transaction id %q: %w", xidText, err)
	}
	return mark, nil
}

var oldestEventWriterSQL = `
	with snapshot_bounds as materialized (
		select pg_snapshot_xmax(pg_current_snapshot())::text::numeric as nx
	), prepared as (
		select transaction::text::numeric as x from pg_prepared_xacts where database = current_database()
	), holder as (
		select min(` + xidWidenedSQL + `) as oldest
		from (
			select backend_xid::text::numeric as x from pg_stat_activity
			where datid = (select oid from pg_database where datname = current_database())
				and pid <> pg_backend_pid() and backend_xid is not null
			union all
			select x from prepared
		) held, snapshot_bounds
	), writer as (
		with` + eventWritersFrom("pg_locks", "(select nx::text::xid8 from snapshot_bounds)") + `
		select ` + oldestWriter + ` as oldest from writers
	)
	select (case
		when holder.oldest is null
			or holder.oldest > coalesce($1::text::numeric, pg_current_xact_id_if_assigned()::text::numeric)
			then holder.oldest
		else (select oldest from writer)
	end)::text
	from holder
`

const xidWidenedSQL = `x + 4294967296 * (floor(nx / 4294967296)
		+ case
			when x - mod(nx, 4294967296) > 2147483648 then -1
			when mod(nx, 4294967296) - x > 2147483648 then 1
			else 0
		end)`

const noEventWriter = math.MaxUint64

func parseOldestEventWriter(text *string) (uint64, error) {
	if text == nil {
		return noEventWriter, nil
	}
	oldest, err := strconv.ParseUint(*text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse the oldest event writer's transaction id %q: %w", *text, err)
	}
	return oldest, nil
}

func (h *Horizon) WriterFloor(ctx context.Context, marks ...Mark) (floor int64, ok bool, err error) {
	var newestMark uint64
	for _, mark := range marks {
		newestMark = max(newestMark, mark.Xid)
	}
	var compared any
	if newestMark > 0 {
		compared = strconv.FormatUint(newestMark, 10)
	}
	var oldestText *string
	if err := h.db.QueryRow(ctx, oldestEventWriterSQL, compared).Scan(&oldestText); err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	oldest, err := parseOldestEventWriter(oldestText)
	if err != nil {
		return 0, false, fmt.Errorf("read the oldest transaction that can write the event log: %w", err)
	}
	floor = h.Proven()
	if len(marks) > 0 && floor > marks[0].Newest {
		floor = 0
	}
	for _, mark := range marks {
		if mark.Xid == 0 || oldest <= mark.Xid {
			continue
		}
		if mark.Newest > 0 {
			var stands bool
			if err := h.db.QueryRow(ctx, `select exists (select 1 from public.events where id = $1 and created_at = $2)`, mark.Newest, mark.NewestAt).Scan(&stands); err != nil {
				return 0, false, fmt.Errorf("check a mark's log against the event log: %w", err)
			}
			if !stands {
				continue
			}
		}
		return max(floor, mark.Newest), true, nil
	}
	return floor, false, nil
}

func (h *Horizon) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.generation++
	h.safe, h.safeThrough, h.newest, h.recorded = 0, 0, 0, 0
	h.safeAt = time.Time{}
	h.pending = nil
	h.ended = nil
	h.persistedSafe = 0
}

func (h *Horizon) run(ctx context.Context, flight *horizonFlight) {
	var observation horizonObservation
	var oldest uint64
	conn, err := h.acquire(ctx)
	abandoned := err != nil && ctx.Err() != nil
	if err != nil {
		err = fmt.Errorf("observe event horizon: %w", err)
	} else {
		h.mu.Lock()
		flight.sentAt = h.clock.Now()
		h.mu.Unlock()
		bound := h.clock.AfterFunc(horizonObservationBound, func() { h.expire(flight) })
		observation, oldest, err = h.take(context.WithoutCancel(ctx), conn)
		bound.Stop()
	}
	h.mu.Lock()
	passedOver := h.inFlight != flight
	if !passedOver {
		h.inFlight = nil
	}
	flight.err, flight.abandoned, flight.passedOver = err, abandoned, passedOver
	current := !passedOver && flight.generation == h.generation
	if current && !abandoned {
		h.ended, flight.stoodEnded = flight, true
	}
	var stalled *horizonObservation
	var safe, toPersist int64
	var toPersistAt time.Time
	var generation uint64
	logLag := false
	var lagMs, lagIDs, lagNewest, lagSafe int64
	if err == nil && current {
		observation.number, observation.at = flight.number, h.clock.Now()
		h.record(observation, oldest)
		stalled, safe = h.stalled(observation.at), h.safe
		if h.persist && !h.persisting && h.safe > h.persistedSafe && observation.at.Sub(h.persistedAt) >= horizonPersistEvery {
			h.persisting, toPersist, toPersistAt, generation = true, h.safe, h.safeAt, h.generation
		}
		if !h.safeAt.IsZero() && (h.lagLoggedAt.IsZero() || observation.at.Sub(h.lagLoggedAt) >= horizonLagEvery) {
			h.lagLoggedAt = observation.at
			logLag, lagIDs, lagNewest, lagSafe = true, h.newest-h.safe, h.newest, h.safe
			if lagIDs > 0 && len(h.pending) > 0 {
				lagMs = observation.at.Sub(h.pending[0].at).Milliseconds()
			}
		}
	}
	warnFailure := false
	if err != nil && !abandoned {
		now := h.clock.Now()
		if h.failWarnedAt.IsZero() || now.Sub(h.failWarnedAt) >= h.warnEvery {
			h.failWarnedAt, warnFailure = now, true
		}
	}
	h.mu.Unlock()
	if warnFailure {
		h.log().Warn("dispatch: event horizon observation failed; live event readers cannot advance until one succeeds",
			"error", err)
	}
	close(flight.done)
	if stalled != nil {
		go h.warnStall(*stalled, observation.at.Sub(stalled.at), safe)
	}
	if logLag {
		h.log().Info(LagMeasurement, "lag_ms", lagMs, "lag_ids", lagIDs, "newest", lagNewest, "safe_horizon", lagSafe, "horizon", h.name)
	}
	if toPersist > 0 {
		h.writePersisted(toPersist, toPersistAt, generation)
	}
	close(flight.finished)
}

func (h *Horizon) writePersisted(safe int64, safeAt time.Time, generation uint64) {
	h.mu.Lock()
	if generation != h.generation {
		h.persisting = false
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), horizonPersistTimeout)
	defer cancel()
	batch := &pgx.Batch{}
	batch.Queue(persistHorizonSQL, safe, safeAt)
	results := h.db.SendBatch(ctx, batch)
	_, err := results.Exec()
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	h.mu.Lock()
	now := h.clock.Now()
	h.persisting, h.persistedAt = false, now
	warn := false
	if err == nil && generation == h.generation {
		h.persistedSafe = safe
	} else if err != nil && (h.persistWarnedAt.IsZero() || now.Sub(h.persistWarnedAt) >= h.warnEvery) {
		h.persistWarnedAt, warn = now, true
	}
	h.mu.Unlock()
	if warn {
		h.log().Warn("dispatch: could not persist the event horizon; a process that starts later may read more of the event log", "error", err)
	}
}

func (h *Horizon) take(ctx context.Context, conn HorizonConn) (horizonObservation, uint64, error) {
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue(`begin`)
	batch.Queue(`set local synchronous_commit = off`)
	batch.Queue(markSQL)
	batch.Queue(oldestEventWriterSQL, nil)
	batch.Queue(`commit`)
	results := conn.SendBatch(ctx, batch)
	var newest int64
	var newestAt *time.Time
	var xidText string
	var oldestText *string
	_, err := results.Exec()
	if err == nil {
		_, err = results.Exec()
	}
	if err == nil {
		err = results.QueryRow().Scan(&newest, &newestAt, &xidText)
	}
	if err == nil {
		err = results.QueryRow().Scan(&oldestText)
	}
	if err == nil {
		_, err = results.Exec()
	}
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: %w", err)
	}
	xid, err := strconv.ParseUint(xidText, 10, 64)
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: parse transaction id %q: %w", xidText, err)
	}
	oldest, err := parseOldestEventWriter(oldestText)
	if err != nil {
		return horizonObservation{}, 0, fmt.Errorf("observe event horizon: %w", err)
	}
	observation := horizonObservation{newest: newest, xid: xid, selfProven: oldest > xid}
	if newestAt != nil {
		observation.newestAt = *newestAt
	}
	return observation, oldest, nil
}

func (h *Horizon) record(observation horizonObservation, oldest uint64) {
	for _, pending := range h.pending {
		if oldest > pending.xid && pending.newest > h.safe {
			h.safe, h.safeAt = pending.newest, pending.newestAt
		}
	}
	kept := h.pending[:0]
	for _, pending := range h.pending {
		if oldest > pending.xid || pending.newest <= h.safe {
			h.safeThrough = max(h.safeThrough, pending.number)
			continue
		}
		kept = append(kept, pending)
	}
	h.pending = kept
	h.newest, h.recorded = max(h.newest, observation.newest), observation.number
	if observation.selfProven && observation.newest > h.safe {
		h.safe, h.safeAt = observation.newest, observation.newestAt
	}
	if observation.newest <= h.safe {
		h.safeThrough = max(h.safeThrough, observation.number)
		return
	}
	if len(h.pending) >= horizonPendingLimit {
		h.thinPending()
	}
	h.pending = append(h.pending, observation)
}

func (h *Horizon) thinPending() {
	last := len(h.pending) - 1
	span := h.pending[last].at.Sub(h.pending[0].at)
	step := max((4*span+horizonPendingLimit-1)/horizonPendingLimit, 1)
	kept := h.pending[:1]
	for i := 1; i < last; i++ {
		if h.pending[i+1].at.Sub(kept[len(kept)-1].at) > step {
			kept = append(kept, h.pending[i])
		}
	}
	h.pending = append(kept, h.pending[last])
}

func (h *Horizon) stalled(now time.Time) *horizonObservation {
	if len(h.pending) == 0 || now.Sub(h.pending[0].at) < h.stallAfter {
		return nil
	}
	if h.diagnosing {
		return nil
	}
	if !h.warnedAt.IsZero() && now.Sub(h.warnedAt) < h.warnEvery {
		return nil
	}
	h.warnedAt, h.diagnosing = now, true
	oldest := h.pending[0]
	return &oldest
}

func (h *Horizon) warnStall(oldest horizonObservation, pendingFor time.Duration, safe int64) {
	defer func() {
		h.mu.Lock()
		h.diagnosing = false
		h.mu.Unlock()
	}()
	attrs := []any{
		"pending_for", pendingFor, "observed_id", oldest.newest, "safe_horizon", safe,
		"observer_xid", oldest.xid,
	}
	diagnosis, cancel := context.WithTimeout(context.Background(), horizonDiagnosisTimeout)
	defer cancel()
	var kind, state, application, database, query string
	var pid int32
	var started *time.Time
	err := h.db.QueryRow(diagnosis, StallHolderSQL).
		Scan(&kind, &pid, &started, &state, &application, &database, &query)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		attrs = append(attrs, "holder", "none open now")
	case err != nil:
		attrs = append(attrs, "diagnosis_error", err)
	default:
		attrs = append(attrs, "holder", kind, "pid", pid)
		if started != nil {
			attrs = append(attrs, "xact_start", *started)
		}
		attrs = append(attrs, "state", state, "application_name", application, "database", database, "query", query)
	}
	h.log().Warn(StallWarning, attrs...)
}

func (h *Horizon) log() *slog.Logger {
	if h.logger == nil {
		return slog.Default()
	}
	return h.logger
}
