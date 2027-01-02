//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentPageReader struct {
	name, login, session string
	browser              bool
	lists                []string
}

func (rig *originRig) readComments(t *testing.T, reader commentPageReader, path, tag string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if reader.session != "" {
		request = rig.Caller.Presenting(t, http.MethodGet, path, reader.session, nil)
	} else {
		request = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), reader.login)
	}
	if reader.browser {
		request.Header.Set(texttrees.Header, "1")
		request.Header.Set("Accept-Encoding", "gzip")
	}
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	return rig.Serve(request)
}

func TestALargePageOfCommentsAnswersWhatSmallPagesAnswer(t *testing.T) {
	t.Parallel()
	const small, large, most, seeded = 200, 201, 5000, 204
	const agentOfFerry = "session-of-ferry-0001"
	rig := newOriginRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	rig.says(agentOfFerry, apitest.ListedPerson, cipheroauth.ProjectScopePerson, apitest.BrokerTestProject, apitest.PrivateTestProject)
	onIssue, onDocument := "/api/v2/issues/"+rig.issue+"/comments", "/api/v2/artifacts/"+rig.document+"/comments"
	survey := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.issue, "survey.md", "The survey.\n").Artifact
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.issue, "notes.md", "The notes.\n").Artifact

	onNotes := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, onIssue,
		map[string]any{"body": "Read these words.", "anchor": map[string]any{"artifact": notes.Slug, "quote": "The notes."}}))
	testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, onIssue,
		apitest.WithQuote(map[string]any{"body": "All but these.", "reply_to": onNotes}, "reply_to_block", "b1", "words", 0)))
	apitest.SetScopedDocumentVisibility(t, rig.Database, notes.RefKey, graphstore.VisibilityAuthor)
	quarry := rig.Issue(t, apitest.PrivateTestProject, "Survey the quarry", nil)
	testserver.StoreLegacyStatusComment(t, rig.PrivateProjectRig, rig.issue,
		"Dispatch changed these issues.\n\n- "+quarry+" moved from `triage` to `done` (`include_children`)")
	apitest.SeedExec(t, rig.Database, "more comments than a small page holds", `
		insert into comments (issue_key, artifact_id, author, body, anchor, created_at)
		select listed.issue_key, listed.artifact_id, (select author from comments where id = $1::uuid),
		       'Comment ' || n || E'\n\n' || repeat('The <quay> is dry & "swept". ', 16), listed.anchor,
		       timestamptz '2026-01-01' + n / 6 * interval '1 minute'
		from generate_series(1, $5::integer) n,
		     (values ($2::text, null::uuid, jsonb_build_object('artifact_id', $3::text, 'quote', 'The survey.')),
		             (null, $4::uuid, null)) listed (issue_key, artifact_id, anchor)
	`, rig.comments[agentNamingPrivate], rig.issue, survey.ID, rig.document, seeded)

	targets := []struct {
		list   string
		fields map[string]any
	}{
		{onIssue, map[string]any{"body": "One more."}},
		{onIssue, map[string]any{"body": "One more.", "anchor": map[string]any{"artifact": survey.Slug, "quote": "The survey."}}},
		{onDocument, map[string]any{"body": "One more."}},
	}
	post := func(at int) string {
		t.Helper()
		return testserver.CreatedID(t, rig.as(t, agentOfBoth, http.MethodPost, targets[at].list, targets[at].fields))
	}
	edited, deleted := make([]string, len(targets)), make([]string, len(targets))
	for at := range targets {
		edited[at], deleted[at] = post(at), post(at)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	change := func(words string) {
		t.Helper()
		for at := range targets {
			apitest.RequireTaken(t, "edit a comment", rig.as(t, agentOfBoth, http.MethodPatch, "/api/v2/comments/"+edited[at], map[string]any{"body": words}), http.StatusOK)
			apitest.RequireTaken(t, "delete a comment", rig.as(t, agentOfBoth, http.MethodDelete, "/api/v2/comments/"+deleted[at], map[string]any{}), http.StatusOK)
			deleted[at] = post(at)
		}
		testserver.AwaitBackgroundWrites(t, rig.Served)
	}

	lists := []string{onIssue + "?", onIssue + "?artifact=" + survey.ID + "&", onDocument + "?"}
	readers := []commentPageReader{
		{name: "a first person, in the browser,", login: apitest.BrokerTestPerson, browser: true, lists: lists},
		{name: "the first person, with no trees and no gzip,", login: apitest.BrokerTestPerson, lists: lists[1:2]},
		{name: "a second person, in the browser,", login: apitest.UnlistedPerson, browser: true, lists: lists[:1]},
		{name: "the second person, with no trees and no gzip,", login: apitest.UnlistedPerson, lists: lists[2:]},
		{name: "a third person, in the browser,", login: apitest.ListedPerson, browser: true, lists: lists[:1]},
		{name: "a fourth person, in the browser,", login: apitest.AccessRestricted, browser: true, lists: lists[:1]},
		{name: "a first agent", session: agentOfFerry, browser: true, lists: lists[:1]},
		{name: "a second agent", session: agentThatReads, browser: true, lists: lists[:1]},
	}
	tags, before := map[string]string{}, map[string]string{}
	requireSame := func(when string, least int) {
		t.Helper()
		answers := map[string]bool{}
		for _, reader := range readers {
			for _, list := range reader.lists {
				what := when + ", " + reader.name + " reads " + list
				pathOf := func(limit, offset int) string { return fmt.Sprintf("%slimit=%d&offset=%d", list, limit, offset) }
				read := func(limit, offset int) ([]byte, http.Header) {
					t.Helper()
					path := pathOf(limit, offset)
					response := rig.readComments(t, reader, path, tags[reader.name+path])
					tags[reader.name+path] = apitest.ListETagOf(t, response, what+" by the tag of the round before: "+path)
					return testserver.CommentListBody(t, response, what+": "+path), response.Header()
				}
				var rows []json.RawMessage
				var header http.Header
				for total := 1; len(rows) < total; {
					body, answered := read(small, len(rows))
					var page core.PageForTest[json.RawMessage]
					if err := json.Unmarshal(body, &page); err != nil || len(page.Items) == 0 {
						t.Fatalf("%s: a small page from %d on holds %d comments (error %v): %.500s", what, len(rows), len(page.Items), err, body)
					}
					rows, total, header = append(rows, page.Items...), page.Total, answered
				}
				if gzipped := header.Get("Content-Encoding") == core.CompressedEncodingForTest; gzipped != reader.browser {
					t.Errorf("%s: the answer is compressed: %t, want %t", what, gzipped, reader.browser)
				}
				if len(rows) <= large {
					t.Fatalf("%s: the list holds %d comments, want more than %d", what, len(rows), large)
				}
				requirePage := func(limit, offset int) []byte {
					t.Helper()
					want := []byte(`{"items":[`)
					for at, row := range rows[offset:min(offset+limit, len(rows))] {
						if at > 0 {
							want = append(want, ',')
						}
						want = append(want, row...)
					}
					want = fmt.Appendf(want, `],"total":%d,"limit":%d,"offset":%d}`+"\n", len(rows), limit, offset)
					got, headers := read(limit, offset)
					if !bytes.Equal(got, want) {
						t.Fatalf("%s: %s does not answer the rows of the small pages: %.4000s", what, pathOf(limit, offset), apitest.BodyDifference(string(got), string(want)))
					}
					for _, name := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "Vary"} {
						if offset < len(rows) && !slices.Equal(headers.Values(name), header.Values(name)) {
							t.Errorf("%s: %s: %s is %q, want the %q of a small page", what, pathOf(limit, offset), name, headers.Values(name), header.Values(name))
						}
					}
					return got
				}
				requirePage(large, 0)
				requirePage(large, large)
				requirePage(large, len(rows))
				body := string(requirePage(most, 0))
				if len(body) <= conversationkit.CommentListPieceBytesForTest {
					t.Errorf("%s: the whole list is %d bytes, want more than the %d of a compressed piece", what, len(body), conversationkit.CommentListPieceBytesForTest)
				}
				tag := tags[reader.name+pathOf(most, 0)]
				apitest.RequireNotModified(t, rig.readComments(t, reader, pathOf(most, 0), tag), tag, what+": the whole list by its own tag")
				if body == before[reader.name+list] {
					t.Errorf("%s: the list answers what it answered before the writes", what)
				}
				before[reader.name+list] = body
				if list == lists[0] && reader.browser {
					answers[body] = true
				}
			}
		}
		if len(answers) < least {
			t.Errorf("%s, the readers get %d answers that differ, want at least %d", when, len(answers), least)
		}
	}
	requireSame("before the writes", 2)
	change("It is dry again.")
	requireSame("once comments are written, edited and deleted", 2)
	rig.MakePrivate(t)
	change("It is wet again.")
	requireSame("once comments are written, edited and deleted again", 3)
}
