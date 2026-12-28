package storetest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var phases = struct {
	sync.Mutex
	took  map[string]time.Duration
	calls map[string]int
	slow  map[string]float64
}{took: map[string]time.Duration{}, calls: map[string]int{}, slow: map[string]float64{}}

func phase(name string) func() {
	began := time.Now()
	return func() {
		phases.Lock()
		defer phases.Unlock()
		phases.took[name] += time.Since(began)
		phases.calls[name]++
	}
}

func printPhases() {
	phases.Lock()
	defer phases.Unlock()
	for _, name := range slices.Sorted(maps.Keys(phases.took)) {
		fmt.Fprintf(os.Stderr, "\nPHASE %-34s %8.2f s %6d calls\n", name, phases.took[name].Seconds(), phases.calls[name])
	}
	places := slices.SortedFunc(maps.Keys(phases.slow), func(a, b string) int { return cmp.Compare(phases.slow[b], phases.slow[a]) })
	total := 0.0
	for index, place := range places {
		total += phases.slow[place]
		if index < 12 || index%50 == 0 {
			fmt.Fprintf(os.Stderr, "\nSLOW %4d %8.0f ms %s\n", index, phases.slow[place], place)
		}
	}
	fmt.Fprintf(os.Stderr, "\nPHASE planning time by Postgres itself %8.2f s of %d statements\n", total/1000, len(places))
}

type tableRows struct {
	held    int64
	refused error
	oneRow  string
}

type checkCatalog struct {
	protected     map[string]tableRows
	partial       []string
	projects      []string
	policies      []string
	closed        []string
	closedRevoked []string
	bodies        map[string]catalogBody
}

const (
	largeTables = `
		select coalesce(bool_and(pg_restore_relation_stats('schemaname', 'public', 'relname', c.relname::text,
			'relpages', (pg_relation_size(c.oid) / current_setting('block_size')::bigint)::integer, 'reltuples', 1000000::real)), false)
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and pg_relation_size(c.oid) > 0
			and c.relname::text <> all($1::text[])`

	catalogNames = `
		select array(
			select i.relname::text from pg_index x join pg_class i on i.oid = x.indexrelid
			where i.relnamespace = 'public'::regnamespace and x.indpred is not null
		), array(select key from projects), array(
			select distinct c.relname::text from pg_policy p join pg_class c on c.oid = p.polrelid
			where c.relnamespace = 'public'::regnamespace
		), array(
			select c.relname::text from pg_class c left join pg_class root on root.oid = pg_partition_root(c.oid)
			where c.relnamespace = 'public'::regnamespace and exists (select from pg_policies p
				where p.schemaname = 'public' and p.tablename in (c.relname, root.relname) and p.qual = 'false' and $1::name = any(p.roles))
		), array(
			select c.relname::text from pg_class c left join pg_class root on root.oid = pg_partition_root(c.oid)
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
				and exists (select from pg_policies p
					where p.schemaname = 'public' and p.tablename in (c.relname, root.relname) and p.qual = 'false' and $1::name = any(p.roles))
				and (not (has_table_privilege($1, c.oid, 'SELECT') and has_table_privilege($1, c.oid, 'INSERT')
					and has_table_privilege($1, c.oid, 'UPDATE') and has_table_privilege($1, c.oid, 'DELETE'))
					or not (has_table_privilege($1, coalesce(root.oid, c.oid), 'SELECT') and has_table_privilege($1, coalesce(root.oid, c.oid), 'INSERT')
						and has_table_privilege($1, coalesce(root.oid, c.oid), 'UPDATE') and has_table_privilege($1, coalesce(root.oid, c.oid), 'DELETE')))
		)`
)

var judgementSettings = []string{
	"set local session_replication_role = replica",
	"set local plan_cache_mode = force_generic_plan",
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
	"set local enable_material = off",
	"set local enable_memoize = off",
}

const onePrivateProject = `update public.projects set visibility = 'private' where key = (select min(key) from public.projects)`

