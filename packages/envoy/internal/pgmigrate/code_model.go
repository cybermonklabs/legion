package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// codeReader overlays pending definitions on a lazy reading of the census's catalog. One lives
// for a whole census, so a later pending migration reads the code an earlier one leaves behind.
// It never executes a definition or changes the connection's settings.
type codeReader struct {
	ctx           context.Context
	q             Querier
	schema        *string
	path          []string
	ready         bool
	functions     map[string][]*codeFunction
	functionNames map[string]bool
	byOID         map[uint32]*codeFunction
	// kept holds, by oid, the catalog functions a query read beside the operators, casts and
	// stored expressions that name them, for functionOID to adopt when the census first meets
	// each by its oid, as it would read it then.
	kept          map[uint32]*codeFunction
	relations     map[string]*codeRelation
	relationNames map[string]bool
	// keptRelations holds, by name, the catalog's relations of names a query read ahead of
	// loadRelations (incomingKeys), for loadRelations to take in place of its own query.
	keptRelations map[string][]*codeRelation
	// deferred holds, by relation name, the pending changes of relations the census has not read
	// yet (onRelation).
	deferred      map[string][]func() error
	operators     map[string][]*codeOperator
	operatorNames map[string]bool
	casts         map[string][]*codeCast
	castTargets   map[string]bool
	types         map[string][]codeType
	typeNames     map[string]bool
	domains       map[uint32]*codeDomain
	domainNames   map[string]*codeDomain
	typeDomains   map[uint32][]uint32
	// domainsRead says the catalog's checked domains are in domains (loadCheckedDomains).
	domainsRead bool
	// typeDefs holds, by schema and name, each type a pending statement creates, renames or moves
	// but a domain (codeTypeDef); inputTypes what reading a literal of each catalog type the census
	// has met runs (catalogInput), nil for an oid the catalog holds no type of; a pending alter
	// type replaces a catalog composite type's entry with its pending definition
	// (alterTypeAttributes).
	typeDefs   map[string]*codeTypeDef
	inputTypes map[uint32]*codeInputType
	// literals are the functions an untyped literal can run (literalInputs): the catalog's, once
	// literalsRead, and each pending type's, in the order the pending statements create them.
	literals     []*codeLiteralInput
	literalsRead bool
	// extensions are extensions whose pending create or update can introduce types the census
	// cannot read. updatedExtensions invalidates their catalog types and every function of
	// those extensions, whose definitions an update script can replace (updatedFunction).
	extensions        []string
	updatedExtensions map[string]bool
	// installedExtensions says, for each extension a pending create or drop extension names,
	// whether it is installed after the last such statement (createExtension, dropExtension).
	installedExtensions map[string]bool
	// pathSchemas holds, by search path, the current_schema() of a body whose search path it is,
	// read once for each (schemaOf).
	pathSchemas map[string]*string
	memo        *parseMemo
	prepared    map[string]*pg_query.Node
	generation  uint64
}

type codeFunction struct {
	oid                                      uint32
	schema, name, language, volatility, kind string
	args, argNames                           []string
	defaults                                 int
	variadic                                 bool
	path                                     []string
	boundPath                                []string
	schemaPath                               []string
	changed, dropped                         bool
	// replaced says a pending create or replace, rename or set schema gave the function another
	// implementation or name than the catalog's: an entry of volatileNativeEffects, which
	// describes a built-in by its name, no longer describes it.
	replaced       bool
	definition     string
	node           *pg_query.CreateFunctionStmt
	bodyRead       bool
	bodyStatements []statement
	plpgsql        any
	bodyWhy        string
	// parsedBody is what parsing a pending function's string body in sql answered when the
	// function was created (createFunction), which body reads in place of parsing it again.
	parsedBody *parsed[[]statement]
	// strict says Postgres does not call the function for a null argument (proisstrict), as it
	// does not call a strict input function for a null literal.
	strict bool
	// library and symbol are pg_proc.probin and pg_proc.prosrc of a catalog function in c: the
	// shared library and the C function in it that Postgres calls. Both are "" for any other
	// function and for a pending definition, including a create or replace of a catalog function.
	// extension is the extension a catalog function with oid 16384 or above belongs to
	// (pg_depend deptype e), or "". A create or replace keeps it; a pending alter extension …
	// add or drop sets or clears it for any function (changeMembership).
	library, symbol, extension string
	// aggregate is what an aggregate runs (codeAggregate), nil for any other function.
	aggregate *codeAggregate
}

func (f *codeFunction) label() string {
	return namePart(f.name) + "(" + strings.Join(f.argNames, ", ") + ")"
}
func (f *codeFunction) native() bool { return f.language == "internal" || f.language == "c" }

// builtin says f is a function initdb made: one the catalog holds below the first oid it gives
// a user's object (16384).
func (f *codeFunction) builtin() bool { return f.oid > 0 && f.oid < 16384 }

// judgedNative says the census reads no body of f: it judges f by the native rule (nativeReason)
// or, for an aggregate, follows the functions it runs (codeFollower.aggregate).
func (f *codeFunction) judgedNative() bool {
	return f.native() || f.builtin() && !f.changed
}

func (f *codeFunction) signature() string { return strings.Join(f.args, ",") }
func (f *codeFunction) fits(n int) bool {
	return n >= len(f.args)-f.defaults && (n <= len(f.args) || f.variadic)
}

// codeRelation is a relation as the census reads it at a point of the pending migrations: the
// catalog's, read lazily, with each pending change over it, or one a pending statement creates
// (pending; kind "" for a name no statement the census read creates). writeCode is the one place
// that gathers what a write of it runs: its triggers, rules, stored expressions (columns, checks,
// policies), the base tables of a view, the actions of the foreign keys that reference it, and the
// writes of its descendants. rowType is the catalog's row type of a relation the catalog holds
// (pg_class.reltype), 0 for an index or a relation a pending statement creates.
type codeRelation struct {
	oid, rowType              uint32
	schema, name, kind        string
	visible, pending, dropped bool
	triggersRead, keysRead    bool
	triggers                  []*codeTrigger
	keys                      []codeKey
	// exprsRead says columns, checks, rowSecurity, policies and primaryKey hold the catalog's;
	// primaryKey is nil where the census cannot tell the key's columns. exprsLocked is the
	// SQLSTATE that ended the read of the expressions behind another session's lock (deparsed).
	exprsRead   bool
	exprsLocked string
	columns     []*codeColumn
	checks      []*codeCheck
	rowSecurity bool
	policies    []*codePolicy
	primaryKey  []string
	rulesRead   bool
	rules       []*codeRule
	viewRead    bool
	view        *codeView
	// children are the relations that inherit from r, its inheritance children or, where r is
	// partitioned, its partitions: the catalog's (pg_inherits), once childrenRead, which it can hold
	// only where hasChildren (pg_class.relhassubclass), with each pending link over them
	// (codeReader.link, unlink). defaultPartition is a partitioned table's default partition,
	// from pg_partitioned_table.partdefid or a pending link's bound. parent is the partitioned
	// table r is a partition of, once parentRead: the catalog's, which it holds where isPartition
	// (pg_class.relispartition), or the one a pending link gives it (codeReader.partitionParent).
	childrenRead, parentRead bool
	hasChildren, isPartition bool
	children                 []*codeRelation
	parent                   *codeRelation
	defaultPartition         *codeRelation
}

