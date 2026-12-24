package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const searchItemsRefreshVersion = 20261224171044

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
// that holds a slash, and each URL that ends in punctuation without it, in order, one token's on a
// line of their own, and nothing for a clean URL, a hyphenated word, a dotted name, a path of
// numbers or a slash alone; a leading slash gives no empty word.
//
// Negative control: a split of the text at every slash, `regexp_split_to_table(body, '/')`, gives
// the URL's and the hyphenated pair's pieces and fails those rows; one that keeps words without a
// letter fails `1/2`; one that joins every token's words with a space fails the two rows of two
// tokens.
func TestSearchSlashWordsAreTheWordsOfTheParsersFileTokens(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	for body, want := range map[string]string{
		`Write "The Spec" for Dispatch/Legion/Envoy`:   "Dispatch Legion Envoy",
		"cybermonklabs/legion and move/restore":        "cybermonklabs legion\nmove restore",
		"read packages/envoy/internal/search.go first": "packages envoy internal search.go",
		"/usr/bin":                 "usr bin",
		"theorem-labs/agent-infra": "agent-infra",
		"https://github.com/cybermonklabs/legion/pull/42": "",
		"a well-known node.js note":                       "",
		"half is 1/2":                                     "",
		"a / b":                                           "",
		"no slash at all":                                 "",
		"see [the PR](https://github.com/x/y/pull/42).":   "github.com/x/y/pull/42",
		"done: https://example.com/a/b; then (Spec/Plan)": "example.com/a/b\nSpec Plan",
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

// search_vector_with_words leaves eight empty positions before the first token's words and
// between a token's words and the next token's, so a quoted phrase matches no words the item
// never writes in that order, not the text's last word and the first word added, and not one
// token's last word and the next one's first, unless it writes eight stop words in a row between
// them. A token's own words stay side by side, so `"legion envoy"` still matches
// `Dispatch/Legion/Envoy`, and the text's own phrases still match.
//
// Negative control: one stop word before each line gives `bravo` and `charlie` the positions 9 and
// 11, and fails the vector, `"bravo and charlie"` and `"zulu of alpha"`; no gap at all fails the
// side-by-side phrases too.
func TestSearchVectorWithWordsLeavesAGapBeforeEachTokensWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	const text = "notes in alpha/bravo then charlie/delta zulu"
	var vector string
	if err := store.Pool.QueryRow(ctx, `select search_vector_with_words(to_tsvector('english', $1), search_token_words($1))::text`,
		text).Scan(&vector); err != nil {
		t.Fatalf("search_vector_with_words: %v", err)
	}
	if want := `'alpha':15 'alpha/bravo':3 'bravo':16 'charli':25 'charlie/delta':5 'delta':26 'note':1 'zulu':6`; vector != want {
		t.Errorf("the vector of %q = %s, want %s", text, vector, want)
	}
	for phrase, want := range map[string]bool{
		"zulu alpha":           false,
		"bravo charlie":        false,
		"zulu of alpha":        false,
		"bravo and charlie":    false,
		"notes in alpha/bravo": true,
		"alpha bravo":          true,
		"charlie delta":        true,
		"then charlie/delta":   true,
		// Seven stop words in a row fall short of the gap; eight span it, the bound the
		// documentation states.
		"bravo and the of a an to in charlie":    false,
		"bravo and the of a an to in on charlie": true,
	} {
		var matches bool
		if err := store.Pool.QueryRow(ctx, `
			select search_vector_with_words(to_tsvector('english', $1), search_token_words($1)) @@ phraseto_tsquery('english', $2)`,
			text, phrase).Scan(&matches); err != nil {
			t.Fatalf("match %q: %v", phrase, err)
		}
		if matches != want {
			t.Errorf("the phrase %q matches %v, want %v", phrase, matches, want)
		}
	}
	var legionEnvoy bool
	if err := store.Pool.QueryRow(ctx, `
		select search_vector_with_words(to_tsvector('english', $1), search_token_words($1)) @@ phraseto_tsquery('english', 'legion envoy')`,
		"the spec for Dispatch/Legion/Envoy").Scan(&legionEnvoy); err != nil {
		t.Fatalf("match legion envoy: %v", err)
	}
	if !legionEnvoy {
		t.Error(`the phrase "legion envoy" does not match Dispatch/Legion/Envoy; want it to`)
	}
}

// search_vector_with_words answers the vector alone where the words' lexemes would take it past
// Postgres's 1 MB limit of a tsvector, and the vector with them where they fit.
//
// Negative control: the function without its exception block fails the long case with `string is
// too long for tsvector`.
func TestSearchVectorWithWordsKeepsTheVectorAloneWhereTheWordsDoNotFit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	var words strings.Builder
	for i := range 30_000 {
		fmt.Fprintf(&words, "x%06d ", i)
	}
	for _, c := range []struct {
		name    string
		vector  string
		widened bool
	}{
		{"a vector the words fit beside", "short notes", true},
		{"a vector the words would take past the limit", searchtest.DistinctWords(80_000, "\n"), false},
	} {
		var same bool
		var lexemes, vectorLexemes int
		if err := store.Pool.QueryRow(ctx, `
			select search_vector_with_words(v, $2) = v, length(search_vector_with_words(v, $2)), length(v)
			  from (select to_tsvector('english', $1) as v) s`, c.vector, words.String()).Scan(&same, &lexemes, &vectorLexemes); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.widened && (same || lexemes != vectorLexemes+30_000) {
			t.Errorf("%s: %d lexemes beside the vector's %d; want the 30,000 words added", c.name, lexemes, vectorLexemes)
		}
		if !c.widened && !same {
			t.Errorf("%s: answered %d lexemes, not the vector's %d alone", c.name, lexemes, vectorLexemes)
		}
	}
}

