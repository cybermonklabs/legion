package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The migration that adds the words of a run joined by dots or colons to search_items, which
// reopens the refresh's record.
const searchItemsDottedWordsVersion = 20261217145206

// search_token_words adds, after the words of the parser's slash-joined and URL tokens, the words of
// each run between white space that holds a letter and a dot or a colon between two letters or
// digits, read with every character but a letter, a digit, `-` and `_` as a space: R:DS-wq-queue.slub-
// flushwq-fallible.1 adds `R DS-wq-queue slub-flushwq-fallible 1`, whose tokens are the ones a query
// of a part of the run makes, side by side. A run of numbers alone (1.5.1), a word a sentence's stop
// ends (`done.`) and a run with no dot or colon add nothing. A path the parser read whole as a file
// keeps its slash words, its file name whole among them, and adds only the words its slash words
// lack, the split of each dotted one (`search go`), so a path's words count once, as a plain
// mention's do; a URL adds the split of the whole run.
//
// Negative control: the slash and URL tokens alone (search_token_words of 20261217015906) fail every
// row that writes a dotted run; a split at the dot alone, keeping the colon and the slash, fails the
// record and the CI run's URL; a split of a path's whole run, as the first version of this change
// made, adds `packages envoy internal` a second time and fails both paths. A comment's address,
// whose run holds no dot and no colon between two letters or digits, keeps its slash words alone.
func TestSearchTokenWordsAddTheWordsOfARunJoinedByDotsOrColons(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	for body, want := range map[string]string{
		"Refit R:DS-wq-queue.slub-flushwq-fallible.1 after the split":                 "R DS-wq-queue slub-flushwq-fallible 1",
		"a well-known node.js note":                                                   "node js",
		"see BankSourceCases.single, then the rest":                                   "BankSourceCases single",
		"The run https://github.com/example/orrery/actions/runs/49755476314 failed.":  "https github com example orrery actions runs 49755476314",
		"read packages/envoy/internal/search.go first":                                "packages envoy internal search.go\nsearch go",
		"see scripts/genv.py here":                                                    "scripts genv.py\ngenv py",
		"the ruling dispatch://BET-2692/comment/07a7aaf4-d37e-4626-ae11-1c8f42c05221": "comment 07a7aaf4-d37e-4626-ae11-1c8f42c05221",
		"version 1.5.1 at 12.5":                                                       "",
		"Done. Next: more":                                                            "",
		"cybermonklabs/legion stays":                                                  "cybermonklabs legion",
		"no separator at all":                                                         "",
	} {
		var got string
		if err := store.Pool.QueryRow(context.Background(), `select search_token_words($1)`, body).Scan(&got); err != nil {
			t.Fatalf("search_token_words(%q): %v", body, err)
		}
		if got != want {
			t.Errorf("search_token_words(%q) = %q, want %q", body, got, want)
		}
	}
}

