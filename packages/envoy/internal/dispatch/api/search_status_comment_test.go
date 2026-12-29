package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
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
			response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
			requireTaken(t, "search present comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if answer.Total != 1 || answer.Reachable != 1 || len(answer.Results) != 1 ||
				answer.Results[0].ID != tc.id || !strings.Contains(answer.Results[0].Snippet, tc.snippet) {
				t.Fatalf("want the one comment whose visible text meets %q: %s", tc.query, response.Body)
			}
		})
	}
}

func TestStatusCommentRerankerReceivesVisibleText(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child of a status change", nil)
	body := "Dispatch reopened " + hidden + " because " + parent + ".\n\n- " + hidden +
		" moved from `triage` to `done` (`include_children`)"
	id := storeLegacyStatusComment(t, rig, parent, body)
	rig.makePrivate(t)

	var sent []rerank.Input
	rig.served.deps.SearchReranking = SearchReranking{
		Timeout: time.Second,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			return []int{0}, nil
		}),
	}
	const path = "/api/v1/search/results?q=reopened&kind=comment"
	for _, row := range []struct {
		name string
		sees bool
	}{
		{"authorized", true},
		{"restricted", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			sent = nil
			var response *httptest.ResponseRecorder
			if row.sees {
				response = rig.asPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.send(t, scopedToken, http.MethodGet, path, nil)
			}
			requireTaken(t, "search present comments", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if answer.RerankFallback != "" || len(answer.Results) != 1 || answer.Results[0].ID != id {
				t.Fatalf("want the reranked status comment: %s", response.Body)
			}
			want := "an issue because " + parent
			if row.sees {
				want = hidden + " because " + parent
			}
			if snippet := answer.Results[0].Snippet; !strings.Contains(snippet, want) || strings.Contains(snippet, hidden) != row.sees {
				t.Fatalf("status comment snippet %q, want %q with private key visible=%t", snippet, want, row.sees)
			}
			if len(sent) != 1 || sent[0].Kind != "comment" || sent[0].OwnerKey != parent ||
				!strings.Contains(sent[0].Text, want) || strings.Contains(sent[0].Text, hidden) != row.sees {
				t.Fatalf("provider inputs %+v, want the status comment with %q and private key visible=%t", sent, want, row.sees)
			}
		})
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
			err := database.Pool.QueryRow(t.Context(), `select `+refs.StatusCommentBodySQL("$1::text", "$2::jsonb", "$3"),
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
		select `+searchStatusCommentVectorSQL(refs.StatusCommentProjectedSQL("c.body", "$1"))+`
		  from public.comments c where `+refs.StatusCommentAuthorSQL("c.author"),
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
				response, err := rig.served.runKeywordSearch(withHeldViewer(t.Context(), p.viewer), p, searchStatementBound)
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
			where `+extra+refs.StatusCommentAuthorSQL("c.author")).Scan(&raw); err != nil {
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
