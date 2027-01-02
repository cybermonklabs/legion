//go:build testhooks

package graph_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func seedPlainCursorFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRMB")
	issue := apitest.CreateAtCutIssue(t, handler, "TRMB", "A merge base cursor", nil)
	apitest.SeedExec(t, database, "store lenses a minute apart", `
		insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		select 'lens','30000000-0000-4000-8000-'||lpad(n::text,12,'0'),'lens','project','live',jsonb_build_object('text','Lens '||n),
			'2026-01-01'::timestamptz + n * interval '1 minute','{"kind":"user","id":"alice"}',0,'TRMB'
		from generate_series(1,51) n`)
	apitest.SeedExec(t, database, "place each lens under the issue", `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		select 'lens','30000000-0000-4000-8000-'||lpad(n::text,12,'0'),'part_of','issue',$1,'2026-01-01'::timestamptz,
			'{"kind":"user","id":"alice"}',0,true
		from generate_series(1,51) n`, issue)
	apitest.SeedExec(t, database, "store a comment and its reply, and a deleted comment and its reply", `
		insert into comments (id,issue_key,project_key,author,body,created_at,reply_to,deleted_at,deleted_by) values
		('40000000-0000-4000-8000-000000000001',$1,'TRMB','{"kind":"user","id":"alice"}','A comment.','2026-01-02',null,null,null),
		('40000000-0000-4000-8000-000000000002',$1,'TRMB','{"kind":"user","id":"alice"}','A reply.','2026-01-03','40000000-0000-4000-8000-000000000001',null,null),
		('40000000-0000-4000-8000-000000000003',$1,'TRMB','{"kind":"user","id":"alice"}','A deleted comment.','2026-01-04',null,'2026-01-05','{"kind":"user","id":"alice"}'),
		('40000000-0000-4000-8000-000000000004',$1,'TRMB','{"kind":"user","id":"alice"}','A reply to it.','2026-01-06','40000000-0000-4000-8000-000000000003',null,null)`, issue)
	return handler, issue
}

func plainCursorDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

const (
	mergeBaseFirstPageDigest  = "60b199e1d733b1328fd10a01f95f61ed9b7bfe708aea81e32d1c4421b58574cc"
	mergeBaseCursor           = "eyJJc3N1ZSI6IlRSTUItMSIsIkJyYW5jaCI6IlRSTUItMSIsIktpbmQiOiIiLCJSZWFkZXIiOiI0NTJiYzQyMjI1ZjczMmFkYzQxMGQ5MTEzMTdlMDQyMSIsIlNvdXJjZSI6IjQyMDI2LTAxLTAxIDAwOjQ5OjAwKzAwL2xlbnMvMzAwMDAwMDAtMDAwMC00MDAwLTgwMDAtMDAwMDAwMDAwMDQ5IiwiQmVmb3JlIjoiIiwiV2luZG93Ijp7Ik9sZGVzdCI6eyJNYWRlQXQiOiIyMDI2LTAxLTAyVDAwOjAwOjAwWiIsIklEIjoiNDAwMDAwMDAtMDAwMC00MDAwLTgwMDAtMDAwMDAwMDAwMDAxIn0sIk5ld2VzdCI6eyJNYWRlQXQiOiIyMDI2LTAxLTAyVDAwOjAwOjAwWiIsIklEIjoiNDAwMDAwMDAtMDAwMC00MDAwLTgwMDAtMDAwMDAwMDAwMDAxIn0sIkhhc09sZGVyIjpmYWxzZX19"
	mergeBaseSecondPageDigest = "2d77c9fc350491635ed21da65eec5d900d97c73480177ee5d387554d12f8b807"
)

// TestThePlainTreeReadsAnIssueWithNoRequirementAsTheMergeBaseServerDid: an issue with fifty-one
// lenses, a comment and its reply, and a deleted comment and its reply, and no requirement or check,
// reads as the server at merge base 0e626e1a read it. The first page has the same bytes, with the
// spec document's ID, which each server makes anew, read as SPEC. Its cursor is the same. The saved
// cursor of that server reads the same second page. The digests and the cursor come from a build Job
// of this fixture at the merge base. Production change that fails it: an order key, a cursor or a
// row that the change of the plain read moved for an issue without these nodes.
func TestThePlainTreeReadsAnIssueWithNoRequirementAsTheMergeBaseServerDid(t *testing.T) {
	t.Parallel()
	handler, issue := seedPlainCursorFixture(t)
	root := "/api/v2/issues/" + issue + "/tree"
	first := apitest.TreesRequest(t, handler, root, false)
	page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, first)
	body := first.Body.String()
	if page.Documents != nil && page.Documents.Spec != nil {
		body = strings.ReplaceAll(body, *page.Documents.Spec, "SPEC")
	}
	if got := plainCursorDigest(body); got != mergeBaseFirstPageDigest {
		t.Errorf("the first page has digest %s, want the merge base's %s:\n%s", got, mergeBaseFirstPageDigest, body)
	}
	if page.Cursor == nil || *page.Cursor != mergeBaseCursor {
		t.Errorf("the first page's cursor is %v, want the merge base's %s", page.Cursor, mergeBaseCursor)
	}
	second := apitest.TreesRequest(t, handler, root+"?"+url.Values{"cursor": {mergeBaseCursor}}.Encode(), false)
	if got := plainCursorDigest(second.Body.String()); got != mergeBaseSecondPageDigest {
		t.Errorf("the merge base's cursor reads a page with digest %s, want %s:\n%s", got, mergeBaseSecondPageDigest, second.Body.String())
	}
}
