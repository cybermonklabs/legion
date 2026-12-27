package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ownerRunFunctions = struct {
	sync.Mutex
	templates, names map[string]bool
}{templates: map[string]bool{}, names: map[string]bool{}}

func learnOwnerRunFunctions(ctx context.Context, template string, q store.Queryer) error {
	ownerRunFunctions.Lock()
	defer ownerRunFunctions.Unlock()
	if ownerRunFunctions.templates[template] {
		return nil
	}
	var names []string
	if err := q.QueryRow(ctx, `select array(
		select proname::text from pg_proc where prosecdef and pronamespace = 'public'::regnamespace)`).Scan(&names); err != nil {
		return fmt.Errorf("read the functions that run as their owner: %w", err)
	}
	for _, name := range names {
		ownerRunFunctions.names[strings.ToLower(name)] = true
	}
	ownerRunFunctions.templates[template] = true
	return nil
}

func mayCallOwnerRunFunction(sql string) bool {
	text := strings.ToLower(sql)
	ownerRunFunctions.Lock()
	defer ownerRunFunctions.Unlock()
	for name := range ownerRunFunctions.names {
		if strings.Contains(text, name) {
			return true
		}
	}
	return false
}

var parserTrapped atomic.Bool

func publicCallsIn(sql string) (names []string, err error) {
	if parserTrapped.Load() {
		return nil, errors.New("the SQL parser trapped earlier in this process")
	}
	defer func() {
		if trap := recover(); trap != nil {
			parserTrapped.Store(true)
			names, err = nil, fmt.Errorf("the SQL parser trapped: %v", trap)
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	eachMessage(tree.ProtoReflect(), func(message protoreflect.Message) {
		call, ok := message.Interface().(*pg_query.FuncCall)
		if !ok {
			return
		}
		parts := call.GetFuncname()
		if last := len(parts) - 1; last == 0 || last > 0 && parts[last-1].GetString_().GetSval() == "public" {
			names = append(names, strings.ToLower(parts[last].GetString_().GetSval()))
		}
	})
	return names, nil
}

func eachMessage(message protoreflect.Message, visit func(protoreflect.Message)) {
	visit(message)
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for index := range list.Len() {
				eachMessage(list.Get(index).Message(), visit)
			}
		default:
			eachMessage(value.Message(), visit)
		}
		return true
	})
}

type catalogBody struct {
	Name     string
	OwnerRun bool
	View     bool
	Text     string
}

