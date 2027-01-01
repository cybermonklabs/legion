//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func requireMessageFacts(t *testing.T, what string, node model.GraphNode, want apitest.NodeFacts) {
	t.Helper()
	want.ParentVersion = node.ParentVersion
	apitest.RequireFacts(t, what, node, want)
}

func requireSameNode(t *testing.T, what string, got, want model.GraphNode) {
	t.Helper()
	if got.Kind != want.Kind || got.ID != want.ID {
		t.Fatalf("%s = %s %s, want %s %s", what, got.Kind, got.ID, want.Kind, want.ID)
	}
	apitest.RequireFacts(t, what, got, apitest.FactsOf(want))
}

func latestIssueEventAt(t *testing.T, database *store.Store, key, eventType string) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select created_at from events where issue_key = $1 and type = $2 order by seq desc limit 1
	`, key, eventType).Scan(&at); err != nil {
		t.Fatalf("read %s's latest %s event: %v", key, eventType, err)
	}
	return at
}

func artifactCreatedAt(t *testing.T, database *store.Store, id string) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(context.Background(), `select created_at from artifacts where id = $1`, id).Scan(&at); err != nil {
		t.Fatalf("read when artifact %s was made: %v", id, err)
	}
	return at
}

// If this test fails because it is brittle, delete it.
func TestEveryNodeKindCarriesItsFacts(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	sessionID := apitest.SessionActor()["id"].(string)
	alice, bob, session, nobody := []string{"user:alice"}, []string{"user:bob"}, []string{"session:" + sessionID}, []string{}

	parentIssue := apitest.CreateSpecIssue(t, handler, "CORE", "Parent spec.\n")
	child := apitest.CreateChildIssue(t, handler, "CORE", parentIssue.Key, "Child spec paragraph.\n\nSecond paragraph.\n")
	parentRef, childRef, specRef := "dispatch://"+parentIssue.Key, "dispatch://"+child.Key, "dispatch://"+child.Key+"/spec"
	namesNone := model.NamedDocumentOf(model.TextScope{Named: true})
	namesSpec := model.NamedDocumentOf(model.TextScope{Named: true, Document: child.PrimaryArtifactID})
	ofChild := &model.NodeParent{Kind: "issue", ID: child.Key, Ref: childRef, NamedDocument: namesNone}
	ofSpec := &model.NodeParent{Kind: "artifact", ID: child.PrimaryArtifactID, Ref: specRef, NamedDocument: namesSpec}

	issueRequest := func(path string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.Created(t, "POST "+path, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+path, body, "alice"))
	}
	anchored := apitest.DecodeBody[model.Comment](t, issueRequest("/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Child spec paragraph"}, "body": "Why this paragraph?",
	}))
	reply := apitest.DecodeBody[model.Comment](t, issueRequest("/comments", map[string]any{"body": "Because.", "reply_to": anchored.ID}))
	replyToReply := apitest.DecodeBody[model.Comment](t, issueRequest("/comments", map[string]any{"body": "Agreed.", "reply_to": reply.ID}))
	ask := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "a session's ask", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks", map[string]any{
		"question": "Ship it?", "actor": apitest.SessionActor(),
	})))
	inThread := apitest.DecodeBody[model.Comment](t, issueRequest("/comments", map[string]any{"body": "Context for the ask.", "ask_id": ask.ID}))
	anchoredAsk := apitest.DecodeBody[model.Ask](t, issueRequest("/asks", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Second paragraph"}, "question": "Is this right?",
	}))
	message := apitest.DecodeBody[model.Message](t, issueRequest("/messages", map[string]any{"body": "Status update."}))
	replyMessage := apitest.DecodeBody[model.Message](t, issueRequest("/messages", map[string]any{"body": "Thanks.", "in_reply_to": message.ID}))
	upload := func(name, mime string, content []byte) model.Artifact {
		return apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, apitest.Created(t, "upload "+name, apitest.MultipartRequest(t, handler, "/api/v1/issues/"+child.Key+"/artifacts", map[string]string{"name": name}, name, mime, content, "alice"))).Artifact
	}
	file, image := upload("notes.txt", "text/plain", []byte("plain notes\n")), upload("shot.png", "image/png", apitest.PngBytes("pixels"))

	specV2 := testserver.EditSpec(t, handler, child.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": "Third paragraph."}})
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.Created(t, "request approval of the spec", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": apitest.SessionActor(),
	}))).Ask

	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\n")
	apitest.Created(t, "write version 2 of the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design\n\nRevised.\n",
		"precondition": apitest.UploadBase(t, handler, design.ID),
	}, "alice"))
	designRef := "dispatch://CORE/artifact/" + design.Slug
	designComment := apitest.DecodeBody[model.Comment](t, apitest.Created(t, "comment on the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/comments", map[string]any{
		"body": "Looks right.",
	}, "alice")))
	designAsk := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "ask on the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/asks", map[string]any{
		"question": "Ship the design?",
	}, "alice")))

	const conversation = "conversation-session"
	var photoID string
	var photoMadeAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text, created_at
	`, conversation).Scan(&photoID, &photoMadeAt); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text)))
	`, photoID, conversation); err != nil {
		t.Fatalf("store the file's version: %v", err)
	}

	webMade, webChanged := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('CORE', 1, 'acme/core', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (901, 'CORE', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('CORE', 'platform', 'Platform', '', null, 901, 1), ('CORE', 'web', 'Web', '', 'platform', 901, 1),
			('CORE', 'orphan', 'Orphan', '', 'retired', 901, 1)`,
		`insert into component_facts (project_key, id, made_at, changed_at) values
			('CORE', 'platform', null, null), ('CORE', 'web', '2026-10-01T09:00:00Z', '2026-10-02T09:00:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed components: %v\n%s", err, statement)
		}
	}

	renamedAt := latestIssueEventAt(t, database, child.Key, "issue.updated")
	if !renamedAt.After(child.CreatedAt) {
		t.Fatalf("the rename at %s is not after the child's creation at %s", renamedAt, child.CreatedAt)
	}
	specMadeAt := artifactCreatedAt(t, database, child.PrimaryArtifactID)
	specChangedAt := apitest.VersionOf(t, database, child.PrimaryArtifactID, specV2.Number).CreatedAt
	designChangedAt := apitest.VersionOf(t, database, design.ID, 2).CreatedAt
	ofHead := &model.NodeParent{Kind: "comment", ID: anchored.ID, Ref: childRef + "/comment/" + anchored.ID, NamedDocument: namesSpec}
	ofDesign := &model.NodeParent{Kind: "artifact", ID: design.ID, Ref: designRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: design.ID})}
	itemRef := func(kind, id string) string { return childRef + "/" + kind + "/" + id }
	unchanged := func(by []string, at time.Time, parent *model.NodeParent, version *int) apitest.NodeFacts {
		return apitest.NodeFacts{MadeBy: by, MadeAt: &at, ChangedBy: by, ChangedAt: &at, Parent: parent, ParentVersion: version}
	}
	if specV2.Number != 2 {
		t.Fatalf("the spec edit wrote version %d, want 2", specV2.Number)
	}

	for _, test := range []struct {
		what, ref string
		want      apitest.NodeFacts
	}{
		{"issue P", parentRef, unchanged(alice, parentIssue.CreatedAt, nil, nil)},
		{"issue C", childRef, apitest.NodeFacts{MadeBy: alice, MadeAt: &child.CreatedAt, ChangedBy: bob, ChangedAt: &renamedAt, Parent: &model.NodeParent{Kind: "issue", ID: parentIssue.Key, Ref: parentRef, NamedDocument: namesNone}}},
		{"C's spec", specRef, apitest.NodeFacts{MadeBy: alice, MadeAt: &specMadeAt, ChangedBy: alice, ChangedAt: &specChangedAt, Parent: ofChild}},
		{"the anchored comment", itemRef("comment", anchored.ID), unchanged(alice, anchored.CreatedAt, ofSpec, new(1))},
		{"the reply", itemRef("comment", reply.ID), unchanged(alice, reply.CreatedAt, ofHead, nil)},
		{"the reply to the reply", itemRef("comment", replyToReply.ID), unchanged(alice, replyToReply.CreatedAt, ofHead, nil)},
		{"the ask on C", itemRef("ask", ask.ID), unchanged(session, ask.CreatedAt, ofChild, nil)},
		{"the comment in the ask's thread", itemRef("comment", inThread.ID), unchanged(alice, inThread.CreatedAt, &model.NodeParent{Kind: "ask", ID: ask.ID, Ref: itemRef("ask", ask.ID), NamedDocument: namesSpec}, nil)},
		{"the anchored ask", itemRef("ask", anchoredAsk.ID), unchanged(alice, anchoredAsk.CreatedAt, ofSpec, new(1))},
		{"the message", itemRef("message", message.ID), unchanged(alice, message.CreatedAt, ofChild, nil)},
		{"the reply message", itemRef("message", replyMessage.ID), unchanged(alice, replyMessage.CreatedAt, &model.NodeParent{Kind: "message", ID: message.ID, Ref: itemRef("message", message.ID), NamedDocument: namesSpec}, nil)},
		{"the file", childRef + "/artifact/" + file.Slug, apitest.NodeFacts{MadeBy: alice, MadeAt: &file.CreatedAt, ChangedBy: alice, ChangedAt: new(apitest.VersionOf(t, database, file.ID, 1).CreatedAt), Parent: ofChild}},
		{"the image", childRef + "/artifact/" + image.Slug, apitest.NodeFacts{MadeBy: alice, MadeAt: &image.CreatedAt, ChangedBy: alice, ChangedAt: new(apitest.VersionOf(t, database, image.ID, 1).CreatedAt), Parent: ofChild}},
		{"the approval request", itemRef("ask", approval.ID), unchanged(session, approval.CreatedAt, ofSpec, new(2))},
		{"the project document", designRef, apitest.NodeFacts{MadeBy: alice, MadeAt: &design.CreatedAt, ChangedBy: alice, ChangedAt: &designChangedAt}},
		{"the project document's comment", designRef + "/comment/" + designComment.ID, unchanged(alice, designComment.CreatedAt, ofDesign, new(2))},
		{"the project document's ask", designRef + "/ask/" + designAsk.ID, unchanged(alice, designAsk.CreatedAt, ofDesign, new(2))},
		{"the conversation's file", "dispatch://agent/" + conversation + "/artifact/photo-png", apitest.NodeFacts{
			MadeBy: []string{"session:" + conversation}, MadeAt: &photoMadeAt, ChangedBy: []string{"session:" + conversation},
			ChangedAt: new(apitest.VersionOf(t, database, photoID, 1).CreatedAt), Parent: &model.NodeParent{Kind: "session", ID: conversation, NamedDocument: namesNone},
		}},
		{"component web", "dispatch://CORE/component/web", apitest.NodeFacts{
			MadeBy: nobody, MadeAt: &webMade, ChangedBy: nobody, ChangedAt: &webChanged,
			Parent: &model.NodeParent{Kind: "component", ID: "CORE/platform", Ref: "dispatch://CORE/component/platform", NamedDocument: namesNone},
		}},
		{"component platform", "dispatch://CORE/component/platform", apitest.NodeFacts{MadeBy: nobody, ChangedBy: nobody}},
		{"component orphan", "dispatch://CORE/component/orphan", apitest.NodeFacts{MadeBy: nobody, ChangedBy: nobody}},
	} {
		apitest.RequireFacts(t, test.what, apitest.ReadNode(t, handler, test.ref), test.want)
	}

	followers := apitest.ReadGraph(t, handler, url.Values{"from": {itemRef("ask", ask.ID)}, "kind": {"followed_by"}}).Edges
	if len(followers) != 1 || followers[0].Node.Kind != "session" || followers[0].Node.ID != sessionID {
		t.Fatalf("the ask's followers = %#v, want session %s", followers, sessionID)
	}
	apitest.RequireFacts(t, "the session following the ask", followers[0].Node,
		unchanged(session, ask.CreatedAt, nil, nil))
}

func TestTheFactsOfAnEdgesOtherEndAreTheNodesOwn(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	parentIssue := apitest.CreateSpecIssue(t, handler, "CORE", "Parent spec.\n")
	child := apitest.CreateChildIssue(t, handler, "CORE", parentIssue.Key, apitest.ShipIt("Ship it.")+"\n\nOther paragraph.\n")
	parentRef, childRef, specRef := "dispatch://"+parentIssue.Key, "dispatch://"+child.Key, "dispatch://"+child.Key+"/spec"
	blockRef := specRef + "#b-ship%5Fit"
	testserver.EditIssueDocumentAs(t, handler, child.Key, "spec", "bob", []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})

	head := apitest.CreateReferenceAPIComment(t, handler, child.Key, "A head comment.")
	reply := apitest.DecodeBody[model.Comment](t, apitest.Created(t, "reply", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments", map[string]any{
		"body": "A reply.", "reply_to": head.ID,
	}, "bob")))
	repliesTo := apitest.ReadGraph(t, handler, url.Values{"from": {childRef + "/comment/" + reply.ID}, "kind": {"replies_to"}}).Edges
	if len(repliesTo) != 1 {
		t.Fatalf("the reply's replies_to edges = %#v, want one", repliesTo)
	}
	requireSameNode(t, "the reply's replies_to end", repliesTo[0].Node, apitest.ReadNode(t, handler, childRef+"/comment/"+head.ID))

	up := apitest.ReadGraph(t, handler, url.Values{"from": {childRef}, "kind": {"child_of"}}).Edges
	if len(up) != 1 {
		t.Fatalf("C's child_of edges = %#v, want one", up)
	}
	requireSameNode(t, "C's child_of end", up[0].Node, apitest.ReadNode(t, handler, parentRef))
	down := apitest.ReadGraph(t, handler, url.Values{"to": {parentRef}, "kind": {"child_of"}}).Edges
	if len(down) != 1 {
		t.Fatalf("child_of edges into P = %#v, want one", down)
	}
	requireSameNode(t, "the child_of edge into P's other end", down[0].Node, apitest.ReadNode(t, handler, childRef))

	apitest.CreateReferenceAPIComment(t, handler, child.Key, "Decided in "+blockRef+".")
	var atBlock *model.GraphNode
	for _, edge := range apitest.ReadGraph(t, handler, url.Values{"to": {specRef}}).Edges {
		if edge.Block != nil {
			atBlock = edge.Block
		}
	}
	if atBlock == nil {
		t.Fatal("the spec's read names no block at any edge")
	}
	requireSameNode(t, "the spec read's edges[].block", *atBlock, apitest.ReadNode(t, handler, blockRef))

	rollout := testserver.UploadIssueDocument(t, handler, child.Key, "rollout.md", "Ship per "+blockRef+".\n")
	rolloutRef := "dispatch://" + child.Key + "/artifact/" + rollout.Slug
	response := apitest.BlockLinksRequest(t, handler, url.Values{"from": {rolloutRef}, "to": {specRef}})
	apitest.Succeeded(t, "GET /api/v1/block-links", response)
	var raw struct {
		From  map[string]json.RawMessage `json:"from"`
		To    map[string]json.RawMessage `json:"to"`
		Links []struct {
			From map[string]json.RawMessage `json:"from"`
			To   map[string]json.RawMessage `json:"to"`
		} `json:"links"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode block links %s: %v", response.Body.String(), err)
	}
	apitest.RequireFactKeys(t, "block-links from", raw.From)
	apitest.RequireFactKeys(t, "block-links to", raw.To)
	for _, link := range raw.Links {
		apitest.RequireFactKeys(t, "block-links links[].from", link.From)
		apitest.RequireFactKeys(t, "block-links links[].to", link.To)
	}
	links := apitest.DecodeBody[model.BlockLinks](t, response)
	requireSameNode(t, "block-links from", links.From, apitest.ReadNode(t, handler, rolloutRef))
	requireSameNode(t, "block-links to", links.To, apitest.ReadNode(t, handler, specRef))
	if len(links.Links) != 1 {
		t.Fatalf("links from rollout.md to the spec = %#v, want one", links.Links)
	}
	for _, link := range links.Links {
		requireSameNode(t, "block-links links[].from", link.From, apitest.ReadNode(t, handler, link.From.Ref))
		requireSameNode(t, "block-links links[].to", link.To, apitest.ReadNode(t, handler, link.To.Ref))
	}
}

