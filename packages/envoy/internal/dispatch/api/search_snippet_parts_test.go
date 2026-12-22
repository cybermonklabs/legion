package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// snippetWordEmbedder embeds every text that holds word near the query word's own vector, and
// every other text far from it, so the meaning arm finds exactly the texts that hold word.
type snippetWordEmbedder struct {
	fakeEmbedder
	word string
}

func (e *snippetWordEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = defaultVector()
		if strings.Contains(text, e.word) {
			out[index] = queryVector()
		}
	}
	return out, nil
}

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

// snippetServer starts a server whose searches embed with embedder, its search bounds past the run
// (r3RoutesUnbounded): these tests read what a search answers, and the 38 or so statements of a
// search on a test database a busy machine shares can outlast production's 4.5 s bound.
func snippetServer(t *testing.T, embedder embed.Embedder) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	r3RoutesUnbounded(served)
	return handler, database
}

// A hit whose text holds an angled path, `<org/repo>`, which the substitution turns into a tag,
// keeps the snippet the first headline gives: the split text's parser reads a tag where the
// stored text reads none, so the second headline stands for no range of the stored text
// (pmdoc.PartsHeadline). The message is found by the meaning list alone, as the rows above are.
//
// Negative control, seen failing: without the tag check in PartsHeadline, the snippet writes the
// angled path's bytes over with the view's spaces, `Clone   and read …`.
func TestASnippetKeepsASourceTheSplitWouldReadAsATag(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"search": queryVector()}}
	handler, database := snippetServer(t, embedder)
	issue := createInteractionIssue(t, handler, "SNAG", "Snippet angles", "")
	message := searchIssueMessage(t, handler, issue.Key, "alice", "Clone <org/repo> and read search.go now.")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message, angledVector(0.9, 2))
	processAllPending(t, database, embedder)
	// The load's stand-in: the search's meaning and keyword statements wait 6 s on held tables.
	releaseMeaning, releaseKeyword := holdMeaningStatements(t, database), holdKeywordStatements(t, database)
	time.AfterFunc(6*time.Second, func() { releaseMeaning(); releaseKeyword() })
	body := searchResponse(t, handler, url.Values{"q": {"search"}}.Encode())
	// The snippet escapes the angles, as it does for any raw HTML of a body.
	if got, want := snippetOf(t, body, "message", message), "Clone &lt;org/repo&gt; and read search.go now."; got != want {
		t.Errorf("the message's snippet is %q; want %q", got, want)
	}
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
			handler, database := snippetServer(t, embedder)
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
// Negative control, seen failing: a second headline cut whatever the first marked, in SQL, marks
// `slub` in the joined comment's snippet. The Go gate beside it (`strings.Contains(headlineParts,
// start)`, search.go) has no control: the SQL cuts no second headline for a row whose first marks
// something, so the gate only saves the work of setting back a second headline that marks
// nothing, and taking it out changes no answer these rows read.
func TestASnippetThatMarksAWordIsNotCutAgain(t *testing.T) {
	t.Parallel()
	embedder := &snippetWordEmbedder{word: "keeper"}
	handler, database := snippetServer(t, embedder)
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

// The second headline is cut only from a text that holds a lexeme of the query, in any case
// (searchPartsGateSQL): a hit the meaning list found for words its text does not hold pays no
// second ts_headline, however many names its text joins, while a joined name that holds the
// query's word still gets one. The stemmer writes a final `y` after a consonant as `i`, so a stem
// ending in `i` is tested with that `i` written back as `y` as well, which admits `query`,
// `policy`, `registry` and their like. A word neither form reaches (`die` of `dying`) leaves its
// part unmarked, as before the second headline.
//
// Negative controls, each seen failing: the gate as the joined name alone
// (`p.text ~ '[[:alnum:]][.:/][[:alnum:]]'`) admits the unrelated text; the gate without the `y`
// form refuses the query, policy and registry rows.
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
			select `+searchPartsGateSQL+`
			  from (select $1::text as text, true as is_free, ''::text as headline, 'S'::text as start_sel) p`,
			row.text, row.query).Scan(&admitted); err != nil {
			t.Fatalf("read the gate for %q and %q: %v", row.text, row.query, err)
		}
		if admitted != row.want {
			t.Errorf("the gate admits %q for %q: %v; want %v", row.text, row.query, admitted, row.want)
		}
	}
}
