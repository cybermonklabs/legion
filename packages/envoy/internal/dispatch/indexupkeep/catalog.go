package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// catalogTable is a table a pass reads from the catalog: its option, its counters, whether it is a
// meaning_vectors partition, and its graphs.
type catalogTable struct {
	schema, name string
	oid          uint32
	option       string // vacuum_index_cleanup as the catalog holds it, "" where it is not set
	upd, del     int64
	vacuumCount  int64
	partition    bool
	graphs       []catalogIndex
}

func (t *catalogTable) qualified() string { return t.schema + "." + t.name }

// catalogIndex is one valid HNSW index of a table that the retired-index list does not name.
type catalogIndex struct {
	schema, name string
	oid          uint32
	filenode     uint32 // pg_class.relfilenode, which a rewrite that keeps the OID changes
	size         int64
	predicate    string // pg_get_expr(indpred, indrelid), "" for an index of every row
}

func (i catalogIndex) qualified() string { return i.schema + "." + i.name }

// catalogTables reads each table of hnswfreeze.FreezePopulation that holds an HNSW index or that the
// record names ($1).
const catalogTables = `select n.nspname, c.relname, c.oid,
	coalesce((select o.option_value from pg_catalog.pg_options_to_table(c.reloptions) o
		where o.option_name = 'vacuum_index_cleanup'), ''),
	coalesce(s.n_tup_upd, 0), coalesce(s.n_tup_del, 0), coalesce(s.vacuum_count, 0),
	exists (select from pg_catalog.pg_inherits i join pg_catalog.pg_class p on p.oid = i.inhparent
		join pg_catalog.pg_namespace pn on pn.oid = p.relnamespace
		where i.inhrelid = c.oid and pn.nspname = 'public' and p.relname = 'meaning_vectors')
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	left join pg_catalog.pg_stat_all_tables s on s.relid = c.oid
	where ` + hnswfreeze.FreezePopulation + ` and (` + hnswfreeze.HNSWIndexed + ` or n.nspname || '.' || c.relname = any($1))`

// catalogGraphs reads each valid HNSW index of the tables $1 with its size, file node and predicate.
// An index a concurrent swap drops between the catalog scan and its size read, as a running
// rebuild's own swap does beside a pass, has no size and reads 0, so the pass goes on.
const catalogGraphs = `select i.indrelid, n.nspname, ic.relname, ic.oid, ic.relfilenode, coalesce(pg_catalog.pg_relation_size(ic.oid), 0),
	coalesce(pg_catalog.pg_get_expr(i.indpred, i.indrelid), '')
	from pg_catalog.pg_index i
	join pg_catalog.pg_class ic on ic.oid = i.indexrelid
	join pg_catalog.pg_namespace n on n.oid = ic.relnamespace
	join pg_catalog.pg_am am on am.oid = ic.relam
	where i.indrelid = any($1) and am.amname = '` + MethodHNSW + `' and i.indisvalid
	order by n.nspname, ic.relname`

// leftoverPattern is a leftover's name: an index's name and _ccnew or _ccold, then an optional
// number, which REINDEX INDEX CONCURRENTLY gives the index it builds and the index it replaces.
var leftoverPattern = regexp.MustCompile(`^(.*)_cc(new|old)[0-9]*$`)

// leftoverOf is the name of the index name is a leftover of, "" where it is none.
func leftoverOf(name string) string {
	if match := leftoverPattern.FindStringSubmatch(name); match != nil {
		return match[1]
	}
	return ""
}

