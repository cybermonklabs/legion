//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestStatusCommentSearchAtACutUsesVisibleText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a past change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child of a past change", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible child of a past change", nil)
	body := "Dispatch reopened " + hidden + " because " + parent + ".\n\n- " + hidden +
		" moved from `triage` to `done` (`include_children`)\n- " + visible +
		" moved from `in_progress` to `done` (`include_children`)"
	id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.SafeHorizon(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	if _, err := rig.Database.Pool.Exec(t.Context(), `update comments set body = 'Replacement wording' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	rig.MakePrivate(t)
	withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")

	for _, tc := range []struct {
		name, query, token, snippet string
	}{
		{"authorized hidden term", "triage", "", "triage"},
		{"restricted hidden term", "triage", apitest.ScopedToken, ""},
		{"restricted visible term with exclusion", "in_progress -triage", apitest.ScopedToken, "in_progress"},
		{"restricted exclusion alone", "-triage", apitest.ScopedToken, "reopened an issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := apitest.Keywords(tc.query)
			query.Set("kind", "comment")
			path := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
			var response *httptest.ResponseRecorder
			if tc.token == "" {
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, tc.token, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, "search past comments", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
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
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child moved to another status", nil)
	body := "Dispatch changed the issues below.\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)"
	systemID := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	posted := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": body})
	apitest.RequireTaken(t, "post identical text as a person", posted, http.StatusCreated)
	personID := apitest.DecodeBody[model.Comment](t, posted).ID
	rig.MakePrivate(t)

	for _, tc := range []struct{ query, id, snippet string }{
		{"-triage", systemID, "an issue moved"},
		{"triage", personID, "triage"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			query := apitest.Keywords(tc.query)
			query.Set("kind", "comment")
			response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
			apitest.RequireTaken(t, "search present comments", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
			if answer.Total != 1 || answer.Reachable != 1 || len(answer.Results) != 1 ||
				answer.Results[0].ID != tc.id || !strings.Contains(answer.Results[0].Snippet, tc.snippet) {
				t.Fatalf("want the one comment whose visible text meets %q: %s", tc.query, response.Body)
			}
		})
	}
}

func TestStatusCommentRerankerReceivesVisibleText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child of a status change", nil)
	body := "Dispatch reopened " + hidden + " because " + parent + ".\n\n- " + hidden +
		" moved from `triage` to `done` (`include_children`)"
	id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	rig.MakePrivate(t)

	var sent []rerank.Input
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Second,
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
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, "search present comments", response, http.StatusOK)
			answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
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
	_, database := testserver.NewTestHandlerWithStore(t)
	assertProjection := func(t *testing.T, body, restricted string) {
		t.Helper()
		for _, viewing := range []struct {
			name   string
			viewer model.Viewer
			want   string
		}{
			{"restricted", model.Viewer{Sees: []string{"TEST"}}, restricted},
			{"all projects", apitest.EveryProjectViewer, body},
		} {
			t.Run(viewing.name, func(t *testing.T) {
				got, changed := contracts.RedactDispatchStatusComment(body, func(project string) bool {
					return viewing.viewer.All || slices.Contains(viewing.viewer.Sees, project)
				})
				if got != viewing.want || changed != (viewing.want != body) {
					t.Errorf("Go redactor of %q = %q, changed %t, want %q, changed %t",
						body, got, changed, viewing.want, viewing.want != body)
				}
				for _, writing := range []struct {
					name   string
					author model.Actor
					want   string
				}{
					{"generated", core.ParentStatusRuleActorForTest, viewing.want},
					{"ordinary author", model.Actor{Kind: "user", ID: contracts.DispatchStatusCommentActor}, body},
					{"other system author", model.Actor{Kind: "system", ID: "other-rule"}, body},
				} {
					t.Run(writing.name, func(t *testing.T) {
						ctx := core.WithHeldViewerForTest(t.Context(), viewing.viewer)
						if got := conversationkit.ShownCommentBody(ctx, writing.author, body); got != writing.want {
							t.Errorf("Go comment projection of %q = %q, want %q", body, got, writing.want)
						}
						var got string
						if err := database.Pool.QueryRow(t.Context(), `select `+refs.StatusCommentBodySQL("$1::text", "$2::jsonb", "$3"),
							body, writing.author, access.VisibilityArgument(viewing.viewer)).Scan(&got); err != nil {
							t.Fatal(err)
						}
						if got != writing.want {
							t.Errorf("SQL comment projection of %q = %q, want %q", body, got, writing.want)
						}
					})
				}
			})
		}
	}
	for _, fixture := range []struct {
		name, body, want string
	}{
		{
			"mixed child steps",
			"Dispatch changed the issues below, because alice's status change of TEST-1 passed `include_children`.\n\n" +
				"- HIDDEN-2 moved from `triage` to `done` (`include_children`)\n" +
				"- HIDDEN-3 removed from TEST-1 (`unlink_children`)\n" +
				"- TEST-2 moved from `todo` to `done` (`include_children`)\n",
			"Dispatch changed the issues below, because alice's status change of TEST-1 passed `include_children`.\n\n" +
				"- an issue moved (`include_children`)\n" +
				"- an issue was removed (`unlink_children`)\n" +
				"- TEST-2 moved from `todo` to `done` (`include_children`)\n",
		},
		{
			"two introductory references",
			"Dispatch moved this issue from `todo` to `done` with HIDDEN-2, because alice's status change of HIDDEN-2 passed `include_children`.",
			"Dispatch moved this issue from `todo` to `done` with an issue, because alice's status change of an issue passed `include_children`.",
		},
		{
			"removed from hidden issue",
			"Dispatch removed this issue from HIDDEN-2, because alice's status change of TEST-1 passed `unlink_children`.",
			"Dispatch removed this issue from an issue, because alice's status change of TEST-1 passed `unlink_children`.",
		},
		{
			"introductory references on separate lines",
			"Dispatch moved this issue because HIDDEN-2 below it is open.\nDispatch reopened TEST-2 with HIDDEN-3",
			"Dispatch moved this issue because an issue below it is open.\nDispatch reopened TEST-2 with an issue",
		},
		{
			"unrecognized steps and ordinary text",
			"- HIDDEN-2\n- HIDDEN-3 did an unrecognized step\n- not an issue key\n\nUnrelated with HIDDEN-4.",
			"- an issue\n- an issue\n- not an issue key\n\nUnrelated with HIDDEN-4.",
		},
		{
			"repair move",
			"Dispatch's parent status rule (R24): HIDDEN-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.",
			"Dispatch changed this issue because of an issue.",
		},
		{
			"repair unlink",
			"Dispatch's parent status rule (R24): HIDDEN-2 is done and this issue is not, so Dispatch removed the link. This issue keeps its status, its labels and the issues under it.",
			"Dispatch changed this issue because of an issue.",
		},
		{
			"repair key alone",
			"Dispatch's parent status rule (R24): HIDDEN-2",
			"Dispatch changed this issue because of an issue.",
		},
		{
			"visible repair",
			"Dispatch's parent status rule (R24): TEST-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.",
			"Dispatch's parent status rule (R24): TEST-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.",
		},
		{
			"bullet period is part of the token",
			"- INFRA-007.5 moved from `todo` to `done` (`include_children`)",
			"- INFRA-007.5 moved from `todo` to `done` (`include_children`)",
		},
		{
			"introductory period ends the token",
			"Dispatch reopened INFRA-007.5",
			"Dispatch reopened an issue.5",
		},
		{
			"repair period ends the token",
			"Dispatch's parent status rule (R24): CORE-0.5",
			"Dispatch changed this issue because of an issue.",
		},
		{
			"prefix boundaries",
			"-CORE-0\n - INFRA-007\n Dispatch reopened CORE-0.\nDispatch's parent status rule (R24):INFRA-007",
			"-CORE-0\n - INFRA-007\n Dispatch reopened CORE-0.\nDispatch's parent status rule (R24):INFRA-007",
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			assertProjection(t, fixture.body, fixture.want)
		})
	}
	for _, key := range []struct {
		name, input string
		hidden      bool
	}{
		{"hidden zero", "CORE-0", true},
		{"hidden leading zero", "INFRA-007", true},
		{"hidden canonical", "HIDDEN-2", true},
		{"visible zero", "TEST-0", false},
		{"visible leading zero", "TEST-007", false},
		{"visible canonical", "TEST-2", false},
		{"minimum project length", "AB-0", true},
		{"maximum project length", "ABCDEFGHIJ-007", true},
		{"project contains a digit", "A1-0", true},
		{"long decimal suffix", "INFRA-123456789012345678901234567890", true},
		{"short project", "I-0", false},
		{"long project", "ABCDEFGHIJK-007", false},
		{"lowercase project", "infra-007", false},
		{"underscore in project", "IN_FRA-007", false},
		{"missing suffix", "INFRA-", false},
		{"nondigit suffix", "INFRA-007x", false},
		{"non-ASCII suffix", "INFRA-\u0660\u0660\u0667", false},
		{"negative suffix", "INFRA--1", false},
		{"left token boundary", "_INFRA-007", false},
		{"slash is not a delimiter", "INFRA-007/", false},
		{"tab is not a delimiter", "INFRA-007\t", false},
	} {
		t.Run(key.name, func(t *testing.T) {
			for _, form := range []struct {
				name, body, hidden string
			}{
				{
					"bullet move",
					"- {key} moved from `triage` to `done` (`include_children`)",
					"- an issue moved (`include_children`)",
				},
				{
					"bullet unlink",
					"- {key} removed from TEST-1 (`unlink_children`)",
					"- an issue was removed (`unlink_children`)",
				},
				{"bullet key alone", "- {key}", "- an issue"},
				{"bullet unknown step", "- {key} did an unrecognized step", "- an issue"},
				{
					"repair comma",
					"Dispatch's parent status rule (R24): {key}, in work, is under this issue.",
					"Dispatch changed this issue because of an issue.",
				},
				{
					"repair space",
					"Dispatch's parent status rule (R24): {key} is done and this issue is not.",
					"Dispatch changed this issue because of an issue.",
				},
				{
					"repair period",
					"Dispatch's parent status rule (R24): {key}.",
					"Dispatch changed this issue because of an issue.",
				},
				{
					"repair key alone",
					"Dispatch's parent status rule (R24): {key}",
					"Dispatch changed this issue because of an issue.",
				},
				{
					"introductory status change",
					"Dispatch changed the issues below, because alice's status change of {key} passed `include_children`.",
					"Dispatch changed the issues below, because alice's status change of an issue passed `include_children`.",
				},
				{
					"introductory with",
					"Dispatch moved this issue from `todo` to `done` with {key}, while TEST-2 stays.",
					"Dispatch moved this issue from `todo` to `done` with an issue, while TEST-2 stays.",
				},
				{
					"introductory removed from",
					"Dispatch removed this issue from {key}.",
					"Dispatch removed this issue from an issue.",
				},
				{
					"introductory reopened",
					"Dispatch reopened {key} with TEST-2.",
					"Dispatch reopened an issue with TEST-2.",
				},
				{
					"introductory because",
					"Dispatch moved this issue because {key} below it is open.",
					"Dispatch moved this issue because an issue below it is open.",
				},
			} {
				t.Run(form.name, func(t *testing.T) {
					body := strings.ReplaceAll(form.body, "{key}", key.input)
					want := body
					if key.hidden {
						want = form.hidden
					}
					assertProjection(t, body, want)
				})
			}
		})
	}
}

func TestSearchStatusCommentHasABoundedVerbosePlan(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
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
		select `+searchkit.SearchStatusCommentVectorSQLForTest(refs.StatusCommentProjectedSQL("c.body", "$1"))+`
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
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	older := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)"+strings.Repeat(" moved", 30))
	newer := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `todo` to `done` (`include_children`)")
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	kinds, _ := search.ParseSearchKindsForTest([]string{"comment"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Project: apitest.BrokerTestProject, Kinds: kinds, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, Viewer: model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}},
	})
	for _, form := range countForms(t) {
		t.Run(form.name, func(t *testing.T) {
			p := parameters
			(*searchkit.SearchParametersMissingIndexesForTest(&p)) = form.missing
			for _, term := range []string{"moved", "issue", "moved -triage", "triage"} {
				(*searchkit.SearchParametersTextForTest(&p)) = term
				response, err := api.ServerRunKeywordSearchForTest(rig.Served, core.WithHeldViewerForTest(t.Context(), (*searchkit.SearchParametersViewerForTest(&p))), p, searchkit.SearchStatementBoundForTest)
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
	_, database := testserver.NewTestHandlerWithStore(t)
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
