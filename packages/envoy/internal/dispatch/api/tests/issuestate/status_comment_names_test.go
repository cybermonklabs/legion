//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStatusCommentIsNamedAsItsReaderSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue of the change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
	document := apitest.DecodeBody[model.Issue](t, rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+parent, nil)).PrimaryArtifactID
	tail := "\n\n- " + visible + " moved from `todo` to `done` (`include_children`)\n\nThe plan is dispatch://" + parent + "/spec."
	reopened := func(cut int) string {
		prefix, suffix := "Dispatch reopened "+visible+" because ", " with "
		return prefix + strings.Repeat("r", cut-len(prefix)-len(suffix)-2) + suffix + hidden + " still open." + tail
	}
	bodies := []string{
		"Dispatch changed the issues below.\n\n- " + hidden + " moved from `icebox` to `done` (`include_children`)" + tail,
		reopened(240),
		reopened(480),
		"Dispatch changed the issues below." + strings.Repeat("\n- "+hidden+" moved from `icebox` to `done` (`include_children`)", 40) + tail,
		"Dispatch changed the issues below." + strings.Repeat("\n- "+hidden+" closed "+strings.Repeat("with its own long reason ", 6), 30) + tail,
	}

	type words struct {
		ref   string
		whole string
		block bool
	}
	var comments, blocks []words
	for _, body := range bodies {
		id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
		ref := "dispatch://" + parent + "/comment/" + id
		// Every comment has the address of a message too.
		asMessage := "dispatch://" + parent + "/message/" + id
		comments = append(comments, words{ref: ref, whole: body}, words{ref: asMessage, whole: body})
		read := rig.AsPerson(t, http.MethodGet, "/api/v1/comments/"+id+"/blocks", nil)
		apitest.RequireTaken(t, "read the comment's blocks", read, http.StatusOK)
		naming := 0
		for _, block := range apitest.DecodeBody[displaymodel.ItemBlocks](t, read).Blocks {
			for _, address := range []string{ref, asMessage} {
				blocks = append(blocks, words{ref: address + "#b-" + block.ID, whole: block.Text, block: true})
			}
			naming += strings.Count(block.Text, hidden)
		}
		if naming == 0 {
			t.Fatalf("no block of %q names %s", body, hidden)
		}
	}
	naming := blocks[slices.IndexFunc(blocks, func(of words) bool {
		return strings.Contains(of.ref, "/message/") && strings.Contains(of.whole, hidden)
	})]
	rig.MakePrivate(t)
	refstest.EmptyOldPartTables(t, rig.Database.Pool)
	origins := api.ServerDepsForTest(rig.Served).Origins

	for _, reader := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a reader of every project", *model.ServerReader.Viewer},
		{"a reader of one project", model.Viewer{Sees: []string{apitest.BrokerTestProject}, AnyPrivate: true}},
	} {
		sees := func(project string) bool { return reader.viewer.All || slices.Contains(reader.viewer.Sees, project) }
		name := func(of words) string {
			shown, _ := contracts.RedactDispatchStatusComment(of.whole, sees)
			if of.block {
				return refs.BlockExcerpt(shown, origins)
			}
			return refs.ItemExcerpt(shown, origins)
		}
		requireNames := func(t *testing.T, answer []string, named []words) {
			t.Helper()
			for _, of := range named {
				if want := name(of); !slices.Contains(answer, want) {
					t.Errorf("no name of %s is %q", of.ref, want)
				}
			}
			for _, said := range answer {
				if !reader.viewer.All && (strings.Contains(said, hidden) || strings.Contains(said, "icebox")) {
					t.Errorf("the answer holds %q", said)
				}
			}
		}
		t.Run(reader.name, func(t *testing.T) {
			targets := url.Values{}
			for _, of := range slices.Concat(comments, blocks) {
				targets.Add("ref", of.ref)
			}
			for _, read := range []struct {
				path  string
				named []words
			}{
				{"/api/v1/reference-targets?" + targets.Encode(), slices.Concat(comments, blocks)},
				{"/api/v2/reference-targets?" + targets.Encode(), slices.Concat(comments, blocks)},
				{"/api/v1/issues/" + visible + "/references", comments},
				{"/api/v2/issues/" + visible + "/references?relation=linked_from", nil},
				{"/api/v1/artifacts/" + document + "/references", comments},
				{"/api/v2/artifacts/" + document + "/references", comments},
				{"/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible), nil},
				{"/api/v1/references?to=" + url.QueryEscape(comments[1].ref), nil},
				{"/api/v1/references?from=" + url.QueryEscape(comments[1].ref), nil},
				{"/api/v1/references?to=" + url.QueryEscape(naming.ref), nil},
			} {
				t.Run(read.path[:min(len(read.path), 60)], func(t *testing.T) {
					var response *httptest.ResponseRecorder
					if reader.viewer.All {
						response = rig.AsPerson(t, http.MethodGet, read.path, nil)
					} else {
						response = rig.Send(t, apitest.ScopedToken, http.MethodGet, read.path, nil)
					}
					apitest.RequireTaken(t, "read the names", response, http.StatusOK)
					requireNames(t, jsonStrings(apitest.DecodeBody[any](t, response)), read.named)
				})
			}
			t.Run("nodes", func(t *testing.T) {
				who := model.Actor{Kind: "user", ID: "alice", Viewer: &reader.viewer}
				var nodes []refs.Target
				for _, of := range slices.Concat(comments, blocks) {
					ref, ok := text.ParseRef(of.ref, origins)
					target, found := refs.TargetOf(ref)
					if !ok || !found {
						t.Fatalf("%s names no target", of.ref)
					}
					nodes = append(nodes, target)
				}
				named, err := refs.TargetNodes(t.Context(), rig.Database.Pool, who, nodes, origins)
				if err != nil {
					t.Fatal(err)
				}
				excerpted, err := refs.ExcerptedNodes(t.Context(), rig.Database.Pool, who, nodes, origins)
				if err != nil {
					t.Fatal(err)
				}
				texts, _, err := refs.BlockTexts(t.Context(), rig.Database.Pool, who, nodes[len(comments):])
				if err != nil {
					t.Fatal(err)
				}
				for i, of := range blocks {
					want, _ := contracts.RedactDispatchStatusComment(of.whole, sees)
					if got := texts[nodes[len(comments)+i]]; got != want {
						t.Errorf("block %s reads %q, want %q", of.ref, got, want)
					}
				}
				edges, err := refs.Edges(t.Context(), rig.Database.Pool, who, refs.Query{Origins: origins, Direction: "in", Kind: "issue", ID: visible})
				if err != nil {
					t.Fatal(err)
				}
				excerpts := map[string]refs.Edge{}
				for _, edge := range edges {
					if edge.Excerpt != nil && edge.Excerpt.BlockID != "" {
						excerpts[edge.Node.ID] = edge
					}
				}
				cut := 0
				for i, of := range blocks {
					shown, _ := contracts.RedactDispatchStatusComment(of.whole, sees)
					edge, listed := excerpts[nodes[len(comments)+i].ID]
					if !listed || shown == of.whole {
						continue
					}
					cut++
					if source := edge.Source(); source.Head != shown {
						t.Errorf("the excerpt %q of %s names the source %+v, want the head %q", edge.Excerpt.Text, of.ref, source, shown)
					}
				}
				if !reader.viewer.All && cut == 0 {
					t.Errorf("none of the %d edges shows a block that the read cuts", len(edges))
				}
				for i, of := range slices.Concat(comments, blocks) {
					if got := named[nodes[i]].Name; got != name(of) {
						t.Errorf("node %s is named %q, want %q", of.ref, got, name(of))
					}
					if got := excerpted[nodes[i]].Excerpt; got == nil || got.Text != name(of) {
						t.Errorf("node %s has the excerpt %+v, want %q", of.ref, got, name(of))
					}
				}
			})
		})
	}
}

