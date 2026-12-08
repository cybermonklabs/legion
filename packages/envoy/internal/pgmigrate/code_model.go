package pgmigrate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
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
	relations     map[string]*codeRelation
	relationNames map[string]bool
	operators     map[string][]*codeOperator
	operatorNames map[string]bool
	casts         map[string][]*codeCast
	castTargets   map[string]bool
	types         map[string][]codeType
	typeNames     map[string]bool
	prepared      map[string]*pg_query.Node
	generation    uint64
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
	definition                               string
	node                                     *pg_query.CreateFunctionStmt
	bodyRead                                 bool
	bodyStatements                           []statement
	plpgsql                                  any
	bodyWhy                                  string
}

func (f *codeFunction) label() string {
	return namePart(f.name) + "(" + strings.Join(f.argNames, ", ") + ")"
}
func (f *codeFunction) native() bool      { return f.language == "internal" || f.language == "c" }
func (f *codeFunction) signature() string { return strings.Join(f.args, ",") }
func (f *codeFunction) fits(n int) bool {
	return n >= len(f.args)-f.defaults && (n <= len(f.args) || f.variadic)
}

// codeRelation also holds definitions the next reader stage can extend with stored expressions,
// views and rules. writeCode is the single place that gathers what a write runs.
type codeRelation struct {
	oid                       uint32
	schema, name, kind        string
	visible, pending, dropped bool
	triggersRead, keysRead    bool
	triggers                  []*codeTrigger
	keys                      []codeKey
}

type codeTrigger struct {
	name, enabled string
	events        int32
	columns       []string
	functionOID   uint32
	function      *codeFunction
	functionName  []*pg_query.Node
	path          []string
}

type codeKey struct {
	from                     *codeRelation
	name, onDelete, onUpdate string
	columns                  []string
}

type codeOperator struct {
	schema, name, signature string
	functionOID             uint32
	function                *pg_query.ObjectWithArgs
	path                    []string
	dropped                 bool
}

type codeCast struct {
	source, target string
	functionOID    uint32
	function       *pg_query.ObjectWithArgs
	path           []string
	dropped        bool
}

type codeType struct {
	schema, name, display string
	oid, array            uint32
}

