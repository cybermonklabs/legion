//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func require304(t *testing.T, s testserver.ConditionalQuestionMapServer, login, kind, id, tag, what string) {
	t.Helper()
	res, statements := s.Poll(t, login, kind, id, tag)
	if res.Code != http.StatusNotModified {
		t.Fatalf("%s: status=%d body=%s, want 304", what, res.Code, res.Body.String())
	}
	if res.Body.Len() != 0 {
		t.Errorf("%s: 304 body=%q, want empty", what, res.Body.String())
	}
	if got := res.Header().Get("ETag"); got != tag {
		t.Errorf("%s: 304 ETag=%q, want %q", what, got, tag)
	}
	statements = withoutViewerResolves(t, statements, 1)
	if len(statements) != 1 {
		t.Fatalf("%s: 304 ran %d statements beside access, want one revision read: %+v", what, len(statements), statements)
	}
	requireRevisionOnlySQL(t, s.Database, statements[0].SQL, what)
	if got := res.Header().Get("Cache-Control"); got != api.TaggedAnswerCacheControlForTest {
		t.Errorf("%s: 304 Cache-Control=%q, want %q", what, got, api.TaggedAnswerCacheControlForTest)
	}
	if !variesOnCookie(res.Header()) {
		t.Errorf("%s: 304 Vary=%q missing Cookie", what, res.Header().Values("Vary"))
	}
}

func requireRevisionOnlySQL(t *testing.T, db *store.Store, sql, what string) {
	t.Helper()
	conn, err := db.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("%s: acquire connection to explain 304 SQL: %v", what, err)
	}
	defer conn.Release()
	results, err := conn.Conn().PgConn().Exec(context.Background(), "explain (generic_plan, format json) "+sql).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("%s: explain 304 SQL: %d results, error %v\n%s", what, len(results), err, sql)
	}
	scans := explaintest.Scans(t, explaintest.OnePlan(t, results[0].Rows[0][0]))
	want := map[string]bool{
		"question_document_revisions": false,
		"question_owner_revisions":    false,
		"question_project_revisions":  false,
	}
	for _, scan := range scans {
		if _, allowed := want[scan.Relation]; !allowed {
			t.Errorf("%s: 304 SQL scanned relation %q, want only question_document_revisions, question_owner_revisions or question_project_revisions: %s",
				what, scan.Relation, strings.Join(strings.Fields(sql), " "))
		} else {
			want[scan.Relation] = true
		}
	}
	for relation, scanned := range want {
		if !scanned {
			t.Errorf("%s: 304 SQL did not read revision relation %q: %s", what, relation, strings.Join(strings.Fields(sql), " "))
		}
	}
}

func requireFreshTag(t *testing.T, s testserver.ConditionalQuestionMapServer, login, kind, id, what string) (string, questionMapAnswer) {
	t.Helper()
	res, _ := s.Poll(t, login, kind, id)
	if res.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, res.Code, res.Body.String())
	}
	etag := res.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("%s: no ETag, want one", what)
	}
	return etag, apitest.DecodeBody[questionMapAnswer](t, res)
}

func requireInvalidatedMatchesNoTag(t *testing.T, s testserver.ConditionalQuestionMapServer, login, kind, id, oldTag, what string, wantStatus int, want questionMapAnswer, before *questionMapAnswer, wantETag bool) string {
	t.Helper()
	if before != nil && before.Document == want.Document && slices.Equal(before.Questions, want.Questions) {
		t.Fatalf("%s: expected map %+v must differ from the retained before-map %+v", what, want, *before)
	}
	withTag, _ := s.Poll(t, login, kind, id, oldTag)
	noTag, _ := s.Poll(t, login, kind, id)
	for _, read := range []struct {
		name string
		res  *httptest.ResponseRecorder
	}{{"with old tag", withTag}, {"without tag", noTag}} {
		if read.res.Code != wantStatus {
			t.Fatalf("%s %s: status=%d body=%s, want %d", what, read.name, read.res.Code, read.res.Body.String(), wantStatus)
		}
		switch wantStatus {
		case http.StatusOK:
			requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, read.res), want, what+" "+read.name)
		case http.StatusNotFound:
			if code := apitest.ResponseCode(t, read.res); code != "NOT_FOUND" {
				t.Fatalf("%s %s: code=%q body=%s, want NOT_FOUND", what, read.name, code, read.res.Body.String())
			}
		}
		if tag := read.res.Header().Get("ETag"); (tag != "") != wantETag {
			t.Fatalf("%s %s: ETag=%q, want ETag present=%t", what, read.name, tag, wantETag)
		}
	}
	if withTag.Body.String() != noTag.Body.String() {
		t.Fatalf("%s: with old tag body=%s, without tag body=%s", what, withTag.Body.String(), noTag.Body.String())
	}
	newTag := withTag.Header().Get("ETag")
	if wantETag {
		require304(t, s, login, kind, id, newTag, what+" (re-poll with new tag)")
	}
	return newTag
}

func requireQuestionMap(t *testing.T, got, want questionMapAnswer, what string) {
	t.Helper()
	if got.Document != want.Document || !slices.Equal(got.Questions, want.Questions) {
		t.Fatalf("%s: map=%+v, want %+v", what, got, want)
	}
}

