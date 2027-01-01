//go:build testhooks

package documents_test

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type scopeDependencyRoute struct {
	route    string
	form     string
	target   func(f *scopeDependencyFixture) string
	texts    []scopedTextAt
	artifact bool
	events   bool
	threads  bool
}

func (route scopeDependencyRoute) Name() string {
	return http.MethodGet + " " + route.route + route.form
}

var scopeDependencyRoutes = []scopeDependencyRoute{
	{route: "/api/v1/issues/{key}/comments", texts: scopedArrayOfComments,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/comments" }},
	{route: "/api/v1/issues/{key}/comments", form: "?order=activity", texts: scopedCommentPage, threads: true,
		target: func(f *scopeDependencyFixture) string {
			return "/api/v1/issues/" + f.issue + "/comments?order=activity&limit=100"
		}},
	{route: "/api/v1/artifacts/{id}/comments", texts: scopedArrayOfComments, artifact: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/artifacts/" + f.project + "/comments" }},
	{route: "/api/v2/issues/{key}/comments", texts: scopedItemsOfComments,
		target: func(f *scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/comments?limit=200" }},
	{route: "/api/v2/issues/{key}/comment-threads", texts: scopedCommentThreadItems, threads: true,
		target: func(f *scopeDependencyFixture) string {
			return "/api/v2/issues/" + f.issue + "/comment-threads?limit=100"
		}},
	{route: "/api/v2/artifacts/{id}/comments", texts: scopedItemsOfComments, artifact: true,
		target: func(f *scopeDependencyFixture) string {
			return "/api/v2/artifacts/" + f.project + "/comments?limit=200"
		}},
	{route: "/api/v1/issues/{key}/events", texts: scopedArrayOfEvents, events: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/events" }},
	{route: "/api/v2/issues/{key}/events", texts: scopedItemsOfEvents, events: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/events?limit=200" }},
}

type scopeDependency struct {
	name                          string
	nodeKind                      string
	issueNode, artifactNode       string
	issueText, artifactText       string
	issueReason, artifactReason   string
	listReason, eventsReason      string
	threadsReason                 string
	field                         string
	issuePrimary, artifactPrimary string
	itself                        bool
}

const (
	scopeOwnerFirst = "a project document's comment is owned by that document, and refs.ScopeOf takes the owner before an " +
		"anchor-less comment's answered ask, its parent and its issue's spec (ScopeOf: anchored, else owner, else ...)"
	scopeCommentsOnly = "a comment list answers comments alone (displaymodel.ShapedComment); an ask's or a message's text reaches no comment list"
	scopeAskEntry     = "a comment with an ask_id is an entry of its ask's thread and of no comment thread (commentThreadsWith), so " +
		"a page of comment threads answers no reply to an ask"
)

var scopeDependencies = []scopeDependency{
	{name: "the comment itself", nodeKind: graphstore.KindComment, issueNode: "tO", artifactNode: "tP2",
		issueText: "tO", artifactText: "tP2", itself: true},
	{name: "the issue's spec", nodeKind: graphstore.KindArtifact, issueNode: "spec", issueText: "tS", artifactReason: scopeOwnerFirst},
	{name: "the anchored document", nodeKind: graphstore.KindArtifact, issueNode: "anchored", issueText: "tK",
		artifactReason: "an anchor on a project document's comment must target that document (TestDocumentAnchorMustTargetTheDocument, " +
			"400 INVALID_ANCHOR), so its anchored document is its owning document, the row \"the owning document\""},
	{name: "the owning document", nodeKind: graphstore.KindArtifact, artifactNode: "project", artifactText: "tP",
		issueReason: "an issue's comment list and event log hold the issue's own comments, which no document owns: a comment a " +
			"document owns carries no issue_key, and its events go to that document's log"},
	{name: "the document of the answered ask", nodeKind: graphstore.KindArtifact, issueNode: "asked", issueText: "tAr", artifactReason: scopeOwnerFirst,
		threadsReason: scopeAskEntry},
	{name: "the spec of the answered ask's issue", nodeKind: graphstore.KindArtifact, issueNode: "spec", issueText: "tQr", artifactReason: scopeOwnerFirst,
		threadsReason: scopeAskEntry},
	{name: "the parent of a reply", nodeKind: graphstore.KindComment, issueNode: "tC", issueText: "tR", artifactReason: scopeOwnerFirst},
	{name: "an intermediate reply of a chain", nodeKind: graphstore.KindComment, issueNode: "tI1", issueText: "tI2", artifactReason: scopeOwnerFirst,
		threadsReason: "a page of comment threads answers each thread's root and the comments whose reply_to names that root " +
			"(readCommentThreadPage); the chain's end replies to the chain's middle, a reply, as no writer stores it (writers " +
			"flatten reply_to to the root), so no thread holds it"},
	{name: "the document of an ask", nodeKind: graphstore.KindArtifact, issueNode: "ask", issueText: "tAsk", listReason: scopeCommentsOnly},
	{name: "the ask itself", nodeKind: graphstore.KindAsk, issueNode: "tAsk2", issueText: "tAsk2", listReason: scopeCommentsOnly, itself: true},
	{name: "the spec of a message", nodeKind: graphstore.KindArtifact, issueNode: "spec", issueText: "tM", listReason: scopeCommentsOnly},
	{name: "the message itself", nodeKind: graphstore.KindMessage, issueNode: "tM2", issueText: "tM2", listReason: scopeCommentsOnly, itself: true},
	{name: "the ask whose block a reply quotes", nodeKind: graphstore.KindAsk, issueNode: "tQ2", issueText: "tQ2", issuePrimary: "tQ2b",
		artifactNode: "tPA", artifactText: "tPA", artifactPrimary: "tPAb", itself: true, threadsReason: scopeAskEntry,
		eventsReason: "an event's quoted block (payload.reply_block, reply_body) is drawn by no page, so no event names its holder's document"},
	{name: "the ask a reply answers, quoted by its event", nodeKind: graphstore.KindAsk, issueNode: "tQ", issueText: "tQ", issuePrimary: "tQr",
		field: scopedReadAskField, listReason: "a comment list carries no ask_question of the ask a reply answers (displaymodel.ShapedComment); " +
			"only a comment.created event quotes it"},
}

func (dependency scopeDependency) reasonFor(route scopeDependencyRoute) string {
	switch {
	case !route.events && dependency.listReason != "":
		return dependency.listReason
	case route.events && dependency.eventsReason != "":
		return dependency.eventsReason
	case route.threads && dependency.threadsReason != "":
		return dependency.threadsReason
	case route.artifact:
		return dependency.artifactReason
	default:
		return dependency.issueReason
	}
}

func (dependency scopeDependency) primaryOn(route scopeDependencyRoute) string {
	if route.artifact {
		return dependency.artifactPrimary
	}
	return dependency.issuePrimary
}

func (dependency scopeDependency) nodeAndText(route scopeDependencyRoute) (string, string) {
	if route.artifact {
		return dependency.artifactNode, dependency.artifactText
	}
	return dependency.issueNode, dependency.issueText
}

type scopeDependencyFixture struct {
	issue, project string
	texts          *scopedReadFixture
	documents      map[string]string
}

// TestTextReadValidatorTracksEachScopeDependency: for each route whose answer is decided by a
// validator read before its rows (scopeDependencyRoutes), for each input of a text's scope for its
// reader (scopeDependencies) and in each direction (a named document to none, none to a named
// document), bob reads and keeps the answer and its ETag; then only that input changes, by the
// visibility of its node, with no event and no comment written; then bob sends the kept ETag as
// If-None-Match. The answer must be a 200 whose text names the document refs.ScopeOf now answers
// bob, and whose body is not the kept one. Each combination a route cannot hold is listed with its
// reason (scopeDependency.reasonFor), so the matrix is whole.
//
// A page of a comment list stands on its list's validator, which every write a comment's document
// is decided from moves (the store marks the comment, 20261221224053_comment_list_scope_marks)
// (scopePageBounds): for a page past the first item of its list, after a comment the page answers,
// or one above the page's comments in their chain of replies, is reserved, bob's read with his
// kept ETag is answered 200 with the document refs.ScopeOf now answers; after a comment the page
// does not answer is reserved, it is answered 200 with the page's bytes as they were.
func TestTextReadValidatorTracksEachScopeDependency(t *testing.T) {
	t.Parallel()
	mounted := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		mounted[route.Method+" "+route.Pattern] = true
	}
	for _, route := range scopeDependencyRoutes {
		if !mounted[http.MethodGet+" "+route.route] {
			t.Errorf("%s is no mounted GET route", route.route)
		}
		for _, dependency := range scopeDependencies {
			node, text := dependency.nodeAndText(route)
			if dependency.reasonFor(route) == "" && (node == "" || text == "") {
				t.Errorf("%s on %s has neither a row nor a reason it cannot hold one", dependency.name, route.Name())
			}
		}
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	f := seedScopeDependencies(t, handler, database)
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a node reserved for alice: %v", err)
	}
	for _, route := range scopeDependencyRoutes {
		t.Run(route.Name(), func(t *testing.T) {
			for _, dependency := range scopeDependencies {
				if reason := dependency.reasonFor(route); reason != "" {
					t.Logf("%s: no row: %s", dependency.name, reason)
					continue
				}
				for _, toNamed := range []bool{false, true} {
					direction := "a named document to none"
					if toNamed {
						direction = "none to a named document"
					}
					t.Run(dependency.name+", "+direction, func(t *testing.T) {
						runScopeDependencyRow(t, handler, database, served, f, route, dependency, toNamed, reserved)
					})
				}
			}
		})
	}
	for _, bound := range scopePageBounds {
		t.Run(bound.name, func(t *testing.T) {
			page, whole := bound.targets(t, handler, f)
			for _, probe := range bound.probes {
				t.Run(probe.what, func(t *testing.T) {
					runScopePageBoundProbe(t, handler, database, served, f, bound, page, whole, probe, reserved)
				})
			}
		})
	}
}

func runScopeDependencyRow(t *testing.T, handler http.Handler, database *store.Store, served *api.ServerForTest, f *scopeDependencyFixture,
	route scopeDependencyRoute, dependency scopeDependency, toNamed bool, reserved string,
) {
	t.Helper()
	nodeName, textName := dependency.nodeAndText(route)
	nodeID := f.texts.id(nodeName)
	if dependency.nodeKind == graphstore.KindArtifact {
		nodeID = f.documents[nodeName]
	}
	textKind, textID := f.texts.kinds[textName], f.texts.id(textName)
	bob := apitest.PrivateNodeReader()
	visibility := func(open bool) string {
		if open {
			return graphstore.VisibilityProject
		}
		return reserved
	}
	scope := func() string {
		t.Helper()
		meta, err := refs.ScopeOf(context.Background(), database.Pool, bob, textKind, textID)
		if err != nil {
			t.Fatalf("read bob's scope of %s %s: %v", textKind, textID, err)
		}
		return meta.Document
	}
	apitest.SetScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, apitest.PrivateNodeAuthor(), visibility(!toNamed))
	defer apitest.SetScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, apitest.PrivateNodeAuthor(), graphstore.VisibilityProject)
	before := scope()
	if (before == "") != toNamed {
		t.Fatalf("the fixture decides nothing: bob's scope of %s (%s) before the change is %q", textName, textID, before)
	}
	(*api.ServerListAnswersForTest(served)), (*api.ServerCommentListsForTest(served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	testserver.AwaitQuietDatabase(t, database, false)
	target := route.target(f)
	kept := scopedGet(t, handler, target, "bob", false, nil)
	if kept.Code != http.StatusOK {
		t.Fatalf("bob's warming read of %s: status=%d body=%s", target, kept.Code, kept.Body.String())
	}
	etag := kept.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("bob's warming read of %s carries no ETag", target)
	}
	keptBody := bytes.Clone(kept.Body.Bytes())
	requireScopeDependencyText(t, route, keptBody, dependency, textKind, textID, before, "the kept answer")

	apitest.SetScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, apitest.PrivateNodeAuthor(), visibility(toNamed))
	after := scope()
	if (after == "") == toNamed {
		t.Fatalf("the fixture decides nothing: bob's scope of %s (%s) after the change is %q", textName, textID, after)
	}
	again := scopedGet(t, handler, target, "bob", false, http.Header{"If-None-Match": {etag}})
	if again.Code == http.StatusNotModified {
		t.Fatalf("bob's read with the ETag kept before %s's visibility changed was answered 304: he keeps a text naming %q, "+
			"which is now %q", nodeName, before, after)
	}
	if again.Code != http.StatusOK {
		t.Fatalf("bob's read with the kept ETag: status=%d body=%s", again.Code, again.Body.String())
	}
	if bytes.Equal(again.Body.Bytes(), keptBody) {
		t.Errorf("bob's read after %s's visibility changed answered the kept body", nodeName)
	}
	requireScopeDependencyText(t, route, again.Body.Bytes(), dependency, textKind, textID, after, "the answer after the change")
	if primary := dependency.primaryOn(route); primary != "" {
		primaryKind, primaryID := f.texts.kinds[primary], f.texts.id(primary)
		own, err := refs.ScopeOf(context.Background(), database.Pool, bob, primaryKind, primaryID)
		if err != nil {
			t.Fatalf("read bob's scope of %s %s: %v", primaryKind, primaryID, err)
		}
		requireScopeDependencyText(t, route, again.Body.Bytes(), scopeDependency{name: dependency.name}, primaryKind, primaryID, own.Document,
			"the quoting reply's own document after the change")
	}
}

func requireScopeDependencyText(t *testing.T, route scopeDependencyRoute, body []byte, dependency scopeDependency, kind, id, want, what string) {
	t.Helper()
	answer := decodeScopedAnswer(t, what, body)
	for _, text := range scopedTextsOf(answer, scopedRead{texts: route.texts}) {
		if text.kind != kind || text.id != id || text.field != cmp.Or(dependency.field, scopedReadField) {
			continue
		}
		raw, present := text.object[text.field]
		switch {
		case !present:
			t.Errorf("%s: %s %s carries no %s; want %s", what, kind, id, text.field, scopedWanted(want))
		case want == "" && raw != nil:
			t.Errorf("%s: %s %s names %v; want null", what, kind, id, raw)
		case want != "" && raw != want:
			t.Errorf("%s: %s %s names %v; want %s", what, kind, id, raw, scopedWanted(want))
		}
		return
	}
	if dependency.itself && want == "" {
		return
	}
	t.Errorf("%s holds no %s %s", what, kind, id)
}

func scopedWanted(want string) string {
	if want == "" {
		return "null"
	}
	return fmt.Sprintf("%q", want)
}

func seedScopeDependencies(t *testing.T, handler http.Handler, database *store.Store) *scopeDependencyFixture {
	t.Helper()
	const project = "QDEP"
	texts := &scopedReadFixture{ids: map[string]string{}, kinds: map[string]string{}, owners: map[string]string{}, events: map[string]int64{}}
	created := apitest.CreateInteractionIssue(t, handler, project, "Every input of a scope", "# Spec\n\nThe plan passage.\n")
	f := &scopeDependencyFixture{issue: created.Key, texts: texts, documents: map[string]string{}}
	var specKey string
	if err := database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, created.PrimaryArtifactID).Scan(&specKey); err != nil {
		t.Fatalf("read the spec's reference key: %v", err)
	}
	f.documents["spec"] = specKey
	settled := []string{created.PrimaryArtifactID}
	slugs := map[string]string{}
	for _, document := range []struct{ name, file, passage string }{
		{"anchored", "anchored-notes.md", "The anchored passage."},
		{"asked", "asked-notes.md", "The asked passage."},
		{"ask", "ask-notes.md", "The ask passage."},
	} {
		uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+f.issue, document.file, "# Notes\n\n"+document.passage+"\n")
		f.documents[document.name] = uploaded.Artifact.RefKey
		slugs[document.name] = uploaded.Artifact.Slug
		settled = append(settled, uploaded.Artifact.ID)
	}
	projectDocument := testserver.CreateProjectDocument(t, handler, project, "Dependency notes", "# Dependency notes\n\nThe project passage.\n")
	f.project = projectDocument.ID
	f.documents["project"] = projectDocument.RefKey
	settled = append(settled, projectDocument.ID)

	comment := func(name, login string, input map[string]any) {
		t.Helper()
		texts.Add(name, "comment", apitest.CreateThreadComment(t, handler, f.issue, input, login).ID)
	}
	anchor := func(document, quote string) map[string]any {
		return map[string]any{"artifact": slugs[document], "quote": quote}
	}
	comment("tO", "alice", map[string]any{"body": "The comment itself."})
	comment("tS", "alice", map[string]any{"body": "On the spec, #q1."})
	comment("tK", "alice", map[string]any{"body": "On the anchored notes.", "anchor": anchor("anchored", "The anchored passage.")})
	comment("tC", "alice", map[string]any{"body": "A thread's root."})
	comment("tR", "bob", map[string]any{"body": "A reply to the root.", "reply_to": texts.id("tC")})
	comment("tI", "alice", map[string]any{"body": "A chain's root."})
	comment("tI1", "alice", map[string]any{"body": "The chain's middle.", "reply_to": texts.id("tI")})
	chainEnd := apitest.ChosenID("c4a1e0d1", 1)
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		var at time.Time
		if err := tx.QueryRow(context.Background(), `select now()`).Scan(&at); err != nil {
			return err
		}
		node, tuples := graphstore.CommentFacts(nil, chainEnd, apitest.PrivateNodeAuthor(), at, graphstore.NoEvent, "", "", project, nil)
		if err := graphstore.Write(context.Background(), tx, []graphstore.Node{node}, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `
			insert into comments (id, issue_key, author, body, created_at, reply_to, node_kind, node_address)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'The chain''s end.', $5, $3::uuid, $4, $1)
		`, chainEnd, f.issue, texts.id("tI1"), graphstore.KindComment, at)
		return err
	}); err != nil {
		t.Fatalf("seed the end of a chain of replies: %v", err)
	}
	seedScopedEventCopy(t, database, f.issue, "comment.created", texts.id("tI1"), chainEnd, "body", "The chain's end.")
	texts.Add("tI2", "comment", chainEnd)
	comment("tN", "alice", map[string]any{"body": "The newest thread."})

	ask := func(name string, input map[string]any) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ask %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		texts.Add(name, "ask", apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
	}
	ask("tA", map[string]any{"question": "Does the asked passage hold?", "anchor": anchor("asked", "The asked passage.")})
	comment("tAr", "bob", map[string]any{"ask_id": texts.id("tA"), "body": "It holds."})
	ask("tQ", map[string]any{"question": "Does the plan hold?"})
	comment("tQr", "bob", map[string]any{"ask_id": texts.id("tQ"), "body": "The plan holds."})
	ask("tQ2", map[string]any{"question": "Does this part hold?"})
	comment("tQ2b", "bob", map[string]any{"ask_id": texts.id("tQ2"), "body": "On the question itself.",
		"reply_to_block": apitest.AskPartID(t, database, texts.id("tQ2"), 0)})
	ask("tAsk", map[string]any{"question": "Does the ask passage hold?", "anchor": anchor("ask", "The ask passage.")})
	ask("tAsk2", map[string]any{"question": "Does this ask stand?"})
	texts.Add("tM", "message", apitest.CreateIssueMessage(t, handler, f.issue, map[string]any{"body": "A message on the spec."}, "alice").ID)
	texts.Add("tM2", "message", apitest.CreateIssueMessage(t, handler, f.issue, map[string]any{"body": "The message itself."}, "alice").ID)
	for _, name := range []string{"tP", "tP2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+f.project+"/comments",
			map[string]any{"body": "On the project notes: " + name + "."}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("comment %s on the project document: status=%d body=%s", name, response.Code, response.Body.String())
		}
		texts.Add(name, "comment", apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
	}
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+f.project+"/asks",
		map[string]any{"question": "Does the project passage hold?"}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("ask on the project document: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	texts.Add("tPA", "ask", apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, askResponse).ID)
	quoting := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+f.project+"/comments",
		map[string]any{"ask_id": texts.id("tPA"), "body": "On the project question.",
			"reply_to_block": apitest.AskPartID(t, database, texts.id("tPA"), 0)}, "bob")
	if quoting.Code != http.StatusCreated {
		t.Fatalf("reply to a block of the project document's ask: status=%d body=%s", quoting.Code, quoting.Body.String())
	}
	texts.Add("tPAb", "comment", apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, quoting).ID)
	testserver.AwaitSettled(t, database, settled...)
	testserver.AwaitQuietDatabase(t, database, true)
	return f
}