// If this test fails because it is brittle, delete it.
func TestAChangeMovesOnlyTheChangedNode(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	session := []string{"session:" + apitest.SessionActor()["id"].(string)}
	alice, bob := []string{"user:alice"}, []string{"user:bob"}
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	issueRef, specRef := "dispatch://"+issue.Key, "dispatch://"+issue.Key+"/spec"
	otherRef := specRef + "#b-" + testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)["Other paragraph."]
	ofIssue := &model.NodeParent{Kind: "issue", ID: issue.Key, Ref: issueRef, NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true})}
	ofSpec := &model.NodeParent{Kind: "artifact", ID: issue.PrimaryArtifactID, Ref: specRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}

	editedAsk := func(question string) (string, string, apitest.NodeFacts) {
		t.Helper()
		ask := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "a session's ask", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "HTTP"}, {"label": "MCP"}}, "actor": apitest.SessionActor(),
		})))
		askRef := issueRef + "/ask/" + ask.ID
		apitest.RequireFacts(t, "the ask as written", apitest.ReadNode(t, handler, askRef), apitest.NodeFacts{MadeBy: session, MadeAt: &ask.CreatedAt, ChangedBy: session, ChangedAt: &ask.CreatedAt, Parent: ofIssue})
		edit := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{"question": question + " Reworded."}, "alice")
		apitest.Succeeded(t, "edit the ask as alice", edit)
		edited := apitest.DecodeBody[struct {
			EditedAt *string `json:"edited_at"`
		}](t, edit)
		var editedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select edited_at from asks where id = $1`, ask.ID).Scan(&editedAt); err != nil || edited.EditedAt == nil {
			t.Fatalf("read the ask's edit: %v (edited_at %v)", err, edited.EditedAt)
		}
		if !editedAt.After(ask.CreatedAt) {
			t.Fatalf("the edit at %s is not after the ask was made at %s", editedAt, ask.CreatedAt)
		}
		afterEdit := apitest.NodeFacts{MadeBy: session, MadeAt: &ask.CreatedAt, ChangedBy: alice, ChangedAt: &editedAt, Parent: ofIssue}
		apitest.RequireFacts(t, "the ask alice edited", apitest.ReadNode(t, handler, askRef), afterEdit)
		return ask.ID, *edited.EditedAt, afterEdit
	}
	askRef := func(id string) string { return issueRef + "/ask/" + id }
	answered, editedAt, afterEdit := editedAsk("Which implementation?")
	apitest.Succeeded(t, "answer the ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{
		"selected": []string{"HTTP"}, "expected_edited_at": editedAt,
	}, "bob"))
	apitest.RequireFacts(t, "the answered ask", apitest.ReadNode(t, handler, askRef(answered)), afterEdit)
	resolved, _, afterEdit := editedAsk("Which transport?")
	apitest.Succeeded(t, "resolve the ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Decided.",
	}, "bob"))
	apitest.RequireFacts(t, "the resolved ask", apitest.ReadNode(t, handler, askRef(resolved)), afterEdit)

	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment.")
	commentRef := issueRef + "/comment/" + comment.ID
	apitest.Succeeded(t, "edit the comment", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "An edited comment."}, "alice"))
	var commentEditedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select edited_at from comments where id = $1`, comment.ID).Scan(&commentEditedAt); err != nil {
		t.Fatalf("read the comment's edit: %v", err)
	}
	commentFacts := apitest.NodeFacts{MadeBy: alice, MadeAt: &comment.CreatedAt, ChangedBy: alice, ChangedAt: &commentEditedAt, Parent: ofIssue}
	apitest.RequireFacts(t, "the comment alice edited", apitest.ReadNode(t, handler, commentRef), commentFacts)
	if !commentEditedAt.After(comment.CreatedAt) {
		t.Fatalf("the comment's edit at %s is not after it was made at %s", commentEditedAt, comment.CreatedAt)
	}
	apitest.Succeeded(t, "resolve the comment as bob", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "bob"))
	apitest.RequireFacts(t, "the comment bob resolved", apitest.ReadNode(t, handler, commentRef), commentFacts)

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message.\n\nIts second paragraph."}, "alice")
	messageRef := issueRef + "/message/" + message.ID
	ofMessage := &model.NodeParent{Kind: "message", ID: message.ID, Ref: messageRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}
	requireMessageFacts(t, "the message as sent", apitest.ReadNode(t, handler, messageRef),
		apitest.NodeFacts{MadeBy: alice, MadeAt: &message.CreatedAt, ChangedBy: alice, ChangedAt: &message.CreatedAt, Parent: ofIssue})
	messageBlockRefs := func(step string) map[string]string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+message.ID+"/blocks", nil, "alice")
		apitest.Succeeded(t, step, response)
		refs := map[string]string{}
		for _, block := range apitest.DecodeBody[displaymodel.ItemBlocks](t, response).Blocks {
			refs[block.Text] = block.Ref
		}
		return refs
	}
	sent := messageBlockRefs("read the message's blocks as sent")
	requireMessageFacts(t, "a block of the message as sent", apitest.ReadNode(t, handler, sent["Its second paragraph."]),
		apitest.NodeFacts{MadeBy: alice, MadeAt: &message.CreatedAt, ChangedBy: alice, ChangedAt: &message.CreatedAt, Parent: ofMessage})
	edited := apitest.EditIssueMessage(t, handler, message.ID, "A message.\n\nIts second paragraph, reworded.\n\nAnd a third.", "alice")
	if edited.EditedAt == nil || !edited.EditedAt.After(message.CreatedAt) {
		t.Fatalf("the message's edit at %v is not after it was sent at %s", edited.EditedAt, message.CreatedAt)
	}
	requireMessageFacts(t, "the message alice edited", apitest.ReadNode(t, handler, messageRef),
		apitest.NodeFacts{MadeBy: alice, MadeAt: &message.CreatedAt, ChangedBy: alice, ChangedAt: edited.EditedAt, Parent: ofIssue})
	corrected := messageBlockRefs("read the message's blocks after the edit")
	if corrected["A message."] != sent["A message."] {
		t.Fatalf("the block the edit left alone is %s, want the block the message was sent with, %s",
			corrected["A message."], sent["A message."])
	}
	requireMessageFacts(t, "the message block the edit left alone", apitest.ReadNode(t, handler, corrected["A message."]),
		apitest.NodeFacts{MadeBy: alice, MadeAt: &message.CreatedAt, ChangedBy: alice, ChangedAt: &message.CreatedAt, Parent: ofMessage})
	requireMessageFacts(t, "the message block the edit reworded", apitest.ReadNode(t, handler, corrected["Its second paragraph, reworded."]),
		apitest.NodeFacts{MadeBy: alice, MadeAt: &message.CreatedAt, ChangedBy: alice, ChangedAt: edited.EditedAt, Parent: ofMessage})
	requireMessageFacts(t, "the message block the edit added", apitest.ReadNode(t, handler, corrected["And a third."]),
		apitest.NodeFacts{MadeBy: alice, MadeAt: edited.EditedAt, ChangedBy: alice, ChangedAt: edited.EditedAt, Parent: ofMessage})

	unclaimed := apitest.ReadNode(t, handler, issueRef)
	apitest.Succeeded(t, "claim the issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{}, "bob"))
	requireSameNode(t, "the claimed issue", apitest.ReadNode(t, handler, issueRef), unclaimed)

	other := apitest.ReadNode(t, handler, otherRef)
	v1At, specMadeAt := apitest.VersionOf(t, database, issue.PrimaryArtifactID, 1).CreatedAt, artifactCreatedAt(t, database, issue.PrimaryArtifactID)
	apitest.RequireFacts(t, "the block bob will not edit", other, apitest.NodeFacts{
		MadeBy: alice, MadeAt: &v1At, ChangedBy: alice, ChangedAt: &v1At, Parent: ofSpec, ParentVersion: new(1),
	})
	v2 := testserver.EditIssueDocumentAs(t, handler, issue.Key, "spec", "bob", []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})
	v2At := apitest.VersionOf(t, database, issue.PrimaryArtifactID, v2.Number).CreatedAt
	apitest.RequireFacts(t, "the edited spec", apitest.ReadNode(t, handler, specRef), apitest.NodeFacts{MadeBy: alice, MadeAt: &specMadeAt, ChangedBy: bob, ChangedAt: &v2At, Parent: ofIssue})
	apitest.RequireFacts(t, "the edited block", apitest.ReadNode(t, handler, blockRef), apitest.NodeFacts{
		MadeBy: alice, MadeAt: &v1At, ChangedBy: bob, ChangedAt: &v2At, Parent: ofSpec, ParentVersion: &v2.Number,
	})
	requireSameNode(t, "the block bob did not edit", apitest.ReadNode(t, handler, otherRef), other)
}

