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

// typeName refuses a type name that resolves, under the session's search_path, to a domain or to an
// array of one (readDomain), in any schema. A type taken from a column (%TYPE) is not read.
// PostgreSQL resolves a catalog-qualified name only in its own database, where it is the name
// without its catalog.
func (w *writeReader) typeName(n *pg.TypeName) error {
	name := qualifiedName(n.GetNames())
	if n.GetPctType() || name.name == "" {
		return nil
	}
	domain, err := w.readDomain(name.quoted() + strings.Repeat("[]", len(n.GetArrayBounds())))
	if err != nil || !domain.found() {
		return err
	}
	return domainRefusal("use", domain.name)
}

// readDeclarations judges, in mode, the type of each variable of stmt's body where the body is in
// PL/pgSQL: each variable the body declares, FOUND, and each parameter, whose type the statement's
// own parameters name too. A type is judged as a type name of a statement is (typeName), so a
// variable of a domain, or of an array of one, is refused.
func (w *writeReader) readDeclarations(stmt *pg.Node, source string, mode sqlMode) error {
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
		typ, err := declaredType(text)
		if err != nil {
			return fmt.Errorf("cannot read the type of PL/pgSQL variable %v: %w", variable["refname"], err)
		}
		if typ == nil {
			continue
		}
		if err := w.walk(typ.ProtoReflect(), mode); err != nil {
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

// declaredType is the type that the text of a PL/pgSQL variable's declaration names, as PostgreSQL
// reads it: as the type of SELECT NULL::<text> (parseTypeString). It is nil where the text takes the
// type of a column or a relation (%TYPE, %ROWTYPE), which the parser keeps as written.
func declaredType(text string) (*pg.TypeName, error) {
	scan, err := pgquery.Scan(text)
	if err != nil {
		return nil, err
	}
	for _, token := range scan.Tokens {
		if token.Token == pg.Token_ASCII_37 { // %
			return nil, nil
		}
	}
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
