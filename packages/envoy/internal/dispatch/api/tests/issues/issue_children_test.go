//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const mainIssueChildrenQuery = `
		with recursive subtree as (
			select key as root, key, 1 as depth from issues where parent_key = $1
			union
			select s.root, i.key, s.depth + 1
			from issues i join subtree s on i.parent_key = s.key
			where s.depth < 32
		), rollup as (
			select s.root,
			       count(distinct s.key) as total,
			       count(distinct s.key) filter (where i.status = 'done') as done,
			       max(i.updated_at) as active_at
			from subtree s join issues i on i.key = s.key
			group by s.root
		)
		select c.key, c.title, c.status, r.done, r.total, r.active_at,
		       coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = c.key), '[]')
		from issues c join rollup r on r.root = c.key
		where c.parent_key = $1 order by c.key
	`

type issueChildrenFixture struct {
	database *store.Store
	handler  http.Handler
	root     string
	branch   string
	leaf     string
	blockers []string
}

func newIssueChildrenFixture(t *testing.T) issueChildrenFixture {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	root := create("Root", nil)
	branch := create("The **branch** title", map[string]any{"parent": root.Key})
	grandchild := create("Grandchild", map[string]any{"parent": branch.Key})
	create("Great-grandchild", map[string]any{"parent": grandchild.Key})
	leaf := create("The **leaf** title", map[string]any{"parent": root.Key})
	blockers := []string{create("The **visible** blocker", nil).Key, create("The *hidden* blocker", nil).Key}
	slices.Sort(blockers)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{
		"blocked_by": blockers,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("block the leaf: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+branch.Key+"/claim",
		map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("claim the branch: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+branch.Key, map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/owner/repo/pull/12", "kind": "github_pr"},
			{"url": "https://github.com/owner/repo/pull/7", "kind": "github_pr"},
		},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link the branch: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close the grandchild: status=%d body=%s", response.Code, response.Body.String())
	}
	return issueChildrenFixture{
		database: database, handler: handler, root: root.Key,
		branch: branch.Key, leaf: leaf.Key, blockers: blockers,
	}
}

func issueChildrenRows(t *testing.T, database *store.Store, statement string, columns int, arguments ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the children statement: %v", err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a child row: %v", err)
		}
		if len(values) < columns {
			t.Fatalf("a child row answered %d columns, fewer than the %d compared: %v", len(values), columns, values)
		}
		read = append(read, fmt.Sprint(values[:columns]...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the children: %v", err)
	}
	return read
}

func TestTheIssueChildrenAnswerWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	const mainColumns = 7
	want := issueChildrenRows(t, fixture.database, mainIssueChildrenQuery, mainColumns, fixture.root)
	if len(want) != 2 {
		t.Fatalf("main's children statement answered %v; want the branch and the leaf", want)
	}
	if got := issueChildrenRows(t, fixture.database, issues.IssueChildrenStatementForTest, mainColumns, fixture.root); !slices.Equal(got, want) {
		t.Fatalf("the children statement answered\n%v\nwant main's rows\n%v", got, want)
	}
}

func TestTheIssueChildrenReadEveryIssueThroughTheParentIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	reader := access.VisibilityArgument(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"CORE"}})
	for _, form := range []struct {
		name, statement string
		arguments       []any
	}{
		{"for a reader who sees every project", issues.IssueChildrenStatementForTest, []any{fixture.root}},
		{"for a reader of some projects", issues.SeenIssueChildrenStatementForTest, []any{fixture.root, reader}},
	} {
		t.Run(form.name, func(t *testing.T) {
			if rows := issueChildrenRows(t, fixture.database, form.statement, 1, form.arguments...); len(rows) != 2 {
				t.Fatalf("the children statement answered %v, want the branch and the leaf", rows)
			}
			plan := apitest.PlanWithoutSeqScans(t, fixture.database, form.statement, form.arguments...)
			if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
				t.Errorf("the children statement reads %v, which no index serves:\n%s", unkeyed, plan)
			}
			explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan,
				explaintest.AnyIndex, "the children statement", explaintest.CondOptional)
			requireChildrenIssueScans(t, plan)

			const answer = `issues i join rollup r on r.root = i.key`
			control := strings.Replace(form.statement, answer, answer+`
				join lateral (select key from issues walked where walked.key = i.key offset 0) second_read on true`, 1)
			if control == form.statement {
				t.Fatal("the control did not add a second read of a walked child")
			}
			controlPlan := apitest.PlanWithoutSeqScans(t, fixture.database, control, form.arguments...)
			explaintest.RequireControlFails(t, "a second read of a walked child", "the control",
				"the blocker lookup from a second read of a walked child", controlPlan,
				func(tb testing.TB) { requireChildrenIssueScans(tb, controlPlan) })
		})
	}
}

func requireChildrenIssueScans(t testing.TB, plan json.RawMessage) {
	t.Helper()
	const index = "issues_parent_key"
	walked, blocker := false, false
	for _, scan := range explaintest.IndexScans(t, plan) {
		switch scan.Index {
		case index:
			walked = true
		case "issues_pkey":
			if strings.Contains(scan.Cond, "l.target_key") {
				blocker = true
			} else {
				t.Errorf("the children statement reads %s by %s, not a blocker target:\n%s", scan, scan.Cond, plan)
			}
		}
	}
	if !walked {
		t.Errorf("the children statement reads no issue through %s:\n%s", index, plan)
	}
	if !blocker {
		t.Errorf("the children statement reads no blocker through issues_pkey keyed by l.target_key:\n%s", plan)
	}
}

func TestTheIssueChildrenCarryWhatBlocksThemAndWhoHoldsThem(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	children := map[string]model.IssueChild{}
	for _, child := range readIssueChildren(t, fixture.handler, fixture.root) {
		children[child.Key] = child
	}
	if len(children) != 2 {
		t.Fatalf("the root answered %d children, want the branch and the leaf", len(children))
	}

	blocked := children[fixture.leaf]
	if !slices.Equal(blocked.Needs, fixture.blockers) {
		t.Errorf("the blocked child's needs = %v, want %v", blocked.Needs, fixture.blockers)
	}
	if blocked.Claim != nil {
		t.Errorf("the blocked child's claim = %#v, want none: nobody claimed it", blocked.Claim)
	}

	claimed := children[fixture.branch]
	if claimed.Needs != nil {
		t.Errorf("the claimed child's needs = %v, want none: it waits on nothing", claimed.Needs)
	}
	if claimed.Claim == nil || claimed.Claim.Actor.Kind != "user" || claimed.Claim.Actor.ID != "alice" {
		t.Fatalf("the claimed child's claim = %#v, want alice's", claimed.Claim)
	}

	for _, child := range []model.IssueChild{blocked, claimed} {
		own := apitest.ReadIssue(t, fixture.handler, child.Key, "alice")
		if !slices.Equal(child.Needs, own.BlockedBy) {
			t.Errorf("%s needs %v as a child and is blocked by %v as an issue", child.Key, child.Needs, own.BlockedBy)
		}
		if !reflect.DeepEqual(child.Claim, own.Claim) {
			t.Errorf("%s is claimed by %#v as a child and %#v as an issue", child.Key, child.Claim, own.Claim)
		}
	}

	response := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/issues/"+fixture.root, nil, "alice")
	fields := map[string]map[string]json.RawMessage{}
	for _, child := range apitest.DecodeBody[struct {
		Children []map[string]json.RawMessage `json:"children"`
	}](t, response).Children {
		var key string
		if err := json.Unmarshal(child["key"], &key); err != nil {
			t.Fatalf("read a child's key: %v", err)
		}
		fields[key] = child
	}
	if _, sent := fields[fixture.leaf]["claim"]; sent {
		t.Errorf("the unclaimed child sends claim %s, want the field left out", fields[fixture.leaf]["claim"])
	}
	if _, sent := fields[fixture.branch]["needs"]; sent {
		t.Errorf("the child waiting on nothing sends needs %s, want the field left out", fields[fixture.branch]["needs"])
	}
	if _, sent := fields[fixture.leaf]["blocked_by"]; sent {
		t.Errorf("a child sends blocked_by %s, which is the issue's own name and no child's", fields[fixture.leaf]["blocked_by"])
	}

	for _, target := range []string{"/api/v1/issues/" + fixture.root, "/api/v2/issues/" + fixture.root + "?include=children"} {
		for _, trees := range []bool{false, true} {
			response := apitest.TreesRequest(t, fixture.handler, target, trees)
			if answer := response.Body.String(); !strings.Contains(answer, `"The **leaf** title"`) || strings.Contains(answer, `"title_tree"`) {
				t.Errorf("GET %s trees=%v answers a child's or a blocker's title with a tree, or no child: %s", target, trees, answer)
			}
		}
	}

	apitest.QmSetNodeVisibility(t, fixture.database, "issue", fixture.blockers[1], "author", `{"kind":"user","id":"bob"}`)
	target := "/api/v2/issues/" + fixture.root + "/tree?kind=issue"
	for _, trees := range []bool{false, true} {
		response := apitest.TreesRequest(t, fixture.handler, target, trees)
		answer := apitest.DecodeBody[struct {
			Nodes []struct {
				ID    string `json:"id"`
				Child struct {
					Needs    []string `json:"needs"`
					Blockers []struct {
						Key string `json:"key"`
					} `json:"blockers"`
				} `json:"child"`
			} `json:"nodes"`
		}](t, response)
		if len(answer.Nodes) != 2 {
			t.Fatalf("GET %s: got %d nodes, want the branch and leaf", target, len(answer.Nodes))
		}
		for index, node := range answer.Nodes {
			at := fmt.Sprintf("nodes.%d.", index)
			switch node.ID {
			case fixture.branch:
				if trees {
					apitest.RequireTextTrees(t, target, response, at, []apitest.WrittenText{{Field: "text", Markdown: "The **branch** title"}}, nil)
				}
			case fixture.leaf:
				if !slices.Equal(node.Child.Needs, fixture.blockers[:1]) || len(node.Child.Blockers) != 1 || node.Child.Blockers[0].Key != fixture.blockers[0] {
					t.Errorf("visible child needs=%v blockers=%+v, want only %s", node.Child.Needs, node.Child.Blockers, fixture.blockers[0])
				}
				if trees {
					apitest.RequireTextTrees(t, target, response, at, []apitest.WrittenText{{Field: "text", Markdown: "The **leaf** title"}}, nil)
				}
			default:
				t.Errorf("GET %s: unexpected node %s", target, node.ID)
			}
		}
		if strings.Contains(response.Body.String(), fixture.blockers[1]) || strings.Contains(response.Body.String(), "hidden") {
			t.Errorf("GET %s trees=%v discloses the hidden blocker: %s", target, trees, response.Body.String())
		}
		if !trees {
			apitest.RequireNoTrees(t, target, response)
		}
	}
}

func readIssueChildren(t *testing.T, handler http.Handler, key string) []model.IssueChild {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Children []model.IssueChild `json:"children"`
	}](t, response).Children
}