// A row of an item that writes a slash-joined token holds the token's words after its text, on a
// line of their own, and their lexemes in its vector beside the token's, and its name splits the
// token: the issue titled with `Dispatch/Legion/Envoy` matches `legion` by its vector and by its
// name, and still matches the token whole. Every row is the one the design's expression gives
// (searchtest.ExpectedItemsQuery). A comment of 60,000 distinct slash-joined pairs, whose vector
// search_vector bounds and whose 120,000 words' lexemes alone pass Postgres's 1 MB limit, still
// writes, with its bounded vector and the words in its text, each pair's on a line of its own.
//
// Negative control: search_items without its trigger (search_items_words) fails the text, the
// vector and the expectation; SearchNameWords without `/` fails the name.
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
	if !strings.HasSuffix(longText, "\nw059999 v059999\ncybermonklabs legion") || !bounded {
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

func TestSearchItemsRefreshUpdatesStoredBM25TermCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, searchItemsRefreshVersion)
	db := openMigratedTestStore(t, before)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Search notes")
	body := "Dispatch/Legion/Envoy " + strings.Repeat("padding ", 520)
	comment := seedSearchItemsRow(t, db, "a long comment before the slash trigger", `
		insert into comments (issue_key, author, body) values ($1, $2, $3) returning id::text`, issue, searchItemsAlice, body)
	drainSearchItems(t, db)
	countsContainLegion := func() bool {
		t.Helper()
		var found bool
		if err := db.Pool.QueryRow(ctx, `
			select 'legion' = any(lexemes) from search_items_bm25_terms
			where kind = 'comment' and id = $1`, comment).Scan(&found); err != nil {
			t.Fatalf("read the long comment's stored BM25 terms: %v", err)
		}
		return found
	}
	if countsContainLegion() {
		t.Fatal("control: before the slash trigger, the long comment already has the separate term legion")
	}
	migrateAbove(t, db, before, latestVersion)
	if countsContainLegion() {
		t.Fatal("the migration rewrote the comment's stored terms before the refresh")
	}
	if written, err := db.RefreshSearchItemsWhen(ctx, nil); err != nil || written != 1 {
		t.Fatalf("refresh wrote %d rows, error %v; want one rewritten comment", written, err)
	}
	if !countsContainLegion() {
		t.Fatal("the refreshed comment's stored BM25 terms lack legion")
	}
}

