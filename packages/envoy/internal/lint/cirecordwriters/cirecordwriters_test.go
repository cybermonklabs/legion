package cirecordwriters_test

import (
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/cirecordwriters"
)

// A write of a CI record table outside its writers is reported: in a constant (the plant), in any
// case and whitespace, built from a constant, a CopyFrom's pgx.Identifier, and a table a writer may
// not write. Each writer's own writes, a test file's, another table's, a read and a bare name are
// not.
func TestAWriteOutsideTheIntakeIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), cirecordwriters.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/delivery")
}

// WritesIn reads every shape of a write the rule refuses, and no read, no other table and no
// sentence that names a table.
func TestWritesInReadsEachShapeOfAWrite(t *testing.T) {
	t.Parallel()
	for statement, want := range map[string][]string{
		"update ci_check_runs set gone = true where check_run_id = $1":                                       {"ci_check_runs"},
		"insert into public.ci_event_parked (stream_epoch) values ($1)":                                      {"ci_event_parked"},
		"delete from ci_event_gaps where stream_epoch = $1":                                                  {"ci_event_gaps"},
		"truncate table ci_event_positions, ci_event_projections":                                            {"ci_event_positions", "ci_event_projections"},
		"copy ci_check_runs from stdin":                                                                      {"ci_check_runs"},
		"merge into ci_check_runs using src on false when not matched then insert (check_run_id) values (1)": {"ci_check_runs"},
		`update "ci_check_runs" set gone = true`:                                                             {"ci_check_runs"},
		`insert into public."ci_event_gaps" (stream_epoch) values ($1)`:                                      {"ci_event_gaps"},
		`delete from "public"."ci_event_parked" where stream_epoch = $1`:                                     {"ci_event_parked"},
		`truncate "ci_event_positions", public."ci_event_projections"`:                                       {"ci_event_positions", "ci_event_projections"},
		"with pending as (delete from ci_event_held where delivery_id = $1) delete from applied_deliveries":  {"ci_event_held"},
		`merge into "ci_check_runs_archive" using src on false when matched then delete`:                     nil,
		"ci_check_runs": nil,
		"select * from ci_check_runs where check_run_id = $1 for update":                           nil,
		"insert into ci_check_runs_archive (x) values (1)":                                         nil,
		"ci_check_runs is the record of check runs":                                                nil,
		"insert into applied_deliveries (delivery_id) values ($1) on conflict do update set x = 1": nil,
	} {
		if got := cirecordwriters.WritesIn(statement); !slices.Equal(got, want) {
			t.Errorf("%q writes %v, want %v", statement, got, want)
		}
	}
}