func qmIssueMap(document, issue string, blockAsks ...string) questionMapAnswer {
	answer := questionMapAnswer{Document: document, Questions: []questionMapEntry{}}
	for index := 0; index < len(blockAsks); index += 2 {
		answer.Questions = append(answer.Questions, questionMapEntry{
			BlockID: blockAsks[index], Ask: blockAsks[index+1], Reference: "dispatch://" + issue + "/ask/" + blockAsks[index+1],
		})
	}
	slices.SortFunc(answer.Questions, func(left, right questionMapEntry) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	return answer
}

func qmSeedBlockAndCopyTuple(t *testing.T, db *store.Store, artifactID, blockID, blockType, nodeAddr, sourceAskID string, asserted bool) {
	t.Helper()
	apitest.SeedExec(t, db, "block graph_node "+nodeAddr, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0)
		on conflict (kind, id) do nothing
	`, nodeAddr)
	apitest.SeedExec(t, db, "document_blocks "+blockID, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, $2, $4, $3, 'sha', 'excerpt', 1, now(), 'block', $4)
		on conflict (artifact_id, block_id) do update
		set type = excluded.type, node_kind = excluded.node_kind, node_address = excluded.node_address
	`, artifactID, blockID, blockType, nodeAddr)
	apitest.SeedExec(t, db, "copied_from tuple "+nodeAddr, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, $3)
	`, nodeAddr, sourceAskID, asserted)
}

func qmNewDocument(t *testing.T, handler http.Handler, db *store.Store, issueKey, label string) string {
	t.Helper()
	name := fmt.Sprintf("%s-%s.md", label, uuid.NewString()[:8])
	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"content": "# " + label + "\n", "name": name,
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload document %s on %s: status=%d body=%s", name, issueKey, upload.Code, upload.Body.String())
	}
	docID := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload).Artifact.ID
	testserver.AwaitSettled(t, db, docID)
	return docID
}

func TestAQuestionMapPollAnswers304UntilAnInputChanges(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{BuildCommit: "build-v1"})
	db := srv.Database
	handler := srv.Handler

	issue := testserver.QmCreateIssue(t, handler, db, "QMC1", "Conditional map primary", "# Spec\n\n"+apitest.QuestionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	apitest.AwaitIndexedAskBlock(t, handler, specID, "q1", "First question?")
	askQ1 := apitest.BlockAskID(t, handler, issue.Key, "q1")

	copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
	apitest.QmInsertVersion(t, db, copyDoc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "First question?"))
	copyDocRef := apitest.QmArtifactRefKey(t, db, copyDoc)
	copyBlockAddr := copyDocRef + "#cq1"
	qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", copyBlockAddr, askQ1, true)

	chain := replyChain(t, db, issue.Key, "", 3)
	askReplyComment := uuid.NewString()
	apitest.SeedExec(t, db, "comment replying to ask", `
		insert into comments (id, issue_key, author, body, ask_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'About #q1', $3::uuid)
	`, askReplyComment, issue.Key, askQ1)
	issueMsg := uuid.NewString()
	apitest.SeedExec(t, db, "issue message", `
		insert into messages (id, issue_key, author, body)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Message noting #q1')
	`, issueMsg, issue.Key)

	t.Run("all source shapes answer 304 from one revision statement", func(t *testing.T) {
		shapes := []struct{ name, kind, id string }{
			{"artifact", "artifact", specID},
			{"artifact with copy", "artifact", copyDoc},
			{"ask", "ask", askQ1},
			{"comment depth 0", "comment", chain[0]},
			{"comment depth 3", "comment", chain[3]},
			{"comment replying to ask", "comment", askReplyComment},
			{"issue message", "message", issueMsg},
		}
		for _, sh := range shapes {
			tag, _ := requireFreshTag(t, srv, "alice", sh.kind, sh.id, sh.name)
			require304(t, srv, "alice", sh.kind, sh.id, tag, sh.name)
		}
	})

	t.Run("changed inputs invalidate the tag to match a tagless read", func(t *testing.T) {
		wantQ1 := qmIssueMap(specID, issue.Key, "q1", askQ1)
		askQ2 := uuid.NewString()
		apitest.SeedExec(t, db, "block ask q2", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Second question?', $3::uuid, 'q2')
		`, askQ2, issue.Key, specID)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, askQ2)
		tag, before := requireFreshTag(t, srv, "alice", "artifact", specID, "before new version")
		requireQuestionMap(t, before, wantQ1, "before new version")
		apitest.QmInsertVersion(t, db, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "First question?")+"\n"+apitest.QuestionBlockText("q2", "Second question?"))
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "new version of document", http.StatusOK, qmIssueMap(specID, issue.Key, "q1", askQ1, "q2", askQ2), &before, true)

		tag, before = requireFreshTag(t, srv, "alice", "artifact", specID, "before question text version")
		apitest.QmInsertVersion(t, db, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Reworded via version?"))
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "question text via new version", http.StatusOK, wantQ1, &before, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before PATCH ask question")
		patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+askQ1, map[string]any{"question": "Reworded via PATCH?"}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("PATCH ask question: status=%d body=%s", patched.Code, patched.Body.String())
		}
		testserver.AwaitSettledDocuments(t, db)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "PATCH ask question", http.StatusOK, wantQ1, nil, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before answer block ask")
		readAsk := testserver.ReadBlockAsk(t, handler, askQ1)
		ans := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askQ1+"/state", map[string]any{
			"state": "answered", "text": "Option A.", "expected_edited_at": readAsk.EditedAt,
		}, "alice")
		if ans.Code != http.StatusOK {
			t.Fatalf("answer block ask: status=%d body=%s", ans.Code, ans.Body.String())
		}
		testserver.AwaitSettledDocuments(t, db)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "block ask answered", http.StatusOK, wantQ1, nil, true)

		askQRes := uuid.NewString()
		apitest.QmInsertVersion(t, db, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Reworded via PATCH?")+"\n"+apitest.QuestionBlockText("qres", "Resolve me?"))
		apitest.SeedExec(t, db, "block ask qres", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Resolve me?', $3::uuid, 'qres')
		`, askQRes, issue.Key, specID)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, askQRes)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before resolve block ask")
		resAsk := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askQRes+"/state", map[string]any{
			"state": "resolved", "reason": "No longer needed.",
		}, "alice")
		if resAsk.Code != http.StatusOK {
			t.Fatalf("resolve block ask: status=%d body=%s", resAsk.Code, resAsk.Body.String())
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "block ask resolved", http.StatusOK, qmIssueMap(specID, issue.Key, "q1", askQ1, "qres", askQRes), nil, true)

		freeAsk := uuid.NewString()
		apitest.SeedExec(t, db, "free ask", `
			insert into asks (id, issue_key, author, question)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Moved?')
		`, freeAsk, issue.Key)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, freeAsk)
		apitest.QmInsertVersion(t, db, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Reworded via PATCH?")+"\n"+apitest.QuestionBlockText("qmove", "Moved?"))
		tag, before = requireFreshTag(t, srv, "alice", "artifact", specID, "before ask moved into block")
		facts.ExecItems(t, db.Pool, `update asks set block_artifact_id = $1::uuid, block_id = 'qmove' where id = $2::uuid`, specID, freeAsk)
		withMoved := qmIssueMap(specID, issue.Key, "q1", askQ1, "qmove", freeAsk)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "ask moved into block", http.StatusOK, withMoved, &before, true)
		facts.ExecItems(t, db.Pool, `update asks set block_artifact_id = null, block_id = null where id = $1::uuid`, freeAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "ask moved out of block", http.StatusOK, wantQ1, &withMoved, true)

		apitest.QmInsertVersion(t, db, copyDoc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "First?")+"\n"+apitest.QuestionBlockText("cq2", "Second?"))
		copyAddr2 := copyDocRef + "#cq2"
		tag, before = requireFreshTag(t, srv, "alice", "artifact", copyDoc, "before copy tuple asserted")
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq2", "ask", copyAddr2, askQ1, true)
		withCopies := qmIssueMap(copyDoc, issue.Key, "cq1", askQ1, "cq2", askQ1)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "copy tuple asserted", http.StatusOK, withCopies, &before, true)
		apitest.SeedExec(t, db, "retract cq2 tuple", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)
		`, copyAddr2, askQ1)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "copy tuple retracted", http.StatusOK, qmIssueMap(copyDoc, issue.Key, "cq1", askQ1), &withCopies, true)

		renDoc := qmNewDocument(t, handler, db, issue.Key, "ren")
		apitest.QmInsertVersion(t, db, renDoc, "# RenCopy\n\n"+apitest.QuestionBlockText("rc1", "Copied ask?"))
		renAddr := apitest.QmArtifactRefKey(t, db, renDoc) + "#rc1"
		qmSeedBlockAndCopyTuple(t, db, renDoc, "rc1", "ask", renAddr, askQ1, true)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", renDoc, "before raw rename copying doc")
		apitest.SeedExec(t, db, "raw rename copying doc", `update artifacts set slug = 'ren-copy-after' where id = $1::uuid`, renDoc)
		renamedCopy := qmIssueMap(renDoc, issue.Key, "rc1", askQ1)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", renDoc, tag, "copying doc raw renamed", http.StatusOK, renamedCopy, nil, true)
		apitest.SeedExec(t, db, "retract tuple at stored address after rename", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)
		`, renAddr, askQ1)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", renDoc, tag, "tuple retracted at stored address after rename", http.StatusOK, qmIssueMap(renDoc, issue.Key), &renamedCopy, true)

		bidDoc := qmNewDocument(t, handler, db, issue.Key, "bid")
		apitest.QmInsertVersion(t, db, bidDoc, "# BidCopy\n\n"+apitest.QuestionBlockText("cb1", "Copied?"))
		bidAddr := apitest.QmArtifactRefKey(t, db, bidDoc) + "#cb1"
		qmSeedBlockAndCopyTuple(t, db, bidDoc, "cb1", "ask", bidAddr, askQ1, true)
		tag, before = requireFreshTag(t, srv, "alice", "artifact", bidDoc, "before block_id changed")
		apitest.SeedExec(t, db, "change copy block_id", `update document_blocks set block_id = 'cb1_renamed' where artifact_id = $1::uuid and block_id = 'cb1'`, bidDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", bidDoc, tag, "copy block_id changed", http.StatusOK, qmIssueMap(bidDoc, issue.Key), &before, true)

		ntDoc := qmNewDocument(t, handler, db, issue.Key, "nonask")
		apitest.QmInsertVersion(t, db, ntDoc, "# NonAskType\n\n"+apitest.QuestionBlockText("nt1", "Copied?"))
		ntAddr := apitest.QmArtifactRefKey(t, db, ntDoc) + "#nt1"
		qmSeedBlockAndCopyTuple(t, db, ntDoc, "nt1", "paragraph", ntAddr, askQ1, true)
		tag, beforeNT := requireFreshTag(t, srv, "alice", "artifact", ntDoc, "non-ask document_blocks row")
		requireQuestionMap(t, beforeNT, qmIssueMap(ntDoc, issue.Key, "nt1", askQ1), "non-ask document_blocks row")
		apitest.SeedExec(t, db, "delete non-ask document_blocks row", `delete from document_blocks where artifact_id = $1::uuid and block_id = 'nt1'`, ntDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", ntDoc, tag, "non-ask document_blocks row deleted", http.StatusOK, qmIssueMap(ntDoc, issue.Key), &beforeNT, true)

		srcDoc := qmNewDocument(t, handler, db, issue.Key, "src")
		apitest.QmInsertVersion(t, db, srcDoc, "# Src\n\n"+apitest.QuestionBlockText("sq1", "Source ask?"))
		srcAsk := uuid.NewString()
		apitest.SeedExec(t, db, "source ask", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Source ask?', $3::uuid, 'sq1')
		`, srcAsk, issue.Key, srcDoc)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, srcAsk)
		dstDoc := qmNewDocument(t, handler, db, issue.Key, "dst")
		apitest.QmInsertVersion(t, db, dstDoc, "# Dst\n\n"+apitest.QuestionBlockText("dq1", "Source ask?"))
		qmSeedBlockAndCopyTuple(t, db, dstDoc, "dq1", "ask", apitest.QmArtifactRefKey(t, db, dstDoc)+"#dq1", srcAsk, true)
		testserver.AwaitSettledDocuments(t, db)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", dstDoc, "before source ask answered")
		srcAskRead := testserver.ReadBlockAsk(t, handler, srcAsk)
		if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+srcAsk+"/state", map[string]any{
			"state": "answered", "text": "Yes.", "expected_edited_at": srcAskRead.EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer source ask: status=%d body=%s", r.Code, r.Body.String())
		}
		wantDestination := qmIssueMap(dstDoc, issue.Key, "dq1", srcAsk)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", dstDoc, tag, "copied ask source answered", http.StatusOK, wantDestination, nil, true)
		apitest.SeedExec(t, db, "raw rename source doc", `update artifacts set slug = 'src-doc-renamed' where id = $1::uuid`, srcDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", dstDoc, tag, "copied ask source document renamed", http.StatusOK, wantDestination, nil, true)

		altDoc := qmNewDocument(t, handler, db, issue.Key, "alt")
		apitest.QmInsertVersion(t, db, altDoc, "# Alt\n\n"+apitest.QuestionBlockText("aq1", "Alt?"))
		altChain := replyChain(t, db, issue.Key, altDoc, 1)
		movableReply := uuid.NewString()
		apitest.SeedExec(t, db, "movable reply", `
			insert into comments (id, issue_key, author, body, reply_to)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Reply', $3::uuid)
		`, movableReply, issue.Key, chain[0])
		tag, before = requireFreshTag(t, srv, "alice", "comment", movableReply, "before reply_to changed")
		apitest.SeedExec(t, db, "change reply_to", `update comments set reply_to = $1::uuid where id = $2::uuid`, altChain[0], movableReply)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", movableReply, tag, "comment reply_to changed", http.StatusOK, qmIssueMap(altDoc, issue.Key), &before, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before project_access insert")
		apitest.SeedExec(t, db, "insert project_access", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('QMC1', 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)
		`)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "project_access inserted", http.StatusOK, wantQ1, nil, true)
		apitest.SeedExec(t, db, "change project visibility", `update projects set visibility = 'private', owner = 'alice' where key = 'QMC1'`)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "project visibility changed", http.StatusOK, wantQ1, nil, true)
		apitest.SeedExec(t, db, "restore project visibility", `update projects set visibility = 'public' where key = 'QMC1'`)

		bobChainTag, _ := requireFreshTag(t, srv, "bob", "comment", chain[3], "bob comment depth 3 before middle reserved")
		apitest.QmSetNodeVisibility(t, db, graphstore.KindComment, chain[1], graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "comment", chain[3], bobChainTag, "middle comment reserved for author", http.StatusNotFound, questionMapAnswer{}, nil, false)
		apitest.QmSetNodeVisibility(t, db, graphstore.KindComment, chain[1], graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)

		issueSwap := testserver.QmCreateIssue(t, handler, db, "QMC1", "Swap primary", "# Spec A")
		otherSpec := qmNewDocument(t, handler, db, issueSwap.Key, "other-spec")
		apitest.QmInsertVersion(t, db, otherSpec, "# Spec B\n\n"+apitest.QuestionBlockText("sb1", "Spec B?"))
		swapBlockAsk := uuid.NewString()
		apitest.SeedExec(t, db, "ask on replacement spec", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Spec B?', $3::uuid, 'sb1')`, swapBlockAsk, issueSwap.Key, otherSpec)
		apitest.SeedAskOpenedEvent(t, db, issueSwap.Key, swapBlockAsk)
		swapMsg := uuid.NewString()
		apitest.SeedExec(t, db, "swap msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, swapMsg, issueSwap.Key)
		swapAsk := uuid.NewString()
		apitest.SeedExec(t, db, "swap docless ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'No doc?')`, swapAsk, issueSwap.Key)
		apitest.SeedAskOpenedEvent(t, db, issueSwap.Key, swapAsk)
		swapComment := uuid.NewString()
		apitest.SeedExec(t, db, "swap docless comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, swapComment, issueSwap.Key)
		tagMsg, beforeMsg := requireFreshTag(t, srv, "alice", "message", swapMsg, "swap msg before")
		tagAsk, beforeAsk := requireFreshTag(t, srv, "alice", "ask", swapAsk, "swap ask before")
		tagCmt, beforeCmt := requireFreshTag(t, srv, "alice", "comment", swapComment, "swap comment before")
		apitest.SeedExec(t, db, "unset old primary", `update artifacts set is_primary = false where id = $1::uuid`, issueSwap.PrimaryArtifactID)
		apitest.SeedExec(t, db, "set new primary", `update artifacts set is_primary = true where id = $1::uuid`, otherSpec)
		wantSwapped := qmIssueMap(otherSpec, issueSwap.Key, "sb1", swapBlockAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", swapMsg, tagMsg, "primary spec swapped (message)", http.StatusOK, wantSwapped, &beforeMsg, true)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "ask", swapAsk, tagAsk, "primary spec swapped (doc-less ask)", http.StatusOK, wantSwapped, &beforeAsk, true)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", swapComment, tagCmt, "primary spec swapped (doc-less comment)", http.StatusOK, wantSwapped, &beforeCmt, true)

		issueMoveFrom := testserver.QmCreateIssue(t, handler, db, "QMC1", "Move spec from", "# MoveFrom")
		issueMoveTo := testserver.QmCreateIssue(t, handler, db, "QMC1", "Move spec to", "# MoveTo")
		moveMsg := uuid.NewString()
		apitest.SeedExec(t, db, "moveMsg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, moveMsg, issueMoveFrom.Key)
		tagMoveMsg, _ := requireFreshTag(t, srv, "alice", "message", moveMsg, "move primary spec before")
		apitest.SeedExec(t, db, "unset target primary", `update artifacts set is_primary = false where id = $1::uuid`, issueMoveTo.PrimaryArtifactID)
		apitest.SeedExec(t, db, "move primary spec to other issue", `update artifacts set slug = 'moved-spec', issue_key = $1 where id = $2::uuid`, issueMoveTo.Key, issueMoveFrom.PrimaryArtifactID)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", moveMsg, tagMoveMsg, "primary spec moved to another issue", http.StatusNotFound, questionMapAnswer{}, nil, false)

		issueA := testserver.QmCreateIssue(t, handler, db, "QMC1", "Issue A", "# Spec A")
		issueB := testserver.QmCreateIssue(t, handler, db, "QMC1", "Issue B", "# Spec B")
		doclessAsk := uuid.NewString()
		apitest.SeedExec(t, db, "docless ask on A", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which issue?')`, doclessAsk, issueA.Key)
		apitest.SeedAskOpenedEvent(t, db, issueA.Key, doclessAsk)
		tagDocless, beforeDocless := requireFreshTag(t, srv, "alice", "ask", doclessAsk, "docless ask on A")
		requireQuestionMap(t, beforeDocless, qmIssueMap(issueA.PrimaryArtifactID, issueA.Key), "docless ask on A")
		apitest.SeedExec(t, db, "move docless ask A->B", `update asks set issue_key = $1 where id = $2::uuid`, issueB.Key, doclessAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "ask", doclessAsk, tagDocless, "docless ask moved A->B", http.StatusOK, qmIssueMap(issueB.PrimaryArtifactID, issueB.Key), &beforeDocless, true)

		issueDel := testserver.QmCreateIssue(t, handler, db, "QMC1", "Del spec", "# Del")
		delMsg := uuid.NewString()
		apitest.SeedExec(t, db, "delMsg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, delMsg, issueDel.Key)
		tagDelMsg, _ := requireFreshTag(t, srv, "alice", "message", delMsg, "before spec deleted")
		apitest.SeedExec(t, db, "delete spec doc_updates", `delete from doc_updates where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		apitest.SeedExec(t, db, "delete spec doc_snapshots", `delete from doc_snapshots where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		apitest.SeedExec(t, db, "delete spec blocks", `delete from document_blocks where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		apitest.SeedExec(t, db, "delete spec versions", `delete from artifact_versions where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		apitest.SeedExec(t, db, "delete spec artifact", `delete from artifacts where id = $1::uuid`, issueDel.PrimaryArtifactID)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", delMsg, tagDelMsg, "spec deleted under message", http.StatusNotFound, questionMapAnswer{}, nil, false)

		visDoc := qmNewDocument(t, handler, db, issue.Key, "vis")
		apitest.QmInsertVersion(t, db, visDoc, "# Vis\n\n"+apitest.QuestionBlockText("vq1", "Visible?"))
		visAsk := uuid.NewString()
		apitest.SeedExec(t, db, "vis ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Visible?', $3::uuid, 'vq1')`, visAsk, issue.Key, visDoc)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, visAsk)
		bobVisTag, beforeVis := requireFreshTag(t, srv, "bob", "artifact", visDoc, "bob before doc reserved")
		apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, apitest.QmArtifactRefKey(t, db, visDoc), graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", visDoc, bobVisTag, "document reserved for author", http.StatusOK, qmIssueMap(visDoc, issue.Key), &beforeVis, false)

		resDoc := qmNewDocument(t, handler, db, issue.Key, "res")
		apitest.QmInsertVersion(t, db, resDoc, "# ResAsk\n\n"+apitest.QuestionBlockText("rq1", "Secret?"))
		resAskID := uuid.NewString()
		apitest.SeedExec(t, db, "secret ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Secret?', $3::uuid, 'rq1')`, resAskID, issue.Key, resDoc)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, resAskID)
		bobPreResTag, beforeReserved := requireFreshTag(t, srv, "bob", "artifact", resDoc, "bob before ask reserved")
		apitest.QmSetNodeVisibility(t, db, graphstore.KindAsk, resAskID, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", resDoc, bobPreResTag, "bob after ask reserved", http.StatusOK, qmIssueMap(resDoc, issue.Key), &beforeReserved, true)
		aliceTag, authorMap := requireFreshTag(t, srv, "alice", "artifact", resDoc, "alice tag over reserved ask")
		requireQuestionMap(t, authorMap, qmIssueMap(resDoc, issue.Key, "rq1", resAskID), "author's reserved ask")
		require304(t, srv, "alice", "artifact", resDoc, aliceTag, "author reads with own tag")
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", resDoc, aliceTag, "other reader presents author's tag", http.StatusOK, qmIssueMap(resDoc, issue.Key), &authorMap, true)
		unprovedRes := srv.PollAsAgent(t, "artifact", resDoc, aliceTag)
		if unprovedRes.Code != http.StatusOK {
			t.Fatalf("unproved caller presenting author's tag: status=%d body=%s, want 200", unprovedRes.Code, unprovedRes.Body.String())
		}

		tagBuild1, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "build-v1 tag")
		srvBuild2 := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{Store: db, BuildCommit: "build-v2"})
		resBuild2, _ := srvBuild2.Poll(t, "alice", "artifact", specID, tagBuild1)
		if resBuild2.Code != http.StatusOK {
			t.Fatalf("build-v1 tag on build-v2 server: status=%d body=%s, want 200", resBuild2.Code, resBuild2.Body.String())
		}

		for _, tc := range []struct {
			name, rawJSON string
		}{
			{"anchor not-a-uuid", `"not-a-uuid"`},
			{"anchor json number 5", `5`},
		} {
			anchorDoc := qmNewDocument(t, handler, db, issue.Key, "anchor")
			apitest.QmInsertVersion(t, db, anchorDoc, "# WeirdAnchor\n\n"+apitest.QuestionBlockText("wa1", "Weird?"))
			waAsk := uuid.NewString()
			apitest.SeedExec(t, db, "block ask "+tc.name, `
				insert into asks (id, issue_key, author, question, block_artifact_id, block_id, anchor)
				values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Weird?', $3::uuid, 'wa1',
				        jsonb_build_object('artifact_id', $4::jsonb, 'mark_id', 'm1'))
			`, waAsk, issue.Key, anchorDoc, tc.rawJSON)
			apitest.SeedAskOpenedEvent(t, db, issue.Key, waAsk)
			testserver.AwaitSettledDocuments(t, db)
			tagBefore, _ := requireFreshTag(t, srv, "alice", "artifact", anchorDoc, "before answer "+tc.name)
			readWA := testserver.ReadBlockAsk(t, handler, waAsk)
			answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+waAsk+"/state", map[string]any{
				"state": "answered", "text": "Answered.", "expected_edited_at": readWA.EditedAt,
			}, "alice")
			if answered.Code != http.StatusOK {
				t.Fatalf("answer block ask (%s): status=%d body=%s, want 200", tc.name, answered.Code, answered.Body.String())
			}
			requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", anchorDoc, tagBefore, "answer block ask "+tc.name, http.StatusOK, qmIssueMap(anchorDoc, issue.Key, "wa1", waAsk), nil, true)
		}

		untouchedUpload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"content": "", "name": fmt.Sprintf("untouched-%s.md", uuid.NewString()[:8]),
		}, "alice")
		if untouchedUpload.Code != http.StatusCreated {
			t.Fatalf("upload untouched doc: status=%d body=%s", untouchedUpload.Code, untouchedUpload.Body.String())
		}
		untouchedDoc := apitest.DecodeBody[struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}](t, untouchedUpload).Artifact.ID
		testserver.AwaitSettled(t, db, untouchedDoc)
		tagRem, _ := requireFreshTag(t, srv, "alice", "artifact", untouchedDoc, "before DELETE untouched doc")
		removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+untouchedDoc, nil, "alice")
		if removed.Code != http.StatusOK && removed.Code != http.StatusNoContent {
			t.Fatalf("DELETE untouched artifact: status=%d body=%s", removed.Code, removed.Body.String())
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", untouchedDoc, tagRem, "DELETE untouched doc", http.StatusOK, qmIssueMap(untouchedDoc, issue.Key), nil, false)

		messageFrom := testserver.QmCreateIssue(t, handler, db, "QMC1", "Message from", "# Message from")
		messageTo := testserver.QmCreateIssue(t, handler, db, "QMC1", "Message to", "# Message to")
		movedMessage := uuid.NewString()
		apitest.SeedExec(t, db, "message before move", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which issue?')`, movedMessage, messageFrom.Key)
		movedMessageTag, beforeMovedMessage := requireFreshTag(t, srv, "alice", "message", movedMessage, "kind message before move")
		t.Run("2u message moved between issues", func(t *testing.T) {
			apitest.SeedExec(t, db, "move message between issues", `update comments set issue_key = $1 where id = $2::uuid`, messageTo.Key, movedMessage)
			requireInvalidatedMatchesNoTag(t, srv, "alice", "message", movedMessage, movedMessageTag, "2u kind message moved between issues", http.StatusOK, qmIssueMap(messageTo.PrimaryArtifactID, messageTo.Key), &beforeMovedMessage, true)
		})

		movedMessageTag, _ = requireFreshTag(t, srv, "alice", "message", movedMessage, "kind message before delete")
		t.Run("2v message deleted", func(t *testing.T) {
			apitest.SeedExec(t, db, "delete moved message", `delete from comments where id = $1::uuid`, movedMessage)
			requireInvalidatedMatchesNoTag(t, srv, "alice", "message", movedMessage, movedMessageTag, "2v kind message deleted", http.StatusNotFound, questionMapAnswer{}, nil, false)
		})
	})

	t.Run("non-input writes stay 304", func(t *testing.T) {
		issueStayA := testserver.QmCreateIssue(t, handler, db, "STAY1", "Stay A", "# Stay A\n\n"+apitest.QuestionBlockText("stay", "Keep this map?"))
		apitest.AwaitIndexedAskBlock(t, handler, issueStayA.PrimaryArtifactID, "stay", "Keep this map?")
		stayAsk := apitest.BlockAskID(t, handler, issueStayA.Key, "stay")
		wantStay := qmIssueMap(issueStayA.PrimaryArtifactID, issueStayA.Key, "stay", stayAsk)
		issueStayB := testserver.QmCreateIssue(t, handler, db, "STAY2", "Stay B", "# Stay B")

		unrelDocA := qmNewDocument(t, handler, db, issueStayA.Key, "unrel-a")
		unrelDocB := qmNewDocument(t, handler, db, issueStayB.Key, "unrel-b")
		otherDocA := qmNewDocument(t, handler, db, issueStayA.Key, "other-a")
		msgStayA := uuid.NewString()
		apitest.SeedExec(t, db, "msgStayA", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'a')`, msgStayA, issueStayA.Key)
		msgStayB := uuid.NewString()
		apitest.SeedExec(t, db, "msgStayB", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b')`, msgStayB, issueStayB.Key)

		tagSpecA, stayMap := requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other doc version")
		requireQuestionMap(t, stayMap, wantStay, "stay before unrelated writes")
		apitest.QmInsertVersion(t, db, otherDocA, "# Other\n\nUpdated.")
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "new version of unrelated doc of same issue")

		apitest.QmInsertVersion(t, db, otherDocA, "# Other\n\n"+apitest.QuestionBlockText("oq1", "Other?"))
		otherAskA := uuid.NewString()
		apitest.SeedExec(t, db, "other ask on otherDocA", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Other?', $3::uuid, 'oq1')
		`, otherAskA, issueStayA.Key, otherDocA)
		apitest.SeedAskOpenedEvent(t, db, issueStayA.Key, otherAskA)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other doc ask answered")
		if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+otherAskA+"/state", map[string]any{
			"state": "answered", "text": "Fine.", "expected_edited_at": testserver.ReadBlockAsk(t, handler, otherAskA).EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer otherAskA: status=%d body=%s", r.Code, r.Body.String())
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "answer of ask on unrelated doc of same issue")

		askOnB := uuid.NewString()
		apitest.QmInsertVersion(t, db, issueStayB.PrimaryArtifactID, "# Stay B\n\n"+apitest.QuestionBlockText("bq1", "B?"))
		apitest.SeedExec(t, db, "ask on B", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'B?', $3::uuid, 'bq1')
		`, askOnB, issueStayB.Key, issueStayB.PrimaryArtifactID)
		apitest.SeedAskOpenedEvent(t, db, issueStayB.Key, askOnB)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other issue ask answered")
		if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askOnB+"/state", map[string]any{
			"state": "answered", "text": "B.", "expected_edited_at": testserver.ReadBlockAsk(t, handler, askOnB).EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer askOnB: status=%d body=%s", r.Code, r.Body.String())
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "answer of ask on another issue")

		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other project access")
		apitest.SeedExec(t, db, "other project access", `insert into project_access (project_key, principal_kind, principal, added_by) values ('STAY2', 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)`)
		apitest.SeedExec(t, db, "other project visibility", `update projects set visibility = 'private', owner = 'alice' where key = 'STAY2'`)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "other project access & visibility")

		apitest.SeedPeople(t, db, "alice@example.com", "bob@example.com")
		apitest.SeedExec(t, db, "private project STAY1", `update projects set visibility = 'private', owner = 'alice' where key = 'STAY1'`)
		ctx := context.Background()
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, _, err := access.PutGroup(ctx, tx, api.ServerDepsForTest(srv.Served).Events, "stay1-team", "alice@example.com", []string{"bob@example.com"}, model.Actor{Kind: "user", ID: "alice@example.com"})
			return err
		}); err != nil {
			t.Fatalf("PutGroup add bob: %v", err)
		}
		apitest.SeedExec(t, db, "list stay1-team on STAY1", `insert into project_access (project_key, principal_kind, principal, added_by) values ('STAY1', 'group', 'stay1-team', '{"kind":"user","id":"alice@example.com"}'::jsonb)`)
		bobPrivTag, bobPrivMap := requireFreshTag(t, srv, "bob@example.com", "artifact", issueStayA.PrimaryArtifactID, "bob before PutGroup removal")
		requireQuestionMap(t, bobPrivMap, wantStay, "bob before PutGroup removal")
		aliceTag, aliceMap := requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "the owner before PutGroup removal")
		requireQuestionMap(t, aliceMap, wantStay, "the owner before PutGroup removal")
		bobMessageTag, bobMessageMap := requireFreshTag(t, srv, "bob@example.com", "message", msgStayA, "bob's source before PutGroup removal")
		requireQuestionMap(t, bobMessageMap, wantStay, "bob's source before PutGroup removal")
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, _, err := access.PutGroup(ctx, tx, api.ServerDepsForTest(srv.Served).Events, "stay1-team", "alice@example.com", []string{}, model.Actor{Kind: "user", ID: "alice@example.com"})
			return err
		}); err != nil {
			t.Fatalf("PutGroup remove bob: %v", err)
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, aliceTag, "the owner's tag after PutGroup removes another reader")
		gone := uuid.NewString()
		removed, _ := srv.Poll(t, "bob@example.com", "artifact", issueStayA.PrimaryArtifactID, bobPrivTag)
		missing, _ := srv.Poll(t, "bob@example.com", "artifact", gone, bobPrivTag)
		for _, read := range []struct {
			name, document string
			res            *httptest.ResponseRecorder
		}{{"removed reader", issueStayA.PrimaryArtifactID, removed}, {"missing document", gone, missing}} {
			if read.res.Code != http.StatusOK || read.res.Header().Get("ETag") != "" {
				t.Fatalf("%s: status=%d ETag=%q body=%s, want 200 with no ETag", read.name, read.res.Code, read.res.Header().Get("ETag"), read.res.Body.String())
			}
			requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, read.res), qmIssueMap(read.document, issueStayA.Key), read.name)
		}
		wantMissing := strings.ReplaceAll(missing.Body.String(), gone, issueStayA.PrimaryArtifactID)
		if removed.Body.String() != wantMissing {
			t.Fatalf("bob's tag of the private project's document after PutGroup removes him answers %s, want %s", removed.Body.String(), wantMissing)
		}
		requireInvalidatedMatchesNoTag(t, srv, "bob@example.com", "message", msgStayA, bobMessageTag, "removed reader's source", http.StatusNotFound, questionMapAnswer{}, nil, false)
		requireInvalidatedMatchesNoTag(t, srv, "bob@example.com", "message", gone, bobMessageTag, "missing source", http.StatusNotFound, questionMapAnswer{}, nil, false)

		movedDoc := qmNewDocument(t, handler, db, issueStayA.Key, "moved")
		tagUnrelA, _ := requireFreshTag(t, srv, "alice", "artifact", unrelDocA, "unrelDocA before non-primary move")
		tagUnrelB, _ := requireFreshTag(t, srv, "alice", "artifact", unrelDocB, "unrelDocB before non-primary move")
		tagMsgA, _ := requireFreshTag(t, srv, "alice", "message", msgStayA, "msgStayA before non-primary move")
		tagMsgB, _ := requireFreshTag(t, srv, "alice", "message", msgStayB, "msgStayB before non-primary move")
		tagMoved, _ := requireFreshTag(t, srv, "alice", "artifact", movedDoc, "movedDoc before non-primary move")
		apitest.SeedExec(t, db, "move non-primary doc A->B", `update artifacts set issue_key = $1 where id = $2::uuid`, issueStayB.Key, movedDoc)
		require304(t, srv, "alice", "artifact", unrelDocA, tagUnrelA, "unrelDocA after non-primary move")
		require304(t, srv, "alice", "artifact", unrelDocB, tagUnrelB, "unrelDocB after non-primary move")
		require304(t, srv, "alice", "message", msgStayA, tagMsgA, "msgStayA after non-primary move")
		require304(t, srv, "alice", "message", msgStayB, tagMsgB, "msgStayB after non-primary move")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", movedDoc, tagMoved, "moved non-primary doc own map", http.StatusOK, qmIssueMap(movedDoc, issueStayB.Key), nil, true)

		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "before non-WHEN writes")
		apitest.SeedExec(t, db, "update artifact name", `update artifacts set name = 'Renamed Display Name' where id = $1::uuid`, issueStayA.PrimaryArtifactID)
		delMarkComment := uuid.NewString()
		apitest.SeedExec(t, db, "insert comment for delete mark", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'hello')`, delMarkComment, issueStayA.Key)
		apitest.SeedExec(t, db, "mark comment deleted", `update comments set body = '', deleted_at = now() where id = $1::uuid`, delMarkComment)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "document name write and delete mark on comment")
		specARef := apitest.QmArtifactRefKey(t, db, issueStayA.PrimaryArtifactID)
		apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, specARef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "before made_by on project-visible node")
		apitest.SeedExec(t, db, "change made_by on non-author node", `
			update graph_nodes set made_by = '{"kind":"user","id":"bob"}'::jsonb
			where kind = 'artifact' and id = $1
		`, specARef)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "made_by on non-author node")
		apitest.SeedExec(t, db, "restore the visibility of both projects", `update projects set visibility = 'public' where key in ('STAY1', 'STAY2')`)
	})

	t.Run("ineligible shapes answer with no ETag", func(t *testing.T) {
		requireNoETag := func(res *httptest.ResponseRecorder, wantCode int, what string) {
			t.Helper()
			if res.Code != wantCode {
				t.Fatalf("%s: status=%d body=%s, want %d", what, res.Code, res.Body.String(), wantCode)
			}
			if got := res.Header().Get("ETag"); got != "" {
				t.Errorf("%s: ETag=%q, want none", what, got)
			}
		}

		res, _ := srv.Poll(t, "alice", "artifact", specID[:8])
		requireNoETag(res, http.StatusOK, "prefix id")

		olDoc := qmNewDocument(t, handler, db, issue.Key, "opening-line")
		apitest.QmInsertVersion(t, db, olDoc, fmt.Sprintf("# OL\n\n:::ask{#ol1 copied_from=%q}\nCopied?\n:::\n", askQ1))
		res, _ = srv.Poll(t, "alice", "artifact", olDoc)
		requireNoETag(res, http.StatusOK, "opening-line-only copy")

		unbIssue := testserver.QmCreateIssue(t, handler, db, "QMC1", "Unbacked dest", "# Dest")
		unbSrcDoc := qmNewDocument(t, handler, db, issue.Key, "unb-src")
		unbAsk := uuid.NewString()
		apitest.SeedExec(t, db, "unbAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Unb?', $3::uuid, 'uq1')`, unbAsk, issue.Key, unbSrcDoc)
		unbCopyDoc := qmNewDocument(t, handler, db, issue.Key, "unb-copy")
		apitest.QmInsertVersion(t, db, unbCopyDoc, "# UnbCopy\n\n"+apitest.QuestionBlockText("uc1", "Unb?"))
		qmSeedBlockAndCopyTuple(t, db, unbCopyDoc, "uc1", "ask", apitest.QmArtifactRefKey(t, db, unbCopyDoc)+"#uc1", unbAsk, true)
		tagBeforeMove, _ := requireFreshTag(t, srv, "alice", "artifact", unbCopyDoc, "copy before source ask moved off doc")
		facts.ExecItems(t, db.Pool, `update asks set block_artifact_id = null, block_id = null, issue_key = $1 where id = $2::uuid`, unbIssue.Key, unbAsk)
		res, _ = srv.Poll(t, "alice", "artifact", unbCopyDoc, tagBeforeMove)
		requireNoETag(res, http.StatusOK, "copy with docless source ask (with prior tag)")
		ans := apitest.DecodeBody[questionMapAnswer](t, res)
		if len(ans.Questions) != 1 || ans.Questions[0].Ask != unbAsk {
			t.Fatalf("docless source ask copy should still show, got %+v", ans)
		}
		res, _ = srv.Poll(t, "alice", "artifact", unbCopyDoc)
		requireNoETag(res, http.StatusOK, "copy with docless source ask (no tag)")

		missingAskID := uuid.NewString()
		missDoc := qmNewDocument(t, handler, db, issue.Key, "miss")
		apitest.QmInsertVersion(t, db, missDoc, "# Miss\n\n"+apitest.QuestionBlockText("mc1", "Missing?"))
		qmSeedBlockAndCopyTuple(t, db, missDoc, "mc1", "ask", apitest.QmArtifactRefKey(t, db, missDoc)+"#mc1", missingAskID, true)
		res, _ = srv.Poll(t, "alice", "artifact", missDoc)
		requireNoETag(res, http.StatusOK, "copy naming missing ask")
		if got := apitest.DecodeBody[questionMapAnswer](t, res); len(got.Questions) != 0 {
			t.Fatalf("missing copy ask should not appear, got %+v", got)
		}
		apitest.SeedExec(t, db, "insert previously missing ask", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Now exists?', $3::uuid, 'mq1')
		`, missingAskID, issue.Key, specID)
		restoredTag, restoredMap := requireFreshTag(t, srv, "alice", "artifact", missDoc, "after missing ask inserted")
		if len(restoredMap.Questions) != 1 || restoredMap.Questions[0].Ask != missingAskID {
			t.Fatalf("restored copy ask missing from map: %+v", restoredMap)
		}
		require304(t, srv, "alice", "artifact", missDoc, restoredTag, "restored copy ask 304")

		issueXA := testserver.QmCreateIssue(t, handler, db, "QMC1", "Cross A", "# XA")
		issueXB := testserver.QmCreateIssue(t, handler, db, "QMC1", "Cross B", "# XB")
		xAsk := uuid.NewString()
		apitest.SeedExec(t, db, "xAsk on XA", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Cross?')`, xAsk, issueXA.Key)
		xComment := uuid.NewString()
		apitest.SeedExec(t, db, "xComment on XA replying to xAsk", `insert into comments (id, issue_key, author, body, ask_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Reply', $3::uuid)`, xComment, issueXA.Key, xAsk)
		xTagBefore, _ := requireFreshTag(t, srv, "alice", "comment", xComment, "cross-owner ask comment before move")
		apitest.SeedExec(t, db, "move xAsk XA->XB", `update asks set issue_key = $1 where id = $2::uuid`, issueXB.Key, xAsk)
		res, _ = srv.Poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment with old tag")
		res, _ = srv.Poll(t, "alice", "comment", xComment)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment with no tag")
		facts.ExecItems(t, db.Pool, `update asks set anchor = jsonb_build_object('artifact_id', $1::text, 'mark_id', 'm1') where id = $2::uuid`, issueXB.PrimaryArtifactID, xAsk)
		res, _ = srv.Poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment after anchor on B")
		bComment := uuid.NewString()
		apitest.SeedExec(t, db, "insert B comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b')`, bComment, issueXB.Key)
		apitest.SeedExec(t, db, "delete B comment", `delete from comments where id = $1::uuid`, bComment)
		res, _ = srv.Poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment after B comment deleted")

		parentOnB := uuid.NewString()
		apitest.SeedExec(t, db, "parent comment on XB", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'parent B')`, parentOnB, issueXB.Key)
		childOnA := uuid.NewString()
		apitest.SeedExec(t, db, "child comment on XA", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'child A')`, childOnA, issueXA.Key)
		xReplyTag, _ := requireFreshTag(t, srv, "alice", "comment", childOnA, "cross-owner reply before reparent")
		apitest.SeedExec(t, db, "reparent childOnA to parentOnB", `update comments set reply_to = $1::uuid where id = $2::uuid`, parentOnB, childOnA)
		res, _ = srv.Poll(t, "alice", "comment", childOnA, xReplyTag)
		requireNoETag(res, http.StatusOK, "cross-owner reply_to with old tag")
		bComment2 := uuid.NewString()
		apitest.SeedExec(t, db, "insert B comment 2", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b2')`, bComment2, issueXB.Key)
		apitest.SeedExec(t, db, "delete B comment 2", `delete from comments where id = $1::uuid`, bComment2)
		res, _ = srv.Poll(t, "alice", "comment", childOnA, xReplyTag)
		requireNoETag(res, http.StatusOK, "cross-owner reply_to after B comment deleted")

		res, _ = srv.Poll(t, "alice", "message", uuid.NewString())
		requireNoETag(res, http.StatusNotFound, "404 unknown message")

		v1Tag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "v1 tag for v2 check")
		res, _ = srv.PollPath(t, "alice", "/api/v2/asks?source=artifact:"+specID, v1Tag)
		requireNoETag(res, http.StatusOK, "GET /api/v2/asks?source= with v1 tag")
		v2Page := apitest.DecodeBody[struct {
			Items []struct {
				ID              string `json:"id"`
				ScopeArtifactID string `json:"scope_artifact_id"`
			} `json:"items"`
		}](t, res)
		if len(v2Page.Items) == 0 {
			t.Fatalf("GET /api/v2/asks?source= returned no asks, want map asks")
		}
		for _, item := range v2Page.Items {
			if item.ScopeArtifactID != specID {
				t.Errorf("GET /api/v2/asks?source= item %s scope_artifact_id = %q, want %q", item.ID, item.ScopeArtifactID, specID)
			}
		}

		ansReq := httptest.NewRequest(http.MethodGet, "/api/v2/agents/sess-qm-1/answers", nil)
		ansReq.Header.Set("Authorization", "Bearer agent-token")
		ansReq.Header.Set("If-None-Match", v1Tag)
		ansRec := httptest.NewRecorder()
		handler.ServeHTTP(ansRec, ansReq)
		requireNoETag(ansRec, http.StatusOK, "GET /api/v2/agents/{session_id}/answers with question-map tag")
	})
}

