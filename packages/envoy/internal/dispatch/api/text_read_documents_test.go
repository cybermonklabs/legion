package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/jackc/pgx/v5"
)

// scopedReader is one reader of the document test: the login a request names and the actor
// refs.ScopeOf answers for. alice wrote the texts and keeps the reserved documents; bob reads them.
type scopedReader struct {
	login string
	actor model.Actor
}

var scopedReaders = []scopedReader{{login: "alice", actor: privateNodeAuthor()}, {login: "bob", actor: privateNodeReader()}}

// TestEachTextReadNamesItsDocument: every read of the inventory (text_read_inventory_test.go), with
// and without `Dispatch-Trees: 1`, answers each comment, ask and message it holds, and each
// document a short document id's 409 lists, with `question_document`, the document refs.ScopeOf
// answers for the request's reader, under the field placement contract written at the top of that
// file: a text on the second document names it, a text on a document reserved for its author names
// it to the author and null to bob, a direct message names null, and a document names itself. Each
// subtest first proves the answer holds the texts the read is for, by kind and id, and only then
// judges the member, which must be present (null where there is no document, never left out). A
// read at the seed's cut is judged against ScopeOf at that cut.
//
// Before it reads, its first subtest walks the schema of every answer each read declares with a
// body in the committed OpenAPI documents, its 409 ID_AMBIGUOUS among them, and holds each stored
// text with a display tree there to a case of the inventory at that status, to a holder in the
// same answer that has one, or to a reason the page reads no question map for it, and each case to
// an object of the answer it names (requireScopedTreeCoverage).
//
// Then the answers a server keeps and the validators it gives (the comment lists, the event feeds,
// the issue references and the reference names) are read by both readers in both orders, plain and
// gzipped, and with the other reader's validator; the visibility of the reserved documents is
// changed and changed back, once between two reads and once inside a read, and no answer or 304
// may then name a document its reader may no longer see. Then the live feed's frame of a new
// comment names no document at all. Last, on an issue whose spec is reserved for its author, the
// open questions of the decisions read name that spec to its author and null to bob
// (requireReservedSpecOpenQuestions).
func TestEachTextReadNamesItsDocument(t *testing.T) {
	t.Parallel()
	reads := scopedReadInventory()
	requireScopedReadCoverage(t, reads)
	t.Run("each display tree of a read's answer schema has a case, a holder or a reason", func(t *testing.T) {
		requireScopedTreeCoverage(t, reads)
	})
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	f := seedScopedReads(t, rig.handler, rig.database)
	requireScopedReadKinds(t, f, reads)
	scopes := &scopedExpectations{database: rig.database, f: f, cache: map[string]string{}}
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			t.Run(scopedReadVariant(read, trees), func(t *testing.T) {
				answers := map[string]any{}
				for _, reader := range scopedReaders {
					response := scopedGet(t, rig.handler, read.target(f), reader.login, trees, nil)
					if response.Code != read.wantStatus() {
						t.Fatalf("%s reads %s: status=%d body=%s, want %d", reader.login, read.target(f), response.Code,
							response.Body.String(), read.wantStatus())
					}
					answers[reader.login] = decodeScopedAnswer(t, reader.login+" reads "+read.target(f), scopedBody(t, response))
					if read.countsOnly {
						requireScopedInboxCounts(t, reader, answers[reader.login])
					} else if read.asOf && read.route == "/api/v2/me/inbox" {
						requireScopedInboxAtCut(t, reader, answers[reader.login])
					}
				}
				for _, kind := range read.kinds {
					t.Run(kind, func(t *testing.T) {
						for _, reader := range scopedReaders {
							scopes.require(t, read, reader, kind, answers[reader.login])
						}
					})
				}
			})
		}
	}
	t.Run("kept answers and validators are each reader's own", func(t *testing.T) {
		for _, read := range reads {
			if !read.conditional() {
				continue
			}
			t.Run(read.name(), func(t *testing.T) {
				for _, order := range [][2]scopedReader{{scopedReaders[0], scopedReaders[1]}, {scopedReaders[1], scopedReaders[0]}} {
					for _, gzipped := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s warms, %s reads, gzip=%t", order[0].login, order[1].login, gzipped), func(t *testing.T) {
							scopes.requireOwnAnswers(t, rig, read, order[0], order[1], gzipped)
						})
					}
				}
			})
		}
	})
	t.Run("visibility that changes and changes back", func(t *testing.T) {
		for _, read := range reads {
			if !read.conditional() || !scopedReadHoldsReserved(read) {
				continue
			}
			t.Run(read.name(), func(t *testing.T) {
				scopes.requireTransitions(t, rig, read)
			})
		}
	})
	t.Run("visibility that changes inside a kept read", func(t *testing.T) {
		// A second server on the same database whose every statement passes the gate
		// (scopedReadGateTracer): a read marked with a gate is held before its second statement,
		// the first after its validator, until the test opens the gate. The caller's identity is
		// resolved on the ungated pool, so the validator is the read's first statement.
		gated, _, _, gatedServed := newRegisteredTestServer(t, testServerOptions{
			store: rig.database, identity: headerIdentity(rig.database), tracer: scopedReadGateTracer{},
		})
		for _, route := range []string{
			"/api/v1/issues/{key}/comments", "/api/v2/issues/{key}/comments", "/api/v1/issues/{key}/events", "/api/v2/issues/{key}/events",
		} {
			index := slices.IndexFunc(reads, func(read scopedRead) bool { return read.route == route && read.form == "" })
			if index < 0 {
				t.Fatalf("the inventory holds no plain read of %s", route)
			}
			t.Run(reads[index].name(), func(t *testing.T) {
				scopes.requireChangeInsideARead(t, gated, gatedServed, reads[index])
			})
		}
	})
	t.Run("the live frame of a new comment names no document", func(t *testing.T) {
		requireLiveFrameNamesNoDocument(t, rig, f)
	})
	t.Run("the decisions read's open questions name a spec reserved for its author to its author alone", func(t *testing.T) {
		requireReservedSpecOpenQuestions(t, rig)
	})
}

