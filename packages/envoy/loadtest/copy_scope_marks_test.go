package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEachReplicaKeepsItsCommentScopeMarks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SCM", 1)
	var spec, notes, issueComment string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'SCM-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select id::text from comments where issue_key = 'SCM-1'`).Scan(&issueComment); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SCM', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	t.Run("write document comment", func(t *testing.T) {
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/artifacts/"+notes+"/comments", `{"body":"A comment owned by the document."}`)
	})
	var documentComment string
	if err := database.Pool.QueryRow(ctx, `select id::text from comments where artifact_id = $1`, notes).Scan(&documentComment); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SCM', 'sealed', 'sealed.md', 'doc', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}
	if tag, err := database.Pool.Exec(ctx, `update graph_nodes set visibility = 'author' where kind = 'artifact'
		and id = (select ref_key from artifacts where slug = 'sealed')`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reserve a document's node: %d rows, %v", tag.RowsAffected(), err)
	}
	var marking string
	if err := database.Pool.QueryRow(ctx, `select string_agg(pg_get_functiondef(oid), ';') from pg_proc
		where proname in ('comment_list_mark_document', 'comment_list_mark_below')`).Scan(&marking); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create or replace function public.comment_list_mark_document(document uuid, spec_of text) returns void language plpgsql as
			$$ begin raise exception 'the copy looked for the comments that read document %', document; end $$;
		create or replace function public.comment_list_mark_below(items uuid[]) returns void language plpgsql as
			$$ begin raise exception 'the copy looked for the comments that read items %', items; end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, marking); err != nil {
		t.Fatal(err)
	}
	var off []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(tgname::text order by tgname), '{}') from pg_trigger
		where tgname like '%scope_marks%' and tgenabled <> 'A'`).Scan(&off); err != nil {
		t.Fatal(err)
	}
	if len(off) > 0 {
		t.Fatalf("the copy left the triggers %v in another mode than ENABLE ALWAYS, which the comment lists' storage needs", off)
	}
	handler := newCopyTestServer(t, database)
	type commentList struct {
		owner, comment, document, target, etag string
		watermark                              int64
	}
	lists := []commentList{
		{owner: "SCM-1", comment: issueComment, document: spec, target: "/api/v1/issues/SCM-1/comments"},
		{owner: notes, comment: documentComment, document: notes, target: "/api/v1/artifacts/" + notes + "/comments"},
		{owner: "SCM-2", comment: copyReplicaUUID(issueComment, 1), document: copyReplicaUUID(spec, 1), target: "/api/v1/issues/SCM-2/comments"},
		{owner: copyReplicaUUID(notes, 1), comment: copyReplicaUUID(documentComment, 1), document: copyReplicaUUID(notes, 1), target: "/api/v1/artifacts/" + copyReplicaUUID(notes, 1) + "/comments"},
	}
	read := func(list commentList, etag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, list.target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("If-None-Match", etag)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("GET %s with validator %q: status %d, want %d: %s", list.target, etag, response.Code, status, response.Body.String())
		}
		if response.Header().Get("ETag") == "" {
			t.Fatalf("GET %s returned no validator", list.target)
		}
		if status == http.StatusOK {
			var rows []struct {
				ID               string  `json:"id"`
				QuestionDocument *string `json:"question_document"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].ID != list.comment {
				t.Fatalf("GET %s: want comment %s, got %s", list.target, list.comment, response.Body.String())
			}
			document := ""
			if rows[0].QuestionDocument != nil {
				document = *rows[0].QuestionDocument
			}
			if document != list.document {
				t.Fatalf("GET %s: comment %s names document %q, want %q", list.target, list.comment, document, list.document)
			}
		}
		return response
	}
	marked := func(list commentList) int64 {
		t.Helper()
		var watermark, mark int64
		var sameWrite bool
		if err := database.Pool.QueryRow(ctx, `
			select w.seq, m.seq, w.xmin = m.xmin
			from comment_watermarks w join comment_list_marks m
			  on m.issue_key is not distinct from w.issue_key
			 and m.artifact_id is not distinct from w.artifact_id
			where coalesce(w.issue_key, w.artifact_id::text) = $1 and m.comment_id = $2
		`, list.owner, list.comment).Scan(&watermark, &mark, &sameWrite); err != nil {
			t.Fatalf("read %s's copied mark: %v", list.owner, err)
		}
		if watermark <= 0 || mark != watermark || !sameWrite {
			t.Fatalf("%s: watermark %d, comment mark %d, same transaction %t; want a positive watermark and matching mark from one transaction", list.owner, watermark, mark, sameWrite)
		}
		return watermark
	}
	for index := range lists {
		list := &lists[index]
		list.watermark = marked(*list)
		list.etag = read(*list, "", http.StatusOK).Header().Get("ETag")
		read(*list, list.etag, http.StatusNotModified)
	}
	if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = false where id = $1`, copyReplicaUUID(spec, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update artifacts set slug = 'renamed-notes' where id = $1`, copyReplicaUUID(notes, 1)); err != nil {
		t.Fatal(err)
	}
	for index, list := range lists {
		if index < 2 {
			if now := marked(list); now != list.watermark {
				t.Fatalf("writing the replica moved source %s's watermark from %d to %d", list.owner, list.watermark, now)
			}
			read(list, list.etag, http.StatusNotModified)
			continue
		}
		if now := marked(list); now <= list.watermark {
			t.Fatalf("changing the replica's document left %s's watermark at %d, want past %d", list.owner, now, list.watermark)
		}
		if index == 2 {
			list.document = ""
		}
		etag := read(list, list.etag, http.StatusOK).Header().Get("ETag")
		if etag == list.etag {
			t.Fatalf("changing the replica's document kept %s's validator %s", list.owner, etag)
		}
		read(list, etag, http.StatusNotModified)
		lists[index] = list
		lists[index].etag = etag
	}
	if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = true where id = $1`, copyReplicaUUID(spec, 1)); err != nil {
		t.Fatal(err)
	}
	lists[2].document = copyReplicaUUID(spec, 1)
	read(lists[2], lists[2].etag, http.StatusOK)
}
