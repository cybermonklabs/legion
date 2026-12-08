package pgmigrate

import (
	"fmt"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// installedInsertTriggersQuery reads actual trigger definitions and event/timing masks, not
// migration text. Dependency OIDs matter: a custom = can deparse exactly like the built-in one.
// Pinned built-in dependencies may be absent from pg_depend; every non-built-in text operator
// dependency is refused. A user type's constant can call its output function even during
// deparsing, so only expressions with no user-type dependency are deparsed. Functions in the
// expression itself are refused by the typed reader below.
const installedInsertTriggersQuery = `
	select coalesce(array_agg(t.tgname::text order by t.tgname), '{}'),
		coalesce(array_agg(case when t.tgtype & 4 <> 0 and not exists (
			select from pg_depend d where d.classid = 'pg_trigger'::regclass and d.objid = t.oid
			and d.refclassid = 'pg_type'::regclass and d.refobjid not in (16, 25, 1009)
		) then pg_get_triggerdef(t.oid) else '' end order by t.tgname), '{}'),
		coalesce(array_agg(t.tgtype::int order by t.tgname), '{}'),
		coalesce(array_agg(not exists (
			select from pg_depend d where d.classid = 'pg_trigger'::regclass and d.objid = t.oid
			and d.refclassid = 'pg_operator'::regclass and d.refobjid not in (98, 531)
		) order by t.tgname), '{}')
	from pg_trigger t
	where t.tgrelid = $1::oid and not t.tgisinternal and t.tgenabled <> 'D'`

// guardColumnsQuery reads columns in INSERT's positional order, including omitted defaults.
// Only unmodified pg_catalog.text with deterministic equality is modeled. Domains, generated
// columns, user types and every other coercion are unknown, even when their value looks textual.
// Partition/inheritance routing needs a proof of the destination's triggers too, so is refused.
const guardColumnsQuery = `
	select array_agg(a.attname::text order by a.attnum),
		array_agg(a.atttypid = 25 and a.atttypmod = -1 and a.attgenerated = ''
			and coalesce(c.collisdeterministic, false) order by a.attnum),
		array_agg(case when d.oid is null then ''
			when a.atttypid = 25 and a.attgenerated = '' and not exists (
				select from pg_depend dependency
				where dependency.classid = 'pg_attrdef'::regclass and dependency.objid = d.oid
				and dependency.refclassid = 'pg_type'::regclass and dependency.refobjid not in (16, 25, 1009)
			) then pg_get_expr(d.adbin, d.adrelid) else '<unsupported>' end order by a.attnum),
		bool_and(r.relkind = 'r' and not r.relispartition
			and not exists (select from pg_inherits i where i.inhparent = r.oid or i.inhrelid = r.oid))
	from pg_attribute a join pg_class r on r.oid = a.attrelid
	left join pg_collation c on c.oid = a.attcollation
	left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
	where a.attrelid = $1::oid and a.attnum > 0 and not a.attisdropped`

// guardTruth keeps unsupported/unknown distinct from SQL NULL. Both FALSE and SQL NULL prevent
// firing, but an unknown anywhere prevents the proof, including beneath FALSE AND or TRUE OR.
type guardTruth uint8

const (
	guardUnknown guardTruth = iota
	guardFalse
	guardTrue
	guardNull
)

func (t guardTruth) not() guardTruth {
	switch t {
	case guardTrue:
		return guardFalse
	case guardFalse:
		return guardTrue
	default:
		return t
	}
}

type guardValue struct {
	text string
	null bool
}

type insertGuard struct {
	op     string
	column string
	values []guardValue
	args   []insertGuard
}

type guardInput struct {
	column          string
	position, index int
}

type guardCell struct {
	row, column int
}

type guardReading struct {
	value guardValue
	known bool
	err   error
}

type installedGuard struct {
	name   string
	guard  insertGuard
	inputs []string
	why    string
	err    error
}

// installedGuards keeps one table's catalog metadata and compiled guards for a boundedWrites
// call. Defaults are parsed only when omitted, and strict text-cast names are resolved once.
type installedGuards struct {
	c             *classifier
	triggers      []installedGuard
	columns       []string
	safeColumns   []bool
	defaults      []string
	columnIndex   map[string]int
	defaultValues map[int]guardReading
	textTypes     map[string]bool
}

func (w *writeReading) readInstalledGuards(table string, oid uint32) (*installedGuards, string, error) {
	var namesHeld, definitions []string
	var masks []int32
	var operatorsSafe []bool
	found, err := w.c.read(w.c.census, installedInsertTriggersQuery, oid, &namesHeld, &definitions, &masks, &operatorsSafe)
	if err != nil || !found {
		return nil, "the census could not read installed trigger guards", err
	}
	if len(definitions) != len(namesHeld) || len(masks) != len(namesHeld) || len(operatorsSafe) != len(namesHeld) {
		return nil, "the census could not read every installed trigger", nil
	}
	g := &installedGuards{c: w.c, defaultValues: make(map[int]guardReading), textTypes: make(map[string]bool)}
	var plainTable bool
	found, err = w.c.read(w.c.census, guardColumnsQuery, oid, &g.columns, &g.safeColumns, &g.defaults, &plainTable)
	if err != nil || !found {
		return nil, "the census could not read guard column types and defaults", err
	}
	if !plainTable || len(g.columns) == 0 || len(g.safeColumns) != len(g.columns) || len(g.defaults) != len(g.columns) {
		return nil, "the census cannot prove guards across partition or inheritance routing", nil
	}
	g.columnIndex = make(map[string]int, len(g.columns))
	for i, column := range g.columns {
		g.columnIndex[column] = i
	}
	for i, name := range namesHeld {
		mask := masks[i]
		reviewed := isReviewed(w.reviewed, table, name)
		switch {
		case mask&1 == 0 && !reviewed:
			g.triggers = append(g.triggers, installedGuard{name: name,
				why: "trigger " + name + " is a statement trigger that is not on the reviewed list"})
			return g, "", nil
		case mask&1 == 0, mask&4 == 0, mask&2 == 0 && reviewed:
			continue // Reviewed statement trigger, non-INSERT row trigger, or reviewed AFTER row trigger.
		}
		trigger := g.compileTrigger(name, definitions[i], mask, operatorsSafe[i])
		g.triggers = append(g.triggers, trigger)
		if trigger.why != "" || trigger.err != nil {
			break
		}
	}
	return g, "", nil
}

// Compilation failures are kept in trigger order, not returned ahead of an earlier trigger's
// firing row or unknown input. No trigger after a failed compilation can affect the verdict.
func (g *installedGuards) compileTrigger(name, definition string, mask int32, operatorsSafe bool) installedGuard {
	entry := installedGuard{name: name}
	statements, ok := parseStatements(definition)
	if !ok || len(statements) != 1 {
		entry.why = "trigger " + name + " has an unreadable installed definition"
		return entry
	}
	trigger := statements[0].tree.GetCreateTrigStmt()
	if !insertTriggerFields.admits(trigger.ProtoReflect()) || !trigger.GetRow() ||
		trigger.GetTrigname() != name || trigger.GetEvents() != mask&60 ||
		trigger.GetTiming() != mask&66 || mask&64 != 0 || !operatorsSafe {
		entry.why = "trigger " + name + " has unsupported events, timing or operator semantics"
		return entry
	}
	entry.guard, ok, entry.err = g.insertGuardOf(trigger.GetWhenClause())
	if entry.err != nil || !ok {
		entry.why = "trigger " + name + " has an unsupported or unguarded WHEN expression"
		return entry
	}
	entry.inputs = entry.guard.columns(nil)
	return entry
}

// nonFiringInsert is a fallback only after boundedInsert admitted the entire statement. Every
// guard input of every VALUES row must be a strict constant. A bounded reviewed BEFORE trigger
// has no column-preservation promise, so it too must be non-firing, regardless of name or order.
func (g *installedGuards) nonFiringInsert(insert *pg_query.InsertStmt) (string, error) {
	positions := g.columnIndex
	if len(insert.GetCols()) != 0 {
		positions = make(map[string]int, len(insert.GetCols()))
		for i, raw := range insert.GetCols() {
			column := raw.GetResTarget().GetName()
			_, exists := g.columnIndex[column]
			if _, duplicate := positions[column]; duplicate || !exists {
				return "the insert does not name each supplied column unambiguously", nil
			}
			positions[column] = i
		}
	}
	rows := insert.GetSelectStmt().GetSelectStmt().GetValuesLists()
	width := len(rows[0].GetList().GetItems())
	for _, row := range rows {
		if len(row.GetList().GetItems()) != width || width > len(positions) ||
			len(insert.GetCols()) != 0 && width != len(positions) {
			return "the insert has an ambiguous VALUES row", nil
		}
	}
	cells := make(map[guardCell]guardReading)
	for _, trigger := range g.triggers {
		if trigger.why != "" || trigger.err != nil {
			return trigger.why, trigger.err
		}
		supplied := make([]guardInput, 0, len(trigger.inputs))
		values := make(map[string]guardValue, len(trigger.inputs))
		for _, column := range trigger.inputs {
			index, exists := g.columnIndex[column]
			if !exists || !g.safeColumns[index] {
				return "trigger " + trigger.name + " reads an unsupported, generated or domain column " + column, nil
			}
			if position, present := positions[column]; present && position < width {
				supplied = append(supplied, guardInput{column: column, position: position, index: index})
				continue
			}
			reading := g.defaultOf(index)
			if reading.err != nil || !reading.known {
				return "trigger " + trigger.name + " reads a nonconstant default of " + column, reading.err
			}
			values[column] = reading.value
		}
		for number, row := range rows {
			items := row.GetList().GetItems()
			for _, input := range supplied {
				cell := guardCell{row: number, column: input.index}
				reading, read := cells[cell]
				if !read {
					reading.value, reading.known, reading.err = g.guardValueOf(items[input.position])
					cells[cell] = reading
				}
				if reading.err != nil || !reading.known {
					return "trigger " + trigger.name + " reads a nonconstant value of " + input.column, reading.err
				}
				values[input.column] = reading.value
			}
			if truth := trigger.guard.evaluate(values); truth != guardFalse && truth != guardNull {
				return fmt.Sprintf("trigger %s is not proven non-firing for VALUES row %d", trigger.name, number+1), nil
			}
		}
	}
	return "", nil
}

func (g *installedGuards) defaultOf(index int) guardReading {
	if reading, read := g.defaultValues[index]; read {
		return reading
	}
	var reading guardReading
	reading.value, reading.known, reading.err = g.guardDefaultOf(g.defaults[index])
	g.defaultValues[index] = reading
	return reading
}

// An absent catalog default supplies SQL NULL; a present but unsupported default never does.
func (g *installedGuards) guardDefaultOf(text string) (guardValue, bool, error) {
	if text == "" {
		return guardValue{null: true}, true, nil
	}
	parsed, ok := parseStatements("select " + text)
	if !ok || len(parsed) != 1 {
		return guardValue{}, false, nil
	}
	query := parsed[0].tree.GetSelectStmt()
	if query == nil || len(query.GetTargetList()) != 1 {
		return guardValue{}, false, nil
	}
	return g.guardValueOf(query.GetTargetList()[0].GetResTarget().GetVal())
}

// guardValueOf models only NULL and text constants, optionally cast to text itself. It never
// evaluates SQL or invokes a type's input/cast function. now() remains an ordinary boundedInsert
// literal outside guard inputs, but cannot supply a known value here.
func (g *installedGuards) guardValueOf(raw *pg_query.Node) (guardValue, bool, error) {
	if cast := raw.GetTypeCast(); cast != nil {
		if !keyCastFields.admits(cast.ProtoReflect()) || !guardTypeFields.admits(cast.GetTypeName().ProtoReflect()) ||
			cast.GetTypeName().GetTypemod() != -1 {
			return guardValue{}, false, nil
		}
		name, _, ok := typeNameOf(cast.GetTypeName())
		if !ok {
			return guardValue{}, false, nil
		}
		text, resolved := g.textTypes[name]
		if !resolved {
			typ, admitted, err := g.c.admittedType(cast.GetTypeName())
			if err != nil {
				return guardValue{}, false, err
			}
			text = admitted && typ.oid == 25
			g.textTypes[name] = text
		}
		if !text {
			return guardValue{}, false, nil
		}
		raw = cast.GetArg()
	}
	c := raw.GetAConst()
	null, ok := aConst(c)
	if !ok {
		return guardValue{}, false, nil
	}
	if null {
		return guardValue{null: true}, true, nil
	}
	if c.GetSval() == nil {
		return guardValue{}, false, nil
	}
	return guardValue{text: c.GetSval().GetSval()}, true, nil
}

// insertGuardOf validates the entire expression before any row is evaluated. Only bare NEW
// columns compared to strict text constants are supported. In particular, no function-bearing
// branch can disappear through boolean short-circuiting.
func (g *installedGuards) insertGuardOf(raw *pg_query.Node) (insertGuard, bool, error) {
	var guard insertGuard
	if boolean := raw.GetBoolExpr(); boolean != nil {
		if !keyConjunctionFields.admits(boolean.ProtoReflect()) {
			return guard, false, nil
		}
		switch boolean.GetBoolop() {
		case pg_query.BoolExprType_AND_EXPR:
			guard.op = "and"
		case pg_query.BoolExprType_OR_EXPR:
			guard.op = "or"
		case pg_query.BoolExprType_NOT_EXPR:
			guard.op = "not"
		default:
			return guard, false, nil
		}
		if len(boolean.GetArgs()) == 0 || guard.op == "not" && len(boolean.GetArgs()) != 1 {
			return guard, false, nil
		}
		for _, arg := range boolean.GetArgs() {
			child, ok, err := g.insertGuardOf(arg)
			if err != nil || !ok {
				return guard, false, err
			}
			guard.args = append(guard.args, child)
		}
		return guard, true, nil
	}
	var column *pg_query.Node
	var constants []*pg_query.Node
	switch {
	case raw.GetNullTest() != nil:
		test := raw.GetNullTest()
		if !guardNullFields.admits(test.ProtoReflect()) {
			return guard, false, nil
		}
		switch test.GetNulltesttype() {
		case pg_query.NullTestType_IS_NULL:
			guard.op = "null"
		case pg_query.NullTestType_IS_NOT_NULL:
			guard.op = "not null"
		default:
			return guard, false, nil
		}
		column = test.GetArg()
	case raw.GetAExpr() != nil:
		expr := raw.GetAExpr()
		operator, ok := comparisonOperator(expr)
		if !ok || operator != "=" && operator != "<>" {
			return guard, false, nil
		}
		column, guard.op = expr.GetLexpr(), operator
		switch expr.GetKind() {
		case pg_query.A_Expr_Kind_AEXPR_OP:
			constants = []*pg_query.Node{expr.GetRexpr()}
		case pg_query.A_Expr_Kind_AEXPR_IN:
			if guard.op == "<>" {
				guard.op = "not in"
			}
			var ok bool
			constants, ok = nodeFields(expr.GetRexpr(), listItemsFields)
			if !ok {
				return guard, false, nil
			}
		case pg_query.A_Expr_Kind_AEXPR_OP_ANY, pg_query.A_Expr_Kind_AEXPR_OP_ALL:
			if expr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP_ALL {
				if guard.op != "<>" {
					return guard, false, nil
				}
				guard.op = "not in"
			} else if guard.op != "=" {
				return guard, false, nil
			}
			array := expr.GetRexpr().GetAArrayExpr()
			if !guardArrayFields.admits(array.ProtoReflect()) || len(array.GetElements()) == 0 {
				return guard, false, nil
			}
			constants = array.GetElements()
		default:
			return guard, false, nil
		}
	default:
		return guard, false, nil
	}
	ref := column.GetColumnRef()
	if !columnReferenceFields.admits(ref.ProtoReflect()) {
		return guard, false, nil
	}
	parts := names(ref.GetFields())
	if len(parts) != 2 || parts[0] != "new" || parts[1] == "" {
		return guard, false, nil
	}
	guard.column = parts[1]
	for _, raw := range constants {
		value, ok, err := g.guardValueOf(raw)
		if err != nil || !ok {
			return guard, false, err
		}
		guard.values = append(guard.values, value)
	}
	return guard, true, nil
}

func (g *insertGuard) columns(into []string) []string {
	if g.column != "" && !slices.Contains(into, g.column) {
		into = append(into, g.column)
	}
	for i := range g.args {
		into = g.args[i].columns(into)
	}
	return into
}

func (g *insertGuard) evaluate(values map[string]guardValue) guardTruth {
	if len(g.args) != 0 {
		result := guardTrue
		if g.op == "or" {
			result = guardFalse
		}
		for i := range g.args {
			next := g.args[i].evaluate(values)
			if next == guardUnknown {
				return guardUnknown
			}
			switch g.op {
			case "not":
				return next.not()
			case "and":
				if result == guardFalse || next == guardFalse {
					result = guardFalse
				} else if result == guardNull || next == guardNull {
					result = guardNull
				}
			case "or":
				if result == guardTrue || next == guardTrue {
					result = guardTrue
				} else if result == guardNull || next == guardNull {
					result = guardNull
				}
			}
		}
		return result
	}
	value, known := values[g.column]
	if !known {
		return guardUnknown
	}
	switch g.op {
	case "null", "not null":
		if value.null == (g.op == "null") {
			return guardTrue
		}
		return guardFalse
	case "=", "<>", "not in":
		result := guardFalse
		for _, constant := range g.values {
			if value.null || constant.null {
				result = guardNull
			} else if (value.text == constant.text) == (g.op != "<>") {
				result = guardTrue
				break
			}
		}
		if g.op == "not in" {
			return result.not()
		}
		return result
	}
	return guardUnknown
}
