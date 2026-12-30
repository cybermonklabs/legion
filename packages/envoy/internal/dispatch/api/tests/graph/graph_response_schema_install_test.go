//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const graphSchemaDecision = "::::decision{#d1}\nWe keep one ledger.\n\n:::callout{#c1}\nInside the callout.\n:::\n::::\n"

type graphResponseInstalls struct {
	mu      sync.Mutex
	match   string
	reads   int
	install func(int)
}

func (i *graphResponseInstalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) == nil || !strings.Contains(data.SQL, i.match) {
		return ctx
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.reads++
	if i.install != nil {
		i.install(i.reads)
	}
	return ctx
}

func (*graphResponseInstalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (i *graphResponseInstalls) Read(t *testing.T, handler http.Handler, target string, install func(int)) (*httptest.ResponseRecorder, int) {
	t.Helper()
	i.mu.Lock()
	i.reads, i.install = 0, install
	i.mu.Unlock()
	response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Counted: true})
	i.mu.Lock()
	defer i.mu.Unlock()
	reads := i.reads
	i.install = nil
	return response, reads
}

func installCalloutKindSince(t *testing.T, since int) {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
		t.Errorf("install the schema whose callout kind is creatable from %d: %v", since, err)
	}
}

type graphResponseCase struct {
	path     func(issue, block string) string
	match    string
	tree     string
	priority bool
}

func requireGraphResponseUnderOneSchema(t *testing.T, read graphResponseCase) {
	t.Helper()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	trace := &graphResponseInstalls{match: read.match}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: trace})
	apitest.CreateReferenceAPIProject(t, handler, "SCHEMA")
	issue := apitest.CreateSpecIssue(t, handler, "SCHEMA", graphSchemaDecision)
	block := "dispatch://" + issue.Key + "/spec#b-d1"
	if read.priority {
		apitest.CreateTestPriority(t, handler, map[string]any{
			"id": "schema", "title": "Schema", "description": apitest.SchemaCommentBody + "\nSee " + block + ".",
		}, "alice")
	}
	target := read.path(issue.Key, block)

	unchanged, per := trace.Read(t, handler, target, nil)
	if unchanged.Code != http.StatusOK || per == 0 {
		t.Fatalf("GET %s unchanged: status=%d, %d producer reads, body=%s; want 200 through the producer", target, unchanged.Code, per, unchanged.Body.Bytes())
	}
	if tree, held := apitest.ValueAt(t, unchanged, read.tree); !held || bytes.Contains(tree, []byte(`"kind":"note"`)) {
		t.Fatalf("GET %s unchanged: %s=%s (held %t), want the tree without the uninstalled kind", target, read.tree, tree, held)
	}

	api.ServerDetachedForTest(served).Wait()
	pmdoc.ForgetDisplayTreesForTest()
	stored := apitest.CountRows(t, database, "select count(*) from text_trees")
	refused, reads := trace.Read(t, handler, target, func(at int) {
		switch at {
		case 1:
			installCalloutKindSince(t, 1)
		case per + 1:
			installCalloutKindSince(t, pmdoc.BuiltSchemaVersion()+1)
		}
	})
	if reads != 2*per {
		t.Fatalf("GET %s with an install in each attempt ran its producer %d times, want %d: the whole preparation once more", target, reads, 2*per)
	}
	if refused.Code != http.StatusServiceUnavailable || refused.Header().Get("ETag") != "" ||
		!strings.Contains(refused.Body.String(), docs.ErrSchemaChangedDuringRead.Error()) ||
		bytes.Contains(refused.Body.Bytes(), []byte(`_tree"`)) {
		t.Fatalf("GET %s after two installs: status=%d ETag=%q body=%s, want the read-again 503 with no tree or validator",
			target, refused.Code, refused.Header().Get("ETag"), refused.Body.Bytes())
	}
	api.ServerDetachedForTest(served).Wait()
	if after := apitest.CountRows(t, database, "select count(*) from text_trees"); after != stored {
		t.Fatalf("GET %s after two installs stored %d display trees, want none from an overtaken attempt", target, after-stored)
	}

	pmdoc.ForgetDisplayTreesForTest()
	installed, reads := trace.Read(t, handler, target, func(at int) {
		if at == 1 {
			installCalloutKindSince(t, 1)
		}
	})
	if reads != 2*per {
		t.Fatalf("GET %s with one install ran its producer %d times, want %d: the whole preparation once more", target, reads, 2*per)
	}
	if installed.Code != http.StatusOK {
		t.Fatalf("GET %s with one install: status=%d body=%s, want 200", target, installed.Code, installed.Body.Bytes())
	}
	if tree, held := apitest.ValueAt(t, installed, read.tree); !held || !bytes.Contains(tree, []byte(`"kind":"note"`)) {
		t.Fatalf("GET %s with one install: %s=%s (held %t), want the installed kind", target, read.tree, tree, held)
	}
	clean := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	if clean.Code != http.StatusOK || !bytes.Equal(installed.Body.Bytes(), clean.Body.Bytes()) || installed.Header().Get("ETag") != clean.Header().Get("ETag") {
		t.Fatalf("GET %s with one install answered %d %q %s, want the unchanged read under the installed schema: %d %q %s", target,
			installed.Code, installed.Header().Get("ETag"), installed.Body.Bytes(), clean.Code, clean.Header().Get("ETag"), clean.Body.Bytes())
	}
	if etag := installed.Header().Get("ETag"); etag != "" {
		apitest.RequireNotModified(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: etag}), etag, "GET "+target+" with the installed validator")
	}
}

