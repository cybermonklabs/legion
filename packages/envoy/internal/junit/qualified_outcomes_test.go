package junit

import (
	"slices"
	"strings"
	"testing"
)

func TestQualifiedOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attributes, child, status, rejected string
	}{
		{name: "bare", status: "PASSED"},
		{name: "unqualified_executed", attributes: `executed="false"`, rejected: "executed"},
		{name: "foreign_executed", attributes: `x:executed="false"`, rejected: "executed"},
		{name: "foreign_enabled", attributes: `x:enabled="false"`, rejected: "enabled"},
		{name: "foreign_outcome", attributes: `x:outcome="skipped"`, rejected: "outcome"},
		{name: "foreign_state", attributes: `x:state="notrun"`, rejected: "state"},
		{name: "foreign_disabled", attributes: `x:disabled="true"`, status: "SKIPPED"},
		{name: "foreign_skipped", child: `<x:skipped/>`, status: "SKIPPED"},
		{name: "foreign_disabled_child", child: `<x:disabled/>`, status: "SKIPPED"},
		{name: "foreign_error", child: `<x:Error/>`, status: "FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := `<testsuite xmlns:x="urn:other"><testcase name="first"/><testcase name="outcome" ` + tc.attributes + `>` + tc.child + `</testcase></testsuite>`
			cases, err := Parse([]byte(report))
			if tc.rejected != "" {
				if err == nil || !strings.Contains(err.Error(), tc.rejected) || len(cases) != 0 {
					t.Fatalf("Parse = %v, %v; want refusal of %q and no cases", cases, err, tc.rejected)
				}
				return
			}
			want := []Case{{Name: "first", Status: "PASSED"}, {Name: "outcome", Status: tc.status}}
			if err != nil || !slices.Equal(cases, want) {
				t.Fatalf("Parse = %v, %v; want %v", cases, err, want)
			}
		})
	}
}

func TestQualifiedSuiteOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attributes, rejected string
	}{
		{name: "unsupported_outcome", attributes: `x:state="notrun"`, rejected: "state"},
		{name: "invalid_count", attributes: `x:disabled="true"`, rejected: "disabled"},
		{name: "valid_counts", attributes: `x:disabled="0" x:skipped="0"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := `<testsuite xmlns:x="urn:other" ` + tc.attributes + `><testcase name="case"/></testsuite>`
			cases, err := Parse([]byte(report))
			if tc.rejected != "" {
				if err == nil || !strings.Contains(err.Error(), tc.rejected) || len(cases) != 0 {
					t.Fatalf("Parse = %v, %v; want refusal of suite attribute %q and no cases", cases, err, tc.rejected)
				}
				return
			}
			want := []Case{{Name: "case", Status: "PASSED"}}
			if err != nil || !slices.Equal(cases, want) {
				t.Fatalf("Parse = %v, %v; want %v", cases, err, want)
			}
		})
	}
}
