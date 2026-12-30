//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type idPrefixFixture struct {
	handler  http.Handler
	database *store.Store
	issue    string
	spec     string
}

func newIDPrefixFixture(t *testing.T) idPrefixFixture {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PRE", "Short ids", "# Spec\n\nA passage.")
	fixture := idPrefixFixture{handler: handler, database: database, issue: issue.Key, spec: issue.PrimaryArtifactID}

	for nth, id := range []string{apitest.ChosenID("a0000001", 1), apitest.ChosenID("a0000002", 1), apitest.ChosenID("a0000002", 2)} {
		apitest.SeedAsk(t, database, issue.Key, id, fmt.Sprintf("Which way %d?", nth))
	}
	for nth, id := range []string{apitest.ChosenID("c0000001", 1), apitest.ChosenID("c0000002", 1), apitest.ChosenID("c0000002", 2)} {
		apitest.SeedExec(t, database, "a comment", `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, issue.Key, apitest.IdPrefixAuthor, fmt.Sprintf("A remark %d.", nth))
	}
	for nth, id := range []string{apitest.ChosenID("d0000001", 1), apitest.ChosenID("d0000002", 1), apitest.ChosenID("d0000002", 2)} {
		apitest.SeedExec(t, database, "a message", `
			insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, id, issue.Key, apitest.IdPrefixAuthor, fmt.Sprintf("A note %d.", nth))
	}
	for nth, id := range []string{apitest.ChosenID("f0000001", 1), apitest.ChosenID("f0000002", 1), apitest.ChosenID("f0000002", 2)} {
		slug := fmt.Sprintf("notes-%d-md", nth)
		apitest.SeedExec(t, database, "a document", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, 'PRE', $3, $4, 'doc', $5::jsonb)
		`, id, issue.Key, slug, fmt.Sprintf("notes-%d.md", nth), apitest.IdPrefixAuthor)
		apitest.SeedExec(t, database, "a document version", `
			insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)
		`, id, fmt.Sprintf("# Notes %d\n\nA document.", nth))
	}
	return fixture
}

type idPrefixRoute struct {
	kind         string
	path         func(id string) string
	wholeID      func(t *testing.T, response *httptest.ResponseRecorder) string
	shortStatus  int
	shortCode    string
	notFoundCode string
}

func idPrefixRoutes() []idPrefixRoute {
	return []idPrefixRoute{
		{
			kind: "ask",
			path: func(id string) string { return "/api/v1/asks/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return apitest.DecodeBody[struct {
					Ask struct {
						ID string `json:"id"`
					} `json:"ask"`
				}](t, response).Ask.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "ASK_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "comment",
			path: func(id string) string { return "/api/v1/comments/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return apitest.DecodeBody[struct {
					Comment struct {
						ID string `json:"id"`
					} `json:"comment"`
				}](t, response).Comment.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "COMMENT_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "message",
			path: func(id string) string { return "/api/v1/messages/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return apitest.DecodeBody[api.MessageReadForTest](t, response).Message.ID
			},
			shortStatus:  http.StatusBadRequest,
			shortCode:    "MESSAGE_ID_INPUT",
			notFoundCode: "NOT_FOUND",
		},
		{
			kind: "artifact",
			path: func(id string) string { return "/api/v1/artifacts/" + id },
			wholeID: func(t *testing.T, response *httptest.ResponseRecorder) string {
				return apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID
			},
			shortStatus:  http.StatusNotFound,
			shortCode:    "ARTIFACT_NOT_FOUND",
			notFoundCode: "ARTIFACT_NOT_FOUND",
		},
	}
}

var idPrefixKindPrefixes = map[string]struct{ one, two, none string }{
	"ask":      {one: "a0000001", two: "a0000002", none: "a0000009"},
	"comment":  {one: "c0000001", two: "c0000002", none: "c0000009"},
	"message":  {one: "d0000001", two: "d0000002", none: "d0000009"},
	"artifact": {one: "f0000001", two: "f0000002", none: "f0000009"},
}

// TestAnIDPrefixNamesOneItemOnEveryOwnerFreeRoute: for an ask, a comment, a message and a
// document, the route that takes that kind's id in its path reads the item an eight-character
// prefix names, refuses one two items carry with 409 ID_AMBIGUOUS listing both, and splits the
// rest three ways: a seven-character value is no id written short, so it reaches the handler as
// written and gets today's answer; an eight-character prefix nothing carries gets the route's
// own 404; and a whole uuid nothing carries gets that same 404, which is the control proving
// the prefix is answered as an unknown whole id is and not by a 404 this test merely asserts.
func TestAnIDPrefixNamesOneItemOnEveryOwnerFreeRoute(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	for _, route := range idPrefixRoutes() {
		prefixes := idPrefixKindPrefixes[route.kind]
		t.Run(route.kind, func(t *testing.T) {
			read := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, route.path(prefixes.one), nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read by the prefix %s: status=%d body=%s, want 200", prefixes.one, read.Code, read.Body.String())
			}
			if whole := route.wholeID(t, read); whole != apitest.ChosenID(prefixes.one, 1) {
				t.Fatalf("the answer carries id %q, want the whole id %q", whole, apitest.ChosenID(prefixes.one, 1))
			}

			shared := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, route.path(prefixes.two), nil, "alice")
			if shared.Code != http.StatusConflict {
				t.Fatalf("read by the prefix %s: status=%d body=%s, want 409", prefixes.two, shared.Code, shared.Body.String())
			}
			ambiguous := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, shared)
			if ambiguous.Code != contracts.IDAmbiguous {
				t.Fatalf("refusal = %+v, want %s", ambiguous, contracts.IDAmbiguous)
			}
			if !strings.Contains(ambiguous.Error, prefixes.two) {
				t.Fatalf("the refusal %q does not name the prefix %s", ambiguous.Error, prefixes.two)
			}
			if len(ambiguous.Candidates) != 2 {
				t.Fatalf("candidates = %+v, want the two items %s names", ambiguous.Candidates, prefixes.two)
			}
			for nth, candidate := range ambiguous.Candidates {
				want := apitest.ChosenID(prefixes.two, nth+1)
				if candidate.Kind != route.kind || candidate.ID != want {
					t.Fatalf("candidate %d = %+v, want kind %s id %s", nth, candidate, route.kind, want)
				}
				wantRef := "dispatch://" + fixture.issue + "/" + route.kind + "/" + want
				if route.kind == "artifact" {
					wantRef = fmt.Sprintf("dispatch://%s/artifact/notes-%d-md", fixture.issue, nth+1)
				}
				if candidate.Ref != wantRef {
					t.Fatalf("candidate %d = %+v, want the reference %s", nth, candidate, wantRef)
				}
				if candidate.IssueKey != fixture.issue || candidate.Document != "" {
					t.Fatalf("candidate %d = %+v, want the issue %s as its owner", nth, candidate, fixture.issue)
				}
				if candidate.FirstLine == "" {
					t.Fatalf("candidate %d = %+v, want the line that tells it from the other", nth, candidate)
				}
			}

			unknown := apitest.ChosenID(prefixes.none, 7)
			for _, unresolved := range []struct {
				name, value string
				status      int
				code        string
			}{
				{"a seven-character value", prefixes.one[:7], route.shortStatus, route.shortCode},
				{"a prefix nothing carries", prefixes.none, http.StatusNotFound, route.notFoundCode},
				{"a whole uuid nothing carries", unknown, http.StatusNotFound, route.notFoundCode},
			} {
				answer := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, route.path(unresolved.value), nil, "alice")
				if answer.Code != unresolved.status {
					t.Fatalf("%s (%s): status=%d body=%s, want %d",
						unresolved.name, unresolved.value, answer.Code, answer.Body.String(), unresolved.status)
				}
				if code := apitest.DecodeBody[apitest.RefusedAnswer](t, answer).Code; code != unresolved.code {
					t.Fatalf("%s (%s): code=%q, want %q", unresolved.name, unresolved.value, code, unresolved.code)
				}
			}
		})
	}
}

// TestAnAmbiguousPrefixCutsNoCandidateReferenceInHalf: a candidate's first line is cut at 160 runes
// where no reference crosses the cut (refs.FirstLine), so a key the bound falls inside is left out
// whole rather than listed as `CORE-12`, which a reader would follow to another issue. It holds for
// each kind of first line a candidate carries: a comment's body, a document's name and a block's
// text.
func TestAnAmbiguousPrefixCutsNoCandidateReferenceInHalf(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	lead := strings.Repeat("x", 151) + " "
	for nth := 1; nth <= 2; nth++ {
		long := fmt.Sprintf("%sCORE-123%d decides it.", lead, nth)
		apitest.SeedExec(t, fixture.database, "a comment with a long first line", `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, apitest.ChosenID("c0000003", nth), fixture.issue, apitest.IdPrefixAuthor, long)
		apitest.SeedExec(t, fixture.database, "a document with a long name", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, 'PRE', $3, $4, 'doc', $5::jsonb)
		`, apitest.ChosenID("f0000003", nth), fixture.issue, fmt.Sprintf("long-%d-md", nth), long, apitest.IdPrefixAuthor)
		apitest.SeedExec(t, fixture.database, "a version of the document with a long name", `
			insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, '# Long')
		`, apitest.ChosenID("f0000003", nth))
		apitest.SeedExec(t, fixture.database, "an indexed block with a long text", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, apitest.ChosenID("f0000001", 1), fmt.Sprintf("cd34ab12e%d", nth), long)
	}
	want := strings.Repeat("x", 151) + "…"
	for _, route := range []struct{ kind, path string }{
		{"comment", "/api/v1/comments/c0000003"},
		{"artifact", "/api/v1/artifacts/f0000003"},
		{"block", "/api/v1/artifacts/f0000001/blocks/cd34ab12"},
	} {
		shared := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, route.path, nil, "alice")
		if shared.Code != http.StatusConflict {
			t.Fatalf("read %s: status=%d body=%s, want 409", route.path, shared.Code, shared.Body.String())
		}
		candidates := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, shared).Candidates
		if len(candidates) != 2 {
			t.Fatalf("candidates of %s = %+v, want the two the prefix names", route.path, candidates)
		}
		for nth, candidate := range candidates {
			if candidate.Kind != route.kind || candidate.FirstLine != want {
				t.Fatalf("%s candidate %d = %+v, want the first line %q: the key the cut falls inside left out whole",
					route.kind, nth, candidate, want)
			}
		}
	}
}

func requireFirstLineTree(t *testing.T, candidate refs.Candidate) {
	t.Helper()
	if candidate.FirstLine == "" || candidate.FirstLineTree == nil {
		t.Fatalf("candidate %+v, want a first line with its tree", candidate)
	}
	want := apitest.SameShape(t, pmdoc.DisplayJSON(candidate.FirstLine, pmdoc.DisplayLatest))
	if got := apitest.SameShape(t, json.RawMessage(candidate.FirstLineTree)); !bytes.Equal(got, want) {
		t.Errorf("%s candidate %s: first_line_tree is\n\t%s\nwant the tree of %q\n\t%s", candidate.Kind, candidate.ID, got, candidate.FirstLine, want)
	}
}

// TestAnAmbiguousPrefixListsEachFirstLineTreeOnlyUnderTheHeader: the dashboard draws a
// candidate's first line through the renderer, so a caller that sends `Dispatch-Trees: 1` is
// given its tree beside it - the tree pmdoc.DisplayJSON makes of exactly that line - for an
// ask's question, a comment's body, a message's body and a block's text, and a caller that sends
// none is given no tree. A document's first line is its file's name, drawn as the characters it
// is, and carries no tree under the header either.
func TestAnAmbiguousPrefixListsEachFirstLineTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	for nth := 1; nth <= 2; nth++ {
		apitest.SeedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, apitest.ChosenID("f0000001", 1), fmt.Sprintf("cd34ab12e%d", nth), fmt.Sprintf("Ship the **block** %d.", nth))
	}
	for _, route := range []struct {
		kind, path string
		tree       bool
	}{
		{"ask", "/api/v1/asks/a0000002", true},
		{"comment", "/api/v1/comments/c0000002", true},
		{"message", "/api/v1/messages/d0000002", true},
		{"block", "/api/v1/artifacts/f0000001/blocks/cd34ab12", true},
		{"artifact", "/api/v1/artifacts/f0000002", false},
	} {
		t.Run(route.kind, func(t *testing.T) {
			for _, candidate := range testserver.AmbiguousCandidates(t, fixture.handler, route.path, false, false) {
				if candidate.FirstLine == "" || candidate.FirstLineTree != nil {
					t.Errorf("without the header, candidate %+v, want its first line and no tree", candidate)
				}
			}
			for _, candidate := range testserver.AmbiguousCandidates(t, fixture.handler, route.path, false, true) {
				if candidate.Kind != route.kind {
					t.Fatalf("candidate %+v, want a %s", candidate, route.kind)
				}
				if !route.tree {
					if candidate.FirstLine == "" || candidate.FirstLineTree != nil {
						t.Errorf("a document candidate under the header = %+v, want its name and no tree", candidate)
					}
					continue
				}
				requireFirstLineTree(t, candidate)
			}
		})
	}
}

// TestAnAskIsAnsweredByAnIDPrefix: a write route resolves its prefix and writes the item it
// named, so the ask the prefix shortens is the ask that ends up answered.
func TestAnAskIsAnsweredByAnIDPrefix(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	answered := apitest.DispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/asks/a0000001/answer",
		map[string]any{"text": "This way."}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer by prefix: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	read := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/asks/"+apitest.ChosenID("a0000001", 1), nil, "alice")
	ask := apitest.DecodeBody[struct {
		Ask struct {
			ID     string `json:"id"`
			State  string `json:"state"`
			Answer *struct {
				Text string `json:"text"`
			} `json:"answer"`
		} `json:"ask"`
	}](t, read)
	if ask.Ask.State != "answered" || ask.Ask.Answer == nil || ask.Ask.Answer.Text != "This way." {
		t.Fatalf("the ask the prefix named = %+v, want it answered \"This way.\"", ask.Ask)
	}
}

// TestABlockIDPrefixIsMatchedWithinTheDocumentItsRouteNames: the {block_id} of
// /api/v1/artifacts/{id}/blocks/{block_id} is resolved among the blocks of the document its
// {id} names, which is itself resolved from a prefix first — so a block prefix two of that
// document's blocks carry is 409 ID_AMBIGUOUS, the same prefix under another document names
// nothing, and a block id that is no id written short is matched exactly, as it always was.
func TestABlockIDPrefixIsMatchedWithinTheDocumentItsRouteNames(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	document := apitest.ChosenID("f0000001", 1)
	for _, block := range []struct{ document, id string }{
		{document, "ab12cd34ef"},
		{document, "ab12cd34ff"},
		{document, "b1"},
	} {
		apitest.SeedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, block.document, block.id, "The block "+block.id+".")
	}

	path := func(document, block string) string {
		return "/api/v1/artifacts/" + document + "/blocks/" + block
	}
	shared := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, path("f0000001", "ab12cd34"), nil, "alice")
	if shared.Code != http.StatusConflict {
		t.Fatalf("a block prefix two blocks carry: status=%d body=%s, want 409", shared.Code, shared.Body.String())
	}
	ambiguous := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, shared)
	if ambiguous.Code != contracts.IDAmbiguous || len(ambiguous.Candidates) != 2 {
		t.Fatalf("refusal = %+v, want %s naming both blocks", ambiguous, contracts.IDAmbiguous)
	}
	for nth, candidate := range ambiguous.Candidates {
		want := []string{"ab12cd34ef", "ab12cd34ff"}[nth]
		if candidate.Kind != "block" || candidate.ID != want || candidate.FirstLine != "The block "+want+"." {
			t.Fatalf("candidate %d = %+v, want the block %s of this document", nth, candidate, want)
		}
	}

	elsewhere := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, path(fixture.spec, "ab12cd34"), nil, "alice")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("a block prefix of another document: status=%d body=%s, want 404", elsewhere.Code, elsewhere.Body.String())
	}
	exact := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, path("f0000001", "b1"), nil, "alice")
	if exact.Code != http.StatusNotFound {
		t.Fatalf("a block id that is no short id: status=%d body=%s, want the 404 it always gave",
			exact.Code, exact.Body.String())
	}
}

// TestABlockPrefixUnderAUUIDSpellingTheRouteReadsIsResolvedToo: the {id} of
// /api/v1/artifacts/{id}/blocks/{block_id} is read with uuid.Parse (parseArtifactID), which
// reads `urn:uuid:<uuid>` as the document it names, so the document a block prefix is matched
// within is read the same way: that spelling answers exactly what the plain id answers - the 409
// of a prefix two of its blocks carry and the route's own 404 for the one block the live
// document does not hold - and never the 500 of a value Postgres refuses as a uuid.
func TestABlockPrefixUnderAUUIDSpellingTheRouteReadsIsResolvedToo(t *testing.T) {
	t.Parallel()
	fixture := newIDPrefixFixture(t)
	document := apitest.ChosenID("f0000001", 1)
	for _, blockID := range []string{"ab12cd34ef", "ab12cd34ff"} {
		apitest.SeedExec(t, fixture.database, "an indexed block", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $1::text || '#' || $2, 'paragraph', '', $3, 1, now())
		`, document, blockID, "The block "+blockID+".")
	}

	path := func(document, block string) string {
		return "/api/v1/artifacts/" + document + "/blocks/" + block
	}
	for _, prefix := range []string{"ab12cd34", "ab12cd34e"} {
		plain := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, path(document, prefix), nil, "alice")
		urn := apitest.DispatchRequest(t, fixture.handler, http.MethodGet, path("urn:uuid:"+document, prefix), nil, "alice")
		if urn.Code == http.StatusInternalServerError {
			t.Fatalf("the urn spelling with the block prefix %q: status=500 body=%s", prefix, urn.Body.String())
		}
		if urn.Code != plain.Code || urn.Body.String() != plain.Body.String() {
			t.Fatalf("the urn spelling with the block prefix %q = status=%d body=%s, want the plain id's status=%d body=%s",
				prefix, urn.Code, urn.Body.String(), plain.Code, plain.Body.String())
		}
	}
}

