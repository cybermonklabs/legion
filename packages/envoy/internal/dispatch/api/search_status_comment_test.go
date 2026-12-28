package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestStatusCommentSearchAtACutUsesVisibleText(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.database.TextVersionsReachMargin = asOfReachMargin
	parent := rig.issue(t, brokerTestProject, "Parent of a past change", nil)
	hidden := rig.issue(t, privateTestProject, "Child of a past change", nil)
	visible := rig.issue(t, brokerTestProject, "Visible child of a past change", nil)
	body := "Dispatch reopened " + hidden + " because " + parent + ".\n\n- " + hidden +
		" moved from `triage` to `done` (`include_children`)\n- " + visible +
		" moved from `in_progress` to `done` (`include_children`)"
	id := storeLegacyStatusComment(t, rig, parent, body)
	awaitBackgroundWrites(t, rig.served)
	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	if _, err := rig.database.Pool.Exec(t.Context(), `update comments set body = 'Replacement wording' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")

	for _, tc := range []struct {
		name, query, token, snippet string
	}{
		{"authorized hidden term", "triage", "", "triage"},
		{"restricted hidden term", "triage", scopedToken, ""},
		{"restricted visible term with exclusion", "in_progress -triage", scopedToken, "in_progress"},
		{"restricted exclusion alone", "-triage", scopedToken, "reopened an issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := keywords(tc.query)
			query.Set("kind", "comment")
			path := withAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
			var response *httptest.ResponseRecorder
			if tc.token == "" {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.send(t, tc.token, http.MethodGet, path, nil)
			}
			requireTaken(t, "search past comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if tc.snippet == "" {
				if answer.Total != 0 || answer.Reachable != 0 || len(answer.Results) != 0 {
					t.Fatalf("the hidden term matched at the cut: %s", response.Body)
				}
				return
			}
			if answer.Total != 1 || answer.Reachable != 1 || len(answer.Results) != 1 || answer.Results[0].ID != id {
				t.Fatalf("want the one matching comment from the cut: %s", response.Body)
			}
			snippet := withoutHighlight.Replace(answer.Results[0].Snippet)
			if !strings.Contains(snippet, tc.snippet) {
				t.Errorf("want the matching snippet from the cut: %s", response.Body)
			}
			if tc.token != "" && (strings.Contains(snippet, "triage") || strings.Contains(snippet, hidden)) {
				t.Errorf("the snippet contained private text from the cut: %s", response.Body)
			}
		})
	}
}

func TestStatusCommentSearchExclusionAloneKeepsOrdinaryText(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child moved to another status", nil)
	body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
	systemID := storeLegacyStatusComment(t, rig, parent, body)
	posted := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": body})
	requireTaken(t, "post identical text as a person", posted, http.StatusCreated)
	personID := decodeBody[model.Comment](t, posted).ID
	rig.makePrivate(t)

	for _, tc := range []struct{ query, id, snippet string }{
		{"-triage", systemID, "an issue moved"},
		{"triage", personID, "triage"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			query := keywords(tc.query)
			query.Set("kind", "comment")
			request := rig.caller.presenting(t, http.MethodGet, "/api/v1/search?"+query.Encode(), scopedToken, nil)
			if strings.HasPrefix(tc.query, "-") {
				// Every item without the word matches, so the count reads the whole index and no plan can avoid it.
				own, _ := storetest.WithOwnRequestStatements(request.Context())
				request = request.WithContext(own)
			}
			response := rig.serve(request)
			requireTaken(t, "search present comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if answer.Total != 1 || answer.Reachable != 1 || len(answer.Results) != 1 ||
				answer.Results[0].ID != tc.id || !strings.Contains(answer.Results[0].Snippet, tc.snippet) {
				t.Fatalf("want the one comment whose visible text meets %q: %s", tc.query, response.Body)
			}
		})
	}
}

func TestStatusCommentSearchFindsACommentByTheWordsItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	onParent := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n- "+hidden+" moved from `triage` to `done` (`include_children`)")
	onHidden := storeLegacyStatusComment(t, rig, hidden, "Dispatch changed the issues below.\n\n- "+parent+" moved from `todo` to `done` (`include_children`)")
	rig.makePrivate(t)

	for _, tc := range []struct {
		name, query          string
		restricted, everyone []string
	}{
		{"the hidden issue's key", privateTestProject, nil, []string{onParent}},
		{"a visible word", "moved", []string{onParent}, []string{onParent, onHidden}},
		{"an exclusion alone", "-triage", []string{onParent}, []string{onHidden}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := keywords(tc.query)
			query.Set("kind", "comment")
			path := "/api/v1/search/results?" + query.Encode()
			for reader, read := range map[string]struct {
				response *httptest.ResponseRecorder
				want     []string
			}{
				"a reader of the parent's project alone": {rig.send(t, scopedToken, http.MethodGet, path, nil), tc.restricted},
				"a reader of both projects":              {rig.asPerson(t, http.MethodGet, path, nil), tc.everyone},
			} {
				requireTaken(t, "search as "+reader, read.response, http.StatusOK)
				answer := decodeBody[displaymodel.SearchResponse](t, read.response)
				var got []string
				for _, hit := range answer.Results {
					got = append(got, hit.ID)
				}
				slices.Sort(got)
				want := slices.Sorted(slices.Values(read.want))
				if !slices.Equal(got, want) || answer.Total != len(want) || answer.Reachable != len(want) {
					t.Errorf("%s finds %v, total %d, reachable %d; want %v and as many of each", reader, got, answer.Total, answer.Reachable, want)
				}
			}
		})
	}
}

// TestAStatusCommentsHiddenLineGivesItNoMeaning: the vector of a generated comment is made from its stored text, so while
// a line of it can be hidden the vector neither finds the comment nor lifts it above its place by words. The lift while
// every project is public is the control.
func TestAStatusCommentsHiddenLineGivesItNoMeaning(t *testing.T) {
	t.Parallel()
	const visibleWord, nearHiddenLine = "moved", "wibbleflorp"
	embedder := &fakeEmbedder{vectors: map[string][]float32{visibleWord: queryVector(), nearHiddenLine: queryVector()}}
	rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	comment := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n- "+hidden+" moved from `triage` to `done` (`include_children`)")
	embedWindowsAs(t, rig.database, embedder, "comment_block", "comment/"+comment, angledVector(0.9, 2))
	processAllPending(t, rig.database, embedder)

	search := func(query string) displaymodel.SearchResponse {
		t.Helper()
		path := "/api/v1/search/results?" + url.Values{"q": {query}, "kind": {"comment"}}.Encode()
		response := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "search for "+query, response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" {
			t.Fatalf("the search for %q answered degraded %q, so no meaning was read", query, answer.Degraded)
		}
		return answer
	}
	rank := func() float64 {
		t.Helper()
		return searchHit(t, search(visibleWord), "comment", comment).Rank
	}

	public := rank()
	rig.makePrivate(t)
	private := rank()
	if found := search(nearHiddenLine); len(found.Results) != 0 {
		t.Errorf("a question near the hidden line, with no word of the comment, finds %+v, want nothing", found.Results)
	}
	seedExec(t, rig.database, "remove the comment's vector", `update embeddings set embedding = null
		where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment)
	words := rank()
	if public <= words {
		t.Fatalf("with every project public the comment ranks %v, and %v by words alone, want higher: its vector gives no meaning at all", public, words)
	}
	if private != words {
		t.Errorf("with the line hidden the comment ranks %v, want %v as by words alone", private, words)
	}
}