func TestAnEditedPostsNodeAndItsBlocksCarryTheEditTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edited posts as nodes", "A spec")
	cited := apitest.CreateReferenceAPIIssue(t, handler, "TEST")
	issueRef, citedRef := "dispatch://"+issue.Key, "dispatch://"+cited.Key
	body := "One.\n\nSee " + citedRef + "."
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	posts := []struct{ kind, id, table string }{
		{"comment", comment.ID, "comments"}, {"message", message.ID, "messages"},
	}
	requireEdited := func(step string, node model.GraphNode, want *time.Time) {
		t.Helper()
		if !apitest.SameInstant(node.EditedAt, want) {
			t.Fatalf("%s: %s %s edited_at = %v, want %v", step, node.Kind, node.ID, node.EditedAt, want)
		}
	}
	requirePost := func(step, kind, id string, want *time.Time) {
		t.Helper()
		requireEdited(step+": the post", apitest.ReadNode(t, handler, issueRef+"/"+kind+"/"+id), want)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+id+"/blocks", nil, "alice")
		apitest.Succeeded(t, step+": read the blocks", response)
		blocks := apitest.DecodeBody[displaymodel.ItemBlocks](t, response)
		requireEdited(step+": the blocks read's item", blocks.Item, want)
		if len(blocks.Blocks) != 2 {
			t.Fatalf("%s: the %s's blocks = %#v, want its two", step, kind, blocks.Blocks)
		}
		for _, block := range blocks.Blocks {
			requireEdited(step+": its block "+block.ID, apitest.ReadNode(t, handler, block.Ref), want)
		}
		var citing *model.GraphNode
		for _, edge := range apitest.ReadGraph(t, handler, url.Values{"to": {citedRef}}).Edges {
			if edge.Node.ID == id || edge.Node.Parent != nil && edge.Node.Parent.ID == id {
				citing = &edge.Node
			}
		}
		if citing == nil {
			t.Fatalf("%s: no edge at %s names the %s %s", step, citedRef, kind, id)
		}
		requireEdited(step+": the node citing "+citedRef, *citing, want)
	}
	for _, post := range posts {
		requirePost("as written", post.kind, post.id, nil)
	}

	apitest.EditThreadComment(t, handler, comment.ID, "One, reworded.\n\nSee "+citedRef+".", "alice")
	apitest.EditIssueMessage(t, handler, message.ID, "One, reworded.\n\nSee "+citedRef+".", "alice")
	for _, post := range posts {
		var editedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select edited_at from `+post.table+` where id = $1`, post.id).Scan(&editedAt); err != nil {
			t.Fatalf("read the edit of %s %s: %v", post.kind, post.id, err)
		}
		requirePost("after the edit", post.kind, post.id, &editedAt)
	}
}

func TestABlockSeenFirstAtItsDocumentsFirstIndexingHasNoMaker(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n\nSecond paragraph.\n")
	spec := issue.PrimaryArtifactID
	specRef := "dispatch://" + issue.Key + "/spec"
	v2 := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "First paragraph.", "with": "First paragraph, revised."}})
	v3 := testserver.EditIssueDocumentAs(t, handler, issue.Key, "spec", "bob", []map[string]any{{"op": "replace", "find": "Second paragraph.", "with": "Second paragraph, revised."}})
	if v2.Number != 2 || v3.Number != 3 {
		t.Fatalf("the second and third writes are versions %d and %d, want 2 and 3", v2.Number, v3.Number)
	}

	for _, statement := range []string{
		`delete from block_refs where artifact_id = $1`,
		`delete from document_blocks where artifact_id = $1`,
		`delete from document_block_texts where artifact_id = $1`,
		`delete from document_indexed_versions where artifact_id = $1`,
		`update document_block_versions set version = null where artifact_id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, spec); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("reconcile the block index: %v", err)
	}
	apitest.RequireIndexedAt(t, database, spec, 3)

	v2At, v3At := apitest.VersionOf(t, database, spec, 2).CreatedAt, apitest.VersionOf(t, database, spec, 3).CreatedAt
	ofSpec := &model.NodeParent{Kind: "artifact", ID: spec, Ref: specRef, NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: spec})}
	ids := testserver.BlockIDsByText(t, handler, spec)
	for _, test := range []struct {
		paragraph string
		version   int
		by        string
		at        *time.Time
	}{
		{paragraph: "First paragraph, revised.", version: 2, by: "user:alice", at: &v2At},
		{paragraph: "Second paragraph, revised.", version: 3, by: "user:bob", at: &v3At},
	} {
		node := apitest.ReadNode(t, handler, specRef+"#b-"+ids[test.paragraph])
		if node.ChangedVersion != test.version {
			t.Fatalf("%q changed_version = %d, want %d", test.paragraph, node.ChangedVersion, test.version)
		}
		apitest.RequireFacts(t, test.paragraph, node, apitest.NodeFacts{MadeBy: []string{}, ChangedBy: []string{test.by}, ChangedAt: test.at, Parent: ofSpec, ParentVersion: new(test.version)})
	}

	v4 := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": "Third paragraph."}})
	v4At := apitest.VersionOf(t, database, spec, v4.Number).CreatedAt
	added := apitest.ReadNode(t, handler, specRef+"#b-"+testserver.BlockIDsByText(t, handler, spec)["Third paragraph."])
	apitest.RequireFacts(t, "the block version 4 added", added, apitest.NodeFacts{
		MadeBy: []string{"user:alice"}, MadeAt: &v4At, ChangedBy: []string{"user:alice"}, ChangedAt: &v4At, Parent: ofSpec, ParentVersion: &v4.Number,
	})
}