// TestAWriteRouteThatParsesNoIDActsOnTheResolvedItem: POST /api/v1/messages/{id}/deliveries
// sends the id it reads out of the path to its query as written and parses none of it
// (retryMessageDelivery), so the whole id the layer left there is the message whose delivery it
// retries. The message's id is drawn, and in the test's own database the first eight characters
// of it name that one message.
func TestAWriteRouteThatParsesNoIDActsOnTheResolvedItem(t *testing.T) {
	t.Parallel()
	handler, database, root, _, _ := testserver.DirectConversationFrom(t, "alice")
	prefix := root.ID[:8]
	retried := apitest.RetryDelivery(t, handler, prefix, "btw", "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("retry by the prefix %s: status=%d body=%s, want 201", prefix, retried.Code, retried.Body.String())
	}
	if attempt := apitest.DecodeBody[model.MessageDelivery](t, retried); attempt.MessageID != root.ID || attempt.Attempt != 2 {
		t.Fatalf("the retry by the prefix %s = %+v, want attempt 2 of message %s", prefix, attempt, root.ID)
	}
	if by := apitest.Requester(t, database, root.ID, 2); by == nil || by.Kind != "user" || by.ID != "alice" {
		t.Fatalf("attempt 2 of the message the prefix named records requester %+v, want alice", by)
	}
}

