package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The two readers of TestPriorityAndAdvancesReadEachKeySetOnceNotOncePerIssue beside person-0, who
// may read every project, each a restricted member, who sees a project by its access list alone.
// keySetWalkReader is on the list of Production's largest project alone: it may read 7,558 of the
// corpus's 17,502 issues, fewer than it may not, so it reads its cut roots from the parents of the
// issues it may read (v2ReaderCutsFromSeen). keySetCutReader is on the list of every project but
// the one of fewest issues, so it reads them from the children of the issues it may not
// (v2ReaderCutsFromHidden).
const (
	keySetWalkReader = "largest-project-reader@example.com"
	keySetCutReader  = "every-project-but-one-reader@example.com"
)

// The key sets a read tests each issue against (issueListFilters says why each is a term computed
// once): priorityKeySets hold the issues that inherit a priority, the walking terms'
// (issuePriorityFilterTerms, issuePriorityFilterTermsV2WithAccess), and those that resolve one
// from beyond a cut, the stored texts' (issueChainFilterTermsV2Stored); advancesKeySets hold the
// issues that advance a priority.
var (
	priorityKeySets = []string{"priority_inherited", "priority_tainted"}
	advancesKeySets = []string{"advancing"}
)

// keySetTenfoldIssues is the issues of issuelistseed.Tenfold, at whose data the test's last plan of
// each statement is made.
const keySetTenfoldIssues = 163710

// keySetRead is one read of the test: target as reader, and the key sets its statements test each
// issue against.
type keySetRead struct {
	reader, target string
	sets           []string
}

