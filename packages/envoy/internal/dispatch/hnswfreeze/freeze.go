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
	"github.com/sjawhar/envoy/internal/dispatch/vacuumreport"
)

const (
	Interval                    = time.Hour
	Margin                int64 = 50_000_000
	Lease                       = "hnsw-freeze"
	WorkNamespace         int32 = 0x46525A45
	OldestRelationMessage       = "dispatch: freeze oldest relation"
	connectionTimeout           = 5 * time.Second
)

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
	HNSW   bool   `json:"-"`
}

const catalog = `select c.oid, n.nspname, c.relname,
	pg_catalog.format('%I.%I', n.nspname, c.relname), ` + Age + `, ` + HNSWIndexed + `
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	left join pg_catalog.pg_class t on t.oid = c.reltoastrelid
	where ` + FreezePopulation + ` order by n.nspname, c.relname`

func (w *Worker) Pass(ctx context.Context) {
	var report string
	var target string
	config := w.Pool.Config().ConnConfig
	config.RuntimeParams["application_name"] = store.MaintenanceFreezeApplication
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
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
		if err = rows.Scan(&t.OID, &t.Schema, &t.Name, &t.Table, &t.Age, &t.HNSW); err != nil {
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
	oldest, oldestErr := w.readOldest(ctx)
	if oldestErr != nil {
		w.log().Error(OldestRelationMessage, "error", oldestErr)
	} else {
		w.log().Info(OldestRelationMessage, "relation", oldest.Name, "age", oldest.Age, "read_at", oldest.ReadAt)
	}
	if !w.inventoried {
		inventory := make([]table, 0)
		for _, t := range tables {
			if t.HNSW {
				inventory = append(inventory, t)
			}
		}
		encoded, err := json.Marshal(inventory)
		if err != nil {
			panic(err)
		}
		w.log().Info("dispatch: HNSW freeze inventory", "threshold", threshold, "tables", string(encoded))
		w.inventoried = true
	}
}

// readOldest reads Oldest through the shared pool, after the pass's last VACUUM has returned, on
// every path after the catalog read: also when the server's shutdown cut the pass short, which
// ends ctx and closes the pass's own connection, so the read keeps only ctx's values.
func (w *Worker) readOldest(ctx context.Context) (Relation, error) {
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionTimeout)
	defer cancel()
	return Oldest(read, w.Pool)
}

type frozen struct {
	xid string
	age int64
}

func vacuum(ctx context.Context, conn *pgx.Conn, t table) (result frozen, err error) {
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
		cleanup, cancel := context.WithTimeout(context.Background(), connectionTimeout)
		err = errors.Join(err, conn.Close(cleanup))
		cancel()
		return
	}
	if err != nil {
		return
	}
	return readFrozen(ctx, conn, t.OID)
}

// frozenRead reads a relation after its VACUUM: its own relfrozenxid, which R3's line names beside
// the report's removable cutoff, and its Age, the measure the pass selected it by and logged as
// age_before, so the line's two ages compare like with like.
const frozenRead = `select c.relfrozenxid::text, ` + Age + `
	from pg_catalog.pg_class c
	left join pg_catalog.pg_class t on t.oid = c.reltoastrelid
	where c.oid = $1`

// readFrozen reads frozenRead of the relation oid.
func readFrozen(ctx context.Context, q Querier, oid uint32) (result frozen, err error) {
	err = q.QueryRow(ctx, frozenRead, oid).Scan(&result.xid, &result.age)
	return result, err
}

var (
	reportedPattern = regexp.MustCompile(`(?m)^new relfrozenxid: ([0-9]+),`)
	scansPattern    = regexp.MustCompile(`^finished vacuuming .*: index scans: ([0-9]+)`)
)

type heapReport struct {
	cutoff           uint32
	reported         string
	cutoffAge, scans int64
}

func parseReport(raw string) (heapReport, error) {
	var report heapReport
	scans := scansPattern.FindStringSubmatch(raw)
	if scans == nil {
		return report, fmt.Errorf("the heap VACUUM VERBOSE summary has no index scans")
	}
	cutoff, age, err := vacuumreport.RemovableCutoff(raw)
	if err != nil {
		return report, err
	}
	report.cutoff, report.cutoffAge = cutoff, age
	report.scans, _ = strconv.ParseInt(scans[1], 10, 64)
	if value := reportedPattern.FindStringSubmatch(raw); value != nil {
		report.reported = value[1]
	}
	return report, nil
}
