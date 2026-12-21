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

// The two tables whose scans the measurement reads: issues, whose rows R1's bound counts, and
// issue_last_event, each issue's newest event id, which a changed_after read walks in its order or
// reads for its starting set by key, and a page reads by key for each item's last_event_id.
const (
	issuesTable    = "issues"
	lastEventTable = "issue_last_event"
)

// issueScanPart is which part of R1's read bound a scan node of `issues` or `issue_last_event`
// belongs to.
type issueScanPart string

const (
	// issueScanStart is the starting set of a filter: `ancestor`'s recursive walk down
	// issues_parent_key, `key`'s primary-key probes from unnest, `ref`'s single-key lookup, or
	// `changed_after`'s bounded walk of issue_last_event_last_event_id /
	// issue_last_event_project_last_event_id with the examined issues' rows by issues_pkey, and,
	// under ancestor= or key=, the starting set's rows of issue_last_event by issue_last_event_pkey.
	issueScanStart issueScanPart = "start"
	// issueScanChain is a parent-chain climb through issues_pkey (the anchor's own chain or the
	// examined/page items' chains).
	issueScanChain issueScanPart = "chain"
	// issueScanPageItem is a read keyed by a page item itself: fetching the page's own issue rows
	// by primary key, counting each page item's direct children through issues_parent_key for
	// `progress`, reading each of its blockers' rows by primary key for their projects
	// (`blocked_by`), or reading its last_event_id from issue_last_event by issue_last_event_pkey.
	issueScanPageItem issueScanPart = "page_item"
	// issueScanUnclassified is a scan of `issues` or `issue_last_event` that fits none of the three
	// parts (a sequential scan, an unkeyed index scan, a project-wide priority_descent or
	// advances_spread scan, or a scan filtering either table outside the starting set). Any
	// unclassified scan fails the check.
	issueScanUnclassified issueScanPart = "unclassified"
)

// issueScanRecord is one scan node of `issues` or `issue_last_event` (Relation) in an analyzed
// plan, with its classification and the rows Postgres read for it: actual rows times loops, plus
// rows removed by filter and index recheck, plus, for issues, heap fetches on an index-only scan.
// A heap fetch of issue_last_event's index-only walk visits the row of an entry the count already
// holds, so the walk's count is its index entries.
type issueScanRecord struct {
	PlanKind  string // "custom" or "generic"
	Statement int
	Relation  string
	Part      issueScanPart
	CTE       string
	Node      explaintest.Node
	RowsRead  float64
}

func (r issueScanRecord) String() string {
	return fmt.Sprintf("[%s stmt#%d %s part=%s cte=%q alias=%q %s cond=%q filter=%q loops=%.0f rows=%.0f remFilter=%.0f remRecheck=%.0f heap=%.0f => read=%.0f]",
		r.PlanKind, r.Statement, r.Relation, r.Part, r.CTE, r.Node.Alias, r.Node.String(),
		r.Node.IndexCond, r.Node.Filter, r.Node.Loops, r.Node.Rows,
		r.Node.RowsRemovedByFilter, r.Node.RowsRemovedByIndexRecheck, r.Node.HeapFetches, r.RowsRead)
}

// issueScanReport holds every scan of `issues` and `issue_last_event` across every statement a
// request sent, under both the custom plan and the generic plan, and, for each plan of a
// changed_after statement, how many issues its changed_candidates term examined (Examined).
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

// statementRows sums RowsRead of planKind's scans of relation's part in the one statement numbered
// statement.
func (rep issueScanReport) statementRows(planKind string, statement int, relation string, part issueScanPart) float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	total := 0.0
	for _, s := range scans {
		if s.Statement == statement && s.Relation == relation && s.Part == part {
			total += s.RowsRead
		}
	}
	return total
}

// maxStatementRows is the most rows of issues of part that any one statement of the request read
// under planKind: a bound each statement holds on its own.
func (rep issueScanReport) maxStatementRows(planKind string, part issueScanPart) float64 {
	return rep.maxStatementRowsOf(planKind, issuesTable, part)
}

