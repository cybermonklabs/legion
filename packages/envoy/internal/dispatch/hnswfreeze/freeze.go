// Package hnswfreeze freezes HNSW heaps before PostgreSQL's wraparound vacuum is due.
// Index cleanup belongs to ordinary autovacuum, not to this heap-only freeze pass.
package hnswfreeze

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Interval is the fixed cadence, with the first tick at startup.
	Interval = time.Hour
	// Margin is the transaction-ID headroom below autovacuum_freeze_max_age.
	Margin int64 = 50_000_000
	// Lease names the normal duty lease and its recorded periods.
	Lease = "hnsw-freeze"
	// WorkNamespace is FRZE in PostgreSQL's two-int advisory-lock space. Key zero is
	// held by the VACUUM backend itself, outside a transaction, for the entire pass.
	// If the process dies, its idle duty backend can exit before its busy VACUUM
	// backend. This second guard still excludes the successor until that work ends.
	WorkNamespace     int32 = 0x46525A45
	ApplicationName         = "dispatch-hnsw-freeze"
	connectionTimeout       = 5 * time.Second
)

// Connections counts the one direct per-pass connection on which a pass reads the catalog and
// vacuums heaps. It is separate from both the lease and request pools, and remains one connection
// at every test budget, so cmd/dispatch counts it among the connections no budget scales.
const Connections = 1

// Worker owns one process's inventory barrier. Run and Pass must not be called concurrently
// on the same Worker. The direct per-pass connection is counted by Connections.
// Threshold and Every are test-only overrides; zero keeps the server limit minus Margin and
// Interval. A nil Logger uses the process's default logger.
type Worker struct {
	Pool        *store.Pool
	Threshold   int64
	Every       time.Duration
	Logger      *slog.Logger
	inventoried bool
}

func (w *Worker) log() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

// Run makes normal duty.RunLeased passes independently of NATS or an embedder.
func (w *Worker) Run(ctx context.Context, leases duty.Leases) {
	every := w.Every
	if every == 0 {
		every = Interval
	}
	duty.RunLeasedTo(ctx, w.log(), leases, Lease, every, duty.TickAtStart, w.Pass)
}

type table struct {
	Table  string `json:"table"`
	Age    int64  `json:"age"`
	OID    uint32 `json:"-"`
	Schema string `json:"-"`
	Name   string `json:"-"`
}

// Population is the condition, over pg_class c, that picks the heaps the freeze reads: a table or
// materialized view with at least one HNSW index, in any schema. A partitioned table's HNSW index
// is the parent of its partitions' indexes; the parent holds no rows and its relfrozenxid is 0,
// which age() reads as 2147483647, so a VACUUM of it every pass would freeze every partition and
// report no heap of its own. Each partition is a table of its own here. A temporary table belongs
// to one session, and VACUUM skips another session's. The proof drivers read the same population
// (freezetest).
const Population = `c.relkind in ('r', 'm') and c.relpersistence <> 't' and exists (
		select 1 from pg_catalog.pg_index i
		join pg_catalog.pg_class idx on idx.oid = i.indexrelid
		join pg_catalog.pg_am am on am.oid = idx.relam
		where i.indrelid = c.oid and am.amname = 'hnsw'
	)`

// catalog is deliberately executed every pass. EXISTS deduplicates heaps with several indexes,
// without assuming that any particular embeddings table exists.
const catalog = `select c.oid, n.nspname, c.relname,
	pg_catalog.format('%I.%I', n.nspname, c.relname), pg_catalog.age(c.relfrozenxid)::bigint
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where ` + Population + ` order by n.nspname, c.relname`

