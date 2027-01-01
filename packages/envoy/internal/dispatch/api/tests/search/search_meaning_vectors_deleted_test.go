//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestMeaningVectorSearchRejectsADeletedOwnersLeftoverCopy(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue", "ask", "message", "comment", "document"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			const project = "LEFT"
			w := newVectorArmWorld(t, project)
			var id, windowKind, owner, hide string
			switch kind {
			case "issue":
				id, windowKind, owner = "LEFT-99", "issue", "LEFT-99"
				apitest.SeedExec(t, w.database, "seed the issue without dependants", `insert into issues (key, project_key, number, title, created_by, rank)
					values ('LEFT-99', 'LEFT', 99, 'A signal', '{"kind":"user","id":"alice"}', 'zz')`)
				hide = `delete from issues where key = 'LEFT-99'`
			case "ask":
				id = apitest.CreateSearchAsk(t, w.handler, w.issue, "Which signal do we use?", "Blue", "Red")
				windowKind, owner, hide = "ask_part", "ask/"+id, `delete from asks where id = '`+id+`'`
			case "message":
				id = w.Message(t, "A message about a signal.")
				windowKind, owner, hide = "message_block", "message/"+id, `update messages set deleted_at = now() where id = '`+id+`'`
			case "comment":
				id, windowKind, owner = w.comment, "comment_block", "comment/"+w.comment
				hide = `update comments set deleted_at = now() where id = '` + id + `'`
			case "document":
				id, windowKind, owner = w.document, "document_block", w.document
				hide = `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + id + `', now(), '{"kind":"user","id":"alice"}')`
			}
			testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
			apitest.ProcessAllPending(t, w.database, w.embedder)
			apitest.SeedExec(t, w.database, "embed the selected owner's windows", `update embeddings set embedding = $3::vector, embedded_hash = content_hash,
				model = $4, embedded_at = now() where kind = $1 and (case when kind = 'issue' then id else split_part(id, '#', 1) end) = $2`,
				windowKind, owner, embed.Literal(apitest.AngledVector(0.99, 2)), w.embedder.Identity())
			graphs(t, w.database)
			w.prewarm(t, project)
			query := url.Values{"q": {searchAtCutQuery}, "project": {project}, "kind": {kind}}
			target := "/api/v1/search/results?" + query.Encode()
			before := searchUnindexedKinds(t, w.handler, target)
			if !slices.Contains(before.hits[kind], id) || !strings.HasSuffix(w.recordedShape(t, before), searchkit.SearchShapeVectorsForTest) {
				t.Fatalf("before the delete the vector search found %v with shape %q, want %s", before.hits, w.recordedShape(t, before), id)
			}
			w.Fill(t, w.Cut(t))
			storetest.StopMeaningVectorSync(t, w.database)
			apitest.SeedExec(t, w.database, "disable hiding triggers to leave an old repair's copy", `alter table issues disable trigger meaning_vectors_issue_hidden_delete;
				alter table asks disable trigger meaning_vectors_ask_hidden_delete;
				alter table messages disable trigger meaning_vectors_message_hidden;
				alter table comments disable trigger meaning_vectors_comment_hidden;
				alter table artifact_deletions disable trigger meaning_vectors_document_marked`)
			apitest.SeedExec(t, w.database, "hide the source owner while leaving its copy", hide)
			var copies int
			if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, windowKind, id).Scan(&copies); err != nil || copies == 0 {
				t.Fatalf("leftover copies %d, error %v; want at least one", copies, err)
			}
			for _, form := range countForms(t) {
				read, err := searchkit.ServerSearchReadForTest(w.served.Server, t.Context(), w.database.Pool)
				if err != nil {
					t.Fatal(err)
				}
				read.Missing |= form.missing
				w.served.SearchReadSettled.Store(&read)
				answer := searchUnindexedKinds(t, w.handler, target)
				if slices.Contains(answer.hits[kind], id) || answer.total != before.total-1 || answer.reachable != before.reachable-1 {
					t.Errorf("%s: deleted %s counted or answered: hits %v, total %d, reachable %d", form.name, kind, answer.hits, answer.total, answer.reachable)
				}
			}
			if kind == "issue" || kind == "ask" || kind == "message" {
				cut := w.Cut(t)
				w.Fill(t, cut)
				answer := w.searchAt(t, query, cut)
				if shape := searchShapeOf(t, w.served, w.database, answer.SearchID); !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
					t.Errorf("past-time search ran as %q, without vector arms", shape)
				}
				if answer.hit(kind, id) != nil || answer.Total != before.total-1 || answer.Reachable != before.reachable-1 {
					t.Errorf("past time after delete: deleted %s counted or answered: %+v", kind, answer.SearchResponse)
				}
			}
		})
	}
}