// A priority= or advances= read tests each issue against its key set read once, not once for each
// issue it tests: in each plan of each statement the read sends, every scan of a key set of the read
// (priorityKeySets, advancesKeySets), or of a term read from one, runs at most once, and so does
// each node above it up to the subplan it runs under, that subplan's root included. A subplan that
// is not hashed runs again for each issue it tests, and so does the inner side of a nested loop.
// advances=none's stored text tests no key set (issueListAdvancesFilterV2Stored): each node that
// runs builds no advancing, a reader whose chain is cut reads advances_tainted once, and a node that
// reads priority_members once for each issue is a probe of its issue_key index
// (storedNoneProbeFaults).
//
// The reads are those whose key sets are the largest, on Production's corpus, on both routes:
// priority=none, every level and none at once, which keeps every issue, the four levels without
// none, which keep most issues but not all, and advances=none, each as keySetWalkReader, as
// person-0 and as keySetCutReader. Each is made before the fills of priority_members and
// issue_resolved end, when /api/v2 sends the walking terms, and once they end, when it sends the
// stored texts; /api/v1's listing of the largest project and of every project,
// which reads the walking terms always, is read before.
//
// Each statement is run under the plan made for its arguments and under the generic plan, and again
// under the plan made for its arguments at the work_mem the server runs it at, cut by the corpus's
// issues over keySetTenfoldIssues: the work_mem of a plain /api/v2 read's transaction
// (inPlainReadSnapshot) for an /api/v2 read, and the database's for /api/v1's. Postgres hashes a
// subplan only while its estimated rows, at their width, fit in hash_mem, a multiple of work_mem,
// and its estimates grow with the issues, so that plan is the one the server's statement gets over
// Tenfold's issues. A plain /api/v2 read runs the plan made for its arguments alone.
func TestPriorityAndAdvancesReadEachKeySetOnceNotOncePerIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, corpus := openSeededCorpus(t, issuelistseed.Production)
	seedExec(t, database, "two restricted members", `insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`,
		keySetWalkReader, keySetCutReader)
	seedExec(t, database, "the walk reader on the largest project's access list", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))`,
		corpus.LargestProject, keySetWalkReader, issuelistseed.Login(0))
	seedExec(t, database, "the cut reader on every access list but the smallest project's", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select p.key, 'person', $1, jsonb_build_object('kind', 'user', 'id', $2::text)
		from projects p
		where p.key <> (select key from projects order by next_number, key limit 1)`,
		keySetCutReader, issuelistseed.Login(0))
	vacuumV2PageCorpus(t, database)
	for _, reader := range []struct {
		login, clause string
	}{{keySetWalkReader, v2ReaderCutsFromSeen}, {keySetCutReader, v2ReaderCutsFromHidden}} {
		viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: reader.login, Credential: personCredential, Proven: true})
		if err != nil {
			t.Fatalf("resolve %s: %v", reader.login, err)
		}
		var holds bool
		if err := database.Pool.QueryRow(ctx, `select `+strings.ReplaceAll(reader.clause, "$19", "$1"), access.VisibilityArgument(viewer)).Scan(&holds); err != nil || !holds {
			t.Fatalf("%s, who sees %v, reads as the clause the test reads it by: %t (%v), want true", reader.login, viewer.Sees, holds, err)
		}
	}
	if viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: keySetWalkReader, Credential: personCredential, Proven: true}); err != nil || !slices.Equal(viewer.Sees, []string{corpus.LargestProject}) {
		t.Fatalf("%s sees %v (%v), want %s alone", keySetWalkReader, viewer.Sees, err, corpus.LargestProject)
	}
	databaseWorkMem := workMemOf(t, ctx, database.Pool)

	everyLevel := "priority=0&priority=1&priority=2&priority=3&priority=none"
	fourLevels := "priority=0&priority=1&priority=2&priority=3"
	var reads []keySetRead
	for _, route := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.LargestProject + "/issues"} {
		reads = append(reads,
			keySetRead{keySetWalkReader, route + "?priority=none&limit=250", priorityKeySets},
			keySetRead{keySetWalkReader, route + "?" + everyLevel + "&limit=250", priorityKeySets},
			keySetRead{issuelistseed.Login(0), route + "?" + everyLevel + "&limit=250", priorityKeySets},
			keySetRead{keySetCutReader, route + "?" + everyLevel + "&limit=250", priorityKeySets},
			keySetRead{keySetWalkReader, route + "?" + fourLevels + "&limit=250", priorityKeySets},
			keySetRead{issuelistseed.Login(0), route + "?" + fourLevels + "&limit=250", priorityKeySets},
			keySetRead{keySetCutReader, route + "?" + fourLevels + "&limit=250", priorityKeySets},
			keySetRead{keySetWalkReader, route + "?advances=none&limit=250", advancesKeySets},
			keySetRead{issuelistseed.Login(0), route + "?advances=none&limit=250", advancesKeySets},
			keySetRead{keySetCutReader, route + "?advances=none&limit=250", advancesKeySets},
		)
	}
	names := v2TextNames()
	for _, phase := range []struct {
		name   string
		filled bool
		reads  []keySetRead
	}{
		{"before the fills end", false, append(slices.Clone(reads),
			keySetRead{issuelistseed.Login(0), "/api/v1/issues?project=" + corpus.LargestProject + "&priority=none&limit=250", priorityKeySets},
			keySetRead{issuelistseed.Login(0), "/api/v1/issues?priority=none&limit=250", priorityKeySets},
		)},
		{"once the fills end", true, reads},
	} {
		t.Run(phase.name, func(t *testing.T) {
			recordV2ChainFills(t, database, phase.filled)
			trace := &speedTrace{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
			var plainWorkMem int64
			if err := served.inPlainReadSnapshot(ctx, func(tx pgx.Tx) error {
				plainWorkMem = workMemOf(t, ctx, tx)
				return nil
			}); err != nil {
				t.Fatalf("read a plain read's work_mem: %v", err)
			}
			for _, read := range phase.reads {
				workMem := databaseWorkMem
				if strings.HasPrefix(read.target, "/api/v2/") {
					workMem = plainWorkMem
				}
				stressed := fmt.Sprintf("set local work_mem = '%dkB'", workMem*int64(corpus.Issues)/keySetTenfoldIssues/1024)
				for _, statement := range keySetStatements(t, handler, trace, read) {
					name := cmp.Or(names[statement.sql], "the /api/v1 listing")
					if stored := strings.Contains(name, "_stored"); stored != phase.filled {
						t.Errorf("%s as %s sent %s, a stored text %t, want %t", read.target, read.reader, name, stored, phase.filled)
					}
					for _, plan := range keySetPlans(t, database, statement, stressed) {
						what := fmt.Sprintf("%s as %s, %s under the %s plan", read.target, read.reader, name, plan.kind)
						if phase.filled && strings.Contains(read.target, "advances=none") {
							if faults := storedNoneProbeFaults(plan.nodes, read.reader != issuelistseed.Login(0)); len(faults) > 0 {
								t.Errorf("%s does not probe the stored membership for each issue:\n%s\n%s", what, strings.Join(faults, "\n"), plan.outline)
							}
							continue
						}
						if keySetScans(plan.nodes, read.sets) == 0 {
							t.Errorf("%s reads none of %v, so it proves nothing:\n%s", what, read.sets, plan.outline)
						}
						if repeated := keySetReadsPerIssue(plan.nodes, read.sets); len(repeated) > 0 {
							t.Errorf("%s reads its key set once for each issue it tests:\n%s\n%s", what, strings.Join(repeated, "\n"), plan.outline)
						}
					}
				}
			}
		})
	}
}