// A row of an item whose text writes a dotted run and no slash holds the run's words: the issue
// titled with R:DS-wq-queue.slub-flushwq-fallible.1 matches the phrase a query of
// `"slub-flushwq-fallible.1"` makes, and still matches the run's own tokens whole. Every row is the
// one the design's expression gives (searchtest.ExpectedItemsQuery).
//
// Negative control: the trigger's test of 20261217015906, which parses only a text that holds a
// `/`, leaves the issue's row without the words and fails the text, the phrase and the expectation.
func TestSearchTableAddsTheWordsOfADottedRunWithoutASlash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Refit R:DS-wq-queue.slub-flushwq-fallible.1 after the split")
	drainSearchItems(t, store)

	var text string
	var byPart, byWhole bool
	if err := store.Pool.QueryRow(ctx, `
		select text, search @@ websearch_to_tsquery('english', '"slub-flushwq-fallible.1"'),
		       search @@ websearch_to_tsquery('english', '"R:DS-wq-queue.slub-flushwq-fallible.1"')
		  from search_items where kind = 'issue' and id = $1`, issue).Scan(&text, &byPart, &byWhole); err != nil {
		t.Fatalf("read the issue's row: %v", err)
	}
	if !strings.HasSuffix(text, "\nR DS-wq-queue slub-flushwq-fallible 1") {
		t.Errorf("the issue's text = %q, want it to end with the run's words on a line of their own", text)
	}
	if !byPart || !byWhole {
		t.Errorf("the issue's vector matches the part %v and the whole run %v; want both", byPart, byWhole)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// The migration that adds the dotted runs' words reopens the refresh, so the rows written before it
// take them: a database whose search table holds a row and whose refresh had finished reads not
// done after it, with no cursor; a database with no search item still reads done, and never runs a
// pass. Where 20261217015906 and this migration run in one boot, the one record they share is open
// once, and one pass writes both changes.
//
// Negative control: the migration without its update of search_items_refresh leaves the first
// database's record done.
func TestSearchTableRefreshReopensForTheDottedWords(t *testing.T) {
	t.Parallel()
	t.Run("a database with no search item reads done", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, latestVersion)
		if kind, id, done, completed := searchItemsRefreshRecord(t, store); !done || !completed || kind != "" || id != "" {
			t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want done with completed_at and no cursor",
				kind, id, done, completed)
		}
	})
	t.Run("a database whose refresh had finished reads not done", func(t *testing.T) {
		t.Parallel()
		before := migrationBefore(t, searchItemsDottedWordsVersion)
		store := openMigratedTestStore(t, before)
		seedSearchItemsExec(t, store, "a row and a finished refresh", `
			insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
			values ('issue', 'SRCH-1', 'SRCH', 'SRCH-1', now(), 'issue', 'SRCH-1', 'srch 1 notes', 'SRCH-1 Notes',
			        to_tsvector('english', 'SRCH-1 Notes'));
			update search_items_refresh set kind = 'message', id = 'zzz', done = true, completed_at = now()`)
		migrateAbove(t, store, before, searchItemsDottedWordsVersion)
		if kind, id, done, completed := searchItemsRefreshRecord(t, store); done || completed || kind != "" || id != "" {
			t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want open with no cursor",
				kind, id, done, completed)
		}
	})
}

