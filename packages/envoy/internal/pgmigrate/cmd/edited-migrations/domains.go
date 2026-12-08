package main

import (
	"fmt"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
)

// An added migration creates and alters no domain and uses none, creates no base type, and creates
// no range type that names a CANONICAL or SUBTYPE_DIFF function. PostgreSQL runs a domain's check,
// and the input function of its base type, wherever it makes a value of the domain: a column, a
// function's result, a PL/pgSQL variable, an argument and a conversion; and it uses a domain's
// default wherever a value of the domain is omitted. It runs a type's own functions wherever it
// makes, prints or compares a value of the type. No reading of a migration can list those places,
// and no class of built-in is safe to admit there, so each such statement is refused, naming the
// domain or the type. An enum, a composite type and a range type that names neither function pass
// under the owner rules.

// noDomain is why a statement that creates, alters or uses a domain is refused.
const noDomain = "an added migration creates, alters and uses no domain: PostgreSQL runs a domain's check, and its base type's input function, wherever it makes a value of the domain, and no reading of a migration can list those places"

// noBaseType is why CREATE TYPE of a base type, or of the shell that one completes, is refused.
const noBaseType = "an added migration creates no base type: PostgreSQL runs the input and output functions a base type names wherever it makes or prints a value of the type"

// domainRefusal refuses action on the domain name, whoever owns it.
func domainRefusal(action string, name relation) error {
	return fmt.Errorf("cannot %s domain %q: %s", action, name, noDomain)
}

// createRange checks CREATE TYPE … AS RANGE: a range type that names a CANONICAL or a SUBTYPE_DIFF
// function is refused, since PostgreSQL runs it on values of the type, and any other is created
// under the owner rules.
func (w *writeReader) createRange(n *pg.CreateRangeStmt) error {
	name := qualifiedName(n.TypeName)
	for _, param := range n.Params {
		if p := strings.ToLower(param.GetDefElem().GetDefname()); p == "canonical" || p == "subtype_diff" {
			return fmt.Errorf("cannot create range type %q with a %s function: an added migration creates no range type that names a CANONICAL or SUBTYPE_DIFF function, which PostgreSQL runs on values of the type", name, p)
		}
	}
	return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, name, true)
}

// typeRef is a type as a statement or a PL/pgSQL declaration names it, as the catalog reads it
// (catalog.domain) under the session's search_path: by its name (to_regtype), or as the type of a
// relation's column (%TYPE) or the row type of a relation (%ROWTYPE), by the relation's name
// (to_regclass).
type typeRef struct{ name, relation, column string }

// domainUse is the first domain that a type reaches (catalog.domain), the zero relation for none,
// and, where the type is built on the domain and is not the domain itself, the type, as PostgreSQL
// formats it.
type domainUse struct {
	domain  relation
	through string
}

// typeRefOf is the type that n names: by its name and its array bounds, or, with %TYPE, as the type
// of a column (columnType). PostgreSQL resolves a catalog-qualified name only in its own database,
// where it is the name without its catalog. It is false where n names no type PostgreSQL resolves.
func typeRefOf(n *pg.TypeName) (typeRef, bool) {
	if n.GetPctType() {
		return columnType(n.GetNames())
	}
	name := qualifiedName(n.GetNames())
	if name.name == "" {
		return typeRef{}, false
	}
	return typeRef{name: name.quoted() + strings.Repeat("[]", len(n.GetArrayBounds()))}, true
}

// columnType is the type of the column that the last of names names, of the relation that the
// others name, as %TYPE reads it. It is false for fewer than two names or more than four, which
// PostgreSQL refuses, and for one name in PL/pgSQL, which is a variable of the body.
func columnType(names []*pg.Node) (typeRef, bool) {
	if len(names) < 2 || len(names) > 4 {
		return typeRef{}, false
	}
	relation := qualifiedName(names[:len(names)-1])
	return typeRef{relation: relation.quoted(), column: names[len(names)-1].GetString_().GetSval()}, true
}

// typeName refuses a type name that names a domain, or a type built on one (checkType).
func (w *writeReader) typeName(n *pg.TypeName) error {
	ref, ok := typeRefOf(n)
	if !ok {
		return nil
	}
	return w.checkType(ref)
}