// workMemOf is the work_mem, in bytes, that statements on queryer run at.
func workMemOf(t *testing.T, ctx context.Context, queryer explaintest.Queryer) int64 {
	t.Helper()
	var workMem int64
	if err := queryer.QueryRow(ctx, `select pg_size_bytes(current_setting('work_mem'))`).Scan(&workMem); err != nil {
		t.Fatalf("read work_mem: %v", err)
	}
	return workMem
}

// keySetStatements makes one GET of read's target as its reader on a context trace counts, holds it
// to 200 OK and to a page of at least one issue, and answers each statement it sent that names one
// of read's key sets.
func keySetStatements(t *testing.T, handler http.Handler, trace *speedTrace, read keySetRead) []speedStatement {
	t.Helper()
	trace.take()
	request := newDispatchRequest(t, http.MethodGet, read.target, nil, read.reader)
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%.300s", read.target, read.reader, response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"key":`) {
		t.Fatalf("GET %s as %s answered no issue, so its plans prove nothing: %.300s", read.target, read.reader, response.Body.String())
	}
	sent, _ := trace.take()
	named := slices.DeleteFunc(sent, func(statement speedStatement) bool {
		return !slices.ContainsFunc(read.sets, func(set string) bool { return strings.Contains(statement.sql, set) })
	})
	if len(named) == 0 {
		t.Fatalf("GET %s as %s sent no statement that names %v, of the %d it sent", read.target, read.reader, read.sets, len(sent))
	}
	return named
}

// keySetPlans are the plans of statement the test holds: the plan made for its arguments and the
// generic plan (readV2StatementPlans), and the plan made for its arguments under stressed, a
// `set local` of work_mem.
func keySetPlans(t *testing.T, database *store.Store, statement speedStatement, stressed string) []v2StatementPlan {
	t.Helper()
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.sql, []string{stressed}, statement.arguments...)
	return append(readV2StatementPlans(t, database, statement), v2StatementPlan{
		kind: "custom (" + stressed + ")", nodes: explaintest.Nodes(t, plan), outline: explaintest.Outline(t, plan),
	})
}

