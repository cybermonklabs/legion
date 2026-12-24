package api

import (
	"context"
	"net/url"
	"strings"
	"testing"

	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/sqltest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type snippetWordEmbedder struct {
	sqltest.FakeEmbedder
	word string
}

func (e *snippetWordEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = sqltest.DefaultVector()
		if strings.Contains(text, e.word) {
			out[index] = sqltest.QueryVector()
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
	embedder := &sqltest.FakeEmbedder{Vectors: map[string][]float32{"search": sqltest.QueryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SNAG", "Snippet angles", "")
	message := searchIssueMessage(t, handler, issue.Key, "alice", "Clone <org/repo> and read search.go now.")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message, sqltest.AngledVector(0.9, 2))
	processAllPending(t, database, embedder)
	body := searchResponse(t, handler, url.Values{"q": {"search"}}.Encode())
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
			embedder := &sqltest.FakeEmbedder{Vectors: map[string][]float32{row.word: sqltest.QueryVector()}}
			handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
			issue := createInteractionIssue(t, handler, "SNIP", "Snippet parts", "")
			message := searchIssueMessage(t, handler, issue.Key, "alice", row.body)
			embedWindowsAs(t, database, embedder, "message_block", "message/"+message, sqltest.AngledVector(0.9, 2))
			processAllPending(t, database, embedder)
			body := searchResponse(t, handler, url.Values{"q": {row.word}}.Encode())
			if snippet := snippetOf(t, body, "message", message); !strings.Contains(snippet, row.want) {
				t.Errorf("q=%s: the message's snippet is %q; want it to hold %q", row.word, snippet, row.want)
			}
		})
	}
}

func TestASnippetThatMarksAWordIsNotCutAgain(t *testing.T) {
	t.Parallel()
	embedder := &snippetWordEmbedder{word: "keeper"}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SNAP", "Snippet control", "")
	plain := searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	joined := searchComment(t, handler, issue.Key, "alice", "The keeper refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight.")
	processAllPending(t, database, embedder)

	body := searchResponse(t, handler, url.Values{"q": {"keeper"}}.Encode())
	if got, want := snippetOf(t, body, "comment", plain), "The lighthouse <mark>keeper</mark> logs the tide at dawn."; got != want {
		t.Errorf("the plain comment's snippet is %q; want %q", got, want)
	}
	if got, want := snippetOf(t, body, "comment", joined), "The <mark>keeper</mark> refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight."; got != want {
		t.Errorf("the joined comment's snippet for keeper alone is %q; want %q", got, want)
	}
	body = searchResponse(t, handler, url.Values{"q": {"keeper slub"}}.Encode())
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
			select `+searchroutes.SearchPartsGateSQL+`
			  from (select $1::text as text, true as is_free, ''::text as headline, 'S'::text as start_sel) p`,
			row.text, row.query).Scan(&admitted); err != nil {
			t.Fatalf("read the gate for %q and %q: %v", row.text, row.query, err)
		}
		if admitted != row.want {
			t.Errorf("the gate admits %q for %q: %v; want %v", row.text, row.query, admitted, row.want)
		}
	}
}
