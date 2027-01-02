//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	searchAtCutRoleWord    = "zqpastrole"
	searchAtCutAskEdits    = 40
	searchAtCutVersionRows = 3
)

type searchAtCutForeignLoss struct{ table, column, holds, lookup, repairedBy string }

var searchAtCutForeignLosses = []searchAtCutForeignLoss{
	{table: "events", column: "payload", repairedBy: "dispatch://INFRA-7885"},
	{table: "artifact_deletions", repairedBy: "dispatch://INFRA-7885"},
	{table: "asks", holds: "pg_input_is_valid(a.id, 'uuid')", lookup: "(r.id = CASE WHEN pg_input_is_valid(a.id, 'uuid'::text)", repairedBy: "dispatch://INFRA-7885"},
	{table: "artifacts", holds: "from artifacts a where a.id = coalesce(k.artifact_id, k.block_artifact_id) limit 1",
		lookup: "(a.id = COALESCE(a.artifact_id, COALESCE((((s.payload -> 'block_artifact'::text) ->> 'id'::text))::uuid, a.block_artifact_id)))", repairedBy: "dispatch://INFRA-7885"},
	{table: "graph_nodes", repairedBy: "dispatch://INFRA-10021"},
	{table: "comments", holds: "c.id = (case when tv.id ~", lookup: "(c.id = CASE WHEN (v.id ~ '", repairedBy: "dispatch://INFRA-8556"},
	{table: "ask_block_texts", repairedBy: "dispatch://INFRA-8556"},
	{table: "comment_block_texts", repairedBy: "dispatch://INFRA-8556"},
	{table: "document_blocks", repairedBy: "dispatch://INFRA-8556"},
}

func (l searchAtCutForeignLoss) covers(fault storetest.IndexFault, lookup string) bool {
	return fault.Table == l.table && (l.column == "" || slices.Contains(fault.Without, l.column)) &&
		strings.Contains(fault.SQL, l.holds) && strings.Contains(lookup, l.lookup)
}

func searchAtCutRepairs(fault storetest.IndexFault) ([]string, bool) {
	lookups := fault.Lookups
	if len(lookups) == 0 {
		lookups = []string{""}
	}
	var repairs []string
	for _, lookup := range lookups {
		at := slices.IndexFunc(searchAtCutForeignLosses, func(loss searchAtCutForeignLoss) bool { return loss.covers(fault, lookup) })
		if at < 0 {
			return nil, false
		}
		repairs = append(repairs, searchAtCutForeignLosses[at].repairedBy)
	}
	slices.Sort(repairs)
	return slices.Compact(repairs), true
}