// Pass reads the complete inventory before vacuuming and logs it once, after all first-pass
// attempts. Catalog ages are retained even when the vacuum changes the catalog meanwhile.
func (w *Worker) Pass(ctx context.Context) {
	var report string
	var target string
	// Pool.Config already returns a deep copy, including this connection configuration.
	config := w.Pool.Config().ConnConfig
	config.RuntimeParams["application_name"] = ApplicationName
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		// PostgreSQL reports the heap and TOAST separately. Keep only this exact heap's
		// summary, not the last notice, nor a relation that merely shares a suffix.
		if target != "" && strings.HasPrefix(notice.Message, "finished vacuuming \""+target+"\": index scans: ") {
			report = notice.Message
		}
	}
	dial, cancel := context.WithTimeout(ctx, connectionTimeout)
	conn, err := pgx.ConnectConfig(dial, config)
	cancel()
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	ordinary := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), connectionTimeout)
		defer cancel()
		// Never send an unlock after cancellation or an error. A cancelled statement makes pgx
		// send a CancelRequest for this backend, but a VACUUM that took its lock before that
		// cancel arrived goes on working, and it must keep the work lock until its backend exits.
		if ordinary && ctx.Err() == nil {
			var unlocked bool
			if err := conn.QueryRow(cleanup, `select pg_advisory_unlock($1, 0)`, WorkNamespace).Scan(&unlocked); err != nil {
				w.log().Error("dispatch: HNSW freeze work unlock", "error", err)
			} else if !unlocked {
				w.log().Error("dispatch: HNSW freeze work unlock", "error", errors.New("the unlock reports this session did not hold the work lock"))
			}
		}
		if err := conn.Close(cleanup); err != nil {
			w.log().Error("dispatch: HNSW freeze connection close", "error", err)
		}
	}()
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, 0)`, WorkNamespace).Scan(&held); err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	if !held {
		w.log().Info("dispatch: HNSW freeze work lock held; skipping pass")
		return
	}
	var database string
	var threshold int64
	if err := conn.QueryRow(ctx, `select current_database(), current_setting('autovacuum_freeze_max_age')::bigint - $1`, Margin).Scan(&database, &threshold); err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	if w.Threshold > 0 {
		threshold = w.Threshold
	}
	rows, err := conn.Query(ctx, catalog)
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	tables := make([]table, 0)
	for rows.Next() {
		var t table
		if err = rows.Scan(&t.OID, &t.Schema, &t.Name, &t.Table, &t.Age); err != nil {
			break
		}
		tables = append(tables, t)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	ordinary = true
	for _, t := range tables {
		if t.Age <= threshold {
			continue
		}
		target, report = database+"."+t.Schema+"."+t.Name, ""
		started := time.Now()
		result, err := vacuum(ctx, conn, t)
		fields := []any{"table", t.Table, "age_before", t.Age, "duration", time.Since(started), "verbose", report}
		if err != nil {
			ordinary = false
			outcome := "error"
			if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				outcome = "lock_not_taken"
			}
			w.log().Warn("dispatch: HNSW freeze", append(fields, "outcome", outcome, "error", err)...)
			// Server refusals leave this session usable. If it was lost, each later
			// candidate still gets its connection error rather than disappearing from
			// the pass's account, and after cancellation each gets the context's error.
			continue
		}
		heap, err := parseReport(report)
		if err != nil {
			ordinary = false
			w.log().Error("dispatch: HNSW freeze", append(fields, "outcome", "error", "error", err)...)
			continue
		}
		fields = append(fields, "outcome", "done", "age_after", result.age,
			"relfrozenxid", result.xid, "cutoff", heap.cutoff, "cutoff_age", heap.cutoffAge,
			"index_scans", heap.scans)
		if heap.reported != "" {
			fields = append(fields, "reported_new_relfrozenxid", heap.reported)
		}
		w.log().Info("dispatch: HNSW freeze", fields...)
	}
	if !w.inventoried {
		encoded, err := json.Marshal(tables)
		if err != nil {
			panic(err)
		} // table contains only strings and integers.
		w.log().Info("dispatch: HNSW freeze inventory", "threshold", threshold, "tables", string(encoded))
		w.inventoried = true
	}
}

type frozen struct {
	xid string
	age int64
}

// vacuum scopes the session's three timeouts to the one VACUUM, outside an explicit transaction.
// From PostgreSQL 17, transaction_timeout also bounds a single statement's implicit transaction
// and ends the session when it fires, so a role or database default shorter than a VACUUM would
// end every long freeze; PostgreSQL 16 has no such setting to clear or give back (pgmigrate's
// indexBuildSettings clears it the same way). Catalog reads before and after the VACUUM keep the
// connection's original timeouts.
func vacuum(ctx context.Context, conn *pgx.Conn, t table) (result frozen, err error) {
	// After a shutdown cut an earlier VACUUM short, pgx has closed the connection. A table
	// reached after that reports the shutdown's own error rather than the closed connection's.
	if err = ctx.Err(); err != nil {
		return
	}
	var lock, statement string
	var transaction *string
	if err = conn.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout'),
		current_setting('transaction_timeout', true)`).Scan(&lock, &statement, &transaction); err != nil {
		return
	}
	if _, err = conn.Exec(ctx, `select set_config('lock_timeout', '30s', false), set_config('statement_timeout', '0', false),
		case when current_setting('transaction_timeout', true) is null then null
		     else set_config('transaction_timeout', '0', false) end`); err != nil {
		return
	}
	_, err = conn.Exec(ctx, `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) `+pgx.Identifier{t.Schema, t.Name}.Sanitize())
	if ctx.Err() != nil || conn.IsClosed() {
		if err == nil {
			if err = ctx.Err(); err == nil {
				err = net.ErrClosed
			}
		}
		return
	}
	restore, cancel := context.WithTimeout(ctx, connectionTimeout)
	_, restored := conn.Exec(restore, `select set_config('lock_timeout', $1, false), set_config('statement_timeout', $2, false),
		case when $3::text is null then null else set_config('transaction_timeout', $3, false) end`, lock, statement, transaction)
	cancel()
	if restored != nil {
		err = errors.Join(err, fmt.Errorf("restore VACUUM timeouts: %w", restored))
		// No following read may inherit the VACUUM's unlimited statement and transaction timeouts.
		// This connection can no longer serve the pass; close without unlocking.
		cleanup, cancel := context.WithTimeout(context.Background(), connectionTimeout)
		err = errors.Join(err, conn.Close(cleanup))
		cancel()
		return
	}
	if err != nil {
		return
	}
	err = conn.QueryRow(ctx, `select relfrozenxid::text, age(relfrozenxid)::bigint from pg_catalog.pg_class where oid = $1`, t.OID).Scan(&result.xid, &result.age)
	return
}