// The refresh asks pause before each batch and stops at its error, recorded not done, and rests
// after each batch as long as the batch took, on the store's clock: a first batch that waits held
// behind the search items lock is followed by a rest of held, so the refresh arms its rest for
// twice held after the batch began and asks again only once that has passed. A finished refresh
// never asks.
//
// Negative control: walkSearchItems without its rest arms nothing, and the wait for the rest
// fails; one that rests on the real clock arms nothing on the store's clock either.
func TestSearchTableRefreshPausesBeforeEachBatchAndRestsAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	drainSearchItems(t, store)
	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	fake := FakeClockForTest(store)
	const held = 400 * time.Millisecond

	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the search items lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, lockSearchItemsQuery); err != nil {
		t.Fatalf("hold the search items lock: %v", err)
	}
	var holderPID int
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatalf("read the holder's backend: %v", err)
	}
	slow := errors.New("answers reads are slow")
	asked := 0
	refreshed := make(chan error, 1)
	go func() {
		_, err := store.RefreshSearchItemsWhen(ctx, func(context.Context) error {
			asked++
			if asked == 2 {
				return slow
			}
			return nil
		})
		refreshed <- err
	}()
	testwait.Until(t, "the refresh's first batch to wait on the search items lock", func() (bool, bool) {
		var waiting bool
		if err := store.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity
			                where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`,
			holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read whether the refresh's batch waits on the search items lock: %v", err)
		}
		return waiting, waiting
	})
	began := fake.Now()
	fake.Advance(held)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the search items lock go: %v", err)
	}
	fake.AwaitArmedAt(t, "the refresh's rest after its first batch", began.Add(2*held))
	fake.Advance(held)
	if err := testwait.Receive(t, "the refresh to stop at its second pause", refreshed); !errors.Is(err, slow) || asked != 2 {
		t.Fatalf("the refresh asked %d times and answered %v; want it to stop at the second answer, %v", asked, err, slow)
	}
	if _, _, done, _ := searchItemsRefreshRecord(t, store); done {
		t.Error("the refresh stopped by pause reads done; want it open for the next pass")
	}

	store.locking.Clock = nil
	if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
		t.Fatalf("finish the refresh: %v", err)
	}
	if written, err := store.RefreshSearchItemsWhen(ctx, func(context.Context) error {
		t.Error("a finished refresh asked whether to pause before a batch")
		return nil
	}); err != nil || written != 0 {
		t.Errorf("a finished refresh wrote %d rows, %v; want none", written, err)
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
		// Written by hand, in the form a row stored before this migration holds.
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

const searchItemsUpsertOfTheReleaseBefore = `
	insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
	select u.kind, u.id, u.project_key, u.issue_key, u.author::jsonb, u.written_at, u.node_kind, u.node_id, u.name, u.text,
	       u.search::tsvector
	  from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::text[], $8::text[],
	              $9::text[], $10::text[], $11::text[])
	       as u (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
	on conflict (kind, id) do update
	   set project_key = excluded.project_key, issue_key = excluded.issue_key, author = excluded.author,
	       written_at = excluded.written_at, node_kind = excluded.node_kind, node_id = excluded.node_id,
	       name = excluded.name, text = excluded.text, search = excluded.search
	 where (search_items.project_key, search_items.issue_key, search_items.author, search_items.written_at,
	        search_items.node_kind, search_items.node_id, search_items.name, search_items.text, search_items.search)
	       is distinct from
	       (excluded.project_key, excluded.issue_key, excluded.author, excluded.written_at,
	        excluded.node_kind, excluded.node_id, excluded.name, excluded.text, excluded.search)`

func nameOfTheReleaseBefore(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || unicode.IsSpace(r)
	}), " ")
}

func documentNameOfTheReleaseBefore(name, slug string) string {
	stem, extension := documentNameExtension(name)
	nameWords, slugWords := nameOfTheReleaseBefore(stem), nameOfTheReleaseBefore(slug)
	if extension != "" {
		slugWords = strings.TrimSuffix(slugWords, " "+extension)
	}
	switch {
	case slugWords == "" || slugWords == nameWords:
		return nameWords
	case nameWords == "":
		return slugWords
	}
	return nameWords + " " + slugWords
}

// writeAsTheReleaseBefore is a batch of the release before's worker: it takes the queue and
// writes the rows of the named issues or documents from the store's own read, with that
// release's name and upsert.
func writeAsTheReleaseBefore(t *testing.T, store *Store, kind string, ids ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the release before's batch: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from search_items_queue`); err != nil {
		t.Fatalf("take the queue: %v", err)
	}
	source, _, err := searchItemSourceOf(kind)
	if err != nil {
		t.Fatal(err)
	}
	items, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
	if err != nil || len(items) != len(ids) {
		t.Fatalf("read the %s rows %v: %d rows, %v", kind, ids, len(items), err)
	}
	var kinds, keys, nodeKinds, nodeIDs, names, texts, searches []string
	var projectKeys, issueKeys, authors []*string
	var writtenAts []time.Time
	for _, item := range items {
		var name string
		switch kind {
		case "issue":
			var title string
			if err := tx.QueryRow(ctx, `select title from issues where key = $1`, item.id).Scan(&title); err != nil {
				t.Fatalf("read the title of %s: %v", item.id, err)
			}
			name = nameOfTheReleaseBefore(item.id + " " + title)
		case "document":
			var documentName, slug string
			if err := tx.QueryRow(ctx, `select name, slug from artifacts where id = $1::uuid`, item.id).Scan(&documentName, &slug); err != nil {
				t.Fatalf("read the name of %s: %v", item.id, err)
			}
			name = documentNameOfTheReleaseBefore(documentName, slug)
		default:
			t.Fatalf("the release before's name of a %s is not written here", kind)
		}
		kinds, keys = append(kinds, item.kind), append(keys, item.id)
		projectKeys, issueKeys, authors = append(projectKeys, item.projectKey), append(issueKeys, item.issueKey), append(authors, item.author)
		writtenAts, nodeKinds, nodeIDs = append(writtenAts, item.writtenAt), append(nodeKinds, item.nodeKind), append(nodeIDs, item.nodeID)
		names = append(names, name)
		texts, searches = append(texts, item.text), append(searches, item.search)
	}
	if _, err := tx.Exec(ctx, searchItemsUpsertOfTheReleaseBefore,
		kinds, keys, projectKeys, issueKeys, authors, writtenAts, nodeKinds, nodeIDs, names, texts, searches); err != nil {
		t.Fatalf("write as the release before: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the release before's batch: %v", err)
	}
}

