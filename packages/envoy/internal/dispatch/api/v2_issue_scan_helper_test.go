package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// issueScanPart is which part of R1's read bound a scan node of `issues` belongs to.
type issueScanPart string

const (
	// issueScanStart is the starting set of a filter: `ancestor`'s recursive walk down
	// issues_parent_key, `key`'s primary-key probes from unnest, `ref`'s single-key lookup, or
	// `changed_after`'s bounded scan of issues_last_event_id / issues_project_last_event_id.
	issueScanStart issueScanPart = "start"
	// issueScanChain is a parent-chain climb through issues_pkey (the anchor's own chain or the
	// examined/page items' chains).
	issueScanChain issueScanPart = "chain"
	// issueScanPageItem is a read keyed by a page item itself: fetching the page's own issue rows
	// by primary key, or counting each page item's direct children through issues_parent_key for
	// `progress`.
	issueScanPageItem issueScanPart = "page_item"
	// issueScanUnclassified is a scan of `issues` that fits none of the three parts (a sequential
	// scan, an unkeyed index scan, a project-wide priority_candidates or advances_spread scan, or a
	// scan filtering `issues` outside the starting set). Any unclassified scan fails the check.
	issueScanUnclassified issueScanPart = "unclassified"
)

// issueScanRecord is one scan node of `issues` in an analyzed plan, with its classification and
// the rows Postgres read for it: actual rows times loops, plus rows removed by filter and index
// recheck, plus heap fetches on an index-only scan.
type issueScanRecord struct {
	PlanKind  string // "custom" or "generic"
	Statement int
	Part      issueScanPart
	CTE       string
	Node      explaintest.Node
	RowsRead  float64
}

func (r issueScanRecord) String() string {
	return fmt.Sprintf("[%s stmt#%d part=%s cte=%q alias=%q %s cond=%q filter=%q loops=%.0f rows=%.0f remFilter=%.0f remRecheck=%.0f heap=%.0f => read=%.0f]",
		r.PlanKind, r.Statement, r.Part, r.CTE, r.Node.Alias, r.Node.String(),
		r.Node.IndexCond, r.Node.Filter, r.Node.Loops, r.Node.Rows,
		r.Node.RowsRemovedByFilter, r.Node.RowsRemovedByIndexRecheck, r.Node.HeapFetches, r.RowsRead)
}

// issueScanReport holds every scan of `issues` across every statement a request sent, under both
// the custom plan and the generic plan, and, for each plan of a changed_after statement, how many
// issues its changed_candidates term examined (Examined).
type issueScanReport struct {
	Statements []speedStatement
	Custom     []issueScanRecord
	Generic    []issueScanRecord
	Examined   []examinedRecord
	Outlines   []string
}

// examinedRecord is the rows the plan of one statement took from its changed_candidates term (the
// term's own plan, actual rows times loops): how many issues a changed_after statement examined.
type examinedRecord struct {
	PlanKind  string
	Statement int
	Rows      float64
}

// statementRows sums RowsRead of planKind's scans of part in the one statement numbered statement.
func (rep issueScanReport) statementRows(planKind string, statement int, part issueScanPart) float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	total := 0.0
	for _, s := range scans {
		if s.Statement == statement && s.Part == part {
			total += s.RowsRead
		}
	}
	return total
}

// maxStatementRows is the most RowsRead of part that any one statement of the request read under
// planKind: a bound each statement holds on its own.
func (rep issueScanReport) maxStatementRows(planKind string, part issueScanPart) float64 {
	most := 0.0
	for statement := range rep.Statements {
		most = max(most, rep.statementRows(planKind, statement+1, part))
	}
	return most
}

// maxExamined is the most issues any changed_after statement of the request examined, under
// either plan, and whether any statement had a changed_candidates term.
func (rep issueScanReport) maxExamined() (float64, bool) {
	most := 0.0
	for _, record := range rep.Examined {
		most = max(most, record.Rows)
	}
	return most, len(rep.Examined) > 0
}

// rowsByPart sums RowsRead across scans for planKind ("custom" or "generic") grouped by part.
func (rep issueScanReport) rowsByPart(planKind string) map[issueScanPart]float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	totals := map[issueScanPart]float64{}
	for _, s := range scans {
		totals[s.Part] += s.RowsRead
	}
	return totals
}

// unclassified returns every scan that fits none of R1's allowed parts.
func (rep issueScanReport) unclassified() []issueScanRecord {
	var bad []issueScanRecord
	for _, s := range rep.Custom {
		if s.Part == issueScanUnclassified {
			bad = append(bad, s)
		}
	}
	for _, s := range rep.Generic {
		if s.Part == issueScanUnclassified {
			bad = append(bad, s)
		}
	}
	return bad
}

