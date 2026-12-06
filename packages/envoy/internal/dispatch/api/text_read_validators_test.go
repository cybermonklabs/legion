package api

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// scopeDependencyRoute is one route whose answer a validator read before its rows decides
// (readCommentListBasis or issueEventBasis), and whose answer the server may keep.
type scopeDependencyRoute struct {
	route    string
	target   func(f *scopeDependencyFixture) string
	texts    []scopedTextAt
	artifact bool // the route lists a project document's comments
	events   bool // the route pages an issue's events
}

// scopeDependencyRoutes are the six routes that read readCommentListBasis or issueEventBasis:
// answerCommentList for an issue's and a project document's comment list, listIssueCommentsV2,
// listArtifactCommentsV2, listIssueEvents and listIssueEventsV2.
var scopeDependencyRoutes = []scopeDependencyRoute{
	{route: "/api/v1/issues/{key}/comments", texts: scopedArrayOfComments,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/comments" }},
	{route: "/api/v1/artifacts/{id}/comments", texts: scopedArrayOfComments, artifact: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/artifacts/" + f.project + "/comments" }},
	{route: "/api/v2/issues/{key}/comments", texts: scopedItemsOfComments,
		target: func(f *scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/comments?limit=200" }},
	{route: "/api/v2/artifacts/{id}/comments", texts: scopedItemsOfComments, artifact: true,
		target: func(f *scopeDependencyFixture) string {
			return "/api/v2/artifacts/" + f.project + "/comments?limit=200"
		}},
	{route: "/api/v1/issues/{key}/events", texts: scopedArrayOfEvents, events: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/events" }},
	{route: "/api/v2/issues/{key}/events", texts: scopedItemsOfEvents, events: true,
		target: func(f *scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/events?limit=200" }},
}

// scopeDependency is one input of a text's scope for its reader: the node whose visibility a row
// changes (nodeKind, and the fixture's name of it on an issue's route and on a project document's),
// and the text whose document the change moves, judged in field (question_document where empty).
// A route that cannot hold the combination says why: issueReason on an issue's comment list and
// event log, artifactReason on a project document's comment list, listReason on any comment list,
// eventsReason on an issue's event log.
type scopeDependency struct {
	name                        string
	nodeKind                    string
	issueNode, artifactNode     string
	issueText, artifactText     string
	issueReason, artifactReason string
	listReason, eventsReason    string
	field                       string
	// issuePrimary and artifactPrimary name the reply that quotes the text, whose own
	// question_document the change must leave as ScopeOf answers it: a quoted holder's or a quoted
	// ask's visibility is no input of the reply's own walk.
	issuePrimary, artifactPrimary string
	// itself marks the text's own node: a read may leave out a text its reader may not see.
	itself bool
}

const (
	scopeOwnerFirst = "a project document's comment is owned by that document, and refs.ScopeOf takes the owner before an " +
		"anchor-less comment's answered ask, its parent and its issue's spec (ScopeOf: anchored, else owner, else ...)"
	scopeCommentsOnly = "a comment list answers comments alone (shapedComment); an ask's or a message's text reaches no comment list"
)

// scopeDependencies are every input of a text's scope walk for its reader (refs.ScopeOf, its
// comment walk commentScope): the comment itself, its issue's spec, its anchored document, its
// owning document, the document of the ask a reply answers and that ask's issue's spec, the parent
// of a reply and an intermediate reply of a chain, each by its visibility to the reader; and for
// the events, which also hold asks and messages, an ask's document, the ask itself, a message's
// spec and the message itself.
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
	{name: "the document of the answered ask", nodeKind: graphstore.KindArtifact, issueNode: "asked", issueText: "tAr", artifactReason: scopeOwnerFirst},
	{name: "the spec of the answered ask's issue", nodeKind: graphstore.KindArtifact, issueNode: "spec", issueText: "tQr", artifactReason: scopeOwnerFirst},
	{name: "the parent of a reply", nodeKind: graphstore.KindComment, issueNode: "tC", issueText: "tR", artifactReason: scopeOwnerFirst},
	{name: "an intermediate reply of a chain", nodeKind: graphstore.KindComment, issueNode: "tI1", issueText: "tI2", artifactReason: scopeOwnerFirst},
	{name: "the document of an ask", nodeKind: graphstore.KindArtifact, issueNode: "ask", issueText: "tAsk", listReason: scopeCommentsOnly},
	{name: "the ask itself", nodeKind: graphstore.KindAsk, issueNode: "tAsk2", issueText: "tAsk2", listReason: scopeCommentsOnly, itself: true},
	{name: "the spec of a message", nodeKind: graphstore.KindArtifact, issueNode: "spec", issueText: "tM", listReason: scopeCommentsOnly},
	{name: "the message itself", nodeKind: graphstore.KindMessage, issueNode: "tM2", issueText: "tM2", listReason: scopeCommentsOnly, itself: true},
	// The quoted ask's own node is the node the row changes, so a reply's quote of its block is a
	// text of that node: reserved, the quote is left out of the reply (it is read as everyReader).
	{name: "the ask whose block a reply quotes", nodeKind: graphstore.KindAsk, issueNode: "tQ2", issueText: "tQ2", issuePrimary: "tQ2b",
		artifactNode: "tPA", artifactText: "tPA", artifactPrimary: "tPAb", itself: true,
		eventsReason: "an event's quoted block (payload.reply_block, reply_body) is drawn by no page, so no event names its holder's document"},
	{name: "the ask a reply answers, quoted by its event", nodeKind: graphstore.KindAsk, issueNode: "tQ", issueText: "tQ", issuePrimary: "tQr",
		field: scopedReadAskField, listReason: "a comment list carries no ask_question of the ask a reply answers (shapedComment); " +
			"only a comment.created event quotes it"},
}

// reasonFor is why route cannot hold dependency, or "" where it can.
func (dependency scopeDependency) reasonFor(route scopeDependencyRoute) string {
	switch {
	case !route.events && dependency.listReason != "":
		return dependency.listReason
	case route.events && dependency.eventsReason != "":
		return dependency.eventsReason
	case route.artifact:
		return dependency.artifactReason
	default:
		return dependency.issueReason
	}
}

// primaryOn is the fixture's name of the reply that quotes the text on route, "" for none.
func (dependency scopeDependency) primaryOn(route scopeDependencyRoute) string {
	if route.artifact {
		return dependency.artifactPrimary
	}
	return dependency.issuePrimary
}

// nodeAndText are the fixture's names of the node a row changes and of the text it reads on route.
func (dependency scopeDependency) nodeAndText(route scopeDependencyRoute) (string, string) {
	if route.artifact {
		return dependency.artifactNode, dependency.artifactText
	}
	return dependency.issueNode, dependency.issueText
}

// scopeDependencyFixture is the seed of the validator test: an issue with its spec and three more
// documents (one a comment is anchored to, one an answered ask is anchored to, one an ask is
// anchored to), a project document, and one text for each input of a text's scope. documents maps
// a document's name to its reference key, the id of its node.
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
func TestTextReadValidatorTracksEachScopeDependency(t *testing.T) {
	t.Parallel()
	mounted := map[string]bool{}
	for _, route := range (&server{}).routes() {
		mounted[route.Method+" "+route.Pattern] = true
	}
	for _, route := range scopeDependencyRoutes {
		if !mounted[http.MethodGet+" "+route.route] {
			t.Errorf("%s is no mounted GET route", route.route)
		}
		for _, dependency := range scopeDependencies {
			node, text := dependency.nodeAndText(route)
			if dependency.reasonFor(route) == "" && (node == "" || text == "") {
				t.Errorf("%s on %s has neither a row nor a reason it cannot hold one", dependency.name, route.route)
			}
		}
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	f := seedScopeDependencies(t, handler, database)
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a node reserved for alice: %v", err)
	}
	for _, route := range scopeDependencyRoutes {
		t.Run(http.MethodGet+" "+route.route, func(t *testing.T) {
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
}

// runScopeDependencyRow is one row: warm, change the one input, read again with the kept ETag.
// The node ends open, as the seed wrote it.
func runScopeDependencyRow(t *testing.T, handler http.Handler, database *store.Store, served *server, f *scopeDependencyFixture,
	route scopeDependencyRoute, dependency scopeDependency, toNamed bool, reserved string,
) {
	t.Helper()
	nodeName, textName := dependency.nodeAndText(route)
	nodeID := f.texts.id(nodeName)
	if dependency.nodeKind == graphstore.KindArtifact {
		nodeID = f.documents[nodeName]
	}
	textKind, textID := f.texts.kinds[textName], f.texts.id(textName)
	bob := privateNodeReader()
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
	setScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, privateNodeAuthor(), visibility(!toNamed))
	defer setScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, privateNodeAuthor(), graphstore.VisibilityProject)
	before := scope()
	if (before == "") != toNamed {
		t.Fatalf("the fixture decides nothing: bob's scope of %s (%s) before the change is %q", textName, textID, before)
	}
	served.listAnswers = newListAnswerCache()
	awaitQuietDatabase(t, database, false)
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

	setScopedNodeVisibility(t, database, dependency.nodeKind, nodeID, privateNodeAuthor(), visibility(toNamed))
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
		// The reply that quotes the text keeps its own document: the quoted node is no input of
		// its walk, so a read that moved it with the quote names the wrong document.
		primaryKind, primaryID := f.texts.kinds[primary], f.texts.id(primary)
		own, err := refs.ScopeOf(context.Background(), database.Pool, bob, primaryKind, primaryID)
		if err != nil {
			t.Fatalf("read bob's scope of %s %s: %v", primaryKind, primaryID, err)
		}
		requireScopeDependencyText(t, route, again.Body.Bytes(), scopeDependency{name: dependency.name}, primaryKind, primaryID, own.Document,
			"the quoting reply's own document after the change")
	}
}

// requireScopeDependencyText fails unless body holds the text, naming want (null where want is
// empty). A text's own node reserved from its reader may be left out of the answer.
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

// scopedWanted is want as a failure states it.
func scopedWanted(want string) string {
	if want == "" {
		return "null"
	}
	return fmt.Sprintf("%q", want)
}

// seedScopeDependencies writes the validator test's seed through handler as alice and bob, and
// answers it once every document has settled and the servers on database are quiet.
func seedScopeDependencies(t *testing.T, handler http.Handler, database *store.Store) *scopeDependencyFixture {
	t.Helper()
	const project = "QDEP"
	texts := &scopedReadFixture{ids: map[string]string{}, kinds: map[string]string{}, owners: map[string]string{}, events: map[string]int64{}}
	created := createInteractionIssue(t, handler, project, "Every input of a scope", "# Spec\n\nThe plan passage.\n")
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
		uploaded := uploadDocument(t, handler, "/api/v1/issues/"+f.issue, document.file, "# Notes\n\n"+document.passage+"\n")
		f.documents[document.name] = uploaded.Artifact.RefKey
		slugs[document.name] = uploaded.Artifact.Slug
		settled = append(settled, uploaded.Artifact.ID)
	}
	projectDocument := createProjectDocument(t, handler, project, "Dependency notes", "# Dependency notes\n\nThe project passage.\n")
	f.project = projectDocument.ID
	f.documents["project"] = projectDocument.RefKey
	settled = append(settled, projectDocument.ID)

	comment := func(name, login string, input map[string]any) {
		t.Helper()
		texts.add(name, "comment", createThreadComment(t, handler, f.issue, input, login).ID)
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
	chainEnd := chosenID("c4a1e0d1", 1)
	seedExec(t, database, "the end of a chain of replies", `
		insert into comments (id, issue_key, author, body, reply_to)
		values ($1::uuid, $2, '{"kind":"user","id":"bob"}'::jsonb, 'The chain''s end.', $3::uuid)
	`, chainEnd, f.issue, texts.id("tI1"))
	seedScopedEventCopy(t, database, f.issue, "comment.created", texts.id("tR"), chainEnd, "body", "The chain's end.")
	texts.add("tI2", "comment", chainEnd)

	ask := func(name string, input map[string]any) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ask %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		texts.add(name, "ask", decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
	}
	ask("tA", map[string]any{"question": "Does the asked passage hold?", "anchor": anchor("asked", "The asked passage.")})
	comment("tAr", "bob", map[string]any{"ask_id": texts.id("tA"), "body": "It holds."})
	ask("tQ", map[string]any{"question": "Does the plan hold?"})
	comment("tQr", "bob", map[string]any{"ask_id": texts.id("tQ"), "body": "The plan holds."})
	ask("tQ2", map[string]any{"question": "Does this part hold?"})
	// The id of tQ2's question part, which its write indexed in its own transaction (askPartID
	// reads position 0, the question, of the parts AskParts lists).
	comment("tQ2b", "bob", map[string]any{"ask_id": texts.id("tQ2"), "body": "On the question itself.",
		"reply_to_block": askPartID(t, database, texts.id("tQ2"), 0)})
	ask("tAsk", map[string]any{"question": "Does the ask passage hold?", "anchor": anchor("ask", "The ask passage.")})
	ask("tAsk2", map[string]any{"question": "Does this ask stand?"})
	texts.add("tM", "message", createIssueMessage(t, handler, f.issue, map[string]any{"body": "A message on the spec."}, "alice").ID)
	texts.add("tM2", "message", createIssueMessage(t, handler, f.issue, map[string]any{"body": "The message itself."}, "alice").ID)
	for _, name := range []string{"tP", "tP2"} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.project+"/comments",
			map[string]any{"body": "On the project notes: " + name + "."}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("comment %s on the project document: status=%d body=%s", name, response.Code, response.Body.String())
		}
		texts.add(name, "comment", decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID)
	}
	askResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.project+"/asks",
		map[string]any{"question": "Does the project passage hold?"}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("ask on the project document: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	texts.add("tPA", "ask", decodeBody[struct {
		ID string `json:"id"`
	}](t, askResponse).ID)
	quoting := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.project+"/comments",
		map[string]any{"ask_id": texts.id("tPA"), "body": "On the project question.",
			"reply_to_block": askPartID(t, database, texts.id("tPA"), 0)}, "bob")
	if quoting.Code != http.StatusCreated {
		t.Fatalf("reply to a block of the project document's ask: status=%d body=%s", quoting.Code, quoting.Body.String())
	}
	texts.add("tPAb", "comment", decodeBody[struct {
		ID string `json:"id"`
	}](t, quoting).ID)
	awaitSettled(t, database, settled...)
	awaitQuietDatabase(t, database, true)
	return f
}