func TestAQuestionMapsTagIsReadInTheSnapshotOfItsBody(t *testing.T) {
	t.Parallel()
	harness := newQuestionMapSnapshotHarness(t)
	srv := harness.srv
	db := srv.Database
	handler := srv.Handler
	pauseDuringRead := func(t *testing.T, hook *func(), login, kind, id string, mutate func()) *httptest.ResponseRecorder {
		t.Helper()
		return harness.pause(t, hook, func() *httptest.ResponseRecorder {
			res, _ := srv.Poll(t, login, kind, id)
			return res
		}, mutate)
	}

	t.Run("between scope and map: new version of document", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Snap version", "# V1")
		apitest.QmInsertVersion(t, db, issue.PrimaryArtifactID, "# V1\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
		ask1 := uuid.NewString()
		apitest.SeedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
		ask2 := uuid.NewString()
		apitest.SeedExec(t, db, "ask2", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q2?', $3::uuid, 'q2')`, ask2, issue.Key, issue.PrimaryArtifactID)
		msg := uuid.NewString()
		apitest.SeedExec(t, db, "msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, msg, issue.Key)

		res := pauseDuringRead(t, &harness.hooks.AfterScope, "alice", "message", msg, func() {
			apitest.QmInsertVersion(t, db, issue.PrimaryArtifactID, "# V2\n\n"+apitest.QuestionBlockText("q1", "Q1?")+"\n"+apitest.QuestionBlockText("q2", "Q2?"))
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		got := apitest.DecodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, got, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "paused snapshot V1")
		tag := res.Header().Get("ETag")
		if tag == "" {
			t.Fatalf("paused read returned no ETag")
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", msg, tag, "tag from snapshot V1 must not 304 after V2", http.StatusOK, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1, "q2", ask2), &got, true)
	})

	for _, kind := range []string{"message", "comment"} {
		t.Run("between scope and map: doc reserved under "+kind, func(t *testing.T) {
			issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Snap vis "+kind, "# Vis")
			apitest.QmInsertVersion(t, db, issue.PrimaryArtifactID, "# Vis\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
			ask1 := uuid.NewString()
			apitest.SeedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
			srcID := uuid.NewString()
			if kind == "message" {
				apitest.SeedExec(t, db, "msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, srcID, issue.Key)
			} else {
				apitest.SeedExec(t, db, "cmt", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, srcID, issue.Key)
			}
			refKey := apitest.QmArtifactRefKey(t, db, issue.PrimaryArtifactID)

			res := pauseDuringRead(t, &harness.hooks.AfterScope, "bob", kind, srcID, func() {
				apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
			})
			if res.Code != http.StatusOK {
				t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
			}
			got := apitest.DecodeBody[questionMapAnswer](t, res)
			requireQuestionMap(t, got, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "paused read before reservation")
			tag := res.Header().Get("ETag")
			requireInvalidatedMatchesNoTag(t, srv, "bob", kind, srcID, tag, "tag before reservation must answer 404 after reservation", http.StatusNotFound, questionMapAnswer{}, nil, false)
		})
	}

	t.Run("between scope and map: reply chain changed", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Snap reply", "# Spec")
		otherDoc := qmNewDocument(t, handler, db, issue.Key, "other")
		rootSpec := uuid.NewString()
		apitest.SeedExec(t, db, "rootSpec", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'r1')`, rootSpec, issue.Key)
		rootOther := uuid.NewString()
		apitest.SeedExec(t, db, "rootOther", `insert into comments (id, issue_key, author, body, anchor) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'r2', jsonb_build_object('artifact_id', $3::text))`, rootOther, issue.Key, otherDoc)
		child := uuid.NewString()
		apitest.SeedExec(t, db, "child", `insert into comments (id, issue_key, author, body, reply_to) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'ch', $3::uuid)`, child, issue.Key, rootSpec)

		res := pauseDuringRead(t, &harness.hooks.AfterScope, "alice", "comment", child, func() {
			apitest.SeedExec(t, db, "reparent child", `update comments set reply_to = $1::uuid where id = $2::uuid`, rootOther, child)
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		before := apitest.DecodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, before, qmIssueMap(issue.PrimaryArtifactID, issue.Key), "paused reply before reparent")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", child, res.Header().Get("ETag"), "tag before reply_to change", http.StatusOK, qmIssueMap(otherDoc, issue.Key), &before, true)
	})

	t.Run("between map and copy: source ask answered", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Snap copy", "# Src")
		srcAsk := uuid.NewString()
		apitest.QmInsertVersion(t, db, issue.PrimaryArtifactID, "# Src\n\n"+apitest.QuestionBlockText("sq1", "Src?"))
		apitest.SeedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Src?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, srcAsk)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		apitest.QmInsertVersion(t, db, copyDoc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "Src?"))
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", apitest.QmArtifactRefKey(t, db, copyDoc)+"#cq1", srcAsk, true)
		msg := uuid.NewString()
		apitest.SeedExec(t, db, "msg on issue", `insert into comments (id, issue_key, author, body, anchor) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c', jsonb_build_object('artifact_id', $3::text))`, msg, issue.Key, copyDoc)

		res := pauseDuringRead(t, &harness.hooks.BeforeCopy, "alice", "comment", msg, func() {
			if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+srcAsk+"/state", map[string]any{
				"state": "answered", "text": "Done.", "expected_edited_at": testserver.ReadBlockAsk(t, handler, srcAsk).EditedAt,
			}, "alice"); r.Code != http.StatusOK {
				t.Fatalf("answer srcAsk: status=%d body=%s", r.Code, r.Body.String())
			}
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		want := qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk)
		requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, res), want, "paused copy before source answer")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", msg, res.Header().Get("ETag"), "tag before source ask answered", http.StatusOK, want, nil, true)
	})

	t.Run("cold document with copy: new version between probe and tx", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Cold copy", "# Src")
		srcAsk := uuid.NewString()
		apitest.SeedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Src?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "cold-copy")
		apitest.QmInsertVersion(t, db, copyDoc, "# V1\n\n"+apitest.QuestionBlockText("cq1", "Src?"))
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", apitest.QmArtifactRefKey(t, db, copyDoc)+"#cq1", srcAsk, true)
		ownAsk := uuid.NewString()
		apitest.SeedExec(t, db, "ownAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Own?', $3::uuid, 'oq2')`, ownAsk, issue.Key, copyDoc)

		res := pauseDuringRead(t, &harness.hooks.BeforeCopySnapshot, "alice", "artifact", copyDoc, func() {
			apitest.QmInsertVersion(t, db, copyDoc, "# V2\n\n"+apitest.QuestionBlockText("cq1", "Src?")+"\n"+apitest.QuestionBlockText("oq2", "Own?"))
		})
		if res.Code != http.StatusOK {
			t.Fatalf("cold copy read status=%d body=%s", res.Code, res.Body.String())
		}
		got := apitest.DecodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, got, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk, "oq2", ownAsk), "cold copy read should see transaction snapshot V2")
		tag := res.Header().Get("ETag")
		if tag == "" {
			t.Fatalf("cold copy read returned no ETag")
		}
		require304(t, srv, "alice", "artifact", copyDoc, tag, "cold copy tx snapshot tag answers 304")
	})

	t.Run("comment read paused across same-number markdown rewrite with concurrent cache reader", func(t *testing.T) {
		issue := testserver.QmCreateIssue(t, handler, db, "SNAP1", "Cache stamp snap", "# Initial")
		vNum := apitest.QmInsertVersion(t, db, issue.PrimaryArtifactID, "# V\n\n"+apitest.QuestionBlockText("q1", "Q1?"))
		ask1 := uuid.NewString()
		apitest.SeedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
		ask2 := uuid.NewString()
		apitest.SeedExec(t, db, "ask2", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q2?', $3::uuid, 'q2')`, ask2, issue.Key, issue.PrimaryArtifactID)
		cmt := uuid.NewString()
		apitest.SeedExec(t, db, "cmt", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, cmt, issue.Key)

		var secondRes *httptest.ResponseRecorder
		oldRes := pauseDuringRead(t, &harness.hooks.AfterScope, "alice", "comment", cmt, func() {
			apitest.SeedExec(t, db, "rewrite markdown at same version number", `
				update artifact_versions set markdown = $1
				where artifact_id = $2::uuid and number = $3
			`, "# V\n\n"+apitest.QuestionBlockText("q1", "Q1?")+"\n"+apitest.QuestionBlockText("q2", "Q2?"), issue.PrimaryArtifactID, vNum)
			secondRes, _ = srv.Poll(t, "alice", "artifact", issue.PrimaryArtifactID)
		})

		if secondRes.Code != http.StatusOK || oldRes.Code != http.StatusOK {
			t.Fatalf("second=%d old=%d, want 200", secondRes.Code, oldRes.Code)
		}
		oldBody := apitest.DecodeBody[questionMapAnswer](t, oldRes)
		secondBody := apitest.DecodeBody[questionMapAnswer](t, secondRes)
		want := qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1, "q2", ask2)
		requireQuestionMap(t, oldBody, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "older snapshot")
		requireQuestionMap(t, secondBody, want, "newer snapshot")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", cmt, oldRes.Header().Get("ETag"), "older snapshot tag invalidated", http.StatusOK, want, &oldBody, true)
		thirdRes, _ := srv.Poll(t, "alice", "artifact", issue.PrimaryArtifactID)
		if thirdRes.Code != http.StatusOK {
			t.Fatalf("third read status=%d body=%s", thirdRes.Code, thirdRes.Body.String())
		}
		requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, thirdRes), want, "third read")
	})
}

