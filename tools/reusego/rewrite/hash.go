package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"reflect"
	"strings"
)

// DeclHashVersion is the first line of the text DeclHash hashes. Any change to what that text holds
// or to how it is written changes this line, so that hashes of two versions are never equal.
const DeclHashVersion = "go-decl-syntax/v1"

// DeclHash returns the hex SHA-256 of a declaration's syntax. The hashed text is the version, the
// import path of the declaration's package and the declaration's identity, one a line, and then the
// declaration as go/printer renders it with no comment and with every token on one line. So two
// declarations that differ only in comments, in formatting or in where they stand in a file have
// one hash, and any other difference gives another. Directives are comments, and are not in it.
//
// go/ast keeps some syntax only as whether a position is set: the ... of a call, the = of a type
// alias and the parentheses of a declaration group. The rendering therefore keeps whether each
// position is set, and drops where it is.
func DeclHash(importPath, identity string, decl ast.Decl) (string, error) {
	if strings.Contains(importPath+identity, "\n") {
		return "", fmt.Errorf("the import path %q or the identity %q holds a newline, which ends a part of the hashed text", importPath, identity)
	}
	var text bytes.Buffer
	text.WriteString(DeclHashVersion + "\n" + importPath + "\n" + identity + "\n")
	config := printer.Config{Mode: printer.RawFormat}
	if err := config.Fprint(&text, token.NewFileSet(), unplaced(reflect.ValueOf(decl)).Interface()); err != nil {
		return "", fmt.Errorf("render %s: %w", identity, err)
	}
	sum := sha256.Sum256(text.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

var (
	posType     = reflect.TypeFor[token.Pos]()
	commentType = reflect.TypeFor[*ast.CommentGroup]()
)

func unplaced(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	switch {
	case v.Type() == posType:
		if v.Interface().(token.Pos).IsValid() {
			out.SetInt(1)
		}
	case v.Type() == commentType:
	case v.Kind() == reflect.Pointer && !v.IsNil():
		out.Set(reflect.New(v.Type().Elem()))
		out.Elem().Set(unplaced(v.Elem()))
	case v.Kind() == reflect.Interface && !v.IsNil():
		out.Set(unplaced(v.Elem()))
	case v.Kind() == reflect.Slice && !v.IsNil():
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(unplaced(v.Index(i)))
		}
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).Name != "Obj" {
				out.Field(i).Set(unplaced(v.Field(i)))
			}
		}
	default:
		out.Set(v)
	}
	return out
}