// checkType refuses a type that is a domain, or is built on one, in any schema, information_schema
// included (readDomain): through the element type of an array, a field of a composite type, a
// table's or a view's row type among them, the subtype of a range or the range of a multirange.
// The refusal names the domain and the type built on it.
func (w *writeReader) checkType(ref typeRef) error {
	use, err := w.readDomain(ref)
	if err != nil || use.domain.name == "" {
		return err
	}
	if use.through != "" {
		return fmt.Errorf("cannot use domain %q through type %q: %s", use.domain, use.through, noDomain)
	}
	return domainRefusal("use", use.domain)
}

// readDeclarations judges the type of each variable of stmt's body where the body is in PL/pgSQL:
// each variable the body declares, FOUND, and each parameter, whose type the statement's own
// parameters name too. Each type is judged as a type of a statement is (checkType), so a variable
// of a domain, or of a type built on one, is refused.
func (w *writeReader) readDeclarations(stmt *pg.Node, source string) error {
	if !plpgsqlBody(stmt) {
		return nil
	}
	function, err := sqltree.ParsePLpgSQLFunction(source)
	if err != nil {
		return err
	}
	datums, _ := function["datums"].([]any)
	for _, datum := range datums {
		entry, _ := datum.(map[string]any)
		variable, _ := entry["PLpgSQL_var"].(map[string]any)
		datatype, _ := variable["datatype"].(map[string]any)
		declared, _ := datatype["PLpgSQL_type"].(map[string]any)
		text, ok := declared["typname"].(string)
		if !ok {
			continue
		}
		ref, ok, err := declaredRef(text)
		if err != nil {
			return fmt.Errorf("cannot read the type of PL/pgSQL variable %v: %w", variable["refname"], err)
		}
		if !ok {
			continue
		}
		if err := w.checkType(ref); err != nil {
			return err
		}
	}
	return nil
}

// plpgsqlBody reports whether stmt, a CREATE FUNCTION or a DO, holds a body in PL/pgSQL, as
// catalogstore.WalkBody reads its language.
func plpgsqlBody(stmt *pg.Node) bool {
	if fn := stmt.GetCreateFunctionStmt(); fn != nil {
		language, _, _ := sqltree.FunctionBody(fn)
		return fn.SqlBody == nil && language == "plpgsql"
	}
	language := "plpgsql"
	for _, option := range stmt.GetDoStmt().GetArgs() {
		if opt := option.GetDefElem(); opt.GetDefname() == "language" {
			language = opt.GetArg().GetString_().GetSval()
		}
	}
	return language == "plpgsql"
}

// declaredRef is the type that the text of a PL/pgSQL variable's declaration names, which the parser
// keeps as written, as PostgreSQL reads it: a type name as the type of SELECT NULL::<text>
// (parseTypeString), <relation>.<column>%TYPE as the column's type (columnType), and
// <relation>%ROWTYPE as the relation's row type. An array of either reaches the domain its element
// reaches, so the array decoration after them is not read. It is false for a variable's %TYPE.
func declaredRef(text string) (typeRef, bool, error) {
	scan, err := pgquery.Scan(text)
	if err != nil {
		return typeRef{}, false, err
	}
	for i, token := range scan.Tokens {
		if token.Token != pg.Token_ASCII_37 { // %
			continue
		}
		if i+1 == len(scan.Tokens) {
			return typeRef{}, false, fmt.Errorf("%q names no type", text)
		}
		named, err := castType(text[:token.Start])
		if err != nil {
			return typeRef{}, false, fmt.Errorf("%q names no type: %w", text, err)
		}
		next := scan.Tokens[i+1]
		switch strings.ToLower(text[next.Start:next.End]) {
		case "type":
			ref, ok := columnType(named.GetNames())
			return ref, ok, nil
		case "rowtype":
			relation := qualifiedName(named.GetNames())
			return typeRef{relation: relation.quoted()}, relation.name != "", nil
		}
		return typeRef{}, false, fmt.Errorf("%q names no type", text)
	}
	typ, err := castType(text)
	if err != nil {
		return typeRef{}, false, err
	}
	ref, ok := typeRefOf(typ)
	return ref, ok, nil
}

// castType is the type that text names as the type of SELECT NULL::<text>.
func castType(text string) (*pg.TypeName, error) {
	tree, err := pgquery.Parse("SELECT NULL::" + text)
	if err != nil {
		return nil, err
	}
	if len(tree.Stmts) == 1 {
		if targets := tree.Stmts[0].Stmt.GetSelectStmt().GetTargetList(); len(targets) == 1 {
			if cast := targets[0].GetResTarget().GetVal().GetTypeCast(); cast != nil {
				return cast.TypeName, nil
			}
		}
	}
	return nil, fmt.Errorf("%q names no type", text)
}
