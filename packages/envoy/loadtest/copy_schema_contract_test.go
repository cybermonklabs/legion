package main

import (
	"slices"
	"strings"
	"testing"
)

func TestCopySchemaContractNamesEachMissingOrChangedDependency(t *testing.T) {
	t.Parallel()
	want := copySchemaContract{
		Tables: map[string]copySchemaTable{"issues": {Kind: "r"}},
		Columns: map[string]copySchemaColumn{"issues.key": {Type: "text", NotNull: true}},
		Triggers: map[string]copySchemaTrigger{"issues.keep": {Enabled: "A", Definition: "CREATE TRIGGER keep", Function: "keep()"}},
		Functions: map[string]copySchemaFunction{"keep()": {Definition: "CREATE FUNCTION keep"}},
		Constraints: map[string]copySchemaDefinition{"issues.positive": {Definition: "CHECK (number > 0)"}},
	}
	got := copySchemaContract{
		Tables: map[string]copySchemaTable{"issues": {Kind: "r"}},
		Columns: map[string]copySchemaColumn{"issues.key": {Type: "integer"}},
		Triggers: map[string]copySchemaTrigger{"issues.keep": {Enabled: "D", Definition: "CREATE TRIGGER keep", Function: "keep()"}},
		Functions: map[string]copySchemaFunction{"keep()": {Definition: "CREATE FUNCTION keep wrong"}},
	}
	failures := compareCopySchema(want, got)
	for _, required := range []string{"column issues.key", "trigger issues.keep", "function keep()", "constraint issues.positive"} {
		if !slices.ContainsFunc(failures, func(s string) bool { return strings.Contains(s, required) }) {
			t.Errorf("the schema guard returned %v without naming %s", failures, required)
		}
	}
	if failures := compareCopySchema(want, want); len(failures) != 0 {
		t.Errorf("the exact supported schema was refused: %v", failures)
	}
}

func TestCopySchemaContractRefusesUnrecordedColumnsAndTriggers(t *testing.T) {
	t.Parallel()
	want := copySchemaContract{Tables: map[string]copySchemaTable{"issues": {Kind: "r"}}}
	got := copySchemaContract{
		Tables: map[string]copySchemaTable{"issues": {Kind: "r"}},
		Columns: map[string]copySchemaColumn{"issues.private_note": {Type: "text"}},
		Triggers: map[string]copySchemaTrigger{"issues.rewrite": {Enabled: "O", Definition: "CREATE TRIGGER rewrite"}},
	}
	failures := compareCopySchema(want, got)
	for _, required := range []string{"column issues.private_note", "trigger issues.rewrite"} {
		if !slices.ContainsFunc(failures, func(s string) bool { return strings.Contains(s, required) }) {
			t.Errorf("the schema guard accepted an unreviewed dependency %s: %v", required, failures)
		}
	}
}
