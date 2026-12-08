package pgmigrate

import (
	"fmt"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// installedInsertTriggersQuery reads each enabled trigger of the table that boundedTableQuery
// names, by name, from the values pg_trigger stores, with an ordinary select in the census's own
// repeatable-read snapshot: its event/timing mask (tgtype), whether it is a constraint trigger,
// and its WHEN condition as PostgreSQL stores it (tgqual, the analyzed expression's pg_node_tree,
// NULL where the trigger has none), beside the database's encoding, which a stored text
// constant's bytes are in. No deparser runs: a trigger-definition deparser can read pg_trigger
// under a catalog snapshot of its own, and CREATE OR REPLACE TRIGGER keeps the trigger's oid, so
// its text can be a later guard than the mask read beside it. The stored expression names each
// operator, type and collation by oid, and storedGuardOf checks every one.
const installedInsertTriggersQuery = `
	select coalesce(array_agg(t.tgname::text order by t.tgname), '{}'),
		coalesce(array_agg(t.tgtype::int order by t.tgname), '{}'),
		coalesce(array_agg(t.tgconstraint <> 0 order by t.tgname), '{}'),
		coalesce(array_agg(t.tgqual::text order by t.tgname), '{}'),
		(select pg_encoding_to_char(d.encoding)::text from pg_database d where d.datname = current_database())
	from pg_trigger t
	where t.tgrelid = $1::oid and not t.tgisinternal and t.tgenabled <> 'D'`

// guardColumnsQuery reads the table's columns in INSERT's positional order, in the same snapshot:
// each one's name, attnum, type, type modifier and collation, whether that collation is
// deterministic, its generation kind, and its default as PostgreSQL stores it (adbin, the
// pg_node_tree of the analyzed expression, NULL where pg_attrdef holds none), which
// storedDefaultOf reads only for an omitted column a guard reads. Partition/inheritance routing
// needs a proof of the destination's triggers too, so is refused.
const guardColumnsQuery = `
	select array_agg(a.attname::text order by a.attnum),
		array_agg(a.attnum::int order by a.attnum),
		array_agg(a.atttypid order by a.attnum),
		array_agg(a.atttypmod order by a.attnum),
		array_agg(a.attcollation order by a.attnum),
		array_agg(coalesce(c.collisdeterministic, false) order by a.attnum),
		array_agg(a.attgenerated::text order by a.attnum),
		array_agg(d.adbin::text order by a.attnum),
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
	why   string
}

type installedGuard struct {
	name   string
	guard  insertGuard
	inputs []string
	why    string
}

// guardColumn is one column of the table as guardColumnsQuery reads it in the census's snapshot:
// what storedGuardOf resolves a guard's VAR against, and stored, its default as pg_attrdef holds
// it, nil where it holds none, which defaultOf reads.
type guardColumn struct {
	name          string
	attnum        int32
	typ           uint32
	typmod        int32
	collation     uint32
	deterministic bool
	generated     string
	stored        *string
}

// installedGuards keeps one table's catalog metadata and compiled guards for a boundedWrites
// call. Defaults are read only when omitted, and strict text-cast names are resolved once.
// nonFiring is each unreviewed row trigger of the table the proof excludes, in name order: by
// event, one of no INSERT event, and by guard, each compiled one. It names only triggers that
// cannot run once nonFiringInsert has passed every statement, which boundedWrites reads it after.
type installedGuards struct {
	c             *classifier
	triggers      []installedGuard
	nonFiring     []nonFiringTrigger
	columns       []guardColumn
	columnIndex   map[string]int
	defaultValues map[int]guardReading
	textTypes     map[string]bool
}

// readInstalledGuards reads, in the census's snapshot, the triggers of table, whose enabled
// triggers boundedTableQuery read in that snapshot as enabled, and compiles each row INSERT
// trigger the proof must show non-firing: every BEFORE one but a reviewed one whose entry claims
// that its body preserves NEW (preservesNew), and every AFTER one that is not on the reviewed
// list. It records each unreviewed row trigger the proof excludes, by event or by guard
// (nonFiring), and never a reviewed one. It refuses an unreviewed statement trigger of any event,
// a database whose encoding is not UTF8, and a table that routes rows to others.
func (w *writeReading) readInstalledGuards(table string, oid uint32, enabled []string) (*installedGuards, string, error) {
	var names []string
	var masks []int32
	var constraints []bool
	var quals []*string
	var encoding string
	found, err := w.c.read(w.c.census, installedInsertTriggersQuery, oid, &names, &masks, &constraints, &quals, &encoding)
	if err != nil || !found {
		return nil, "the census could not read installed trigger guards", err
	}
	if !slices.Equal(names, enabled) || len(masks) != len(names) || len(constraints) != len(names) || len(quals) != len(names) {
		return nil, "the census could not read every installed trigger", nil
	}
	if encoding != "UTF8" {
		return nil, "the database's encoding is " + encoding + ", and the census reads a stored text constant's bytes only as UTF8", nil
	}
	var (
		columns, generated []string
		attnums, typmods   []int32
		types, collations  []uint32
		deterministic      []bool
		defaults           []*string
		plainTable         bool
	)
	found, err = w.c.read(w.c.census, guardColumnsQuery, oid, &columns, &attnums, &types, &typmods, &collations, &deterministic, &generated, &defaults, &plainTable)
	if err != nil || !found {
		return nil, "the census could not read guard column types and defaults", err
	}
	if !plainTable || len(columns) == 0 {
		return nil, "the census cannot prove guards across partition or inheritance routing", nil
	}
	for _, read := range []int{len(attnums), len(types), len(typmods), len(collations), len(deterministic), len(generated), len(defaults)} {
		if read != len(columns) {
			return nil, "the census could not read every column of the table", nil
		}
	}
	g := &installedGuards{c: w.c, columns: make([]guardColumn, len(columns)), columnIndex: make(map[string]int, len(columns)),
		defaultValues: make(map[int]guardReading), textTypes: make(map[string]bool)}
	for i, name := range columns {
		g.columns[i] = guardColumn{name: name, attnum: attnums[i], typ: types[i], typmod: typmods[i], collation: collations[i],
			deterministic: deterministic[i], generated: generated[i], stored: defaults[i]}
		g.columnIndex[name] = i
	}
	const (
		triggerRow    = 1
		triggerBefore = 2
		triggerInsert = 4
	)
	for i, name := range names {
		mask := masks[i]
		entry, reviewed := reviewedEntry(w.reviewed, table, name)
		switch {
		case mask&triggerRow == 0 && !reviewed:
			g.triggers = append(g.triggers, installedGuard{name: name,
				why: "trigger " + name + " is a statement trigger that is not on the reviewed list"})
			return g, "", nil
		case mask&triggerRow == 0:
			continue // A reviewed statement trigger.
		case mask&triggerInsert == 0:
			// A row trigger of no INSERT event runs for no row an insert writes: its guard is not
			// read, and its body, where unreviewed, is excluded by its event.
			if !reviewed {
				g.nonFiring = append(g.nonFiring, nonFiringTrigger{name: name, reason: nonFiringByEvent})
			}
			continue
		case reviewed && (mask&triggerBefore == 0 || entry.preservesNew):
			continue // A reviewed AFTER row trigger, or a reviewed BEFORE one that preserves NEW.
		}
		trigger := g.compileTrigger(name, mask, constraints[i], quals[i])
		g.triggers = append(g.triggers, trigger)
		if trigger.why != "" {
			break
		}
		if !reviewed {
			g.nonFiring = append(g.nonFiring, nonFiringTrigger{name: name, reason: nonFiringByGuard})
		}
	}
	return g, "", nil
}

// compileTrigger reads one row INSERT trigger the proof must show non-firing, of mask (tgtype),
// a constraint trigger where constraint is set, and whose stored WHEN condition is qual, nil where
// it has none: an INSTEAD OF trigger, an unreviewed constraint trigger and a trigger with no WHEN
// condition are refused, and the guard is read by storedGuardOf. Compilation failures are kept in
// trigger order, not returned ahead of an earlier trigger's firing row or unknown input. No
// trigger after a failed compilation can affect the verdict.
func (g *installedGuards) compileTrigger(name string, mask int32, constraint bool, qual *string) installedGuard {
	const triggerInsteadOf = 64
	entry := installedGuard{name: name}
	switch {
	case mask&triggerInsteadOf != 0:
		entry.why = "trigger " + name + " is an INSTEAD OF trigger, which the census does not prove non-firing"
	case constraint:
		entry.why = "trigger " + name + " is a constraint trigger that is not on the reviewed list"
	case qual == nil:
		entry.why = "trigger " + name + " has no WHEN condition, so it runs for every row"
	default:
		guard, refused := storedGuardOf(*qual, g.columns)
		if refused != nil {
			entry.why = "trigger " + name + " has a stored WHEN condition the census does not read: " + refused.detail
			return entry
		}
		entry.guard, entry.inputs = guard, guard.columns(nil)
	}
	return entry
}

// nonFiringInsert is a fallback only after boundedInsert admitted the entire statement. Every
// guard input of every VALUES row must be a strict constant, and every omitted one a stored text
// constant default. A reviewed BEFORE trigger whose entry makes no claim that its body preserves
// NEW (preservesNew) is compiled too, so it must be non-firing, regardless of name or order: a
// bounded-body review promises nothing about NEW. storedGuardOf has already held each guard input
// to a plain, non-generated text column of a deterministic collation.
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
		if trigger.why != "" {
			return trigger.why, nil
		}
		supplied := make([]guardInput, 0, len(trigger.inputs))
		values := make(map[string]guardValue, len(trigger.inputs))
		for _, column := range trigger.inputs {
			index := g.columnIndex[column]
			if position, present := positions[column]; present && position < width {
				supplied = append(supplied, guardInput{column: column, position: position, index: index})
				continue
			}
			reading := g.defaultOf(index)
			if !reading.known {
				return "trigger " + trigger.name + " reads a nonconstant default of " + column + ": " + reading.why, nil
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

// defaultOf reads, once a call, the default an insert that leaves out the column at index gives
// it: an absent pg_attrdef row supplies SQL NULL, and a stored default a value only where it is a
// text constant (storedDefaultOf); a present but unsupported default never supplies one.
func (g *installedGuards) defaultOf(index int) guardReading {
	if reading, read := g.defaultValues[index]; read {
		return reading
	}
	reading := guardReading{value: guardValue{null: true}, known: true}
	if stored := g.columns[index].stored; stored != nil {
		value, refused := storedDefaultOf(*stored)
		reading = guardReading{value: value, known: refused == nil}
		if refused != nil {
			reading.why = refused.detail
		}
	}
	g.defaultValues[index] = reading
	return reading
}

// guardValueOf reads a value a VALUES row supplies for a guard input, modelling only NULL and
// text constants, optionally cast to text itself. It never evaluates SQL or invokes a type's
// input/cast function. now() remains an ordinary boundedInsert literal outside guard inputs, but
// cannot supply a known value here.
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
			text = admitted && typ.oid == storedTextType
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