var (
	cutoffPattern   = regexp.MustCompile(`(?m)^removable cutoff: ([0-9]+), which was ([0-9]+) XIDs old`)
	reportedPattern = regexp.MustCompile(`(?m)^new relfrozenxid: ([0-9]+),`)
	scansPattern    = regexp.MustCompile(`^finished vacuuming .*: index scans: ([0-9]+)`)
)

type heapReport struct {
	cutoff, reported string
	cutoffAge, scans int64
}

func parseReport(raw string) (heapReport, error) {
	var report heapReport
	cutoff, scans := cutoffPattern.FindStringSubmatch(raw), scansPattern.FindStringSubmatch(raw)
	if cutoff == nil || scans == nil {
		return report, fmt.Errorf("the heap VACUUM VERBOSE summary has no removable cutoff or index scans")
	}
	report.cutoff = cutoff[1]
	report.cutoffAge, _ = strconv.ParseInt(cutoff[2], 10, 64)
	report.scans, _ = strconv.ParseInt(scans[1], 10, 64)
	// A successful second freeze under the same old snapshot need not advance
	// relfrozenxid and PostgreSQL then omits this line. The catalog is authoritative.
	if value := reportedPattern.FindStringSubmatch(raw); value != nil {
		report.reported = value[1]
	}
	return report, nil
}
