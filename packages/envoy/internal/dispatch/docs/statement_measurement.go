//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

// MeasureStatements compares the six anchor reads with their frozen oracle statements. Both
// sides run on the same schema and bind the same values. Their gain comes from comparing the
// document as a UUID, so the already-existing anchor indexes are eligible.
func MeasureStatements(ctx context.Context, databaseURL string, out io.Writer) error {
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	document := runner.Subjects().AnchoredDocument
	markIDs, err := anchoredMarkIDs(ctx, runner.Conn(), document)
	if err != nil {
		return err
	}
	var failures error
	for _, read := range anchorReads() {
		args := []any{document}
		if strings.Contains(read.query, "$2") {
			args = append(args, markIDs)
		}
		failures = errors.Join(failures, runner.Pair("docs."+read.name,
			benchtime.Statement{SQL: read.oracle, Args: args},
			benchtime.Statement{SQL: read.query, Args: args}))
	}
	return failures
}

// A large edit names twenty marks, not every mark the document carries. Read them using each
// table's anchor index, so choosing the subject does not warm the pages of a whole-table scan.
func anchoredMarkIDs(ctx context.Context, conn *pgx.Conn, document string) ([]string, error) {
	const limit = 20
	var markIDs []string
	for _, target := range anchorTargets {
		rows, err := conn.Query(ctx, `select anchor->>'mark_id' from `+target.table+
			` where `+target.anchoredOn()+` and anchor->>'mark_id' is not null order by 1 limit $2`,
			document, limit)
		if err != nil {
			return nil, fmt.Errorf("read the marks anchored on %s in %s: %w", document, target.table, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read the marks anchored on %s in %s: %w", document, target.table, err)
		}
		markIDs = append(markIDs, found...)
	}
	slices.Sort(markIDs)
	markIDs = slices.Compact(markIDs)
	if len(markIDs) == 0 {
		return nil, fmt.Errorf("no ask or comment is anchored on %s, so the reads that name marks have no subject", document)
	}
	return markIDs[:min(len(markIDs), limit)], nil
}
