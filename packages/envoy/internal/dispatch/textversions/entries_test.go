package textversions

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestTheEntryCountIsAtLeastTheLexemesOfEachTokenShape holds keywordEntries to the lexemes
// Postgres gives each shape of token a Dispatch text holds, through the function the fill's insert
// makes a post's vector with (search_vector over search_text, insertVersionsQuery): for each shape
// the count is at least the vector's length, so a batch the count bounds writes no more entries
// into the keyword index than it counts. Each text holds one shape, more than once and in forms
// that share parts, so a count that took two lexemes the parser keeps apart for one is not hidden
// by what the count adds of another shape.
func TestTheEntryCountIsAtLeastTheLexemesOfEachTokenShape(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var sameHost strings.Builder
	for n := range 40 {
		fmt.Fprintf(&sameHost, "https://github.com/cybermonklabs/legion/pull/%d https://github.com/cybermonklabs/legion/pull/%d/files ", n, n)
	}
	random := rand.New(rand.NewPCG(7443, 1))
	var randomWords strings.Builder
	for range 2000 {
		for range 4 {
			randomWords.WriteByte(byte('a' + random.IntN(26)))
		}
		randomWords.WriteByte(' ')
	}
	for _, row := range []struct{ shape, text string }{
		{"words", "The signing keys rotate on Monday, and the audit confirms each rotation before the keys move."},
		{"words in every case", "Rotate ROTATE rotate RoTaTe rotation Rotations rotated; The THE the And AND"},
		{"stop words alone", "the and of to a in is it we you they should now"},
		{"hyphenated words", "a well-known, long-running, re-entrant hand-off of the self-hosted x-ray; well known, long running"},
		{"UUIDs", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11 a0eebc99-2e7c-4ef8-bb6d-6bb9bd380a12 2e7cbcf4-9c0b-4ef8-bb6d-6bb9bd380a11 " +
			"7f3c-0000 a0eebc99 9c0b 6bb9bd380a11"},
		{"hex SHAs", "4c04f75f 830d8e0c 2e7cbcf4 2E7CBCF4 1e5a9b3 4c04f75f9a1b2c3d4e5f60718293a4b5c6d7e8f9 830d8e0c3a"},
		{"numbers", "1 22 333 3.14159 1,000 1.2.3 v1.2.3 0.6 0.5"},
		{"numbers with a sign", "-5 +5 5 -0.5 0.5 @@ -12,7 +12,8 @@ 12 7"},
		{"numbers in exponent form", "1e5 2E7 12e34abc 1e5e6 3e4.5x 2.5e3x 0e1x"},
		{"keys and times", "ACME-12 INFRA-7443 7443 2026-12-07T01:57:31Z 2026-12-07 12 07"},
		{"hosts", "example.com api.github.com storage.googleapis.com localhost:8080 127.0.0.1 10.0.0.1:5433 github.com"},
		{"URLs", "https://github.com/cybermonklabs/legion/pull/7508 http://example.com/a/b?x=1&y=2#frag " +
			"github.com/sjawhar/envoy/internal/clock https://x.com x.com/a/b dispatch://INFRA-7443/comment/a7b265e4-4d38-4105-8891-47deb65fc8e8 " +
			"http://localhost:8080/api/v1/search?q=keys https://github.com/cybermonklabs/legion/pull/7508#discussion_r1"},
		{"URLs of one host", sameHost.String()},
		{"paths", "packages/envoy/internal/dispatch/textversions/fill.go /usr/bin/env ./scripts/dev-postgres.sh ~/.config/x " +
			"internal/dispatch/textversions fill.go /legion/scratch/tmp/a.b/c-d_e.txt C:\\Users\\x\\y.txt"},
		{"e-mail addresses", "alice@example.com first.last+tag@mail.example.org legion-implementer[bot]@users.noreply.github.com alice bob@example.com"},
		{"markdown and code", "## The fill\n\n```go\nfunc (d *decider) entries(v version, starts bool) int64 {\n\treturn keywordEntries(d.tokens, v.Body)\n}\n```\n\n" +
			"- `inline_code_with_underscores` and **bold** and [a link](https://x.com/y \"title\")\n> quoted: key=value, a_b, x<y>z, `$1::text[]`"},
		{"runes above ASCII", "café naïve Straße what… I… x—y “quoted” quoted → 😀 a😀b the→end über-cool"},
		{"runs of underscores", "a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_a_b_b_b x_1_y_2_z_3_w_4_v_5_u_6_t_7_s_8_r_9"},
		{"random words", randomWords.String()},
	} {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			var lexemes int64
			if err := database.Pool.QueryRow(t.Context(), `select length(search_vector('', search_text($1)))`, row.text).Scan(&lexemes); err != nil {
				t.Fatalf("read Postgres's lexemes of the text: %v", err)
			}
			if counted := keywordEntries(map[uint64]struct{}{}, row.text); counted < lexemes {
				t.Fatalf("keywordEntries counts %d entries in the text, below the %d lexemes of its vector:\n%s", counted, lexemes, row.text)
			}
		})
	}
}