func TestAForgedQuestionMapTagIsNotAnswered304(t *testing.T) {
	t.Parallel()
	key1 := auth.SingleSigningKey("signing-key-1")
	key2 := auth.SingleSigningKey("signing-key-2")
	rotated, err := auth.ParseSigningKeys("signing-key-2 signing-key-1")
	if err != nil {
		t.Fatalf("ParseSigningKeys: %v", err)
	}

	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{
		BuildCommit:         "commit-A",
		QuestionMapETagKeys: key1.Derive(graph.QuestionMapETagKeyInfo),
	})
	db := srv.Database
	handler := srv.Handler

	issue := testserver.QmCreateIssue(t, handler, db, "FORGE", "Forge tests", "# Spec")
	specID := issue.PrimaryArtifactID
	apitest.QmInsertVersion(t, db, specID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Q?"))
	askID := uuid.NewString()
	apitest.SeedExec(t, db, "ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, specID)
	otherDoc := qmNewDocument(t, handler, db, issue.Key, "other")

	staleTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "stale tag v1")
	apitest.QmInsertVersion(t, db, specID, "# Spec v2\n\n"+apitest.QuestionBlockText("q1", "Q?"))
	currentTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "current tag v2")

	srvOtherKey := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{
		Store:               db,
		BuildCommit:         "commit-A",
		QuestionMapETagKeys: key2.Derive(graph.QuestionMapETagKeyInfo),
	})
	otherKeyTag, _ := requireFreshTag(t, srvOtherKey, "alice", "artifact", specID, "other key tag")
	if res, _ := srv.Poll(t, "alice", "artifact", specID, otherKeyTag); res.Code != http.StatusOK {
		t.Errorf("tag sealed under another key: status=%d, want 200", res.Code)
	}

	flipped := []byte(currentTag)
	mid := len(flipped) / 2
	if flipped[mid] == 'A' {
		flipped[mid] = 'B'
	} else {
		flipped[mid] = 'A'
	}
	if res, _ := srv.Poll(t, "alice", "artifact", specID, string(flipped)); res.Code != http.StatusOK {
		t.Errorf("tag with flipped byte: status=%d, want 200", res.Code)
	}

	if res, _ := srv.Poll(t, "alice", "ask", askID, currentTag); res.Code != http.StatusOK {
		t.Errorf("artifact tag sent for ask source: status=%d, want 200", res.Code)
	}
	if res, _ := srv.Poll(t, "alice", "artifact", otherDoc, currentTag); res.Code != http.StatusOK {
		t.Errorf("tag sent for other doc: status=%d, want 200", res.Code)
	}

	if res, _ := srv.Poll(t, "bob", "artifact", specID, currentTag); res.Code != http.StatusOK {
		t.Errorf("alice's tag sent by bob: status=%d, want 200", res.Code)
	}

	srvBuildB := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{
		Store:               db,
		BuildCommit:         "commit-B",
		QuestionMapETagKeys: key1.Derive(graph.QuestionMapETagKeyInfo),
	})
	if res, _ := srvBuildB.Poll(t, "alice", "artifact", specID, currentTag); res.Code != http.StatusOK {
		t.Errorf("commit-A tag sent to commit-B: status=%d, want 200", res.Code)
	}

	srvRotated := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{
		Store:               db,
		BuildCommit:         "commit-A",
		QuestionMapETagKeys: rotated.Derive(graph.QuestionMapETagKeyInfo),
	})
	require304(t, srvRotated, "alice", "artifact", specID, currentTag, "two-key rotation accepts second key")

	res, _ := srv.Poll(t, "alice", "artifact", specID, staleTag+", "+currentTag)
	if res.Code != http.StatusNotModified || res.Header().Get("ETag") != currentTag {
		t.Fatalf("stale + current list: status=%d etag=%q, want 304 with %q", res.Code, res.Header().Get("ETag"), currentTag)
	}

	res, _ = srv.Poll(t, "alice", "artifact", specID, staleTag+", W/"+currentTag)
	if res.Code != http.StatusNotModified || res.Header().Get("ETag") != currentTag {
		t.Fatalf("stale + W/current list: status=%d etag=%q, want 304 with %q", res.Code, res.Header().Get("ETag"), currentTag)
	}

	if res, _ := srv.Poll(t, "alice", "artifact", specID, staleTag+", "+staleTag); res.Code != http.StatusOK {
		t.Errorf("two stale tags: status=%d, want 200", res.Code)
	}

	nine := strings.Repeat(staleTag+", ", 8) + currentTag
	if res, _ := srv.Poll(t, "alice", "artifact", specID, nine); res.Code != http.StatusOK {
		t.Errorf("nine tags with current last: status=%d, want 200", res.Code)
	}

	if res, _ := srv.Poll(t, "alice", "artifact", specID, "*"); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
		t.Errorf("If-None-Match: * on tagged map: status=%d etag=%q, want 200 with ETag", res.Code, res.Header().Get("ETag"))
	}

	if res, _ := srv.Poll(t, "alice", "artifact", specID[:8], "*"); res.Code != http.StatusOK || res.Header().Get("ETag") != "" {
		t.Errorf("If-None-Match: * on untagged map: status=%d etag=%q, want 200 with no ETag", res.Code, res.Header().Get("ETag"))
	}
}

