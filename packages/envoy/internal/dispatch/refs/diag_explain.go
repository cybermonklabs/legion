package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// DiagExplain is a scratch diagnosis, never merged: EXPLAIN (ANALYZE, BUFFERS, SUMMARY) of the
// statements a first page and a count of query send, under each plan cache mode, in tx.
func DiagExplain(ctx context.Context, tx pgx.Tx, who model.Actor, query ReferencedByQuery, offset, limit int) (string, error) {
	var out strings.Builder
	candidates, err := readReferencedByCandidates(ctx, tx, candidatesStatement, query.Issue)
	if err != nil {
		return "", err
	}
	drawn := map[string]bool{}
	for _, kind := range query.counted().sourceKinds {
		drawn[kind] = true
	}
	var keys []inEdgeKey
	need := min(max(offset+limit+1, referencedByFirstChecks), referencedByMostChecks)
	for _, candidate := range candidates {
		if len(keys) == need {
			break
		}
		if slices.Contains(query.EdgeKinds, candidate.key.kind) && drawn[candidate.key.fromKind] {
			keys = append(keys, candidate.key)
		}
	}
	fmt.Fprintf(&out, "candidates %d, first check %d keys\n", len(candidates), len(keys))
	check, checkArgs, err := edgeRowsStatement(who, Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue, onlyEdges: keys, viewer: &query.Viewer})
	if err != nil {
		return "", err
	}
	count, countArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted(), viewer: &query.Viewer})
	if err != nil {
		return "", err
	}
	separate, separateArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted(), viewer: &query.Viewer, diagSeparate: true})
	if err != nil {
		return "", err
	}
	literalCounted := query.counted()
	literalCounted.diagLiteral = true
	literal, literalArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: literalCounted, viewer: &query.Viewer})
	if err != nil {
		return "", err
	}
	barrier, barrierArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted(), viewer: &query.Viewer, diagBarrier: true})
	if err != nil {
		return "", err
	}
	barrierLiteral, barrierLiteralArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: literalCounted, viewer: &query.Viewer, diagBarrier: true})
	if err != nil {
		return "", err
	}
	gate, gateArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted(), viewer: &query.Viewer, diagBarrier: true, diagGateBarrier: true})
	if err != nil {
		return "", err
	}
	plain, plainArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, diagCountOnly: true})
	if err != nil {
		return "", err
	}
	plainGate, plainGateArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, diagCountOnly: true, diagGateBarrier: true})
	if err != nil {
		return "", err
	}
	noViewer, noViewerArgs, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted()})
	if err != nil {
		return "", err
	}
	statements := []struct {
		name string
		sql  string
		args []any
	}{
		{"candidates", candidatesStatement, []any{query.Issue}},
		{"check-inner", check, dropMode(checkArgs)},
		{"count", count, dropMode(countArgs)},
		{"count-separate", separate, dropMode(separateArgs)},
		{"count-barrier", barrier, dropMode(barrierArgs)},
		{"count-literal", literal, dropMode(literalArgs)},
		{"count-barrier-literal", barrierLiteral, dropMode(barrierLiteralArgs)},
		{"count-gate-barrier", gate, dropMode(gateArgs)},
		{"count-plain", plain, dropMode(plainArgs)},
		{"count-plain-gate-barrier", plainGate, dropMode(plainGateArgs)},
		{"count-noviewer", noViewer, dropMode(noViewerArgs)},
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, statement := range statements {
			plan, err := diagExplainOne(ctx, tx, statement.sql, statement.args, mode)
			if err != nil {
				fmt.Fprintf(&out, "== %s %s: %v\n", statement.name, mode, err)
				continue
			}
			fmt.Fprintf(&out, "== %s %s\n%s\n", statement.name, mode, plan)
			quiet, err := diagExplainQuiet(ctx, tx, statement.sql, statement.args, mode)
			if err != nil {
				fmt.Fprintf(&out, "== %s %s timing off: %v\n", statement.name, mode, err)
				continue
			}
			fmt.Fprintf(&out, "== %s %s timing off\n%s\n", statement.name, mode, quiet)
		}
	}
	return out.String(), nil
}

func dropMode(args []any) []any {
	if len(args) > 0 {
		if _, ok := args[0].(pgx.QueryExecMode); ok {
			return args[1:]
		}
	}
	return args
}

func diagExplainQuiet(ctx context.Context, tx pgx.Tx, statement string, args []any, mode string) (string, error) {
	return diagExplainWith(ctx, tx, statement, args, mode, "analyze, timing off, summary")
}

func diagExplainOne(ctx context.Context, tx pgx.Tx, statement string, args []any, mode string) (string, error) {
	return diagExplainWith(ctx, tx, statement, args, mode, "analyze, buffers, summary")
}

func diagExplainWith(ctx context.Context, tx pgx.Tx, statement string, args []any, mode, options string) (string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer sp.Rollback(context.WithoutCancel(ctx))
	if _, err := sp.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
		return "", err
	}
	if strings.HasPrefix(statement, "/*parallel*/") {
		for _, setting := range []string{"set local max_parallel_workers_per_gather = 4", "set local parallel_setup_cost = 0",
			"set local parallel_tuple_cost = 0", "set local min_parallel_index_scan_size = 0", "set local min_parallel_table_scan_size = 0"} {
			if _, err := sp.Exec(ctx, setting); err != nil {
				return "", err
			}
		}
	}
	conn := sp.Conn()
	name := "diag_explain_plan"
	description, err := conn.Prepare(ctx, name, statement)
	if err != nil {
		return "", fmt.Errorf("prepare: %w", err)
	}
	defer func() { _ = conn.Deallocate(context.WithoutCancel(ctx), name) }()
	if len(description.ParamOIDs) != len(args) {
		return "", fmt.Errorf("%d parameters, %d arguments", len(description.ParamOIDs), len(args))
	}
	literals := make([]string, len(args))
	for index, argument := range args {
		text, err := conn.TypeMap().Encode(description.ParamOIDs[index], pgtype.TextFormatCode, argument, []byte{})
		if err != nil {
			return "", fmt.Errorf("argument %d: %w", index+1, err)
		}
		if text == nil {
			literals[index] = "null"
			continue
		}
		literals[index] = "'" + strings.ReplaceAll(string(text), "'", "''") + "'"
	}
	execute := "execute " + name
	if len(literals) > 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	// Run it twice and keep the second, so the first warms the buffers and the plan cache.
	var lines []string
	for range 2 {
		rows, err := sp.Query(ctx, "explain ("+options+", format text) "+execute)
		if err != nil {
			return "", err
		}
		if lines, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return "", err
		}
	}
	return strings.Join(lines, "\n"), nil
}

// DiagCountPart (scratch) is the count of the rows of one group of source kinds: block,
// comment_block or rest, planned with its values.
func DiagCountPart(ctx context.Context, tx pgx.Tx, who model.Actor, query ReferencedByQuery, part string) (int, error) {
	statement, args, err := edgeRowsStatement(who, Query{Direction: "in", Kind: "issue", ID: query.Issue, counted: query.counted(), viewer: &query.Viewer})
	if err != nil {
		return 0, err
	}
	condition := "other_kind not in ('block', 'comment_block')"
	switch part {
	case "block":
		condition = "other_kind = 'block'"
	case "comment_block":
		condition = "other_kind = 'comment_block'"
	}
	statement = strings.Replace(statement, "where true", "where true and "+condition, 1)
	args = append([]any{pgx.QueryExecModeDescribeExec}, args...)
	var count int
	if err := tx.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}
