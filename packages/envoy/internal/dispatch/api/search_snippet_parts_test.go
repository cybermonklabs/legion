package api

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// snippetOf answers the snippet of the hit of kind and id in a search's answer, keywords and
// meaning both, and fails the test where the search holds no such hit.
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

// A hit whose query word Postgres's parser keeps inside a longer token, a host, a file path or a
// URL, has that word marked in its snippet: ts_headline marks no part of such a token, so where
// its headline marks nothing, the snippet is cut again from the same text with each `.`, `:` or
// `/` between two letters or digits read as a space, and its marks set back into the text as
// written. Each message is found by the meaning list alone, its window embedded near the query, as a
// hit found through a part of a joined name is: no keyword list holds a lexeme for the part.
//
// Negative control: the release before marks nothing in any of the three snippets, as the
// headline of the text as written holds no mark.
func TestASnippetMarksAWordInsideAJoinedName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ shape, word, body, want string }{
		{"dotted", "slub", "Refit R:DS-wq-queue.slub-flushwq-fallible.1 after the split.", "DS-wq-queue.<mark>slub</mark>-flushwq-fallible.1"},
		{"colon", "read", "The scope users:read.email is missing.", "users:<mark>read</mark>.email"},
		{"slash", "search", "Read packages/envoy/internal/search.go first.", "internal/<mark>search</mark>.go"},
	} {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			embedder := &fakeEmbedder{vectors: map[string][]float32{row.word: queryVector()}}
			handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
			issue := createInteractionIssue(t, handler, "SNIP", "Snippet parts", "")
			message := searchIssueMessage(t, handler, issue.Key, "alice", row.body)
			embedWindowsAs(t, database, embedder, "message_block", "message/"+message, angledVector(0.9, 2))
			processAllPending(t, database, embedder)
			body := searchResponse(t, handler, url.Values{"q": {row.word}}.Encode())
			if snippet := snippetOf(t, body, "message", message); !strings.Contains(snippet, row.want) {
				t.Errorf("q=%s: the message's snippet is %q; want it to hold %q", row.word, snippet, row.want)
			}
		})
	}
}

// A hit whose headline marks a word keeps that headline, byte for byte, and is not cut a second
// time: where the text also writes a joined name holding the second query word, that part stays
// unmarked, since the first headline marked something. A hit whose second headline marks nothing
// either keeps the first headline, and so does one whose text joins no name: the plain comment is
// a sanity check of the snippet itself, since its text holds no `.`, `:` or `/` between two
// letters or digits and the SQL cuts no second headline for it, whatever the gates do.
//
// Negative controls, each seen failing: a second headline cut whatever the first marked, in SQL,
// marks `slub` in the joined comment's snippet; the Go gate taken out, so that a second headline
// that marks nothing is set back in place of the first, leaves the joined comment's snippet
// without its `keeper` mark.
func TestASnippetThatMarksAWordIsNotCutAgain(t *testing.T) {
	t.Parallel()
	embedder := &wordEmbedder{word: "keeper"}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SNAP", "Snippet control", "")
	plain := searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	joined := searchComment(t, handler, issue.Key, "alice", "The keeper refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight.")
	processAllPending(t, database, embedder)

	body := searchResponse(t, handler, url.Values{"q": {"keeper"}}.Encode())
	if got, want := snippetOf(t, body, "comment", plain), "The lighthouse <mark>keeper</mark> logs the tide at dawn."; got != want {
		t.Errorf("the plain comment's snippet is %q; want %q", got, want)
	}
	// The joined comment's own query: its first headline marks keeper, and the second, cut
	// because its text joins a name, marks nothing of `keeper slub` outside that name.
	if got, want := snippetOf(t, body, "comment", joined), "The <mark>keeper</mark> refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight."; got != want {
		t.Errorf("the joined comment's snippet for keeper alone is %q; want %q", got, want)
	}
	body = searchResponse(t, handler, url.Values{"q": {"keeper slub"}}.Encode())
	if got, want := snippetOf(t, body, "comment", joined), "The <mark>keeper</mark> refits R:DS-wq-queue.slub-flushwq-fallible.1 tonight."; got != want {
		t.Errorf("the joined comment's snippet is %q; want %q", got, want)
	}
}