func newCodeReader(ctx context.Context, q Querier, schema *string) *codeReader {
	return &codeReader{ctx: ctx, q: q, schema: schema,
		functions: map[string][]*codeFunction{}, functionNames: map[string]bool{}, byOID: map[uint32]*codeFunction{},
		relations: map[string]*codeRelation{}, relationNames: map[string]bool{},
		operators: map[string][]*codeOperator{}, operatorNames: map[string]bool{},
		casts: map[string][]*codeCast{}, castTargets: map[string]bool{},
		types: map[string][]codeType{}, typeNames: map[string]bool{}}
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
const codeFunctionColumns = `p.oid, n.nspname::text, p.proname::text, l.lanname::text,
	p.provolatile::text, p.prokind::text, p.proargtypes::oid[],
	array(select format_type(a, null) from unnest(p.proargtypes) a), p.pronargdefaults::int,
	p.provariadic <> 0, coalesce(p.proconfig, '{}')`
const codeFunctionFrom = ` from pg_proc p join pg_namespace n on n.oid=p.pronamespace join pg_language l on l.oid=p.prolang `

func scanCodeFunction(row pgx.Row) (*codeFunction, error) {
	f := &codeFunction{}
	var args []uint32
	var config []string
	err := row.Scan(&f.oid, &f.schema, &f.name, &f.language, &f.volatility, &f.kind, &args, &f.argNames, &f.defaults, &f.variadic, &config)
	for _, oid := range args {
		f.args = append(f.args, "#"+strconv.FormatUint(uint64(oid), 10))
	}
	for _, setting := range config {
		if path, ok := strings.CutPrefix(setting, "search_path="); ok {
			f.schemaPath = splitCodePath(path)
			f.path = codePath(f.schemaPath)
		}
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

func (c *codeReader) loadFunctions(name string) error {
	if c.functionNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+codeFunctionFrom+"where p.proname=$1 order by n.nspname, p.oid", name)
	if err != nil {
		return fmt.Errorf("read functions named %s: %w", name, err)
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanCodeFunction(rows)
		if err != nil {
			return err
		}
		c.adopt(f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.functionNames[name] = true
	return nil
}

func (c *codeReader) functionOID(oid uint32) (*codeFunction, error) {
	if f := c.byOID[oid]; f != nil {
		return f, nil
	}
	f, err := scanCodeFunction(c.q.QueryRow(c.ctx, "select "+codeFunctionColumns+codeFunctionFrom+"where p.oid=$1", oid))
	if err != nil {
		return nil, fmt.Errorf("read function oid %d: %w", oid, err)
	}
	return c.adopt(f), nil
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

func (c *codeReader) typeOf(n *pg_query.TypeName, path []string) (key, display string, err error) {
	schema, name := nameParts(n.GetNames())
	if name == "" {
		return "", "", nil
	}
	if !c.typeNames[name] {
		rows, e := c.q.Query(c.ctx, `select n.nspname::text,t.typname::text,t.oid,t.typarray,format_type(t.oid,null) from pg_type t join pg_namespace n on n.oid=t.typnamespace where t.typname=$1 order by n.nspname`, name)
		if e != nil {
			return "", "", e
		}
		for rows.Next() {
			var t codeType
			if e := rows.Scan(&t.schema, &t.name, &t.oid, &t.array, &t.display); e != nil {
				rows.Close()
				return "", "", e
			}
			c.types[name] = append(c.types[name], t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return "", "", e
		}
		c.typeNames[name] = true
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
				return "#" + strconv.FormatUint(uint64(oid), 10), display, nil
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

func (c *codeReader) createFunction(n *pg_query.CreateFunctionStmt, text string, path []string) error {
	schema, name := nameParts(n.GetFuncname())
	if schema == "" {
		schema = creationSchema(path)
	}
	if err := c.loadFunctions(name); err != nil {
		return err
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
			return err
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
		case "set":
			if set := d.GetArg().GetVariableSetStmt(); set != nil && set.GetName() == "search_path" {
				f.schemaPath = codeSetPath(set, path)
				if f.schemaPath != nil {
					f.path = codePath(f.schemaPath)
				}
			}
		}
	}
	key := codeName(schema, name)
	for _, old := range c.functions[key] {
		if !old.dropped && slices.Equal(old.args, f.args) {
			oid := old.oid
			*old = *f
			old.oid = oid
			old.changed = true
			return nil
		}
	}
	c.functions[key] = append(c.functions[key], f)
	return nil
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
		c.functions[codeName(schema, name)] = append(c.functions[codeName(schema, name)], f)
	}
	return nil
}

func (c *codeReader) loadRelations(name string) error {
	if c.relationNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select c.oid,n.nspname::text,c.relname::text,c.relkind::text,pg_table_is_visible(c.oid) from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relname=$1 order by n.nspname`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r := &codeRelation{}
		if err := rows.Scan(&r.oid, &r.schema, &r.name, &r.kind, &r.visible); err != nil {
			return err
		}
		key := codeName(r.schema, r.name)
		if c.relations[key] == nil {
			c.relations[key] = r
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	c.relationNames[name] = true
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

func (c *codeReader) incomingKeys(r *codeRelation) error {
	if r.keysRead || r.oid == 0 || r.dropped {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select f.oid,n.nspname::text,f.relname::text,k.conname::text,k.confdeltype::text,k.confupdtype::text,
		array(select a.attname::text from unnest(k.conkey) z join pg_attribute a on a.attrelid=f.oid and a.attnum=z)
		from pg_constraint k join pg_class f on f.oid=k.conrelid join pg_namespace n on n.oid=f.relnamespace
		where k.confrelid=$1 and k.contype='f' order by k.conname,f.oid`, r.oid)
	if err != nil {
		return err
	}
	var keys []struct {
		oid          uint32
		schema, name string
		key          codeKey
	}
	for rows.Next() {
		var k struct {
			oid          uint32
			schema, name string
			key          codeKey
		}
		if err := rows.Scan(&k.oid, &k.schema, &k.name, &k.key.name, &k.key.onDelete, &k.key.onUpdate, &k.key.columns); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, k := range keys {
		from, err := c.relation(k.schema, k.name, nil)
		if err != nil {
			return err
		}
		k.key.from = from
		r.keys = append(r.keys, k.key)
	}
	r.keysRead = true
	return nil
}

func (c *codeReader) addKeys(n *pg_query.Node, from *codeRelation, path []string) error {
	var err error
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		k, ok := m.Interface().(*pg_query.Constraint)
		if !ok || k.GetContype() != pg_query.ConstrType_CONSTR_FOREIGN || k.GetPktable() == nil || err != nil {
			return
		}
		to, e := c.relation(k.GetPktable().GetSchemaname(), k.GetPktable().GetRelname(), path)
		if e != nil {
			err = e
			return
		}
		if e = c.incomingKeys(to); e != nil {
			err = e
			return
		}
		to.keys = append(to.keys, codeKey{from: from, name: k.GetConname(), onDelete: k.GetFkDelAction(), onUpdate: k.GetFkUpdAction(), columns: names(k.GetFkAttrs())})
	})
	return err
}

func (c *codeReader) loadOperators(name string) error {
	if c.operatorNames[name] {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select n.nspname::text,o.oprname::text,o.oprcode::oid,'#'||o.oprleft::text||',#'||o.oprright::text from pg_operator o join pg_namespace n on n.oid=o.oprnamespace where o.oprname=$1 and o.oprcode<>0 order by n.nspname,o.oid`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		o := &codeOperator{}
		if err := rows.Scan(&o.schema, &o.name, &o.functionOID, &o.signature); err != nil {
			return err
		}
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
	c.operators[name] = append(c.operators[name], &codeOperator{schema: schema, name: name, signature: sig, function: &pg_query.ObjectWithArgs{Objname: fn, Objargs: args}, path: slices.Clone(path)})
	return nil
}

func (c *codeReader) loadCasts(target string) error {
	if c.castTargets[target] {
		return nil
	}
	c.castTargets[target] = true
	if !strings.HasPrefix(target, "#") {
		return nil
	}
	rows, err := c.q.Query(c.ctx, `select c.castsource::text,c.castfunc::oid from pg_cast c where c.casttarget=$1::oid and c.castfunc<>0 order by c.oid`, strings.TrimPrefix(target, "#"))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		cast := &codeCast{target: target}
		if err := rows.Scan(&cast.source, &cast.functionOID); err != nil {
			return err
		}
		cast.source = "#" + cast.source
		c.casts[target] = append(c.casts[target], cast)
	}
	return rows.Err()
}

// nativeReason admits only initdb's unchanged stable/immutable functions by volatility. An
// extension or a pending definition can declare any C entry point stable: volatility alone is
// no argument about its effects. vector 0.8.1's immutable members compute vectors, not writes.
func (c *codeReader) nativeReason(f *codeFunction) (string, error) {
	if f.oid > 0 && f.oid < 16384 && !f.changed && (f.volatility == "i" || f.volatility == "s") {
		return "", nil
	}
	key := f.name
	if f.schema != "pg_catalog" {
		key = f.schema + "." + f.name
	}
	if _, ok := volatileNativeEffects[key]; ok {
		return "", nil
	}
	if f.oid >= 16384 && !f.changed && f.volatility == "i" {
		var vector bool
		if err := c.q.QueryRow(c.ctx, `select exists(select from pg_depend d join pg_extension e on e.oid=d.refobjid where d.classid='pg_proc'::regclass and d.objid=$1 and d.refclassid='pg_extension'::regclass and d.deptype='e' and e.extname='vector' and e.extversion='0.8.1')`, f.oid).Scan(&vector); err != nil {
			return "", err
		}
		if vector {
			return "", nil
		}
	}
	return f.name + " is a native function whose effect the census does not know", nil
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