func TestAStatusCommentsReadsShowWhatTheirReaderSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue of the change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
	const owner, colleague = apitest.BrokerTestPerson, "bob"
	as := func(login, method, path string, body any) *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
		request.Header.Set("Dispatch-Trees", "1")
		return rig.Serve(request)
	}
	var ids, bodies []string
	for _, cut := range []int{100, 160, graph.PersonNodeTitleRunesForTest} {
		prefix, suffix := "Dispatch reopened "+visible+" because ", " with "
		body := prefix + strings.Repeat("r", cut-len(prefix)-len(suffix)-2) + suffix + hidden + " still open.\n\n- " +
			hidden + " moved from `icebox` to `done` (`include_children`)"
		id := testserver.StoreLegacyStatusComment(t, rig, parent, body)
		ids, bodies = append(ids, id), append(bodies, body)
		for _, login := range []string{owner, colleague, "carol"} {
			replied := as(login, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Seen.", "reply_to": id})
			apitest.RequireTaken(t, "reply to the comment", replied, http.StatusCreated)
		}
	}
	shortID := ids[0][:8]
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
	`, shortID+"-0000-4000-8000-000000000000", parent, core.ParentStatusRuleActorForTest, bodies[1]); err != nil {
		t.Fatalf("store a comment whose id starts as %s does: %v", ids[0], err)
	}
	tie := func(fromKind, fromID, kind, toKind, toID string) {
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"system","id":"test"}', 0, true)`, fromKind, fromID, kind, toKind, toID); err != nil {
			t.Fatalf("tie %s to %s: %v", fromID, toID, err)
		}
	}
	for _, login := range []string{owner, colleague} {
		tie(graphstore.KindSession, "ses_of_"+login, graphstore.TupleAliasOf, graphstore.KindPerson, login)
		apitest.SeedExec(t, rig.Database, "the owner of that session", `insert into session_owners (session_id, login) values ($1, $2)`, "ses_of_"+login, login)
		for _, id := range ids {
			tie(graphstore.KindComment, id, graphstore.TupleDeliveredTo, graphstore.KindSession, "ses_of_"+login)
		}
	}
	facts.LetRowsDiffer(t, rig.Database.Pool)
	if held, err := rig.Database.Pool.Exec(t.Context(), `
		update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'comment' and id = $1`, ids[1]); err != nil || held.RowsAffected() != 1 {
		t.Fatalf("name another maker on the node of comment %s: %v, %v", ids[1], held, err)
	}
	rig.MakePrivate(t)
	refstest.EmptyOldPartTables(t, rig.Database.Pool)
	origins := api.ServerDepsForTest(rig.Served).Origins
	whole := func(body string) string { return body }
	firstLine := func(body string) string { line, _ := refs.FirstLine(body, origins); return line }
	title := func(body string) string {
		line, _ := refs.FirstLineWithin(body, origins, graph.PersonNodeTitleRunesForTest)
		return line
	}

	for _, reader := range []string{owner, colleague} {
		shown := make([]string, len(bodies))
		for i, body := range bodies {
			shown[i], _ = contracts.RedactDispatchStatusComment(body, func(project string) bool {
				return reader == owner || project == apitest.BrokerTestProject
			})
		}
		for _, read := range []struct {
			name, method, path string
			body               any
			status             int
			cut                func(string) string
			named              int
		}{
			{"tree", http.MethodGet, "/api/v2/issues/" + parent + "/tree", nil, http.StatusOK, whole, 3},
			{"unchanged state", http.MethodPut, "/api/v2/comments/" + ids[0] + "/state", map[string]any{"state": "open"}, http.StatusOK, whole, 1},
			{"changed state", http.MethodPut, "/api/v2/comments/" + ids[0] + "/state", map[string]any{"state": "resolved"}, http.StatusOK, whole, 1},
			{"changed state back", http.MethodPut, "/api/v2/comments/" + ids[0] + "/state", map[string]any{"state": "open"}, http.StatusOK, whole, 1},
			{"replies", http.MethodGet, "/api/v1/me/replies", nil, http.StatusOK, firstLine, 3},
			{"threads", http.MethodGet, "/api/v2/me/threads?state=inbox", nil, http.StatusOK, firstLine, 3},
			{"Inbox", http.MethodGet, "/api/v2/me/inbox", nil, http.StatusOK, firstLine, 3},
			{"person", http.MethodGet, "/api/v1/people/" + reader + "/nodes", nil, http.StatusOK, title, 3},
			{"person nodes", http.MethodGet, "/api/v2/nodes?person=" + reader, nil, http.StatusOK, title, 3},
			{"short id", http.MethodGet, "/api/v1/comments/" + shortID, nil, http.StatusConflict, firstLine, 2},
			{"message", http.MethodGet, "/api/v1/messages/" + ids[0], nil, http.StatusOK, whole, 1},
			{"message on v2", http.MethodGet, "/api/v2/messages/" + ids[0], nil, http.StatusOK, whole, 1},
			{"message of its issue", http.MethodGet, "/api/v1/issues/" + parent + "/messages/" + ids[0], nil, http.StatusOK, whole, 1},
			{"short id of a message", http.MethodGet, "/api/v1/messages/" + shortID, nil, http.StatusConflict, firstLine, 2},
			{"message blocks", http.MethodGet, "/api/v1/messages/" + ids[0] + "/blocks", nil, http.StatusOK, whole, 0},
			{"message history", http.MethodGet, "/api/v1/messages/" + ids[0] + "/history", nil, http.StatusOK, whole, 0},
			{"message corrections", http.MethodGet, "/api/v2/messages/" + ids[0] + "/corrections", nil, http.StatusOK, whole, 0},
			{"messages of its issue", http.MethodGet, "/api/v1/issues/" + parent + "/messages", nil, http.StatusOK, whole, 0},
			{"messages of its issue on v2", http.MethodGet, "/api/v2/issues/" + parent + "/messages", nil, http.StatusOK, whole, 0},
			{"message threads of its issue", http.MethodGet, "/api/v1/issues/" + parent + "/messages?order=activity&limit=50", nil, http.StatusOK, whole, 0},
		} {
			t.Run(reader+"/"+read.name, func(t *testing.T) {
				response := as(reader, read.method, read.path, read.body)
				apitest.RequireTaken(t, read.name, response, read.status)
				answer := jsonStrings(apitest.DecodeBody[any](t, response))
				named := 0
				for _, body := range shown {
					if slices.Contains(answer, read.cut(body)) {
						named++
					}
				}
				if named < read.named {
					t.Errorf("the answer holds %d of the comments' texts, want %d: %s", named, read.named, response.Body)
				}
				for _, said := range answer {
					if reader == colleague && (strings.Contains(said, hidden) || strings.Contains(said, "icebox")) {
						t.Errorf("the answer holds %q", said)
					}
				}
			})
		}
	}
}