type scopePageBound struct {
	name    string
	texts   []scopedTextAt
	holds   []string
	targets func(t *testing.T, handler http.Handler, f *scopeDependencyFixture) (page, whole string)
	probes  []scopePageProbe
}

type scopePageProbe struct {
	what  string
	node  string
	moves bool
}

var (
	scopedItemComments   = []scopedTextAt{{path: "items[]", kind: "comment"}}
	scopedThreadComments = []scopedTextAt{{path: "threads[].comment", kind: "comment"}, {path: "threads[].replies[]", kind: "comment"}}
	scopedLoggedComments = []scopedTextAt{{path: "items[]", kind: "comment"}, {path: "items[].replies[]", kind: "comment"}}
)

var secondThreadProbes = []scopePageProbe{
	{what: "a reply the page answers", node: "tI1", moves: true},
	{what: "the root the page answers", node: "tI", moves: true},
	{what: "the thread at the page's cursor, which the first page answers", node: "tN"},
	{what: "a thread past the page's limit", node: "tC"},
}

var scopePageBounds = []scopePageBound{
	{
		name: "GET /api/v2/issues/{key}/comments, two comments past the first", texts: scopedItemComments,
		holds: []string{"tI1", "tI2"},
		targets: func(t *testing.T, handler http.Handler, f *scopeDependencyFixture) (string, string) {
			list := "/api/v2/issues/" + f.issue + "/comments"
			whole := list + "?limit=200"
			return fmt.Sprintf("%s?limit=2&offset=%d", list, scopedPageOffset(t, handler, f, whole, "tI1")), whole
		},
		probes: []scopePageProbe{
			{what: "a comment the page answers", node: "tI1", moves: true},
			{what: "the last comment the page answers", node: "tI2", moves: true},
			{what: "the root of the page's chain of replies, before the page", node: "tI", moves: true},
			{what: "a comment before the page and in no chain of it", node: "tO"},
			{what: "a comment after the page", node: "tN"},
		},
	},
	{
		name: "GET /api/v2/artifacts/{id}/comments, one comment past the first", texts: scopedItemComments,
		holds: []string{"tP2"},
		targets: func(t *testing.T, handler http.Handler, f *scopeDependencyFixture) (string, string) {
			list := "/api/v2/artifacts/" + f.project + "/comments"
			whole := list + "?limit=200"
			return fmt.Sprintf("%s?limit=1&offset=%d", list, scopedPageOffset(t, handler, f, whole, "tP2")), whole
		},
		probes: []scopePageProbe{
			{what: "the comment the page answers", node: "tP2", moves: true},
			{what: "a comment before the page", node: "tP"},
		},
	},
	{
		name: "GET /api/v1/issues/{key}/comments?order=activity, one thread below the first page's cursor", texts: scopedThreadComments,
		holds: []string{"tI", "tI1"},
		targets: func(t *testing.T, handler http.Handler, f *scopeDependencyFixture) (string, string) {
			list := "/api/v1/issues/" + f.issue + "/comments?order=activity"
			first := scopedGet(t, handler, list+"&limit=1", "bob", false, nil)
			if first.Code != http.StatusOK {
				t.Fatalf("bob's read of %s&limit=1: status=%d body=%s", list, first.Code, first.Body.String())
			}
			before := apitest.DecodeBody[struct {
				Before *string `json:"before"`
			}](t, first).Before
			if before == nil {
				t.Fatalf("%s&limit=1 gives no cursor, though the issue holds more than one thread", list)
			}
			return list + "&limit=1&before=" + url.QueryEscape(*before), list + "&limit=100"
		},
		probes: secondThreadProbes,
	},
	{
		name: "GET /api/v2/issues/{key}/comment-threads, one thread below the first page's", texts: scopedLoggedComments,
		holds: []string{"tI", "tI1"},
		targets: func(t *testing.T, handler http.Handler, f *scopeDependencyFixture) (string, string) {
			log := "/api/v2/issues/" + f.issue + "/comment-threads"
			first := scopedGet(t, handler, log+"?limit=1", "bob", false, nil)
			if first.Code != http.StatusOK {
				t.Fatalf("bob's read of %s?limit=1: status=%d body=%s", log, first.Code, first.Body.String())
			}
			items := apitest.DecodeBody[struct {
				Items []struct {
					ID             string `json:"id"`
					LastActivityAt string `json:"last_activity_at"`
				} `json:"items"`
			}](t, first).Items
			if len(items) != 1 {
				t.Fatalf("%s?limit=1 answers %d threads, want 1", log, len(items))
			}
			return log + "?limit=1&before=" + url.QueryEscape(items[0].LastActivityAt+","+items[0].ID), log + "?limit=100"
		},
		probes: secondThreadProbes,
	},
}

