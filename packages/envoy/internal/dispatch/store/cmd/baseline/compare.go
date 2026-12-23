package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type finding struct {
	check, text string
}

func checkKinds(ctx context.Context, labelled [][2]string, varying map[column][]key, found map[column]varyingKind) []finding {
	var findings []finding
	for _, database := range labelled {
		for _, c := range sortedColumns(varying) {
			k, ok := found[c]
			if !ok {
				continue
			}
			held, err := checkKind(ctx, database[1], database[0], c, k, varying[c])
			if err != nil {
				findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: %v", c, database[0], err)})
				continue
			}
			findings = append(findings, held...)
		}
	}
	return findings
}

func varyingAndKinds(ctx context.Context, log io.Writer, first, second string, migrations []pgmigrate.Migration) (map[column][]key, map[column]varyingKind, []finding) {
	varying, err := varyingColumns(ctx, first, second)
	if err != nil {
		return nil, nil, []finding{{"varying", err.Error()}}
	}
	found, records, problems := kindsOf(migrations, varying)
	for _, record := range records {
		_, _ = fmt.Fprintln(log, record)
	}
	var findings []finding
	for _, problem := range problems {
		findings = append(findings, finding{"kind", problem.Error()})
	}
	return varying, found, findings
}

func compareHistory(ctx context.Context, log io.Writer, a1, a2, b string, bMigrated error, source []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	findings := checkCoverage(source, baseline)
	if bMigrated != nil {
		return append(findings, finding{"migration", fmt.Sprintf("this binary's runner did not migrate B over the source commit's files and the baseline: %v", bMigrated)})
	}
	varying, found, kindFindings := varyingAndKinds(ctx, log, a1, a2, source)
	findings = append(findings, kindFindings...)
	if varying == nil {
		return findings
	}
	findings = append(findings, checkKinds(ctx, [][2]string{{"A1", a1}, {"B", b}}, varying, found)...)
	findings = append(findings, compareRows(ctx, "A1", a1, "B", b, varying)...)
	findings = append(findings, compareSchemas(ctx, log, "A1", a1, "B", b)...)
	findings = append(findings, compareCatalogs(ctx, "A1", a1, "B", b, inOIDOrder)...)
	findings = append(findings, compareIndexUse(ctx, "B", b, "A1", a1)...)
	findings = append(findings, compareHistoryVersions(ctx, log, a1, b, baseline)...)
	a1Steps := stepVersions(pgmigrate.PlanRun(source, nil, pgmigrate.Through(math.MaxInt)))
	bSteps := stepVersions(pgmigrate.PlanRun(append(slices.Clone(source), baseline), nil, pgmigrate.Through(math.MaxInt)))
	return append(findings, compareDeclarations(ctx, log, "A1", a1, "B", b, a1Steps, bSteps, twoRunners)...)
}

func compareUpgrade(ctx context.Context, log io.Writer, c string, c0 versionRows, cMigrated error, fresh1, fresh2 string, source []pgmigrate.Migration, baseline pgmigrate.Migration, head []pgmigrate.Migration) []finding {
	findings := checkCoverage(source, baseline)
	recorded := map[int]bool{}
	for _, version := range c0.versions {
		v, err := strconv.Atoi(version)
		if err != nil {
			return append(findings, finding{"plan", fmt.Sprintf("C0 records the version %q, which is no number", version)})
		}
		recorded[v] = true
	}
	plan := pgmigrate.PlanRun(head, recorded, pgmigrate.Through(math.MaxInt))
	if plan.Baseline != nil {
		findings = append(findings, finding{"plan", fmt.Sprintf("the plan of this set over C0's %d versions runs the baseline %s", len(recorded), plan.Baseline.Name)})
	}
	if cMigrated != nil {
		return append(findings, finding{"migration", fmt.Sprintf("this binary's migration of C failed: %v", cMigrated)})
	}
	findings = append(findings, compareUpgradeVersions(ctx, log, c, c0, head)...)
	varying, found, kindFindings := varyingAndKinds(ctx, log, fresh1, fresh2, head)
	findings = append(findings, kindFindings...)
	if varying == nil {
		return findings
	}
	findings = append(findings, checkKinds(ctx, [][2]string{{"C", c}, {"the fresh database", fresh1}}, varying, found)...)
	findings = append(findings, compareRows(ctx, "the fresh database", fresh1, "C", c, varying)...)
	findings = append(findings, compareSchemas(ctx, log, "the fresh database", fresh1, "C", c)...)
	findings = append(findings, compareCatalogs(ctx, "the fresh database", fresh1, "C", c, asASet)...)
	findings = append(findings, compareIndexUse(ctx, "the fresh database", fresh1, "C", c)...)
	freshSteps := stepVersions(pgmigrate.PlanRun(head, nil, pgmigrate.Through(math.MaxInt)))
	findings = append(findings, compareDeclarations(ctx, log, "C", c, "the fresh database", fresh1, stepVersions(plan), freshSteps, oneRunner)...)
	for _, database := range [][2]string{{"C", c}, {"the fresh database", fresh1}} {
		findings = append(findings, checkNothingOwed(ctx, database[0], database[1], head)...)
	}
	return findings
}

func checkNothingOwed(ctx context.Context, label, databaseURL string, head []pgmigrate.Migration) []finding {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return []finding{{"pending", fmt.Sprintf("check the versions of %s: %v", label, err)}}
	}
	defer func() { _ = conn.Close(ctx) }()
	check, err := pgmigrate.CheckVersions(ctx, conn, head, "schema_migrations")
	if err != nil {
		return []finding{{"pending", fmt.Sprintf("check the versions of %s: %v", label, err)}}
	}
	var findings []finding
	if len(check.Pending) > 0 {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s owes %s", label, strings.Join(check.Pending, ", "))})
	}
	for _, refusal := range check.Refusals {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s: the runner refuses %v", label, refusal)})
	}
	return findings
}