// exists says a statement can name r: the catalog holds it or a pending statement creates it,
// and no pending statement dropped it.
func (r *codeRelation) exists() bool { return !r.dropped && r.kind != "" }

// fresh makes r a relation of kind that a pending statement creates: the census reads nothing of
// it from the catalog, whose relation of that name a pending statement dropped, if there was one.
func (r *codeRelation) fresh(kind string) {
	*r = codeRelation{schema: r.schema, name: r.name, kind: kind, pending: true, triggersRead: true, keysRead: true,
		exprsRead: true, rulesRead: true, viewRead: true, childrenRead: true, parentRead: true, primaryKey: []string{}}
}

type codeTrigger struct {
	name, enabled string
	// events is the trigger's pg_trigger.tgtype: row (1), before (2), instead of (64), and the
	// events insert (4), delete (8), update (16) and truncate (32).
	events       int32
	columns      []string
	functionOID  uint32
	function     *codeFunction
	functionName []*pg_query.Node
	path         []string
}

// codeKey is a foreign key of from that references the relation that holds it: its columns, the
// columns it references (refColumns, nil where the census cannot tell them), the columns an on
// delete set null or set default sets (setColumns, nil for all of columns), and its actions.
type codeKey struct {
	from                     *codeRelation
	name, onDelete, onUpdate string
	columns                  []string
	refColumns               []string
	setColumns               []string
}

type codeOperator struct {
	schema, signature string
	functionOID       uint32
	function          *pg_query.ObjectWithArgs
	path              []string
	dropped           bool
}

type codeCast struct {
	source      string
	functionOID uint32
	function    *pg_query.ObjectWithArgs
	path        []string
	dropped     bool
}

type codeType struct {
	schema, display string
	oid, array      uint32
}

func newCodeReader(ctx context.Context, q Querier, schema *string) *codeReader {
	return &codeReader{ctx: ctx, q: q, schema: schema,
		functions: map[string][]*codeFunction{}, functionNames: map[string]bool{}, byOID: map[uint32]*codeFunction{}, kept: map[uint32]*codeFunction{},
		relations: map[string]*codeRelation{}, relationNames: map[string]bool{}, keptRelations: map[string][]*codeRelation{},
		operators: map[string][]*codeOperator{}, operatorNames: map[string]bool{},
		casts: map[string][]*codeCast{}, castTargets: map[string]bool{},
		types: map[string][]codeType{}, typeNames: map[string]bool{},
		domains: map[uint32]*codeDomain{}, domainNames: map[string]*codeDomain{}, typeDomains: map[uint32][]uint32{},
		typeDefs: map[string]*codeTypeDef{}, inputTypes: map[uint32]*codeInputType{},
		updatedExtensions: map[string]bool{}, installedExtensions: map[string]bool{}, deferred: map[string][]func() error{}, pathSchemas: map[string]*string{}, memo: newParseMemo()}
}

// loadTypes reads every type of the catalog named name, once.
func (c *codeReader) loadTypes(name string) error {
	if c.typeNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select n.nspname::text,t.typname::text,t.oid,t.typarray,format_type(t.oid,null) from pg_type t join pg_namespace n on n.oid=t.typnamespace where t.typname=$1 order by n.nspname`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t codeType
		if err := rows.Scan(&t.schema, nil, &t.oid, &t.array, &t.display); err != nil {
			return err
		}
		c.types[name] = append(c.types[name], t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.typeNames[name] = true
	return nil
}

func codeName(schema, name string) string { return schema + "\x00" + name }

func (c *codeReader) start() {
	c.prepared = map[string]*pg_query.Node{}
}

func (c *codeReader) searchPath() ([]string, error) {
	if !c.ready {
		if err := c.q.QueryRow(c.ctx, "select current_schemas(true)::text[], current_schema()").Scan(&c.path, &c.schema); err != nil {
			return nil, fmt.Errorf("read the code search_path: %w", err)
		}
		c.path = codePath(c.path)
		c.ready = true
	}
	return c.path, nil
}

// schemaOf is the current_schema() of a body whose search path, as written, is path: the first
// schema of it the catalog holds, nil for none, read once for each path (pathSchemas). A pending
// statement changes no schema the census reads.
func (c *codeReader) schemaOf(path []string) (*string, error) {
	key := strings.Join(path, "\x00")
	if schema, read := c.pathSchemas[key]; read {
		return schema, nil
	}
	var schema *string
	if err := c.q.QueryRow(c.ctx, `select (select n.nspname::text from unnest($1::text[]) with ordinality p(name,ord) join pg_namespace n on n.nspname=p.name order by p.ord limit 1)`, path).Scan(&schema); err != nil {
		return nil, err
	}
	c.pathSchemas[key] = schema
	return schema, nil
}

func codePath(path []string) []string {
	var out []string
	for _, schema := range path {
		if schema == "$user" || schema == "pg_temp" || strings.HasPrefix(schema, "pg_temp_") || schema == "" {
			continue
		}
		if !slices.Contains(out, schema) {
			out = append(out, schema)
		}
	}
	if !slices.Contains(out, "pg_catalog") {
		out = append([]string{"pg_catalog"}, out...)
	}
	return out
}

func splitCodePath(value string) []string {
	var out []string
	for value != "" {
		value = strings.TrimSpace(value)
		var part strings.Builder
		quoted := strings.HasPrefix(value, `"`)
		if quoted {
			value = value[1:]
			for len(value) > 0 {
				ch := value[0]
				value = value[1:]
				if ch == '"' {
					if strings.HasPrefix(value, `"`) {
						part.WriteByte('"')
						value = value[1:]
						continue
					}
					break
				}
				part.WriteByte(ch)
			}
			_, value, _ = strings.Cut(value, ",")
		} else {
			var p string
			p, value, _ = strings.Cut(value, ",")
			part.WriteString(strings.ToLower(strings.TrimSpace(p)))
		}
		out = append(out, part.String())
	}
	return out
}

func creationSchema(path []string) string {
	for _, schema := range path {
		if schema != "pg_catalog" && schema != "pg_temp" {
			return schema
		}
	}
	return "public"
}

func nameParts(parts []*pg_query.Node) (schema, name string) {
	ss := names(parts)
	if len(ss) > 0 {
		name = ss[len(ss)-1]
	}
	if len(ss) > 1 {
		schema = ss[len(ss)-2]
	}
	return
}