// summary formats every scan record for test logs and failure diagnostics.
func (rep issueScanReport) summary() string {
	var b strings.Builder
	for _, s := range rep.Custom {
		b.WriteString("  ")
		b.WriteString(s.String())
		b.WriteByte('\n')
	}
	for _, s := range rep.Generic {
		b.WriteString("  ")
		b.WriteString(s.String())
		b.WriteByte('\n')
	}
	return b.String()
}

// v2IssueScanRig records every statement a request sends through storetest.SentStore (wire level)
// paired with speedTrace (typed Go arguments), and replays each statement on an untraced
// connection of the same database under both custom and generic EXPLAIN (ANALYZE, BUFFERS).
// When disableSeqScan is true (small test fixtures like AccessTree), EXPLAIN runs with
// `set local enable_seqscan = off` as explaintest.AnalyzedPlan does; on Production (17,502 issues)
// it stays false so Postgres uses its real default planner settings.
type v2IssueScanRig struct {
	database       *store.Store
	handler        http.Handler
	sent           *storetest.SentStatements
	trace          *speedTrace
	disableSeqScan bool
}

func newV2IssueScanRig(t *testing.T, database *store.Store, extra testServerOptions, disableSeqScan bool) *v2IssueScanRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	trace := &speedTrace{}
	extra.store = storetest.SentStore(t, database, sent)
	extra.tracer = trace
	handler, _, _ := newTestServer(t, extra)
	return &v2IssueScanRig{
		database:       database,
		handler:        handler,
		sent:           sent,
		trace:          trace,
		disableSeqScan: disableSeqScan,
	}
}

// measureRequest sends req through the rig's handler (requiring 200 OK), verifies every wire
// statement recorded by SentStatements matches the traced statements, and replays each query that
// names `issues` under custom and generic EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON). A statement that
// names no `issues` scans none: the event horizon's observation, which a changed_after read runs on
// the request's own context (sinceHorizon), is traced and left unmeasured.
func (rig *v2IssueScanRig) measureRequest(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, issueScanReport) {
	t.Helper()
	rig.trace.take()
	beforeSent := len(rig.sent.Statements())
	ctx := context.WithValue(req.Context(), countedRead{}, true)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	rig.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s: status=%d body=%s", req.Method, req.URL.RequestURI(), rec.Code, rec.Body.String())
	}
	if blind := rig.sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStatements could not read connections: %v", blind)
	}
	wireStmts := rig.sent.Statements()[beforeSent:]
	traced, _ := rig.trace.take()

	// Pair wire statements (excluding pool pings, tx-control, and background housekeeping queries
	// that do not touch issues, such as the server's event-horizon poller) with traced statements
	// so no statement reading `issues` can escape EXPLAIN measurement.
	var measured []speedStatement
	tracedIdx := 0
	for _, ws := range wireStmts {
		if ws.Failed {
			t.Fatalf("wire statement failed (%s): %s", ws.Code, ws.SQL)
		}
		trimmed := strings.TrimSpace(ws.SQL)
		if trimmed == "" || trimmed == storetest.PoolPing || isTxControlSQL(trimmed) {
			continue
		}
		namesIssues := strings.Contains(strings.ToLower(trimmed), "issues")
		matched := false
		for j := tracedIdx; j < len(traced); j++ {
			if strings.TrimSpace(traced[j].sql) == trimmed {
				if namesIssues {
					measured = append(measured, traced[j])
				}
				tracedIdx = j + 1
				matched = true
				break
			}
		}
		if !matched && namesIssues {
			t.Fatalf("untraced wire statement touched issues: %q (traced had %d entries)", trimmed, len(traced))
		}
	}
	if len(measured) == 0 {
		t.Fatalf("%s %s sent no SQL statements", req.Method, req.URL.RequestURI())
	}
	return rec, analyzeStatementsIssuesScans(t, rig.database, measured, rig.disableSeqScan)
}

