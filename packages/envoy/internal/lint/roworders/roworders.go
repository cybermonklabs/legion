package roworders

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "roworders",
	Doc:      "reports a statement of a non-test file of internal/dispatch that locks rows of a table in an order that roworders.Orders does not give for the table",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Orders is the order in which the server's statements lock several rows of a table, so that no two of them wait for each
// other. Where the table takes keys of row security from another one, a trigger locks its rows too, and a test of the
// store holds this order against the registry's (store.RowSecurityClasses). A further order of a table leaves out leading
// columns that the statement gives one value.
var Orders = map[string][]string{
	"agent_sessions":               {"id"},
	"architecture_sources":         {"id"},
	"ask_followers":                {"ask_id, session_id"},
	"asks":                         {"id"},
	"block_refs":                   {"artifact_id, block_id, to_kind, to_id, kind"},
	"ci_check_runs":                {"check_run_id"},
	"ci_check_suites":              {"check_suite_id"},
	"ci_commit_statuses":           {"lower(repo), head_sha, context"},
	"ci_workflow_jobs":             {"job_id"},
	"ci_workflow_runs":             {"run_id, run_attempt"},
	"delivery_pull_requests":       {`repo collate "c", number`},
	"document_block_versions":      {"artifact_id"},
	"document_blocks":              {"artifact_id, block_id"},
	"embeddings":                   {"kind, id"},
	"events":                       {"id"},
	"going_runs":                   {"id"},
	"graph_nodes":                  {"kind, id", "id"},
	"merge_window_base_moves_owed": {"base_ref"},
	"messages":                     {"created_at, id"},
	"podview_metric_cache":         {"session_id"},
	"pull_request_heads":           {`repo collate "c", number`, `repo collate "c"`},
	"pull_request_link_reads":      {"number"},
	"pull_request_window_facts":    {"number"},
	"refs":                         {"to_kind, to_id"},
	"user_agent_reply_read":        {"reply_id"},
	"user_agent_thread_dismissed":  {"message_id"},
	"user_threads":                 {"thread_id"},
}

const (
	dispatch = "internal/dispatch/"
	// The generator's own statements take the order from the registry.
	generated = dispatch + "store/row_security_"
)

var (
	rowLock   = regexp.MustCompile(`\bfor (?:no key )?update(?: of (\w+))?( skip locked| nowait)?`)
	oneRow    = regexp.MustCompile(` limit 1$`)
	limited   = regexp.MustCompile(` limit \S+$`)
	qualifier = regexp.MustCompile(`\b[a-z_]\w*\.`)
	relation  = regexp.MustCompile(`\b(?:from|join) (?:only )?(?:"?public"?\.)?"?(\w+)"?`)
	renamed   = regexp.MustCompile(`^(?: as)? (\w+)`)
)

type lock struct{ table, order string }

// locksOf reads each lock of rows in an order that a statement takes and waits for. It passes over a lock of one row.
func locksOf(statement string) []lock {
	var found []lock
	for _, at := range rowLock.FindAllStringSubmatchIndex(statement, -1) {
		if at[4] >= 0 {
			continue
		}
		before := strings.TrimSpace(statement[:at[0]])
		start := strings.LastIndex(before, "order by ")
		if start < 0 {
			continue
		}
		order := before[start+len("order by "):]
		if strings.Contains(order, " from ") || strings.Count(order, "(") != strings.Count(order, ")") || oneRow.MatchString(order) {
			continue
		}
		order = qualifier.ReplaceAllString(limited.ReplaceAllString(order, ""), "")
		named := ""
		if at[2] >= 0 {
			named = statement[at[2]:at[3]]
		}
		if table := tableOf(before[:start], named); table != "" {
			found = append(found, lock{table: table, order: order})
		}
	}
	return found
}

// tableOf reads which table the lock takes. It answers none for a part of a statement that names only the table's alias:
// the statement that holds the part is read whole.
func tableOf(before, alias string) string {
	relations := relation.FindAllStringSubmatchIndex(before, -1)
	slices.Reverse(relations)
	for _, at := range relations {
		table := before[at[2]:at[3]]
		as := renamed.FindStringSubmatch(before[at[1]:])
		if alias == "" || table == alias || as != nil && as[1] == alias {
			return table
		}
	}
	return ""
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	for _, file := range folded.Files {
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if file.Test || !ok || !strings.HasPrefix(site.Path, dispatch) || strings.HasPrefix(site.Path, generated) {
			continue
		}
		seen := map[string]bool{}
		for _, statement := range file.Statements() {
			for _, held := range locksOf(statement.Text) {
				if slices.Contains(Orders[held.table], held.order) {
					continue
				}
				offence := fmt.Sprint(statement.Expr.Pos(), held)
				if seen[offence] {
					continue
				}
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "a statement locks rows of %s in the order %q, and roworders.Orders gives %q: "+
					"two statements that take the same rows in different orders can wait for each other, so take them in the order given, "+
					"or enter the table's order there, and in store.RowSecurityClasses where the table takes its keys from another one",
					held.table, held.order, Orders[held.table])
			}
		}
	}
	return nil, nil
}