// Every catalog function is identified by oid, including when a trigger, operator or cast loads
// it before a call does. Loading its former name never resurrects a dropped or renamed function.
// A function in c also carries its library and symbol, every function with oid 16384 or above
// the extension it belongs to (codeFunction.extension), and an aggregate what pg_aggregate names
// for it (catalogAggregate). Each subquery runs within the one query, for those rows alone.
const codeFunctionColumns = `p.oid, n.nspname::text, p.proname::text, l.lanname::text,
	p.provolatile::text, p.prokind::text, p.proargtypes::oid[],
	array(select format_type(a, null) from unnest(p.proargtypes) a), p.pronargdefaults::int,
	p.provariadic <> 0, coalesce(p.proconfig, '{}'), p.proisstrict,
	case when l.lanname = 'c' then coalesce(p.probin, '') else '' end, case when l.lanname = 'c' then p.prosrc else '' end,
	case when p.oid >= 16384 then coalesce((select fe.extname::text from pg_depend fd join pg_extension fe on fe.oid = fd.refobjid
		where fd.classid = 'pg_proc'::regclass and fd.objid = p.oid and fd.refclassid = 'pg_extension'::regclass and fd.deptype = 'e'), '') else '' end,
	case when p.prokind = 'a' then (select array[fa.aggtransfn::oid, fa.aggfinalfn::oid, fa.aggcombinefn::oid, fa.aggserialfn::oid,
			fa.aggdeserialfn::oid, fa.aggmtransfn::oid, fa.aggminvtransfn::oid, fa.aggmfinalfn::oid, coalesce(fo.oprcode::oid, 0::oid),
			case when fa.agginitval is null then 0::oid else fa.aggtranstype end, case when fa.aggminitval is null then 0::oid else fa.aggmtranstype end]
		from pg_aggregate fa left join pg_operator fo on fo.oid = fa.aggsortop where fa.aggfnoid = p.oid) end`
const codeFunctionFrom = ` from pg_proc p join pg_namespace n on n.oid=p.pronamespace join pg_language l on l.oid=p.prolang `

// codeFunctionOf joins, for codeFunctionColumns, the function whose oid the query's expression
// oid gives.
func codeFunctionOf(oid string) string {
	return ` join pg_proc p on p.oid=` + oid + ` join pg_namespace n on n.oid=p.pronamespace join pg_language l on l.oid=p.prolang `
}

// scanCodeFunction scans a row of codeFunctionColumns, then the row's further columns into extra.
func scanCodeFunction(row pgx.Row, extra ...any) (*codeFunction, error) {
	f := &codeFunction{}
	var args, aggregate []uint32
	var config []string
	err := row.Scan(append([]any{&f.oid, &f.schema, &f.name, &f.language, &f.volatility, &f.kind, &args, &f.argNames, &f.defaults, &f.variadic, &config, &f.strict,
		&f.library, &f.symbol, &f.extension, &aggregate}, extra...)...)
	for _, oid := range args {
		f.args = append(f.args, oidKey(oid))
	}
	for _, setting := range config {
		if path, ok := strings.CutPrefix(setting, "search_path="); ok {
			f.schemaPath = splitCodePath(path)
			f.path = codePath(f.schemaPath)
		}
	}
	if f.kind == "a" {
		f.aggregate = catalogAggregate(aggregate)
	}
	return f, err
}

func (c *codeReader) adopt(f *codeFunction) *codeFunction {
	if old := c.byOID[f.oid]; old != nil {
		return old
	}
	c.byOID[f.oid] = f
	key := codeName(f.schema, f.name)
	c.functions[key] = append(c.functions[key], f)
	return f
}

// keep holds f, a catalog function a query read beside an operator, a cast or a stored
// expression, for functionOID to adopt (kept), unless the census has adopted its oid already.
func (c *codeReader) keep(f *codeFunction) {
	if c.byOID[f.oid] == nil {
		c.kept[f.oid] = f
	}
}