func TestSearchStatusCommentSQLMatchesSharedProjection(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	for _, body := range []string{
		"Dispatch changed the issues below, because alice's status change of TEST-1 passed `include_children`.\n\n" +
			"- HIDDEN-2 moved from `triage` to `done` (`include_children`)\n" +
			"- HIDDEN-3 removed from TEST-1 (`unlink_children`)\n" +
			"- TEST-2 moved from `todo` to `done` (`include_children`)\n",
		"Dispatch moved this issue from `todo` to `done` with HIDDEN-2, because alice's status change of HIDDEN-2 passed `include_children`.",
		"Dispatch removed this issue from HIDDEN-2, because alice's status change of TEST-1 passed `unlink_children`.",
		"Dispatch moved this issue because HIDDEN-2 below it is open.\nDispatch reopened TEST-2 with HIDDEN-3",
		"- HIDDEN-2\n- HIDDEN-3 did an unrecognized step\n- not an issue key\n\nUnrelated with HIDDEN-4.",
		"Dispatch's parent status rule (R24): HIDDEN-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.",
		"Dispatch's parent status rule (R24): HIDDEN-2 is done and this issue is not, so Dispatch removed the link. This issue keeps its status, its labels and the issues under it.",
		"Dispatch's parent status rule (R24): HIDDEN-2",
		"Dispatch's parent status rule (R24): TEST-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.",
	} {
		for _, viewer := range []model.Viewer{{Sees: []string{"TEST"}}, everyProjectViewer} {
			want, _ := contracts.RedactDispatchStatusComment(body, func(project string) bool {
				return viewer.All || project == "TEST"
			})
			var got string
			err := database.Pool.QueryRow(t.Context(), `select `+searchStatusCommentBodySQL("$1::text", "$2::jsonb", "$3"),
				body, parentStatusRuleActor, access.VisibilityArgument(viewer)).Scan(&got)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("projection of %q = %q, want %q", body, got, want)
			}
		}
	}
}

