// Package sqlparse reads a SQL statement through libpg_query, PostgreSQL's own parser: the store's tests
// hold the answer of sqlclass.Inspect to this one. No server code imports it, since compiling
// libpg_query's WebAssembly module costs a process CPU time and memory.
package sqlparse

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"unicode/utf8"

	pgquery "github.com/wasilibs/go-pgquery/parser"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"
)

// Utility reports whether sql holds a statement other than a select, an insert, an update, a delete
// or a merge.
func Utility(sql string) (bool, error) {
	var tree struct {
		Stmts []struct{ Stmt map[string]struct{} }
	}
	parsed, err := pgquery.ParseToJSON(sql)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(parsed), &tree); err != nil {
		return false, fmt.Errorf("decode parse tree: %w", err)
	}
	for _, stmt := range tree.Stmts {
		for kind := range stmt.Stmt {
			switch kind {
			case "SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			default:
				return true, nil
			}
		}
	}
	return false, nil
}

// ClassOf is what sql does to rows, read from its parse tree. A text that does not parse is a Write,
// with the parser's error.
func ClassOf(sql string, function sqlclass.Function) (sqlclass.Class, error) {
	if !utf8.ValidString(sql) {
		return sqlclass.Write, errors.New("the statement is not valid UTF-8")
	}
	parsed, err := pgquery.ParseToJSON(sql)
	if err != nil {
		return sqlclass.Write, err
	}
	effects, err := readEffects([]byte(parsed), function)
	if err != nil {
		return sqlclass.Write, fmt.Errorf("read parse tree: %w", err)
	}
	return effects.class(), nil
}

type parsedEffects struct {
	write, copy, bookkeeping, lock bool
}

func (e parsedEffects) class() sqlclass.Class {
	switch {
	case e.write:
		return sqlclass.Write
	case e.copy:
		return sqlclass.Copy
	case e.bookkeeping:
		return sqlclass.Bookkeeping
	case e.lock:
		return sqlclass.Lock
	default:
		return sqlclass.Read
	}
}

type treeReader struct {
	*jsontext.Decoder
	parsedEffects
	function sqlclass.Function
}

type relation struct {
	Catalog string `json:"catalogname"`
	Schema  string `json:"schemaname"`
	Name    string `json:"relname"`
}

type stringNode struct {
	Value string `json:"sval"`
}

type nameNode struct{ String stringNode }

func readEffects(tree []byte, function sqlclass.Function) (parsedEffects, error) {
	r := treeReader{function: function, Decoder: jsontext.NewDecoder(bytes.NewBuffer(tree),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
	err := r.members(func(name string) error {
		if name != "stmts" {
			return r.SkipValue()
		}
		return r.elements(func() error {
			return r.members(func(name string) error {
				if name != "stmt" {
					return r.SkipValue()
				}
				return r.statement()
			})
		})
	})
	return r.parsedEffects, err
}

func (r *treeReader) open(want jsontext.Kind) error {
	start, err := r.ReadToken()
	if err == nil && start.Kind() != want {
		return fmt.Errorf("%v where %v belongs", start.Kind(), want)
	}
	return err
}

func (r *treeReader) members(read func(name string) error) error {
	if err := r.open('{'); err != nil {
		return err
	}
	for r.PeekKind() != '}' {
		name, err := r.ReadToken()
		if err != nil {
			return err
		}
		if err := read(name.String()); err != nil {
			return err
		}
	}
	_, err := r.ReadToken()
	return err
}

func (r *treeReader) elements(read func() error) error {
	if err := r.open('['); err != nil {
		return err
	}
	for r.PeekKind() != ']' {
		if err := read(); err != nil {
			return err
		}
	}
	_, err := r.ReadToken()
	return err
}

func (r *treeReader) value() error {
	switch r.PeekKind() {
	case '{':
		return r.members(r.member)
	case '[':
		return r.elements(r.value)
	default:
		return r.SkipValue()
	}
}

func (r *treeReader) member(name string) error {
	switch name {
	case "CommonTableExpr":
		return r.members(func(name string) error {
			if name != "ctequery" {
				return r.SkipValue()
			}
			return r.statement()
		})
	case "FuncCall":
		var function []nameNode
		err := r.node("funcname", &function)
		if len(function) == 0 {
			r.write = true
			return err
		}
		r.call(function[len(function)-1].String)
		return err
	case "ColumnRef":
		var fields []nameNode
		err := r.node("fields", &fields)
		for _, field := range fields[min(1, len(fields)):] {
			r.call(field.String)
		}
		return err
	case "A_Indirection":
		return r.members(func(name string) error {
			if name != "indirection" {
				return r.member(name)
			}
			return r.elements(func() error {
				return r.members(func(kind string) error {
					if kind != "String" {
						return r.member(kind)
					}
					var field stringNode
					err := jsonv2.UnmarshalDecode(r.Decoder, &field)
					r.call(field)
					return err
				})
			})
		})
	case "LockingClause":
		r.lock = true
	case "intoClause":
		r.write = true
	}
	return r.value()
}

func (r *treeReader) node(field string, value any) error {
	return r.members(func(name string) error {
		if name == field {
			return jsonv2.UnmarshalDecode(r.Decoder, value)
		}
		return r.member(name)
	})
}

func (r *treeReader) statement() error {
	return r.members(func(kind string) error {
		switch kind {
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			var target relation
			err := r.node("relation", &target)
			r.target(target)
			return err
		case "TruncateStmt":
			var targets []struct{ RangeVar relation }
			err := r.node("relations", &targets)
			for _, target := range targets {
				r.target(target.RangeVar)
			}
			r.write = r.write || len(targets) == 0
			return err
		case "CopyStmt":
			var from bool
			err := r.node("is_from", &from)
			r.copy = r.copy || from
			r.write = r.write || !from
			return err
		case "DeclareCursorStmt":
			return r.members(func(name string) error {
				switch name {
				case "query":
					return r.statement()
				case "options":
					var options int
					if err := jsonv2.UnmarshalDecode(r.Decoder, &options); err != nil {
						return err
					}
					r.write = r.write || options&0x20 != 0
					return nil
				default:
					return r.SkipValue()
				}
			})
		case "LockStmt":
			r.lock = true
		case "SelectStmt", "VariableShowStmt", "VariableSetStmt", "FetchStmt", "ClosePortalStmt":
		default:
			r.write = true
		}
		return r.value()
	})
}

func (r *treeReader) call(function stringNode) {
	switch sqlclass.Call(function.Value, r.function) {
	case sqlclass.Write:
		r.write = true
	case sqlclass.Lock:
		r.lock = true
	}
}

func (r *treeReader) target(target relation) {
	inPublic := target.Catalog == "" && (target.Schema == "" || target.Schema == "public")
	if inPublic && sqlclass.IsBookkeepingTable(target.Name) {
		r.bookkeeping = true
	} else {
		r.write = true
	}
}
