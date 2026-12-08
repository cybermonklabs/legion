package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// codeAggregate is what a call of an aggregate runs beside the aggregate's own pg_proc row, which
// runs nothing (its symbol is aggregate_dummy, and it has no library): each function pg_aggregate
// names for it (calls), and the input function of each state type whose initial condition is set
// (initial), which Postgres reads that condition with as the aggregate starts. why says the census
// cannot read the definition, "" where it can.
type codeAggregate struct {
	calls   []codeInputCall
	initial []codeInputPart
	why     string
}

// aggregateCalls are the words that name, in a route, each function pg_aggregate names for an
// aggregate, in the order codeFunctionColumns reads them: aggtransfn, aggfinalfn, aggcombinefn,
// aggserialfn, aggdeserialfn, aggmtransfn, aggminvtransfn and aggmfinalfn, then the function of
// the sort operator aggsortop.
var aggregateCalls = [...]string{"transition function", "final function", "combine function", "serialization function",
	"deserialization function", "moving-aggregate transition function", "moving-aggregate inverse transition function",
	"moving-aggregate final function", "sort operator's function"}

// aggregateInitials are the words that name, in a route, each initial condition of an aggregate,
// in the order codeFunctionColumns reads their state types after aggregateCalls: aggtranstype
// where agginitval is set, then aggmtranstype where aggminitval is.
var aggregateInitials = [...]string{"initial condition", "moving-aggregate initial condition"}

// aggregateUpdated is why the census refuses an aggregate of an extension that a pending alter
// extension … update changes: the update script can replace the aggregate's definition, which the
// census does not read.
const aggregateUpdated = "which a pending alter extension update changes, whose update script can replace the aggregate's definition"

// catalogAggregate is the catalog's aggregate whose pg_aggregate row codeFunctionColumns read
// into oids: the oid of each function of aggregateCalls, then of each state type of
// aggregateInitials, 0 where it is not set.
func catalogAggregate(oids []uint32) *codeAggregate {
	if len(oids) != len(aggregateCalls)+len(aggregateInitials) {
		return &codeAggregate{why: "an aggregate whose pg_aggregate row the census cannot read"}
	}
	a := &codeAggregate{}
	for i, words := range aggregateCalls {
		if oids[i] != 0 {
			a.calls = append(a.calls, codeInputCall{words: words, oid: oids[i]})
		}
	}
	for i, words := range aggregateInitials {
		if oid := oids[len(aggregateCalls)+i]; oid != 0 {
			a.initial = append(a.initial, codeInputPart{words: words, oid: oid})
		}
	}
	return a
}