// TestAProjectScopedTokenResolvesAnotherProjectsAskByAPrefix: the project check runs behind the
// prefix layer, so it judges the item the prefix named, and a credential scoped to one project
// writes another project's ask as a credential that names no project does (INFRA-4799). It
// resolves one ask of another project by its whole id and another by its prefix, and each
// request reaches the handler, which answers 200 with the ask the path named, resolved.
func TestAProjectScopedTokenResolvesAnotherProjectsAskByAPrefix(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-scoped-to-one-project"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTH", "Other")

	body := map[string]any{"kind": "resolved", "reason": "Answered elsewhere."}
	for _, spelling := range []struct{ name, id, written string }{
		{"the whole id", apitest.ChosenID("b0000001", 1), apitest.ChosenID("b0000001", 1)},
		{"its prefix", apitest.ChosenID("b0000002", 1), "b0000002"},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			apitest.SeedAsk(t, rig.Database, other.Issue, spelling.id, "Which way?")
			resolved := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+spelling.written+"/resolve", token, body))
			if resolved.Code != http.StatusOK {
				t.Fatalf("resolve %s's ask by %s: status=%d body=%s, want 200", other.Key, spelling.name, resolved.Code, resolved.Body.String())
			}
			if ask := apitest.DecodeBody[model.Ask](t, resolved); ask.ID != spelling.id || ask.Resolution == nil {
				t.Fatalf("the answer is ask %s with resolution %+v, want %s resolved", ask.ID, ask.Resolution, spelling.id)
			}
		})
	}
}

