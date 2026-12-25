// Package api writes legion_fences outside legion.RaiseFence in each shape the rule refuses.
package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
)

// seedFence is the plant: a write of the fence beside the read.
func seedFence(query func(string, ...any)) {
	query(`select epoch from legion_fences where project_key = $1`)     // allowed: a read
	_ = "insert into legion_fences (project_key, epoch) values ($1, 1)" // want `^fencewriter: a write of legion_fences outside legion\.RaiseFence \(internal/dispatch/legion/fence\.go\): "insert into legion_fences \(project_key, epoch\) values \(\$1, 1\)"\. Raise a fence through legion\.RaiseFence instead`
}

// names holds a write under each name and each shape a statement gives the table, each reported,
// and a statement of each shape that is no write of the table, which the rule allows.
func names(query func(string, ...any)) {
	query(`INSERT INTO public.legion_fences (project_key) values ($1)`)                   // want `^fencewriter: a write of legion_fences outside`
	query(`insert into "legion_fences" (project_key) values ($1)`)                        // want `^fencewriter: a write of legion_fences outside`
	query(`merge into legion_fences using x on true when matched then do nothing`)        // want `^fencewriter: a write of legion_fences outside`
	query(`merge into only legion_fences using x on true when matched then do nothing`)   // want `^fencewriter: a write of legion_fences outside`
	query(`copy legion_fences from stdin`)                                                // want `^fencewriter: a write of legion_fences outside`
	query(`update legion_fences set epoch = 3`)                                           // want `^fencewriter: a write of legion_fences outside`
	query(`update only legion_fences set epoch = 3`)                                      // want `^fencewriter: a write of legion_fences outside`
	query(`delete from legion_fences where project_key = $1`)                             // want `^fencewriter: a write of legion_fences outside`
	query(`delete from only legion_fences where project_key = $1`)                        // want `^fencewriter: a write of legion_fences outside`
	query(`update "public".legion_fences set epoch = 3`)                                  // want `^fencewriter: a write of legion_fences outside`
	query(`update public."legion_fences" set epoch = 3`)                                  // want `^fencewriter: a write of legion_fences outside`
	query(`update "public"."legion_fences" set epoch = 3`)                                // want `^fencewriter: a write of legion_fences outside`
	query(`truncate legion_fences`)                                                       // want `^fencewriter: a write of legion_fences outside`
	query(`truncate table request_keys, legion_fences`)                                   // want `^fencewriter: a write of legion_fences outside`
	query(`truncate request_keys, only legion_fences`)                                    // want `^fencewriter: a write of legion_fences outside`
	query(`truncate request_keys *, legion_fences`)                                       // want `^fencewriter: a write of legion_fences outside`
	query(`insert into legion_fences_archive (project_key) values ($1)`)                  // allowed: another table whose name starts the same way
	query(`select coalesce((select epoch from legion_fences where project_key = $1), 0)`) // allowed: a read
	query("insert into " + fenceTable() + " (project_key) values ($1)")                   // allowed: a table name built at run time is beyond the rule
}

// fenceTable is the table's name, as a call returns it at run time.
func fenceTable() string { return "legion_fences" }

// An identifier that names the table, which the rule reports, and one that names another table.
var (
	fences = pgx.Identifier{"legion_fences"}         // want `^fencewriter: a pgx\.Identifier naming legion_fences, which a CopyFrom writes rows into, outside legion\.RaiseFence`
	others = pgx.Identifier{"legion_fences_archive"} // allowed: an identifier naming another table
)

// fenceWrite is the rule's own pattern, its words apart by \s+.
var fenceWrite = regexp.MustCompile(`\b(?:insert\s+into|update)\s+legion_fences\b`) // allowed: the pattern folds to no write of the table
