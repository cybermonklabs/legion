package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func testRuleProjectCorrelatedOwnerCalls(t *testing.T) {
	database := ruleProjectOwnerDatabase(t, ruleProjectOwnerCase{})
	seedPeople(t, database, "owner@example.com")
	tracer := &identicalTracer{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, system: database, tracer: tracer})
	counter := newRuleProjectCounter(t, database)
	read := func() *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/search?q=fixture&keywords_only=true", nil, "owner@example.com")
		request = request.WithContext(context.WithValue(request.Context(), identicalTraceMark{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("search: %d %s", response.Code, response.Body.String())
		}
		return response
	}
	var smallSearch, smallDirect int64
	var ids []string
	seeded := 0
	for _, size := range []int{1, 9} {
		var last string
		for number := seeded + 1; number <= size; number++ {
			last = fmt.Sprintf("00000000-0000-4000-8000-%012d", 300+number)
			ids = append(ids, last)
			copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values($1::uuid,'ACME-1','ACME',$2,'Fixture','doc','{}')`, last, fmt.Sprintf("item-%d", number))
			copiedProjectExec(t, database.Pool, `insert into artifact_versions(artifact_id,number,markdown,authors) values($1::uuid,1,'A fixture document.','[]')`, last)
		}
		seeded = size
		drainSearchItems(t, t.Context(), database)
		read()
		awaitBackgroundWrites(t, served)
		tracer.take()
		counter.reset(t)
		response := read()
		if !strings.Contains(response.Body.String(), last) {
			t.Fatal("the correlated owner read did not answer the newly seeded document")
		}
		correlated := false
		for _, statement := range tracer.take() {
			correlated = correlated || strings.Contains(statement.SQL, "dispatch_bm25_item_matches_for_projects")
		}
		if !correlated {
			t.Fatal("the production search sent no correlated dispatch_bm25_item_matches_for_projects call")
		}
		counts := counter.counts(t)
		if calls := counts["dispatch_sees_project"]; calls != 0 {
			t.Fatalf("the correlated owner reader looked up %d held projects", calls)
		}
		calls := counts["dispatch_viewer_projects"]
		if calls == 0 {
			t.Fatal("no statement-cached viewer set was read")
		}
		if size == 1 {
			smallSearch = calls
		} else if calls != smallSearch {
			t.Fatalf("search correlated viewer-set calculations grew from %d to %d", smallSearch, calls)
		}
		ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
			counter.reset(t)
			rows := ruleProjectReadRows(t, tx, `select item.id from unnest($1::text[]) as item(id)
				where exists (select from public.dispatch_bm25_item_matches_for_projects('document', item.id, 'fixture', '', true, (select public.dispatch_viewer_projects())))`, ids)
			if len(rows) != size {
				t.Fatalf("direct correlated matches=%d, want %d", len(rows), size)
			}
			direct := counter.counts(t)
			ruleProjectNoRowCalls(t, direct)
			if direct["dispatch_viewer_projects"] != 1 {
				t.Fatalf("direct correlated viewer-set calls=%d, want 1", direct["dispatch_viewer_projects"])
			}
			if size == 1 {
				smallDirect = direct["dispatch_viewer_projects"]
			} else if direct["dispatch_viewer_projects"] != smallDirect {
				t.Fatalf("direct correlated viewer-set grew from %d to %d", smallDirect, direct["dispatch_viewer_projects"])
			}
		})
	}
	ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		legacy := ruleProjectReadRows(t, tx, `select kind, id from public.dispatch_bm25_item_matches('document', $1, 'fixture', '', true)`, ids[0])
		if len(legacy) != 1 {
			t.Fatalf("5-arg legacy matches=%d, want 1", len(legacy))
		}
		ruleProjectNoRowCalls(t, counter.counts(t))
		counter.reset(t)
		readingOff := ruleProjectReadRows(t, tx, `select kind, id from public.dispatch_bm25_item_matches_for_projects('document', $1, 'fixture', '', true, null)`, ids[0])
		ruleProjectSameRows(t, legacy, readingOff)
		if counter.counts(t)["dispatch_artifact_row_visible"] != 1 {
			t.Fatalf("null viewer set did not take the base artifact fallback: %v", counter.counts(t))
		}
	})
}