// The words of a text that ends with its words are those words again, so the trigger, which adds
// nothing to a text that already ends with them, stores a row inserted again as it was. This holds
// by construction: the run words are read from the text and from the token words together, so the
// dotted words of a token's line (`pkg.v2` in the line of the parser's file token `pkg.v2/handler.go`,
// which starts after the `_` of `my_pkg`) are among the words the first time as well, and a run's
// line holds no dot or colon. Each case is a text whose path or URL token the parser starts after a
// `_` or a `--`, beside a path, a URL ending a markdown link, a dotted name and a record's name; the
// first case also goes through the trigger: deleted and inserted again, its row is unchanged.
//
// Negative control: the first version of this change, which read the runs of the text alone and
// left out a run's line that is a part of another's, answers `pkg v2` and its like a second time for
// the first six cases and fails them, and its trigger appends the words block again.
func TestSearchTokenWordsOfATextEndingInItsWordsAreThoseWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	for _, body := range []string{
		"see my_pkg.v2/handler.go now",
		"path tests_e2e.d/run.sh",
		"see README_v1.2/notes",
		"x_a.b/c",
		"a.b/c.d and e_f.g/h",
		"foo--github.com/a/b).",
		"read packages/envoy/internal/search.go first",
		"See [the fix](https://github.com/example/orrery/pull/7).",
		"see BankSourceCases.single, then the rest",
		"Refit R:DS-wq-queue.slub-flushwq-fallible.1 after the split",
	} {
		var words, again string
		if err := store.Pool.QueryRow(ctx, `select w, search_token_words($1 || E'\n' || w) from search_token_words($1) w`, body).Scan(&words, &again); err != nil {
			t.Fatalf("search_token_words of %q and of it with its words: %v", body, err)
		}
		if words == "" {
			t.Errorf("search_token_words(%q) is empty; the case needs words to test", body)
		}
		if again != words {
			t.Errorf("search_token_words(%q) = %q, but of the text ending with those words = %q", body, words, again)
		}
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const columns = `kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search`
	if _, err := tx.Exec(ctx, `
		insert into search_items (`+columns+`)
		values ('comment', 'c-my-pkg', 'SRCH', 'SRCH-1', now(), 'comment', 'c-my-pkg', 'srch 1 notes',
		        'see my_pkg.v2/handler.go now', to_tsvector('english', 'see my_pkg.v2/handler.go now'))`); err != nil {
		t.Fatalf("insert the comment's row: %v", err)
	}
	if _, err := tx.Exec(ctx, `create temporary table stored on commit drop as select `+columns+` from search_items where id = 'c-my-pkg'`); err != nil {
		t.Fatalf("keep the stored row: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from search_items where id = 'c-my-pkg'`); err != nil {
		t.Fatalf("delete the row: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into search_items (`+columns+`) select `+columns+` from stored`); err != nil {
		t.Fatalf("insert the stored row again: %v", err)
	}
	var storedText, againText string
	var same bool
	if err := tx.QueryRow(ctx, `
		select s.text, a.text, (a.text, a.search) = (s.text, s.search)
		  from stored s join search_items a using (kind, id)`).Scan(&storedText, &againText, &same); err != nil {
		t.Fatalf("compare the rows: %v", err)
	}
	if !same {
		t.Errorf("the comment's row inserted again: text %q; stored %q", againText, storedText)
	}
}

// searchWordsCost is how long query takes over body, run with body as $1 in tx under ctx, which
// with tx's statement bound ends a cost that grows with the square of the input in seconds rather
// than minutes.
func searchWordsCost(ctx context.Context, t *testing.T, tx pgx.Tx, query, body string) time.Duration {
	t.Helper()
	started := time.Now()
	if _, err := tx.Exec(ctx, query, body); err != nil {
		t.Fatalf("%s over %d bytes: %v", query, len(body), err)
	}
	return time.Since(started)
}

// dottedRunsUpTo is runs of the form `see modN.fnN`, each a distinct dotted run, up to bytes long.
func dottedRunsUpTo(bytes int) (text, last string) {
	var b strings.Builder
	for i := 0; ; i++ {
		run := fmt.Sprintf("see mod%d.fn%d ", i, i)
		if b.Len()+len(run) > bytes {
			return b.String(), last
		}
		b.WriteString(run)
		last = fmt.Sprintf("mod%d fn%d", i, i)
	}
}

// The words of large texts cost a few times the parser's own pass over them: an 8,000-line log of
// timestamps and dotted names (about 640 KB), 32,000 distinct dotted runs (about 650 KB) and 16,000
// copies of `e.g.` each take at most ten times what ts_parse takes over the same text, and a
// second besides. search_token_words runs in search_items' trigger, which every writer reaches
// under one advisory lock and with no statement timeout, so its cost is the time every other search
// write waits; the bound is the parser's pass because the slash words, the version before, cost
// about that pass. The ratio is read on one connection, so a loaded machine slows both sides alike,
// and the first version of this change failed it a hundredfold. Each input is one step with a
// deadline of its own and its transaction rolled back whatever happens, so a failure ends in
// seconds.
//
// Negative control: the first version of this change, which compared every run with every other
// run, takes the log about 40 s and the 32,000 runs about 158 s against a parser's pass of a tenth
// of a second, and fails each step at its 10 s statement bound, the whole test in about 35 s.
func TestSearchTokenWordsCostASmallMultipleOfTheParsersPass(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	var log strings.Builder
	for i := range 8000 {
		fmt.Fprintf(&log, "2026-12-17T12:%02d:%02d.%03dZ INFO worker.Drain%d drained queue.item%d in 12.5ms\n", (i/60)%60, i%60, i%1000, i, i)
	}
	runs, _ := dottedRunsUpTo(650_000)
	for _, input := range []struct{ name, body string }{
		{"an 8,000-line log", log.String()},
		{"32,000 distinct dotted runs", runs},
		{"16,000 copies of e.g.", strings.Repeat("e.g. ", 16000)},
	} {
		t.Run(input.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `set local statement_timeout = '10s'`); err != nil {
				t.Fatal(err)
			}
			parse := searchWordsCost(ctx, t, tx, `select count(*) from ts_parse('default', $1)`, input.body)
			words := searchWordsCost(ctx, t, tx, `select length(search_token_words($1))`, input.body)
			if bound := 10*parse + time.Second; words > bound {
				t.Errorf("%d bytes: search_token_words took %v, the parser's pass %v; want at most %v", len(input.body), words, parse, bound)
			}
			t.Logf("%d bytes: search_token_words %v, the parser's pass %v", len(input.body), words, parse)
		})
	}
}

