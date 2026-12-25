package upkeeptest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// Index is one index of a table as pg_index, pg_class and pg_am hold it at the read.
type Index struct {
	Name   string // the index's name in its table's schema, unquoted
	OID    uint32
	Method string // pg_am.amname
	Valid  bool
	Ready  bool
	Bytes  int64
}

// Indexes is every index of table, a <schema>.<table> name, by name. An index a concurrent swap or
// drop removes between the catalog scan and its size read has no size, read as 0.
func (h Harness) Indexes(ctx context.Context, table string) ([]Index, error) {
	rows, err := h.DB.Pool.Query(ctx, `select idx.relname, idx.oid::bigint, am.amname, i.indisvalid, i.indisready,
		coalesce(pg_catalog.pg_relation_size(idx.oid), 0)
		from pg_catalog.pg_index i
		join pg_catalog.pg_class idx on idx.oid = i.indexrelid
		join pg_catalog.pg_am am on am.oid = idx.relam
		where i.indrelid = $1::regclass
		order by idx.relname`, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Index, error) {
		var x Index
		var oid int64
		err := row.Scan(&x.Name, &oid, &x.Method, &x.Valid, &x.Ready, &x.Bytes)
		x.OID = uint32(oid)
		return x, err
	})
}

// leftoverName is the name PostgreSQL gives the new or the old index of a concurrent reindex:
// the index's name, cut so the whole fits in 63 bytes, then _ccnew or _ccold and a number where
// that name is taken.
var leftoverName = regexp.MustCompile(`^(.*)_cc(new|old)[0-9]*$`)

// LeftoverOf reports whether name is a concurrent reindex's new or old index of index.
func LeftoverOf(index, name string) bool {
	m := leftoverName.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	return m[1] == index || (len(name) == 63 && len(m[1]) < len(index) && strings.HasPrefix(index, m[1]))
}

// Leftovers is each invalid index among indexes that a concurrent reindex of an index named in of
// left.
func Leftovers(indexes []Index, of []string) []Index {
	var left []Index
	for _, x := range indexes {
		if x.Valid {
			continue
		}
		for _, name := range of {
			if LeftoverOf(name, x.Name) {
				left = append(left, x)
				break
			}
		}
	}
	return left
}

// Holder is a backend that holds the maintenance key (UPKP, key 0) now.
type Holder struct {
	PID          int32
	BackendStart time.Time
	Application  string
	State        string
	Query        string
}

// KeyHolders is every backend of this database that holds the maintenance key, from pg_locks
// and pg_stat_activity in one statement.
func (h Harness) KeyHolders(ctx context.Context) ([]Holder, error) {
	rows, err := h.DB.Pool.Query(ctx, `select a.pid, a.backend_start, a.application_name, coalesce(a.state, ''),
		coalesce(a.query, '')
		from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.database = (select oid from pg_catalog.pg_database
			where datname = pg_catalog.current_database())
		and l.classid = $1::bigint::oid and l.objid = 0 and l.objsubid = 2 and l.granted
		order by a.pid`, int64(uint32(indexupkeep.KeyNamespace)))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Holder, error) {
		var x Holder
		return x, row.Scan(&x.PID, &x.BackendStart, &x.Application, &x.State, &x.Query)
	})
}