// requireScopedInboxCounts holds the textless read to the counts report, not an empty list.
func requireScopedInboxCounts(t *testing.T, reader scopedReader, answer any) {
	t.Helper()
	root, _ := answer.(map[string]any)
	items, isArray := root["items"].([]any)
	_, hasTotal := root["total"]
	if !isArray || len(items) != 0 || hasTotal {
		t.Errorf("%s's Inbox counts report must have an empty items array and no total; got %v", reader.login, root)
	}
	counts, _ := root["counts"].(map[string]any)
	for _, field := range []string{"asks_waiting", "threads_unread", "needs_you", "by_type"} {
		if _, ok := counts[field]; !ok {
			t.Errorf("%s's Inbox counts report has no counts.%s", reader.login, field)
		}
	}
}

// requireScopedInboxAtCut keeps the cut's ask entries distinct from the current thread rows and
// counts. The ask's own replies at items[].ask.thread.replies[] still have historical records.
func requireScopedInboxAtCut(t *testing.T, reader scopedReader, answer any) {
	t.Helper()
	root, _ := answer.(map[string]any)
	if _, hasTotal := root["total"]; hasTotal {
		t.Errorf("%s's Inbox at a cut carries a total", reader.login)
	}
	counts, _ := root["counts"].(map[string]any)
	if len(counts) != 0 {
		t.Errorf("%s's Inbox at a cut carries counts: %v", reader.login, counts)
	}
	items, _ := root["items"].([]any)
	for index, item := range items {
		entry, _ := item.(map[string]any)
		_, hasThread := entry["thread"]
		if entry["kind"] != "ask" || hasThread {
			t.Errorf("%s's Inbox at a cut has a non-ask entry or thread at items[%d]: %v", reader.login, index, entry)
		}
	}
}