func TestAStatusCommentInAThreadIsReadAsItsReaderSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
	const owner, colleague = apitest.BrokerTestPerson, "bob"
	body := "Dispatch reopened " + parent + " because " + hidden + " is still open.\n\n- " + hidden + " moved from `icebox` to `todo`"
	asks := map[string]string{}
	for _, login := range []string{owner, colleague} {
		asked := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+parent+"/asks", map[string]any{
			"question": "Which way, " + login + "?", "asked_of": login, "actor": apitest.SessionActor(),
		})
		apitest.RequireTaken(t, "ask "+login, asked, http.StatusCreated)
		asks[login] = apitest.DecodeBody[model.Ask](t, asked).ID
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			insert into comments (issue_key, author, body, ask_id) values ($1, $2::jsonb, $3, $4::uuid)
		`, parent, core.ParentStatusRuleActorForTest, body, asks[login]); err != nil {
			t.Fatalf("store the status comment in the thread of %s's ask: %v", login, err)
		}
		root := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Is it moving?"}, "", ""), login))
		apitest.RequireTaken(t, login+" starts a thread", root, http.StatusCreated)
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			insert into comments (issue_key, author, body, reply_to) values ($1, $2::jsonb, $3, $4::uuid)
		`, parent, core.ParentStatusRuleActorForTest, body, apitest.DecodeBody[model.Comment](t, root).ID); err != nil {
			t.Fatalf("store the status comment as the newest reply of %s's thread: %v", login, err)
		}
	}
	rig.MakePrivate(t)
	refstest.EmptyOldPartTables(t, rig.Database.Pool)

	for _, reader := range []string{owner, colleague} {
		shown, _ := contracts.RedactDispatchStatusComment(body, func(project string) bool {
			return reader == owner || project == apitest.BrokerTestProject
		})
		newest, _ := refs.FirstLine(shown, api.ServerDepsForTest(rig.Served).Origins)
		for path, want := range map[string][]string{
			"/api/v2/me/inbox":                       {shown, newest},
			"/api/v1/inbox?assignee=me":              {shown},
			"/api/v2/asks?state=open&include=thread": {shown},
			"/api/v1/asks/" + asks[reader]:           {shown},
			"/api/v1/me/replies":                     {newest},
			"/api/v2/me/threads?state=inbox":         {newest},
		} {
			for _, trees := range []string{"", "1"} {
				t.Run(reader+path+" trees "+trees, func(t *testing.T) {
					request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), reader)
					if trees != "" {
						request.Header.Set("Dispatch-Trees", trees)
					}
					response := rig.Serve(request)
					apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
					answer := jsonStrings(apitest.DecodeBody[any](t, response))
					for _, text := range want {
						if !slices.Contains(answer, text) {
							t.Errorf("the answer does not hold %q: %s", text, response.Body)
						}
					}
					for _, said := range answer {
						if reader == colleague && (strings.Contains(said, hidden) || strings.Contains(said, "icebox")) {
							t.Errorf("the answer holds %q", said)
						}
					}
				})
			}
		}
	}
}

