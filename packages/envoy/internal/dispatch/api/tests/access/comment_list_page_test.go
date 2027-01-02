//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentPageReader struct {
	name, login, session string
	seesBoth, browser    bool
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
	const small, large, most, seeded, piece = 200, 201, 5000, 250, 256 << 10
	const agentListingBoth = "session-of-ferry-0001"
	rig := newOriginRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	rig.says(agentListingBoth, apitest.ListedPerson, cipheroauth.ProjectScopePerson, apitest.BrokerTestProject, apitest.PrivateTestProject)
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
		       'Comment ' || n || E'\n\n' || repeat('The <quay> is dry & "swept". ', 24), listed.anchor,
		       timestamptz '2026-01-01' + n / 3 * interval '1 minute'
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
		{name: "the owner of both projects", login: apitest.BrokerTestPerson, seesBoth: true, browser: true, lists: lists},
		{name: "the owner of both projects, with no trees and no gzip,", login: apitest.BrokerTestPerson, seesBoth: true, lists: lists},
		{name: "a person outside one project", login: apitest.UnlistedPerson, browser: true, lists: lists},
		{name: "a person outside one project, with no trees and no gzip,", login: apitest.UnlistedPerson, lists: lists},
		{name: "a member of both projects", login: apitest.ListedPerson, seesBoth: true, browser: true, lists: lists[:1]},
		{name: "a restricted member of one project", login: apitest.AccessRestricted, browser: true, lists: lists[:1]},
		{name: "an agent of both projects", session: agentListingBoth, seesBoth: true, browser: true, lists: lists[:1]},
		{name: "an agent of one project", session: agentThatReads, browser: true, lists: lists[:1]},
	}
	type commentPage = core.PageForTest[json.RawMessage]
	tags, before := map[string]string{}, map[string]string{}
	requireSame := func(when string, private bool) {
		t.Helper()
		answers := map[string]bool{}
		for _, reader := range readers {
			for _, list := range reader.lists {
				what := when + ", " + reader.name + " reads " + list
				read := func(limit, offset int) (page commentPage, body string, header http.Header) {
					t.Helper()
					path := fmt.Sprintf("%slimit=%d&offset=%d", list, limit, offset)
					asked := fmt.Sprintf("%slimit=%d&offset=%d", what, limit, offset)
					response := rig.readComments(t, reader, path, tags[reader.name+path])
					tag := apitest.ListETagOf(t, response, asked+" by the tag it had before")
					tags[reader.name+path] = tag
					apitest.RequireNotModified(t, rig.readComments(t, reader, path, tag), tag, asked+" by its own tag")
					answer := testserver.CommentListBody(t, response, asked)
					if err := json.Unmarshal(answer, &page); err != nil {
						t.Fatalf("%s: %v: %.500s", asked, err, answer)
					}
					return page, string(answer), response.Header()
				}
				first, _, header := read(small, 0)
				if gzipped := header.Get("Content-Encoding") == core.CompressedEncodingForTest; gzipped != reader.browser {
					t.Errorf("%s: the answer is compressed: %t, want %t", what, gzipped, reader.browser)
				}
				rows := first.Items
				for len(rows) < first.Total {
					next, _, _ := read(small, len(rows))
					if len(next.Items) == 0 {
						t.Fatalf("%s: a small page from %d on is empty, and the list holds %d", what, len(rows), first.Total)
					}
					rows = append(rows, next.Items...)
				}
				requirePage := func(limit, offset int) string {
					t.Helper()
					got, body, headers := read(limit, offset)
					from := min(offset, len(rows))
					want := commentPage{Items: rows[from:min(from+limit, len(rows))], Total: len(rows), Limit: limit, Offset: offset}
					if !reflect.DeepEqual(got, want) {
						at := 0
						for at < min(len(got.Items), len(want.Items)) && bytes.Equal(got.Items[at], want.Items[at]) {
							at++
						}
						t.Fatalf("%slimit=%d&offset=%d: %d rows, total %d, limit %d, offset %d, and row %d is %.2000s, want what the small pages answer: %d rows, total %d, and %.2000s",
							what, limit, offset, len(got.Items), got.Total, got.Limit, got.Offset, at, got.Items[at:min(at+1, len(got.Items))],
							len(want.Items), want.Total, want.Items[at:min(at+1, len(want.Items))])
					}
					for _, name := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "Vary"} {
						if len(got.Items) > 0 && !slices.Equal(headers.Values(name), header.Values(name)) {
							t.Errorf("%slimit=%d&offset=%d: %s is %q, want the %q of a small page", what, limit, offset, name, headers.Values(name), header.Values(name))
						}
					}
					return body
				}
				requirePage(large, 0)
				requirePage(large, large)
				requirePage(large, len(rows))
				body := requirePage(most, 0)
				if len(rows) <= large || len(body) <= piece {
					t.Fatalf("%s: the list holds %d comments in %d bytes, want more than %d in more than %d", what, len(rows), len(body), large, piece)
				}
				if body == before[reader.name+list] {
					t.Errorf("%s: the list answers what it answered before the writes", what)
				}
				before[reader.name+list] = body
				if list != lists[0] {
					continue
				}
				if reader.browser {
					answers[body] = true
				}
				if named := strings.Contains(body, quarry); private && named != reader.seesBoth {
					t.Errorf("%s: the answer names %s: %t, want %t", what, quarry, named, reader.seesBoth)
				}
			}
		}
		least := 2
		if private {
			least = 3
		}
		if len(answers) < least {
			t.Errorf("%s, the readers get %d answers that differ, want at least %d", when, len(answers), least)
		}
	}
	requireSame("while both projects are public", false)
	change("It is dry again.")
	requireSame("once comments are written, edited and deleted", false)
	rig.MakePrivate(t)
	change("It is wet again.")
	requireSame("once one project is private and comments are written, edited and deleted", true)
}