// readCatalog reads, through q, the tables a pass decides on: each table that holds an HNSW index
// and the setting names, and each table the record names, by its schema-qualified name. A graph is
// a valid HNSW index that the retired list does not name and that is no leftover of another graph of
// its table, as a _ccold that a cancelled swap left valid would be.
func (u *Upkeep) readCatalog(ctx context.Context, q store.Queryer, recorded []string) (map[string]*catalogTable, error) {
	rows, err := q.Query(ctx, catalogTables, recorded)
	if err != nil {
		return nil, fmt.Errorf("read the named tables: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*catalogTable, error) {
		t := &catalogTable{}
		err := row.Scan(&t.schema, &t.name, &t.oid, &t.option, &t.upd, &t.del, &t.vacuumCount, &t.partition)
		return t, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the named tables: %w", err)
	}
	tables := make(map[string]*catalogTable, len(read))
	byOID := make(map[uint32]*catalogTable, len(read))
	var oids []uint32
	for _, t := range read {
		if !u.named(t.schema, t.name) && !slices.Contains(recorded, t.qualified()) {
			continue
		}
		tables[t.qualified()] = t
		byOID[t.oid] = t
		oids = append(oids, t.oid)
	}
	if len(oids) == 0 {
		return tables, nil
	}
	rows, err = q.Query(ctx, catalogGraphs, oids)
	if err != nil {
		return nil, fmt.Errorf("read the named tables' graphs: %w", err)
	}
	type graph struct {
		table uint32
		index catalogIndex
	}
	graphs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graph, error) {
		var g graph
		err := row.Scan(&g.table, &g.index.schema, &g.index.name, &g.index.oid, &g.index.filenode, &g.index.size, &g.index.predicate)
		return g, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the named tables' graphs: %w", err)
	}
	for _, g := range graphs {
		if u.retired(g.index.qualified()) {
			continue
		}
		t := byOID[g.table]
		t.graphs = append(t.graphs, g.index)
	}
	for _, t := range tables {
		t.graphs = slices.DeleteFunc(t.graphs, func(g catalogIndex) bool {
			of := leftoverOf(g.name)
			return of != "" && slices.ContainsFunc(t.graphs, func(other catalogIndex) bool { return other.name == of })
		})
	}
	return tables, nil
}

// named reports whether the setting names schema.table.
func (u *Upkeep) named(schema, table string) bool {
	return slices.ContainsFunc(u.config.Tables, func(m namedtables.Match) bool { return m.Matches(schema, table) })
}

// namedQualified reports whether the setting names the <schema>.<table> qualified.
func (u *Upkeep) namedQualified(qualified string) bool {
	schema, name, ok := splitTable(qualified)
	return ok && u.named(schema, name)
}

// population is the planner's estimate of the rows of table that index's predicate matches, from
// EXPLAIN (FORMAT JSON): the statistics autoanalyze keeps.
func (u *Upkeep) population(ctx context.Context, table *catalogTable, index catalogIndex) (float64, error) {
	query := `explain (format json) select 1 from ` + pgx.Identifier{table.schema, table.name}.Sanitize()
	if index.predicate != "" {
		query += ` where ` + index.predicate
	}
	var plan []byte
	if err := u.store.Pool.QueryRow(ctx, query).Scan(&plan); err != nil {
		return 0, fmt.Errorf("estimate the population of %s: %w", index.qualified(), err)
	}
	var plans []struct {
		Plan struct {
			Rows float64 `json:"Plan Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &plans); err != nil || len(plans) != 1 {
		return 0, fmt.Errorf("read the plan of %s's population %q: %v", index.qualified(), plan, err)
	}
	return plans[0].Plan.Rows, nil
}

// keyHolder is a backend that holds UPKP in this database.
type keyHolder struct {
	pid          uint32
	backendStart time.Time
	application  string
}

// keyHolders reads each backend of this database that holds UPKP, with its backend_start, since a
// pid alone could be a later backend's, and its application_name.
func (u *Upkeep) keyHolders(ctx context.Context) ([]keyHolder, error) {
	rows, err := u.store.Pool.Query(ctx, `select a.pid, a.backend_start, coalesce(a.application_name, '')
		from pg_catalog.pg_locks k join pg_catalog.pg_stat_activity a on a.pid = k.pid
		where k.locktype = 'advisory' and k.granted and k.classid = $1 and k.objid = 0 and k.objsubid = 2
		  and k.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())`, uint32(KeyNamespace))
	if err != nil {
		return nil, fmt.Errorf("read the holders of the maintenance key: %w", err)
	}
	holders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keyHolder, error) {
		var h keyHolder
		err := row.Scan(&h.pid, &h.backendStart, &h.application)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the holders of the maintenance key: %w", err)
	}
	return holders, nil
}

// backendAlive reports whether the backend that pid and backendStart name together still runs.
func (u *Upkeep) backendAlive(ctx context.Context, pid uint32, backendStart time.Time) (bool, error) {
	var alive bool
	if err := u.store.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_stat_activity where pid = $1 and backend_start = $2)`,
		pid, backendStart).Scan(&alive); err != nil {
		return false, fmt.Errorf("read whether backend %d runs: %w", pid, err)
	}
	return alive, nil
}

