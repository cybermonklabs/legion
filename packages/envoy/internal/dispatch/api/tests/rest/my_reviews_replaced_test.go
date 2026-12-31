//go:build testhooks

package rest_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func replacedMyReviews(t *testing.T, served *api.ServerForTest, login, query string) core.MyReviewsRead {
	t.Helper()
	r := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/me/reviews"+query, nil, login))
	caller, ok := served.ActingPerson(httptest.NewRecorder(), r)
	if !ok {
		t.Fatalf("%s is no acting person", login)
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		t.Fatalf("%s: read the page: %v", query, err)
	}
	filters, err := ownhistory.Parse(r)
	if err != nil {
		t.Fatalf("%s: read the filters: %v", query, err)
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset}
	where := filters.Where(&args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: "coalesce(e.created_at, review.created_at)",
	}, refs.IssuesUnder)
	rows, err := served.Deps.Store.Pool.Query(r.Context(), `
 select review.id::text, review.artifact_id::text, review.version, review.state,
        review.kind, review.carries_version, review.actor, review.reason, review.ask_id::text, coalesce(e.created_at, review.created_at),
        review.content_sha256, review.content_sha256_source, review.parent_issue_key,
        ar.project_key, ar.slug, ar.name, ar.issue_key,
        `+refs.TopIssueOf("ar.issue_key")+`, count(*) over ()
 from artifact_reviews review
 join artifacts ar on ar.id = review.artifact_id
 left join issues child on child.key = ar.issue_key
 left join projects p on p.key = ar.project_key
 left join lateral (
   select id, created_at from events where issue_key = ar.issue_key and seq = review.event_seq
   union all
   select id, created_at from events
   where ar.issue_key is null and artifact_id = ar.id and seq = review.event_seq
 ) e on true
 where (
   (review.ask_id is null and review.kind = 'person'
     and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1)
   or (review.kind = 'parent_owner' and user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1)
 ) `+where+`
 order by coalesce(e.created_at, review.created_at) desc, e.id desc nulls last, review.id desc
 limit $2 offset $3`, args...)
	if err != nil {
		t.Fatalf("%s: read the replaced statement: %v", query, err)
	}
	response, err := documents.CollectMyReviewsForTest(rows, limit, offset)
	if err != nil {
		t.Fatalf("%s: collect the replaced statement's rows: %v", query, err)
	}
	return response
}

func requireReplacedMyReviews(t *testing.T, handler http.Handler, served *api.ServerForTest, login, filters string) int {
	t.Helper()
	at := func(limit, offset int) string {
		page := fmt.Sprintf("?limit=%d&offset=%d", limit, offset)
		if filters != "" {
			page += "&" + filters
		}
		return page
	}
	total := replacedMyReviews(t, served, login, at(1, 0)).Total
	pages := [][2]int{{200, 0}, {3, 2}, {50, max(total-1, 0)}, {50, total}, {50, total + 1}}
	if filters == "" {
		for offset := range total {
			pages = append(pages, [2]int{2, offset})
		}
	}
	for _, page := range pages {
		query := at(page[0], page[1])
		want := httptest.NewRecorder()
		routing.WriteJSON(want, http.StatusOK, replacedMyReviews(t, served, login, query))
		got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews"+query, nil, login)
		if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("%s: GET /api/v1/me/reviews%s: status=%d\ngot  %s\nwant %s", login, query, got.Code, got.Body, want.Body)
		}
	}
	return total
}

var replacedReviewsFrom = time.Date(2026, 1, 2, 3, 4, 5, 678000, time.UTC)

type replacedReviewsSeed struct {
	handler     http.Handler
	served      *api.ServerForTest
	root, child string
}

