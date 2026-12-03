package api

import (
	"reflect"
	"strings"
)

// The rule this file's query-key walk held, that every query key a file reads is named by the
// parameters of the routes it serves, is the code-rule analyzer querykeys
// (internal/lint/querykeys). The helpers below stay for the tests of no_reach_test.go, which still
// call them.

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