func runTwoConnsInBothOrders(
	t *testing.T,
	db *store.Store,
	setup func(t *testing.T, aFirst bool) (txA, txB func(context.Context, pgx.Tx) error, between func() string, verify func(tag string)),
) {
	t.Helper()
	for _, order := range []struct {
		name   string
		aFirst bool
	}{{"A then B", true}, {"B then A", false}} {
		t.Run(order.name, func(t *testing.T) {
			ctx := context.Background()
			fnA, fnB, between, verify := setup(t, order.aFirst)
			readyA, commitA, doneA := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			readyB, commitB, doneB := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var closeAOnce, closeBOnce sync.Once
			releaseA := func() { closeAOnce.Do(func() { close(commitA) }) }
			releaseB := func() { closeBOnce.Do(func() { close(commitB) }) }
			var aWaited, bWaited bool
			defer func() {
				releaseA()
				releaseB()
				if !aWaited {
					if err := <-doneA; err != nil {
						t.Errorf("tx A after the test stopped: %v", err)
					}
				}
				if !bWaited {
					if err := <-doneB; err != nil {
						t.Errorf("tx B after the test stopped: %v", err)
					}
				}
			}()

			run := func(fn func(context.Context, pgx.Tx) error, ready, goCommit chan struct{}, done chan error) {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				if err := fn(ctx, tx); err != nil {
					_ = tx.Rollback(ctx)
					done <- err
					return
				}
				close(ready)
				<-goCommit
				done <- tx.Commit(ctx)
			}

			go run(fnA, readyA, commitA, doneA)
			go run(fnB, readyB, commitB, doneB)
			select {
			case <-readyA:
			case err := <-doneA:
				aWaited = true
				t.Fatalf("tx A before barrier: %v", err)
			}
			select {
			case <-readyB:
			case err := <-doneB:
				bWaited = true
				t.Fatalf("tx B before barrier: %v", err)
			}

			if order.aFirst {
				releaseA()
				aWaited = true
				if err := <-doneA; err != nil {
					t.Fatalf("commit A: %v", err)
				}
				tag := between()
				releaseB()
				bWaited = true
				if err := <-doneB; err != nil {
					t.Fatalf("commit B: %v", err)
				}
				verify(tag)
			} else {
				releaseB()
				bWaited = true
				if err := <-doneB; err != nil {
					t.Fatalf("commit B: %v", err)
				}
				tag := between()
				releaseA()
				aWaited = true
				if err := <-doneA; err != nil {
					t.Fatalf("commit A: %v", err)
				}
				verify(tag)
			}
		})
	}
}