// keySetTerms are sets and every term whose own plan scans one of them outside a subplan, over
// nodes, explaintest.Nodes' answer: the terms a read takes from them. A term whose plan only tests
// rows against one through a subplan, as `matched` does, is not one of them.
func keySetTerms(nodes []explaintest.Node, sets []string) map[string]bool {
	terms := map[string]bool{}
	for _, set := range sets {
		terms[set] = true
	}
	for grown := true; grown; {
		grown = false
		for root, node := range nodes {
			term, ok := strings.CutPrefix(node.SubplanName, "CTE ")
			if !ok || terms[term] {
				continue
			}
			for _, at := range explaintest.Subtree(nodes, root) {
				if terms[nodes[at].CTE] && nodes[at].Subplan == "" {
					terms[term], grown = true, true
					break
				}
			}
		}
	}
	return terms
}

// keySetScans is how many scans of one of sets, or of a term read from one, nodes holds.
func keySetScans(nodes []explaintest.Node, sets []string) int {
	terms := keySetTerms(nodes, sets)
	scans := 0
	for _, node := range nodes {
		if terms[node.CTE] {
			scans++
		}
	}
	return scans
}

// keySetReadsPerIssue names each node of nodes, explaintest.Nodes' answer, that runs more than once
// and reads one of sets or a term read from one: the scan itself, or a node above it up to the
// subplan it runs under, that subplan's root included. A term's own plan runs once, as the
// statement's init plan, so the climb ends at its root too. A recursive term reads its own work
// table once for each level of its walk, not for each issue a read tests, so that WorkTable Scan
// is not one of them.
func keySetReadsPerIssue(nodes []explaintest.Node, sets []string) []string {
	terms := keySetTerms(nodes, sets)
	var repeated []string
	named := map[int]bool{}
	for scan, node := range nodes {
		if !terms[node.CTE] || node.Type == "WorkTable Scan" {
			continue
		}
		for at := scan; at >= 0; at = nodes[at].Parent {
			above := nodes[at]
			if above.Loops > 1 && !named[at] {
				named[at] = true
				repeated = append(repeated, fmt.Sprintf("%s runs %.0f times, reading %s", above, above.Loops, node.CTE))
			}
			if above.SubplanName != "" && (above.Subplan == above.SubplanName || strings.HasPrefix(above.SubplanName, "CTE ")) {
				break
			}
		}
	}
	return repeated
}

// storedNoneProbeFaults names each node of nodes, explaintest.Nodes' answer for advances=none's
// stored text, that does what that text must not: build advancing, every live membership of every
// project, in a node that runs; read advances_tainted once for each issue, or not at all where cut
// says the reader's chain is cut; or read priority_members once for each issue other than as a
// probe of its issue_key index by the issue's key. A term's own plan runs once, as the statement's
// init plan, so a scan inside one is no read for each issue.
func storedNoneProbeFaults(nodes []explaintest.Node, cut bool) []string {
	var faults []string
	for _, node := range nodes {
		if node.CTE == "advancing" && node.Loops > 0 {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times: the text builds advancing", node, node.Loops))
		}
	}
	if cut {
		if keySetScans(nodes, []string{"advances_tainted"}) == 0 {
			faults = append(faults, "it reads no advances_tainted, so it proves nothing")
		}
		faults = append(faults, keySetReadsPerIssue(nodes, []string{"advances_tainted"})...)
	}
	for at, node := range nodes {
		if node.Relation != "priority_members" || node.Loops <= 1 || insideTerm(nodes, at) {
			continue
		}
		if !strings.HasPrefix(node.Type, "Index") || !strings.Contains(node.IndexCond, "issue_key = i.key") {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times, not as a probe of its issue_key index", node, node.Loops))
		}
	}
	return faults
}

// insideTerm reports whether the node at at of nodes runs inside a term's own plan (a CTE).
func insideTerm(nodes []explaintest.Node, at int) bool {
	for ; at >= 0; at = nodes[at].Parent {
		if strings.HasPrefix(nodes[at].SubplanName, "CTE ") {
			return true
		}
	}
	return false
}