// A short id names only the messages its caller may read. A direct message, a message on no issue,
// is among the items a prefix names only to a caller GET /api/v1/messages/{id} admits to its
// conversation, so the 409 of an ambiguous prefix lists to any other caller none of its direct
// messages: on GET /api/v1/messages/{id}, GET /api/v2/messages/{id} and GET
// /api/v1/references/questions alike, a prefix that names one direct message and one message of an
// issue names that issue's message alone for it, and reads it, and a prefix that only a direct message
// it may not read carries answers the 404 of a prefix nothing carries. A caller the conversation admits
// is given each direct message it reads with its first line and that line's tree. A direct message's
// whole id is still refused with the conversation's own code, carrying none of its text.
func TestAMessagePrefixNamesADirectMessageOnlyToACallerItsConversationAdmits(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Messages under one prefix", "A spec.")
	direct, roleDirect, onIssue, roleReply := apitest.ChosenID("e0000010", 1), apitest.ChosenID("e0000010", 2), apitest.ChosenID("e0000010", 3), apitest.ChosenID("f0000010", 1)
	apitest.SeedExec(t, database, "a direct message to s1", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the *dashboard*?', 'session:s1')
	`, direct, apitest.IdPrefixAuthor)
	apitest.SeedExec(t, database, "a direct message to a role", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Who reviews the *dashboard*?', 'role:reviewer')
	`, roleDirect, apitest.IdPrefixAuthor)
	apitest.SeedExec(t, database, "its delivery to s-reviewer", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1::uuid, 1, 'aside', 's-reviewer', 'sent')
	`, roleDirect)
	apitest.SeedExec(t, database, "a reply s-replier wrote in its conversation", `
		insert into messages (id, issue_key, author, body, in_reply_to, target)
		values ($1::uuid, null, '{"kind":"session","id":"s-replier"}'::jsonb, 'I review it.', $2::uuid, 'role:reviewer')
	`, roleReply, roleDirect)
	apitest.SeedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, onIssue, issue.Key, apitest.IdPrefixAuthor)
	alone := apitest.ChosenID("d0000010", 1)
	apitest.SeedExec(t, database, "a direct message to s1 that no other item shares a prefix with", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Is the *dashboard* done?', 'session:s1')
	`, alone, apitest.IdPrefixAuthor)

	routes := []string{"/api/v1/messages/e0000010", "/api/v2/messages/e0000010", "/api/v1/references/questions?kind=message&id=e0000010"}
	for _, caller := range []apitest.DirectReadCaller{
		apitest.BearerCaller("a person token without the person scope", testserver.PersonalTokenOwnedBy(t, database, "carol"), ""),
		apitest.BearerCaller("the shared token naming no session", "agent-token", ""),
		apitest.BearerCaller("a session in neither conversation", "agent-token", "s2"),
		apitest.BearerCaller("a session the message to the role reached that wrote no reply in it", "agent-token", "s-reviewer"),
	} {
		for _, route := range routes {
			response := apitest.ReadDirectAs(handler, caller, route, true)
			if body := response.Body.String(); response.Code == http.StatusConflict ||
				strings.Contains(body, direct) || strings.Contains(body, roleDirect) || strings.Contains(body, "dashboard") {
				t.Errorf("%s reading %s: status=%d body=%s, want an answer naming neither direct message", caller.Name, route, response.Code, body)
			}
		}
		read := apitest.ReadDirectAs(handler, caller, "/api/v1/messages/e0000010", false)
		if response := apitest.DecodeBody[api.MessageReadForTest](t, read); read.Code != http.StatusOK || response.Message.ID != onIssue {
			t.Errorf("%s reading /api/v1/messages/e0000010: status=%d body=%s, want 200 with the issue's message %s",
				caller.Name, read.Code, read.Body.String(), onIssue)
		}
		for _, route := range []string{"/api/v1/messages/d0000010", "/api/v2/messages/d0000010"} {
			response := apitest.ReadDirectAs(handler, caller, route, false)
			if body := response.Body.String(); response.Code != http.StatusNotFound || strings.Contains(body, alone) || strings.Contains(body, "dashboard") {
				t.Errorf("%s reading %s, a prefix only a direct message it may not read carries: status=%d body=%s, want the 404 of a prefix nothing carries",
					caller.Name, route, response.Code, body)
			}
		}
	}
	for _, route := range []string{"/api/v1/messages/d0000010", "/api/v2/messages/d0000010"} {
		response := apitest.ReadDirectAs(handler, apitest.BearerCaller("the session the direct message was sent to", "agent-token", "s1"), route, false)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), alone) {
			t.Errorf("s1 reading %s: status=%d body=%s, want 200 with %s", route, response.Code, response.Body.String(), alone)
		}
	}
	apitest.SeedPeople(t, database, "bob")
	personToken := apitest.BearerCaller("a person token holding the person scope", testserver.PersonalTokenOwnedBy(t, database, "bob", model.ScopePerson), "")
	for _, insider := range []struct {
		caller apitest.DirectReadCaller
		reads  []string
	}{
		{personToken, []string{direct, roleDirect, onIssue}},
		{apitest.BearerCaller("the session the direct message was sent to", "agent-token", "s1"), []string{direct, onIssue}},
		{apitest.BearerCaller("a session that replied to the message to the role", "agent-token", "s-replier"), []string{roleDirect, onIssue}},
		{apitest.PersonCaller("a person", "bob"), []string{direct, roleDirect, onIssue}},
	} {
		for _, route := range routes {
			response := apitest.ReadDirectAs(handler, insider.caller, route, true)
			answer := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, response)
			listed := make([]string, len(answer.Candidates))
			for index, candidate := range answer.Candidates {
				listed[index] = candidate.ID
				if candidate.FirstLine == "" {
					t.Errorf("%s reading %s: candidate %+v carries no first line", insider.caller.Name, route, candidate)
					continue
				}
				requireFirstLineTree(t, candidate)
			}
			if response.Code != http.StatusConflict || answer.Code != contracts.IDAmbiguous || !slices.Equal(listed, insider.reads) {
				t.Errorf("%s reading %s: status=%d body=%s, want 409 %s listing %v", insider.caller.Name, route,
					response.Code, response.Body.String(), contracts.IDAmbiguous, insider.reads)
			}
		}
	}

	refused := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/"+direct+"?session=s2", nil)
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusedAnswer](t, refused).Code != "THREAD_FORBIDDEN" ||
		strings.Contains(refused.Body.String(), "dashboard") {
		t.Errorf("s2 reading s1's conversation by its whole id: status=%d body=%s, want 403 THREAD_FORBIDDEN with none of its text",
			refused.Code, refused.Body.String())
	}
}

