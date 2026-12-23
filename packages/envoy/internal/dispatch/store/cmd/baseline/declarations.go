package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// declaration is a row of declarationsTable on every column but owed_since: the time of the
// transaction that recorded its build, which each database writes at its own run, as
// schema_migrations' applied_at, and which no file writes.
type declaration struct {
	version     int
	table       string
	uniqueBuild bool
}

func (d declaration) String() string {
	return fmt.Sprintf("version %d, table %s, unique_build %t", d.version, d.table, d.uniqueBuild)
}

func declaredText(d declaration, ok bool) string {
	if !ok {
		return "no row"
	}
	return d.String()
}

// declaredIndex is the key of declarationsTable: an index's schema and name.
type declaredIndex struct {
	schema, name string
}

func (i declaredIndex) String() string {
	return i.schema + "." + i.name
}

// readDeclarations reads the rows of declarationsTable of the database databaseURL names, and logs,
// labelled label, a database that holds no such table: a runner from before the table migrated it,
// and declared nothing.
func readDeclarations(ctx context.Context, log io.Writer, label, databaseURL string) (map[declaredIndex]declaration, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	declared := map[declaredIndex]declaration{}
	var held bool
	if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", "public."+declarationsTable).Scan(&held); err != nil {
		return nil, fmt.Errorf("find %s: %w", declarationsTable, err)
	}
	if !held {
		_, _ = fmt.Fprintf(log, "declarations: %s holds no %s: a runner from before the table migrated it\n", label, declarationsTable)
		return declared, nil
	}
	rows, err := conn.Query(ctx, "select schema, index_name, version, table_name, unique_build from public."+declarationsTable)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", declarationsTable, err)
	}
	var index declaredIndex
	var d declaration
	if _, err := pgx.ForEachRow(rows, []any{&index.schema, &index.name, &d.version, &d.table, &d.uniqueBuild}, func() error {
		declared[index] = d
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read %s: %w", declarationsTable, err)
	}
	return declared, nil
}

// declarationRunners says which runners applied, on the two sides compareDeclarations compares,
// the steps whose rows it compares.
type declarationRunners bool

const (
	// oneRunner: this binary's runner, over one set, on both sides, so both declared the same
	// builds, and a row only one side holds is a finding.
	oneRunner declarationRunners = true
	// twoRunners: the source commit's runner on one side and this binary's on the other. Each
	// leaves out the indexes its own lists retire or no longer owe, and one from before
	// declarationsTable declares none, so a row only one side holds is logged, not compared.
	twoRunners declarationRunners = false
)

// compareDeclarations holds the declarations (declarationsTable) of built, a database whose run
// started from the baseline and then applied the steps builtSteps, to those of other, whose run
// applied otherSteps. A baseline runs no marked build, so built holds no row of a version outside
// builtSteps. Of the versions both runs applied as steps, each row equals the other side's row of
// its index on every column but owed_since, and a row only one side holds is a finding or logged,
// as runners says. Every other row is logged: it is of a file the baseline covers, which built's
// run did not apply, or of one that an earlier runner applied in other before its run.
func compareDeclarations(ctx context.Context, log io.Writer, otherLabel, other, builtLabel, built string, otherSteps, builtSteps map[int]bool, runners declarationRunners) []finding {
	otherRows, err := readDeclarations(ctx, log, otherLabel, other)
	if err != nil {
		return []finding{{"declarations", fmt.Sprintf("read the declarations of %s: %v", otherLabel, err)}}
	}
	builtRows, err := readDeclarations(ctx, log, builtLabel, built)
	if err != nil {
		return []finding{{"declarations", fmt.Sprintf("read the declarations of %s: %v", builtLabel, err)}}
	}
	indexes := slices.Collect(maps.Keys(otherRows))
	for index := range builtRows {
		if _, ok := otherRows[index]; !ok {
			indexes = append(indexes, index)
		}
	}
	slices.SortFunc(indexes, func(a, b declaredIndex) int { return cmp.Compare(a.String(), b.String()) })
	var findings []finding
	for _, index := range indexes {
		o, inOther := otherRows[index]
		b, inBuilt := builtRows[index]
		otherCompared := inOther && otherSteps[o.version] && builtSteps[o.version]
		builtCompared := inBuilt && otherSteps[b.version] && builtSteps[b.version]
		shown := fmt.Sprintf("the build of %s: %s in %s, %s in %s", index, declaredText(o, inOther), otherLabel, declaredText(b, inBuilt), builtLabel)
		switch {
		case inBuilt && !builtSteps[b.version]:
			findings = append(findings, finding{"declarations", fmt.Sprintf("%s; %s's run applied version %d as no step, and a baseline runs no marked build", shown, builtLabel, b.version)})
		case otherCompared && builtCompared && o == b:
		case otherCompared && builtCompared, runners == oneRunner && (otherCompared || builtCompared):
			findings = append(findings, finding{"declarations", shown})
		default:
			_, _ = fmt.Fprintf(log, "declarations: %s; logged, not compared\n", shown)
		}
	}
	return findings
}

// stepVersions is the version of each step of plan.
func stepVersions(plan pgmigrate.Plan) map[int]bool {
	versions := make(map[int]bool, len(plan.Steps))
	for _, m := range plan.Steps {
		versions[m.Version] = true
	}
	return versions
}
