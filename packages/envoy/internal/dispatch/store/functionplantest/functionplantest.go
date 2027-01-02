// Package functionplantest plans the statements inside the functions of a database, which no plan of a
// statement that calls them shows, and finds those that read a table from end to end.
//
// It takes each body from the catalogue and splits it with PostgreSQL's own PL/pgSQL parser. It puts a typed
// parameter in the place of each variable, a temporary table in the place of each transition table, with the
// columns of every table whose triggers name it, and asks for a generic plan with sequential scans, hash joins and merge joins off and little memory for a hashed
// subquery. A table is then read whole only where no index serves the statement for every value. That is no
// proof of a slow statement: with the value at hand PostgreSQL can still choose the index.
//
// A statement that has no plan is a fault as well. Every index of an empty table costs the same, so a table
// that a function searches by a key must hold a row, or the plan can take an index that does not serve it.
// A plan does not show which branch of a function runs.
package functionplantest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ErrMadeAtRunTime says that a statement has no plan because the function makes its text when it runs.
var ErrMadeAtRunTime = errors.New("its text is made at run time")

// Fault is one reason why a statement inside a function does not pass. Refused says why it has no plan.
// Where Refused is nil, the plan reads Table whole, and Scan says how.
type Fault struct {
	Function, Table, Scan, Statement string
	Refused                          error
}

func (f Fault) String() string {
	what := "reads " + f.Table + " whole (" + f.Scan + ")"
	if f.Refused != nil {
		what = fmt.Sprintf("has no plan: %v", f.Refused)
	}
	return fmt.Sprintf("%s %s | %s", f.Function, what, strings.Join(strings.Fields(f.Statement), " "))
}

// Report is what Check found. Functions holds each function that it planned, by the number of its statements.
type Report struct {
	Functions map[string]int
	Faults    []Fault
}

// Statements is the number of statements that Check planned.
func (r Report) Statements() int {
	total := 0
	for _, statements := range r.Functions {
		total += statements
	}
	return total
}

type function struct {
	name, language, definition         string
	body, searchPath                   string
	argumentNames, argumentTypes       []string
	tables                             []string
	transitionNames, transitionColumns []string
}

const functionsQuery = `
	select p.proname::text, l.lanname::text, pg_get_functiondef(p.oid), coalesce(p.prosrc, ''),
		coalesce((select substring(setting from 'search_path=(.*)') from unnest(p.proconfig) setting where setting like 'search_path=%'), 'public'),
		coalesce(p.proargnames, '{}'::text[]),
		array(select format_type(argument, null) from unnest(coalesce(p.proallargtypes, p.proargtypes::oid[])) with ordinality a(argument, place) order by place),
		array(select distinct g.tgrelid::regclass::text from pg_trigger g where g.tgfoid = p.oid and not g.tgisinternal order by 1),
		coalesce(transitions.names, '{}'), coalesce(transitions.columns, '{}')
	from pg_proc p join pg_language l on l.oid = p.prolang cross join lateral (
		select array_agg(name order by name) as names, array_agg(columns order by name) as columns from (
			select name, string_agg(format('%I %s', attname, kind), ', ' order by attname) as columns from (
				select distinct on (named.name, a.attname) named.name, a.attname, format_type(a.atttypid, a.atttypmod) as kind
				from pg_trigger g cross join lateral unnest(array[g.tgoldtable::text, g.tgnewtable::text]) named(name)
					join pg_attribute a on a.attrelid = g.tgrelid and a.attnum > 0 and not a.attisdropped
				where g.tgfoid = p.oid and named.name is not null
				order by named.name, a.attname, g.tgrelid::regclass::text) fields
			group by name) tables) transitions
	where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p') and l.lanname in ('plpgsql', 'sql')
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')`

