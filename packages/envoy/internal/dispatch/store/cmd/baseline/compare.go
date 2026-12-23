package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type finding struct {
	check, text string
}

// outcome is what a half of the proof found: the name of each check that ran, in the order it
// ran, and the findings of those checks.
type outcome struct {
	ran      []string
	findings []finding
}

// step is a check of a half: its name, which its findings carry, and its comparison, which answers
// an error where it could not read what it compares.
type step struct {
	name string
	run  func() ([]finding, error)
}

// check runs name's comparison, run, and records the check as run, with its findings. Where run
// answers an error, it records nothing and answers the error.
func (o *outcome) check(name string, run func() ([]finding, error)) error {
	found, err := run()
	if err != nil {
		return err
	}
	o.ran = append(o.ran, name)
	o.findings = append(o.findings, found...)
	return nil
}

// checks runs each of steps through check, in order. It stops at the first error, which it
// answers, and after a failed migration or varying check: a database a migration failed on holds
// nothing to compare, and two replays that differ in more than cells name no varying cell for a
// later check to set aside.
func (o *outcome) checks(steps []step) error {
	for _, s := range steps {
		if err := o.check(s.name, s.run); err != nil {
			return err
		}
		if (s.name == "migration" || s.name == "varying") && slices.ContainsFunc(o.findings, func(f finding) bool { return f.check == s.name }) {
			return nil
		}
	}
	return nil
}

// migrationFailed is the migration check's finding of migrated, the error of the migration what
// says, or none where migrated is nil.
func migrationFailed(migrated error, what string) ([]finding, error) {
	if migrated == nil {
		return nil, nil
	}
	return []finding{{"migration", fmt.Sprintf("%s: %v", what, migrated)}}, nil
}

func checkKinds(ctx context.Context, labelled [][2]string, varying map[column][]key, found map[column]varyingKind) ([]finding, error) {
	var findings []finding
	for _, database := range labelled {
		for _, c := range sortedColumns(varying) {
			k, ok := found[c]
			if !ok {
				continue
			}
			held, err := checkKind(ctx, database[1], database[0], c, k, varying[c])
			if err != nil {
				return nil, fmt.Errorf("%s in %s: %w", c, database[0], err)
			}
			findings = append(findings, held...)
		}
	}
	return findings, nil
}

// varyingCells is what a half's varying and kind checks read off two databases one runner
// migrated from empty, for the checks after them: the cells that differ, and each column's kind.
type varyingCells struct {
	varying map[column][]key
	found   map[column]varyingKind
}

// varyingAndKinds are the varying check over first and second (varyingColumns), which a difference
// in more than cells fails, and the kind check over migrations (kindsOf), whose records it logs;
// each sets its part of the varyingCells it answers.
func varyingAndKinds(ctx context.Context, log io.Writer, first, second string, migrations []pgmigrate.Migration) (*varyingCells, []step) {
	cells := &varyingCells{}
	return cells, []step{
		{"varying", func() ([]finding, error) {
			varying, problem, err := varyingColumns(ctx, first, second)
			if err != nil {
				return nil, err
			}
			cells.varying = varying
			if problem != "" {
				return []finding{{"varying", problem}}, nil
			}
			return nil, nil
		}},
		{"kind", func() ([]finding, error) {
			found, records, problems := kindsOf(migrations, cells.varying)
			cells.found = found
			for _, record := range records {
				_, _ = fmt.Fprintln(log, record)
			}
			var findings []finding
			for _, problem := range problems {
				findings = append(findings, finding{"kind", problem.Error()})
			}
			return findings, nil
		}},
	}
}

// catalogChecks are the extensions, indexes and sequences checks over one read of each catalog
// (compare, compareCatalogs), each with its own of compare's findings, and the indexes check with
// use's, the comparison of the indexes that have indcheckxmin (compareIndexUse).
func catalogChecks(compare, use func() ([]finding, error)) []step {
	var catalogs []finding
	of := func(check string) []finding {
		return slices.DeleteFunc(slices.Clone(catalogs), func(f finding) bool { return f.check != check })
	}
	return []step{
		{"extensions", func() ([]finding, error) {
			var err error
			catalogs, err = compare()
			return of("extensions"), err
		}},
		{"indexes", func() ([]finding, error) {
			held, err := use()
			return append(of("indexes"), held...), err
		}},
		{"sequences", func() ([]finding, error) { return of("sequences"), nil }},
	}
}

