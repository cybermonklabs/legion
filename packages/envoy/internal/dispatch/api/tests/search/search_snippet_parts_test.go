//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type snippetWordEmbedder struct {
	apitest.FakeEmbedder
	word string
}

func (e *snippetWordEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = apitest.DefaultVector()
		if strings.Contains(text, e.word) {
			out[index] = apitest.QueryVector()
		}
	}
	return out, nil
}

func snippetOf(t *testing.T, body displaymodel.SearchResponse, kind, id string) string {
	t.Helper()
	hits := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		if result.Kind == kind && result.ID == id {
			return result.Snippet
		}
		hits = append(hits, result.Kind+" "+result.ID)
	}
	t.Fatalf("the search holds no %s %s; it holds %v", kind, id, hits)
	return ""
}

func TestASnippetKeepsASourceTheSplitWouldReadAsATag(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"search": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "SNAG", "Snippet angles", "")
	message := searchIssueMessage(t, handler, issue.Key, "alice", "Clone <org/repo> and read search.go now.")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, database, embedder)
	body := apitest.SearchResponse(t, handler, url.Values{"q": {"search"}}.Encode())
	if got, want := snippetOf(t, body, "message", message), "Clone &lt;org/repo&gt; and read search.go now."; got != want {
		t.Errorf("the message's snippet is %q; want %q", got, want)
	}
}

func TestASnippetMarksAWordInsideAJoinedName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ shape, word, body, want string }{
		{"dotted", "slub", "Refit R:DS-wq-queue.slub-flushwq-fallible.1 after the split.", "DS-wq-queue.<mark>slub</mark>-flushwq-fallible.1"},
		{"colon", "read", "The scope users:read.email is missing.", "users:<mark>read</mark>.email"},
		{"slash", "search", "Read packages/envoy/internal/search.go first.", "internal/<mark>search</mark>.go"},
	} {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{row.word: apitest.QueryVector()}}
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
			issue := apitest.CreateInteractionIssue(t, handler, "SNIP", "Snippet parts", "")
			message := searchIssueMessage(t, handler, issue.Key, "alice", row.body)
			apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message, apitest.AngledVector(0.9, 2))
			apitest.ProcessAllPending(t, database, embedder)
			body := apitest.SearchResponse(t, handler, url.Values{"q": {row.word}}.Encode())
			if snippet := snippetOf(t, body, "message", message); !strings.Contains(snippet, row.want) {
				t.Errorf("q=%s: the message's snippet is %q; want it to hold %q", row.word, snippet, row.want)
			}
		})
	}
}

func TestASnippetThatMarksAWordIsNotCutAgain(t *testing.T) {
	t.Parallel()
	embedder := &snippetWordEmbedder{word: "keeper"}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "SNAP", "Snippet control", "")
	plain := apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	joined := apitest.SearchComment(t, handler, issue.Key, "alice", "The keeper refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight.")
	apitest.ProcessAllPending(t, database, embedder)

	body := apitest.SearchResponse(t, handler, url.Values{"q": {"keeper"}}.Encode())
	if got, want := snippetOf(t, body, "comment", plain), "The lighthouse <mark>keeper</mark> logs the tide at dawn."; got != want {
		t.Errorf("the plain comment's snippet is %q; want %q", got, want)
	}
	if got, want := snippetOf(t, body, "comment", joined), "The <mark>keeper</mark> refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight."; got != want {
		t.Errorf("the joined comment's snippet for keeper alone is %q; want %q", got, want)
	}
	body = apitest.SearchResponse(t, handler, url.Values{"q": {"keeper slub"}}.Encode())
	if got, want := snippetOf(t, body, "comment", joined), "The <mark>keeper</mark> refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight."; got != want {
		t.Errorf("the joined comment's snippet is %q; want %q", got, want)
	}
}

func TestThePartsGateAdmitsOnlyATextThatHoldsAWordOfTheQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, row := range []struct {
		text, query string
		want        bool
	}{
		{"see R:DS-wq-queue.slub-flushwq-fallible.1 now", "fallible", true},
		{"Notes on Slub.Cache sizing", "slub cache", true},
		{"open example.com/x at 12:30 for the notes", "wibbleflorp", false},
		{"plain words only, nothing joined", "plain", false},
		{"see happy.go", "happy", true},
		{"read internal/query/plan.go first", "query", true},
		{"the policy.yaml file", "policy", true},
		{"registry/auth.go holds it", "registry", true},
		{"the dying.go file", "dying", false},
	} {
		var admitted bool
		if err := database.Pool.QueryRow(ctx, `
			with q as (select websearch_to_tsquery('english', $2) as tsq)
			select `+searchkit.SearchPartsGateSQLForTest+`
			  from (select $1::text as text, true as is_free, ''::text as headline, 'S'::text as start_sel) p`,
			row.text, row.query).Scan(&admitted); err != nil {
			t.Fatalf("read the gate for %q and %q: %v", row.text, row.query, err)
		}
		if admitted != row.want {
			t.Errorf("the gate admits %q for %q: %v; want %v", row.text, row.query, admitted, row.want)
		}
	}
}