// runOneAfterTheOtherInBothOrders is runTwoConnsInBothOrders for two transactions that lock the same row, so that the
// second one cannot write before the first has committed.
func runOneAfterTheOtherInBothOrders(
	t *testing.T,
	db *store.Store,
	setup func(t *testing.T, aFirst bool) (txA, txB func(context.Context, pgx.Tx) error, between func() string, verify func(tag string)),
) {
	t.Helper()
	for name, aFirst := range map[string]bool{"A then B": true, "B then A": false} {
		t.Run(name, func(t *testing.T) {
			first, second, between, verify := setup(t, aFirst)
			if !aFirst {
				first, second = second, first
			}
			run := func(which string, write func(context.Context, pgx.Tx) error) {
				t.Helper()
				if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return write(t.Context(), tx) }); err != nil {
					t.Fatalf("the %s transaction: %v", which, err)
				}
			}
			run("first", first)
			tag := between()
			run("second", second)
			verify(tag)
		})
	}
}

func TestACopysTagMovesWithItsSourceWhicheverCommitsFirst(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	runTwoConnsInBothOrders(t, db, func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := testserver.QmCreateIssue(t, handler, db, "CORDER", "Copy commit order", "# Src")
		srcDoc := issue.PrimaryArtifactID
		apitest.QmInsertVersion(t, db, srcDoc, "# Src\n\n"+apitest.QuestionBlockText("sq1", "Q?"))
		srcAsk := uuid.NewString()
		apitest.SeedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'sq1')`, srcAsk, issue.Key, srcDoc)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		blockAddr := apitest.QmArtifactRefKey(t, db, copyDoc) + "#cq1"
		apitest.SeedExec(t, db, "block node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict do nothing`, blockAddr)

		txMakeCopy := func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, (select coalesce(max(number), 0)+1 from artifact_versions where artifact_id = $1::uuid), $2)`, copyDoc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "Q?")); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address) values ($1::uuid, 'cq1', $2, 'ask', 'sha', 'ex', 1, now(), 'block', $3) on conflict (artifact_id, block_id) do update set node_kind = excluded.node_kind, node_address = excluded.node_address`, copyDoc, copyDoc+"/cq1", blockAddr); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)`, blockAddr, srcAsk)
			return err
		}
		txRenameAndReserve := func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update artifacts set slug = $1 where id = $2::uuid`, "spec-renamed-"+uuid.NewString()[:8], srcDoc); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('ask', $1, 'ask', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, srcAsk)
			return err
		}
		var betweenMap questionMapAnswer
		between := func() string {
			tag, answer := requireFreshTag(t, srv, "bob", "artifact", copyDoc, "between commits")
			betweenMap = answer
			return tag
		}
		verify := func(tag string) {
			want := qmIssueMap(copyDoc, issue.Key)
			var changed *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenMap, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "copy visible before reservation")
				changed = &betweenMap
			} else {
				requireQuestionMap(t, betweenMap, want, "copy not made yet")
			}
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", copyDoc, tag, "after both commits", http.StatusOK, want, changed, true)
		}
		return txMakeCopy, txRenameAndReserve, between, verify
	})
}

func TestACopysRetractionAndItsDocumentsRenameInvalidateItsTagInEitherOrder(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	// This rename changes the document's address, which is unique, so PostgreSQL gives it the document's row alone. The
	// retraction moves a revision of the document, and the trigger that gives the revision its project shares that row.
	runOneAfterTheOtherInBothOrders(t, db, func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := testserver.QmCreateIssue(t, handler, db, "RORDER", "Retract vs rename", "# Src")
		srcAsk := uuid.NewString()
		apitest.SeedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		apitest.QmInsertVersion(t, db, copyDoc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "Q?"))
		storedAddr := apitest.QmArtifactRefKey(t, db, copyDoc) + "#cq1"
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", storedAddr, srcAsk, true)

		txRename := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update artifacts set slug = $1 where id = $2::uuid`, "renamed-"+uuid.NewString()[:8], copyDoc)
			return err
		}
		txRetract := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)`, storedAddr, srcAsk)
			return err
		}
		_, initial := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "before either commit")
		requireQuestionMap(t, initial, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "copy before retraction")
		var betweenMap questionMapAnswer
		between := func() string {
			tag, answer := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "between commits")
			betweenMap = answer
			return tag
		}
		verify := func(tag string) {
			want := qmIssueMap(copyDoc, issue.Key)
			var changed *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenMap, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "renamed copy before retraction")
				changed = &betweenMap
			} else {
				requireQuestionMap(t, betweenMap, want, "copy already retracted")
				changed = &initial
			}
			requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "after both commits", http.StatusOK, want, changed, true)
		}
		return txRename, txRetract, between, verify
	})
}

func TestACopyBetweenTwoProjectDocumentsMovesItsTag(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	_ = testserver.QmCreateIssue(t, handler, db, "PJC", "Seed project", "# Seed")
	docA := testserver.CreateProjectDocument(t, handler, "PJC", "doc-a.md", "# A\n")
	docB := testserver.CreateProjectDocument(t, handler, "PJC", "doc-b.md", "# B\n")
	testserver.AwaitSettled(t, db, docA.ID, docB.ID)
	apitest.QmInsertVersion(t, db, docA.ID, "# A\n\n"+apitest.QuestionBlockText("pq1", "Project question?"))
	apitest.QmInsertVersion(t, db, docB.ID, "# B\n\n"+apitest.QuestionBlockText("pb1", "Project question?"))

	askA := uuid.NewString()
	apitest.SeedExec(t, db, "project ask on docA", `
		insert into asks (id, artifact_id, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'Project question?', $2::uuid, 'pq1')
	`, askA, docA.ID)
	qmSeedBlockAndCopyTuple(t, db, docB.ID, "pb1", "ask", apitest.QmArtifactRefKey(t, db, docB.ID)+"#pb1", askA, true)

	visible := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{
		{BlockID: "pb1", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
	}}
	hidden := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{}}
	bobTagB, bobMapBefore := requireFreshTag(t, srv, "bob", "artifact", docB.ID, "bob reads B before reservation")
	requireQuestionMap(t, bobMapBefore, visible, "bob before reservation")

	apitest.QmSetNodeVisibility(t, db, graphstore.KindAsk, askA, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	bobHiddenTag := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobTagB, "bob after askA reserved", http.StatusOK, hidden, &bobMapBefore, true)

	if strings.Contains(bobHiddenTag, docA.ID) || strings.Contains(bobHiddenTag, askA) {
		t.Errorf("B's sealed tag leaked docA or askA uuid in clear: %s", bobHiddenTag)
	}

	apitest.QmInsertVersion(t, db, docA.ID, "# A v2\n\n"+apitest.QuestionBlockText("pq1", "Project question?"))
	bobAfterA := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobHiddenTag, "new version of A while askA hidden", http.StatusOK, hidden, nil, true)

	apitest.QmSetNodeVisibility(t, db, graphstore.KindAsk, askA, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
	requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobAfterA, "askA made visible again", http.StatusOK, visible, &hidden, true)

	tagA, _ := requireFreshTag(t, srv, "alice", "artifact", docA.ID, "A before B's new copy tuple")
	tagB, before := requireFreshTag(t, srv, "alice", "artifact", docB.ID, "B before B's new copy tuple")
	apitest.QmInsertVersion(t, db, docB.ID, "# B\n\n"+apitest.QuestionBlockText("pb1", "Project question?")+"\n"+apitest.QuestionBlockText("pb2", "Project question?"))
	qmSeedBlockAndCopyTuple(t, db, docB.ID, "pb2", "ask", apitest.QmArtifactRefKey(t, db, docB.ID)+"#pb2", askA, true)
	wantCopies := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{
		{BlockID: "pb1", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
		{BlockID: "pb2", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
	}}
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", docB.ID, tagB, "B after new copy tuple", http.StatusOK, wantCopies, &before, true)
	require304(t, srv, "alice", "artifact", docA.ID, tagA, "A stays 304 through B's copy")
}

