//go:build testhooks

package rest_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func postSchemaComment(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A list after an install", "Spec.\n")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	if response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{"body": apitest.SchemaCommentBody, "actor": apitest.SessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post the comment: status=%d body=%s, want it written", response.Code, response.Body.String())
	}
	return issue.Key, target
}

//nolint:paralleltest // it installs the process-wide block schema.
func TestACommentListAfterASchemaInstallAnswersANewETag(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue, target := postSchemaComment(t, handler)
	options := apitest.ListReadOptions{Trees: true}
	before := testserver.ListRead(t, handler, target, options)
	beforeTag := apitest.ListETagOf(t, before, "the comment list before the install")
	if bytes.Contains(before.Body.Bytes(), []byte(`"kind":"note"`)) || !bytes.Contains(before.Body.Bytes(), []byte(`"body_tree"`)) {
		t.Fatalf("before the install: %s, want the callout tree without its unavailable kind", before.Body.Bytes())
	}
	oldKey := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: issue, Trees: true, Schema: pmdoc.ServedSchema().Digest()})
	oldRows := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), oldKey)
	if oldRows == nil {
		t.Fatal("the first read kept no row cache")
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
		t.Fatal(err)
	}
	again := testserver.ListRead(t, handler, target, options)
	if tag := apitest.ListETagOf(t, again, "the unchanged install"); tag != beforeTag || !bytes.Equal(again.Body.Bytes(), before.Body.Bytes()) || core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), oldKey) != oldRows {
		t.Fatalf("an unchanged install replaced the current answer: ETag %s, want %s", tag, beforeTag)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	options.Etag = beforeTag
	after := testserver.ListRead(t, handler, target, options)
	afterTag := apitest.ListETagOf(t, after, "the comment list after the install with the old validator")
	if afterTag == beforeTag || bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) || !bytes.Contains(after.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("after the install: ETag %s body %s; want a new validator and the installed kind", afterTag, after.Body.Bytes())
	}
	options.Etag = afterTag
	apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, options), afterTag, "the current validator")
	control := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), oldKey)
	if control == nil || !bytes.Equal(core.CommentListPlainForTest(control), before.Body.Bytes()) || bytes.Equal(core.CommentListPlainForTest(control), after.Body.Bytes()) {
		t.Fatal("negative control: the old schema key did not return the stale response bytes")
	}
	t.Logf("GET %s: before ETag=%s body=%s; after ETag=%s body=%s; old-key negative control=%s", target, beforeTag, before.Body.Bytes(), afterTag, after.Body.Bytes(), core.CommentListPlainForTest(control))
}

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestACommentListRetriesItsWholeReadAfterOneInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs})
	issue, target := postSchemaComment(t, handler)
	old := pmdoc.ServedSchema()
	reads := 0
	installs.Install = func() {
		reads++
		if reads == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Error(err)
			}
		}
	}
	response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Counted: true})
	apitest.ListETagOf(t, response, "the read an install overtook")
	if reads != 2 || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("the read ran %d row queries and returned %s, want two reads and the installed spelling", reads, response.Body.Bytes())
	}
	if core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: issue, Trees: true, Schema: old.Digest()})) != nil {
		t.Fatal("the overtaken attempt published its row cache")
	}
	if core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: issue, Trees: true, Schema: pmdoc.ServedSchema().Digest()})) == nil {
		t.Fatal("the winning read published no row cache")
	}
}

//nolint:paralleltest // it installs the process-wide block schema during two attempts.
func TestACommentListTwoInstallsOvertakeAnswersUnderTheLast(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs})
	_, target := postSchemaComment(t, handler)
	api.ServerDetachedForTest(served).Wait()
	(*api.ServerListAnswersForTest(served)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
	reads := 0
	installs.Install = func() {
		reads++
		if reads > 2 {
			return
		}
		since := 1
		if reads == 2 {
			since = pmdoc.BuiltSchemaVersion() + 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Error(err)
		}
	}
	response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Counted: true})
	etag := apitest.ListETagOf(t, response, "the read two installs overtook")
	if reads != 3 || !bytes.Contains(response.Body.Bytes(), []byte(`"body_tree"`)) || bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
		t.Fatalf("two installs: %d reads, body=%s, want three reads and the tree of the last installed schema", reads, response.Body.Bytes())
	}
	installs.Install = nil
	(*api.ServerListAnswersForTest(served)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
	clean := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	if tag := apitest.ListETagOf(t, clean, "the read after both installs"); tag != etag || !bytes.Equal(clean.Body.Bytes(), response.Body.Bytes()) {
		t.Fatalf("the read two installs overtook answered %s %s, want what a read after them answers: %s %s", etag, response.Body.Bytes(), tag, clean.Body.Bytes())
	}
}

//nolint:paralleltest // each row installs the process-wide block schema.
func TestEveryConditionalListRetriesItsValidatorUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	installs := &apitest.CommentSchemaInstalls{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs})
	issue, _ := postSchemaComment(t, handler)
	document := testserver.CreateProjectDocument(t, handler, "SCHEMA", "Schema list notes", "A standalone document.\n").ID
	documentComments := "/api/v2/artifacts/" + document + "/comments"
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": apitest.SchemaCommentBody, "actor": apitest.SessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post a document comment: %d %s", response.Code, response.Body.Bytes())
	}
	for _, row := range []struct {
		path  string
		match string
	}{
		{"/api/v1/issues/" + issue + "/comments", "comment_watermarks"},
		{"/api/v2/issues/" + issue + "/comments", "comment_watermarks"},
		{"/api/v1/issues/" + issue + "/events", "select i.last_seq, i.created_at"},
		{"/api/v2/issues/" + issue + "/events", "select i.last_seq, i.created_at"},
		{documentComments, "comment_watermarks"},
	} {
		t.Run(row.path, func(t *testing.T) {
			installs.Install = nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			before := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true})
			etag := apitest.ListETagOf(t, before, "the old schema's list")
			if bytes.Contains(before.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("the control already holds the installed kind: %s", before.Body.Bytes())
			}
			reads := 0
			installs.Match = row.match
			installs.Install = func() {
				reads++
				if reads == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Error(err)
					}
				}
			}
			response := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Counted: true, Etag: etag})
			next := apitest.ListETagOf(t, response, "the validator read an install overtook")
			if reads != 2 || next == etag || !bytes.Contains(response.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("queries=%d ETag=%s body=%s, want two attempts and the installed tree under a new ETag", reads, next, response.Body.Bytes())
			}
			installs.Install = nil
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatal(err)
			}
			apitest.RequireNotModified(t, testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Etag: next}), next, "the unchanged schema's validator")
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			reads = 0
			installs.Install = func() {
				reads++
				since := 1
				if reads == 2 {
					since = pmdoc.BuiltSchemaVersion() + 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
					t.Error(err)
				}
			}
			refused := testserver.ListRead(t, handler, row.path, apitest.ListReadOptions{Trees: true, Counted: true, Etag: etag})
			if refused.Code != http.StatusServiceUnavailable || reads != 2 || refused.Header().Get("ETag") != "" || bytes.Contains(refused.Body.Bytes(), []byte(`"kind":"note"`)) {
				t.Fatalf("two installs: reads=%d status=%d ETag=%q body=%s, want two attempts and a validator-free 503", reads, refused.Code, refused.Header().Get("ETag"), refused.Body.Bytes())
			}
			installs.Install = nil
			api.ServerDetachedForTest(served).Wait()
		})
	}
}
