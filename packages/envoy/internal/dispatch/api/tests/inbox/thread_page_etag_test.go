//go:build testhooks

package inbox_test

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCommentThreadPageAnswersAnETagOverEveryParameter(t *testing.T) {
	t.Parallel()
	t.Run("the page", func(t *testing.T) {
		requireETagOverEveryParameter(t, func(list string) string { return list + "?order=activity" }, "threads.1.comment.deliveries.0")
	})
	t.Run("the log", func(t *testing.T) {
		requireETagOverEveryParameter(t, func(list string) string { return threadLogOf(list) + "?" }, "items.1.deliveries.0",
			"offset=1", "after="+url.QueryEscape("2025-01-01T00:00:00.000000Z,0000000a-0000-4000-8000-000000000000"))
	})
}

func requireETagOverEveryParameter(t *testing.T, threadsOf func(list string) string, delivery string, more ...string) {
	t.Helper()
	h, db := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, h, "PROJ", "Comment page validators", "The selected text.")
	list := apitest.CommentListOf(issue.Key)
	create := func(input map[string]any, n int) string {
		id := apitest.CreateThreadComment(t, h, issue.Key, input, "alice").ID
		timeFixtureEntry(t, db, "comments", id, n)
		return id
	}
	anchored := create(map[string]any{"body": "On the spec", "anchor": map[string]any{"artifact": "spec", "quote": "selected text"}}, 1)
	create(map[string]any{"body": "A first note"}, 2)
	create(map[string]any{"body": "A second note"}, 3)
	first := threadsOf(list)
	one := pageJSON(t, h, list, "&limit=1")
	fields := append([]string{"limit=1", "before=" + url.QueryEscape(*one.Before), "author=alice", "person=in", "artifact=" + issue.PrimaryArtifactID}, more...)
	targets := []string{first}
	for i, field := range fields {
		targets = append(targets, first+"&"+field)
		for _, other := range fields[i+1:] {
			targets = append(targets, first+"&"+field+"&"+other)
		}
	}
	type answer struct {
		etag string
		body []byte
	}
	answers := map[string]answer{}
	for _, target := range append([]string{list}, targets...) {
		response := testserver.ListRead(t, h, target, apitest.ListReadOptions{Trees: true})
		etag := apitest.ListETagOf(t, response, target)
		if strings.Contains(target, "order=activity") {
			apitest.DecodeThreadPage(t, response.Body.Bytes(), response.Code, target)
		}
		answers[target] = answer{etag, response.Body.Bytes()}
		apitest.RequireNotModified(t, testserver.ListRead(t, h, target, apitest.ListReadOptions{Trees: true, Etag: etag}), etag, target)
	}
	for _, target := range targets {
		base := list
		if i := strings.LastIndexByte(target, '&'); i != -1 {
			base = target[:i]
		}
		want := answers[target]
		response := testserver.ListRead(t, h, target, apitest.ListReadOptions{Trees: true, Etag: answers[base].etag})
		if etag := apitest.ListETagOf(t, response, target+" holding the ETag of "+base); etag != want.etag || etag == answers[base].etag || !bytes.Equal(response.Body.Bytes(), want.body) {
			t.Fatalf("%s holding the ETag of %s did not answer its own page", target, base)
		}
	}
	seen := map[string]string{}
	for _, target := range append([]string{list}, targets...) {
		if other, exists := seen[answers[target].etag]; exists {
			t.Errorf("%s and %s share an ETag", target, other)
		}
		seen[answers[target].etag] = target
	}
	etag := answers[first].etag
	root := create(map[string]any{"body": "A new thread"}, 4)
	etag = testserver.RequireMovedValidator(t, h, first, etag, "a new comment")
	create(map[string]any{"body": "A reply to an old thread", "reply_to": anchored}, 5)
	etag = testserver.RequireMovedValidator(t, h, first, etag, "a new reply")
	seq := apitest.IssueLastSeq(t, db, issue.Key)
	apitest.LegionExec(t, db, `insert into comment_deliveries (comment_id,target,attempt,delivery,session_id,state,claimed_at)
  values ($1,'session:s1',1,'steer','s1','pending',now())`, root)
	if apitest.IssueLastSeq(t, db, issue.Key) != seq {
		t.Fatal("the delivery appended an event")
	}
	testserver.RequireMovedValidator(t, h, first, etag, "a comment delivery claim")
	response := testserver.ListRead(t, h, first, apitest.ListReadOptions{Trees: true})
	if _, held := apitest.ValueAt(t, response, delivery); !held {
		t.Fatal("the page did not show the delivery")
	}
}