// TestAReferenceResolvesAPrefixWithinTheOwnerItNames: `?to=` reads a short id as the one item of
// the owner the reference names, and the same prefix under another owner names nothing — while a
// whole id is read whatever owner the reference names, as this route has always read one.
func TestAReferenceResolvesAPrefixWithinTheOwnerItNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	first := apitest.CreateInteractionIssue(t, handler, "REF", "Short ids in references", "# Spec\n\nA passage.")
	second := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "REF", "title": "The other issue", "spec": "# Spec\n\nAnother passage.",
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", second.Code, second.Body.String())
	}
	other := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, second).Key

	id := apitest.ChosenID("ab000001", 1)
	apitest.SeedAsk(t, database, first.Key, id, "Which way?")

	node := func(reference string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+reference, nil, "alice")
	}
	owned := node("dispatch://" + first.Key + "/ask/ab000001")
	if owned.Code != http.StatusOK {
		t.Fatalf("a prefix within its owner: status=%d body=%s, want 200", owned.Code, owned.Body.String())
	}
	if answered := apitest.DecodeBody[struct {
		Node struct {
			ID string `json:"id"`
		} `json:"node"`
	}](t, owned).Node.ID; answered != id {
		t.Fatalf("the node carries id %q, want the whole id %q", answered, id)
	}

	elsewhere := node("dispatch://" + other + "/ask/ab000001")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("the same prefix under another owner: status=%d body=%s, want 404", elsewhere.Code, elsewhere.Body.String())
	}

	whole := node("dispatch://" + other + "/ask/" + id)
	if whole.Code != http.StatusOK {
		t.Fatalf("the whole id under another owner: status=%d body=%s, want the 200 this route has always given",
			whole.Code, whole.Body.String())
	}
}