// requireReservedSpecOpenQuestions: the v1 decisions read's open questions (specOpenQuestions)
// name the document each question resolves against for the request's reader, as refs.ScopeOf
// answers it. The inventory's issue keeps its spec open to every reader, so there the answer is
// the same whichever reader the read binds; here the spec of a new issue is reserved for alice,
// so her open question names the spec and bob's names null, with and without trees, and a read
// that bound any reader but the caller would answer the two alike. The issue is written after
// every other subtest has read, so no read of the inventory holds it.
func requireReservedSpecOpenQuestions(t *testing.T, rig *liveSocketRig) {
	t.Helper()
	ctx := context.Background()
	key := createProjectIssue(t, rig.handler, scopedReadProject, "Open questions of a spec its author keeps",
		"# Spec\n\nThe kept question.\n\n"+questionBlockText("kq1", "Keep this question to its author?"))
	var spec, specKey string
	if err := rig.database.Pool.QueryRow(ctx, `select id::text, ref_key from artifacts where issue_key = $1 and is_primary`,
		key).Scan(&spec, &specKey); err != nil {
		t.Fatalf("read the spec of %s: %v", key, err)
	}
	ask := scopedBlockAsk(t, rig.handler, spec, "kq1")
	awaitSettled(t, rig.database, spec)
	author, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	setScopedDocumentVisibility(t, rig.database, specKey, author)
	// The readers must resolve the question apart, or the reads below could not tell a read that
	// binds the caller from one that binds anyone else.
	want := map[string]string{scopedReaders[0].login: spec, scopedReaders[1].login: ""}
	for _, reader := range scopedReaders {
		scope, err := refs.ScopeOf(ctx, rig.database.Pool, reader.actor, graphstore.KindAsk, ask)
		if err != nil {
			t.Fatalf("read the scope of the open question %s as %s: %v", ask, reader.login, err)
		}
		if scope.Document != want[reader.login] {
			t.Fatalf("refs.ScopeOf answers %s the document %q for the open question %s; want %q", reader.login,
				scope.Document, ask, want[reader.login])
		}
	}
	target := "/api/v1/issues/" + key + "/decisions"
	for _, trees := range []bool{false, true} {
		for _, reader := range scopedReaders {
			response := scopedGet(t, rig.handler, target, reader.login, trees, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("%s reads %s (trees: %t): status=%d body=%s, want 200", reader.login, target, trees,
					response.Code, response.Body.String())
			}
			var answer struct {
				OpenQuestions []map[string]json.RawMessage `json:"open_questions"`
			}
			if err := json.Unmarshal(scopedBody(t, response), &answer); err != nil {
				t.Fatalf("%s reads %s (trees: %t): decode the answer: %v", reader.login, target, trees, err)
			}
			index := slices.IndexFunc(answer.OpenQuestions, func(row map[string]json.RawMessage) bool {
				var id string
				return json.Unmarshal(row["id"], &id) == nil && id == ask
			})
			if index < 0 {
				t.Errorf("%s's open questions of %s (trees: %t) hold no ask %s: %d rows", reader.login, key, trees, ask,
					len(answer.OpenQuestions))
				continue
			}
			raw, present := answer.OpenQuestions[index]["question_document"]
			var named *string
			if present {
				if err := json.Unmarshal(raw, &named); err != nil {
					t.Fatalf("%s's open question %s (trees: %t): decode question_document %s: %v", reader.login, ask, trees, raw, err)
				}
			}
			switch wanted := want[reader.login]; {
			case !present:
				t.Errorf("%s's open question %s (trees: %t) carries no question_document; want %s", reader.login, ask, trees,
					scopedWanted(wanted))
			case wanted == "" && named != nil:
				t.Errorf("%s's open question %s (trees: %t) names question_document %s; want null: %s may see no document of it",
					reader.login, ask, trees, *named, reader.login)
			case wanted != "" && (named == nil || *named != wanted):
				t.Errorf("%s's open question %s (trees: %t) names question_document %s; want %s", reader.login, ask, trees,
					raw, scopedWanted(wanted))
			}
		}
	}
}