const statusThreadDefinition = `{"definitions":[{"words":"way","meaning":"The course the project takes.","links":[]}]}`

func TestDefineReadsAStatusCommentsThreadAsThePersonAskingSeesIt(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: statusThreadDefinition}},
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}},
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
	body := "Dispatch reopened " + parent + " because " + hidden + " is still open.\n\n- " + hidden + " moved from `icebox` to `todo`"
	rig.MakePrivate(t)
	for _, login := range []string{apitest.BrokerTestPerson, "bob"} {
		t.Run(login, func(t *testing.T) {
			ask := rig.OpenAsk(t, parent)
			apitest.SeedExec(t, rig.Database, "the status comment in the ask's thread",
				`insert into comments (issue_key, author, body, ask_id) values ($1, $2::jsonb, $3, $4::uuid)`,
				parent, core.ParentStatusRuleActorForTest, body, ask)
			as := func(method, path string, input any) *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, input, "", ""), login))
			}
			before := len(stand.Requests())
			response := as(http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": ask, "words": []string{"node"}})
			apitest.RequireTaken(t, "define the ask's words", response, http.StatusCreated)
			id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response).ID
			testwait.Until(t, "the definition to finish", func() (graphkit.DefinitionReadForTest, bool) {
				read := as(http.MethodGet, "/api/v2/definitions/"+id, nil)
				apitest.RequireTaken(t, "read the definition", read, http.StatusOK)
				defined := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, read)
				return defined, defined.State != graphkit.DefinitionDefiningForTest
			})
			rewrite := as(http.MethodPut, "/api/v2/asks/"+ask+"/rewrite", nil)
			apitest.RequireTaken(t, "rewrite the ask", rewrite, http.StatusAccepted)
			apitest.WaitAskRewrite(t, rig.Database, ask, "rewritten")
			calls := stand.Requests()[before:]
			if len(calls) != 2 {
				t.Fatalf("Define and Rewrite made %d model calls, want one each", len(calls))
			}
			shown := "Dispatch reopened " + parent + " because an issue is still open.\n\n- an issue moved (`include_children`)"
			if login == apitest.BrokerTestPerson {
				shown = body
			}
			for _, call := range calls {
				if !strings.Contains(call.Text, shown) {
					t.Errorf("the model did not get the thread text %q: %s", shown, call.Text)
				}
				if login != apitest.BrokerTestPerson && (strings.Contains(call.Text, hidden) || strings.Contains(call.Text, "icebox")) {
					t.Errorf("the model got words the person asking may not see: %s", call.Text)
				}
			}
		})
	}
}

