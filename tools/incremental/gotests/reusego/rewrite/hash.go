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
const DeclHashVersion = "go-decl-syntax/v2"

// DeclHash returns the hex SHA-256 of a declaration's syntax. The hashed text is the version, the
// import path of the declaration's package and the declaration's identity, one a line, then each
// of the directives that decide how the declaration is compiled, one a line, and then the
// declaration as go/printer renders it with no comment and with every token on one line. So two
// declarations that differ only in prose comments, in formatting or in where they stand in a file
// have one hash, and any other difference gives another. A variable is given as a declaration of
// its own specification alone, so the group it stands in and the variables beside it are no part of
// its text.
//
// The directives are those written between the declaration before it and its own end, and those above
// the package clause, where a file's build constraint stands, in source order. go generate alone
// reads //go:generate, and what it writes is source of its own, so that one is prose here.
//
// A directive is in the text because the compiler reads it: //go:noinline, //go:norace and a
// build constraint change what a declaration does without changing a token of it, and a test that
// ran the declaration has to run again when one is added or removed.
//
// go/ast keeps some syntax only as whether a position is set: the ... of a call, the = of a type
// alias and the parentheses of a declaration group. The rendering therefore keeps whether each
// position is set, and drops where it is.
func DeclHash(importPath, identity string, directives []string, decl ast.Decl) (string, error) {
	for _, part := range append([]string{importPath, identity}, directives...) {
		if strings.Contains(part, "\n") {
			return "", fmt.Errorf("the part %q of the hashed text of %s holds a newline, which ends a part of it", part, identity)
		}
	}
	var text bytes.Buffer
	text.WriteString(DeclHashVersion + "\n" + importPath + "\n" + identity + "\n")
	for _, directive := range directives {
		text.WriteString(directive + "\n")
	}
	text.WriteString("\n")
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