// otherBuilds counts the index builds of this database, pg_stat_progress_create_index's rows, and
// answers the tables they build on, 0 for a build whose table PostgreSQL does not show this login:
// it shows another role's relid as null unless the login holds pg_read_all_stats or that role's
// privileges.
func (u *Upkeep) otherBuilds(ctx context.Context) ([]uint32, error) {
	rows, err := u.store.Pool.Query(ctx, `select coalesce(relid, 0) from pg_catalog.pg_stat_progress_create_index
		where datname = pg_catalog.current_database()`)
	if err != nil {
		return nil, fmt.Errorf("read the index builds of this database: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, fmt.Errorf("read the index builds of this database: %w", err)
	}
	return tables, nil
}

// indexNow reads the OID and size of the index named qualified, 0 and 0 where none has that name,
// and size 0 where a concurrent drop removed it after the catalog scan.
func (u *Upkeep) indexNow(ctx context.Context, qualified string) (oid uint32, size int64, err error) {
	schema, name, _ := strings.Cut(qualified, ".")
	err = u.store.Pool.QueryRow(ctx, `select c.oid, coalesce(pg_catalog.pg_relation_size(c.oid), 0) from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace where n.nspname = $1 and c.relname = $2 and c.relkind = 'i'`,
		schema, name).Scan(&oid, &size)
	if err == pgx.ErrNoRows {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the OID of %s: %w", qualified, err)
	}
	return oid, size, nil
}

// leftover is an invalid index named for one of a recorded table's indexes, which a REINDEX INDEX
// CONCURRENTLY that did not complete leaves.
type leftover struct {
	table    string
	tableOID uint32
	index    string // the recorded index it is named for, <schema>.<index>
	schema   string
	name     string
}

func (l leftover) qualified() string { return l.schema + "." + l.name }

// readLeftovers reads each invalid index of the tables the record names whose name is a leftover's
// of one of the table's recorded indexes, from the catalog alone, whoever left it.
func (u *Upkeep) readLeftovers(ctx context.Context, recorded map[string]*indexRow, tables []string) ([]leftover, error) {
	rows, err := u.store.Pool.Query(ctx, `select cn.nspname || '.' || c.relname, c.oid, n.nspname, ic.relname
		from pg_catalog.pg_index i
		join pg_catalog.pg_class ic on ic.oid = i.indexrelid
		join pg_catalog.pg_namespace n on n.oid = ic.relnamespace
		join pg_catalog.pg_class c on c.oid = i.indrelid
		join pg_catalog.pg_namespace cn on cn.oid = c.relnamespace
		where not i.indisvalid and cn.nspname || '.' || c.relname = any($1)
		order by n.nspname, ic.relname`, tables)
	if err != nil {
		return nil, fmt.Errorf("read the leftovers: %w", err)
	}
	invalid, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (leftover, error) {
		var l leftover
		err := row.Scan(&l.table, &l.tableOID, &l.schema, &l.name)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the leftovers: %w", err)
	}
	var leftovers []leftover
	for _, l := range invalid {
		of := leftoverOf(l.name)
		if of == "" {
			continue
		}
		index, ok := recorded[l.schema+"."+of]
		if !ok || index.table != l.table {
			continue
		}
		l.index = index.name
		leftovers = append(leftovers, l)
	}
	return leftovers, nil
}
