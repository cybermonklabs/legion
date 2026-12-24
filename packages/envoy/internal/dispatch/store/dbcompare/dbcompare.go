package dbcompare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const dumpRestrictKey = "dispatchtest"

func SchemaDump(ctx context.Context, databaseURL string) (string, error) {
	if _, err := url.Parse(databaseURL); err != nil {
		return "", errors.New("the URL of the database to dump does not parse")
	}
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	var stdout, stderr bytes.Buffer
	dump := exec.CommandContext(ctx, program, "--schema-only", "--restrict-key="+dumpRestrictKey, "--dbname="+databaseURL)
	dump.Stdout, dump.Stderr = &stdout, &stderr
	if err := dump.Run(); err != nil {
		return "", fmt.Errorf("pg_dump --schema-only of the database: %w\n%s", err, stderr.String())
	}
	return stdout.String(), nil
}

const SchemaDiffLines = 40

func SchemaDiff(before, after string) string {
	if before == after {
		return ""
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        dumpLines(before),
		B:        dumpLines(after),
		FromFile: "before",
		ToFile:   "after",
		Context:  3,
	})
	if err != nil {
		return fmt.Sprintf("the dumps differ, and their diff failed: %v", err)
	}
	if diff == "" {
		return "the dumps differ only in the line end after their last line\n"
	}
	lines := strings.SplitAfter(strings.TrimSuffix(diff, "\n"), "\n")
	if len(lines) <= SchemaDiffLines {
		return diff
	}
	return strings.Join(lines[:SchemaDiffLines], "") + fmt.Sprintf("… and %d more lines\n", len(lines)-SchemaDiffLines)
}

func dumpLines(dump string) []string {
	if dump == "" {
		return nil
	}
	return difflib.SplitLines(strings.TrimSuffix(dump, "\n"))
}

const comparedTables = `select c.oid::regclass::text
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where ` + ComparedRelations

const ComparedRelations = `c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'`

func TableNames(ctx context.Context, q pgmigrate.Querier) ([]string, error) {
	listed, err := q.Query(ctx, comparedTables)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	slices.Sort(tables)
	return tables, nil
}