func prepareTables(ctx context.Context, tx pgx.Tx, rows []string) (checkCatalog, error) {
	for _, sql := range rows {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return checkCatalog{}, fmt.Errorf("store the test's rows: %w", err)
		}
	}
	if len(rows) > 0 {
		if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
			return checkCatalog{}, fmt.Errorf("check the test's rows: %w", err)
		}
	}
	done := phase("fixed: seed rows")
	oneRow, err := oneRowTables(ctx, tx)
	if err != nil {
		return checkCatalog{}, err
	}
	protected, err := seedProtectedTables(ctx, tx, oneRow)
	if err != nil {
		return checkCatalog{}, err
	}
	if _, err := tx.Exec(ctx, onePrivateProject); err != nil {
		return checkCatalog{}, fmt.Errorf("make one project private: %w", err)
	}
	done()
	done = phase("fixed: statistics")
	catalog := checkCatalog{protected: protected}
	var large bool
	if err := tx.QueryRow(ctx, largeTables, slices.AppendSeq([]string{}, maps.Keys(oneRow))).Scan(&large); err != nil {
		return checkCatalog{}, fmt.Errorf("tell the planner that the tables are large: %w", err)
	}
	if !large {
		return checkCatalog{}, errors.New("tell the planner that the tables are large: Postgres did not take the statistics of every table")
	}
	if err := tx.QueryRow(ctx, catalogNames, store.RequestRole).Scan(&catalog.partial, &catalog.projects, &catalog.policies, &catalog.closed, &catalog.closedRevoked); err != nil {
		return checkCatalog{}, fmt.Errorf("read the partial indexes, the projects and the policies: %w", err)
	}
	done()
	defer phase("fixed: read bodies")()
	if catalog.bodies, err = readBodies(ctx, tx); err != nil {
		return checkCatalog{}, err
	}
	for _, setting := range judgementSettings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return checkCatalog{}, fmt.Errorf("%s: %w", setting, err)
		}
	}
	return catalog, nil
}

var bitmapScans = [...]string{"off", "on"}

type indexSearch struct {
	columns []string
	whole   bool
}

type statementSearches struct {
	skipped string
	refused error
	tables  map[string]bool
	byTable [len(bitmapScans)]map[string][]indexSearch
	plans   [len(bitmapScans)]json.RawMessage
}

func searchesOf(ctx context.Context, tx pgx.Tx, statements []requestStatement, partial []string) ([]statementSearches, error) {
	planned := make([]statementSearches, len(statements))
	for mode, bitmaps := range bitmapScans {
		if _, err := tx.Exec(ctx, "set local enable_bitmapscan = "+bitmaps); err != nil {
			return nil, fmt.Errorf("turn bitmap scans %s: %w", bitmaps, err)
		}
		for index, statement := range statements {
			if planned[index].skipped = whyNoPlan(statement.sql); planned[index].skipped != "" || planned[index].refused != nil {
				continue
			}
			var role string
			_ = tx.QueryRow(ctx, "select current_user").Scan(&role)
			one := phase("plan: as " + map[bool]string{true: "dispatch_app", false: "owner"}[role == store.RequestRole] + ", bitmaps " + bitmaps)
			plan, text, err := genericPlan(ctx, tx, statement.sql)
			one()
			planningNow = ""
			phases.Lock()
			var timed []struct {
				Time float64 `json:"Planning Time"`
			}
			if json.Unmarshal(text, &timed) == nil && len(timed) == 1 {
				phases.slow[statement.place+" | "+excerpt(statement.sql)] += timed[0].Time
			}
			phases.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if tx.Conn().IsClosed() {
				return nil, fmt.Errorf("the connection closed on the plan of %s: %w", statement.place, err)
			}
			if err != nil {
				planned[index].refused = err
				continue
			}
			if planned[index].tables == nil {
				planned[index].tables = map[string]bool{}
			}
			plan.named(planned[index].tables)
			planned[index].byTable[mode] = map[string][]indexSearch{}
			plan.search("", "", partial, planned[index].byTable[mode])
			if evidenceDirectory() != "" {
				planned[index].plans[mode] = text
			}
		}
	}
	return planned, nil
}

// A fetch is among them because its cursor's query is judged where the cursor is declared.
var sessionCommands = []string{
	"set", "reset", "show", "lock", "notify", "listen", "unlisten", "savepoint", "release", "rollback", "fetch",
}

var planningNow string

var quotedOrComment = regexp.MustCompile(`(?s)'(?:[^']|'')*'|"(?:[^"]|"")*"|--[^\n]*|/\*.*?\*/`)

