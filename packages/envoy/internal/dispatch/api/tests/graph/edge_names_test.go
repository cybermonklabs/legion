//go:build testhooks

package graph_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type namedLinks struct {
	parent, child, blocker model.Issue
	root, middle, leaf     model.Comment
	onBlock                model.Comment
	question               model.Ask
	first, onFirst         model.Comment
	head, onHead           model.Comment
	direct, onDirect       model.Message
	onThat                 model.Message
	onPart                 model.Comment
	hidden, onHidden       model.Comment
}

func (links namedLinks) ids() map[string]string {
	return map[string]string{
		"parent": links.parent.Key, "child": links.child.Key, "blocker": links.blocker.Key,
		"parent's document": links.parent.PrimaryArtifactID, "child's document": links.child.PrimaryArtifactID,
		"blocker's document": links.blocker.PrimaryArtifactID,
		"root":               links.root.ID, "middle": links.middle.ID, "leaf": links.leaf.ID, "on block": links.onBlock.ID,
		"question": links.question.ID, "first": links.first.ID, "on first": links.onFirst.ID,
		"head": links.head.ID, "on head": links.onHead.ID,
		"direct": links.direct.ID, "on direct": links.onDirect.ID, "on that": links.onThat.ID, "on part": links.onPart.ID,
		"hidden": links.hidden.ID, "on hidden": links.onHidden.ID,
	}
}

func (links namedLinks) query(t *testing.T, node, kinds string) url.Values {
	t.Helper()
	ids := links.ids()
	direction, address, _ := strings.Cut(node, "=")
	parts := strings.Split(address, "/")
	for index, part := range parts {
		if id, named := ids[part]; named {
			parts[index] = id
		}
	}
	query, err := url.ParseQuery("kind=" + kinds)
	if err != nil {
		t.Fatalf("read the kinds %q: %v", kinds, err)
	}
	if query.Get("kind") == "" {
		query.Del("kind")
	}
	query.Set(direction, strings.Join(parts, "/"))
	return query
}

func (links namedLinks) requireEdges(t *testing.T, handler http.Handler, reader, target, list string, want []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var edges []model.GraphEdge
	if err := json.Unmarshal(apitest.DecodeBody[map[string]json.RawMessage](t, response)[list], &edges); err != nil {
		t.Fatalf("GET %s: read its %s: %v in %s", target, list, err, response.Body.String())
	}
	names := map[string]string{}
	for name, id := range links.ids() {
		names[id] = name
	}
	got := []string{}
	for _, edge := range edges {
		kind, node := edge.Kind, edge.Node.ID
		if edge.DependencyKind != "" {
			kind += "(" + edge.DependencyKind + ")"
		}
		for id, name := range names {
			node = strings.ReplaceAll(node, id, name)
		}
		got = append(got, kind+" "+node)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("GET %s as %s:\n got %q\nwant %q", target, reader, got, want)
	}
}