// TestAReferenceResolvesAPrefixWithinTheProjectDocumentItNames: an ask and a comment written on
// a project document are owned by that document, and the reference names it
// (`dispatch://<PROJECT>/artifact/<slug>/ask/<id>`), so `?to=` reads a short id as the one item
// of that document carrying it. The same prefix on another document of the project, and under
// the project's issue, names that owner's item or nothing at all.
func TestAReferenceResolvesAPrefixWithinTheProjectDocumentItNames(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PDR", "Short ids on a document", "# Spec\n\nA passage.")
	handbook := testserver.CreateProjectDocument(t, handler, "PDR", "Handbook", "# Handbook\n")
	notes := testserver.CreateProjectDocument(t, handler, "PDR", "Notes", "# Notes\n")

	handbookAsk, notesAsk := apitest.ChosenID("ba000001", 1), apitest.ChosenID("ba000001", 2)
	handbookComment, issueAsk := apitest.ChosenID("bc000001", 1), apitest.ChosenID("bc000001", 2)
	for _, item := range []struct{ id, artifact, question string }{
		{handbookAsk, handbook.ID, "Which vendor?"},
		{notesAsk, notes.ID, "Which region?"},
	} {
		apitest.SeedExec(t, database, "a document ask", `
			insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)
		`, item.id, item.artifact, apitest.IdPrefixAuthor, item.question)
	}
	apitest.SeedExec(t, database, "a document comment", `
		insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)
	`, handbookComment, handbook.ID, apitest.IdPrefixAuthor, "A remark on the handbook.")
	apitest.SeedAsk(t, database, issue.Key, issueAsk, "Which way?")

	node := func(reference string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+reference, nil, "alice")
	}
	answeredID := func(response *httptest.ResponseRecorder) string {
		t.Helper()
		return apitest.DecodeBody[struct {
			Node struct {
				ID string `json:"id"`
			} `json:"node"`
		}](t, response).Node.ID
	}
	for _, test := range []struct {
		name, reference, want string
	}{
		{"an ask of the handbook", "dispatch://PDR/artifact/" + handbook.Slug + "/ask/ba000001", handbookAsk},
		{"an ask of the notes", "dispatch://PDR/artifact/" + notes.Slug + "/ask/ba000001", notesAsk},
		{"a comment of the handbook", "dispatch://PDR/artifact/" + handbook.Slug + "/comment/bc000001", handbookComment},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := node(test.reference)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", test.name, response.Code, response.Body.String())
			}
			if answered := answeredID(response); answered != test.want {
				t.Fatalf("%s: the node carries id %q, want the whole id %q", test.name, answered, test.want)
			}
		})
	}

	elsewhere := node("dispatch://PDR/artifact/" + handbook.Slug + "/ask/bc000001")
	if elsewhere.Code != http.StatusNotFound {
		t.Fatalf("a prefix only the issue's ask carries: status=%d body=%s, want 404",
			elsewhere.Code, elsewhere.Body.String())
	}
	onTheIssue := node("dispatch://" + issue.Key + "/ask/ba000001")
	if onTheIssue.Code != http.StatusNotFound {
		t.Fatalf("a document's prefix under the issue: status=%d body=%s, want 404",
			onTheIssue.Code, onTheIssue.Body.String())
	}
	whole := node("dispatch://PDR/artifact/" + notes.Slug + "/ask/" + handbookAsk)
	if whole.Code != http.StatusOK || answeredID(whole) != handbookAsk {
		t.Fatalf("the whole id under another document: status=%d body=%s, want the 200 this route has always given",
			whole.Code, whole.Body.String())
	}
}

