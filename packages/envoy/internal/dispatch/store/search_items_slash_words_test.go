package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// The refresh's record, search_items_refresh, comes with the migration that adds the words of
// slash-joined tokens to search_items.
const searchItemsRefreshVersion = 20261217015906

// searchItemsRefreshRecord is the refresh's record: its cursor, whether it is done, and whether it
// says when.
func searchItemsRefreshRecord(t *testing.T, store *Store) (kind, id string, done, completed bool) {
	t.Helper()
	if err := store.Pool.QueryRow(context.Background(),
		`select kind, id, done, completed_at is not null from search_items_refresh`).Scan(&kind, &id, &done, &completed); err != nil {
		t.Fatalf("read the search items refresh's record: %v", err)
	}
	return kind, id, done, completed
}

// search_token_words answers the words of each token Postgres's parser reads as a file path and
// that holds a slash, and each URL that ends in punctuation without it, in order, and nothing for a
// clean URL, a hyphenated word, a dotted name, a path of numbers or a slash alone; a leading slash
// gives no empty word.
//
// Negative control: a split of the text at every slash, `regexp_split_to_table(body, '/')`, gives
// the URL's and the hyphenated pair's pieces and fails those rows; one that keeps words without a
// letter fails `1/2`.
func TestSearchSlashWordsAreTheWordsOfTheParsersFileTokens(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	for body, want := range map[string]string{
		`Write "The Spec" for Dispatch/Legion/Envoy`:      "Dispatch Legion Envoy",
		"cybermonklabs/legion and move/restore":           "cybermonklabs legion move restore",
		"read packages/envoy/internal/search.go first":    "packages envoy internal search.go",
		"/usr/bin":                                        "usr bin",
		"theorem-labs/agent-infra":                        "agent-infra",
		"https://github.com/cybermonklabs/legion/pull/42": "",
		"a well-known node.js note":                       "",
		"half is 1/2":                                     "",
		"a / b":                                           "",
		"no slash at all":                                 "",
		"see [the PR](https://github.com/x/y/pull/42).":   "github.com/x/y/pull/42",
		"done: https://example.com/a/b; then (Spec/Plan)": "example.com/a/b Spec Plan",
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

// A row of an item that writes a slash-joined token holds the token's words after its text, on a
// line of their own, and their lexemes in its vector beside the token's, and its name splits the
// token: the issue titled with `Dispatch/Legion/Envoy` matches `legion` by its vector and by its
// name, and still matches the token whole. Every row is the one the design's expression gives
// (searchtest.ExpectedItemsQuery). A comment of 60,000 distinct slash-joined pairs, whose vector
// search_vector bounds and whose 120,000 words' lexemes alone pass Postgres's 1 MB limit, still
// writes, with its bounded vector and the words in its text.
//
// Negative control: the upsert without the words (`u.text`, `u.search::tsvector`) fails the text,
// the vector and the expectation; SearchNameWords without `/` fails the name.
func TestSearchTableAddsTheWordsOfSlashJoinedTokens(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	issue := seedSearchItemsIssue(t, store, 2, `Write "The Spec" for Dispatch/Legion/Envoy`)
	comment := seedSearchItemsRow(t, store, "a comment with a path and a URL", `
		insert into comments (issue_key, author, body)
		values ('SRCH-1', $1, 'See packages/envoy/internal/search.go and https://github.com/example/orrery/pull/42 today.')
		returning id::text`, searchItemsBob)
	var pairs strings.Builder
	for i := range 60_000 {
		fmt.Fprintf(&pairs, "w%06d/v%06d", i, i)
		if i%100 == 99 {
			pairs.WriteString("\n")
		} else {
			pairs.WriteString(" ")
		}
	}
	full := pairs.String() + "cybermonklabs/legion"
	longComment := seedSearchItemsRow(t, store, "a comment whose vector is bounded",
		`insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsAlice, full)
	drainSearchItems(t, store)

	var text, name string
	var byWord, byToken, byName bool
	if err := store.Pool.QueryRow(ctx, `
		select text, name, search @@ to_tsquery('english', 'legion'), search @@ to_tsquery('simple', 'dispatch/legion/envoy'),
		       to_tsvector('english', name) @@ to_tsquery('english', 'legion')
		  from search_items where kind = 'issue' and id = $1`, issue).Scan(&text, &name, &byWord, &byToken, &byName); err != nil {
		t.Fatalf("read the issue's row: %v", err)
	}
	if !strings.HasSuffix(text, "\nDispatch Legion Envoy") {
		t.Errorf("the issue's text = %q, want it to end with the token's words on a line of their own", text)
	}
	if !byWord || !byToken {
		t.Errorf("the issue's vector matches legion %v and the whole token %v; want both", byWord, byToken)
	}
	if want := "srch 2 write \"the spec\" for dispatch legion envoy"; name != want || !byName {
		t.Errorf("the issue's name = %q (matches legion %v), want %q", name, byName, want)
	}

	var commentText string
	var matchesEnvoy, matchesURL bool
	if err := store.Pool.QueryRow(ctx, `
		select text, search @@ to_tsquery('english', 'envoy'), search @@ plainto_tsquery('english', 'github.com/example/orrery/pull/42')
		  from search_items where kind = 'comment' and id = $1`, comment).Scan(&commentText, &matchesEnvoy, &matchesURL); err != nil {
		t.Fatalf("read the comment's row: %v", err)
	}
	if !strings.HasSuffix(commentText, "\npackages envoy internal search.go") || !matchesEnvoy || !matchesURL {
		t.Errorf("the comment's text = %q, matches envoy %v and its URL %v; want the path's words alone added and both matched",
			commentText, matchesEnvoy, matchesURL)
	}

	var longText string
	var bounded bool
	if err := store.Pool.QueryRow(ctx, `
		select s.text, s.search = c.search from search_items s join comments c on c.id::text = s.id
		 where s.kind = 'comment' and s.id = $1`, longComment).Scan(&longText, &bounded); err != nil {
		t.Fatalf("read the long comment's row: %v", err)
	}
	if !strings.HasSuffix(longText, " v059999 cybermonklabs legion") || !bounded {
		t.Errorf("the long comment's text ends %q and its vector is its own bounded vector %v; want the words in its text and the vector as it was",
			longText[max(0, len(longText)-40):], bounded)
	}

	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// The refresh writes every row again through the fill's read and upsert, so a row written in an
// older form takes the current one, and a row already current is left as it is; a search of the
// present waits for none of it, since the fill's record stays done; and the refresh records
// itself done, so a second pass reads one row and writes nothing.
//
// Negative control: a refresh walked over the fill's record (searchItemsFill in place of
// searchItemsRefresh in RefreshSearchItemsWhen) finds it done, writes nothing and leaves the older
// row, failing the count and the expectation.
func TestSearchTableRefreshRewritesRowsOfAnOlderFormWithoutHoldingSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	issue := seedSearchItemsIssue(t, store, 2, "Write the spec for Dispatch/Legion/Envoy")
	drainSearchItems(t, store)
	if _, _, done, _ := searchItemsRefreshRecord(t, store); !done {
		t.Fatal("the refresh's record reads not done on a database migrated empty; want done")
	}
	seedSearchItemsExec(t, store, "the issue's row in the form written before the words", `
		update search_items s
		   set text = search_text(i.key) || ' ' || search_text(i.title) || E'\n' || search_document_text(''),
		       search = i.search, name = 'srch 2 write the spec for dispatch/legion/envoy'
		  from issues i
		 where s.kind = 'issue' and s.id = i.key and i.key = $1`, issue)
	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)

	if done, err := store.SearchItemsFillDone(ctx); err != nil || !done {
		t.Fatalf("SearchItemsFillDone with the refresh open = %v, %v; want true, so search answers", done, err)
	}
	written, err := store.RefreshSearchItemsWhen(ctx, nil)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if written != 1 {
		t.Errorf("the refresh wrote %d rows, want 1: the issue's older row alone", written)
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
	if _, _, done, completed := searchItemsRefreshRecord(t, store); !done || !completed {
		t.Errorf("after the refresh its record reads done %v, completed_at set %v; want both", done, completed)
	}
	if again, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil || again != 0 {
		t.Errorf("a second refresh wrote %d rows, %v; want none", again, err)
	}
}

// The refresh's record reads done after the migrations alone on a database with no search item,
// so a new database never runs a pass, and not done on a database whose search table holds a row,
// so the rows written before the words take them.
//
// Negative control: a migration that inserts the record done on every database fails the second
// subtest.
func TestSearchTableRefreshRecordFromTheMigration(t *testing.T) {
	t.Parallel()
	t.Run("a database with no search item reads done", func(t *testing.T) {
		t.Parallel()
		store := openMigratedTestStore(t, latestVersion)
		if kind, id, done, completed := searchItemsRefreshRecord(t, store); !done || !completed || kind != "" || id != "" {
			t.Fatalf("the refresh's record = (%q, %q, done %v, completed_at set %v), want done with completed_at and no cursor",
				kind, id, done, completed)
		}
	})
	t.Run("a database whose search table holds a row reads not done", func(t *testing.T) {
		t.Parallel()
		before := migrationBefore(t, searchItemsRefreshVersion)
		store := openMigratedTestStore(t, before)
		// Written by hand: the worker's upsert calls search_token_words, which this version lacks.
		seedSearchItemsExec(t, store, "a row written before the words", `
			insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, name, text, search)
			values ('issue', 'SRCH-1', 'SRCH', 'SRCH-1', now(), 'issue', 'SRCH-1', 'srch 1 notes', 'SRCH-1 Notes',
			        to_tsvector('english', 'SRCH-1 Notes'))`)
		migrateAbove(t, store, before, latestVersion)
		if _, _, done, completed := searchItemsRefreshRecord(t, store); done || completed {
			t.Fatalf("the refresh's record reads done %v, completed_at set %v, with a row to refresh; want neither", done, completed)
		}
		if done, err := store.SearchItemsRefreshDone(context.Background()); err != nil || done {
			t.Fatalf("SearchItemsRefreshDone = %v, %v; want false", done, err)
		}
	})
}
