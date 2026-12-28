package rosterreads_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/rosterreads"
)

func TestARosterReadOutsideTheNamedFilesIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), rosterreads.Analyzer, "github.com/sjawhar/envoy/internal/dispatch/embedqueue")
}

func TestReadsSeesEachShapeOfARead(t *testing.T) {
	t.Parallel()
	for statement, want := range map[string]bool{
		"select sessions from route_roster":                                                   true,
		"select 1 from one left join public.route_roster r on true":                           true,
		`select 1 from "public"."route_roster"`:                                               true,
		"select (select jsonb_array_length(sessions) from route_roster), 0":                   true,
		"insert into route_roster (answered) values (true)":                                   false,
		"update route_roster set answered = false":                                            false,
		"select projects from route_roster_session_projects":                                  false,
		"the list is kept in route_roster":                                                    false,
		"delete from issues using route_roster where issues.key = route_roster.sessions->>0": true,
	} {
		if got := rosterreads.Reads(statement); got != want {
			t.Errorf("%q reads the roster: %t, want %t", statement, got, want)
		}
	}
}
