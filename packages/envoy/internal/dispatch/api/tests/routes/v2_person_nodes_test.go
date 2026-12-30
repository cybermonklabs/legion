//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		Items  []core.PersonNodeForTest `json:"items"`
		Total  int                      `json:"total"`
		Limit  int                      `json:"limit"`
		Offset int                      `json:"offset"`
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
	if every.Total != 2 || len(every.Items) != 2 || every.Limit != 50 || every.Offset != 0 {
		t.Fatalf("bob's nodes = %+v, want his two comments in the envelope at limit 50, offset 0", every)
	}
	if paged := read("/api/v2/nodes?person=bob&limit=1&offset=1"); paged.Total != 2 || len(paged.Items) != 1 ||
		paged.Items[0].ID != every.Items[1].ID || paged.Limit != 1 || paged.Offset != 1 {
		t.Fatalf("bob's nodes at limit 1, offset 1 = %+v, want the second of %+v", paged, every.Items)
	}
	if read("/api/v2/nodes?person=bob&limit=200").Limit != 200 {
		t.Fatal("a limit of 200, the bound, is not taken")
	}
	past := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=bob&limit=201", nil, "alice")
	if past.Code != http.StatusBadRequest || apitest.ResponseCode(t, past) != "INVALID_LIMIT" {
		t.Fatalf("a limit of 201: status=%d body=%s, want 400 INVALID_LIMIT", past.Code, past.Body.String())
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
	if bad.Code != http.StatusBadRequest || apitest.ResponseCode(t, bad) != "INVALID_PROJECT" {
		t.Fatalf("a project that is no key: status=%d body=%s, want 400 INVALID_PROJECT", bad.Code, bad.Body.String())
	}

	for _, target := range []string{"/api/v2/nodes", "/api/v2/nodes?person=", "/api/v2/nodes?person=+"} {
		unnamed := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if unnamed.Code != http.StatusBadRequest || apitest.ResponseCode(t, unnamed) != "INVALID_QUERY" {
			t.Fatalf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, unnamed.Code, unnamed.Body.String())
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
	if answer := apitest.DecodeBody[core.PersonNodesForTest](t, v1); answer.Person != "bob" || answer.Total != 2 || len(answer.Rows) != 2 {
		t.Fatalf("bob's page on /api/v1 = %+v, want his two comments", answer)
	}

	requirePersonNodesFollowTheGraph(t, handler, database, first.Key, first.PrimaryArtifactID)
}

// requirePersonNodesFollowTheGraph holds the page to the ties and the nodes that stand. Of Dave's
// page: a tie taken back, a session that is his no more and a gone node give no row; a node that he
// wrote and received is one row; and what stands on a check's result is shown only to a reader who
// sees the project that recorded the result. Erin's nodes are all of kinds the list never shows, so
// her page is there and has no row.
func requirePersonNodesFollowTheGraph(t *testing.T, handler http.Handler, database *store.Store, issue, spec string) {
	t.Helper()
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDE", "The issue of a private project", "# Spec\n\nA passage.\n")
	remark := func(author, body string) string {
		t.Helper()
		return apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": body}, author).ID
	}
	both, received := remark("dave", "Written and received."), remark("bob", "Received.")
	takenBack, gone, former := remark("dave", "Its tie is taken back."), remark("dave", "Its node is gone."), remark("bob", "It reached a former session.")
	apitest.SeedExec(t, database, "the readers", `insert into people (email, member_kind) values ('alice', 'full'), ('carol', 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	apitest.SeedExec(t, database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	apitest.SeedExec(t, database, "the gone comment", `update graph_nodes set state = 'gone' where kind = 'comment' and id = $1`, gone)
	result, lens, risk, constraint, goneConstraint := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	finding := "lens/" + lens + "#f1"
	apitest.SeedExec(t, database, "a check's result that the private project recorded", `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $2, $3, $4, 'check', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')`,
		result, hidden.Key, issue, spec)

	type tie struct {
		fromKind, from, relation, toKind, to string
		asserted                             bool
	}
	ties := []tie{
		{"comment", takenBack, "authored_by", "person", "dave", false},
		{"session", "dave-now", "alias_of", "person", "dave", true},
		{"session", "dave-former", "alias_of", "person", "dave", true},
		{"session", "dave-former", "alias_of", "person", "dave", false},
		{"comment", both, "delivered_to", "session", "dave-now", true},
		{"comment", received, "delivered_to", "session", "dave-now", true},
		{"comment", former, "delivered_to", "session", "dave-former", true},
		{"lens", lens, "part_of", "result", result, true},
		{"block", finding, "part_of", "lens", lens, true},
		{"risk", risk, "part_of", "lens", lens, true},
		{"constraint", constraint, "part_of", "result", result, true},
		{"constraint", goneConstraint, "part_of", "issue", issue, true},
	}
	node := func(kind, id, supertag, state, author string) {
		t.Helper()
		apitest.SeedExec(t, database, "the "+supertag+" "+id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ($1, $2, $3, 'project', $4, '{}', now(), jsonb_build_object('kind', 'user', 'id', $5::text), 0, 'PAGE')
			on conflict (kind, id) do nothing`, kind, id, supertag, state, author)
		if kind != "person" {
			ties = append(ties, tie{kind, id, "authored_by", "person", author, true})
		}
	}
	node("lens", lens, "lens", "live", "dave")
	node("block", finding, "finding", "live", "dave")
	node("risk", risk, "risk", "live", "dave")
	node("constraint", constraint, "constraint", "live", "dave")
	node("constraint", goneConstraint, "constraint", "gone", "dave")
	node("person", "erin", "person", "live", "erin")
	for _, kind := range []string{"ask", "message", "issue", "artifact", "block", "session"} {
		node(kind, "erin-"+kind, kind, "live", "erin")
	}
	for _, tie := range ties {
		apitest.SeedExec(t, database, "a tie of "+tie.fromKind+" "+tie.from, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"dave"}', 0, $6)`,
			tie.fromKind, tie.from, tie.relation, tie.toKind, tie.to, tie.asserted)
	}

	for _, page := range []struct {
		person, reader string
		want           map[string]string
	}{
		{"dave", "alice", map[string]string{
			both: "authored_by delivered_to", received: "delivered_to",
			lens: "authored_by", finding: "authored_by", risk: "authored_by", constraint: "authored_by",
		}},
		{"dave", "carol", map[string]string{both: "authored_by delivered_to", received: "delivered_to"}},
		{"erin", "alice", map[string]string{}},
	} {
		for _, target := range []string{"/api/v1/people/" + page.person + "/nodes", "/api/v2/nodes?person=" + page.person} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, page.reader)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: status=%d body=%s, want 200", target, page.reader, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[struct {
				core.PersonNodesForTest
				Items []core.PersonNodeForTest `json:"items"`
			}](t, response)
			rows := slices.Concat(answer.Rows, answer.Items)
			got := make(map[string]string, len(rows))
			for _, row := range rows {
				got[row.ID] = strings.Join(row.Relations, " ")
			}
			if !maps.Equal(got, page.want) || len(rows) != len(page.want) || answer.Total != len(page.want) {
				t.Errorf("GET %s as %s lists %d rows of %d, by node and relations %v\nwant %v", target, page.reader, len(rows), answer.Total, got, page.want)
			}
		}
	}
}