func searchAtCutVersionRowsRead(t *testing.T, database *store.Store, role, ask string, cut asof.Cut) float64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the ask's version: %v", err)
	}
	defer tx.Rollback(ctx)
	if role != "" {
		if _, err := tx.Exec(ctx, "set local role "+role); err != nil {
			t.Fatalf("become %s: %v", role, err)
		}
		if err := store.SetViewer(ctx, tx, store.Viewer{Open: true, Sees: []string{"SEEN"}}); err != nil {
			t.Fatalf("set the viewer of %s: %v", role, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (analyze, format json) select v.body from (select $1::uuid as id) k cross join `+
		searchkit.SearchAsOfVersionAtForTest("ask", "k.id::text", "n.body, n.project_key", cut.Literal()), ask).Scan(&raw); err != nil {
		t.Fatalf("read the ask's version at the cut as %q: %v", role, err)
	}
	var rows float64
	for _, read := range explaintest.ScanReads(t, explaintest.OnePlan(t, raw)) {
		if read.Relation == "search_text_versions" {
			rows += read.RowsRead
		}
	}
	return rows
}

// TestASearchAtAPastTimeKeepsItsIndexesUnderTheRequestRole: alice comments the word on an issue of SEEN and on one of
// HIDDEN before a cut, asks a question that holds it on SEEN's issue and rewords it 40 times, writes a document of SEEN
// that holds it, and comments once more on SEEN after the cut. The question's window is embedded.
// A keyword search and a search by meaning at the cut each answer the same on the owner's pool and on the request pool,
// for alice and for bob, with every project public and with HIDDEN private to alice: the keyword search finds the two
// comments before the cut, the search by meaning finds the question, and once HIDDEN is private bob finds nothing of
// HIDDEN. The searches read the question's text at the cut (searchkit.SearchAsOfVersionAtForTest), and that read takes
// at most 3 rows of search_text_versions as the owner and as the request role, though the question has 41 versions. On
// PostgreSQL 18.7 and later no statement of the searches loses an index as the request role that the owner uses, apart
// from the lookups that searchAtCutForeignLosses names by their owner's index condition, each with the work that
// repairs it; an entry without a lookup names each read of its table. An older server keeps the indexes of leaky
// conditions too, so the test logs that the index check is not applicable there.
func TestASearchAtAPastTimeKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutRoleWord: apitest.QueryVector()}}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: core.MeaningVectorArmsOn})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	seenIssue := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hiddenIssue := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	comment := func(issue, body string) string {
		t.Helper()
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": body}, "alice")).ID
	}
	seenComment := comment(seenIssue, "The "+searchAtCutRoleWord+" plan holds")
	hiddenComment := comment(hiddenIssue, "The "+searchAtCutRoleWord+" "+searchAtCutRoleWord+" plan is hidden")
	ask := apitest.CreateSearchAsk(t, handler, seenIssue, "Does the "+searchAtCutRoleWord+" plan hold?")
	for edit := range searchAtCutAskEdits {
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/asks/"+ask,
			map[string]any{"question": fmt.Sprintf("Does the %s plan hold after %d rewordings?", searchAtCutRoleWord, edit+1)}, "alice")
	}
	testserver.CreateProjectDocument(t, handler, "SEEN", "Seen plan", "# Seen plan\n\nThe "+searchAtCutRoleWord+" plan of the quarter.\n")
	apitest.EmbedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	laterComment := comment(seenIssue, "A later "+searchAtCutRoleWord+" note")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	apitest.FillTextVersionsPast(t, database, cut)

	searches := []struct{ name, target string }{
		{"keyword search", testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutRoleWord}, "keywords_only": {"true"}}.Encode(), cut)},
		{"search by meaning", testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutRoleWord}}.Encode(), cut)},
	}
	public := map[string]map[string]json.RawMessage{}
	for _, search := range searches {
		for _, login := range []string{"alice", "bob"} {
			answer := treeSearchAnswer(t, handler, t.Context(), search.target, login)
			public[search.name+" "+login] = answer
			found := originHitIDs(t, answer)
			switch search.name {
			case "keyword search":
				if !slices.Contains(found, seenComment) || !slices.Contains(found, hiddenComment) || slices.Contains(found, laterComment) {
					t.Fatalf("every project public, the policies off: %s's %s finds %v at the cut, want the comments %s and %s and not %s, written after it",
						login, search.name, found, seenComment, hiddenComment, laterComment)
				}
			default:
				if !slices.Contains(found, ask) || slices.Contains(found, laterComment) {
					t.Fatalf("every project public, the policies off: %s's %s finds %v at the cut, want the question %s and not the comment %s, written after it",
						login, search.name, found, ask, laterComment)
				}
			}
		}
	}

	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	requests := testserver.WatchedRoutesOnRequests(t, database, served, roles, "GET /api/v1/search/results")
	requireRole := func(when string) {
		t.Helper()
		roles.Swap(&storetest.RequestRoles{}).Require(t, when, store.RequestRole)
	}
	judged, statements := storetest.WithOwnRequestStatements(t.Context())
	pools := []struct {
		name string
		on   http.Handler
	}{{"the owner's pool", handler}, {"the request pool", requests}}
	for _, search := range searches {
		for _, pool := range pools {
			for _, login := range []string{"alice", "bob"} {
				if got, want := encodedJSON(t, treeSearchAnswer(t, pool.on, judged, search.target, login)), encodedJSON(t, public[search.name+" "+login]); got != want {
					t.Errorf("every project public, on %s: %s's %s at the cut answers %s, want %s", pool.name, login, search.name, got, want)
				}
			}
		}
	}
	requireRole("every project public")

	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	for _, search := range searches {
		private := map[string]string{}
		for _, pool := range pools {
			for _, login := range []string{"alice", "bob"} {
				answer := treeSearchAnswer(t, pool.on, judged, search.target, login)
				found := originHitIDs(t, answer)
				switch login {
				case "alice":
					if got, want := encodedJSON(t, answer), encodedJSON(t, public[search.name+" alice"]); got != want {
						t.Errorf("HIDDEN private, on %s: alice, who sees every project, answers %s to the %s at the cut, want what she answered while every project was public, %s",
							pool.name, got, search.name, want)
					}
				case "bob":
					want := seenComment
					if search.name != "keyword search" {
						want = ask
					}
					if !slices.Contains(found, want) || slices.Contains(found, hiddenComment) {
						t.Errorf("HIDDEN private, on %s: bob's %s finds %v at the cut, want %s of SEEN and not the comment %s of HIDDEN",
							pool.name, search.name, found, want, hiddenComment)
					}
				}
				if earlier, ok := private[login]; ok && earlier != encodedJSON(t, answer) {
					t.Errorf("HIDDEN private: %s's %s at the cut answers %s on %s and %s on the owner's pool, want one answer",
						login, search.name, encodedJSON(t, answer), pool.name, earlier)
				}
				private[login] = encodedJSON(t, answer)
			}
		}
	}
	requireRole("HIDDEN private")

	texts := statements.Texts()
	if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, "public.dispatch_text_version_search_keys(") }) {
		t.Errorf("the searches at the cut sent no statement as %s that finds the words through dispatch_text_version_search_keys: %d statements",
			store.RequestRole, len(texts))
	}
	versionAt := strings.Split(searchkit.SearchAsOfVersionAtForTest("ask", "k.id::text", "n.body, n.project_key", "\x00"), "\x00")
	if !slices.ContainsFunc(texts, func(text string) bool {
		return !slices.ContainsFunc(versionAt, func(part string) bool { return !strings.Contains(text, part) })
	}) {
		t.Errorf("the searches at the cut sent no statement that reads a question's text at the cut as searchkit.SearchAsOfVersionAtForTest reads it: %d statements", len(texts))
	}
	for _, role := range []string{"", store.RequestRole} {
		if rows := searchAtCutVersionRowsRead(t, database, role, ask, cut); rows > searchAtCutVersionRows {
			t.Errorf("the read of the question's text at the cut as %q takes %.0f rows of search_text_versions, want at most %d of its %d versions",
				cmp.Or(role, "the owner"), rows, searchAtCutVersionRows, searchAtCutAskEdits+1)
		}
	}

	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	if !loses {
		t.Logf("the index check of the searches at the cut is not applicable here: PostgreSQL %s keeps the index conditions that leaky forms lose on PostgreSQL 18.7 and later", server)
		return
	}
	for _, fault := range statements.LostIndexes(t) {
		if fault.Check || fault.Refused != nil {
			t.Logf("not a proven loss in a search at the cut: %s", fault)
			continue
		}
		if repairs, ok := searchAtCutRepairs(fault); ok {
			t.Logf("a loss that %s repairs, in a search at the cut: %s", strings.Join(repairs, " and "), fault)
			continue
		}
		t.Errorf("a search at the cut as %s loses an index of %s (PostgreSQL %s): %s", store.RequestRole, fault.Table, server, fault)
	}
}