// TestEveryStopWordTheEntryCountLeavesOutGivesNoLexeme holds englishStopList to the server's
// english configuration: keywordEntries counts none of its words, so a word of it that a vector
// holds would be counted below the vector's lexemes. Each word, through the function the fill's
// insert makes a post's vector with, gives an empty vector, and the list holds each word once.
func TestEveryStopWordTheEntryCountLeavesOutGivesNoLexeme(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	words := strings.Fields(englishStopList)
	if len(englishStopWords) != len(words) {
		t.Fatalf("englishStopList holds %d words and englishStopWords %d hashes: a word is there twice", len(words), len(englishStopWords))
	}
	var indexed []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(w order by w), '{}') from unnest($1::text[]) w
		 where length(search_vector('', search_text(w))) > 0 or length(search_vector('', search_text(upper(w)))) > 0
	`, words).Scan(&indexed); err != nil {
		t.Fatalf("read the vectors of the stop words: %v", err)
	}
	if len(indexed) > 0 {
		t.Fatalf("the words %v of englishStopList give a vector that holds them; keywordEntries would count below the vector", indexed)
	}
}

// TestTheEntryCountIsAtLeastTheLexemesOfLettersAboveASCIIInEitherLocale holds keywordEntries to
// the lexemes of words whose letters above ASCII differ only in case, under the two LC_CTYPEs a
// database can hold. Under en_US.utf8, the test server's and production's, the parser lowercases
// every letter, so "Éfoo" and "éfoo" are one lexeme; under C it lowercases ASCII letters alone, so
// they are two. A count that folded every rune would count one entry where the C database writes
// two.
func TestTheEntryCountIsAtLeastTheLexemesOfLettersAboveASCIIInEitherLocale(t *testing.T) {
	t.Parallel()
	const text = "Éfoo éfoo ÉFOO Über über ÜBER"
	counted := keywordEntries(map[uint64]struct{}{}, text)
	database := storetest.Open(t)
	var lexemes int64
	if err := database.Pool.QueryRow(t.Context(), `select length(search_vector('', search_text($1)))`, text).Scan(&lexemes); err != nil {
		t.Fatalf("read the test server's lexemes of the text: %v", err)
	}
	if counted < lexemes {
		t.Errorf("keywordEntries counts %d entries in %q, below the %d lexemes of its vector in the test server's locale", counted, text, lexemes)
	}
	// The C database holds no migration, so no search_vector. Over this text, which fits in one
	// vector and holds no underscore for search_text to break at, search_vector('', search_text(text))
	// is to_tsvector('english', text).
	if err := cTypeDatabase(t).QueryRow(t.Context(), `select length(to_tsvector('english', $1))`, text).Scan(&lexemes); err != nil {
		t.Fatalf("read the C database's lexemes of the text: %v", err)
	}
	if counted < lexemes {
		t.Errorf("keywordEntries counts %d entries in %q, below the %d lexemes of its vector in a database whose LC_CTYPE is C", counted, text, lexemes)
	}
}

// cTypeDatabase is a connection to an empty database of the test's own, of the encoding UTF8 and
// the locale C, dropped when the test ends. It is made from template0, the one template whose copy
// may take a locale other than the server's.
func cTypeDatabase(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	adminURL := testdb.WithConnectDeadline(t, os.Getenv(storetest.DatabaseURLEnv))
	server, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	name, err := testdb.NewDatabaseName("dispatch_c_ctype")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test server on %s: %v", server.Host, err)
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+
		" template template0 strategy file_copy encoding 'UTF8' locale 'C'"); err != nil {
		t.Fatalf("make a database of the locale C on %s: %v", server.Host, err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := testdb.DropContext(t)
		defer cancel()
		drop, err := pgx.Connect(dropCtx, adminURL)
		if err != nil {
			t.Errorf("connect to drop %s: %v", name, err)
			return
		}
		defer drop.Close(context.Background())
		if err := testdb.Drop(dropCtx, drop, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off in %s: %v", name, err)
	}
	conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, name))
	if err != nil {
		t.Fatalf("connect to %s: %v", name, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// TestAFillClosesABatchAtItsEntries runs a fill whose bound on entries (filler.bound) is
// fillTestEntries, far below what the bytes of its events bound, over a log whose versions count
// tens or hundreds of entries each (distinctWords): two issues, whose entries are mostly those of
// their spec, and comments. Every batch of more than one event counts at most the bound, and the
// lexemes Postgres wrote into the keyword index for its rows are at most what it counted; a
// comment that counts more than the bound is a batch alone; and every event has its rows, so the
// batch after a cut reads the events it left. ACME-1's spec is read with its bytes when its
// issue.created is decided (readSpecVersions), and ACME-2's, whose issue.created the log lacks,
// from the issue's rows at its retitle (readIssueRows): a fill that counted either spec as
// nothing puts the issue's batch past the bound.
func TestAFillClosesABatchAtItsEntries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	comment := func(prefix string, words int) textversionstest.Written {
		return textversionstest.Written{ID: writeComment(t, database, broker, distinctWords(prefix, words), true).event, Versions: 1}
	}

	want := []textversionstest.Written{{ID: createIssue(t, database, broker, 1, "Rotate the keys", "# Spec\n\n"+distinctWords("spec", 300)), Versions: 1}}
	first := want[0].ID
	want = append(want, comment("alpha", 60), comment("bravo", 60))
	over := comment("xray", fillTestEntries+100)
	want = append(want, over, comment("charlie", 60), comment("delta", 60))
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 2, "Audit the verifiers", "# Audit\n\n"+distinctWords("audit", 250))
	})
	retitled := textversionstest.CommitEvents(t, database, broker, issue.Event("issue.updated", "Audit the verifiers twice"))[0]
	want = append(want, textversionstest.Written{ID: retitled, Versions: 1}, comment("echo", 60), comment("foxtrot", 60))

	var logs logtest.Buffer
	fill := testFiller(database, events.NewHorizon(database.Pool), &logs)
	fill.bound.entries = fillTestEntries
	if err := fill.toHorizon(t.Context()); err != nil {
		t.Fatalf("the fill: %v", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, want)
	batches := messageLines(t, &logs, batchMessage, "entries")
	t.Logf("the fill wrote %d events in the batches %+v", len(want), batches)
	for _, b := range batches {
		if b.Events < 2 {
			continue
		}
		if b.Entries > fillTestEntries {
			t.Errorf("the batch of the %d events %d to %d counts %d entries, over the bound of %d", b.Events, b.First, b.Cursor, b.Entries, fillTestEntries)
		}
		if written := batchLexemes(t, database, b.First, b.Cursor); written > b.Entries {
			t.Errorf("the batch of the %d events %d to %d wrote %d lexemes into the keyword index and counted %d", b.Events, b.First, b.Cursor, written, b.Entries)
		}
	}
	for _, id := range []int64{first, retitled} {
		if b := batchOf(batches, id); b.Events < 2 {
			t.Errorf("event %d, an issue's, is in the batch %+v; the case needs it in a batch of more than one event, whose bound its spec's entries test", id, b)
		}
	}
	if b := batchOf(batches, over.ID); b.Events != 1 || b.First != over.ID {
		t.Errorf("the comment of event %d counts more than the bound and is in the batch %+v; want it a batch alone", over.ID, b)
	}
}

// fillTestEntries is the bound on entries of TestAFillClosesABatchAtItsEntries's fill: above
// each issue version's entries, about 300, so each issue's batch holds a comment's too, and below
// two issues' or an issue's and three comments'.
const fillTestEntries = 400

// TestTheReReadCountsTheEntriesOfTheRowsItRedoes writes two issue messages, each with a body an
// event cuts, of rereadTestWords words no two alike, then edited and deleted. A fill of rules
// version 1 (rulesVersion1) reads each message's create from its row, which the delete emptied,
// so the re-read of this build redoes that row from the body history, writing its vector again
// (redoQuery): about rereadTestWords entries of the keyword index each, where the versions the
// re-read decides of the edits and the deletes count a few. With a bound on entries between one
// message's and two's, the re-read takes a batch for each message: each batch of more than one
// event counts at most the bound, and the first counts at least the lexemes of the row it
// redid. Both rows end with their whole bodies, so the batch after the cut reads the events the
// cut left, and the rules version is raised.
func TestTheReReadCountsTheEntriesOfTheRowsItRedoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	horizon := events.NewHorizon(database.Pool)
	var messages []writtenComment
	var bodies []string
	for _, prefix := range []string{"alpha", "bravo"} {
		body := distinctWords(prefix, rereadTestWords)
		if _, truncated := model.EventBody(body); !truncated {
			t.Fatal("the message's body is one an event carries whole; the case needs one its event cuts")
		}
		message := writePost(t, database, broker, kindMessage, body)
		correctPost(t, database, broker, kindMessage, message.id, "Can the rotation wait for Friday?", false)
		correctPost(t, database, broker, kindMessage, message.id, "", true)
		messages, bodies = append(messages, message), append(bodies, body)
	}
	older := testFiller(database, horizon, io.Discard)
	older.rules = &rulesVersion1
	if err := older.toHorizon(t.Context()); err != nil {
		t.Fatalf("a fill of rules version 1: %v", err)
	}
	if body := createdBody(t, database, messages[0].event); body == bodies[0] {
		t.Fatal("the message's created row the fill of rules version 1 wrote holds its whole body, so the re-read redoes no row")
	}

	var logs logtest.Buffer
	this := testFiller(database, horizon, &logs)
	this.bound.entries = rereadTestEntries
	if err := this.toHorizon(t.Context()); err != nil {
		t.Fatalf("a fill of this build: %v", err)
	}
	var rereads []logLine
	for _, line := range messageLines(t, &logs, rereadMessage, "entries") {
		if line.Events > 0 {
			rereads = append(rereads, line)
		}
	}
	t.Logf("the re-read's batches: %+v", rereads)
	if len(rereads) < 2 {
		t.Fatalf("the re-read read its events in the batches %+v; want one for each message, whose redone row's entries take a batch near the bound of %d", rereads, rereadTestEntries)
	}
	for _, line := range rereads {
		if line.Events > 1 && line.Entries > rereadTestEntries {
			t.Errorf("the re-read's batch of %d events from event %d counts %d entries, over the bound of %d", line.Events, line.First, line.Entries, rereadTestEntries)
		}
	}
	if redone := batchLexemes(t, database, messages[0].event, messages[0].event); rereads[0].Entries < redone {
		t.Errorf("the re-read's first batch counts %d entries; the row it redid holds %d lexemes", rereads[0].Entries, redone)
	}
	for index, message := range messages {
		if body := createdBody(t, database, message.event); body != bodies[index] {
			t.Errorf("the created row of message %d holds %d bytes, not its whole body of %d: the re-read did not redo it", index, len(body), len(bodies[index]))
		}
	}
	if rules := readCursorRow(t, database).rules; rules != RulesVersion {
		t.Errorf("the cursor row holds rules version %d after the re-read, want %d", rules, RulesVersion)
	}
}

// rereadTestWords is the words of each message body of TestTheReReadCountsTheEntriesOfTheRowsItRedoes,
// 10 bytes each with their space (distinctWords): over contracts.DispatchEventBodyMax, so the
// message's event cuts its body; and rereadTestEntries the bound of its fill of this build,
// between one redone body's entries and two's.
const (
	rereadTestWords   = 3500
	rereadTestEntries = 5000
)

// distinctWords is n words no two alike, prefix and four digits each, a space between: Postgres
// reads each as a word of letters and digits (numword), which it neither stems nor drops, so its
// vector holds n lexemes, and keywordEntries counts n.
func distinctWords(prefix string, n int) string {
	var b strings.Builder
	for index := range n {
		if index > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s%04d", prefix, index)
	}
	return b.String()
}

// batchOf is the batch of batches that holds event id, the zero line where none does.
func batchOf(batches []logLine, id int64) logLine {
	for _, b := range batches {
		if b.First <= id && id <= b.Cursor {
			return b
		}
	}
	return logLine{}
}

// batchLexemes is the lexemes the rows of the events first to last hold, which their insert wrote
// into the keyword index (search_text_versions_search).
func batchLexemes(t *testing.T, database *store.Store, first, last int64) int64 {
	t.Helper()
	var lexemes int64
	if err := database.Pool.QueryRow(t.Context(),
		`select coalesce(sum(length(search)), 0) from search_text_versions where event_id between $1 and $2`, first, last).Scan(&lexemes); err != nil {
		t.Fatalf("read the lexemes of the rows of events %d to %d: %v", first, last, err)
	}
	return lexemes
}
