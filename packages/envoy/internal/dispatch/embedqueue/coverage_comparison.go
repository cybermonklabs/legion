package embedqueue

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Keep the frozen coverage SQL as Dispatch served it, even when the schema changes.
//
//go:embed measuredata/main_coverage_query.sql
var mainCoverageQuery string

// mainRouteCoverageStatement is the old route's full-corpus count. The row oracle and
// coverage-measure reads use it as a baseline for the current counts read. Dispatch's process
// tests read the same frozen SQL file through readCoverageOracles.
//
//go:embed measuredata/main_route_coverage_statement.sql
var mainRouteCoverageStatement string

// mainRouteCoverageSettings holds the old route's transaction-local settings. The process
// tests read this file too.
//
//go:embed measuredata/main_route_coverage_settings.sql
var mainRouteCoverageSettings string

type coverageRow struct {
	kind                   string
	indexed                bool
	items, current, failed int64
	oldest                 *int64
}

func (r coverageRow) String() string {
	oldest := "null"
	if r.oldest != nil {
		oldest = strconv.FormatInt(*r.oldest, 10)
	}
	return fmt.Sprintf("%s indexed=%t items=%d current=%d failed=%d oldest=%s", r.kind, r.indexed, r.items, r.current, r.failed, oldest)
}

// coverageRowsOf normalizes a negative oldest lacking age to zero, as coverageRead does.
func coverageRowsOf(ctx context.Context, tx pgx.Tx, statement, identity string) ([]string, map[string]coverageRow, error) {
	rows, err := tx.Query(ctx, statement, identity)
	if err != nil {
		return nil, nil, fmt.Errorf("run the coverage statement for %q: %w", identity, err)
	}
	defer rows.Close()
	var rendered []string
	byKind := map[string]coverageRow{}
	for rows.Next() {
		var row coverageRow
		if err := rows.Scan(&row.kind, &row.indexed, &row.items, &row.current, &row.failed, &row.oldest); err != nil {
			return nil, nil, fmt.Errorf("scan a coverage row: %w", err)
		}
		if row.oldest != nil && *row.oldest < 0 {
			*row.oldest = 0
		}
		rendered = append(rendered, row.String())
		byKind[row.kind] = row
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the coverage statement for %q: %w", identity, err)
	}
	slices.Sort(rendered)
	return rendered, byKind, nil
}

// reportRowsOf renders the report in the same form as the frozen statements. They omit empty
// covered kinds and imply the lacking count; an inconsistent lacking count cannot compare equal.
func reportRowsOf(report model.SearchCoverage) ([]string, map[string]coverageRow) {
	var rendered []string
	byKind := map[string]coverageRow{}
	for kind, counts := range map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock, "comment_block": report.Kinds.CommentBlock,
		"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	} {
		if counts == (model.SearchCoverageCounts{}) {
			continue
		}
		row := coverageRow{kind: kind, indexed: true, items: counts.Items, current: counts.Current, failed: counts.Failed, oldest: counts.OldestLackingSeconds}
		line := row.String()
		if counts.Lacking != counts.Items-counts.Current-counts.Failed {
			line += fmt.Sprintf(" lacking=%d", counts.Lacking)
		}
		rendered = append(rendered, line)
		byKind[kind] = row
	}
	for _, kind := range report.NotIndexed {
		row := coverageRow{kind: kind.Kind, items: kind.Items}
		rendered = append(rendered, row.String())
		byKind[kind.Kind] = row
	}
	slices.Sort(rendered)
	return rendered, byKind
}

// A savepoint's rollback clears the local settings before the next query uses the same snapshot.
func mainRouteRowsOf(ctx context.Context, tx pgx.Tx, identity string) ([]string, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	if _, err := savepoint.Exec(ctx, mainRouteCoverageSettings); err != nil {
		return nil, err
	}
	rows, _, err := coverageRowsOf(ctx, savepoint, mainRouteCoverageStatement, identity)
	return rows, err
}

func headRowsOf(ctx context.Context, tx pgx.Tx, identity string) ([]string, map[string]coverageRow, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	if err := planCoverage(ctx, savepoint); err != nil {
		return nil, nil, fmt.Errorf("plan Coverage's read: %w", err)
	}
	report, err := coverageRead(ctx, savepoint, identity)
	if err != nil {
		return nil, nil, fmt.Errorf("Coverage's read for %q: %w", identity, err)
	}
	rows, byKind := reportRowsOf(report)
	return rows, byKind, nil
}

const (
	headSide      = "Coverage's read (coverageRead)"
	mainRouteSide = "main's route statement (mainRouteCoverageStatement)"
	mainSide      = "the statement before it (mainCoverageQuery)"
)

// compareCoverage compares all three statements for the active, blank and foreign identities
// in one read-only snapshot (and also for the original identity after an embedder change).
// Read failures stop the comparison; mismatches are reported for every identity that was read.
func compareCoverage(ctx context.Context, database *store.Store, stage, identity string) (mains, heads map[string]coverageRow, mismatches, err error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: begin the snapshot every side reads: %w", stage, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	identities := []string{identity, "", foreignIdentity}
	if identity != configuredIdentity {
		identities = append(identities, configuredIdentity)
	}
	for _, compared := range identities {
		mainRows, mainKinds, err := coverageRowsOf(ctx, tx, mainCoverageQuery, compared)
		if err != nil {
			return mains, heads, mismatches, fmt.Errorf("%s: %s: %w", stage, mainSide, err)
		}
		routeRows, err := mainRouteRowsOf(ctx, tx, compared)
		if err != nil {
			return mains, heads, mismatches, fmt.Errorf("%s: %s: %w", stage, mainRouteSide, err)
		}
		headRows, headKinds, err := headRowsOf(ctx, tx, compared)
		if err != nil {
			return mains, heads, mismatches, fmt.Errorf("%s: %s: %w", stage, headSide, err)
		}
		if compared == identity {
			mains, heads = mainKinds, headKinds
		}
		headRoute, headMain, routeMain := slices.Equal(headRows, routeRows), slices.Equal(headRows, mainRows), slices.Equal(routeRows, mainRows)
		var differs string
		switch {
		case headRoute && headMain:
			continue
		case routeMain:
			differs = headSide + " differs from the other two"
		case headMain:
			differs = mainRouteSide + " differs from the other two"
		case headRoute:
			differs = mainSide + " differs from the other two"
		default:
			differs = "all three sides differ"
		}
		mismatches = errors.Join(mismatches, fmt.Errorf("%s, identity %q, in one snapshot: %s:\n%s:\n  %s\n%s:\n  %s\n%s:\n  %s", stage, compared, differs,
			headSide, strings.Join(headRows, "\n  "), mainRouteSide, strings.Join(routeRows, "\n  "), mainSide, strings.Join(mainRows, "\n  ")))
	}
	return mains, heads, mismatches, nil
}
