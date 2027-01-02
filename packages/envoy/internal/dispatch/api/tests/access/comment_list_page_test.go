//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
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
	list                 string
}

func (rig *originRig) commentsRequest(t *testing.T, reader commentPageReader, path, tag string) *http.Request {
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
	return request
}

const commentPageStart = `{"items":[`

func commentPageEnd(total int, page core.PageQuery) []byte {
	return fmt.Appendf(nil, `],"total":%d,"limit":%d,"offset":%d}`+"\n", total, page.Limit, page.Offset)
}

func commentPageOf(first []byte, held int, rest []json.RawMessage, page core.PageQuery) []byte {
	body := []byte(commentPageStart)
	if page.Offset == 0 {
		body = append(body, first...)
	}
	from, to := max(page.Offset-held, 0), page.Offset+page.Limit-held
	for at, row := range rest[min(from, len(rest)):min(to, len(rest))] {
		if at > 0 || page.Offset == 0 {
			body = append(body, ',')
		}
		body = append(body, row...)
	}
	return append(body, commentPageEnd(held+len(rest), page)...)
}

func TestALargePageOfCommentsAnswersWhatSmallPagesAnswer(t *testing.T) {
	t.Parallel()
	const small, large, most, seeded = 200, 201, 5000, 204
	const agentOfFerry = "session-of-ferry-0001"
	rig := newOriginRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	rig.says(agentOfFerry, apitest.ListedPerson, cipheroauth.ProjectScopePerson, apitest.BrokerTestProject, apitest.PrivateTestProject)
	onIssue, onDocument := "/api/v2/issues/"+rig.issue+"/comments", "/api/v2/artifacts/"+rig.document+"/comments"
	survey := apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(rig.issue), "survey.md", "The survey.\n").Artifact
	notes := apitest.UploadDocument(t, rig.Handler, apitest.IssueOwner(rig.issue), "notes.md", "The notes.\n").Artifact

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

	ofIssue, ofSurvey, ofDocument := onIssue+"?", onIssue+"?artifact="+survey.ID+"&", onDocument+"?"
	readers := []commentPageReader{
		{name: "a first person, in the browser,", login: apitest.BrokerTestPerson, browser: true, list: ofIssue},
		{name: "the first person, in the browser,", login: apitest.BrokerTestPerson, browser: true, list: ofSurvey},
		{name: "the first person, in the browser,", login: apitest.BrokerTestPerson, browser: true, list: ofDocument},
		{name: "the first person, with no trees and no gzip,", login: apitest.BrokerTestPerson, list: ofSurvey},
		{name: "a second person, in the browser,", login: apitest.UnlistedPerson, browser: true, list: ofIssue},
		{name: "the second person, with no trees and no gzip,", login: apitest.UnlistedPerson, list: ofDocument},
		{name: "a third person, in the browser,", login: apitest.ListedPerson, browser: true, list: ofIssue},
		{name: "a fourth person, in the browser,", login: apitest.AccessRestricted, browser: true, list: ofIssue},
		{name: "a first agent", session: agentOfFerry, browser: true, list: ofIssue},
		{name: "a second agent", session: agentThatReads, browser: true, list: ofIssue},
	}
	pages := []core.PageQuery{{Limit: small}, {Limit: small, Offset: small}, {Limit: large}, {Limit: large, Offset: large}, {Limit: large, Offset: most}, {Limit: most}}
	pathOf := func(list string, page core.PageQuery) string {
		return fmt.Sprintf("%slimit=%d&offset=%d", list, page.Limit, page.Offset)
	}
	tags, before := map[string]string{}, map[string][]byte{}
	requireSame := func(when string, least int) {
		t.Helper()
		answers := make([][]*httptest.ResponseRecorder, len(readers))
		var served sync.WaitGroup
		for at, reader := range readers {
			requests := make([]*http.Request, len(pages))
			for index, page := range pages {
				path := pathOf(reader.list, page)
				requests[index] = rig.commentsRequest(t, reader, path, tags[reader.name+path])
			}
			answers[at] = make([]*httptest.ResponseRecorder, len(pages))
			served.Go(func() {
				for index, request := range requests {
					answers[at][index] = rig.Serve(request)
				}
			})
		}
		served.Wait()
		differing := map[string]bool{}
		for at, reader := range readers {
			var first []byte
			var rest []json.RawMessage
			for index, page := range pages {
				path := pathOf(reader.list, page)
				what := when + ", " + reader.name + " reads " + path
				answer := answers[at][index]
				tags[reader.name+path] = apitest.ListETagOf(t, answer, what+" by the tag of the round before")
				body := testserver.CommentListBody(t, answer, what)
				gzipped, compressed := answer.Header().Get("Content-Encoding") == core.CompressedEncodingForTest, reader.browser && len(body) >= core.CompressibleMinimum
				if gzipped != compressed {
					t.Errorf("%s: the answer of %d bytes is compressed: %t, want %t", what, len(body), gzipped, compressed)
				}
				if index == 0 {
					first = body
					continue
				}
				if page.Limit == small {
					var read core.PageForTest[json.RawMessage]
					if err := json.Unmarshal(body, &read); err != nil {
						t.Fatalf("%s: %v: %.500s", what, err, body)
					}
					rest = read.Items
					if read.Total != small+len(rest) || read.Total <= large {
						t.Fatalf("%s: the page holds %d comments of %d, want all but %d, and a total above %d", what, len(rest), read.Total, small, large)
					}
					inside, started := bytes.CutPrefix(first, []byte(commentPageStart))
					inside, ended := bytes.CutSuffix(inside, commentPageEnd(read.Total, pages[0]))
					if !started || !ended {
						t.Fatalf("%s: the page before it is no page of %d comments: %.200s", what, read.Total, first)
					}
					first = inside
					continue
				}
				if want := commentPageOf(first, small, rest, page); !bytes.Equal(body, want) {
					t.Fatalf("%s: the answer is not the rows of the small pages: %.4000s", what, apitest.BodyDifference(string(body), string(want)))
				}
				for _, name := range []string{"Content-Type", "Cache-Control", "Vary"} {
					if got, want := answer.Header().Values(name), answers[at][0].Header().Values(name); !slices.Equal(got, want) {
						t.Errorf("%s: %s is %q, want the %q of a small page", what, name, got, want)
					}
				}
				if page.Limit < most {
					continue
				}
				if len(body) <= conversationkit.CommentListPieceBytesForTest {
					t.Errorf("%s: the whole list is %d bytes, want more than the %d of a compressed piece", what, len(body), conversationkit.CommentListPieceBytesForTest)
				}
				if bytes.Equal(body, before[reader.name+reader.list]) {
					t.Errorf("%s: the list answers what it answered before the writes", what)
				}
				before[reader.name+reader.list] = body
				if reader.browser && reader.list == ofIssue {
					differing[string(body)] = true
				}
			}
		}
		if len(differing) < least {
			t.Errorf("%s, the readers get %d answers that differ, want at least %d", when, len(differing), least)
		}
	}
	requireSame("before the writes", 2)
	change("It is dry again.")
	requireSame("once comments are written, edited and deleted", 2)
	rig.MakePrivate(t)
	change("It is wet again.")
	requireSame("once comments are written, edited and deleted again", 3)
	for _, reader := range readers {
		path := pathOf(reader.list, core.PageQuery{Limit: most})
		tag := tags[reader.name+path]
		apitest.RequireNotModified(t, rig.Serve(rig.commentsRequest(t, reader, path, tag)), tag, reader.name+" reads "+path+" by its own tag")
	}
}