func whyNoPlan(sql string) string {
	var commands []string
	for text := range strings.SplitSeq(quotedOrComment.ReplaceAllString(sql, " "), ";") {
		words := strings.Fields(text)
		if len(words) == 0 {
			continue
		}
		command := strings.ToLower(words[0])
		if !slices.Contains(sessionCommands, command) {
			return ""
		}
		commands = append(commands, command)
	}
	if len(commands) == 0 {
		return "the text holds no command"
	}
	return "Postgres has no plan for " + strings.Join(commands, " and ")
}

func genericPlan(ctx context.Context, tx pgx.Tx, sql string) (planNode, json.RawMessage, error) {
	begun := phase("part: savepoint and its rollback")
	savepoint, err := tx.Begin(ctx)
	begun()
	if err != nil {
		return planNode{}, nil, err
	}
	defer func() { defer phase("part: savepoint and its rollback")(); _ = savepoint.Rollback(ctx) }()
	explained := phase("part: explain")
	results, err := savepoint.Conn().PgConn().Exec(ctx, "explain (generic_plan, verbose, summary, format json) "+sql).ReadAll()
	explained()
	if err != nil {
		return planNode{}, nil, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 {
		return planNode{}, nil, fmt.Errorf("explain answered %d results, not one plan", len(results))
	}
	text := json.RawMessage(results[0].Rows[0][0])
	var plans []struct{ Plan planNode }
	if err := json.Unmarshal(text, &plans); err != nil {
		return planNode{}, nil, fmt.Errorf("read the plan: %w", err)
	}
	if len(plans) != 1 {
		return planNode{}, nil, fmt.Errorf("explain answered %d plans, not one", len(plans))
	}
	return plans[0].Plan, text, nil
}

type planNode struct {
	Type      string     `json:"Node Type"`
	Relation  string     `json:"Relation Name"`
	Alias     string     `json:"Alias"`
	Index     string     `json:"Index Name"`
	IndexCond string     `json:"Index Cond"`
	OrderBy   string     `json:"Order By"`
	Plans     []planNode `json:"Plans"`
}

func (n planNode) named(tables map[string]bool) {
	if n.Relation != "" {
		tables[n.Relation] = true
	}
	for _, below := range n.Plans {
		below.named(tables)
	}
}

func (n planNode) search(relation, alias string, partial []string, into map[string][]indexSearch) {
	switch n.Type {
	case "Seq Scan":
		into[n.Relation] = append(into[n.Relation], indexSearch{whole: true})
	case "Bitmap Heap Scan":
		relation, alias = n.Relation, n.Alias
	case "BitmapAnd":
		var together indexSearch
		for _, below := range n.Plans {
			arm := map[string][]indexSearch{}
			below.search(relation, alias, partial, arm)
			for table, searches := range arm {
				if table != relation {
					into[table] = append(into[table], searches...)
					continue
				}
				for _, search := range searches {
					together.columns = append(together.columns, search.columns...)
				}
			}
		}
		slices.Sort(together.columns)
		together.columns = slices.Compact(together.columns)
		into[relation] = append(into[relation], together)
		return
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
		if n.Type != "Bitmap Index Scan" {
			relation, alias = n.Relation, n.Alias
		}
		into[relation] = append(into[relation], indexSearch{
			columns: columnsOf(alias, n.IndexCond),
			whole:   n.IndexCond == "" && n.OrderBy == "" && !slices.Contains(partial, n.Index),
		})
	}
	for _, below := range n.Plans {
		below.search(relation, alias, partial, into)
	}
}

var sqlString = regexp.MustCompile(`'(?:[^']|'')*'`)

func columnsOf(alias, condition string) []string {
	quoted := pgx.Identifier{alias}.Sanitize()
	column := regexp.MustCompile(`(?:\b` + regexp.QuoteMeta(alias) + `|` + regexp.QuoteMeta(quoted) + `)\.(?:([a-z_][a-z0-9_]*)|"((?:[^"]|"")+)")`)
	var columns []string
	for _, match := range column.FindAllStringSubmatch(sqlString.ReplaceAllString(condition, "''"), -1) {
		columns = append(columns, match[1]+strings.ReplaceAll(match[2], `""`, `"`))
	}
	if len(columns) == 0 && condition != "" {
		return []string{condition}
	}
	slices.Sort(columns)
	return slices.Compact(columns)
}
