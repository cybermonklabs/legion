//go:build testhooks

package requests_test

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheV2PersonNodesAreACrossProjectListInTheEnvelope(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	first := apitest.CreateInteractionIssue(t, handler, "PAGE", "A person's page", "# Spec\n\nA passage.\n")
	second := apitest.CreateInteractionIssue(t, handler, "OTHER", "Another project's issue", "# Spec\n\nA passage.\n")
	for _, issue := range []string{first.Key, second.Key} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Bob's remark on " + issue}, "bob"); response.Code != http.StatusCreated {
			t.Fatalf("bob's comment on %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
	}
	type pageV2 struct {
		Items  []graph.PersonNodeForTest `json:"items"`
		Total  int                       `json:"total"`
		Next   *string                   `json:"next"`
		Limit  *int                      `json:"limit"`
		Offset *int                      `json:"offset"`
	}
	read := func(target string) pageV2 {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
		for _, member := range []string{`"rows"`, `"person"`} {
			if strings.Contains(response.Body.String(), member+":") {
				t.Fatalf("GET %s answers %s beside the envelope: %s", target, member, response.Body.String())
			}
		}
		return apitest.DecodeBody[pageV2](t, response)
	}

	every := read("/api/v2/nodes?person=bob")
	if every.Total != 2 || len(every.Items) != 2 || every.Next != nil || every.Limit != nil || every.Offset != nil ||
		!strings.HasPrefix(every.Items[0].Href, "/issues/"+second.Key+"/") {
		t.Fatalf("bob's nodes = %+v, want his two comments, the newer first, with no next page and no offset", every)
	}
	if paged := read("/api/v2/nodes?person=bob&limit=1&offset=1"); paged.Total != 2 || len(paged.Items) != 1 ||
		paged.Items[0].ID != every.Items[1].ID || paged.Limit == nil || *paged.Limit != 1 || paged.Offset == nil || *paged.Offset != 1 {
		t.Fatalf("bob's nodes at limit 1, offset 1 = %+v, want the second of %+v", paged, every.Items)
	}
	newest := read("/api/v2/nodes?person=bob&limit=1")
	if newest.Total != 2 || len(newest.Items) != 1 || newest.Items[0].ID != every.Items[0].ID || newest.Next == nil {
		t.Fatalf("bob's nodes at limit 1 = %+v, want the first of %+v and the address of the next page", newest, every.Items)
	}
	if last := read(*newest.Next); last.Total != 2 || len(last.Items) != 1 || last.Items[0].ID != every.Items[1].ID || last.Next != nil {
		t.Fatalf("the page behind bob's first node = %+v, want the second of %+v and no next page", last, every.Items)
	}
	if most := read("/api/v2/nodes?person=bob&limit=200"); len(most.Items) != 2 {
		t.Fatalf("a limit of 200, the bound, lists %+v, want both comments", most)
	}
	past := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=bob&limit=201", nil, "alice")
	if past.Code != http.StatusBadRequest || apitest.ResponseCode(t, past) != "INVALID_INPUT" {
		t.Fatalf("a limit of 201: status=%d body=%s, want 400 INVALID_INPUT", past.Code, past.Body.String())
	}

	if one := read("/api/v2/nodes?person=bob&project=PAGE"); one.Total != 1 || len(one.Items) != 1 ||
		!strings.HasPrefix(one.Items[0].Href, "/issues/"+first.Key+"/") {
		t.Fatalf("bob's nodes of PAGE = %+v, want his one comment on %s", one, first.Key)
	}
	if both := read("/api/v2/nodes?person=bob&project=PAGE&project=OTHER"); both.Total != 2 {
		t.Fatalf("bob's nodes of PAGE and OTHER = %+v, want both comments", both)
	}
	if none := read("/api/v2/nodes?person=bob&project=NONE"); none.Total != 0 || len(none.Items) != 0 {
		t.Fatalf("bob's nodes of a project he wrote nothing in = %+v, want no row", none)
	}
	bad := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=bob&project=not+a+key", nil, "alice")
	if refusal := apitest.DecodeBody[struct{ Code, Input string }](t, bad); bad.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || refusal.Input != "project" {
		t.Fatalf("a project that is no key: status=%d body=%s, want 400 INVALID_INPUT naming project", bad.Code, bad.Body.String())
	}

	for _, target := range []string{"/api/v2/nodes", "/api/v2/nodes?person=", "/api/v2/nodes?person=+"} {
		unnamed := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if unnamed.Code != http.StatusBadRequest || apitest.ResponseCode(t, unnamed) != "INVALID_INPUT" {
			t.Fatalf("GET %s: status=%d body=%s, want 400 INVALID_INPUT", target, unnamed.Code, unnamed.Body.String())
		}
	}
	if nobody := read("/api/v2/nodes?person=nobody-at-all"); nobody.Total != 0 || len(nobody.Items) != 0 {
		t.Fatalf("a login nobody holds on /api/v2 = %+v, want the empty page", nobody)
	}
	missingV1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/nobody-at-all/nodes", nil, "alice")
	if missingV1.Code != http.StatusNotFound || apitest.ResponseCode(t, missingV1) != "NOT_FOUND" {
		t.Fatalf("a login nobody holds on /api/v1: status=%d body=%s, want 404 NOT_FOUND", missingV1.Code, missingV1.Body.String())
	}
	v1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/bob/nodes", nil, "alice")
	if v1.Code != http.StatusOK || !strings.Contains(v1.Body.String(), `"rows"`) || strings.Contains(v1.Body.String(), `"items"`) {
		t.Fatalf("bob's page on /api/v1: status=%d body=%s, want main's answer under rows", v1.Code, v1.Body.String())
	}
	if answer := apitest.DecodeBody[graph.PersonNodesForTest](t, v1); answer.Person != "bob" || answer.Total != 2 || len(answer.Rows) != 2 {
		t.Fatalf("bob's page on /api/v1 = %+v, want his two comments", answer)
	}

	requirePersonNodesFollowTheGraph(t, handler, database, first.Key, first.PrimaryArtifactID)
}