// scopedReadVariant is the subtest name of a read with or without the trees header.
func scopedReadVariant(read scopedRead, trees bool) string {
	if trees {
		return read.name() + " trees"
	}
	return read.name()
}

// requireScopedReadKinds fails a read of the inventory that expects a text of a kind it does not
// name, which would leave that text's subtest unrun, and a read that names a kind none of the texts
// it expects is of, whose subtest would then pass on finding nothing: each kind subtest proves at
// least one expected text present before it judges any.
func requireScopedReadKinds(t *testing.T, f *scopedReadFixture, reads []scopedRead) {
	t.Helper()
	for _, read := range reads {
		for _, name := range read.expect {
			kind, ok := f.kinds[name]
			if !ok {
				t.Errorf("%s expects %s, which the seed does not write", read.name(), name)
				continue
			}
			if !slices.Contains(read.kinds, kind) {
				t.Errorf("%s expects %s, a %s, but names the kinds %v", read.name(), name, kind, read.kinds)
			}
		}
		for _, kind := range read.kinds {
			if !slices.ContainsFunc(read.expect, func(name string) bool { return f.kinds[name] == kind }) {
				t.Errorf("%s names the kind %s but expects no %s among %v, so its %s subtest would judge no text it proved present",
					read.name(), kind, kind, read.expect, kind)
			}
		}
	}
}

// scopedReadHoldsReserved reports whether a read is for a text on a reserved document, so that its
// readers' answers differ.
func scopedReadHoldsReserved(read scopedRead) bool {
	return slices.ContainsFunc(read.expect, func(name string) bool { return slices.Contains(scopedReadReserved, name) })
}

// scopedGet reads target as login, with `Dispatch-Trees: 1` where trees, and with header's values.
func scopedGet(t *testing.T, handler http.Handler, target, login string, trees bool, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, login)
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// scopedBody is the answer's body, decompressed where the server sent it gzipped.
func scopedBody(t *testing.T, response *httptest.ResponseRecorder) []byte {
	t.Helper()
	if response.Header().Get("Content-Encoding") != "gzip" {
		return response.Body.Bytes()
	}
	return gunzip(t, response.Body.Bytes())
}

// scopedExpectations answers what refs.ScopeOf answers each reader for each text, read once per
// visibility state: generation moves with every change of a document's visibility.
type scopedExpectations struct {
	database   *store.Store
	f          *scopedReadFixture
	generation int
	cache      map[string]string
}

// scope is refs.ScopeOf for who of the text kind and id names, now or at the seed's cut where
// atCut.
func (s *scopedExpectations) scope(t *testing.T, who model.Actor, kind, id string, atCut bool) string {
	t.Helper()
	key := fmt.Sprintf("%d %s %s %s %t", s.generation, who.ID, kind, id, atCut)
	if scope, ok := s.cache[key]; ok {
		return scope
	}
	ctx := context.Background()
	if atCut {
		ctx = asof.WithCut(ctx, s.f.cut)
	}
	scope, err := refs.ScopeOf(ctx, s.database.Pool, who, kind, id)
	if err != nil {
		t.Fatalf("read the scope of %s %s as %s (at the cut: %t): %v", kind, id, who.ID, atCut, err)
	}
	s.cache[key] = scope.Document
	return scope.Document
}

// require proves reader's answer to read holds every text of kind read expects (but for another
// reader's answer to a read of the author's own rows), and then that each text of kind it holds
// names its document for reader.
func (s *scopedExpectations) require(t *testing.T, read scopedRead, reader scopedReader, kind string, answer any) {
	t.Helper()
	found := scopedTextsOf(answer, read)
	if !read.authorOnly || reader.login == scopedReaders[0].login {
		for _, name := range read.expect {
			if s.f.kinds[name] != kind {
				continue
			}
			id := s.f.id(name)
			if !slices.ContainsFunc(found, func(text scopedText) bool { return text.kind == kind && text.id == id }) {
				t.Errorf("%s's answer holds no %s %s (%s); it holds %s", reader.login, kind, id, name, describeScopedTexts(s.f, found))
			}
		}
	}
	for _, text := range found {
		if text.kind == kind {
			s.requireNamed(t, read, reader, text)
		}
	}
}