func createNamedLinks(t *testing.T, handler http.Handler, database *store.Store) namedLinks {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := func(fields map[string]any) model.Issue {
		fields["project"] = "CORE"
		return apitest.CreateIssue(t, handler, fields, "alice")
	}
	links := namedLinks{parent: issue(map[string]any{"title": "Harbour plan"}), blocker: issue(map[string]any{"title": "Dredge survey"})}
	links.child = issue(map[string]any{"title": "Crew rota", "parent": links.parent.Key, "needs": []string{links.blocker.Key}})
	comment := func(input map[string]any) model.Comment {
		return apitest.CreateThreadComment(t, handler, links.parent.Key, input, "alice")
	}
	links.root = comment(map[string]any{"body": "The root."})
	links.middle = comment(map[string]any{"body": "Alpha.\n\nBeta.", "reply_to": links.root.ID})
	links.leaf = comment(map[string]any{"body": "On the reply.", "reply_to": links.middle.ID})
	links.onBlock = comment(map[string]any{"body": "On beta.", "reply_to": links.middle.ID, "reply_to_block": "b2"})
	links.question = apitest.CreatePartAsk(t, handler, links.parent.Key, "Which berth?")
	links.first = comment(map[string]any{"body": "North.\n\nSouth.", "ask_id": links.question.ID})
	links.onFirst = comment(map[string]any{"body": "South, then.", "reply_to": links.first.ID, "reply_to_block": "b2"})
	links.head = comment(map[string]any{"body": "East.\n\nWest."})
	links.onHead = comment(map[string]any{"body": "West, then.", "reply_to": links.head.ID, "reply_to_block": "b2"})
	message := func(input map[string]any) model.Message {
		input["delivery"] = "btw"
		response := apitest.PostAgentMessage(t, handler, "s1", input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write a direct post: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Message](t, response)
	}
	links.direct = message(map[string]any{"body": "See dispatch://" + links.blocker.Key + ".\n\nWhich tide?"})
	links.onDirect = message(map[string]any{"body": "The late one.", "in_reply_to": links.direct.ID, "in_reply_to_block": "b2"})
	links.onThat = message(map[string]any{"body": "Too late.", "in_reply_to": links.onDirect.ID, "in_reply_to_block": "b1"})
	links.onPart = comment(map[string]any{"body": "The berth, then.", "ask_id": links.question.ID, "reply_to_block": "b1"})
	links.hidden = comment(map[string]any{"body": "High.\n\nLow."})
	links.onHidden = comment(map[string]any{"body": "Low, then.", "reply_to": links.hidden.ID, "reply_to_block": "b2"})
	apitest.SeedExec(t, database, "a block reserved for bob", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment_block', 'comment/' || $1 || '#b2', 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"bob"}', 0)`, links.hidden.ID)
	if _, err := database.Pool.Exec(context.Background(), `
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('CORE', 'example/core', 'main', 1, '{"kind":"user","id":"alice"}') returning id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, files) values ('CORE', 'abc123', '{}'::jsonb) returning id
		), made as (
			insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select 'CORE', c.id, c.id, '', c.parent, snapshot.id, source.id
			from source, snapshot, (values ('store', null), ('api', null), ('rows', 'store')) c (id, parent)
		)
		insert into component_depends (project_key, from_id, to_id, kind) values ('CORE', 'api', 'store', 'build')
	`); err != nil {
		t.Fatalf("store the components: %v", err)
	}
	return links
}

func requireOlderNameRefused(t *testing.T, handler http.Handler, target, kinds string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	stays := ""
	for _, edge := range blockwire.RenamedEdges {
		if stays == "" && slices.Contains(strings.Split(kinds, ","), edge.Old) {
			stays = "kind=" + edge.New
		}
	}
	if body := response.Body.String(); response.Code != http.StatusBadRequest || !strings.Contains(body, `"INVALID_REFERENCE"`) || !strings.Contains(body, stays) {
		t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_REFERENCE naming %s", target, response.Code, body, stays)
	}
}

// TestEachVersionNamesALinkOnce holds /api/v1 to the older name of each link, and /api/v2 to the
// newer one: a request there by the older one, which v2 gives as nil, is refused.
func TestEachVersionNamesALinkOnce(t *testing.T) {
	t.Parallel()
	const (
		parent  = "to=dispatch://parent"
		blocker = "to=dispatch://blocker"
		child   = "from=dispatch://child"
		spec    = "from=dispatch://child/spec"
		stored  = "to=dispatch://CORE/component/store"
		api     = "from=dispatch://CORE/component/api"
		root    = "to=dispatch://parent/comment/root"
		middle  = "to=dispatch://parent/comment/middle"
		reply   = "from=dispatch://parent/comment/middle"
		leaf    = "from=dispatch://parent/comment/leaf"
		onBlock = "from=dispatch://parent/comment/on block"
		onFirst = "from=dispatch://parent/comment/on first"
		onHead  = "from=dispatch://parent/comment/on head"

		direct      = "to=dispatch://parent/comment/direct"
		ofDirect    = "from=dispatch://parent/comment/direct"
		directReply = "to=dispatch://parent/comment/on direct"
		onDirect    = "from=dispatch://parent/comment/on direct"
		onThat      = "from=dispatch://parent/comment/on that"
		question    = "to=dispatch://parent/ask/question"
		onPart      = "from=dispatch://parent/comment/on part"
		hidden      = "to=dispatch://parent/comment/hidden"
		onHidden    = "from=dispatch://parent/comment/on hidden"
	)
	none := []string{}
	cases := []struct {
		node, kinds, reader string
		v1, v2              []string
	}{
		{node: onDirect, v1: []string{"replies_to direct"}, v2: []string{"replies_to direct"}},
		{node: onDirect, kinds: "replies_to", v1: []string{"replies_to direct"}, v2: []string{"replies_to direct"}},
		{node: onDirect, kinds: "answers", v1: []string{"answers direct"}},
		{node: direct, v1: []string{"replies_to on direct"}, v2: []string{"replies_to on direct"}},
		{node: onThat, v1: []string{"replies_to on direct"}, v2: []string{"replies_to on direct"}},
		{node: directReply, v1: []string{"replies_to on that"}, v2: []string{"replies_to on that"}},
		{node: ofDirect, v1: []string{"mentions blocker"}, v2: []string{"mentions blocker"}},

		{node: onPart, v1: []string{"replies_to ask/question#b1"}, v2: []string{"replies_to ask/question#b1"}},
		{node: onPart, kinds: "answers", v1: none},
		{node: question, kinds: "replies_to", v1: []string{"replies_to first", "replies_to on part"}, v2: []string{"replies_to first", "replies_to on part"}},

		{node: onHidden, v1: []string{"replies_to hidden"}, v2: []string{"replies_to hidden"}},
		{node: hidden, v1: []string{"replies_to on hidden"}, v2: []string{"replies_to on hidden"}},
		{node: onHidden, reader: "bob", v1: []string{"replies_to comment/hidden#b2"}, v2: []string{"replies_to comment/hidden#b2"}},
		{node: hidden, reader: "bob", v1: []string{"replies_to on hidden"}, v2: []string{"replies_to on hidden"}},

		{node: parent, v1: []string{"attached_to parent's document", "child_of child"}, v2: []string{"part_of child", "part_of parent's document"}},
		{node: parent, kinds: "child_of", v1: []string{"child_of child"}},
		{node: parent, kinds: "attached_to", v1: []string{"attached_to parent's document"}},
		{node: parent, kinds: "part_of", v1: none, v2: []string{"part_of child", "part_of parent's document"}},
		{node: parent, kinds: "part_of,child_of", v1: []string{"child_of child"}},
		{node: parent, kinds: "attached_to,part_of", v1: []string{"attached_to parent's document"}},
		{node: parent, kinds: "needs", v1: none, v2: none},

		{node: blocker, v1: []string{"attached_to blocker's document", "blocked_by child"}, v2: []string{"needs child", "part_of blocker's document"}},
		{node: blocker, kinds: "blocked_by", v1: []string{"blocked_by child"}},
		{node: blocker, kinds: "needs", v1: none, v2: []string{"needs child"}},
		{node: blocker, kinds: "needs,blocked_by", v1: []string{"blocked_by child"}},
		{node: blocker, kinds: "needs,depends_on", v1: none},

		{node: child, v1: []string{"blocked_by blocker", "child_of parent"}, v2: []string{"needs blocker", "part_of parent"}},
		{node: child, kinds: "needs,part_of", v1: none, v2: []string{"needs blocker", "part_of parent"}},
		{node: child, kinds: "child_of,needs", v1: []string{"child_of parent"}},

		{node: spec, v1: []string{"attached_to child"}, v2: []string{"part_of child"}},
		{node: spec, kinds: "attached_to", v1: []string{"attached_to child"}},
		{node: spec, kinds: "part_of", v1: none, v2: []string{"part_of child"}},

		{node: stored, v1: []string{"depends_on(build) CORE/api", "part_of CORE/rows"}, v2: []string{"needs(build) CORE/api", "part_of CORE/rows"}},
		{node: stored, kinds: "depends_on", v1: []string{"depends_on(build) CORE/api"}},
		{node: stored, kinds: "needs", v1: none, v2: []string{"needs(build) CORE/api"}},
		{node: stored, kinds: "needs&dependency_kind=build", v1: none, v2: []string{"needs(build) CORE/api"}},
		{node: stored, kinds: "needs&dependency_kind=runtime", v1: none, v2: none},
		{node: stored, kinds: "&dependency_kind=build", v1: []string{"depends_on(build) CORE/api"}, v2: []string{"needs(build) CORE/api"}},
		{node: stored, kinds: "part_of", v1: []string{"part_of CORE/rows"}, v2: []string{"part_of CORE/rows"}},
		{node: api, v1: []string{"depends_on(build) CORE/store"}, v2: []string{"needs(build) CORE/store"}},
		{node: api, kinds: "needs", v1: none, v2: []string{"needs(build) CORE/store"}},

		{node: middle, v1: []string{"replies_to leaf", "replies_to on block"}, v2: []string{"replies_to leaf", "replies_to on block"}},
		{node: middle, kinds: "answers", v1: []string{"answers leaf", "answers on block"}},
		{node: middle, kinds: "answers,replies_to", v1: []string{"replies_to leaf", "replies_to on block"}},
		{node: middle, kinds: "replies_to", v1: []string{"replies_to leaf", "replies_to on block"}, v2: []string{"replies_to leaf", "replies_to on block"}},

		{node: root, v1: []string{"replies_to middle"}, v2: []string{"replies_to middle"}},
		{node: root, kinds: "answers", v1: []string{"answers middle"}},
		{node: root, kinds: "answers,replies_to", v1: []string{"replies_to middle"}},
		{node: root, kinds: "replies_to", v1: []string{"replies_to middle"}, v2: []string{"replies_to middle"}},
		{node: reply, kinds: "answers,replies_to", v1: []string{"replies_to root"}},

		{node: leaf, v1: []string{"replies_to middle"}, v2: []string{"replies_to middle"}},
		{node: leaf, kinds: "answers", v1: []string{"answers middle"}},
		{node: leaf, kinds: "answers,replies_to", v1: []string{"replies_to middle"}},
		{node: leaf, kinds: "replies_to", v1: []string{"replies_to middle"}, v2: []string{"replies_to middle"}},
		{node: onBlock, v1: []string{"replies_to comment/middle#b2"}, v2: []string{"replies_to comment/middle#b2"}},
		{node: onBlock, kinds: "answers", v1: []string{"answers middle"}},
		{node: onBlock, kinds: "replies_to", v1: []string{"replies_to comment/middle#b2"}, v2: []string{"replies_to comment/middle#b2"}},
		{node: onFirst, kinds: "replies_to", v1: []string{"replies_to comment/first#b2"}, v2: []string{"replies_to comment/first#b2"}},
		{node: onFirst, kinds: "answers", v1: []string{"answers first"}},
		{node: onHead, kinds: "replies_to", v1: []string{"replies_to comment/head#b2"}, v2: []string{"replies_to comment/head#b2"}},
	}
	live, sent := true, []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	links := createNamedLinks(t, handler, database)
	for _, tc := range cases {
		query, reader := links.query(t, tc.node, tc.kinds), cmp.Or(tc.reader, "alice")
		links.requireEdges(t, handler, reader, "/api/v1/references?"+query.Encode(), "edges", tc.v1)
		rows := tc.kinds != "" && (tc.node == parent || tc.node == blocker)
		if tc.v2 == nil {
			requireOlderNameRefused(t, handler, "/api/v2/references?"+query.Encode(), tc.kinds)
		} else {
			links.requireEdges(t, handler, reader, "/api/v2/references?"+query.Encode(), "items", tc.v2)
		}
		if !rows {
			continue
		}
		query.Set("surface", "header")
		query.Set("node_kind", "issue,artifact,comment")
		if tc.v2 == nil {
			requireOlderNameRefused(t, handler, "/api/v2/reference-rows?"+query.Encode(), tc.kinds)
			requireOlderNameRefused(t, handler, "/api/v2/reference-row-count?"+query.Encode(), tc.kinds)
			continue
		}
		links.requireEdges(t, handler, reader, "/api/v2/reference-rows?"+query.Encode(), "items", tc.v2)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/reference-row-count?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != fmt.Sprintf(`{"count":%d}`, len(tc.v2)) {
			t.Errorf("count the rows of %s with kind=%s: status=%d body=%s, want %d", tc.node, tc.kinds, response.Code, response.Body.String(), len(tc.v2))
		}
	}
	for _, kinds := range []string{",", " , "} {
		target := "/api/v2/references?" + url.Values{"to": {"dispatch://" + links.parent.Key}, "kind": {kinds}}.Encode()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		apitest.RequireRefusal(t, "GET "+target, response, "INVALID_REFERENCE", "kind names no edge")
	}
	for key, want := range map[string]int{links.parent.Key: 2, links.child.Key: 1, links.blocker.Key: 2} {
		apitest.RequireIssueBacklinkCount(t, handler, key, want)
	}
}