func TestAStoppedDefineReadsAStatusCommentForItsProjectAlone(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: statusThreadDefinition}})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	const otherProject = "OTHR"
	apitest.RequireTaken(t, "create the other project",
		rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": otherProject, "name": otherProject}), http.StatusCreated)
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent of the change", nil)
	listed := rig.Issue(t, apitest.PrivateTestProject, "Changed issue of the listed project", nil)
	other := rig.Issue(t, otherProject, "Changed issue of the other project", nil)
	ask := rig.OpenAsk(t, parent)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "make the other project private too",
		`update projects set visibility = 'private', owner = $2 where key = $1`, otherProject, apitest.BrokerTestPerson)
	for _, project := range []string{apitest.PrivateTestProject, otherProject} {
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessFull, "full", project)
	}
	listedMoves := "Dispatch changed the issues below.\n\n- " + listed + " moved from `backlog` to `todo`\n"
	apitest.SeedExec(t, rig.Database, "the status comment in the ask's thread",
		`insert into comments (issue_key, author, body, ask_id, created_at) values ($1, $2::jsonb, $3, $4::uuid, now() - interval '1 minute')`,
		parent, core.ParentStatusRuleActorForTest, listedMoves+"- "+other+" moved from `icebox` to `done`", ask)
	token := apitest.MintListingToken(t, rig.Handler, apitest.AccessFull, "a token for one project", []string{apitest.PrivateTestProject})
	finished := func(id string) graphkit.DefinitionReadForTest {
		return testwait.Until(t, "the definition to finish", func() (graphkit.DefinitionReadForTest, bool) {
			read := apitest.TokenRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions/"+id, nil, token, "")
			apitest.RequireTaken(t, "read the definition", read, http.StatusOK)
			defined := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, read)
			return defined, defined.State != graphkit.DefinitionDefiningForTest
		})
	}
	response := apitest.TokenRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": ask, "words": []string{"node"}}, token, "")
	apitest.RequireTaken(t, "define the ask's words", response, http.StatusCreated)
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response).ID
	finished(id)
	testwait.Returns(t, "the first run to end", rig.Served.Detached.Wait)
	testserver.StopDefinition(t, rig.Database, id)
	if err := api.ServerResumeDefinitionForTest(rig.Served, t.Context(), id, apitest.AccessFull); err != nil {
		t.Fatalf("resume the stopped definition: %v", err)
	}
	if resumed := finished(id); len(resumed.Definitions) != 1 {
		t.Fatalf("the resumed definition = %+v, want the model's one definition", resumed)
	}
	calls := stand.Requests()
	if len(calls) != 2 {
		t.Fatalf("the Define and its resumed run made %d model calls, want one each", len(calls))
	}
	shown := listedMoves + contracts.DispatchStatusCommentHiddenMove
	for index, run := range []string{"first", "resumed"} {
		if !strings.Contains(calls[index].Text, shown) {
			t.Errorf("the %s run did not send the thread text %q: %s", run, shown, calls[index].Text)
		}
		for _, word := range []string{other, "icebox"} {
			if strings.Contains(calls[index].Text, word) {
				t.Errorf("the %s run sent %q, which the token hides: %s", run, word, calls[index].Text)
			}
		}
	}
}

func jsonStrings(value any) []string {
	switch value := value.(type) {
	case string:
		return []string{value}
	case []any:
		var all []string
		for _, item := range value {
			all = append(all, jsonStrings(item)...)
		}
		return all
	case map[string]any:
		var all []string
		for _, item := range value {
			all = append(all, jsonStrings(item)...)
		}
		return all
	}
	return nil
}
