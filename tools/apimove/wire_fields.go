package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

func (f *fragmentRewrite) preserveFieldVisibility(field *ast.Field) {
	ids := field.Names
	if len(ids) == 0 {
		if id := embeddedFieldIdent(field.Type); id != nil {
			ids = []*ast.Ident{id}
		}
	}
	var promoted *types.Var
	public := false
	for _, id := range ids {
		obj, ok := f.p.info.Defs[id].(*types.Var)
		if !ok || !obj.IsField() {
			continue
		}
		if obj.Exported() {
			public = true
		} else if ast.IsExported(f.renamed(obj)) {
			promoted = obj
		}
	}
	if promoted == nil {
		return
	}
	if public {
		f.err = fmt.Errorf("separate public and private fields before exporting %s", promoted.Name())
		return
	}
	tag := ""
	if field.Tag != nil {
		var err error
		tag, err = strconv.Unquote(field.Tag.Value)
		if err != nil {
			f.err = fmt.Errorf("read struct tag for %s: %w", promoted.Name(), err)
			return
		}
	}
	// JSON already reads the public members of an anonymous struct, including a pointer to one.
	shape := types.Unalias(promoted.Type()).Underlying()
	if ptr, ok := shape.(*types.Pointer); ok {
		shape = types.Unalias(ptr.Elem()).Underlying()
	}
	_, embeddedStruct := shape.(*types.Struct)
	tag, err := privateFieldTag(tag, promoted.Embedded() && embeddedStruct)
	if err != nil {
		f.err = fmt.Errorf("preserve struct tag for %s: %w", promoted.Name(), err)
		return
	}
	quoted := strconv.Quote(tag)
	if !strings.ContainsAny(tag, "`\r\n") {
		quoted = "`" + tag + "`"
	}
	if field.Tag == nil {
		f.edit(field.Type.End(), field.Type.End(), " "+quoted)
	} else {
		f.edit(field.Tag.Pos(), field.Tag.End(), quoted)
	}
}

func embeddedFieldIdent(expr ast.Expr) *ast.Ident {
	for {
		switch t := ast.Unparen(expr).(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		case *ast.SelectorExpr:
			return t.Sel
		case *ast.Ident:
			return t
		default:
			return nil
		}
	}
}

func privateFieldTag(tag string, embeddedStruct bool) (string, error) {
	var parts []string
	foundJSON := false
	for rest := strings.TrimLeft(tag, " "); rest != ""; rest = strings.TrimLeft(rest, " ") {
		key, value, ok := strings.Cut(rest, ":")
		if !ok || key == "" || strings.ContainsAny(key, " \t\r\n\"") || !strings.HasPrefix(value, `"`) {
			return "", fmt.Errorf("invalid tag %q", tag)
		}
		quoted, err := strconv.QuotedPrefix(value)
		if err != nil {
			return "", err
		}
		rest = value[len(quoted):]
		if key == "dispatch" {
			return "", fmt.Errorf("dispatch tag already exists")
		}
		if key == "json" {
			foundJSON = true
		}
		if !embeddedStruct {
			switch key {
			case "json", "yaml", "form", "schema":
				quoted = `"-"`
			}
		}
		parts = append(parts, key+":"+quoted)
	}
	if !embeddedStruct && !foundJSON {
		parts = append(parts, `json:"-"`)
	}
	parts = append(parts, `dispatch:"private"`)
	return strings.Join(parts, " "), nil
}