func TestAPinnedBlockCarriesItsFacts(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	spec := issue.PrimaryArtifactID
	ofSpec := &model.NodeParent{Kind: "artifact", ID: spec, Ref: "dispatch://" + issue.Key + "/spec",
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: spec})}
	v2 := testserver.EditIssueDocumentAs(t, handler, issue.Key, "spec", "bob", []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})
	v1At, v2At := apitest.VersionOf(t, database, spec, 1).CreatedAt, apitest.VersionOf(t, database, spec, v2.Number).CreatedAt

	current := apitest.ReadNode(t, handler, blockRef)
	pinned := apitest.ReadNode(t, handler, blockRef+"@v1")
	if pinned.Pin == nil || pinned.Pin.State != "changed" {
		t.Fatalf("the pin to version 1 = %#v, want changed", pinned.Pin)
	}
	requireSameNode(t, "the pin to the current block", pinned, current)
	apitest.RequireFacts(t, "the current block", current, apitest.NodeFacts{
		MadeBy: []string{"user:alice"}, MadeAt: &v1At, ChangedBy: []string{"user:bob"}, ChangedAt: &v2At, Parent: ofSpec, ParentVersion: &v2.Number,
	})

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, 3, markdown, authors from artifact_versions where artifact_id = $1 and number = $2
	`, spec, v2.Number); err != nil {
		t.Fatalf("write a version as an older build would: %v", err)
	}
	removed := testserver.EditIssueDocumentAs(t, handler, issue.Key, "spec", "bob", []map[string]any{{"op": "delete", "block": "ship_it"}})
	if removed.Number != 4 {
		t.Fatalf("the deletion is version %d, want 4", removed.Number)
	}
	removedAt := apitest.VersionOf(t, database, spec, removed.Number).CreatedAt
	pin := apitest.ReadNode(t, handler, blockRef+"@v2")
	if pin.Pin == nil || pin.Pin.State != "removed" || pin.Pin.RemovedVersion != removed.Number {
		t.Fatalf("the pin to version 2 = %#v, want removed in version %d", pin.Pin, removed.Number)
	}
	apitest.RequireFacts(t, "the pin to the removed block", pin, apitest.NodeFacts{
		MadeBy: []string{"user:alice"}, MadeAt: &v1At, ChangedBy: []string{"user:bob"}, ChangedAt: &removedAt, Parent: ofSpec, ParentVersion: &v2.Number,
	})
}

func TestABlockAskBelongsToTheVersionThatAddedIt(t *testing.T) {
	t.Parallel()
	documentClock := clocktest.New(time.Now())
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: documentClock})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Context paragraph.\n")
	spec := issue.PrimaryArtifactID
	specRef := "dispatch://" + issue.Key + "/spec"
	added := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{
		"op": "insert", "after": "end",
		"markdown": ":::ask{#decide urgency=\"med\" multiple=\"false\"}\nShip the decision?\n\n- Ship: Now.\n- Hold: Later.\n:::\n",
	}})
	apitest.AwaitSettledOn(t, fmt.Sprintf("ask block %q on %s to be indexed (the inbox's ask blocks)", "decide", spec), func() ([]string, bool) {
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
		}
		var listed []string
		for _, ask := range apitest.DecodeBody[[]model.Ask](t, inbox) {
			if ask.BlockID == nil {
				continue
			}
			listed = append(listed, *ask.BlockID)
			if *ask.BlockID != "decide" {
				continue
			}
			if ask.Question != "Ship the decision?" || ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != spec {
				t.Fatalf("indexed ask = %#v", ask)
			}
			return listed, true
		}
		return listed, false
	}, documentClock)
	var askID string
	if err := database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1 and block_id = 'decide'`, spec).Scan(&askID); err != nil {
		t.Fatalf("read the block ask: %v", err)
	}
	askRef := "dispatch://" + issue.Key + "/ask/" + askID
	blockRef := specRef + "#b-decide"
	want := func(what string) {
		t.Helper()
		node := apitest.ReadNode(t, handler, askRef)
		if !reflect.DeepEqual(node.Parent, &model.NodeParent{Kind: "artifact", ID: spec, Ref: specRef,
			NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: spec})}) || node.ParentVersion == nil || *node.ParentVersion != added.Number {
			t.Fatalf("%s: the block ask's parent = %s, want the spec at version %d", what, apitest.FactsOf(node), added.Number)
		}
	}
	want("as written")

	before := apitest.ReadNode(t, handler, blockRef).ChangedVersion
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": "Closing paragraph."}})
	want("after a later edit")
	ask := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")).Ask
	apitest.Succeeded(t, "answer the block ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt,
	}, "alice"))
	changed := apitest.AwaitSettledOn(t, fmt.Sprintf("the answer to move the block's changed version past %d (its last version)", before), func() (int, bool) {
		changed := apitest.ReadNode(t, handler, blockRef).ChangedVersion
		return changed, changed > before
	}, documentClock)
	if latest := apitest.DocumentVersions(t, handler, spec); changed != latest[len(latest)-1].Number {
		t.Fatalf("the answer moved the block's changed version to %d, want the version the answer wrote, %d: the answer changes the block's kept state alone", changed, latest[len(latest)-1].Number)
	}
	want("after its answer")
}