func TestSearchStatusCommentHasABoundedVerbosePlan(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local statement_timeout = '5s'"); err != nil {
		t.Fatal(err)
	}
	var plan []byte
	if err := tx.QueryRow(ctx, `explain (verbose, format json)
		select `+searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("c.body", "$1"))+`
		  from public.comments c where `+searchStatusCommentAuthorSQL("c.author"),
		access.VisibilityArgument(model.Viewer{Sees: []string{"TEST"}})).Scan(&plan); err != nil {
		t.Fatalf("explain the visible text of a generated comment: %v", err)
	}
	const maxPlanBytes = 64 << 10
	if len(plan) > maxPlanBytes {
		t.Errorf("the verbose plan for one projected comment vector is %d bytes, want at most %d", len(plan), maxPlanBytes)
	}
	t.Logf("the verbose plan for one projected comment vector is %d bytes", len(plan))
}

func TestStatusCommentSearchRanksVisibleTextWithAndWithoutCountIndex(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	older := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)"+strings.Repeat(" moved", 30))
	newer := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `todo` to `done` (`include_children`)")
	rig.makePrivate(t)
	drainSearchItems(t, t.Context(), rig.database)
	kinds, _ := parseSearchKinds([]string{"comment"})
	parameters := searchParameters{
		project: brokerTestProject, kinds: kinds, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: brokerTestPerson}, viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}},
	}
	for _, form := range countForms(t) {
		t.Run(form.name, func(t *testing.T) {
			p := parameters
			p.missingIndexes = form.missing
			for _, term := range []string{"moved", "issue", "moved -triage", "triage"} {
				p.text = term
				response, err := rig.served.runKeywordSearch(rig.served.requestContext(withHeldViewer(t.Context(), p.viewer)), p, searchStatementBound)
				if err != nil {
					t.Fatalf("search for %q: %v", term, err)
				}
				if response.Query.Broadened {
					t.Errorf("search for %q broadened instead of matching the projected text", term)
				}
				var ids []string
				for _, hit := range response.Results {
					ids = append(ids, hit.ID)
				}
				want := []string{newer, older}
				if term == "triage" {
					want = nil
				}
				if response.Total != len(want) || response.Reachable != len(want) || !slices.Equal(ids, want) {
					t.Errorf("search for %q: total=%d reachable=%d hits=%v, want %v", term, response.Total, response.Reachable, ids, want)
				}
			}
		})
	}
}

func TestStatusCommentSearchHasAnIndexForGeneratedCandidates(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"", "c.deleted_at is null and "} {
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (format json)
			select c.id, c.body from public.comments c
			where `+extra+searchStatusCommentAuthorSQL("c.author")).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
			if node.Index == "comments_generated_status" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("the generated-comment predicate with %q cannot take its partial index: %s", extra, raw)
		}
	}
}