func readBodies(ctx context.Context, tx pgx.Tx) (map[string]catalogBody, error) {
	rows, err := tx.Query(ctx, `
		select p.proname::text, p.prosecdef, false, lower(pg_get_functiondef(p.oid))
		from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and not exists (select from pg_depend d
			where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		union all
		select c.relname::text, false, true, lower(pg_get_viewdef(c.oid))
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'v' and not exists (select from pg_depend d
			where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`)
	if err != nil {
		return nil, fmt.Errorf("read the functions and views: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[catalogBody])
	if err != nil {
		return nil, fmt.Errorf("read the functions and views: %w", err)
	}
	bodies := map[string]catalogBody{}
	for _, body := range read {
		held := bodies[strings.ToLower(body.Name)]
		body.OwnerRun = body.OwnerRun || held.OwnerRun
		body.Text += "\n" + held.Text
		bodies[strings.ToLower(body.Name)] = body
	}
	return bodies, nil
}

func (c checkCatalog) calledIn(sql string) ([]string, error) {
	names, err := publicCallsIn(sql)
	if err != nil {
		return nil, fmt.Errorf("the functions that it calls cannot be read: %w", err)
	}
	called := slices.DeleteFunc(names, func(name string) bool {
		body, known := c.bodies[name]
		return !known || body.View
	})
	slices.Sort(called)
	return slices.Compact(called), nil
}

var (
	bodyWord   = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	dynamicSQL = regexp.MustCompile(`\bexecute\b`)
)

func (c checkCatalog) reachedFrom(function string) (tables []string, dynamic bool) {
	reached, seen := map[string]bool{}, map[string]bool{}
	tableNamed := map[string]string{}
	for table := range c.protected {
		tableNamed[strings.ToLower(table)] = table
	}
	for pending := []string{function}; len(pending) > 0; {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[name] {
			continue
		}
		seen[name] = true
		dynamic = dynamic || dynamicSQL.MatchString(c.bodies[name].Text)
		for _, word := range bodyWord.FindAllString(c.bodies[name].Text, -1) {
			if table, known := tableNamed[word]; known {
				reached[table] = true
			}
			if _, known := c.bodies[word]; known && !seen[word] {
				pending = append(pending, word)
			}
		}
	}
	return slices.Sorted(maps.Keys(reached)), dynamic
}

type scanCount struct {
	Relation, Table           string
	Index                     bool
	Scans, Returned, Inserted int64
}

func scanCounts(ctx context.Context, tx pgx.Tx) (map[string]scanCount, error) {
	rows, err := tx.Query(ctx, `
		select c.relname::text, root.relname::text, false, pg_stat_get_xact_numscans(c.oid),
			pg_stat_get_xact_tuples_returned(c.oid), pg_stat_get_xact_tuples_inserted(c.oid)
		from pg_class c join pg_class root on root.oid = coalesce(pg_partition_root(c.oid)::oid, c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
		union all
		select i.relname::text, root.relname::text, true, pg_stat_get_xact_numscans(i.oid),
			pg_stat_get_xact_tuples_returned(i.oid), 0::bigint
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class c on c.oid = x.indrelid
			join pg_class root on root.oid = coalesce(pg_partition_root(c.oid)::oid, c.oid)
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'`)
	if err != nil {
		return nil, fmt.Errorf("read the transaction's scan counters: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[scanCount])
	if err != nil {
		return nil, fmt.Errorf("read the transaction's scan counters: %w", err)
	}
	counts := map[string]scanCount{}
	for _, count := range read {
		counts[count.Relation] = count
	}
	return counts, nil
}

type tableReads struct{ wholeScans, indexScans, found, widest, inserted int64 }

func readsBetween(before, after map[string]scanCount) map[string]tableReads {
	reads := map[string]tableReads{}
	for relation, count := range after {
		scans, returned := count.Scans-before[relation].Scans, count.Returned-before[relation].Returned
		table := reads[count.Table]
		if !count.Index {
			table.wholeScans += scans
			table.inserted += count.Inserted - before[relation].Inserted
		} else if scans > 0 {
			table.indexScans += scans
			table.found += returned
			table.widest = max(table.widest, returned/scans)
		}
		reads[count.Table] = table
	}
	return reads
}

func judgeCalls(ctx context.Context, tx pgx.Tx, statement requestStatement, functions []string, request statementSearches, catalog checkCatalog, found faultList, oneRow oneRowReads) (map[string]tableReads, error) {
	if len(functions) == 0 {
		return nil, nil
	}
	before, err := scanCounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	refused := executeAgain(ctx, tx, statement)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	after, err := scanCounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	reads := readsBetween(before, after)
	for _, function := range functions {
		tables, dynamic := catalog.reachedFrom(function)
		name := catalog.bodies[function].Name
		if refused != nil {
			found.add(statement, IndexFault{Function: name, Refused: refused})
		}
		if dynamic {
			found.add(statement, IndexFault{Function: name, Refused: errors.New("it executes SQL that it builds, so its text does not name every table that it reads")})
		}
		for _, table := range tables {
			rows := catalog.protected[table]
			if rows.oneRow != "" && rows.refused == nil {
				if reads[table].wholeScans+reads[table].indexScans > 0 {
					oneRow.add(table, rows, statement)
				}
				continue
			}
			whole, unproved := judgeReads(reads[table], rows.held, request.byTable[len(bitmapScans)-1][table])
			switch {
			case whole:
				found.add(statement, IndexFault{Table: table, Function: name, Whole: true})
			case unproved != nil && refused == nil:
				found.add(statement, IndexFault{Table: table, Function: name, Refused: unproved})
			}
		}
	}
	return reads, nil
}

func judgeReads(reads tableReads, rows int64, beside []indexSearch) (whole bool, unproved error) {
	switch {
	case reads.wholeScans > 0 && wholeReads(beside) == 0,
		len(beside) == 0 && rows >= seededRows && reads.widest*2 >= rows:
		return true, nil
	case len(beside) > 0:
		return false, errors.New("the statement also reads the table itself, so the counters do not show what the function reads")
	case reads.inserted > 0 && reads.indexScans == 0:
		return false, nil
	case rows < seededRows:
		return false, fmt.Errorf("the table holds %d rows in the check's database, fewer than the %d that tell a search from a whole read", rows, seededRows)
	case reads.found == 0:
		return false, errors.New("the call found no row of the table by an index")
	}
	return false, nil
}

func executeAgain(ctx context.Context, tx pgx.Tx, statement requestStatement) error {
	if !statement.kept {
		return errors.New("its arguments were not kept")
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return errWithoutValues(err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	rows, err := savepoint.Query(ctx, statement.sql, statement.args...)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	return errWithoutValues(err)
}

func errWithoutValues(err error) error {
	if err == nil {
		return nil
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return fmt.Errorf("the call failed with SQLSTATE %s", refused.Code)
	}
	return errors.New("the call could not be sent")
}