func scopedPageOffset(t *testing.T, handler http.Handler, f *scopeDependencyFixture, whole, name string) int {
	t.Helper()
	response := scopedGet(t, handler, whole, "bob", false, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("bob's read of %s: status=%d body=%s", whole, response.Code, response.Body.String())
	}
	offset := slices.Index(scopedCommentIDs(t, whole, response.Body.Bytes(), scopedItemComments), f.texts.id(name))
	if offset < 1 {
		t.Fatalf("%s answers %s at offset %d; a page past the first comment needs another comment before it", whole, name, offset)
	}
	return offset
}

func scopedCommentIDs(t *testing.T, what string, body []byte, texts []scopedTextAt) []string {
	t.Helper()
	var ids []string
	for _, text := range scopedTextsOf(decodeScopedAnswer(t, what, body), scopedRead{texts: texts}) {
		ids = append(ids, text.id)
	}
	return ids
}

func runScopePageBoundProbe(t *testing.T, handler http.Handler, database *store.Store, served *api.ServerForTest, f *scopeDependencyFixture,
	bound scopePageBound, page, whole string, probe scopePageProbe, reserved string,
) {
	t.Helper()
	(*api.ServerListAnswersForTest(served)), (*api.ServerCommentListsForTest(served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest), conversations.NewCommentListCacheForTest(conversations.CommentListCacheBytesForTest)
	testserver.AwaitQuietDatabase(t, database, false)
	kept, bodies := map[string]string{}, map[string][]byte{}
	for _, target := range []string{page, whole} {
		response := scopedGet(t, handler, target, "bob", false, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("bob's warming read of %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		if kept[target] = response.Header().Get("ETag"); kept[target] == "" {
			t.Fatalf("bob's warming read of %s carries no ETag", target)
		}
		if target != page {
			continue
		}
		bodies[target] = bytes.Clone(response.Body.Bytes())
		want := make([]string, len(bound.holds))
		for i, name := range bound.holds {
			want[i] = f.texts.id(name)
		}
		if got := scopedCommentIDs(t, target, response.Body.Bytes(), bound.texts); !slices.Equal(got, want) {
			t.Fatalf("%s answers the comments %v; want %v, those of %v, which the probes judge the page by", target, got, want, bound.holds)
		}
	}
	nodeID := f.texts.id(probe.node)
	apitest.SetScopedNodeVisibility(t, database, graphstore.KindComment, nodeID, apitest.PrivateNodeAuthor(), reserved)
	defer apitest.SetScopedNodeVisibility(t, database, graphstore.KindComment, nodeID, apitest.PrivateNodeAuthor(), graphstore.VisibilityProject)
	if again := scopedGet(t, handler, whole, "bob", false, http.Header{"If-None-Match": {kept[whole]}}); again.Code != http.StatusOK {
		t.Fatalf("bob's read of %s, which answers %s, with the ETag kept before its node was reserved: status=%d, want 200, "+
			"so the reservation moved nothing the probe could judge the page by", whole, probe.node, again.Code)
	}
	again := scopedGet(t, handler, page, "bob", false, http.Header{"If-None-Match": {kept[page]}})
	switch {
	case again.Code != http.StatusOK:
		t.Errorf("bob's read of %s with the ETag kept before %s (%s) was reserved: status=%d, want 200: the page stands on "+
			"its list's validator, which the reservation moved", page, probe.node, probe.what, again.Code)
	case probe.moves && bytes.Equal(again.Body.Bytes(), bodies[page]):
		t.Errorf("bob's read of %s once %s (%s) was reserved answers the bytes kept before it: the page answers a "+
			"comment whose document that node decides", page, probe.node, probe.what)
	case !probe.moves && !bytes.Equal(again.Body.Bytes(), bodies[page]):
		t.Errorf("bob's read of %s once %s (%s) was reserved answers other bytes than those kept before it: the page "+
			"answers no comment whose document that node decides", page, probe.node, probe.what)
	}
}