// The release before keeps writing beside this one during a roll, and alone after a rollback,
// with its own upsert and its own name, which keeps `/`. A row it writes after the refresh has
// passed it, an edited item's or a new one's, still holds the words, their lexemes and the split
// name, since the database adds them inside every insert into search_items, whichever build sends
// it: the finished refresh, which never runs again, has nothing left to rewrite.
//
// Negative control: with the words and the name's split made in this build's upsert alone, and no
// trigger, the release before's write leaves both rows without the words and with `/` in the name.
func TestSearchTableRowTheReleaseBeforeWritesHoldsTheWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	edited := seedSearchItemsIssue(t, store, 2, "Write the spec for Dispatch/Legion/Envoy")
	drainSearchItems(t, store)
	seedSearchItemsExec(t, store, "a refresh not begun",
		`update search_items_refresh set kind = '', id = '', done = false, completed_at = null`)
	if _, err := store.RefreshSearchItemsWhen(ctx, nil); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	seedSearchItemsExec(t, store, "an edit of the issue", `update issues set title = title || ' (edited)' where key = $1`, edited)
	created := seedSearchItemsIssue(t, store, 3, "Plan the move to cybermonklabs/legion")
	writeAsTheReleaseBefore(t, store, "issue", edited, created)

	for key, words := range map[string]string{edited: "\nDispatch Legion Envoy", created: "\ncybermonklabs legion"} {
		var text, name string
		var byWord bool
		if err := store.Pool.QueryRow(ctx, `
			select text, name, search @@ to_tsquery('english', 'legion') from search_items where kind = 'issue' and id = $1`,
			key).Scan(&text, &name, &byWord); err != nil {
			t.Fatalf("read the row of %s: %v", key, err)
		}
		if !strings.HasSuffix(text, words) || !byWord || strings.Contains(name, "/") {
			t.Errorf("%s after the release before wrote it: text %q, matches legion %v, name %q; want the words after the text, legion matched and no `/` in the name",
				key, text, byWord, name)
		}
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// The release before keeps `/` in a document's name, so it never reads the slug's words as the
// name's and writes them a second time: `Dispatch/Legion` with the slug `dispatch-legion` is
// `dispatch/legion dispatch legion` there and `dispatch legion` here. The trigger stores the
// release before's name as this build's: once `/` is a space, a name that is two equal halves,
// the second of them the slug's words, keeps one, and so does one whose slug's words are its
// second half and then the name's extension. A name of two equal halves whose second is not the
// slug's words, or is the slug's words without a last word that is no extension of the name, is
// this build's name too, and keeps both.
//
// Negative control: the trigger without the halving stores `dispatch legion dispatch legion` for
// the first two documents; a halving that does not read the slug stores `a b` for `A/B A`; one
// that takes any last word of the slug for the extension stores `a a` for `A/`.
func TestSearchTableDocumentNameTheReleaseBeforeWritesIsThisBuildsName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	if got, want := documentNameOfTheReleaseBefore("Dispatch/Legion", "dispatch-legion"), "dispatch/legion dispatch legion"; got != want {
		t.Fatalf("the release before's name of Dispatch/Legion = %q, want %q", got, want)
	}
	documents := map[string]string{}
	for _, d := range []struct{ name, slug, want string }{
		{"Dispatch/Legion", "dispatch-legion", "dispatch legion"},
		{"Dispatch/Legion.md", "dispatch-legion-md", "dispatch legion"},
		{"Dispatch/Legion", "release-notes", "dispatch legion release notes"},
		{"A/B A", "b", "a b a b"},
		{"A/", "a-a-a", "a a a a"},
	} {
		if got := SearchNameOfDocument(d.name, d.slug); got != d.want {
			t.Fatalf("SearchNameOfDocument(%q, %q) = %q, want %q", d.name, d.slug, got, d.want)
		}
		id := seedSearchItemsRow(t, store, "document "+d.name, `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('SRCH', $1, $2, 'doc', $3) returning id::text`, d.slug, d.name, searchItemsAlice)
		seedSearchItemsVersion(t, store, id, 1, "Notes on the move.")
		documents[id] = d.want
	}
	ids := slices.Collect(maps.Keys(documents))
	writeAsTheReleaseBefore(t, store, "document", ids...)
	for id, want := range documents {
		var name string
		if err := store.Pool.QueryRow(ctx, `select name from search_items where kind = 'document' and id = $1`, id).Scan(&name); err != nil {
			t.Fatalf("read the name of %s: %v", id, err)
		}
		if name != want {
			t.Errorf("document %s after the release before wrote it: name %q, want %q, this build's", id, name, want)
		}
	}
	requireSearchItems(t, storedSearchItems(t, store), expectedSearchItems(t, store))
}