// requirePersonNodesFollowTheGraph holds the page to the ties and the nodes that stand. Of Dave's
// page: a tie of either kind taken back, a session that is his no more and a gone node give no row; a
// node that he wrote and two sessions of his received is one row that names each relation once; a
// comment with no node row is live; what stands on a check's result is shown only to a reader who
// sees the project that recorded the result; a comment on a project document is of the document's
// project; and the rows stand newest first, those of one time by kind and then by ID, so that no
// page repeats a row of the page before. Erin's nodes are all of kinds the list never shows, so her
// page is there and has no row.
func requirePersonNodesFollowTheGraph(t *testing.T, handler http.Handler, database *store.Store, issue, spec string) {
	t.Helper()
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDE", "The issue of a private project", "# Spec\n\nA passage.\n")
	remark := func(author, body string) string {
		t.Helper()
		return apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": body}, author).ID
	}
	nodeless, both, received := remark("dave", "It has no node row."), remark("dave", "Written and received."), remark("bob", "Received.")
	document := testserver.CreateProjectDocument(t, handler, "OTHER", "Charter", "# Charter\n\nA passage.\n")
	written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "On a document."}, "dave")
	if written.Code != http.StatusCreated {
		t.Fatalf("dave's comment on a project document: status=%d body=%s", written.Code, written.Body.String())
	}
	onDocument := apitest.DecodeBody[model.Comment](t, written).ID
	takenBack, gone, former := remark("dave", "Its tie is taken back."), remark("dave", "Its node is gone."), remark("bob", "It reached a former session.")
	undelivered := remark("bob", "Its delivery is taken back.")
	apitest.SeedExec(t, database, "the readers", `insert into people (email, member_kind) values ('alice', 'full'), ('carol', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	apitest.SeedExec(t, database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the gone comment", `update graph_nodes set state = 'gone' where kind = 'comment' and id = $1`, gone)
	apitest.SeedExec(t, database, "the comment that names no node", `update comments set node_kind = null, node_address = null where id = $1::uuid`, nodeless)
	apitest.SeedExec(t, database, "the comment with no node row", `delete from graph_nodes where kind = 'comment' and id = $1`, nodeless)
	result, lens, risk, constraint, onIssue, goneConstraint := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	finding := "lens/" + lens + "#f1"
	apitest.SeedExec(t, database, "a check's result that the private project recorded", `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $2, $3, $4, 'check', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')`,
		result, hidden.Key, issue, spec)

	apitest.SeedExec(t, database, "the owner of dave's sessions", `
		insert into session_owners (session_id, login) select session, 'dave' from unnest(array['dave-now', 'dave-too', 'dave-former']) session`)
	type tie struct {
		fromKind, from, relation, toKind, to string
		asserted                             bool
	}
	ties := []tie{
		{"comment", takenBack, "authored_by", "person", "dave", false},
		{"session", "dave-now", "alias_of", "person", "dave", true},
		{"session", "dave-too", "alias_of", "person", "dave", true},
		{"session", "dave-former", "alias_of", "person", "dave", true},
		{"session", "dave-former", "alias_of", "person", "dave", false},
		{"comment", both, "delivered_to", "session", "dave-now", true},
		{"comment", both, "delivered_to", "session", "dave-too", true},
		{"comment", received, "delivered_to", "session", "dave-now", true},
		{"comment", former, "delivered_to", "session", "dave-former", true},
		{"comment", undelivered, "delivered_to", "session", "dave-now", true},
		{"comment", undelivered, "delivered_to", "session", "dave-now", false},
		{"lens", lens, "part_of", "result", result, true},
		{"block", finding, "part_of", "lens", lens, true},
		{"risk", risk, "part_of", "lens", lens, true},
		{"constraint", constraint, "part_of", "result", result, true},
		{"constraint", onIssue, "part_of", "issue", issue, true},
		{"constraint", goneConstraint, "part_of", "issue", issue, true},
	}
	node := func(kind, id, supertag, state, author string) {
		t.Helper()
		apitest.SeedExec(t, database, "the "+supertag+" "+id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ($1, $2, $3, 'project', $4, '{}', '2020-01-01T00:00:00Z', jsonb_build_object('kind', 'user', 'id', $5::text), 0, 'PAGE')
			on conflict (kind, id) do nothing`, kind, id, supertag, state, author)
		if kind != "person" {
			ties = append(ties, tie{kind, id, "authored_by", "person", author, true})
		}
	}
	node("lens", lens, "lens", "live", "dave")
	node("block", finding, "block", "live", "dave")
	node("risk", risk, "risk", "live", "dave")
	node("constraint", constraint, "constraint", "live", "dave")
	node("constraint", onIssue, "constraint", "live", "dave")
	node("constraint", goneConstraint, "constraint", "gone", "dave")
	node("person", "erin", "person", "live", "erin")
	for _, kind := range []string{"ask", "message", "issue", "block", "session"} {
		node(kind, "erin-"+kind, kind, "live", "erin")
	}
	node("artifact", "erin-artifact", "document", "live", "erin")
	for _, tie := range ties {
		apitest.SeedExec(t, database, "a tie of "+tie.fromKind+" "+tie.from, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"dave"}', 0, $6)`,
			tie.fromKind, tie.from, tie.relation, tie.toKind, tie.to, tie.asserted)
	}

	type row struct{ kind, id, relations string }
	comments := []row{
		{graphstore.KindComment, onDocument, "authored_by"},
		{graphstore.KindComment, received, "delivered_to"},
		{graphstore.KindComment, both, "authored_by delivered_to"},
		{graphstore.KindComment, nodeless, "authored_by"},
	}
	const v1Finding, v2Finding = graphstore.KindLensBlock, "finding"
	ofOneTime := func(findingKind string) []row {
		rows := []row{
			{graphstore.KindLens, lens, "authored_by"},
			{findingKind, finding, "authored_by"},
			{graphstore.KindRisk, risk, "authored_by"},
			{graphstore.KindConstraint, constraint, "authored_by"},
			{graphstore.KindConstraint, onIssue, "authored_by"},
		}
		slices.SortFunc(rows, func(a, b row) int {
			return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(b.id, a.id))
		})
		return rows
	}
	for _, page := range []struct {
		person, project, reader string
		comments                []row
		ofOneTime               func(findingKind string) []row
	}{
		{"dave", "", "alice", comments, ofOneTime},
		{"dave", "", "carol", comments, func(string) []row { return []row{{graphstore.KindConstraint, onIssue, "authored_by"}} }},
		{"dave", "OTHER", "alice", comments[:1], nil},
		{"dave", "PAGE", "alice", comments[1:], ofOneTime},
		{"erin", "", "alice", nil, nil},
	} {
		targets := []string{"/api/v2/nodes?person=" + page.person + "&project=" + page.project}
		if page.project == "" {
			targets = []string{"/api/v1/people/" + page.person + "/nodes", "/api/v2/nodes?person=" + page.person}
		}
		for _, target := range targets {
			want := slices.Clone(page.comments)
			if page.ofOneTime != nil {
				findingKind := v1Finding
				if strings.HasPrefix(target, "/api/v2/") {
					findingKind = v2Finding
				}
				want = append(want, page.ofOneTime(findingKind)...)
			}
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, page.reader)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: status=%d body=%s, want 200", target, page.reader, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[struct {
				graph.PersonNodesForTest
				Items []graph.PersonNodeForTest `json:"items"`
			}](t, response)
			var got []row
			for _, item := range slices.Concat(answer.Rows, answer.Items) {
				got = append(got, row{item.Kind, item.ID, strings.Join(item.Relations, " ")})
				if item.State != graphstore.StateLive {
					t.Errorf("GET %s as %s shows the %s %s as %q, want it live", target, page.reader, item.Kind, item.ID, item.State)
				}
				if want := "/projects/OTHER/documents/" + document.Slug + "?comment=" + onDocument; item.ID == onDocument && item.Href != want {
					t.Errorf("GET %s as %s opens the comment on a document at %q, want %q", target, page.reader, item.Href, want)
				}
			}
			if !slices.Equal(got, want) || answer.Total != len(want) {
				t.Errorf("GET %s as %s lists %d rows of %d:\n%v\nwant:\n%v", target, page.reader, len(got), answer.Total, got, want)
			}
		}
	}
}