// requireNamed fails unless text carries question_document as ScopeOf answers reader: the
// document's id, or null where reader may see no document of it.
func (s *scopedExpectations) requireNamed(t *testing.T, read scopedRead, reader scopedReader, text scopedText) {
	t.Helper()
	want := s.scope(t, reader.actor, text.kind, text.id, read.asOf)
	wanted := scopedWanted(want)
	raw, present := text.object[text.field]
	switch {
	case !present:
		t.Errorf("%s's %s %s at %s carries no %s; want %s", reader.login, text.kind, text.id, text.at, text.field, wanted)
	case want == "" && raw != nil:
		t.Errorf("%s's %s %s at %s names %s %v; want null: %s may see no document of it", reader.login, text.kind, text.id,
			text.at, text.field, raw, reader.login)
	case want != "" && raw != want:
		t.Errorf("%s's %s %s at %s names %s %v; want %s", reader.login, text.kind, text.id, text.at, text.field, raw, wanted)
	}
}

// describeScopedTexts lists texts by kind, id and the seed's name for the text where the seed
// wrote it, for a failure that names what an answer held.
func describeScopedTexts(f *scopedReadFixture, texts []scopedText) string {
	if len(texts) == 0 {
		return "no comment, ask or message"
	}
	names := make(map[string]string, len(f.ids))
	for name, id := range f.ids {
		names[id] = name
	}
	described := make([]string, 0, len(texts))
	for _, text := range texts {
		described = append(described, text.kind+" "+text.id+" ("+cmp.Or(names[text.id], "not the seed's")+")")
	}
	return strings.Join(described, ", ")
}

// requireAnswer reads read as reader with header and judges every text of the answer for reader,
// failing unless the read answers 200; it answers the response.
func (s *scopedExpectations) requireAnswer(t *testing.T, rig *liveSocketRig, read scopedRead, reader scopedReader, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	response := scopedGet(t, rig.handler, read.target(s.f), reader.login, false, header)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s: status=%d body=%s, want 200", reader.login, read.target(s.f), response.Code, response.Body.String())
	}
	s.requireAll(t, read, reader, scopedBody(t, response))
	return response
}

// requireAll judges every text of body for reader, the expected ones proven present.
func (s *scopedExpectations) requireAll(t *testing.T, read scopedRead, reader scopedReader, body []byte) {
	t.Helper()
	answer := decodeScopedAnswer(t, reader.login+" reads "+read.target(s.f), body)
	for _, kind := range read.kinds {
		s.require(t, read, reader, kind, answer)
	}
}

// requireOwnAnswers: with nothing kept, first reads and reads again, then second reads, and
// second reads with first's validator; each answer is its reader's own. A 304 to the borrowed
// validator is a failure where the two readers' answers differ, since second would keep first's.
func (s *scopedExpectations) requireOwnAnswers(t *testing.T, rig *liveSocketRig, read scopedRead, first, second scopedReader, gzipped bool) {
	t.Helper()
	header := http.Header{}
	if gzipped {
		header.Set("Accept-Encoding", "gzip")
	}
	rig.served.listAnswers, rig.served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	warmed := s.requireAnswer(t, rig, read, first, header)
	s.requireAnswer(t, rig, read, first, header)
	s.requireAnswer(t, rig, read, second, header)
	borrowed := header.Clone()
	borrowed.Set("If-None-Match", warmed.Header().Get("ETag"))
	response := scopedGet(t, rig.handler, read.target(s.f), second.login, false, borrowed)
	switch {
	case response.Code == http.StatusNotModified && scopedReadHoldsReserved(read):
		t.Errorf("%s's read with %s's validator %s was answered 304, which keeps %s's answer: the two answers name the "+
			"reserved documents differently", second.login, first.login, warmed.Header().Get("ETag"), first.login)
	case response.Code == http.StatusNotModified:
	case response.Code != http.StatusOK:
		t.Fatalf("%s reads %s with %s's validator: status=%d body=%s", second.login, read.target(s.f), first.login,
			response.Code, response.Body.String())
	default:
		s.requireAll(t, read, second, scopedBody(t, response))
	}
}