func isTxControlSQL(trimmed string) bool {
	upper := strings.ToUpper(trimmed)
	for _, prefix := range []string{"BEGIN", "COMMIT", "ROLLBACK", "SET ", "DEALLOCATE ", "DISCARD "} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// analyzeStatementsIssuesScans replays each statement in stmts on a fresh connection of database
// under both custom and generic plans (with ANALYZE, BUFFERS, FORMAT JSON) and classifies every
// scan of the `issues` table.
func analyzeStatementsIssuesScans(t *testing.T, database *store.Store, stmts []speedStatement, disableSeqScan bool) issueScanReport {
	t.Helper()
	ctx := t.Context()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire explain connection: %v", err)
	}
	defer conn.Release()

	var settings []string
	if disableSeqScan {
		settings = []string{"set local enable_seqscan = off"}
	}

	report := issueScanReport{Statements: stmts}
	for i, stmt := range stmts {
		customPlan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, stmt.sql, settings, stmt.arguments...)
		report.Custom = append(report.Custom, collectIssueScans(t, "custom", i+1, stmt.sql, customPlan)...)
		report.Examined = append(report.Examined, collectExamined(t, "custom", i+1, customPlan)...)
		report.Outlines = append(report.Outlines, fmt.Sprintf("custom stmt#%d:\n%s", i+1, explaintest.Outline(t, customPlan)))

		if len(stmt.arguments) > 0 {
			params, literals := sqlParamsAndLiterals(t, stmt.arguments)
			name := fmt.Sprintf("v2_scan_generic_%d", i+1)
			genericPlan := explaintest.AnalyzedGenericPlan(t, ctx, conn, name, stmt.sql, params, literals, settings...)
			report.Generic = append(report.Generic, collectIssueScans(t, "generic", i+1, stmt.sql, genericPlan)...)
			report.Examined = append(report.Examined, collectExamined(t, "generic", i+1, genericPlan)...)
			report.Outlines = append(report.Outlines, fmt.Sprintf("generic stmt#%d:\n%s", i+1, explaintest.Outline(t, genericPlan)))
		} else {
			// Parameterless statement has one plan; mirror custom into generic for uniform checks.
			for _, s := range collectIssueScans(t, "generic", i+1, stmt.sql, customPlan) {
				report.Generic = append(report.Generic, s)
			}
		}
	}
	return report
}

// collectExamined reads, from planJSON, the rows the plan of its changed_candidates term answered
// (the node whose subplan name is that CTE), actual rows times loops: the issues a changed_after
// statement examined. A statement with no such term answers none.
func collectExamined(t *testing.T, planKind string, stmtNum int, planJSON json.RawMessage) []examinedRecord {
	t.Helper()
	var records []examinedRecord
	for _, node := range explaintest.Nodes(t, planJSON) {
		if node.SubplanName == "CTE changed_candidates" {
			records = append(records, examinedRecord{PlanKind: planKind, Statement: stmtNum, Rows: math.Round(node.Loops * node.Rows)})
		}
	}
	return records
}

// collectIssueScans walks planJSON, extracts every node scanning `issues`, computes its rowsRead,
// and assigns it to one of R1's parts.
func collectIssueScans(t *testing.T, planKind string, stmtNum int, sqlText string, planJSON json.RawMessage) []issueScanRecord {
	t.Helper()
	nodes := explaintest.Nodes(t, planJSON)
	// Map each node index to its enclosing CTE name (if any) by climbing Parent pointers.
	cteOf := func(idx int) string {
		for cur := idx; cur >= 0; cur = nodes[cur].Parent {
			if name, ok := strings.CutPrefix(nodes[cur].SubplanName, "CTE "); ok {
				return name
			}
			if name, ok := strings.CutPrefix(nodes[cur].Subplan, "CTE "); ok {
				return name
			}
		}
		return ""
	}

	var scans []issueScanRecord
	for idx, node := range nodes {
		if node.Relation != "issues" {
			continue
		}
		rowsRead := math.Round(node.Loops*(node.Rows+node.RowsRemovedByFilter+node.RowsRemovedByIndexRecheck)) + node.HeapFetches
		cte := cteOf(idx)
		part := classifyIssueScan(sqlText, cte, node, nodes, idx)
		scans = append(scans, issueScanRecord{
			PlanKind:  planKind,
			Statement: stmtNum,
			Part:      part,
			CTE:       cte,
			Node:      node,
			RowsRead:  rowsRead,
		})
	}
	return scans
}

