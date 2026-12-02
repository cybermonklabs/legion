package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"
)

// The rule this file's query-key walk held, that every query key a file reads is named by the
// parameters of the routes it serves, is the code-rule analyzer querykeys
// (internal/lint/querykeys). The helpers below stay for the tests that still call them:
// queryTagsOf and tagsOf for no_reach_test.go, goFilesOfThisPackage for search_record_test.go and
// comment_mention_lock_sites_test.go, and parseAPIFile for delivery_live_issue_facts_test.go.

// queryTagsOf answers the query keys one parameters struct names.
func queryTagsOf(params any) []string { return tagsOf(params, "query") }

// tagsOf answers the name each field of a struct carries under one tag, without the options a
// json tag may add after a comma. A value that is no struct names nothing.
func tagsOf(value any, tag string) []string {
	if value == nil {
		return nil
	}
	structure := reflect.TypeOf(value)
	if structure.Kind() != reflect.Struct {
		return nil
	}
	var keys []string
	for index := range structure.NumField() {
		name, tagged := structure.Field(index).Tag.Lookup(tag)
		if name, _, _ = strings.Cut(name, ","); tagged && name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

func goFilesOfThisPackage(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read this package's directory: %v", err)
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, name)
	}
	return files
}

func parseAPIFile(t *testing.T, path string) *ast.File {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return parsed
}