// setScopedReserved writes the visibility of every node the seed reserves (setScopedReservedNodes):
// reserved for alice, or visible to everyone who reads the project; every expectation is read
// again after it.
func (s *scopedExpectations) setScopedReserved(t *testing.T, reserved bool) {
	t.Helper()
	visibility := graphstore.VisibilityProject
	if reserved {
		var err error
		if visibility, err = graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(privateNodeAuthor())); err != nil {
			t.Fatalf("the visibility of a node reserved for alice: %v", err)
		}
	}
	setScopedReservedNodes(t, s.database, s.f, visibility)
	s.generation++
}

// requireTransitions: bob reads while the reserved nodes are reserved (A), then with that
// validator once they are open (B), then with the validator of B once they are reserved again (A).
// Each 200 names what bob may see in the state it is read in, and the last read may not be a 304:
// B's answer names documents bob may no longer see. alice reads her own throughout. The nodes end
// reserved, as the seed left them.
func (s *scopedExpectations) requireTransitions(t *testing.T, rig *liveSocketRig, read scopedRead) {
	t.Helper()
	alice, bob := scopedReaders[0], scopedReaders[1]
	rig.served.listAnswers, rig.served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	defer s.setScopedReserved(t, true)
	reservedAnswer := s.requireAnswer(t, rig, read, bob, nil)
	s.requireAnswer(t, rig, read, alice, nil)

	s.setScopedReserved(t, false)
	opened := scopedGet(t, rig.handler, read.target(s.f), bob.login, false,
		http.Header{"If-None-Match": {reservedAnswer.Header().Get("ETag")}})
	if opened.Code != http.StatusOK {
		t.Fatalf("bob's read with the validator of before the documents opened: status=%d body=%s, want 200 naming them",
			opened.Code, opened.Body.String())
	}
	s.requireAll(t, read, bob, scopedBody(t, opened))
	s.requireAnswer(t, rig, read, alice, nil)

	s.setScopedReserved(t, true)
	closed := scopedGet(t, rig.handler, read.target(s.f), bob.login, false,
		http.Header{"If-None-Match": {opened.Header().Get("ETag")}})
	if closed.Code == http.StatusNotModified {
		t.Fatalf("bob's read with the validator of an answer naming documents he may no longer see was answered 304, which keeps that answer")
	}
	if closed.Code != http.StatusOK {
		t.Fatalf("bob's read once the documents are reserved again: status=%d body=%s", closed.Code, closed.Body.String())
	}
	s.requireAll(t, read, bob, scopedBody(t, closed))
	s.requireAnswer(t, rig, read, bob, nil)
	s.requireAnswer(t, rig, read, alice, nil)
}