// maxStatementRowsOf is maxStatementRows over relation's scans.
func (rep issueScanReport) maxStatementRowsOf(planKind, relation string, part issueScanPart) float64 {
	most := 0.0
	for statement := range rep.Statements {
		most = max(most, rep.statementRows(planKind, statement+1, relation, part))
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

// rowsByPart sums RowsRead across the scans of issues for planKind ("custom" or "generic")
// grouped by part.
func (rep issueScanReport) rowsByPart(planKind string) map[issueScanPart]float64 {
	return rep.rowsByPartOf(planKind, issuesTable)
}

// rowsByPartOf is rowsByPart over relation's scans.
func (rep issueScanReport) rowsByPartOf(planKind, relation string) map[issueScanPart]float64 {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	totals := map[issueScanPart]float64{}
	for _, s := range scans {
		if s.Relation == relation {
			totals[s.Part] += s.RowsRead
		}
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
// names `issues` or `issue_last_event` under custom and generic EXPLAIN (ANALYZE, BUFFERS, FORMAT
// JSON). A changed_after read's examined count with neither ancestor= nor key= names
// issue_last_event alone. A statement that names neither scans neither: the event horizon's
// observation, which a changed_after read runs on the request's own context (sinceHorizon), is
// traced and left unmeasured.
func (rig *v2IssueScanRig) measureRequest(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, issueScanReport) {
	t.Helper()
	return rig.measure(t, req, false)
}

// measureRequestThatMayReadNothing is measureRequest for a request whose answer may need no
// statement, such as a changed_after read whose cursor is at the event horizon.
func (rig *v2IssueScanRig) measureRequestThatMayReadNothing(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, issueScanReport) {
	t.Helper()
	return rig.measure(t, req, true)
}

func (rig *v2IssueScanRig) measure(t *testing.T, req *http.Request, mayReadNothing bool) (*httptest.ResponseRecorder, issueScanReport) {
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
	// that touch neither table, such as the server's event-horizon poller) with traced statements
	// so no statement reading `issues` or `issue_last_event` can escape EXPLAIN measurement.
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
		lower := strings.ToLower(trimmed)
		namesIssues := strings.Contains(lower, issuesTable) || strings.Contains(lower, lastEventTable)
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
			t.Fatalf("untraced wire statement touched issues or issue_last_event: %q (traced had %d entries)", trimmed, len(traced))
		}
	}
	if len(measured) == 0 && !mayReadNothing {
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
// scan of the `issues` and `issue_last_event` tables.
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
			report.Generic = append(report.Generic, collectIssueScans(t, "generic", i+1, stmt.sql, customPlan)...)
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

// collectIssueScans walks planJSON, extracts every node scanning `issues` or `issue_last_event`,
// computes its rowsRead, and assigns it to one of R1's parts. A scan of issue_last_event counts its
// rows returned and removed, its index entries, and leaves out the heap fetches of an index-only
// scan, each a visit of the row of an entry it already counts.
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
		if node.Relation != issuesTable && node.Relation != lastEventTable {
			continue
		}
		rowsRead := math.Round(node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck))
		if node.Relation == issuesTable {
			rowsRead += node.HeapFetches
		}
		cte := cteOf(idx)
		part := classifyIssueScan(sqlText, cte, node, nodes, idx)
		scans = append(scans, issueScanRecord{
			PlanKind:  planKind,
			Statement: stmtNum,
			Relation:  node.Relation,
			Part:      part,
			CTE:       cte,
			Node:      node,
			RowsRead:  rowsRead,
		})
	}
	return scans
}

// classifyIssueScan assigns a scan node of `issues` or `issue_last_event` to one of R1's allowed
// parts or issueScanUnclassified. Any sequential scan or unkeyed index scan is always
// unclassified.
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

	if node.Relation == lastEventTable {
		return classifyLastEventScan(cte, node, indexName)
	}

	// Single-key lookup used by issueRefKeys (`select key from issues where key = $1`).
	if strings.TrimSpace(sqlText) == "select key from issues where key = $1" && indexName == "issues_pkey" {
		return issueScanStart
	}
	// The issue parent= names, read once by its key to test that the reader may read it
	// (issueListParentFilterV2): the first link of the chain of every row the filter keeps.
	if (node.Alias == "named_parent" || strings.HasPrefix(node.Alias, "named_parent_")) && indexName == "issues_pkey" {
		return issueScanChain
	}

	switch cte {
	case "ancestor_walk":
		if indexName == "issues_parent_key" || indexName == "issues_pkey" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "candidates", "matched", "changed_candidates":
		if indexName == "issues_pkey" {
			return issueScanStart
		}
		return issueScanUnclassified
	case "anchor_chain", "subjects_chain", "filter_chain", "priority_resolved_chain", "advances_chain", "repo_chain", "comp_chain":
		if indexName == "issues_pkey" {
			return issueScanChain
		}
		return issueScanUnclassified
	case "priority_descent", "advances_spread", "advances_above":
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
		// A page item's blocker's row read by primary key for its project (`from issues blocker
		// where blocker.key = l.target_key`).
		if (node.Alias == "blocker" || strings.HasPrefix(node.Alias, "blocker_")) && indexName == "issues_pkey" {
			return issueScanPageItem
		}
	}

	return issueScanUnclassified
}

// classifyLastEventScan assigns a keyed scan node of `issue_last_event` to one of R1's parts, as
// classifyIssueScan does a scan of issues: in changed_candidates, the changed_after walk of either
// index that holds its order is the starting set; in candidates, the starting set's own rows read
// by key (issue_last_event_pkey) are; outside every term, a page item's own row read by key for its
// last_event_id (`from issue_last_event l where l.key = i.key`) is that item's. Any other is
// unclassified.
func classifyLastEventScan(cte string, node explaintest.Node, indexName string) issueScanPart {
	switch cte {
	case "changed_candidates":
		if indexName == "issue_last_event_last_event_id" || indexName == "issue_last_event_project_last_event_id" {
			return issueScanStart
		}
	case "candidates":
		if indexName == "issue_last_event_pkey" {
			return issueScanStart
		}
	case "":
		if (node.Alias == "l" || strings.HasPrefix(node.Alias, "l_")) && indexName == "issue_last_event_pkey" {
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