// classifyIssueScan assigns a scan node of `issues` to one of R1's allowed parts or
// issueScanUnclassified. Any sequential scan or unkeyed index scan is always unclassified.
func classifyIssueScan(sqlText, cte string, node explaintest.Node, nodes []explaintest.Node, idx int) issueScanPart {
	// A Bitmap Heap Scan gets its index condition from its child Bitmap Index Scan(s); check the
	// bitmap's index name and condition if needed.
	indexName := node.Index
	indexCond := node.IndexCond
	if node.Type == "Bitmap Heap Scan" {
		for _, childIdx := range explaintest.Children(nodes)[idx] {
			child := nodes[childIdx]
			if child.Type == "Bitmap Index Scan" && child.Index != "" {
				indexName = child.Index
				indexCond = child.IndexCond
				break
			}
		}
	}

	// Sequential scans and unkeyed index scans never fit a bounded part.
	switch node.Type {
	case "Seq Scan":
		return issueScanUnclassified
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan", "Bitmap Heap Scan":
		if indexCond == "" && node.RecheckCond == "" {
			return issueScanUnclassified
		}
	default:
		return issueScanUnclassified
	}

	// Single-key lookup used by issueRefKeys (`select key from issues where key = $1`).
	if strings.TrimSpace(sqlText) == "select key from issues where key = $1" && indexName == "issues_pkey" {
		return issueScanStart
	}

	switch cte {
	case "ancestor_walk":
		if indexName == "issues_parent_key" || indexName == "issues_pkey" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "candidates", "key_rows", "key_set", "matched", "changed_candidates":
		if indexName == "issues_pkey" || indexName == "issues_last_event_id" || indexName == "issues_project_last_event_id" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "anchor_chain", "subjects_chain", "filter_chain", "priority_resolved_chain", "advances_chain", "repo_chain", "comp_chain":
		if indexName == "issues_pkey" {
			return issueScanChain
		}
		return issueScanUnclassified
	case "priority_candidates", "priority_inherited_chain", "advances_spread", "advances_above":
		// Project-wide priority/advances filter terms must never run under a new filter.
		return issueScanUnclassified
	}

	// Main query (outside any CTE, or inside a page-item join):
	if cte == "" {
		// Direct children count for `progress`: `from issues c where c.parent_key = i.key`
		// (Postgres may suffix duplicate aliases as c_1, c_2, ...).
		if (node.Alias == "c" || strings.HasPrefix(node.Alias, "c_")) && indexName == "issues_parent_key" {
			return issueScanPageItem
		}
		// Page item's own row fetched by primary key (`listed join issues i on i.key = listed.key`).
		if (node.Alias == "i" || strings.HasPrefix(node.Alias, "i_")) && indexName == "issues_pkey" {
			return issueScanPageItem
		}
	}

	return issueScanUnclassified
}

// sqlParamsAndLiterals converts Go query arguments into Postgres PREPARE parameter type names
// and EXECUTE literal expressions for explaintest.AnalyzedGenericPlan.
func sqlParamsAndLiterals(t *testing.T, arguments []any) (params []string, literals []string) {
	t.Helper()
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	params = make([]string, 0, len(arguments))
	literals = make([]string, 0, len(arguments))
	for i, arg := range arguments {
		switch v := arg.(type) {
		case string:
			params = append(params, "text")
			literals = append(literals, quote(v))
		case *string:
			params = append(params, "text")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(*v))
			}
		case bool:
			params = append(params, "boolean")
			if v {
				literals = append(literals, "true")
			} else {
				literals = append(literals, "false")
			}
		case int:
			params = append(params, "integer")
			literals = append(literals, fmt.Sprintf("%d", v))
		case int64:
			params = append(params, "bigint")
			literals = append(literals, fmt.Sprintf("%d", v))
		case []byte:
			params = append(params, "jsonb")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(string(v))+"::jsonb")
			}
		case []string:
			params = append(params, "text[]")
			if v == nil {
				literals = append(literals, "null")
			} else if len(v) == 0 {
				literals = append(literals, "'{}'::text[]")
			} else {
				elems := make([]string, 0, len(v))
				for _, e := range v {
					elems = append(elems, quote(e))
				}
				literals = append(literals, "array["+strings.Join(elems, ", ")+"]::text[]")
			}
		case []int16:
			params = append(params, "smallint[]")
			if v == nil {
				literals = append(literals, "null")
			} else if len(v) == 0 {
				literals = append(literals, "'{}'::smallint[]")
			} else {
				elems := make([]string, 0, len(v))
				for _, e := range v {
					elems = append(elems, fmt.Sprintf("%d", e))
				}
				literals = append(literals, "array["+strings.Join(elems, ", ")+"]::smallint[]")
			}
		case *time.Time:
			params = append(params, "timestamptz")
			if v == nil {
				literals = append(literals, "null")
			} else {
				literals = append(literals, quote(v.UTC().Format(time.RFC3339Nano))+"::timestamptz")
			}
		default:
			t.Fatalf("sqlParamsAndLiterals: unsupported argument #%d of type %T", i+1, arg)
		}
	}
	return params, literals
}