// compareHistory holds B, a database this binary's runner migrated over the source commit's files
// and baseline, to A1 and A2, two its source commit's runner migrated, in the order of
// historyChecks.
func compareHistory(ctx context.Context, log io.Writer, a1, a2, b string, bMigrated error, source []pgmigrate.Migration, baseline pgmigrate.Migration) (outcome, error) {
	cells, kinds := varyingAndKinds(ctx, log, a1, a2, source)
	steps := append([]step{
		{"coverage", func() ([]finding, error) { return checkCoverage(source, baseline), nil }},
		{"migration", func() ([]finding, error) {
			return migrationFailed(bMigrated, "this binary's runner did not migrate B over the source commit's files and the baseline")
		}},
	}, kinds...)
	steps = append(steps,
		step{"assertion", func() ([]finding, error) {
			return checkKinds(ctx, [][2]string{{"A1", a1}, {"B", b}}, cells.varying, cells.found)
		}},
		step{"rows", func() ([]finding, error) { return compareRows(ctx, "A1", a1, "B", b, cells.varying) }},
		step{"schema", func() ([]finding, error) { return compareSchemas(ctx, log, "A1", a1, "B", b) }},
	)
	steps = append(steps, catalogChecks(
		func() ([]finding, error) { return compareCatalogs(ctx, "A1", a1, "B", b, inOIDOrder) },
		func() ([]finding, error) { return compareIndexUse(ctx, "B", b, "A1", a1) },
	)...)
	steps = append(steps, step{"versions", func() ([]finding, error) { return compareHistoryVersions(ctx, log, a1, b, baseline) }})
	var o outcome
	err := o.checks(steps)
	return o, err
}

// compareUpgrade holds C, a database the newest baseline's release migrated (C0, its version rows)
// and this binary then migrated, to the first of fresh1 and fresh2, two this binary migrated from
// empty, in the order of upgradeChecks.
func compareUpgrade(ctx context.Context, log io.Writer, c string, c0 versionRows, cMigrated error, fresh1, fresh2 string, source []pgmigrate.Migration, baseline pgmigrate.Migration, head []pgmigrate.Migration) (outcome, error) {
	cells, kinds := varyingAndKinds(ctx, log, fresh1, fresh2, head)
	steps := append([]step{
		{"coverage", func() ([]finding, error) { return checkCoverage(source, baseline), nil }},
		{"plan", func() ([]finding, error) {
			recorded := map[int]bool{}
			for _, version := range c0.versions {
				v, err := strconv.Atoi(version)
				if err != nil {
					return []finding{{"plan", fmt.Sprintf("C0 records the version %q, which is no number", version)}}, nil
				}
				recorded[v] = true
			}
			if plan := pgmigrate.PlanRun(head, recorded, pgmigrate.Through(math.MaxInt)); plan.Baseline != nil {
				return []finding{{"plan", fmt.Sprintf("the plan of this set over C0's %d versions runs the baseline %s", len(recorded), plan.Baseline.Name)}}, nil
			}
			return nil, nil
		}},
		{"migration", func() ([]finding, error) { return migrationFailed(cMigrated, "this binary's migration of C failed") }},
		{"versions", func() ([]finding, error) { return compareUpgradeVersions(ctx, log, c, c0, head) }},
	}, kinds...)
	steps = append(steps,
		step{"assertion", func() ([]finding, error) {
			return checkKinds(ctx, [][2]string{{"C", c}, {"the fresh database", fresh1}}, cells.varying, cells.found)
		}},
		step{"rows", func() ([]finding, error) {
			return compareRows(ctx, "the fresh database", fresh1, "C", c, cells.varying)
		}},
		step{"schema", func() ([]finding, error) { return compareSchemas(ctx, log, "the fresh database", fresh1, "C", c) }},
	)
	steps = append(steps, catalogChecks(
		func() ([]finding, error) { return compareCatalogs(ctx, "the fresh database", fresh1, "C", c, asASet) },
		func() ([]finding, error) { return compareIndexUse(ctx, "the fresh database", fresh1, "C", c) },
	)...)
	steps = append(steps, step{"pending", func() ([]finding, error) {
		var findings []finding
		for _, database := range [][2]string{{"C", c}, {"the fresh database", fresh1}} {
			owed, err := checkNothingOwed(ctx, database[0], database[1], head)
			if err != nil {
				return nil, err
			}
			findings = append(findings, owed...)
		}
		return findings, nil
	}})
	var o outcome
	err := o.checks(steps)
	return o, err
}
