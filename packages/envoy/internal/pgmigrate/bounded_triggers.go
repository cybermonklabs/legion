package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// The bits of pg_trigger.tgtype that triggerRuledOut reads (PostgreSQL's catalog/pg_trigger.h):
// TRIGGER_TYPE_ROW, _BEFORE, _INSERT and _UPDATE.
const triggerRow, triggerBefore, triggerInsert, triggerUpdate int32 = 1, 2, 4, 16

// triggerRuledOut says why no statement of touching, the migration's statements that touch the
// table, each a bounded write, can run the table's enabled trigger i (boundedTable.triggers), or,
// as runs, in words that follow the trigger's name, why the census cannot rule that out. Each
// statement must be one the trigger does not fire on (its events), or an insert each of whose rows
// makes a comparison of its WHEN clause false (triggerClause, meetsClause). An update trigger
// beside an update runs whatever its clause, and so does a statement-level insert trigger. clause
// is nil until the first insert the trigger fires on reads it, and triggerClause answers a read
// clause with at least one comparison, so clause is not nil at the end only where the trigger
// fires on an insert of touching and every such insert made its clause false.
func (facts boundedTable) triggerRuledOut(i int, touching []statement) (ruledOut, runs string) {
	events := facts.events[i]
	var clause []comparison
	for _, s := range touching {
		switch {
		case s.node == "UpdateStmt" && events&triggerUpdate != 0:
			return "", "fires on an update, and a statement of the migration updates the table"
		case s.node == "UpdateStmt", events&triggerInsert == 0:
			continue
		case events&triggerRow == 0:
			return "", "fires once for each insert statement (FOR EACH STATEMENT), whatever rows it writes"
		}
		if clause == nil { // the first insert it fires on reads the clause, once
			var unread string
			if clause, unread = facts.triggerClause(i); unread != "" {
				return "", "fires on an insert, and " + unread
			}
		}
		if row := meetsClause(s.tree.GetInsertStmt(), clause); row > 0 {
			return "", fmt.Sprintf("fires on an insert, and row %d of an insert gives no string constant that makes a comparison of its WHEN clause false", row)
		}
	}
	if clause != nil {
		return "it fires only on " + triggerEvents(events) + ", and its WHEN clause is false for every row the migration inserts", ""
	}
	return "it fires only on " + triggerEvents(events) + ", which no statement of the migration that touches the table is", ""
}

// triggerEvents names, for a report, the events of a trigger whose pg_trigger.tgtype is events:
// its bits from TRIGGER_TYPE_INSERT on are _INSERT, _DELETE, _UPDATE and _TRUNCATE.
func triggerEvents(events int32) string {
	var named []string
	for i, name := range []string{"an insert", "a delete", "an update", "a truncate"} {
		if events&(triggerInsert<<i) != 0 {
			named = append(named, name)
		}
	}
	return strings.Join(named, " or ")
}

// comparison is one comparison of a WHEN clause the census reads (triggerClause): NEW's text
// column column compared with the string literal literal, by = or by IS NOT DISTINCT FROM.
type comparison struct{ column, literal string }

// triggerClause reads the WHEN clause of the table's row-level insert trigger i as its
// comparisons, at least one, or says, in words that follow "and", why the census cannot.
// Postgres's own parser reads pg_get_triggerdef as the census reads a migration's statements
// (parseStatements), and the census reads a clause only from one CREATE TRIGGER whose whole tree
// treeNamesOf can read (namesOK), so that no node of it, at any depth, carries a field these
// generated types do not declare, which the census cannot see; the ok of parseStatements holds
// where namesOK does not, so it alone does not say this. Only a conjunction (AND alone, at any
// depth) of comparisons of a column of NEW with a string literal is read: in either order, by =
// or by IS NOT DISTINCT FROM, which Postgres deparses as NOT (… IS DISTINCT FROM …), each side
// bare or cast to text, as the deparse writes the literal ('ask'::text). Each must be texteq,
// true of the same bytes alone: a text column with a deterministic collation (textColumns), and
// no = of two texts and no type named text outside pg_catalog (textEquality). No other enabled
// row-level BEFORE INSERT trigger may fire, whose function can change the row. Any other form
// (OR, NOT, a call, OLD, another type), and a definition the census cannot read, counts as one
// that can run.
func (facts boundedTable) triggerClause(i int) ([]comparison, string) {
	const unread = "its WHEN clause is not one the census reads (a conjunction of comparisons of a text column of NEW with a string literal, by = or IS NOT DISTINCT FROM)"
	statements, ok := parseStatements(facts.definitions[i])
	if !ok || len(statements) != 1 || statements[0].node != "CreateTrigStmt" || !statements[0].namesOK {
		return nil, unread
	}
	when := statements[0].tree.GetCreateTrigStmt().GetWhenClause()
	if when == nil {
		return nil, "it has no WHEN clause"
	}
	var clause []comparison
	if !facts.readClause(when, &clause) || len(clause) == 0 {
		return nil, unread
	}
	if !facts.textEquality {
		return nil, "the catalog holds an = of two texts, or a type named text, outside pg_catalog, so the census cannot read its WHEN clause's comparisons"
	}
	for j, events := range facts.events {
		if before := triggerRow | triggerBefore | triggerInsert; j != i && events&before == before {
			return nil, "the table's BEFORE INSERT trigger " + facts.triggers[j] + " can change the row its WHEN clause reads"
		}
	}
	return clause, ""
}