const graphPlacementRead = "with recursive chain (ordinality, artifact_id, block_id, parent_block_id, projected, depth)"

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestAReferencesReadRepeatsItsWholePreparationAfterAnInstall(t *testing.T) {
	for _, view := range []string{"edges", "node"} {
		t.Run(view, func(t *testing.T) {
			requireGraphResponseUnderOneSchema(t, graphResponseCase{
				path: func(_, block string) string {
					query := url.Values{"to": {block}}
					if view == "node" {
						query.Set("view", "node")
					}
					return "/api/v1/references?" + query.Encode()
				},
				match: graphPlacementRead,
				tree:  "node.text_tree",
			})
		})
	}
}

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestADecisionsReadRepeatsItsWholePreparationAfterAnInstall(t *testing.T) {
	for _, row := range []struct{ name, path, tree string }{
		{"v1", "/api/v1/issues/%s/decisions", "entries.0.text_tree"},
		{"v2", "/api/v2/issues/%s/decisions?include=open_questions", "items.0.text_tree"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireGraphResponseUnderOneSchema(t, graphResponseCase{
				path:  func(issue, _ string) string { return strings.Replace(row.path, "%s", issue, 1) },
				match: "a.session_id, a.slug, a.kind, a.is_primary,",
				tree:  row.tree,
			})
		})
	}
}

const graphBlockTextsRead = "select d.node_id, d.artifact_id::text, d.block_id, held.text"

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestAReferenceTargetsReadRepeatsItsWholePreparationAfterAnInstall(t *testing.T) {
	for _, row := range []struct{ name, path, tree string }{
		{"v1", "/api/v1/reference-targets?", "targets.0.text_tree"},
		{"v2", "/api/v2/reference-targets?", "items.0.text_tree"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireGraphResponseUnderOneSchema(t, graphResponseCase{
				path: func(_, block string) string {
					return row.path + url.Values{"ref": {block, block + "@v1"}}.Encode()
				},
				match: graphBlockTextsRead,
				tree:  row.tree,
			})
		})
	}
}

//nolint:paralleltest // it installs the process-wide block schema during a request.
func TestAPrioritiesReadRepeatsItsWholePreparationAfterAnInstall(t *testing.T) {
	for _, row := range []struct{ name, path, tree string }{
		{"v1", "/api/v1/priorities", "priorities.0.description_tree"},
		{"v2", "/api/v2/priorities?limit=50", "items.0.description_tree"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireGraphResponseUnderOneSchema(t, graphResponseCase{
				path:     func(_, _ string) string { return row.path },
				match:    graphBlockTextsRead,
				tree:     row.tree,
				priority: true,
			})
		})
	}
}