// loadFunctions reads, once, the catalog's functions named name, and each function their
// aggregates call that the census has not read (keepCallbacks).
func (c *codeReader) loadFunctions(name string) error {
	if c.functionNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+codeFunctionFrom+"where p.proname=$1 order by n.nspname, p.oid", name)
	if err != nil {
		return fmt.Errorf("read functions named %s: %w", name, err)
	}
	defer rows.Close()
	var aggregates []*codeFunction
	for rows.Next() {
		f, err := scanCodeFunction(rows)
		if err != nil {
			return err
		}
		if f = c.adopt(f); f.aggregate != nil {
			aggregates = append(aggregates, f)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if err := c.keepCallbacks(aggregates); err != nil {
		return err
	}
	c.functionNames[name] = true
	return nil
}

// functionOID is the catalog's function oid as the census reads it now: the one it adopted, else
// the one a query kept for it, else the catalog's, read now; each is adopted, and the functions an
// aggregate among them calls are read with it, in one query (keepCallbacks).
func (c *codeReader) functionOID(oid uint32) (*codeFunction, error) {
	if f := c.byOID[oid]; f != nil {
		return f, nil
	}
	f := c.kept[oid]
	if f != nil {
		delete(c.kept, oid)
	} else {
		var err error
		if f, err = scanCodeFunction(c.q.QueryRow(c.ctx, "select "+codeFunctionColumns+codeFunctionFrom+"where p.oid=$1", oid)); err != nil {
			return nil, fmt.Errorf("read function oid %d: %w", oid, err)
		}
	}
	f = c.adopt(f)
	if f.aggregate != nil {
		if err := c.keepCallbacks([]*codeFunction{f}); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// functionOf is fn, or, where fn is nil, the catalog's function oid as functionOID reads it; nil
// where both are none.
func (c *codeReader) functionOf(fn *codeFunction, oid uint32) (*codeFunction, error) {
	if fn != nil || oid == 0 {
		return fn, nil
	}
	return c.functionOID(oid)
}

func (c *codeReader) candidates(parts []*pg_query.Node, count int, procedure bool, path []string) ([]*codeFunction, error) {
	schema, name := nameParts(parts)
	if err := c.loadFunctions(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	var found []*codeFunction
	seen := map[string]bool{}
	for _, schema := range path {
		for _, f := range c.functions[codeName(schema, name)] {
			if f.dropped || (f.kind == "p") != procedure || !f.fits(count) || seen[f.signature()] {
				continue
			}
			found = append(found, f)
			seen[f.signature()] = true
		}
	}
	return found, nil
}

// oidKey is how typeOf keys the catalog's type oid, as a function's argument types are keyed.
func oidKey(oid uint32) string { return "#" + strconv.FormatUint(uint64(oid), 10) }

func (c *codeReader) typeOf(n *pg_query.TypeName, path []string) (key, display string, err error) {
	schema, name := nameParts(n.GetNames())
	if name == "" {
		return "", "", nil
	}
	if err := c.loadTypes(name); err != nil {
		return "", "", err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		for _, t := range c.types[name] {
			if t.schema == schema {
				oid := t.oid
				display = t.display
				if len(n.GetArrayBounds()) > 0 {
					oid = t.array
					display += "[]"
				}
				return oidKey(oid), display, nil
			}
		}
	}
	if schema == "" {
		schema = creationSchema(path)
	}
	display = RelationName(schema, name)
	if len(n.GetArrayBounds()) > 0 {
		display += "[]"
	}
	return display, display, nil
}

func (c *codeReader) objectFunctions(o *pg_query.ObjectWithArgs, path []string) ([]*codeFunction, error) {
	schema, name := nameParts(o.GetObjname())
	if err := c.loadFunctions(name); err != nil {
		return nil, err
	}
	var signature []string
	for _, arg := range o.GetObjargs() {
		key, _, err := c.typeOf(arg.GetTypeName(), path)
		if err != nil {
			return nil, err
		}
		signature = append(signature, key)
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		var found []*codeFunction
		for _, f := range c.functions[codeName(schema, name)] {
			if !f.dropped && (o.GetArgsUnspecified() || slices.Equal(signature, f.args)) {
				found = append(found, f)
			}
		}
		if len(found) > 0 {
			return found, nil
		}
	}
	return nil, nil
}

// objectFunction is the function of an operator or a cast: the catalog's of oid, where it is the
// catalog's operator or cast, or else the one function o, a pending definition's, names under
// path; nil where o names none, or more than one.
func (c *codeReader) objectFunction(oid uint32, o *pg_query.ObjectWithArgs, path []string) (*codeFunction, error) {
	if oid != 0 {
		return c.functionOID(oid)
	}
	found, err := c.objectFunctions(o, path)
	if err != nil || len(found) != 1 {
		return nil, err
	}
	return found[0], nil
}

// createFunction reads a pending create function into the model, and answers the statements of
// its string body in sql, which Postgres parses and analyzes as it stores the function
// (functionLiterals), and which the function keeps for its calls (parsedBody): nil for a body in
// another language, an SQL-standard body and a body that does not parse.
func (c *codeReader) createFunction(n *pg_query.CreateFunctionStmt, text string, path []string) ([]statement, error) {
	schema, name := nameParts(n.GetFuncname())
	if schema == "" {
		schema = creationSchema(path)
	}
	if err := c.loadFunctions(name); err != nil {
		return nil, err
	}
	f := &codeFunction{schema: schema, name: name, language: "sql", volatility: "v", kind: "f", node: n, definition: text, boundPath: slices.Clone(path)}
	if n.GetIsProcedure() {
		f.kind = "p"
	}
	for _, param := range n.GetParameters() {
		p := param.GetFunctionParameter()
		if p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_OUT || p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_TABLE {
			continue
		}
		key, display, err := c.typeOf(p.GetArgType(), path)
		if err != nil {
			return nil, err
		}
		f.args = append(f.args, key)
		f.argNames = append(f.argNames, display)
		if p.GetDefexpr() != nil {
			f.defaults++
		}
		if p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC {
			f.variadic = true
		}
	}
	for _, option := range n.GetOptions() {
		d := option.GetDefElem()
		switch d.GetDefname() {
		case "language":
			f.language = strings.ToLower(d.GetArg().GetString_().GetSval())
		case "volatility":
			f.volatility = string(d.GetArg().GetString_().GetSval()[0])
		case "strict":
			f.strict = d.GetArg().GetBoolean().GetBoolval()
		case "set":
			if set := d.GetArg().GetVariableSetStmt(); set != nil && set.GetName() == "search_path" {
				f.schemaPath = codeSetPath(set, path)
				if f.schemaPath != nil {
					f.path = codePath(f.schemaPath)
				}
			}
		}
	}
	var body []statement
	if f.language == "sql" && n.GetSqlBody() == nil {
		var err error
		body, err = statementsOfText(functionBody(n))
		f.parsedBody = &parsed[[]statement]{body, err}
	}
	c.define(f, c.replaceable(f))
	return body, nil
}

// replaceable is the function a pending create or replace of f replaces: the one the census has
// not dropped of f's schema, name and argument types; nil where there is none.
func (c *codeReader) replaceable(f *codeFunction) *codeFunction {
	for _, old := range c.functions[codeName(f.schema, f.name)] {
		if !old.dropped && slices.Equal(old.args, f.args) {
			return old
		}
	}
	return nil
}

// define stores f, a pending create function or create aggregate, and answers the function it
// stored: over old (replaceable), where f replaces one, keeping old's oid and the extension it
// is a member of, as Postgres's ProcedureCreate keeps both through create or replace, and
// otherwise as a function of its own.
func (c *codeReader) define(f, old *codeFunction) *codeFunction {
	if old == nil {
		key := codeName(f.schema, f.name)
		c.functions[key] = append(c.functions[key], f)
		return f
	}
	oid, extension := old.oid, old.extension
	*old = *f
	old.oid, old.extension = oid, extension
	old.changed = true
	old.replaced = true
	return old
}

// functionBody is the string body a create function's as option gives (its first part, the one
// of a body in sql or PL/pgSQL), "" where it gives none.
func functionBody(n *pg_query.CreateFunctionStmt) string {
	var body string
	for _, option := range n.GetOptions() {
		d := option.GetDefElem()
		if d.GetDefname() == "as" {
			if parts := d.GetArg().GetList().GetItems(); len(parts) > 0 {
				body = parts[0].GetString_().GetSval()
			}
		}
	}
	return body
}

func codeSetPath(set *pg_query.VariableSetStmt, current []string) []string {
	switch set.GetKind() {
	case pg_query.VariableSetKind_VAR_SET_CURRENT:
		return slices.Clone(current)
	case pg_query.VariableSetKind_VAR_SET_DEFAULT, pg_query.VariableSetKind_VAR_RESET, pg_query.VariableSetKind_VAR_RESET_ALL:
		return nil
	}
	var path []string
	for _, arg := range set.GetArgs() {
		path = append(path, arg.GetAConst().GetSval().GetSval())
	}
	return path
}

func (c *codeReader) alterFunction(n *pg_query.AlterFunctionStmt, path []string) error {
	found, err := c.objectFunctions(n.GetFunc(), path)
	if err != nil {
		return err
	}
	for _, f := range found {
		f.changed = true
		for _, action := range n.GetActions() {
			d := action.GetDefElem()
			switch d.GetDefname() {
			case "volatility":
				f.volatility = string(d.GetArg().GetString_().GetSval()[0])
			case "strict":
				f.strict = d.GetArg().GetBoolean().GetBoolval()
			case "set":
				s := d.GetArg().GetVariableSetStmt()
				if s.GetName() == "search_path" || s.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL {
					f.schemaPath = codeSetPath(s, path)
					f.path = nil
					if f.schemaPath != nil {
						f.path = codePath(f.schemaPath)
					}
				}
			}
		}
	}
	return nil
}

// changeMembership reads a pending alter extension … add or drop of a function, a procedure, a
// routine or an aggregate: from it on, the function belongs to the extension n names (add), or to
// none (drop), whose update script can replace it (codeFunction.extension). The census reads no
// extension of a built-in, nor any update script, so it reads the function as one a pending
// statement changed (nativeReason).
func (c *codeReader) changeMembership(n *pg_query.AlterExtensionContentsStmt, path []string) error {
	found, err := c.objectFunctions(n.GetObject().GetObjectWithArgs(), path)
	for _, f := range found {
		f.changed = true
		f.extension = ""
		if n.GetAction() > 0 {
			f.extension = n.GetExtname()
		}
	}
	return err
}

func (c *codeReader) moveFunction(o *pg_query.ObjectWithArgs, newSchema, newName string, path []string) error {
	found, err := c.objectFunctions(o, path)
	if err != nil {
		return err
	}
	for _, f := range found {
		schema, name := newSchema, newName
		if schema == "" {
			schema = f.schema
		}
		if name == "" {
			name = f.name
		}
		if err := c.loadFunctions(name); err != nil {
			return err
		}
		old := codeName(f.schema, f.name)
		c.functions[old] = slices.DeleteFunc(c.functions[old], func(v *codeFunction) bool { return v == f })
		f.schema, f.name = schema, name
		f.changed = true
		f.replaced = true
		c.functions[codeName(schema, name)] = append(c.functions[codeName(schema, name)], f)
	}
	return nil
}

// loadRelations reads, once, the catalog's relations named name: those a query read ahead of it
// kept (keptRelations), or else read now (readRelations); then it applies the pending changes of
// that name it deferred (onRelation).
func (c *codeReader) loadRelations(name string) error {
	if c.relationNames[name] {
		return nil
	}
	read, kept := c.keptRelations[name]
	if kept {
		delete(c.keptRelations, name)
	} else {
		byName, err := c.readRelations([]string{name})
		if err != nil {
			return err
		}
		read = byName[name]
	}
	for _, r := range read {
		key := codeName(r.schema, r.name)
		if c.relations[key] == nil {
			c.relations[key] = r
		}
	}
	c.relationNames[name] = true
	changes := c.deferred[name]
	delete(c.deferred, name)
	for _, change := range changes {
		if err := change(); err != nil {
			return err
		}
	}
	return nil
}

// readRelations reads the catalog's relations of each of names, by name, each name's in the order
// of their schemas.
func (c *codeReader) readRelations(names []string) (map[string][]*codeRelation, error) {
	rows, err := c.q.Query(c.ctx, `select c.oid,n.nspname::text,c.relname::text,c.relkind::text,pg_table_is_visible(c.oid),c.reltype,c.relhassubclass,c.relispartition from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relname=any($1) order by n.nspname`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	read := map[string][]*codeRelation{}
	for rows.Next() {
		r := &codeRelation{}
		if err := rows.Scan(&r.oid, &r.schema, &r.name, &r.kind, &r.visible, &r.rowType, &r.hasChildren, &r.isPartition); err != nil {
			return nil, err
		}
		read[r.name] = append(read[r.name], r)
	}
	return read, rows.Err()
}

// readAhead reads the catalog's relations of each of names the census has not read, in one query,
// for loadRelations to take in place of its own (keptRelations).
func (c *codeReader) readAhead(names []string) error {
	var unread []string
	for _, name := range names {
		if _, kept := c.keptRelations[name]; !c.relationNames[name] && !kept && !slices.Contains(unread, name) {
			unread = append(unread, name)
		}
	}
	if len(unread) == 0 {
		return nil
	}
	read, err := c.readRelations(unread)
	if err != nil {
		return err
	}
	for _, name := range unread {
		c.keptRelations[name] = read[name]
	}
	return nil
}

// pathOr is path, or the census's search path where path is nil.
func (c *codeReader) pathOr(path []string) ([]string, error) {
	if path != nil {
		return path, nil
	}
	return c.searchPath()
}

// onRelation applies change, a pending statement's change of the relation schema.name names
// under path (nil for the census's), to the model: at once where the census has read that name,
// and otherwise when it first reads it (loadRelations), before anything else of that name. Every
// read of a relation reads its name first, so the change keeps its place in statement order, and
// a statement that only changes a relation no later statement writes reads no catalog.
func (c *codeReader) onRelation(schema, name string, path []string, change func(r *codeRelation, path []string) error) error {
	apply := func() error {
		at, err := c.pathOr(path)
		if err != nil {
			return err
		}
		r, err := c.relation(schema, name, at)
		if err != nil {
			return err
		}
		return change(r, at)
	}
	if c.relationNames[name] {
		return apply()
	}
	c.deferred[name] = append(c.deferred[name], apply)
	return nil
}

// onLink applies change, a pending statement's change of the link between the relations parent
// and child name under path (nil for the census's), as onRelation applies a change of one
// relation: at once where the census has read either name, and otherwise when it first reads
// parent's name, whose pending changes run in statement order, or child's, which reads parent's
// first. So the change resolves both names as the statement does, before any later statement
// renames or drops either, and a statement that only links relations no later statement writes
// reads no catalog.
func (c *codeReader) onLink(parent, child *pg_query.RangeVar, path []string, change func(parent, child *codeRelation) error) error {
	apply := func() error {
		at, err := c.pathOr(path)
		if err != nil {
			return err
		}
		p, err := c.relation(parent.GetSchemaname(), parent.GetRelname(), at)
		if err != nil {
			return err
		}
		r, err := c.relation(child.GetSchemaname(), child.GetRelname(), at)
		if err != nil {
			return err
		}
		return change(p, r)
	}
	if c.relationNames[parent.GetRelname()] || c.relationNames[child.GetRelname()] {
		return apply()
	}
	c.deferred[parent.GetRelname()] = append(c.deferred[parent.GetRelname()], apply)
	if child.GetRelname() != parent.GetRelname() {
		c.deferred[child.GetRelname()] = append(c.deferred[child.GetRelname()], func() error { return c.loadRelations(parent.GetRelname()) })
	}
	return nil
}

func (c *codeReader) relation(schema, name string, path []string) (*codeRelation, error) {
	if err := c.loadRelations(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		if r := c.relations[codeName(schema, name)]; r != nil && !r.dropped {
			return r, nil
		}
	}
	if schema == "" {
		schema = creationSchema(path)
	}
	key := codeName(schema, name)
	if r := c.relations[key]; r != nil {
		return r, nil
	}
	r := &codeRelation{schema: schema, name: name, pending: true}
	c.relations[key] = r
	return r, nil
}

func (c *codeReader) relationName(r *codeRelation) string {
	if r.oid != 0 && r.visible || r.pending && c.schema != nil && r.schema == *c.schema {
		return RelationName("", r.name)
	}
	return RelationName(r.schema, r.name)
}

func (c *codeReader) resolveName(schema, name string, path []string) (string, error) {
	r, err := c.relation(schema, name, path)
	if err != nil {
		return "", err
	}
	return c.relationName(r), nil
}

func (c *codeReader) triggers(r *codeRelation) error {
	if r.triggersRead || r.oid == 0 || r.dropped {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select t.tgname::text,t.tgenabled::text,t.tgtype::int,t.tgfoid,
		array(select a.attname::text from unnest(t.tgattr) k join pg_attribute a on a.attrelid=t.tgrelid and a.attnum=k)
		from pg_trigger t where t.tgrelid=$1 and not t.tgisinternal order by t.tgname`, r.oid)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		t := &codeTrigger{}
		if err := rows.Scan(&t.name, &t.enabled, &t.events, &t.functionOID, &t.columns); err != nil {
			return err
		}
		r.triggers = append(r.triggers, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	r.triggersRead = true
	return nil
}

// A trigger keeps its function identity across renames and replacements, as tgfoid does.
func (c *codeReader) triggerFunction(t *codeTrigger) (*codeFunction, error) {
	if t.function != nil {
		return t.function, nil
	}
	if t.functionOID != 0 {
		return c.functionOID(t.functionOID)
	}
	found, err := c.candidates(t.functionName, 0, false, t.path)
	if err != nil {
		return nil, err
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return nil, nil
}

// incomingKeys reads the catalog's foreign keys that reference r, once, each with the relation
// that holds it as the census reads that relation now (found by its oid, so a pending rename keeps
// it, and a relation a pending statement dropped and made again holds none of them). The
// relations of the names the census has not loaded are read in one query, which loadRelations
// then takes in place of its own.
func (c *codeReader) incomingKeys(r *codeRelation) error {
	if r.keysRead || r.oid == 0 || r.dropped {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select f.oid,f.relname::text,k.conname::text,k.confdeltype::text,k.confupdtype::text,
		array(select a.attname::text from unnest(k.conkey) z join pg_attribute a on a.attrelid=f.oid and a.attnum=z),
		array(select a.attname::text from unnest(k.confkey) z join pg_attribute a on a.attrelid=k.confrelid and a.attnum=z),
		array(select a.attname::text from unnest(coalesce(k.confdelsetcols,'{}')) z join pg_attribute a on a.attrelid=f.oid and a.attnum=z)
		from pg_constraint k join pg_class f on f.oid=k.conrelid
		where k.confrelid=$1 and k.contype='f' order by k.conname,f.oid`, r.oid)
	if err != nil {
		return err
	}
	type catalogKey struct {
		oid  uint32
		name string
		key  codeKey
	}
	var keys []catalogKey
	for rows.Next() {
		var k catalogKey
		if err := rows.Scan(&k.oid, &k.name, &k.key.name, &k.key.onDelete, &k.key.onUpdate, &k.key.columns, &k.key.refColumns, &k.key.setColumns); err != nil {
			rows.Close()
			return err
		}
		if len(k.key.setColumns) == 0 {
			k.key.setColumns = nil
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	r.keysRead = true
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.name
	}
	if err := c.readAhead(names); err != nil {
		return err
	}
	for _, k := range keys {
		if err := c.loadRelations(k.name); err != nil {
			return err
		}
		if from := c.relationOID(k.oid); from != nil {
			k.key.from = from
			r.keys = append(r.keys, k.key)
		}
	}
	return nil
}

// loadChildren reads the catalog's children of r, once: each relation pg_inherits records as an
// inheritance child or a partition of r, in the order of their names, as the census reads each
// now (found by its oid, as incomingKeys finds a key's relation, so a pending rename keeps it, and
// one a pending statement dropped is none). A child of a partitioned r is a partition, whose
// partitioned table is r (parent), unless the census has read another for it already.
func (c *codeReader) loadChildren(r *codeRelation) error {
	if r.childrenRead || r.oid == 0 || !r.hasChildren || r.dropped {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select c.oid, c.relname::text, coalesce(p.partdefid = c.oid, false)
		from pg_inherits i join pg_class c on c.oid = i.inhrelid
		left join pg_partitioned_table p on p.partrelid = i.inhparent
		where i.inhparent = $1 order by c.relname, c.oid`, r.oid)
	if err != nil {
		return fmt.Errorf("read the children of %s: %w", r.name, err)
	}
	type catalogChild struct {
		oid       uint32
		name      string
		isDefault bool
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogChild, error) {
		var child catalogChild
		return child, row.Scan(&child.oid, &child.name, &child.isDefault)
	})
	if err != nil {
		return fmt.Errorf("read the children of %s: %w", r.name, err)
	}
	r.childrenRead = true
	names := make([]string, len(children))
	for i, child := range children {
		names[i] = child.name
	}
	if err := c.readAhead(names); err != nil {
		return err
	}
	for _, k := range children {
		if err := c.loadRelations(k.name); err != nil {
			return err
		}
		child := c.relationOID(k.oid)
		if child == nil || slices.Contains(r.children, child) {
			continue
		}
		r.children = append(r.children, child)
		if r.kind == "p" && !child.parentRead {
			child.parent, child.parentRead = r, true
		}
		if k.isDefault {
			r.defaultPartition = child
		}
	}
	return nil
}

// partitionParent is the partitioned table r is a partition of, as the census reads it now, nil
// for none: the one a pending link gives it, or else the catalog's, read once by its oid where the
// catalog marks r a partition (isPartition).
func (c *codeReader) partitionParent(r *codeRelation) (*codeRelation, error) {
	if r.parentRead {
		return r.parent, nil
	}
	r.parentRead = true
	if r.oid == 0 || !r.isPartition || r.dropped {
		return nil, nil
	}
	var oid uint32
	var name string
	err := c.q.QueryRow(c.ctx, `select p.oid, p.relname::text from pg_inherits i join pg_class p on p.oid = i.inhparent where i.inhrelid = $1`, r.oid).Scan(&oid, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the partitioned table of %s: %w", r.name, err)
	}
	if err := c.loadRelations(name); err != nil {
		return nil, err
	}
	r.parent = c.relationOID(oid)
	return r.parent, nil
}

// partitionAncestors are the partitioned tables r is a partition of, nearest first, as
// partitionParent reads each: Postgres clones each row trigger of a partitioned table onto every
// partition below it, and onto each it later creates or attaches. A cycle, which only pending
// links Postgres refuses can make, ends the list.
func (c *codeReader) partitionAncestors(r *codeRelation) ([]*codeRelation, error) {
	var ancestors []*codeRelation
	for at := r; ; {
		parent, err := c.partitionParent(at)
		if err != nil || parent == nil || parent.dropped || parent == r || slices.Contains(ancestors, parent) {
			return ancestors, err
		}
		ancestors = append(ancestors, parent)
		at = parent
	}
}

// relationOID is the relation the catalog holds as oid, as the census reads it now, nil where a
// pending statement dropped it or the census has not loaded its name.
func (c *codeReader) relationOID(oid uint32) *codeRelation {
	for _, r := range c.relations {
		if r.oid == oid && !r.dropped {
			return r
		}
	}
	return nil
}

// addKeys adds the foreign keys n holds, a create table or an added column or constraint of an
// alter table of from, to the incoming keys of the table each references: with its columns (a
// column constraint's is its column), the columns it references (none written: that table's
// primary key as the census reads it now), the columns its on delete set null or set default
// sets, and its actions. A key the statement leaves unnamed is named as Postgres names it.
func (c *codeReader) addKeys(n *pg_query.Node, from *codeRelation, path []string) error {
	var add func(n *pg_query.Node, column string) error
	add = func(n *pg_query.Node, column string) error {
		switch node := n.GetNode().(type) {
		case *pg_query.Node_CreateStmt:
			for _, element := range node.CreateStmt.GetTableElts() {
				if err := add(element, ""); err != nil {
					return err
				}
			}
		case *pg_query.Node_ColumnDef:
			for _, constraint := range node.ColumnDef.GetConstraints() {
				if err := add(constraint, node.ColumnDef.GetColname()); err != nil {
					return err
				}
			}
		case *pg_query.Node_Constraint:
			k := node.Constraint
			if k.GetContype() != pg_query.ConstrType_CONSTR_FOREIGN || k.GetPktable() == nil {
				return nil
			}
			to, err := c.relation(k.GetPktable().GetSchemaname(), k.GetPktable().GetRelname(), path)
			if err != nil {
				return err
			}
			if err := c.incomingKeys(to); err != nil {
				return err
			}
			key := codeKey{from: from, name: k.GetConname(), onDelete: k.GetFkDelAction(), onUpdate: k.GetFkUpdAction(),
				columns: names(k.GetFkAttrs()), refColumns: names(k.GetPkAttrs()), setColumns: names(k.GetFkDelSetCols())}
			if len(key.columns) == 0 && column != "" {
				key.columns = []string{column}
			}
			if len(key.refColumns) == 0 {
				if err := c.expressions(to); err != nil {
					return err
				}
				key.refColumns = slices.Clone(to.primaryKey)
			}
			if len(key.setColumns) == 0 {
				key.setColumns = nil
			}
			if key.name == "" {
				key.name = from.name + "_" + strings.Join(key.columns, "_") + "_fkey"
			}
			to.keys = append(to.keys, key)
		}
		return nil
	}
	return add(n, "")
}

// loadOperators reads, once, the catalog's operators named name, each with its function, which
// it keeps for functionOID.
func (c *codeReader) loadOperators(name string) error {
	if c.operatorNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+`, o_n.nspname::text,o.oprname::text,'#'||o.oprleft::text||',#'||o.oprright::text
		from pg_operator o join pg_namespace o_n on o_n.oid=o.oprnamespace`+codeFunctionOf("o.oprcode")+`where o.oprname=$1 and o.oprcode<>0 order by o_n.nspname,o.oid`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		o := &codeOperator{}
		fn, err := scanCodeFunction(rows, &o.schema, nil, &o.signature)
		if err != nil {
			return err
		}
		o.functionOID = fn.oid
		c.keep(fn)
		c.operators[name] = append(c.operators[name], o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.operatorNames[name] = true
	return nil
}

func (c *codeReader) operator(n *pg_query.DefineStmt, path []string) error {
	schema, name := nameParts(n.GetDefnames())
	if schema == "" {
		schema = creationSchema(path)
	}
	if err := c.loadOperators(name); err != nil {
		return err
	}
	var fn []*pg_query.Node
	var arguments [2]*pg_query.Node
	signature := []string{"#0", "#0"}
	for _, d := range n.GetDefinition() {
		d := d.GetDefElem()
		switch d.GetDefname() {
		case "function", "procedure":
			fn = d.GetArg().GetTypeName().GetNames()
		case "leftarg", "rightarg":
			key, _, err := c.typeOf(d.GetArg().GetTypeName(), path)
			if err != nil {
				return err
			}
			position := 0
			if d.GetDefname() == "rightarg" {
				position = 1
			}
			signature[position] = key
			arguments[position] = d.GetArg()
		}
	}
	var args []*pg_query.Node
	for _, arg := range arguments {
		if arg != nil {
			args = append(args, arg)
		}
	}
	sig := strings.Join(signature, ",")
	for _, old := range c.operators[name] {
		if old.schema == schema && old.signature == sig {
			old.dropped = true
		}
	}
	c.operators[name] = append(c.operators[name], &codeOperator{schema: schema, signature: sig, function: &pg_query.ObjectWithArgs{Objname: fn, Objargs: args}, path: slices.Clone(path)})
	return nil
}

// operatorOf is the operator named name of signature that the census has not dropped, in the
// first schema of path that holds one; nil where none does. Each schema holds at most one such
// operator: the catalog's are unique by schema, name and signature, and operator drops the one a
// pending create operator replaces.
func (c *codeReader) operatorOf(name, signature string, path []string) *codeOperator {
	for _, schema := range path {
		for _, op := range c.operators[name] {
			if !op.dropped && op.schema == schema && op.signature == signature {
				return op
			}
		}
	}
	return nil
}

// loadCasts reads, once, the catalog's casts to target, each with its function, which it keeps
// for functionOID.
func (c *codeReader) loadCasts(target string) error {
	if c.castTargets[target] {
		return nil
	}
	c.castTargets[target] = true
	if !strings.HasPrefix(target, "#") {
		return nil
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+", c.castsource from pg_cast c"+codeFunctionOf("c.castfunc")+"where c.casttarget=$1::oid and c.castfunc<>0 order by c.oid", strings.TrimPrefix(target, "#"))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		cast := &codeCast{}
		var source uint32
		fn, err := scanCodeFunction(rows, &source)
		if err != nil {
			return err
		}
		cast.functionOID = fn.oid
		c.keep(fn)
		cast.source = oidKey(source)
		c.casts[target] = append(c.casts[target], cast)
	}
	return rows.Err()
}

// updatedFunction says why the census does not trust fn after a pending alter extension … update
// of the extension fn belongs to, whose update script can replace fn's definition; "" where no
// such update is pending. A call reads it before any body (codeFollower.function), and an untyped
// literal before the native rule of a candidate input function (codeFollower.literal).
func (c *codeReader) updatedFunction(fn *codeFunction) string {
	if !c.updatedExtensions[fn.extension] {
		return ""
	}
	return "the function belongs to the extension " + fn.extension + ", which a pending alter extension update changes, whose update script can replace the function's definition"
}

// nativeReason says why the census does not know the effect of the native function f, or "" where
// f writes no table. Volatility admits only initdb's unchanged stable or immutable functions: an
// extension or a pending definition can declare any C function stable, so volatility alone is no
// argument about its effects.
// An entry of volatileNativeEffects describes the built-in of its name: it admits a function only
// where that function is the built-in (an oid below 16384) and no pending create or replace,
// rename or set schema gave it another implementation or name (replaced), since create or
// replace keeps the oid and can name another C symbol or language. An alter of the built-in's
// volatility or settings keeps the entry, as the implementation it describes is unchanged.
// Any other function writes no table only where the catalog's implementation is one of pgvector's
// pure computations: its library is vectorLibrary and its symbol one of vectorSymbols, whatever its
// name, its volatility, and the extension that holds it, if one does, and that extension's version.
// A pending statement that changed it (changed) takes that away.
// Any other library or symbol is refused.
func (c *codeReader) nativeReason(f *codeFunction) string {
	if f.builtin() {
		if !f.changed && (f.volatility == "i" || f.volatility == "s") {
			return ""
		}
		key := f.name
		if f.schema != "pg_catalog" {
			key = f.schema + "." + f.name
		}
		if _, ok := volatileNativeEffects[key]; ok && !f.replaced {
			return ""
		}
	} else if !f.changed && f.library == vectorLibrary && vectorSymbols[f.symbol] {
		return ""
	}
	return f.name + " is a native function whose effect the census does not know"
}

// Each entry describes the effect of the built-in of that name, not an exemption for bodies.
var volatileNativeEffects = map[string]string{
	"clock_timestamp":                  "Reads the wall clock; writes no table.",
	"gen_random_uuid":                  "Generates a random UUID; writes no table.",
	"pg_current_xact_id":               "Assigns and returns this transaction's ID; writes no table.",
	"pg_notify":                        "Sends a notification at commit; writes no table.",
	"nextval":                          "Advances a sequence and returns its next value; writes no table.",
	"setval":                           "Sets a sequence's value; writes no table.",
	"set_config":                       "Changes a session or transaction setting; writes no table.",
	"pg_advisory_xact_lock":            "Takes a transaction-scoped advisory lock; writes no table.",
	"pg_advisory_xact_lock_shared":     "Takes a shared transaction-scoped advisory lock; writes no table.",
	"pg_try_advisory_xact_lock":        "Attempts a transaction-scoped advisory lock without waiting; writes no table.",
	"pg_try_advisory_xact_lock_shared": "Attempts a shared transaction-scoped advisory lock without waiting; writes no table.",
	"gin_clean_pending_list":           "Moves a GIN index's pending entries into that index; writes no table row.",
}

// vectorLibrary is the library pgvector's functions name (pg_proc.probin): the module_pathname of
// its control file, which Postgres puts in place of MODULE_PATHNAME as it runs the install script.
const vectorLibrary = "$libdir/vector"

// vectorSymbols are the C functions of pgvector's library that compute a value from their
// arguments and write no table (nativeReason): the symbols of the immutable functions that its
// install script (sql/vector.sql) declares, the same 97 at 0.8.1, 0.8.5 and 0.8.7, each with its
// source file. A review of each implementation and of the helpers it calls found no table write:
// beside arithmetic and argument checks, they call only numeric_float4 and vector_out directly and
// read the type cache (get_typlenbyvalalign), and open no relation and call no SPI, executor or
// buffer function. The access method handlers and their support functions (hnswhandler,
// ivfflathandler and the *_support functions), which the script declares volatile, are not here,
// and neither is a symbol of the library that no install script declares, such as
// sparsevec_vector_dims. A symbol joins the list only with a review of its own implementation.
var vectorSymbols = map[string]bool{
	// src/vector.c
	"vector_in": true, "vector_out": true, "vector_typmod_in": true, "vector_recv": true, "vector_send": true,
	"vector": true, "array_to_vector": true, "vector_to_float4": true, "halfvec_to_vector": true,
	"l2_distance": true, "vector_l2_squared_distance": true, "inner_product": true, "vector_negative_inner_product": true,
	"cosine_distance": true, "vector_spherical_distance": true, "l1_distance": true, "vector_dims": true,
	"vector_norm": true, "l2_normalize": true, "vector_add": true, "vector_sub": true, "vector_mul": true,
	"vector_concat": true, "binary_quantize": true, "subvector": true, "vector_lt": true, "vector_le": true,
	"vector_eq": true, "vector_ne": true, "vector_ge": true, "vector_gt": true, "vector_cmp": true,
	"vector_accum": true, "vector_combine": true, "vector_avg": true, "sparsevec_to_vector": true,
	// src/halfvec.c
	"halfvec_in": true, "halfvec_out": true, "halfvec_typmod_in": true, "halfvec_recv": true, "halfvec_send": true,
	"halfvec": true, "array_to_halfvec": true, "halfvec_to_float4": true, "vector_to_halfvec": true,
	"halfvec_l2_distance": true, "halfvec_l2_squared_distance": true, "halfvec_inner_product": true,
	"halfvec_negative_inner_product": true, "halfvec_cosine_distance": true, "halfvec_spherical_distance": true,
	"halfvec_l1_distance": true, "halfvec_vector_dims": true, "halfvec_l2_norm": true, "halfvec_l2_normalize": true,
	"halfvec_add": true, "halfvec_sub": true, "halfvec_mul": true, "halfvec_concat": true, "halfvec_binary_quantize": true,
	"halfvec_subvector": true, "halfvec_lt": true, "halfvec_le": true, "halfvec_eq": true, "halfvec_ne": true,
	"halfvec_ge": true, "halfvec_gt": true, "halfvec_cmp": true, "halfvec_accum": true, "halfvec_avg": true,
	"sparsevec_to_halfvec": true,
	// src/sparsevec.c
	"sparsevec_in": true, "sparsevec_out": true, "sparsevec_typmod_in": true, "sparsevec_recv": true,
	"sparsevec_send": true, "sparsevec": true, "vector_to_sparsevec": true, "halfvec_to_sparsevec": true,
	"array_to_sparsevec": true, "sparsevec_l2_distance": true, "sparsevec_l2_squared_distance": true,
	"sparsevec_inner_product": true, "sparsevec_negative_inner_product": true, "sparsevec_cosine_distance": true,
	"sparsevec_l1_distance": true, "sparsevec_l2_norm": true, "sparsevec_l2_normalize": true, "sparsevec_lt": true,
	"sparsevec_le": true, "sparsevec_eq": true, "sparsevec_ne": true, "sparsevec_ge": true, "sparsevec_gt": true,
	"sparsevec_cmp": true,
	// src/bitvec.c
	"hamming_distance": true, "jaccard_distance": true,
}