func TestABlockAsksMoveAndVisibilityInvalidateTheMapInEitherOrder(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	runTwoConnsInBothOrders(t, db, func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := testserver.QmCreateIssue(t, handler, db, "MORDER", "Move vs vis", "# A")
		docA := issue.PrimaryArtifactID
		docB := qmNewDocument(t, handler, db, issue.Key, "doc-b")
		apitest.QmInsertVersion(t, db, docA, "# A\n\n"+apitest.QuestionBlockText("q1", "Q?"))
		apitest.QmInsertVersion(t, db, docB, "# B\n\n"+apitest.QuestionBlockText("q1", "Q?"))
		askID := uuid.NewString()
		apitest.SeedExec(t, db, "ask on A", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, docA)

		var tagA, tagB string
		_, initialA := requireFreshTag(t, srv, "bob", "artifact", docA, "A before either commit")
		_, initialB := requireFreshTag(t, srv, "bob", "artifact", docB, "B before either commit")
		requireQuestionMap(t, initialA, qmIssueMap(docA, issue.Key, "q1", askID), "A before either commit")
		requireQuestionMap(t, initialB, qmIssueMap(docB, issue.Key), "B before either commit")
		var betweenA, betweenB questionMapAnswer
		txMove := func(ctx context.Context, tx pgx.Tx) error {
			_, err := facts.TryExecItems(ctx, tx, `update asks set block_artifact_id = $1::uuid where id = $2::uuid`, docB, askID)
			return err
		}
		txReserve := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('ask', $1, 'ask', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, askID)
			return err
		}
		between := func() string {
			tagA, betweenA = requireFreshTag(t, srv, "bob", "artifact", docA, "bob reads A between commits")
			tagB, betweenB = requireFreshTag(t, srv, "bob", "artifact", docB, "bob reads B between commits")
			return tagB
		}
		verify := func(string) {
			wantA, wantB := qmIssueMap(docA, issue.Key), qmIssueMap(docB, issue.Key)
			requireQuestionMap(t, betweenA, wantA, "A between commits")
			var changedB *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenB, qmIssueMap(docB, issue.Key, "q1", askID), "B before reservation")
				changedB = &betweenB
			} else {
				requireQuestionMap(t, betweenB, wantB, "B before move")
			}
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docA, tagA, "A after both commits", http.StatusOK, wantA, &initialA, true)
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB, tagB, "B after both commits", http.StatusOK, wantB, changedB, true)
		}
		return txMove, txReserve, between, verify
	})
}

func TestAMapOfManyCopiesTakesATag(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	issue := testserver.QmCreateIssue(t, handler, db, "MANY17", "17 copies", "# Spec")

	const numCopies = 17
	srcDocs := make([]string, numCopies)
	srcAsks := make([]string, numCopies)
	var copyMD strings.Builder
	copyMD.WriteString("# Many copies\n\n")
	for i := range numCopies {
		doc := qmNewDocument(t, handler, db, issue.Key, fmt.Sprintf("src-%d", i))
		bid := fmt.Sprintf("src%d", i)
		apitest.QmInsertVersion(t, db, doc, "# Src\n\n"+apitest.QuestionBlockText(bid, fmt.Sprintf("Question %d?", i)))
		askID := uuid.NewString()
		apitest.SeedExec(t, db, fmt.Sprintf("src ask %d", i), `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, $3, $4::uuid, $5)
		`, askID, issue.Key, fmt.Sprintf("Question %d?", i), doc, bid)
		apitest.SeedAskOpenedEvent(t, db, issue.Key, askID)
		srcDocs[i] = doc
		srcAsks[i] = askID
		copyMD.WriteString(apitest.QuestionBlockText(fmt.Sprintf("cp%d", i), fmt.Sprintf("Question %d?", i)))
	}

	copyDoc := qmNewDocument(t, handler, db, issue.Key, "many-copies")
	apitest.QmInsertVersion(t, db, copyDoc, copyMD.String())
	copyRef := apitest.QmArtifactRefKey(t, db, copyDoc)
	for i := range numCopies {
		bid := fmt.Sprintf("cp%d", i)
		qmSeedBlockAndCopyTuple(t, db, copyDoc, bid, "ask", copyRef+"#"+bid, srcAsks[i], true)
	}

	blockAsks := make([]string, 0, 2*numCopies)
	for i := range numCopies {
		blockAsks = append(blockAsks, fmt.Sprintf("cp%d", i), srcAsks[i])
	}
	want := qmIssueMap(copyDoc, issue.Key, blockAsks...)
	tag, body := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "17 copies map")
	requireQuestionMap(t, body, want, "17 copies map")
	require304(t, srv, "alice", "artifact", copyDoc, tag, "17 copies 304")

	readTarget := testserver.ReadBlockAsk(t, handler, srcAsks[9])
	if r := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+srcAsks[9]+"/state", map[string]any{
		"state": "answered", "text": "Answered #9.", "expected_edited_at": readTarget.EditedAt,
	}, "alice"); r.Code != http.StatusOK {
		t.Fatalf("answer source ask #9: status=%d body=%s", r.Code, r.Body.String())
	}
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "17 copies after source ask #9 answered", http.StatusOK, want, nil, true)
}

func TestADocumentsRenameAndVisibilityInvalidateItsTag(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	for _, renameFirst := range []bool{true, false} {
		name := "visibility then rename"
		if renameFirst {
			name = "rename then visibility"
		}
		t.Run(name, func(t *testing.T) {
			issue := testserver.QmCreateIssue(t, handler, db, "RENVIS", name, "# Spec")
			doc := qmNewDocument(t, handler, db, issue.Key, "doc")
			apitest.QmInsertVersion(t, db, doc, "# Doc\n\n"+apitest.QuestionBlockText("q1", "Q?"))
			askID := uuid.NewString()
			apitest.SeedExec(t, db, "ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, doc)

			visible := qmIssueMap(doc, issue.Key, "q1", askID)
			hidden := qmIssueMap(doc, issue.Key)
			if renameFirst {
				tag1, before := requireFreshTag(t, srv, "bob", "artifact", doc, "bob before rename")
				requireQuestionMap(t, before, visible, "bob before rename")
				apitest.SeedExec(t, db, "raw rename", `update artifacts set slug = $1 where id = $2::uuid`, "ren-"+uuid.NewString()[:8], doc)
				tag2 := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after rename", http.StatusOK, visible, nil, true)
				newRef := apitest.QmArtifactRefKey(t, db, doc)
				apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, newRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag2, "after visibility reserved", http.StatusOK, hidden, &before, false)
			} else {
				tag1, before := requireFreshTag(t, srv, "bob", "artifact", doc, "bob before visibility")
				requireQuestionMap(t, before, visible, "bob before visibility")
				origRef := apitest.QmArtifactRefKey(t, db, doc)
				apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, origRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after visibility reserved", http.StatusOK, hidden, &before, false)
				apitest.SeedExec(t, db, "raw rename", `update artifacts set slug = $1 where id = $2::uuid`, "ren-"+uuid.NewString()[:8], doc)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after raw rename leaves the reserved address", http.StatusOK, visible, &hidden, true)
			}
		})
	}
}

func TestAHiddenDocumentsQuestionMapAnswersAsAMissingOnesDoes(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db := srv.Database
	handler := srv.Handler

	answer := func(id string, tags ...string) string {
		t.Helper()
		res, _ := srv.Poll(t, "bob", "artifact", id, tags...)
		body := strings.ReplaceAll(strings.TrimSpace(res.Body.String()), id, "<id>")
		return fmt.Sprintf("%d %s etag=%q cache-control=%q vary=%q",
			res.Code, body, res.Header().Get("ETag"), res.Header().Get("Cache-Control"), res.Header().Values("Vary"))
	}
	const emptyUntagged = `200 {"document":"<id>","questions":[]} etag="" cache-control="private, no-cache" `
	askOn := func(t *testing.T, issueKey, doc, blockID string) string {
		t.Helper()
		id := uuid.NewString()
		apitest.SeedExec(t, db, "the ask of "+blockID, `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Hidden?', $3::uuid, $4)
		`, id, issueKey, doc, blockID)
		return id
	}

	issue := testserver.QmCreateIssue(t, handler, db, "HIDE", "Hidden map", "# Spec")
	doc := qmNewDocument(t, handler, db, issue.Key, "hidden")
	apitest.QmInsertVersion(t, db, doc, "# Hidden\n\n"+apitest.QuestionBlockText("hq1", "Hidden?"))
	firstAsk := askOn(t, issue.Key, doc, "hq1")
	refKey := apitest.QmArtifactRefKey(t, db, doc)
	missing := uuid.NewString()

	missingAnswer := answer(missing)
	if !strings.HasPrefix(missingAnswer, emptyUntagged) {
		t.Fatalf("bob's read of a document no row holds answers %s, want %s and the route's headers", missingAnswer, emptyUntagged)
	}
	visibleTag, visible := requireFreshTag(t, srv, "bob", "artifact", doc, "bob while he may see the document")
	if len(visible.Questions) != 1 || visible.Questions[0].Ask != firstAsk {
		t.Fatalf("control: bob reads %+v while he may see the document, want hq1's ask %s", visible, firstAsk)
	}

	apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	if got := answer(doc); got != missingAnswer {
		t.Errorf("bob's read of the hidden document answers %s, want %s, as a document no row holds answers", got, missingAnswer)
	}
	if got := answer(doc, visibleTag); got != missingAnswer {
		t.Errorf("bob's read of the hidden document with the tag he took while he could see it answers %s, want %s", got, missingAnswer)
	}
	if _, own := requireFreshTag(t, srv, "alice", "artifact", doc, "alice reads the document hidden from bob"); len(own.Questions) != 1 {
		t.Errorf("control: alice reads %+v of the document hidden from bob, want hq1's ask", own)
	}

	apitest.QmInsertVersion(t, db, doc, "# Hidden v2\n\n"+apitest.QuestionBlockText("hq1", "Hidden?")+"\n"+apitest.QuestionBlockText("hq2", "Hidden?"))
	askOn(t, issue.Key, doc, "hq2")
	if got := answer(doc); got != missingAnswer {
		t.Errorf("bob's read of the hidden document after it changed answers %s, want %s, as a document no row holds answers", got, missingAnswer)
	}
	if got := answer(doc, visibleTag); got != missingAnswer {
		t.Errorf("bob's read of the changed hidden document with his old tag answers %s, want %s", got, missingAnswer)
	}
	if got := answer(missing); got != missingAnswer {
		t.Errorf("bob's read of a document no row holds answers %s after the hidden one changed, want %s", got, missingAnswer)
	}

	apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
	shownTag, shown := requireFreshTag(t, srv, "bob", "artifact", doc, "bob once he may see the document again")
	if len(shown.Questions) != 2 {
		t.Fatalf("bob reads %+v once he may see the document again, want hq1 and hq2", shown)
	}
	require304(t, srv, "bob", "artifact", doc, shownTag, "bob's tag once he may see the document again")
	if res, _ := srv.Poll(t, "bob", "artifact", doc, visibleTag); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
		t.Errorf("bob's tag from before the document was hidden: status=%d ETag=%q, want 200 with a fresh ETag", res.Code, res.Header().Get("ETag"))
	}

	requireNotFound := func(t *testing.T, kind, id, what string, tags ...string) {
		t.Helper()
		res, _ := srv.Poll(t, "bob", kind, id, tags...)
		if code := apitest.ResponseCode(t, res); res.Code != http.StatusNotFound || code != "NOT_FOUND" {
			t.Errorf("%s: status=%d code=%q body=%s, want 404 NOT_FOUND", what, res.Code, code, res.Body.String())
		}
		if got := res.Header().Get("ETag"); got != "" {
			t.Errorf("%s: ETag=%q, want none", what, got)
		}
		if got := res.Header().Get("Cache-Control"); !slices.Contains(strings.Split(got, ", "), "no-store") {
			t.Errorf("%s: Cache-Control=%q, want no-store", what, got)
		}
	}

	for _, kind := range []string{"ask", "comment", "message"} {
		t.Run(kind, func(t *testing.T) {
			owner := testserver.QmCreateIssue(t, handler, db, "HIDE", "Hidden "+kind+" map", "# Spec")
			spec := owner.PrimaryArtifactID
			apitest.QmInsertVersion(t, db, spec, "# Hidden spec\n\n"+apitest.QuestionBlockText("sq1", "Hidden?"))
			specAsk := askOn(t, owner.Key, spec, "sq1")
			var source string
			switch kind {
			case "ask":
				source = specAsk
			case "comment":
				source = replyChain(t, db, owner.Key, spec, 0)[0]
			case "message":
				source = uuid.NewString()
				apitest.SeedExec(t, db, "a message of the issue", `
					insert into messages (id, issue_key, author, body)
					values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'About the spec')
				`, source, owner.Key)
			}
			specRef := apitest.QmArtifactRefKey(t, db, spec)

			visibleTag, visible := requireFreshTag(t, srv, "bob", kind, source, "bob's "+kind+" while he may see the spec")
			if visible.Document != spec || len(visible.Questions) != 1 || visible.Questions[0].Ask != specAsk {
				t.Fatalf("control: bob reads %+v of the %s while he may see the spec, want spec %s with sq1's ask %s", visible, kind, spec, specAsk)
			}
			require304(t, srv, "bob", kind, source, visibleTag, "bob's "+kind+" tag while he may see the spec")

			apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, specRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
			requireNotFound(t, kind, source, "bob's read of the "+kind+" once its spec is hidden")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" once its spec is hidden, with the tag he took while he could see it", visibleTag)
			if _, own := requireFreshTag(t, srv, "alice", kind, source, "alice reads the "+kind+" whose spec is hidden from bob"); len(own.Questions) != 1 {
				t.Errorf("control: alice reads %+v of the %s whose spec is hidden from bob, want sq1's ask", own, kind)
			}

			apitest.QmInsertVersion(t, db, spec, "# Hidden spec v2\n\n"+apitest.QuestionBlockText("sq1", "Hidden?")+"\n"+apitest.QuestionBlockText("sq2", "Hidden?"))
			askOn(t, owner.Key, spec, "sq2")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" after its hidden spec changed")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" after its hidden spec changed, with his old tag", visibleTag)

			apitest.QmSetNodeVisibility(t, db, graphstore.KindArtifact, specRef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
			shownTag, shown := requireFreshTag(t, srv, "bob", kind, source, "bob's "+kind+" once he may see the spec again")
			if shown.Document != spec || len(shown.Questions) != 2 {
				t.Fatalf("bob reads %+v of the %s once he may see the spec again, want spec %s with sq1 and sq2", shown, kind, spec)
			}
			require304(t, srv, "bob", kind, source, shownTag, "bob's "+kind+" tag once he may see the spec again")
			if res, _ := srv.Poll(t, "bob", kind, source, visibleTag); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
				t.Errorf("bob's %s tag from before the spec was hidden: status=%d ETag=%q, want 200 with a fresh ETag", kind, res.Code, res.Header().Get("ETag"))
			}
		})
	}
}

