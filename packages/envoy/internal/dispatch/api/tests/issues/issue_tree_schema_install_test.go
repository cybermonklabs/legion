//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

type treeSchemaInstalls struct {
	mu      sync.Mutex
	start   string
	match   string
	at      int
	stage   int
	install func()
}

func (i *treeSchemaInstalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return ctx
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.install == nil {
		return ctx
	}
	if strings.Contains(data.SQL, i.start) {
		i.stage = 0
	}
	if strings.Contains(data.SQL, i.match) {
		i.stage++
		if i.stage == i.at {
			i.install()
		}
	}
	return ctx
}

func (*treeSchemaInstalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

//nolint:paralleltest // it installs the process-wide block schema during page preparation.
func TestIssueTreePagesRetryCompletePreparationAfterSchemaInstalls(t *testing.T) {
	for _, view := range []struct {
		name, query, start, statement string
		at                            int
	}{
		{"ordinary", "", "with recent as (", "with recursive chain (ordinality, artifact_id", 3},
		{"plan", "?view=plan", "with recursive held(key,title,status,parent,path,visible,closed,rank)", "with recursive chain (ordinality, artifact_id", 4},
		{"conversation", "?view=conversation", "), tree as materialized (", "k(kind, id, above_kind, above_id, position)", 1},
		{"children", "?kind=issue", "select exists(select from ancestors where key=$4)", "select exists(select from ancestors where key=$4)", 1},
	} {
		t.Run(view.name, func(t *testing.T) {
			for _, moves := range []int{0, 1, 2} {
				t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
					pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
					installs := &treeSchemaInstalls{start: view.start, match: view.statement, at: view.at}
					handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: installs})
					issue := apitest.CreateInteractionIssue(t, handler, "TREESCHEMA", "A coherent tree", ":::requirement{#r}\nThe issue page lists every open ask.\n:::\n\n"+apitest.SchemaCommentBody+"\n"+strings.ReplaceAll(apitest.SchemaCommentBody, "#c1", "#c4"))
					testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", ":::plan_task{#first}\nPrepare the page.\n:::\n\n:::plan_task{#second}\nVerify the page.\n:::\n\n::::plan_role{#first-role type=\"testing\" model=\"test-model\"}\n"+strings.ReplaceAll(apitest.SchemaCommentBody, "#c1", "#c2")+"::::\n\n::::plan_role{#second-role type=\"testing\" model=\"test-model\"}\n"+strings.ReplaceAll(apitest.SchemaCommentBody, "#c1", "#c3")+"::::\n")
					apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": apitest.SchemaCommentBody}, "alice")
					apitest.CreateAtCutIssue(t, handler, "TREESCHEMA", "A child", map[string]any{"parent": issue.Key})
					target := "/api/v2/issues/" + issue.Key + "/tree" + view.query
					before := apitest.SchemaPageRequest(t, handler, target)
					if before.Code != http.StatusOK {
						t.Fatalf("unchanged tree: %d %s", before.Code, before.Body.Bytes())
					}
					if view.name != "children" && bytes.Contains(before.Body.Bytes(), []byte(`"kind":"note"`)) {
						t.Fatal("the original schema must not supply the callout kind")
					}
					reads := 0
					installs.install = func() {
						reads++
						move := reads
						if move > moves {
							return
						}
						since := 1
						if move == 2 {
							since = pmdoc.BuiltSchemaVersion() + 1
						}
						if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
							t.Error(err)
						}
					}
					response := apitest.SchemaPageRequest(t, handler, target)
					installs.install = nil
					wantReads := 1
					if moves > 0 {
						wantReads *= 2
					}
					if reads != wantReads {
						t.Fatalf("page preparation ran %d stages, want %d complete attempts", reads, wantReads)
					}
					if moves == 2 {
						if response.Code != http.StatusServiceUnavailable || bytes.Contains(response.Body.Bytes(), []byte(`"nodes"`)) || response.Header().Get("ETag") != "" {
							t.Fatalf("two moves: %d %s, want refusal without a page or validator", response.Code, response.Body.Bytes())
						}
						return
					}
					stable := apitest.SchemaPageRequest(t, handler, target)
					if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), stable.Body.Bytes()) || response.Body.Len() > issuetree.MaxBytes {
						t.Fatalf("accepted page differs from the installed-schema page: %d %s; stable %d %s", response.Code, response.Body.Bytes(), stable.Code, stable.Body.Bytes())
					}
					if moves == 1 && view.name != "children" && bytes.Equal(before.Body.Bytes(), stable.Body.Bytes()) {
						t.Fatal("negative control: the effective install changed no schema-dependent page output")
					}
					answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
					if len(answer.Nodes) == 0 {
						t.Fatal("the accepted page has no fixture nodes")
					}
					if moves == 1 && view.name == "conversation" && !slices.ContainsFunc(answer.Nodes, func(node displaymodel.IssueTreeNode) bool {
						return node.Kind == "comment" && bytes.Contains(node.TextTree, []byte(`"kind":"note"`))
					}) {
						t.Fatalf("no comment of the conversation holds its callout's kind: %s", response.Body.Bytes())
					}
					if moves == 1 && view.name != "children" && view.name != "conversation" {
						wantBlocks := []string{"first-role", "second-role"}
						if view.name == "ordinary" {
							wantBlocks = []string{"c1", "c4"}
						}
						found := 0
						for _, node := range answer.Nodes {
							if node.BlockID == wantBlocks[0] || node.BlockID == wantBlocks[1] {
								found++
								if !bytes.Contains(node.TextTree, []byte(`"kind":"note"`)) {
									t.Fatalf("installed block %s lost its callout kind: %s", node.BlockID, node.TextTree)
								}
							}
						}
						if found != 2 {
							t.Fatalf("the schema-sensitive page must contain blocks %v, got %d", wantBlocks, found)
						}
					}
				})
			}
		})
	}
}