func readFunctions(ctx context.Context, conn *pgx.Conn) (map[string][]function, error) {
	if _, err := conn.Exec(ctx, "set local search_path = pg_catalog"); err != nil {
		return nil, fmt.Errorf("read the functions: %w", err)
	}
	rows, err := conn.Query(ctx, functionsQuery)
	if err != nil {
		return nil, fmt.Errorf("read the functions: %w", err)
	}
	functions := map[string][]function{}
	var f function
	_, err = pgx.ForEachRow(rows, []any{&f.name, &f.language, &f.definition, &f.body, &f.searchPath, &f.argumentNames, &f.argumentTypes,
		&f.tables, &f.transitionNames, &f.transitionColumns}, func() error {
		functions[f.name] = append(functions[f.name], f)
		f = function{}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the functions: %w", err)
	}
	return functions, nil
}

const sizedTables = `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', c.relname::text,
		'relpages', (pg_relation_size(c.oid) / current_setting('block_size')::bigint)::integer,
		'reltuples', case when pg_relation_size(c.oid) > 0 then 1000000 else -1 end::real)
	from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'`

// TriggerFunctions names each PL/pgSQL function of schema public that a trigger calls.
func TriggerFunctions(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	var names []string
	if err := conn.QueryRow(ctx, `select array(
		select distinct p.proname::text from pg_trigger g join pg_proc p on p.oid = g.tgfoid join pg_language l on l.oid = p.prolang
		where not g.tgisinternal and p.pronamespace = 'public'::regnamespace and l.lanname = 'plpgsql' order by 1)`).Scan(&names); err != nil {
		return nil, fmt.Errorf("read the trigger functions: %w", err)
	}
	return names, nil
}

// Check plans each statement of the functions named in roots and of every function of schema public that they
// call. It runs in the transaction that conn has open, whose settings and temporary tables it changes.
func Check(ctx context.Context, conn *pgx.Conn, roots []string) (Report, error) {
	report := Report{Functions: map[string]int{}}
	functions, err := readFunctions(ctx, conn)
	if err != nil {
		return report, err
	}
	for _, setting := range []string{
		"set local enable_seqscan = off", "set local enable_hashjoin = off", "set local enable_mergejoin = off", "set local plan_cache_mode = force_generic_plan",
		"set local work_mem = '64kB'", "set local hash_mem_multiplier = 1",
	} {
		if _, err := conn.Exec(ctx, setting); err != nil {
			return report, fmt.Errorf("%s: %w", setting, err)
		}
	}
	if _, err := conn.Exec(ctx, sizedTables); err != nil {
		return report, fmt.Errorf("size the tables: %w", err)
	}
	partial, err := partialIndexes(ctx, conn)
	if err != nil {
		return report, err
	}
	seen, plans := map[string]bool{}, map[string]planned{}
	for pending := slices.Clone(roots); len(pending) > 0; {
		name := pending[0]
		pending = pending[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		if len(functions[name]) == 0 {
			return report, fmt.Errorf("the database has no function %s", name)
		}
		for _, f := range functions[name] {
			p := planner{ctx: ctx, conn: conn, function: f, functions: functions, partial: partial, report: &report, plans: plans}
			if err := p.check(); err != nil {
				return report, fmt.Errorf("%s: %w", f.name, err)
			}
			pending = append(pending, slices.Sorted(maps.Keys(p.called))...)
		}
	}
	return report, nil
}

func partialIndexes(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	var names []string
	if err := conn.QueryRow(ctx, `select array(select i.relname::text from pg_index x join pg_class i on i.oid = x.indexrelid
		where x.indpred is not null)`).Scan(&names); err != nil {
		return nil, fmt.Errorf("read the partial indexes: %w", err)
	}
	return names, nil
}

type planner struct {
	ctx       context.Context
	conn      *pgx.Conn
	function  function
	functions map[string][]function
	partial   []string
	report    *Report
	plans     map[string]planned
	called    map[string]bool
	variables map[string]string
	records   map[string]map[string]string
	copies    map[string]string
}

func (p *planner) check() error {
	p.called, p.variables, p.records, p.copies = map[string]bool{}, map[string]string{}, map[string]map[string]string{}, map[string]string{}
	for index, name := range p.function.argumentNames {
		if name != "" && index < len(p.function.argumentTypes) {
			p.variables[strings.ToLower(name)] = p.function.argumentTypes[index]
		}
	}
	if _, err := p.conn.Exec(p.ctx, "set local search_path = "+p.function.searchPath); err != nil {
		return err
	}
	for index, name := range p.function.transitionNames {
		if _, err := p.conn.Exec(p.ctx, fmt.Sprintf(`drop table if exists pg_temp.%[1]s; create temporary table %[1]s (%[2]s)`,
			pgx.Identifier{name}.Sanitize(), p.function.transitionColumns[index])); err != nil {
			return fmt.Errorf("stand in for the transition table %s: %w", name, err)
		}
	}
	defer func() {
		for _, name := range p.function.transitionNames {
			_, _ = p.conn.Exec(p.ctx, "drop table if exists pg_temp."+pgx.Identifier{name}.Sanitize())
		}
	}()
	if p.function.language == "sql" {
		return p.checkStatements(p.function.body)
	}
	for name, kind := range map[string]string{
		"tg_op": "text", "tg_name": "name", "tg_when": "text", "tg_level": "text", "tg_table_name": "name", "tg_table_schema": "name",
		"tg_relname": "name", "tg_relid": "oid", "tg_nargs": "integer", "tg_argv": "text[]", "found": "boolean", "sqlstate": "text", "sqlerrm": "text",
	} {
		p.variables[name] = kind
	}
	for _, found := range rowDeclaration.FindAllStringSubmatch(p.function.body, -1) {
		p.variables[strings.ToLower(found[1])] = found[2]
	}
	text, err := pgquery.ParsePlPgSqlToJSON(rowDeclaration.ReplaceAllString(p.function.definition, "$1 record"))
	if err != nil {
		return fmt.Errorf("parse the body: %w", err)
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return fmt.Errorf("read the parsed body: %w", err)
	}
	p.declare(parsed)
	p.walk(parsed)
	return nil
}

func (p *planner) checkStatements(body string) error {
	tree, err := pgquery.Parse(body)
	if err != nil {
		return fmt.Errorf("split the body: %w", err)
	}
	for _, statement := range tree.GetStmts() {
		text := body[statement.GetStmtLocation():]
		if length := statement.GetStmtLen(); length > 0 {
			text = text[:length]
		}
		p.plan(text, nil)
	}
	return nil
}

var rowDeclaration = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\s+((?:public\.)?[a-z_][a-z0-9_]*)%rowtype`)

var declaration = regexp.MustCompile(`(?im)^\s*([a-z_][a-z0-9_]*)\s+(?:constant\s+)?([a-z_][a-z0-9_. ]*(?:\([0-9, ]+\))?(?:\[\])?)\s*(?::=[^;]*|=[^;]*|default [^;]*)?;`)

func (p *planner) declare(parsed any) {
	each(parsed, func(kind string, node map[string]any) {
		name, _ := node["refname"].(string)
		if name = strings.ToLower(name); name == "" {
			return
		}
		switch kind {
		case "PLpgSQL_var":
			if _, known := p.variables[name]; known {
				return
			}
			if named := typeName(node["datatype"]); named != "" && !strings.EqualFold(named, "UNKNOWN") {
				p.variables[name] = named
			}
		case "PLpgSQL_rec":
			if _, known := p.variables[name]; !known && p.records[name] == nil {
				p.records[name] = map[string]string{}
			}
		}
	})
	declared, _, _ := strings.Cut(p.function.body, "begin")
	for _, found := range declaration.FindAllStringSubmatch(declared, -1) {
		name, named := strings.ToLower(found[1]), strings.TrimSpace(found[2])
		if named != "record" {
			p.variables[name] = named
			delete(p.records, name)
		}
	}
}

func typeName(datatype any) string {
	named, _ := datatype.(map[string]any)
	inner, _ := named["PLpgSQL_type"].(map[string]any)
	name, _ := inner["typname"].(string)
	if own, held := strings.CutPrefix(name, "pg_catalog."); held {
		return strings.Trim(own, `"`)
	}
	return name
}