// The trigger leaves a row that already holds its words as it is: the words of a text that ends
// with its words are those words again, since a word holds no `/` and a URL holds no punctuation
// at its end, so a second firing adds nothing to the text or the vector, and a name with no `/`
// is left alone. Deleting every row and inserting the stored values again, as a data-only restore
// does, gives back the same rows: an issue and a document whose names held `/`, a comment with a
// path, a comment whose URL ends a markdown link and a sentence, a comment whose path holds a
// dotted word and an underscore, one whose URL follows a run of hyphens, and every other kind.
//
// Negative control: the trigger that appends the words whatever the text ends with doubles the
// words of every row that has them, failing the text and the vector.
func TestSearchItemsWordsTriggerLeavesARowThatHoldsItsWordsAsItIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItems(t, store)
	seedSearchItemsIssue(t, store, 2, "Write the spec for Dispatch/Legion/Envoy")
	seedSearchItemsRow(t, store, "a comment with a path and a linked URL", `
		insert into comments (issue_key, author, body)
		values ('SRCH-1', $1, 'See packages/envoy/internal/search.go and [the fix](https://github.com/example/orrery/pull/7).')
		returning id::text`, searchItemsBob)
	for _, body := range []string{"see my_pkg.v2/handler.go now", "foo--github.com/a/b)."} {
		seedSearchItemsRow(t, store, "a comment "+body, `
			insert into comments (issue_key, author, body) values ('SRCH-1', $1, $2) returning id::text`, searchItemsBob, body)
	}
	document := seedSearchItemsRow(t, store, "a document named with a slash", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', 'dispatch-legion', 'Dispatch/Legion', 'doc', $1) returning id::text`, searchItemsAlice)
	seedSearchItemsVersion(t, store, document, 1, "Moved to cybermonklabs/legion.")
	drainSearchItems(t, store)

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const columns = `kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search`
	var stored, withWords int
	if _, err := tx.Exec(ctx, `create temporary table stored on commit drop as select `+columns+` from search_items`); err != nil {
		t.Fatalf("keep the stored rows: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		select count(*), count(*) filter (where position(E'\nDispatch Legion Envoy' in text) > 0 or text like '%' || E'\ngithub.com/example/orrery/pull/7')
		  from stored`).Scan(&stored, &withWords); err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	if withWords != 2 {
		t.Fatalf("%d of the %d stored rows end with the words the test reads; want 2, so a second firing has words to double", withWords, stored)
	}
	if _, err := tx.Exec(ctx, `delete from search_items`); err != nil {
		t.Fatalf("delete the rows: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into search_items (`+columns+`) select `+columns+` from stored`); err != nil {
		t.Fatalf("insert the stored rows again: %v", err)
	}
	rows, err := tx.Query(ctx, `
		select s.kind, s.id, s.name, s.text, s.search::text,
		       coalesce(again.name, '<no row>'), coalesce(again.text, '<no row>'), coalesce(again.search::text, '<no row>')
		  from stored s left join search_items again using (kind, id)
		 where (again.name, again.text, again.search) is distinct from (s.name, s.text, s.search)`)
	if err != nil {
		t.Fatalf("compare the rows: %v", err)
	}
	defer rows.Close()
	changed := 0
	for rows.Next() {
		var kind, id, name, text, search, againName, againText, againSearch string
		if err := rows.Scan(&kind, &id, &name, &text, &search, &againName, &againText, &againSearch); err != nil {
			t.Fatalf("read a changed row: %v", err)
		}
		changed++
		t.Errorf("%s %s inserted again: name %q, text %.200q, search %.200q; stored name %q, text %.200q, search %.200q",
			kind, id, againName, againText, againSearch, name, text, search)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("compare the rows: %v", err)
	}
	t.Logf("%d rows inserted again, %d changed", stored, changed)
}

// A data-only restore inserts with search_path empty, as pg_dump's set_config sets it, and the
// trigger still adds the words and stores this build's name: it and the functions it calls name
// every function and table with its schema.
//
// Negative control: the trigger calling search_token_words without its schema fails the insert
// with `function search_token_words(text) does not exist`.
func TestSearchItemsWordsTriggerRunsWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('search_path', '', true)`); err != nil {
		t.Fatalf("empty the search path: %v", err)
	}
	const issueText = "SRCH-9 Write the spec for Dispatch/Legion/Envoy"
	const documentText = "Dispatch/Legion dispatch-legion\nMoved to cybermonklabs/legion."
	if _, err := tx.Exec(ctx, `
		insert into public.search_items (kind, id, written_at, node_kind, node_id, name, text, search)
		values ('issue', 'SRCH-9', pg_catalog.now(), 'issue', 'SRCH-9', 'srch 9 write the spec for dispatch/legion/envoy',
		        $1, pg_catalog.to_tsvector('pg_catalog.english', $1)),
		       ('document', '00000000-0000-0000-0000-000000000009', pg_catalog.now(), 'artifact', 'SRCH-D9',
		        'dispatch/legion dispatch legion', $2, pg_catalog.to_tsvector('pg_catalog.english', $2))`,
		issueText, documentText); err != nil {
		t.Fatalf("insert with an empty search path: %v", err)
	}
	for kind, want := range map[string]struct{ name, words string }{
		"issue":    {"srch 9 write the spec for dispatch legion envoy", "\nDispatch Legion Envoy"},
		"document": {"dispatch legion", "\nDispatch Legion\ncybermonklabs legion"},
	} {
		var name, text string
		var byWord bool
		if err := tx.QueryRow(ctx, `
			select name, text, search @@ pg_catalog.to_tsquery('pg_catalog.english', 'legion')
			  from public.search_items where kind = $1`, kind).Scan(&name, &text, &byWord); err != nil {
			t.Fatalf("read the %s's row: %v", kind, err)
		}
		if name != want.name || !strings.HasSuffix(text, want.words) || !byWord {
			t.Errorf("the %s's row: name %q, text %q, matches legion %v; want name %q, the text ending %q, and legion matched",
				kind, name, text, byWord, want.name, want.words)
		}
	}
}