// A text at the largest size a writer can send, 1 MiB (JSONRequestMaxBytes and
// MarkdownDocumentMaxBytes), takes every one of its words, with no cap that leaves the rest out,
// which would be the zero-result defect again: the row of a comment that is 1 MiB of distinct
// dotted runs ends with its last run's words and holds its first's. Its insert, the least of three,
// costs at most six times the least of three inserts of a comment of the same size whose runs hold
// no dot, which the trigger does not parse, and a second besides: the words double the text the
// bm25 indexes read, and the rest is the words' own cost (about 3.5 times, measured
// on the CI image). The least of three takes a one-off slowdown of either side out of the ratio.
//
// Negative control: a cap on the runs a text adds words for leaves the last run's words out; the
// first version of this change exceeds the 30 s statement bound.
func TestSearchTableAddsEveryWordOfATextAtTheLargestSize(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store := openMigratedTestStore(t, latestVersion)
	body, last := dottedRunsUpTo(1 << 20)
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local statement_timeout = '30s'`); err != nil {
		t.Fatal(err)
	}
	// Both rows carry an empty vector of their own, so the two inserts differ by the trigger's work
	// alone; the plain text's own vector would pass the 1 MB limit of a tsvector.
	const insertComment = `
		insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
		values ('comment', $2, 'SRCH', 'SRCH-1', now(), 'comment', $2, 'srch 1 notes', $1, ''::tsvector)`
	least := func(text, id string) time.Duration {
		t.Helper()
		var best time.Duration
		for n := range 3 {
			started := time.Now()
			if _, err := tx.Exec(ctx, insertComment, text, fmt.Sprintf("%s-%d", id, n)); err != nil {
				t.Fatalf("insert the comment %s-%d of %d bytes: %v", id, n, len(text), err)
			}
			if took := time.Since(started); n == 0 || took < best {
				best = took
			}
		}
		return best
	}
	plain := least(strings.ReplaceAll(body, ".", " "), "c-plain")
	dotted := least(body, "c-largest")
	var text string
	if err := tx.QueryRow(ctx, `select text from search_items where id = 'c-largest-0'`).Scan(&text); err != nil {
		t.Fatalf("read the comment's row: %v", err)
	}
	if !strings.HasSuffix(text, "\n"+last) || !strings.Contains(text, "\nmod0 fn0\n") {
		t.Errorf("the 1 MiB comment's text ends %q; want it to hold mod0 fn0 and end with %q", text[max(0, len(text)-80):], last)
	}
	if bound := 6*plain + time.Second; dotted > bound {
		t.Errorf("the 1 MiB comment's insert took %v at least, a plain comment's of its size %v; want at most %v", dotted, plain, bound)
	}
	t.Logf("the 1 MiB comment (%d bytes): insert %v at least, a plain comment's of its size %v", len(body), dotted, plain)
}