// requireChangeInsideARead: with the documents reserved (A), bob reads once and keeps the answer's
// validator; then a read of bob's runs its validator and is held before the next statement, its
// rows (scopedReadGate); the documents open (B) while it is held; the gate opens and the read
// answers. That answer must name an opened document, which proves its rows were read after the
// change its validator was read before. Then the documents close again (A): no answer to bob,
// read plain or from what the server kept, and no 304 to the held read's validator or to the first
// read's, may name a document bob may no longer see.
func (s *scopedExpectations) requireChangeInsideARead(t *testing.T, handler http.Handler, served *server, read scopedRead) {
	t.Helper()
	alice, bob := scopedReaders[0], scopedReaders[1]
	target := read.target(s.f)
	reserved := []string{s.f.private, s.f.reservedSpec}
	namesReserved := func(body []byte, what string) []string {
		t.Helper()
		var named []string
		for _, document := range scopedNamedDocuments(t, read, decodeScopedAnswer(t, what, body)) {
			if slices.Contains(reserved, document) {
				named = append(named, document)
			}
		}
		return named
	}
	defer s.setScopedReserved(t, true)
	served.listAnswers, served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	first := scopedGet(t, handler, target, bob.login, false, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("bob's read while the documents are reserved: status=%d body=%s", first.Code, first.Body.String())
	}
	firstBody := scopedBody(t, first)
	s.requireAll(t, read, bob, firstBody)

	served.listAnswers, served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	gate := newScopedReadGate()
	defer gate.open()
	request := newDispatchRequest(t, http.MethodGet, target, nil, bob.login)
	request = request.WithContext(context.WithValue(request.Context(), scopedGatedRead{}, gate))
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		responses <- response
	}()
	select {
	case <-gate.reached:
	case early := <-responses:
		t.Fatalf("the gated read answered %d before it sent a statement after its validator: %s", early.Code, early.Body.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the gated read never sent a statement after its validator (%s)", gate.validator())
	}
	s.setScopedReserved(t, false)
	gate.open()
	raced := awaitResponse(t, responses)
	if raced.Code != http.StatusOK {
		t.Fatalf("bob's read across the change: status=%d body=%s", raced.Code, raced.Body.String())
	}
	racedBody := scopedBody(t, raced)
	if named := namesReserved(racedBody, "bob's read across the change"); len(named) == 0 {
		t.Fatalf("bob's read whose rows were held past the opening of %v names neither: the gate held no read of its rows "+
			"(its validator: %s)", reserved, gate.validator())
	}
	s.requireAll(t, read, bob, racedBody)

	s.setScopedReserved(t, true)
	for _, pass := range []string{"read plain", "read again, from what the server kept"} {
		response := scopedGet(t, handler, target, bob.login, false, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("bob's read once the documents are reserved again (%s): status=%d body=%s", pass, response.Code, response.Body.String())
		}
		body := scopedBody(t, response)
		if named := namesReserved(body, pass); len(named) != 0 {
			t.Errorf("bob's read once the documents are reserved again (%s) names %v, which he may no longer see", pass, named)
		}
		s.requireAll(t, read, bob, body)
	}
	for _, validator := range []struct {
		name, etag string
		body       []byte
	}{
		{"the held read's", raced.Header().Get("ETag"), racedBody},
		{"the first read's, from before the documents opened", first.Header().Get("ETag"), firstBody},
	} {
		response := scopedGet(t, handler, target, bob.login, false, http.Header{"If-None-Match": {validator.etag}})
		switch {
		case response.Code == http.StatusNotModified:
			if named := namesReserved(validator.body, validator.name); len(named) != 0 {
				t.Errorf("bob's read with %s validator was answered 304, which keeps an answer naming %v, which he may no "+
					"longer see", validator.name, named)
			}
		case response.Code != http.StatusOK:
			t.Fatalf("bob's read with %s validator: status=%d body=%s", validator.name, response.Code, response.Body.String())
		default:
			body := scopedBody(t, response)
			if named := namesReserved(body, validator.name); len(named) != 0 {
				t.Errorf("bob's read with %s validator names %v, which he may no longer see", validator.name, named)
			}
			s.requireAll(t, read, bob, body)
		}
	}
	author := scopedGet(t, handler, target, alice.login, false, nil)
	if author.Code != http.StatusOK {
		t.Fatalf("alice's read: status=%d body=%s", author.Code, author.Body.String())
	}
	s.requireAll(t, read, alice, scopedBody(t, author))
}

// scopedGatedRead marks a read's context with the gate it passes (scopedReadGate).
type scopedGatedRead struct{}

// scopedReadGate holds a marked read before its second statement - the first it sends once its
// validator has answered, since each read the gated test makes reads its validator in one statement
// first (readCommentListBasis, issueEventBasis) - until open. reached closes when the read
// arrives at the gate.
type scopedReadGate struct {
	mu       sync.Mutex
	sent     int
	first    string
	reached  chan struct{}
	release  chan struct{}
	released sync.Once
}

