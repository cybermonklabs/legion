//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type beforeTheRewordings struct {
	act func()
	ran atomic.Bool
}

func (*beforeTheRewordings) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*beforeTheRewordings) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *beforeTheRewordings) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, _ := store.CallersStatements(data.Batch)
	for _, statement := range queued {
		if statement.SQL == rows.RewordingsUnchecked && h.act != nil && h.ran.CompareAndSwap(false, true) {
			h.act()
		}
	}
	return ctx
}

func (*beforeTheRewordings) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*beforeTheRewordings) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func readAsk(t *testing.T, handler http.Handler, target, id string) (rewritten, saved bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, strings.ReplaceAll(target, "{id}", id), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the read answered %d: %s", response.Code, response.Body.String())
	}
	var tree any
	if err := json.Unmarshal(response.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	ask := askIn(tree, id)
	if ask == nil {
		t.Fatalf("the answer does not hold the ask: %s", response.Body.String())
	}
	options, err := json.Marshal(ask["options"])
	if err != nil {
		t.Fatal(err)
	}
	rewrite, _ := ask["rewrite"].(map[string]any)
	return rewrite["state"] == model.RewriteRewritten, strings.Contains(string(options), "with the failing test")
}

func askIn(tree any, id string) map[string]any {
	switch value := tree.(type) {
	case map[string]any:
		if _, options := value["options"]; options && value["id"] == id {
			return value
		}
		for _, held := range value {
			if found := askIn(held, id); found != nil {
				return found
			}
		}
	case []any:
		for _, held := range value {
			if found := askIn(held, id); found != nil {
				return found
			}
		}
	}
	return nil
}

// A Rewrite that commits while a request reads its ask is in the answer whole or not at all: the page
// draws the saved question from the Rewrite and the options from the ask.
func TestAReadDuringARewriteShowsTheAskAtOneMoment(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	hook := &beforeTheRewordings{}
	reader, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, rig.Database, hook)})
	onIssue := "/issues/" + rig.Issue + "/asks"
	onDocument := "/artifacts/" + apitest.UploadDocument(t, rig.Handler, "/api/v1/projects/RWD", "brief.md", "# Brief\n\nThe store holds the held texts.\n").Artifact.ID + "/asks"
	beside := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "# Notes\n\nThe store holds the held texts.\n").Artifact.ID
	for _, read := range []struct{ name, on, target string }{
		{"the issue's asks", onIssue, "/api/v1" + onIssue},
		{"the asks beside one document of the issue", onIssue, "/api/v1" + onIssue + "?state=all&document=" + beside + "&include_issue_open=1"},
		{"the issue's asks with their threads", onIssue, "/api/v1" + onIssue + "?thread=1"},
		{"a page of the issue's threads", onIssue, "/api/v1" + onIssue + "?thread=1&order=activity&limit=50"},
		{"the issue's asks on v2", onIssue, "/api/v2" + onIssue},
		{"the issue's asks with their threads on v2", onIssue, "/api/v2" + onIssue + "?include=thread"},
		{"the document's asks", onDocument, "/api/v1" + onDocument},
		{"the document's asks on v2", onDocument, "/api/v2" + onDocument},
		{"the document's asks with their threads on v2", onDocument, "/api/v2" + onDocument + "?include=thread"},
		{"the ask", onIssue, "/api/v1/asks/{id}"},
		{"the ask on v2", onIssue, "/api/v2/asks/{id}"},
		{"the asks of every project", onIssue, "/api/v2/asks?state=open"},
		{"the Inbox", onIssue, "/api/v1/inbox"},
	} {
		t.Run(read.name, func(t *testing.T) {
			id := rig.AskAt("/api/v1"+read.on, nil)
			hook.ran.Store(false)
			hook.act = func() {
				rig.Rewrite(id)
				rig.WaitRewrite(id, model.RewriteRewritten)
			}
			rewritten, saved := readAsk(t, reader, read.target, id)
			hook.act = nil
			if !hook.ran.Load() {
				t.Fatal("no Rewrite ran during the read")
			}
			if rewritten != saved {
				t.Errorf("the answer says rewritten: %t, and holds the options of the Rewrite: %t", rewritten, saved)
			}
			if rewritten, saved := readAsk(t, reader, read.target, id); !rewritten || !saved {
				t.Errorf("the next read says rewritten: %t, and holds the options of the Rewrite: %t", rewritten, saved)
			}
		})
	}
}