// keepCallbacks reads, in one query, each catalog function that the aggregates of fs call and the
// census has not read, and keeps it for functionOID (keep).
func (c *codeReader) keepCallbacks(fs []*codeFunction) error {
	var oids []uint32
	for _, f := range fs {
		for _, call := range f.aggregate.calls {
			if call.oid != 0 && c.byOID[call.oid] == nil && c.kept[call.oid] == nil && !slices.Contains(oids, call.oid) {
				oids = append(oids, call.oid)
			}
		}
	}
	if len(oids) == 0 {
		return nil
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+codeFunctionFrom+"where p.oid = any($1)", oids)
	if err != nil {
		return fmt.Errorf("read the functions of aggregates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanCodeFunction(rows)
		if err != nil {
			return err
		}
		c.keep(f)
	}
	return rows.Err()
}

// The argument types Postgres looks up an aggregate's serialization function (internal) and
// deserialization function (bytea, internal) by, as typeOf keys them.
var (
	serialArguments   = []string{"#2281"}
	deserialArguments = []string{"#17", "#2281"}
)

// createAggregate reads a pending create aggregate, or create or replace aggregate, into the model,
// as Postgres's DefineAggregate and AggregateCreate read it: an aggregate of its argument types (the
// old form's basetype, where it names a type other than any), language internal as Postgres
// stores one. It binds each callback now, as Postgres does (lookup_agg_function), to the function
// the definition names under path (aggregateCallback) for the argument types Postgres looks it up
// by: the transition functions take the state type and the aggregated arguments (the last
// argument alone where an ordered-set aggregate's variadic argument is both direct and
// aggregated), the final functions the state type and the direct arguments (every argument with
// finalfunc_extra or mfinalfunc_extra), the combine function the state type twice, and the
// serialization functions internal, and bytea and internal; the moving-aggregate functions take
// the moving state type. The sort operator is the one whose two arguments are the aggregate's one
// argument type (sortOperatorCall). A callback it cannot bind keeps its name and is refused where
// the aggregate runs, and so is every call of an aggregate whose definition holds a word
// DefineAggregate does not read, which Postgres only warns of, or that replaces a function of
// another kind, which Postgres refuses (codeAggregate.why). The words sspace, msspace,
// finalfunc_modify, mfinalfunc_modify, parallel and hypothetical run nothing. It answers the
// aggregate.
func (c *codeReader) createAggregate(n *pg_query.DefineStmt, path []string) (*codeFunction, error) {
	schema, name := nameParts(n.GetDefnames())
	if schema == "" {
		schema = creationSchema(path)
	}
	if err := c.loadFunctions(name); err != nil {
		return nil, err
	}
	a := &codeAggregate{}
	f := &codeFunction{schema: schema, name: name, language: "internal", volatility: "i", kind: "a", aggregate: a}
	// args is a list of the parameters and the number of direct arguments, -1 for an aggregate
	// that is not an ordered-set one; the old form has none.
	direct := 0
	var parameters []*pg_query.Node
	if args := n.GetArgs(); len(args) == 2 {
		parameters = args[0].GetList().GetItems()
		direct = max(0, int(args[1].GetInteger().GetIval()))
	}
	addArgument := func(t *pg_query.TypeName) error {
		key, display, err := c.typeOf(t, path)
		f.args = append(f.args, key)
		f.argNames = append(f.argNames, display)
		return err
	}
	for _, parameter := range parameters {
		p := parameter.GetFunctionParameter()
		if err := addArgument(p.GetArgType()); err != nil {
			return nil, err
		}
		if p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_VARIADIC {
			f.variadic = true
		}
	}
	callbacks := map[string][]*pg_query.Node{}
	var stype, mstype *pg_query.TypeName
	var initial, movingInitial, finalExtra, movingFinalExtra bool
	for _, element := range n.GetDefinition() {
		d := element.GetDefElem()
		switch word := d.GetDefname(); word {
		case "sfunc", "sfunc1":
			callbacks["sfunc"] = defNames(d.GetArg())
		case "finalfunc", "combinefunc", "serialfunc", "deserialfunc", "msfunc", "minvfunc", "mfinalfunc", "sortop":
			callbacks[word] = defNames(d.GetArg())
		case "stype", "stype1":
			stype = defTypeName(d.GetArg())
		case "mstype":
			mstype = defTypeName(d.GetArg())
		case "initcond", "initcond1":
			initial = true
		case "minitcond":
			movingInitial = true
		case "finalfunc_extra":
			finalExtra = defBoolean(d)
		case "mfinalfunc_extra":
			movingFinalExtra = defBoolean(d)
		case "basetype":
			base := defTypeName(d.GetArg())
			// Postgres takes a basetype of any, written with no schema in any case, for an
			// aggregate of no argument, and refuses a basetype beside an argument list.
			if baseNames := names(base.GetNames()); !n.GetOldstyle() {
				a.why = "its definition names basetype beside an argument list, which Postgres refuses"
			} else if len(baseNames) != 1 || !strings.EqualFold(baseNames[0], "any") {
				if err := addArgument(base); err != nil {
					return nil, err
				}
			}
		case "sspace", "msspace", "finalfunc_modify", "mfinalfunc_modify", "parallel", "hypothetical":
		default:
			a.why = "its definition names " + word + ", which the census does not read"
		}
	}
	state, moving := "", ""
	if stype != nil {
		key, _, err := c.typeOf(stype, path)
		if err != nil {
			return nil, err
		}
		state = key
	}
	if mstype != nil {
		key, _, err := c.typeOf(mstype, path)
		if err != nil {
			return nil, err
		}
		moving = key
	}
	direct = min(direct, len(f.args))
	aggregated := f.args[direct:]
	if direct == len(f.args) && direct > 0 {
		aggregated = f.args[direct-1:]
	}
	finalArgs, movingFinalArgs := f.args[:direct], f.args[:direct]
	if finalExtra {
		finalArgs = f.args
	}
	if movingFinalExtra {
		movingFinalArgs = f.args
	}
	for i, slot := range []struct {
		word      string
		arguments []string
	}{
		{"sfunc", prepend(state, aggregated)},
		{"finalfunc", prepend(state, finalArgs)},
		{"combinefunc", []string{state, state}},
		{"serialfunc", serialArguments},
		{"deserialfunc", deserialArguments},
		{"msfunc", prepend(moving, aggregated)},
		{"minvfunc", prepend(moving, aggregated)},
		{"mfinalfunc", prepend(moving, movingFinalArgs)},
	} {
		parts := callbacks[slot.word]
		if parts == nil {
			continue
		}
		fn, err := c.aggregateCallback(parts, slot.arguments, path)
		if err != nil {
			return nil, err
		}
		a.calls = append(a.calls, boundCall(aggregateCalls[i], parts, fn))
	}
	if parts := callbacks["sortop"]; parts != nil {
		call, err := c.sortOperatorCall(parts, f.args, path)
		if err != nil {
			return nil, err
		}
		a.calls = append(a.calls, call)
	}
	bound := slices.Clone(path)
	if initial {
		a.initial = append(a.initial, codeInputPart{words: aggregateInitials[0], typeName: stype, path: bound})
	}
	if movingInitial {
		a.initial = append(a.initial, codeInputPart{words: aggregateInitials[1], typeName: mstype, path: bound})
	}
	key := codeName(schema, name)
	for _, old := range c.functions[key] {
		if !old.dropped && slices.Equal(old.args, f.args) {
			// Postgres refuses to replace a function of another kind with an aggregate (cannot
			// change routine kind); a callback bound to that function would be the aggregate.
			if old.kind != "a" {
				a.why = "a pending create or replace aggregate replaces " + old.label() + ", which is no aggregate, as Postgres refuses"
			}
			oid := old.oid
			*old = *f
			old.oid = oid
			old.changed = true
			old.replaced = true
			return old, nil
		}
	}
	c.functions[key] = append(c.functions[key], f)
	return f, nil
}

// prepend is first, then rest, in a slice of its own.
func prepend(first string, rest []string) []string {
	return append([]string{first}, rest...)
}

// defTypeName is the type a definition's argument names, as Postgres's defGetTypeName reads it:
// a type name, or a string, which names a type of that one part; nil for any other argument.
func defTypeName(arg *pg_query.Node) *pg_query.TypeName {
	if arg.GetString_() != nil {
		return &pg_query.TypeName{Names: []*pg_query.Node{arg}}
	}
	return arg.GetTypeName()
}

// defBoolean is the value of a boolean definition word, as Postgres's defGetBoolean reads it: true
// where it has no value, or a value of true, on or a number other than 0.
func defBoolean(d *pg_query.DefElem) bool {
	arg := d.GetArg()
	if arg == nil {
		return true
	}
	if i := arg.GetInteger(); i != nil {
		return i.GetIval() != 0
	}
	if b := arg.GetBoolean(); b != nil {
		return b.GetBoolval()
	}
	_, word := nameParts(defNames(arg))
	return strings.EqualFold(word, "true") || strings.EqualFold(word, "on")
}

// boundCall is the callback of an aggregate that words names: fn, where the census bound it, and
// otherwise the words with the name parts give, for the refusal where the aggregate runs.
func boundCall(words string, parts []*pg_query.Node, fn *codeFunction) codeInputCall {
	if fn == nil {
		return codeInputCall{words: words + " " + strings.Join(names(parts), ".")}
	}
	return codeInputCall{words: words, function: fn}
}

// aggregateCallback is the function parts names under path that Postgres binds an aggregate's
// callback to, looking it up by arguments with no variadic or default expansion
// (lookup_agg_function): the one whose argument types are exactly arguments (lookupFunction),
// else the one function of that name the census finds for exactly that many arguments, the first
// of each signature along path (candidates). It is nil where there is none, more than one, or one
// that is not a plain function (prokind f), such as an aggregate, which Postgres refuses.
func (c *codeReader) aggregateCallback(parts []*pg_query.Node, arguments, path []string) (*codeFunction, error) {
	fn, err := c.lookupFunction(parts, arguments, path)
	if err != nil {
		return nil, err
	}
	if fn == nil {
		found, err := c.candidates(parts, len(arguments), false, path)
		if err != nil {
			return nil, err
		}
		found = slices.DeleteFunc(found, func(f *codeFunction) bool { return len(f.args) != len(arguments) })
		if len(found) != 1 {
			return nil, nil
		}
		fn = found[0]
	}
	if fn.kind != "f" {
		return nil, nil
	}
	return fn, nil
}

// sortOperatorCall is the function of the sort operator parts names, as Postgres looks it up for
// an aggregate of args (LookupOperName): the operator of that name, in its schema or the first
// schema of path that holds one, whose two arguments are the aggregate's one argument type.
// Postgres refuses a sort operator for an aggregate of more or fewer arguments.
func (c *codeReader) sortOperatorCall(parts []*pg_query.Node, args, path []string) (codeInputCall, error) {
	words := aggregateCalls[len(aggregateCalls)-1]
	schema, name := nameParts(parts)
	if err := c.loadOperators(name); err != nil {
		return codeInputCall{}, err
	}
	if schema != "" {
		path = []string{schema}
	}
	if len(args) == 1 {
		signature := args[0] + "," + args[0]
		for _, schema := range path {
			for _, op := range c.operators[name] {
				if op.dropped || op.schema != schema || op.signature != signature {
					continue
				}
				if op.functionOID != 0 {
					return codeInputCall{words: words, oid: op.functionOID}, nil
				}
				fn, err := c.objectFunction(0, op.function, op.path)
				return boundCall(words, parts, fn), err
			}
		}
	}
	return boundCall(words, parts, nil), nil
}

// aggregate follows what a call of the aggregate fn runs, the step route names: each function
// pg_aggregate names for it, judged or followed as a call (function), then the input function of
// each state type whose initial condition is set (initialStates). Its own pg_proc row decides
// nothing. An aggregate of an extension a pending alter extension … update changes is refused,
// since the update script can replace its definition. A call of the aggregate that its own
// callbacks make, while the census follows them, is a back edge it skips, as function skips one:
// the outer call reads every callback.
func (f *codeFollower) aggregate(fn *codeFunction, route string, s codeScope) {
	a := fn.aggregate
	if a.why != "" {
		f.refuse(route, a.why)
		return
	}
	if fn.extension != "" && f.c.updatedExtensions[fn.extension] {
		f.refuse(route, "the aggregate belongs to the extension "+fn.extension+", "+aggregateUpdated)
		return
	}
	// An aggregate's visit has no path: Postgres bound its callbacks as it stored it.
	visit := codeVisit{function: fn}
	if generation, running := f.active[visit]; running {
		if generation != f.c.generation {
			f.refuse(route, "a recursive call whose definition changes while the census reads it")
		}
		return
	}
	f.active[visit] = f.c.generation
	defer delete(f.active, visit)
	for _, call := range a.calls {
		if f.err != nil {
			return
		}
		callback, err := f.c.functionOf(call.function, call.oid)
		if f.fail(err) {
			return
		}
		if callback == nil {
			f.refuse(route+", whose "+call.words, "a call it cannot resolve to one body")
			continue
		}
		f.function(callback, route+", whose "+call.words+" "+callback.label(), s)
	}
	f.initialStates(a, route, true, s)
}

// initialStates follows the input function of each state type of a whose initial condition is
// set, the step route names, by the type-input rules (typeInput): as the aggregate runs (running),
// or as a pending create aggregate stores it, which reads the condition then too, but for a
// pseudo-type state, which Postgres reads only once a call resolves it. Where the aggregate runs,
// such a state takes a type of the call's arguments, which the census does not resolve, so it is
// refused.
func (f *codeFollower) initialStates(a *codeAggregate, route string, running bool, s codeScope) {
	for _, part := range a.initial {
		if f.err != nil {
			return
		}
		t, err := f.c.inputPart(part)
		if f.fail(err) {
			return
		}
		step := route + ", which reads its " + part.words + " as "
		switch {
		case t == nil:
			display := strings.Join(names(part.typeName.GetNames()), ".")
			f.unresolvedType(display, step+display)
		case t.pseudo && running:
			f.refuse(step+t.display, "a pseudo-type state, which takes a type of the call's arguments that the census does not resolve")
		case !t.pseudo:
			f.typeInput(t, step+t.display, true, s, map[any]bool{})
		}
	}
}