func newScopedReadGate() *scopedReadGate {
	return &scopedReadGate{reached: make(chan struct{}), release: make(chan struct{})}
}

// open lets a held read on, and every later one; it may be called more than once.
func (g *scopedReadGate) open() { g.released.Do(func() { close(g.release) }) }

// validator is the statement the read sent first, for a failure that says what the gate saw.
func (g *scopedReadGate) validator() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(strings.Fields(g.first), " ")
}

// pass counts one statement the read sends, and holds the second until the gate opens.
func (g *scopedReadGate) pass(sql string) {
	g.mu.Lock()
	g.sent++
	sent := g.sent
	if sent == 1 {
		g.first = sql
	}
	g.mu.Unlock()
	if sent == 2 {
		close(g.reached)
		<-g.release
	}
}

// scopedReadGateTracer passes each statement a gated read sends, one sent alone or the first of a
// batch, through that read's gate. Every other statement passes untouched.
type scopedReadGateTracer struct{}

func (scopedReadGateTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if gate, ok := ctx.Value(scopedGatedRead{}).(*scopedReadGate); ok {
		gate.pass(data.SQL)
	}
	return ctx
}

func (scopedReadGateTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (scopedReadGateTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if gate, ok := ctx.Value(scopedGatedRead{}).(*scopedReadGate); ok && data.Batch != nil && len(data.Batch.QueuedQueries) > 0 {
		gate.pass(data.Batch.QueuedQueries[0].SQL)
	}
	return ctx
}

func (scopedReadGateTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (scopedReadGateTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// scopedNamedDocuments is every document a text of answer names.
func scopedNamedDocuments(t *testing.T, read scopedRead, answer any) []string {
	t.Helper()
	var named []string
	for _, text := range scopedTextsOf(answer, read) {
		if document, ok := text.object[text.field].(string); ok {
			named = append(named, document)
		}
	}
	return named
}

// requireLiveFrameNamesNoDocument opens the live feed as alice, writes a comment on the second
// document, and proves the frame the feed sends of it is that comment's comment.created event and
// that no member anywhere in the frame is question_document or ask_question_document: one frame
// goes to every subscriber.
func requireLiveFrameNamesNoDocument(t *testing.T, rig *liveSocketRig, f *scopedReadFixture) {
	t.Helper()
	client := rig.dialBuild(t, "dev", asUser("alice"))
	head := eventHead(t, rig.database)
	subscribeEvents(t, client, "events", &head)
	created := createThreadComment(t, rig.handler, f.issue, map[string]any{
		"body":   "A live remark on #n1.",
		"anchor": map[string]any{"artifact": f.notesSlug, "quote": "The notes passage."},
	}, "alice")
	frame, event := eventOfType(t, client, "events", "comment.created")
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("decode the frame's comment.created payload %s: %v", event.Payload, err)
	}
	if payload.ID != created.ID {
		t.Fatalf("the live frame is of comment %q, want the new comment %s", payload.ID, created.ID)
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the live frame: %v", err)
	}
	if paths := scopedFieldPaths(decodeScopedAnswer(t, "the live frame", encoded), "frame"); len(paths) != 0 {
		t.Errorf("the live frame of comment %s names a document at %v: %s", created.ID, paths, encoded)
	}
}

// scopedFieldPaths is every path in value at which a member is named question_document or
// ask_question_document.
func scopedFieldPaths(value any, path string) []string {
	var found []string
	switch typed := value.(type) {
	case map[string]any:
		for name, member := range typed {
			if name == scopedReadField || name == scopedReadAskField {
				found = append(found, path+"."+name)
			}
			found = append(found, scopedFieldPaths(member, path+"."+name)...)
		}
	case []any:
		for index, element := range typed {
			found = append(found, scopedFieldPaths(element, fmt.Sprintf("%s[%d]", path, index))...)
		}
	}
	return found
}