func each(node any, visit func(kind string, node map[string]any)) {
	switch node := node.(type) {
	case []any:
		for _, below := range node {
			each(below, visit)
		}
	case map[string]any:
		for _, kind := range slices.Sorted(maps.Keys(node)) {
			if below, held := node[kind].(map[string]any); held {
				visit(kind, below)
			}
			each(node[kind], visit)
		}
	}
}

func (p *planner) walk(node any) {
	switch node := node.(type) {
	case []any:
		for _, below := range node {
			p.walk(below)
		}
	case map[string]any:
		for _, first := range []string{"query", "sqlstmt", "cond", "expr"} {
			if below, held := node[first].(map[string]any); held {
				p.expression(below, recordOf(node))
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(node)) {
			below, held := node[kind].(map[string]any)
			switch {
			case held && slices.Contains([]string{"query", "sqlstmt", "cond", "expr"}, kind) && below["PLpgSQL_expr"] != nil:
			case kind == "PLpgSQL_expr" && held:
				p.expression(node, "")
			case kind == "PLpgSQL_stmt_dynexecute" || kind == "PLpgSQL_stmt_dynfors":
				p.fault(fmt.Sprint(below["query"]), ErrMadeAtRunTime)
			case kind != "datums":
				p.walk(node[kind])
			}
		}
	}
}

func recordOf(statement map[string]any) string {
	for _, place := range []string{"var", "target"} {
		held, _ := statement[place].(map[string]any)
		record, _ := held["PLpgSQL_rec"].(map[string]any)
		if name, _ := record["refname"].(string); name != "" {
			return strings.ToLower(name)
		}
	}
	return ""
}

const (
	parsedStatement  = 0
	parsedExpression = 2
	parsedAssignment = 3
)

var rowCopy = regexp.MustCompile(`(?i)^\s*([a-z_][a-z0-9_]*)\s*:?=\s*(new|old)\s*$`)

var (
	assignment       = regexp.MustCompile(`(?s)^\s*[a-zA-Z_"][^:=]*:?=`)
	recordAssignment = regexp.MustCompile(`^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*:?=`)
)

func (p *planner) expression(node map[string]any, record string) {
	expression, held := node["PLpgSQL_expr"].(map[string]any)
	if !held {
		return
	}
	text, _ := expression["query"].(string)
	mode, _ := expression["parseMode"].(float64)
	switch {
	case int(mode) == parsedExpression:
		text = "select " + text
	case int(mode) >= parsedAssignment:
		if copied := rowCopy.FindStringSubmatch(text); copied != nil {
			p.copies[strings.ToLower(copied[1])] = strings.ToLower(copied[2])
			return
		}
		if assigned := recordAssignment.FindStringSubmatch(text); assigned != nil && p.records[strings.ToLower(assigned[1])] != nil {
			record = strings.ToLower(assigned[1])
			text = "select (" + text[len(assigned[0]):] + "\n).*"
			break
		}
		text = "select " + assignment.ReplaceAllString(text, "")
	}
	if p.records[record] == nil {
		p.plan(text, nil)
		return
	}
	p.plan(text, func(fields map[string]string) { maps.Copy(p.records[record], fields) })
}

func (p *planner) fault(statement string, err error) {
	p.report.Faults = append(p.report.Faults, Fault{Function: p.function.name, Statement: statement, Refused: err})
}

var unplanned = regexp.MustCompile(`(?i)^\s*(?:lock|set|reset|notify|truncate)\b`)

func (p *planner) plan(statement string, learn func(map[string]string)) {
	statement = strings.TrimSuffix(strings.TrimSpace(statement), ";")
	if statement == "" || unplanned.MatchString(statement) {
		return
	}
	p.report.Functions[p.function.name]++
	if len(p.function.tables) == 0 {
		if err := p.planFor(statement, learn); err != nil {
			p.fault(statement, err)
		}
		return
	}
	var refused []error
	for _, table := range p.function.tables {
		p.variables["new"], p.variables["old"] = table, table
		if err := p.planFor(statement, learn); err != nil {
			refused = append(refused, err)
		}
	}
	if len(refused) == len(p.function.tables) {
		p.fault(statement, refused[0])
	}
}

func (p *planner) planFor(statement string, learn func(map[string]string)) error {
	bound, err := p.bind(statement)
	if err != nil {
		return err
	}
	scans, err := p.wholeReads(bound)
	if err != nil {
		return err
	}
	for _, scan := range scans {
		fault := Fault{Function: p.function.name, Table: scan.Relation, Scan: scan.String(), Statement: statement}
		if !slices.Contains(p.report.Faults, fault) {
			p.report.Faults = append(p.report.Faults, fault)
		}
	}
	if learn == nil {
		return nil
	}
	fields, err := p.describe(bound)
	if err != nil {
		return fmt.Errorf("describe its columns: %w", err)
	}
	learn(fields)
	return nil
}

type planned struct {
	scans []node
	err   error
}

func (p *planner) wholeReads(bound string) ([]node, error) {
	key := p.function.searchPath + "\x00" + bound
	if len(p.function.transitionNames) > 0 {
		key = p.function.name + "\x00" + key
	}
	known, held := p.plans[key]
	if !held {
		known.scans, known.err = p.explain(bound)
		p.plans[key] = known
	}
	return known.scans, known.err
}

func (p *planner) explain(bound string) ([]node, error) {
	conn := p.conn.PgConn()
	results, err := conn.Exec(p.ctx, "savepoint functionplantest; explain (generic_plan, verbose, format json) "+bound+"; release savepoint functionplantest").ReadAll()
	if err != nil {
		if _, undone := conn.Exec(p.ctx, "rollback to savepoint functionplantest; release savepoint functionplantest").ReadAll(); undone != nil {
			return nil, errors.Join(err, undone)
		}
		return nil, err
	}
	if len(results) != 3 || len(results[1].Rows) != 1 {
		return nil, fmt.Errorf("explain answered %d results", len(results))
	}
	var plans []struct{ Plan node }
	if err := json.Unmarshal(results[1].Rows[0][0], &plans); err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	var scans []node
	for _, plan := range plans {
		scans = append(scans, plan.Plan.readsWhole(p.partial, node{})...)
	}
	return scans, nil
}

func (p *planner) describe(bound string) (map[string]string, error) {
	described, err := p.conn.Prepare(p.ctx, "", bound)
	if err != nil {
		return nil, err
	}
	var kinds []uint32
	for _, field := range described.Fields {
		kinds = append(kinds, field.DataTypeOID)
	}
	var names []string
	if err := p.conn.QueryRow(p.ctx, `select array(select format_type(kind, null) from unnest($1::oid[]) with ordinality k(kind, place) order by place)`, kinds).Scan(&names); err != nil {
		return nil, err
	}
	fields := map[string]string{}
	for index, field := range described.Fields {
		fields[strings.ToLower(field.Name)] = names[index]
	}
	return fields, nil
}

var systemColumns = map[string]string{"ctid": "tid", "xmin": "xid", "xmax": "xid", "tableoid": "oid"}

const caseOperand = "__case__variable_"

type replacement struct {
	from, to int
	text     string
}

var (
	referenceText = regexp.MustCompile(`^(?:"(?:[^"]|"")+"|[\pL_][\pL\pN_$]*)`)
	fieldText     = regexp.MustCompile(`^\s*\.\s*("(?:[^"]|"")+"|[\pL_][\pL\pN_$]*)`)
)

func (p *planner) bind(statement string) (string, error) {
	tree, err := pgquery.Parse(statement)
	if err != nil {
		return "", fmt.Errorf("parse it: %w", err)
	}
	var replaced []replacement
	var unknown error
	numbers := map[string]int{}
	parameter := func(name, named string) string {
		if numbers[name] == 0 {
			numbers[name] = len(numbers) + 1
		}
		return "($" + strconv.Itoa(numbers[name]) + "::" + named + ")"
	}
	eachMessage(tree.ProtoReflect(), func(message protoreflect.Message) {
		switch found := message.Interface().(type) {
		case *pg_query.FuncCall:
			parts := found.GetFuncname()
			last := parts[len(parts)-1].GetString_().GetSval()
			if len(p.functions[last]) > 0 && (len(parts) == 1 || parts[len(parts)-2].GetString_().GetSval() == "public") {
				p.called[last] = true
			}
		case *pg_query.ParamRef:
			number, at := int(found.GetNumber()), int(found.GetLocation())
			if number < 1 || number > len(p.function.argumentTypes) {
				unknown = fmt.Errorf("it names the parameter %d of %d", number, len(p.function.argumentTypes))
				return
			}
			replaced = append(replaced, replacement{at, at + len("$"+strconv.Itoa(number)), parameter("$"+strconv.Itoa(number), p.function.argumentTypes[number-1])})
		case *pg_query.ColumnRef:
			first := found.GetFields()[0].GetString_()
			if first == nil {
				return
			}
			name, at := strings.ToLower(first.GetSval()), int(found.GetLocation())
			end := at + len(referenceText.FindString(statement[at:]))
			if strings.HasPrefix(name, caseOperand) {
				replaced = append(replaced, replacement{at, end, "null"})
				return
			}
			if own := fieldText.FindStringSubmatch(statement[end:]); own != nil && name == p.function.name {
				if variable := strings.ToLower(strings.Trim(own[1], `"`)); p.variables[variable] != "" || p.records[variable] != nil {
					name, end = variable, end+len(own[0])
				}
			}
			row := name
			if copied := p.copies[name]; copied != "" {
				row = copied
			}
			if named, known := p.variables[row]; known {
				if field := fieldText.FindStringSubmatch(statement[end:]); field != nil && systemColumns[strings.ToLower(field[1])] != "" {
					column := strings.ToLower(field[1])
					replaced = append(replaced, replacement{at, end + len(field[0]), parameter(name+"."+column, systemColumns[column])})
					return
				}
				replaced = append(replaced, replacement{at, end, parameter(name, named)})
			} else if fields := p.records[name]; fields != nil {
				field := fieldText.FindStringSubmatch(statement[end:])
				if field == nil {
					unknown = fmt.Errorf("it uses the record %s whole", name)
					return
				}
				column := strings.ToLower(strings.Trim(field[1], `"`))
				if fields[column] == "" {
					unknown = fmt.Errorf("the type of %s.%s is not known", name, column)
					return
				}
				replaced = append(replaced, replacement{at, end + len(field[0]), parameter(name+"."+column, fields[column])})
			}
		}
	})
	if unknown != nil {
		return "", unknown
	}
	slices.SortFunc(replaced, func(a, b replacement) int { return b.from - a.from })
	for index, r := range replaced {
		if index == 0 || r.from != replaced[index-1].from {
			statement = statement[:r.from] + r.text + statement[r.to:]
		}
	}
	return statement, nil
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

type node struct {
	Type      string `json:"Node Type"`
	Relation  string `json:"Relation Name"`
	Schema    string `json:"Schema"`
	Index     string `json:"Index Name"`
	IndexCond string `json:"Index Cond"`
	OrderBy   string `json:"Order By"`
	Filter    string `json:"Filter"`
	Plans     []node `json:"Plans"`
}

func (n node) String() string {
	how := n.Type
	if n.Index != "" {
		how += " of " + n.Index
	}
	if n.Filter != "" {
		how += ", filter " + n.Filter
	}
	return how
}

func (n node) readsWhole(partial []string, above node) []node {
	var whole []node
	if n.Type == "Bitmap Index Scan" {
		n.Relation, n.Schema, n.Filter = above.Relation, above.Schema, above.Filter
	}
	switch {
	case n.Schema != "public":
	case n.Type == "Seq Scan":
		whole = append(whole, n)
	case n.Type == "Index Scan", n.Type == "Index Only Scan", n.Type == "Bitmap Index Scan":
		firstRowsAlone := above.Type == "Limit" && n.Filter == ""
		if n.IndexCond == "" && n.OrderBy == "" && !firstRowsAlone && !slices.Contains(partial, n.Index) {
			whole = append(whole, n)
		}
	}
	from := n
	if n.Type == "BitmapAnd" || n.Type == "BitmapOr" {
		from.Relation, from.Schema, from.Filter = above.Relation, above.Schema, above.Filter
	}
	for _, below := range n.Plans {
		whole = append(whole, below.readsWhole(partial, from)...)
	}
	return whole
}