func seedReplacedReviews(t *testing.T) replacedReviewsSeed {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Root", "A spec")
	child := apitest.CreateAnswerListIssue(t, handler, "Child")
	leaf := apitest.CreateAnswerListIssue(t, handler, "Leaf")
	unassigned := apitest.CreateInteractionIssue(t, handler, "OTHER", "Held by its project's default", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "OTHER", "Runbook", "# Runbook\n")
	patch := func(issue string, change map[string]any) {
		t.Helper()
		if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, change, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("patch %s with %v: status=%d body=%s", issue, change, patched.Code, patched.Body)
		}
	}
	patch(child.Key, map[string]any{"parent": root.Key, "assignee": "alice"})
	patch(leaf.Key, map[string]any{"parent": child.Key, "assignee": "bob"})
	apitest.SeedExec(t, database, "an issue with no assignee", `update issues set assignee = null where key = $1`, unassigned.Key)
	ask := apitest.RequestApproval(t, handler, root.PrimaryArtifactID)

	apitest.SeedExec(t, database, "a review of each kind on each document", `
		with documents as (
			select given.place, ar.id, ar.issue_key
			from unnest($1::uuid[]) with ordinality as given(id, place) join artifacts ar on ar.id = given.id
		), kinds (place, kind, asked, actor) as (values
			(1, 'person', false, '{"kind":"user","id":"alice"}'::jsonb),
			(2, 'person', false, '{"kind":"user","id":"alice","act":{"session":"ses_one","token_name":"laptop"}}'),
			(3, 'person', false, '{"kind":"user","id":"alice","act":{"session":"ses_two","token_name":"agent"}}'),
			(4, 'person', false, '{"kind":"user","id":"alice","act":{"session":"ses_three"}}'),
			(5, 'person', false, '{"kind":"user","id":"alice","act":null}'),
			(6, 'person', false, '{"kind":"user","id":" Alice\t"}'),
			(7, 'person', true, '{"kind":"user","id":"alice"}'),
			(8, 'person', false, '{"kind":"user","id":"bob"}'),
			(9, 'plan_review', false, '{"kind":"user","id":"alice"}'),
			(10, 'parent_owner', false, '{"kind":"session","id":"ses_parent","act":{"session":"ses_parent","token_name":"laptop"}}'),
			(11, 'parent_owner', false, '{"kind":"session","id":"ses_parent"}'),
			(12, 'person', false, '{"kind":"session","id":"alice"}')
		), generated as (
			select numbered.n, documents.id as artifact_id, documents.issue_key, kinds.kind, kinds.asked, kinds.actor,
			       $2::timestamptz + (numbered.n % 7) * interval '1 second' as at,
			       case when numbered.n % 10 <> 0 then 100000 + numbered.n end as event_seq
			from documents cross join kinds cross join lateral (select (documents.place - 1) * 12 + kinds.place as n) numbered
		), appended as (
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
			select issue_key, case when issue_key is null then artifact_id end, event_seq, 'artifact.approved', actor, '{}', false, at
			from generated where n % 5 <> 0 order by md5('event ' || n)
		)
		insert into artifact_reviews (id, artifact_id, version, state, kind, actor, reason, ask_id, parent_issue_key, created_at, event_seq)
		select md5('review ' || n)::uuid, artifact_id, 1, case when n % 3 = 0 then 'changes_requested' else 'approved' end, kind, actor,
		       case when n % 4 <> 0 then 'Reason ' || n end, case when asked then $3::uuid end,
		       case when kind = 'parent_owner' then $4 end, at, event_seq
		from generated`,
		[]string{root.PrimaryArtifactID, child.PrimaryArtifactID, leaf.PrimaryArtifactID, unassigned.PrimaryArtifactID, document.ID},
		replacedReviewsFrom, ask.ID, root.Key)
	patch(child.Key, map[string]any{"assignee": "bob"})
	patch(leaf.Key, map[string]any{"assignee": "alice"})
	apitest.SeedExec(t, database, "an assignee in another case", `update issues set assignee = 'Alice' where key = $1`, leaf.Key)
	return replacedReviewsSeed{handler: handler, served: served, root: root.Key, child: child.Key}
}

func TestMyReviewsAnswerWhatTheReplacedStatementAnswers(t *testing.T) {
	t.Parallel()
	seed := seedReplacedReviews(t)
	bound := func(name string, seconds int) string {
		return name + "=" + url.QueryEscape(replacedReviewsFrom.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339Nano))
	}
	for _, reader := range []struct {
		login   string
		filters string
		total   int
	}{
		{"alice", "", 38},
		{"alice", "project=TEST", 22},
		{"alice", "project=OTHER", 16},
		{"alice", "project=TEST&project=OTHER", 38},
		{"alice", "project=NONE", 0},
		{"alice", "root=" + seed.root, 22},
		{"alice", "root=" + seed.child, 14},
		{"alice", "root=TEST-999999", 0},
		{"alice", "through_token=yes", 19},
		{"alice", "through_token=no", 19},
		{"alice", "through_token=laptop", 9},
		{"alice", "through_token=absent", 0},
		{"alice", bound("since", 3), 23},
		{"alice", bound("until", 3), 21},
		{"alice", "project=TEST&" + bound("until", 3), 12},
		{"alice", "project=TEST&root=" + seed.child + "&through_token=yes&" + bound("since", 0) + "&" + bound("until", 2), 4},
		{"bob", "", 7},
		{"bob", "root=" + seed.child, 4},
	} {
		t.Run(reader.login+"?"+reader.filters, func(t *testing.T) {
			if total := requireReplacedMyReviews(t, seed.handler, seed.served, reader.login, reader.filters); total != reader.total {
				t.Errorf("the replaced statement lists %d rows, want %d", total, reader.total)
			}
		})
	}
}