func TestAnActorThatDoesNotDecodeFailsTheRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Spec paragraph.\n")
	issueRef, specRef := "dispatch://"+issue.Key, "dispatch://"+issue.Key+"/spec"
	comment := apitest.DecodeBody[model.Comment](t, apitest.Created(t, "comment on the issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment.",
	}, "alice")))
	commentRef := issueRef + "/comment/" + comment.ID
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	fails := func(what, ref string) {
		t.Helper()
		query := url.Values{"to": {ref}}
		if response := apitest.GraphRequest(t, handler, query); response.Code != http.StatusInternalServerError {
			t.Fatalf("%s: GET /api/v1/references?%s: status=%d body=%s, want 500", what, query.Encode(), response.Code, response.Body.String())
		}
	}

	exec("store a JSON null creator", `update issues set created_by = 'null'::jsonb where key = $1`, issue.Key)
	node := apitest.ReadNode(t, handler, issueRef)
	if node.MadeBy == nil || len(node.MadeBy) != 0 {
		t.Fatalf("the issue whose creator is JSON null is made by %#v, want []", node.MadeBy)
	}
	if got := apitest.ActorNames(node.ChangedBy); !slices.Equal(got, []string{"user:alice"}) {
		t.Fatalf("the issue whose creator is JSON null was last changed by %v, want [user:alice]", got)
	}

	for _, author := range []string{`"not an actor"`, `[1]`, `[{"kind": "user", "id": "alice"}]`} {
		facts.SetAuthor(t, database.Pool, "comment", comment.ID, author)
		fails("a comment whose author is "+author, commentRef)
	}
	// The shape guard of artifact_versions.authors refuses both values, so they are stored with it
	// dropped, in this test's own database alone.
	exec("drop the shape guard of artifact_versions.authors", `drop trigger artifact_versions_authors_shape on artifact_versions`)
	for _, authors := range []string{`{"kind": "user", "id": "alice"}`, `[1]`} {
		exec("store spec authors "+authors, `update artifact_versions set authors = $1::jsonb where artifact_id = $2`, authors, issue.PrimaryArtifactID)
		fails("a spec whose latest version's authors are "+authors, specRef)
	}
}