// Workers counts the parallel workers whose leader is leader now.
func (h Harness) Workers(ctx context.Context, leader int32) (int, error) {
	var n int
	err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_catalog.pg_stat_activity
		where leader_pid = $1 and backend_type = 'parallel worker'`, leader).Scan(&n)
	return n, err
}

// Option is the table's vacuum_index_cleanup reloption, or "" where the table does not set it.
func (h Harness) Option(ctx context.Context, table string) (string, error) {
	var value string
	err := h.DB.Pool.QueryRow(ctx, `select coalesce((select option_value from pg_catalog.pg_options_to_table(c.reloptions)
		where option_name = 'vacuum_index_cleanup'), '') from pg_catalog.pg_class c where c.oid = $1::regclass`, table).Scan(&value)
	return value, err
}

// Counters are a table's statistics counters the upkeep's rules read.
type Counters struct {
	Upd, Del, Ins, DeadTuples, VacuumCount int64
}

// TableCounters reads pg_stat_user_tables for table.
func (h Harness) TableCounters(ctx context.Context, table string) (Counters, error) {
	var c Counters
	err := h.DB.Pool.QueryRow(ctx, `select n_tup_upd, n_tup_del, n_tup_ins, n_dead_tup, vacuum_count
		from pg_catalog.pg_stat_user_tables where relid = $1::regclass`, table).
		Scan(&c.Upd, &c.Del, &c.Ins, &c.DeadTuples, &c.VacuumCount)
	return c, err
}

// DeadItems counts table's LP_DEAD line pointers, page by page with pageinspect's heap_page_items,
// as scripts/e2e/index-upkeep-copy/summary.py does: a vacuum that skips the indexes leaves each
// dead tuple it prunes as one, with its index entries, and n_dead_tup counts none of them. It
// creates pageinspect in the case's database where it is missing.
func (h Harness) DeadItems(ctx context.Context, table string) (int64, error) {
	if err := h.exec(ctx, `create extension if not exists pageinspect with schema public`); err != nil {
		return 0, err
	}
	var n int64
	err := h.DB.Pool.QueryRow(ctx, `select count(*) filter (where p.lp_flags = 3)
		from generate_series(0, (pg_catalog.pg_relation_size($1::text::regclass) / pg_catalog.current_setting('block_size')::bigint)::int - 1) b,
		lateral public.heap_page_items(public.get_raw_page($1::text, b)) p`, table).Scan(&n)
	return n, err
}

// IndexRecord is one row of index_upkeep.
type IndexRecord struct {
	Index, Table       string
	OID                uint32
	Bytes              int64
	Population         float64
	DueNow             bool
	RebuildStartedAt   *time.Time
	RebuildBackend     *int32
	RebuildBackendFrom *time.Time
}

// IndexRecords is every row of index_upkeep, by index name.
func (h Harness) IndexRecords(ctx context.Context) ([]IndexRecord, error) {
	rows, err := h.DB.Pool.Query(ctx, `select index_name, table_name, index_oid::bigint, size_bytes, population, due_now,
		rebuild_started_at, rebuild_backend, rebuild_backend_start
		from public.index_upkeep order by index_name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (IndexRecord, error) {
		var x IndexRecord
		var oid int64
		err := row.Scan(&x.Index, &x.Table, &oid, &x.Bytes, &x.Population, &x.DueNow,
			&x.RebuildStartedAt, &x.RebuildBackend, &x.RebuildBackendFrom)
		x.OID = uint32(oid)
		return x, err
	})
}

// Held is what last held a table's cycle, as index_upkeep_tables.held keeps it.
type Held struct {
	Reason  string         `json:"reason"`
	Guard   string         `json:"guard"`
	Reading map[string]any `json:"reading"`
	At      string         `json:"at"`
}

// TableRecord is one row of index_upkeep_tables.
type TableRecord struct {
	Table              string
	OptionOwned        bool
	FirstSeenOptionOff bool
	CycleDueAt         *time.Time
	Held               *Held
	Rebuilt            []string
	LastRebuildAt      *time.Time
	CleanupStartedAt   *time.Time
	CleanupVacuumCount *int64
	CleanupIndexScans  *int64
}

// TableRecords is every row of index_upkeep_tables, by table name.
func (h Harness) TableRecords(ctx context.Context) ([]TableRecord, error) {
	rows, err := h.DB.Pool.Query(ctx, `select table_name, option_owned, first_seen_option_off, cycle_due_at, held,
		rebuilt, last_rebuild_at, cleanup_started_at, cleanup_vacuum_count, cleanup_index_scans
		from public.index_upkeep_tables order by table_name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TableRecord, error) {
		var x TableRecord
		var held []byte
		if err := row.Scan(&x.Table, &x.OptionOwned, &x.FirstSeenOptionOff, &x.CycleDueAt, &held, &x.Rebuilt,
			&x.LastRebuildAt, &x.CleanupStartedAt, &x.CleanupVacuumCount, &x.CleanupIndexScans); err != nil {
			return x, err
		}
		if held != nil {
			x.Held = &Held{}
			if err := json.Unmarshal(held, x.Held); err != nil {
				return x, fmt.Errorf("index_upkeep_tables.held of %s: %w", x.Table, err)
			}
		}
		return x, nil
	})
}

// SetPaused sets the operator's pause, the statement the operator page prints.
func (h Harness) SetPaused(ctx context.Context, paused bool) error {
	_, err := h.DB.Pool.Exec(ctx, `update public.index_upkeep_state set paused = $1`, paused)
	return err
}