// readClause reads node, a WHEN clause or a part of one, into clause as triggerClause reads it,
// false where it is of any other form.
func (facts boundedTable) readClause(node *pg_query.Node, clause *[]comparison) bool {
	b := node.GetBoolExpr()
	switch {
	case b == nil:
		return facts.readComparison(node.GetAExpr(), clause, pg_query.A_Expr_Kind_AEXPR_OP, pg_query.A_Expr_Kind_AEXPR_NOT_DISTINCT)
	case !keyConjunctionFields.admits(b.ProtoReflect()):
		return false
	case b.GetBoolop() == pg_query.BoolExprType_NOT_EXPR:
		return len(b.GetArgs()) == 1 && facts.readComparison(b.GetArgs()[0].GetAExpr(), clause, pg_query.A_Expr_Kind_AEXPR_DISTINCT)
	}
	return b.GetBoolop() == pg_query.BoolExprType_AND_EXPR &&
		!slices.ContainsFunc(b.GetArgs(), func(arg *pg_query.Node) bool { return !facts.readClause(arg, clause) })
}

// readComparison reads expr, an = (equality) of one of kinds between a text column of NEW and a
// string constant, each bare or cast to text (asText), into clause; false for any other. The
// column is read as columnOf reads one qualified new: pg_get_triggerdef qualifies every column of
// a WHEN clause with new. or old., since Postgres refuses an unqualified one there as ambiguous
// between the two, so the one-part name columnOf also takes never comes.
func (facts boundedTable) readComparison(expr *pg_query.A_Expr, clause *[]comparison, kinds ...pg_query.A_Expr_Kind) bool {
	if !equality(expr) || !slices.Contains(kinds, expr.GetKind()) {
		return false
	}
	for _, sides := range [][2]*pg_query.Node{{expr.GetLexpr(), expr.GetRexpr()}, {expr.GetRexpr(), expr.GetLexpr()}} {
		column, isColumn := columnOf(asText(sides[0]), "new")
		if literal, ok := stringConstant(asText(sides[1]).GetAConst()); ok && isColumn && slices.Contains(facts.textColumns, column) {
			*clause = append(*clause, comparison{column: column, literal: literal})
			return true
		}
	}
	return false
}

// asText is node, or what node casts where it is a cast to text, pg_catalog's by either name;
// nil for a cast of any other form or to any other type.
func asText(node *pg_query.Node) *pg_query.Node {
	cast := node.GetTypeCast()
	if cast == nil {
		return node
	}
	typ, name := cast.GetTypeName(), []string(names(cast.GetTypeName().GetNames()))
	if !keyCastFields.admits(cast.ProtoReflect()) || !typeNameFields.admits(typ.ProtoReflect()) || len(typ.GetTypmods()) > 0 || len(typ.GetArrayBounds()) > 0 ||
		!slices.Equal(name, []string{"text"}) && !slices.Equal(name, []string{"pg_catalog", "text"}) {
		return nil
	}
	return cast.GetArg()
}

// stringConstant is the string c, a constant of a WHEN clause or of an inserted row, holds; ok
// false where aConst does not read c, and where c holds no string (a number, a bit string, a
// boolean or NULL).
func stringConstant(c *pg_query.A_Const) (string, bool) {
	if _, ok := aConst(c); !ok || c.GetSval() == nil {
		return "", false
	}
	return c.GetSval().GetSval(), true
}

// meetsClause is the number, from 1, of the first row of insert, a bounded write (boundedInsert),
// that makes no comparison of clause false, 0 where every row makes one false: a row makes one
// false by giving its column, by the insert's column list, a string constant of other bytes, which
// Postgres stores in a text column as it is. Any other value, a default and no column list do not.
func meetsClause(insert *pg_query.InsertStmt, clause []comparison) int {
	columns := make([]string, len(insert.GetCols()))
	for i, col := range insert.GetCols() {
		columns[i] = col.GetResTarget().GetName()
	}
	for row, values := range insert.GetSelectStmt().GetSelectStmt().GetValuesLists() {
		items := values.GetList().GetItems()
		if !slices.ContainsFunc(clause, func(c comparison) bool {
			at := slices.Index(columns, c.column)
			if at < 0 || at >= len(items) {
				return false
			}
			value, ok := stringConstant(items[at].GetAConst())
			return ok && value != c.literal
		}) {
			return row + 1
		}
	}
	return 0
}