func TestADocumentsDeleteAndRestoreInvalidateItsTag(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	database, handler := srv.Database, srv.Handler
	issue := testserver.QmCreateIssue(t, handler, database, "DELQ", "A deleted document's question map", "# Spec")
	doc := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "doc.md", qmDocumentOf("Doc", qmAskBlockText("q1", "Q?"))).Artifact.ID
	testserver.AwaitSettled(t, database, doc)
	q1 := apitest.RequireBlockAsk(t, handler, issue.Key, doc, "q1")
	qmAnswerPostgres(t, handler, q1)
	testserver.AwaitSettled(t, database, doc)
	before, answer := requireFreshTag(t, srv, "alice", "artifact", doc, "before delete")
	if len(answer.Questions) != 1 || answer.Questions[0].BlockID != "q1" || answer.Questions[0].Ask != q1 {
		t.Fatalf("the map before delete = %+v, want q1 and its ask %s", answer.Questions, q1)
	}

	asked := apitest.AskRowTexts(t, database, q1)
	apitest.RemovedDocument(t, handler, doc)
	if after := apitest.AskRowTexts(t, database, q1); !slices.Equal(after, asked) {
		t.Fatalf("delete rewrote the answered ask: before %v, after %v", asked, after)
	}
	for _, tags := range [][]string{{before}, nil} {
		response, _ := srv.Poll(t, "alice", "artifact", doc, tags...)
		apitest.RequireRefused(t, "poll the deleted document", response, http.StatusGone, "ARTIFACT_DELETED")
		if etag := response.Header().Get("ETag"); etag != "" {
			t.Errorf("the refusal carries ETag %q, want none", etag)
		}
	}

	apitest.RestoredDocument(t, handler, doc)
	testserver.AwaitSettled(t, database, doc)
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", doc, before, "after restore", http.StatusOK, qmIssueMap(doc, issue.Key, "q1", q1), nil, true)
}

func TestAHiddenDeletedDocumentsQuestionMapAnswersAsAMissingOnesDoes(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := testserver.QmCreateIssue(t, srv.Handler, srv.Database, "HDEL", "Hidden map after delete", "# Spec")
	doc := qmNewDocument(t, srv.Handler, srv.Database, issue.Key, "hidden-deleted")
	apitest.QmSetNodeVisibility(t, srv.Database, graphstore.KindArtifact, apitest.QmArtifactRefKey(t, srv.Database, doc), graphstore.VisibilityAuthor,
		`{"kind":"user","id":"alice"}`)
	apitest.RemovedDocument(t, srv.Handler, doc)
	missing := uuid.NewString()
	missingResponse, _ := srv.Poll(t, "bob", "artifact", missing)
	if missingResponse.Code != http.StatusOK || missingResponse.Header().Get("ETag") != "" {
		t.Fatalf("NORESULT: the missing-document control answered %d %s with ETag %q, want an untagged result", missingResponse.Code, missingResponse.Body.String(), missingResponse.Header().Get("ETag"))
	}
	actual, _ := srv.Poll(t, "bob", "artifact", doc)
	if actual.Code != missingResponse.Code || strings.ReplaceAll(actual.Body.String(), doc, missing) != missingResponse.Body.String() ||
		actual.Header().Get("ETag") != missingResponse.Header().Get("ETag") ||
		actual.Header().Get("Cache-Control") != missingResponse.Header().Get("Cache-Control") {
		t.Fatalf("the hidden and missing documents answered differently for bob. Hidden %d %s, ETag %q, Cache-Control %q. Missing %d %s, ETag %q, Cache-Control %q.",
			actual.Code, actual.Body, actual.Header().Get("ETag"), actual.Header().Get("Cache-Control"),
			missingResponse.Code, missingResponse.Body, missingResponse.Header().Get("ETag"), missingResponse.Header().Get("Cache-Control"))
	}
	own, _ := srv.Poll(t, "alice", "artifact", doc)
	apitest.RequireRefused(t, "read alice's own deleted document", own, http.StatusGone, "ARTIFACT_DELETED")
}

func qmAskBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question +
		"\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
}

func qmDocumentOf(title string, blocks ...string) string {
	return "# " + title + "\n\n" + strings.Join(blocks, "\n")
}

func qmAnswerPostgres(t *testing.T, handler http.Handler, askID string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
}

// TestACopyOfAHiddenQuestionReadsAsOneOfNoQuestion plants copies that no route makes: blocks of a project's documents that were copied
// from questions of another project, as an old or a restored database can hold them. Once that project is private, who doesn't see it
// reads each of them as the copy of a question that doesn't exist, also with a tag from before, and a refused state names no question.
func TestACopyOfAHiddenQuestionReadsAsOneOfNoQuestion(t *testing.T) {
	t.Parallel()
	srv := testserver.NewConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db, handler := srv.Database, srv.Handler
	open := testserver.QmCreateIssue(t, handler, db, "OPEN", "An issue of everybody", "# Open")
	veiled := testserver.QmCreateIssue(t, handler, db, "VEIL", "An issue of a project that turns private", "# Veiled")
	document := testserver.CreateProjectDocument(t, handler, "VEIL", "veiled-notes.md", "# Notes\n")
	testserver.AwaitSettled(t, db, document.ID)
	asked := func(block, document, issue string) string {
		t.Helper()
		id := uuid.NewString()
		apitest.QmInsertVersion(t, db, document, "# Asked\n\n"+apitest.QuestionBlockText(block, "Of "+block+"?"))
		apitest.SeedExec(t, db, "the question "+block, `
			insert into asks (id, issue_key, artifact_id, author, question, block_artifact_id, block_id)
			values ($1::uuid, nullif($2, ''), case when $2 = '' then $3::uuid end, '{"kind":"user","id":"alice"}'::jsonb, $4, $3::uuid, $4)
		`, id, issue, document, block)
		return id
	}
	onIssue, onDocument := asked("vq1", veiled.PrimaryArtifactID, veiled.Key), asked("vq2", document.ID, "")
	ofHiddenDocument, ofHiddenIssue := asked("vq3", document.ID, open.Key), asked("vq4", open.PrimaryArtifactID, veiled.Key)

	copyOf := func(label, ask string) string {
		t.Helper()
		copied := qmNewDocument(t, handler, db, open.Key, label)
		version := apitest.QmInsertVersion(t, db, copied, "# Copy\n\n"+apitest.QuestionBlockText("c1", "Copied?"))
		qmSeedBlockAndCopyTuple(t, db, copied, "c1", "ask", apitest.QmArtifactRefKey(t, db, copied)+"#c1", ask, true)
		apitest.SeedExec(t, db, "the block index of "+copied, `
			insert into document_block_versions (artifact_id, version) values ($1::uuid, $2)
			on conflict (artifact_id) do update set version = excluded.version`, copied, version)
		return copied
	}
	copies := []struct{ name, document, ask, reference, tag string }{
		{"a question on an issue", copyOf("of-issue", onIssue), onIssue, "dispatch://" + veiled.Key + "/ask/" + onIssue, ""},
		{"a question on a document", copyOf("of-document", onDocument), onDocument, "dispatch://VEIL/artifact/" + document.Slug + "/ask/" + onDocument, ""},
		{"a question of an open issue in a hidden document", copyOf("of-hidden-document", ofHiddenDocument), ofHiddenDocument, "dispatch://" + open.Key + "/ask/" + ofHiddenDocument, ""},
		{"a question of a hidden issue in an open document", copyOf("of-hidden-issue", ofHiddenIssue), ofHiddenIssue, "dispatch://" + veiled.Key + "/ask/" + ofHiddenIssue, ""},
	}
	shown := func(index int) questionMapAnswer {
		return questionMapAnswer{Document: copies[index].document, Questions: []questionMapEntry{{BlockID: "c1", Ask: copies[index].ask, Reference: copies[index].reference}}}
	}
	for index := range copies {
		tag, held := requireFreshTag(t, srv, "bob", "artifact", copies[index].document, "the copy of "+copies[index].name+" while every project is public")
		requireQuestionMap(t, held, shown(index), "the copy of "+copies[index].name+" while every project is public")
		require304(t, srv, "bob", "artifact", copies[index].document, tag, "the copy of "+copies[index].name+" while every project is public")
		copies[index].tag = tag
	}

	refusal := func(document, login string) *httptest.ResponseRecorder {
		t.Helper()
		address := apitest.QmArtifactRefKey(t, db, document) + "#c1"
		return apitest.NodeRoutes{Version: "v1"}.WriteStateAs(t, handler, open.Key, address, graphstore.StateProposed, login)
	}
	for _, copied := range copies {
		written := refusal(copied.document, "bob")
		t.Run("a state on the copy of "+copied.name+" while every project is public", func(t *testing.T) {
			apitest.RequireRefused(t, written, http.StatusConflict, apicode.AskHoldsState.V1Name(), copied.reference)
		})
	}

	testserver.MakeProjectPrivate(t, db, *api.ServerDepsForTest(srv.Served), "VEIL")
	refused := func(document string) string {
		t.Helper()
		res := refusal(document, "bob")
		var slug string
		if err := db.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1::uuid`, document).Scan(&slug); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d %s", res.Code, strings.NewReplacer(apitest.QmArtifactRefKey(t, db, document), "THE-COPY", slug, "THE-COPY").Replace(res.Body.String()))
	}
	answer := func(document string, tags ...string) string {
		t.Helper()
		res, _ := srv.Poll(t, "bob", "artifact", document, tags...)
		return fmt.Sprintf("%d ETag=%q %s", res.Code, res.Header().Get("ETag"), strings.ReplaceAll(res.Body.String(), document, "THE-COPY"))
	}
	ofNothing := copyOf("of-nothing", uuid.NewString())
	want, wantRefused := answer(ofNothing), refused(ofNothing)
	for index, copied := range copies {
		for what, got := range map[string]string{"without a tag": answer(copied.document), "with the tag from before": answer(copied.document, copied.tag)} {
			if got != want {
				t.Errorf("who doesn't see the project reads the copy of %s %s as\n%s\nwant what the copy of no question reads as:\n%s", copied.name, what, got, want)
			}
		}
		if got := refused(copied.document); got != wantRefused {
			t.Errorf("who doesn't see the project writes a state on the copy of %s and gets\n%s\nwant what the copy of no question gives:\n%s", copied.name, got, wantRefused)
		}
		_, held := requireFreshTag(t, srv, "alice", "artifact", copied.document, "the project's owner reads the copy of "+copied.name)
		requireQuestionMap(t, held, shown(index), "the project's owner reads the copy of "+copied.name)
	}
}