// TestTheQuestionMapRouteAnswersEverySourceKind: a `#id` in one source's text resolves against
// the question map of the document that text belongs to, and the route answers that map for a
// source of each of the four kinds, by whole id and by prefix; a source whose text belongs to no
// document is 404.
func TestTheQuestionMapRouteAnswersEverySourceKind(t *testing.T) {
	t.Parallel()
	settle := clocktest.Held()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: settle})
	issue := apitest.CreateInteractionIssue(t, handler, "QMP", "A spec with a question", "# Spec\n\nA passage.")
	runCreatedSpecSettlement(t, settle, database, issue.PrimaryArtifactID)
	apitest.SeedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")

	blockAsk := apitest.ChosenID("ba000001", 1)
	apitest.SeedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, apitest.IdPrefixAuthor, issue.PrimaryArtifactID)
	apitest.SeedAskOpenedEvent(t, database, issue.Key, blockAsk)
	comment := apitest.ChosenID("bc000001", 1)
	apitest.SeedExec(t, database, "a comment of the issue", `
		insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A remark.')
	`, comment, issue.Key, apitest.IdPrefixAuthor)
	message := apitest.ChosenID("bd000001", 1)
	apitest.SeedExec(t, database, "a message of the issue", `
		insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A note.')
	`, message, issue.Key, apitest.IdPrefixAuthor)

	type questionsAnswer struct {
		Document  string `json:"document"`
		Questions []struct {
			BlockID   string `json:"block_id"`
			Ask       string `json:"ask"`
			Reference string `json:"reference"`
		} `json:"questions"`
	}
	askReference := "dispatch://" + issue.Key + "/ask/" + blockAsk
	for _, source := range []struct{ kind, id, prefix string }{
		{"artifact", issue.PrimaryArtifactID, issue.PrimaryArtifactID[:8]},
		{"ask", blockAsk, "ba000001"},
		{"comment", comment, "bc000001"},
		{"message", message, "bd000001"},
	} {
		for _, spelling := range []struct{ name, written string }{{"the whole id", source.id}, {"its prefix", source.prefix}} {
			name, written := spelling.name, spelling.written
			read := apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references/questions?kind="+source.kind+"&id="+written, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("%s by %s: status=%d body=%s, want 200", source.kind, name, read.Code, read.Body.String())
			}
			answer := apitest.DecodeBody[questionsAnswer](t, read)
			if answer.Document != issue.PrimaryArtifactID {
				t.Fatalf("%s by %s: document=%q, want the issue's spec %q", source.kind, name, answer.Document, issue.PrimaryArtifactID)
			}
			if len(answer.Questions) != 1 || answer.Questions[0].BlockID != "q1" || answer.Questions[0].Ask != blockAsk ||
				answer.Questions[0].Reference != askReference {
				t.Fatalf("%s by %s: questions=%+v, want q1 naming %s at %s", source.kind, name, answer.Questions, blockAsk, askReference)
			}
		}
	}

	direct := apitest.ChosenID("be000001", 1)
	apitest.SeedExec(t, database, "a direct message", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, $2::jsonb, 'Where is the dashboard?', 'session:s1')
	`, direct, apitest.IdPrefixAuthor)
	missing := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=message&id=be000001", nil, "alice")
	if missing.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusedAnswer](t, missing).Code != "NOT_FOUND" {
		t.Fatalf("a source whose text belongs to no document: status=%d body=%s, want 404 NOT_FOUND",
			missing.Code, missing.Body.String())
	}

	wrongKind := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/references/questions?kind=issue&id="+issue.PrimaryArtifactID, nil, "alice")
	if wrongKind.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusedAnswer](t, wrongKind).Code != "INVALID_KIND" {
		t.Fatalf("a kind that is no reference source: status=%d body=%s, want 400 INVALID_KIND",
			wrongKind.Code, wrongKind.Body.String())
	}
}

func TestQuestionSourcePrefixUsesTheCandidateStateForNamedSessionOwnership(t *testing.T) {
	t.Parallel()
	const session, prefix = "question-prefix-reader", "b9000001"
	for _, route := range []struct {
		name string
		path func(id string) string
	}{
		{"questions", func(id string) string {
			return "/api/v1/references/questions?" + url.Values{"kind": {"message"}, "id": {id}}.Encode()
		}},
		{"asks", func(id string) string {
			return "/api/v2/asks?" + url.Values{"source": {"message:" + id}}.Encode()
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			fixture := storetest.Open(t)
			tracer := storetest.NewCommitBetweenReads("first_candidates")
			settle := clocktest.Held()
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Store: fixture, Tracer: tracer, DocumentClock: settle,
			})
			type source struct {
				issue, document, ask string
			}
			seedSource := func(n int, project, text string) source {
				t.Helper()
				issue := apitest.CreateInteractionIssue(t, handler, project, text, "# Spec\n\nA passage.")
				runCreatedSpecSettlement(t, settle, fixture, issue.PrimaryArtifactID)
				ask := apitest.ChosenID("b9000002", n)
				apitest.SeedExec(t, fixture, "a spec version holding a question block", `
					insert into artifact_versions (artifact_id, number, markdown)
					values ($1::uuid, (select max(number) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
				`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\n"+text+"\n:::\n")
				apitest.SeedExec(t, fixture, "the question settled on that spec", `
					insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
					values ($1::uuid, $2, $3::jsonb, $4, $5::uuid, 'q1')
				`, ask, issue.Key, apitest.IdPrefixAuthor, text, issue.PrimaryArtifactID)
				apitest.SeedAskOpenedEvent(t, fixture, issue.Key, ask)
				return source{issue: issue.Key, document: issue.PrimaryArtifactID, ask: ask}
			}
			before := seedSource(1, "QMA", "Which trail starts at the river?")
			after := seedSource(2, "QMB", "Which trail ends at the village?")
			root := apitest.ChosenID("b9000003", 1)
			first, second := apitest.ChosenID(prefix, 1), apitest.ChosenID(prefix, 2)
			apitest.SeedExec(t, fixture, "two message prefix matches with different conversation access", `
				insert into messages (id, issue_key, author, body, target, in_reply_to)
				values ($1::uuid, null, $2::jsonb, 'Private thread', $3, null),
				       ($4::uuid, $5, $2::jsonb, 'First question source', null, $1),
				       ($6::uuid, null, $2::jsonb, 'Second question source', 'session:someone-else', null)
			`, root, apitest.IdPrefixAuthor, "session:"+session, first, before.issue, second)
			apitest.SeedExec(t, fixture, "Alice owns the named session", `
				insert into session_owners (session_id, login) values ($1, 'alice')
			`, session)
			caller := apitest.BearerCaller("Alice without the person scope", testserver.PersonalTokenOwnedBy(t, fixture, "alice"), session)
			read := func(id string) *httptest.ResponseRecorder {
				return apitest.ReadDirectAs(handler, caller, route.path(id), false)
			}
			check := func(stage string, response *httptest.ResponseRecorder, want source) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Errorf("%s status=%d body=%s, want document %s and ask %s", stage, response.Code, response.Body, want.document, want.ask)
					return
				}
				answer := apitest.DecodeBody[struct {
					Document  string `json:"document"`
					Questions []struct {
						Ask string `json:"ask"`
					} `json:"questions"`
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				}](t, response)
				var asks []string
				for _, question := range answer.Questions {
					asks = append(asks, question.Ask)
				}
				for _, item := range answer.Items {
					asks = append(asks, item.ID)
				}
				if answer.Document != want.document || !slices.Equal(asks, []string{want.ask}) {
					t.Errorf("%s answers document %q and asks %v, want document %s and ask %s", stage, answer.Document, asks, want.document, want.ask)
				}
			}
			check("whole first source", read(first), before)
			check("initial short source", read(prefix), before)
			tracer.Arm(func() {
				var moved, transferred int
				err := fixture.Pool.QueryRow(t.Context(), `
					with moved as (
						update messages set issue_key = $2 where id = $1::uuid returning id
					), transferred as (
						update session_owners set login = 'bob' where session_id = $3 returning session_id
					)
					select (select count(*) from moved), (select count(*) from transferred)
				`, second, after.issue, session).Scan(&moved, &transferred)
				if err != nil || moved != 1 || transferred != 1 {
					t.Fatalf("move the second source and transfer ownership: %d, %d, %v", moved, transferred, err)
				}
			})
			check("spanning short source", read(prefix), before)
			if !tracer.Fired() {
				t.Fatal("the candidate statement did not trigger the owner transfer")
			}
			check("whole replacement source", read(second), after)
			check("fresh short source", read(prefix), after)
		})
	}
}

// The id the question map takes arrives in the query string, which the prefix layer never
// touches: that layer rewrites path values alone (resolveIDPrefixes), so the canonical
// spelling of one written another of uuid.Parse's ways is the read's own to bind
// (refs.ScopeOf, canonicalUUID), the one place it is canonicalized. Without it,
// `urn:uuid:<uuid>` reaches a uuid column as written, Postgres refuses it ("invalid input
// syntax for type uuid", SQLSTATE 22P02) and the read answers 500 where the canonical id
// answers the document; the braced spelling, which Postgres does read, answers that document
// under a name in braces rather than the id every other read of it carries. Every spelling of
// one id answers what the canonical id answers, and one nothing carries this route's own 404.
func TestTheQuestionMapRouteReadsEveryUuidSpellingAsTheCanonicalID(t *testing.T) {
	t.Parallel()
	settle := clocktest.Held()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: settle})
	issue := apitest.CreateInteractionIssue(t, handler, "QMU", "A spec with a question", "# Spec\n\nA passage.")
	runCreatedSpecSettlement(t, settle, database, issue.PrimaryArtifactID)
	apitest.SeedExec(t, database, "a version declaring a question block", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, issue.PrimaryArtifactID, "# Spec\n\n:::ask{#q1}\nWhich way?\n:::\n")
	blockAsk := apitest.ChosenID("ca000001", 1)
	apitest.SeedExec(t, database, "the ask settled for the question block", `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which way?', $4::uuid, 'q1')
	`, blockAsk, issue.Key, apitest.IdPrefixAuthor, issue.PrimaryArtifactID)
	apitest.SeedAskOpenedEvent(t, database, issue.Key, blockAsk)

	type questionsAnswer struct {
		Document  string `json:"document"`
		Questions []struct {
			BlockID string `json:"block_id"`
			Ask     string `json:"ask"`
		} `json:"questions"`
	}
	questions := func(kind, id string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v1/references/questions?kind="+kind+"&id="+url.QueryEscape(id), nil, "alice")
	}
	for _, test := range []struct{ name, kind, id string }{
		{"the spec written urn:uuid:", "artifact", "urn:uuid:" + issue.PrimaryArtifactID},
		{"the spec written in braces", "artifact", "{" + issue.PrimaryArtifactID + "}"},
		{"the block's ask written urn:uuid:", "ask", "urn:uuid:" + blockAsk},
		{"the block's ask written in braces", "ask", "{" + blockAsk + "}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := questions(test.kind, test.id)
			if read.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want the 200 the canonical id answers",
					test.name, read.Code, read.Body.String())
			}
			answer := apitest.DecodeBody[questionsAnswer](t, read)
			if answer.Document != issue.PrimaryArtifactID {
				t.Fatalf("%s: document=%q, want the canonical id of the issue's spec %q",
					test.name, answer.Document, issue.PrimaryArtifactID)
			}
			if len(answer.Questions) != 1 || answer.Questions[0].BlockID != "q1" || answer.Questions[0].Ask != blockAsk {
				t.Fatalf("%s: questions=%+v, want q1 naming %s", test.name, answer.Questions, blockAsk)
			}
		})
	}

	const unknown = "00000000-0000-4000-8000-000000000000"
	for _, written := range []string{unknown, "urn:uuid:" + unknown, "{" + unknown + "}"} {
		missing := questions("ask", written)
		if missing.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusedAnswer](t, missing).Code != "NOT_FOUND" {
			t.Fatalf("an ask nothing carries, written %q: status=%d body=%s, want 404 NOT_FOUND",
				written, missing.Code, missing.Body.String())
		}
	}
}

func runCreatedSpecSettlement(t *testing.T, settle *clocktest.Fake, database *store.Store, spec string) {
	t.Helper()
	due := settle.AwaitArmed(t, fmt.Sprintf("the settlement timer of spec %s that the create path arms (Docs.ScheduleSettlement), "+
		"the one timer the create arms on the document service's clock", spec), 1)[0]
	settle.Advance(max(0, due.Sub(settle.Now())))
	testserver.AwaitSettled(t, database, spec)
}

// `?to=` and `?from=` carry the other query-string id of these two routes, an item id inside a
// dispatch:// reference. A spelling other than the canonical one is no 500 there: the graph
// keys an item node by the id as text (loadAskNodes matches on `id::text`), so nothing binds
// the value to a uuid column, and a reference naming no node gets the 404 this route answers
// for one. The canonical id, which the graph does hold, answers its node.
func TestAReferenceWritingAnIDAnotherWayIsNoFiveHundred(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "URN", "An ask a reference names", "# Spec\n\nA passage.")
	id := apitest.ChosenID("cb000001", 1)
	apitest.SeedAsk(t, database, issue.Key, id, "Which way?")
	for _, direction := range []string{"to", "from"} {
		for _, test := range []struct {
			written string
			want    int
		}{
			{written: id, want: http.StatusOK},
			{written: "urn:uuid:" + id, want: http.StatusNotFound},
			{written: "{" + id + "}", want: http.StatusNotFound},
		} {
			reference := "dispatch://" + issue.Key + "/ask/" + test.written
			response := apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references?"+direction+"="+url.QueryEscape(reference), nil, "alice")
			if response.Code != test.want {
				t.Errorf("?%s=%s: status=%d body=%s, want %d",
					direction, reference, response.Code, response.Body.String(), test.want)
			}
		}
	}
}

func TestInvocationPathIDIsOpaqueAndCaseSensitive(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVID", "Opaque invocation id")
	const id = "ABCDEFAB-1234-4ABC-8ABC-ABCDEFABCDEF"
	digest := strings.Repeat("a", 64)
	first := apitest.InvocationRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
		map[string]any{"body": "The invocation id is not a UUID lookup."}, "alice", id, digest, "note")
	if first.Code != http.StatusCreated {
		t.Fatalf("first invocation step: %d %s", first.Code, first.Body)
	}
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/"+id, nil, "alice"),
		id, &digest, []string{"note"}, []string{"answered"}, []*int{new(201)})
	lower := strings.ToLower(id)
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/"+lower, nil, "alice"),
		lower, nil, []string{}, []string{}, []*int{})
}
