package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// serverLexemes is the length of the vector the fill's insert makes of a post's text on database
// (search_vector over search_text, insertVersionsQuery).
func serverLexemes(t *testing.T, database *store.Store, text string) int64 {
	t.Helper()
	var lexemes int64
	if err := database.Pool.QueryRow(t.Context(), `select length(search_vector('', search_text($1)))`, text).Scan(&lexemes); err != nil {
		t.Fatalf("read Postgres's lexemes of the text: %v", err)
	}
	return lexemes
}

// TestTheEntryCountIsAtLeastTheLexemesOfStopWordsBesideJoiners holds keywordEntries to the test
// server's own vector of each text that puts the english stop words behind a slash alone (`/the`,
// `/the,/a,/of`) or beside one character that joins a token: before a slash (`-/the`), after one
// (`/the-`), between two of them (`/the-the`), and after a word (`x-/the`, `/x-the`). The parser
// reads such a word as a path, a host or a part of a URL, a lexeme of its own, where a stop word
// alone gives none.
func TestTheEntryCountIsAtLeastTheLexemesOfStopWordsBesideJoiners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	texts := map[string]string{"behind a slash alone": "/the /a /of /and /to /the,/a,/of"}
	for name, joiner := range map[string]string{"a hyphen": "-", "an underscore": "_", "a point": ".", "a slash": "/", "a comma": ",",
		"a semicolon": ";", "a colon": ":", "a plus": "+", "an at sign": "@", "a tilde": "~", "an equals sign": "="} {
		var text strings.Builder
		for _, stop := range []string{"the", "a", "of", "and", "to"} {
			fmt.Fprintf(&text, "/%[1]s%[2]s%[1]s %[2]s/%[1]s /%[1]s%[2]s %[1]s%[2]s/%[1]s x%[2]s/%[1]s /x%[2]s%[1]s ", stop, joiner)
		}
		texts["beside "+name] = text.String()
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lexemes := serverLexemes(t, database, text)
			if counted := keywordEntries(map[uint64]struct{}{}, text); counted < lexemes {
				t.Fatalf("keywordEntries counts %d entries in the text, below the %d lexemes of its vector:\n%s", counted, lexemes, text)
			}
		})
	}
}

// productionShapedTexts are texts shaped as Dispatch's own posts and documents hold them: a
// spec's verification section with paths, commands, URLs and dispatch references; a checklist; a
// quote that names files; a table; a code block; and an ask block with its answer after it.
var productionShapedTexts = []struct{ shape, text string }{
	{"a verification section", "## Verification\n\nThe reviewer reads `packages/envoy/internal/dispatch/textversions/rules.go:935` and/or the fill's log. " +
		"Run `./scripts/dev-postgres.sh`, then `go test ./internal/dispatch/textversions/ -run '^TestA$'`.\n\n" +
		"See https://github.com/cybermonklabs/legion/pull/6853/files and dispatch://INFRA-7443/comment/5184d1df-0bad-44a6-bca5-aca82a2a1c03."},
	{"a checklist", "- [ ] The route answers 503 REFERENCES_TIMEOUT within 2 s; read/write of the cursor, I/O of the pod.\n" +
		"- [x] `c-loaded-runs` passes 50 of 50 at 5d61690fe701cc0cdff733492acab71fe6237925 (Job infra-7443-v7-m15-head-xid-2-pjp5s)."},
	{"a quote that names files", "> quoted: the keys rotate on Monday,/the audit follows; w/o the hold, a/b testing of the to/from fields fails.\n" +
		"> Path: ~/.config/omp/the.json, ../the/a.md and ./of/notes.txt."},
	{"a table", "| Check | Head | Verdict |\n|---|---|---|\n| c-fixed | `5d61690f` | fail |\n| c-mitigation | `5d61690f` | pass |\n\n" +
		"-/the and +/of were typos in the table."},
	{"a code block", "```go\nfunc (d *decider) entries(v version, starts bool) int64 {\n\treturn keywordEntries(d.tokens, v.Body) // a/the/of\n}\n```\n\n" +
		"The fix: `specEntriesSQL` reads `search_vector('', search_document_text(v.markdown))`."},
	{"an ask block and its answer", ":::ask{#rotation urgency=\"med\"}\nShould the signing keys rotate before the audit, and/or after it?\n:::\n\n" +
		"The answer is in /the/notes and ,/a log."},
}

// TestTheEntryCountIsAtLeastTheLexemesOfProductionShapedTexts holds keywordEntries to the test
// server's own vector of each of productionShapedTexts.
func TestTheEntryCountIsAtLeastTheLexemesOfProductionShapedTexts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range productionShapedTexts {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			lexemes := serverLexemes(t, database, row.text)
			if counted := keywordEntries(map[uint64]struct{}{}, row.text); counted < lexemes {
				t.Fatalf("keywordEntries counts %d entries in the text, below the %d lexemes of its vector:\n%s", counted, lexemes, row.text)
			}
		})
	}
}

// earlierFormSpec is a spec whose ask blocks sit inside runs of underscore-joined words, beside a
// host, a path and an e-mail address. The vector artifact_versions_search made of it before
// migration 20261121060636, which removed the ask blocks after search_text and so joined the run
// on each side of a block, holds fewer lexemes than the one the fill's insert makes of it now
// (issue_search_vector over search_document_text).
var earlierFormSpec = "# Rotate the keys\n\n" + productionShapedTexts[0].text + "\n\n" +
	"mail" + strings.Repeat("_a", 14) + ":::ask{q}:::" + strings.Repeat("b_", 3) + "user@example.com\n\n" +
	strings.Repeat("w_", 15) + ":::ask{}:::" + strings.Repeat("v_", 15) + "host.example.com/one/two/three/four\n\n" +
	strings.Repeat("alpha_", 8) + ":::ask{q}:::" + strings.Repeat("beta_", 9) + "gamma.delta.example.net/path/to/file.go\n"

// TestASpecVersionStoredInAnEarlierVectorFormCountsTheLexemesTheInsertWrites writes ACME-1 and
// ACME-2, each with earlierFormSpec as version 1 of its primary document, then stores each
// version's artifact_versions.search as the trigger before migration 20261121060636 made it, a
// vector shorter than the spec's part of the vector the insert writes. A batch's first cut counts
// that stored vector, and the batch then counts each spec it admitted exactly
// (decider.exactSpecs). So a batch of ACME-1's issue.created, whose spec readSpecVersions
// measures, and a batch of ACME-2's retitle alone, whose spec readIssueRows measures since the
// batch holds no earlier version of the issue, each count at least the lexemes the insert writes
// for its issue (issue_search_vector). A bound on entries that both stored counts fit, and both
// exact counts pass, ends the batch of the two issues' creates after the first.
func TestASpecVersionStoredInAnEarlierVectorFormCountsTheLexemesTheInsertWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	const first, second = "Rotate the keys", "Audit the verifiers"
	created := createIssue(t, database, broker, 1, first, earlierFormSpec)
	var audit textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		audit = textversionstest.InsertIssue(t, tx, 2, second, earlierFormSpec)
		textversionstest.AppendEvents(t, tx, broker, audit.Event("issue.created", second))
	})
	retitle := second + " twice"
	retitled := textversionstest.CommitEvents(t, database, broker, audit.Event("issue.updated", retitle))[0]
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions v
		   set search = search_vector('', regexp_replace(search_text(v.markdown), '(?s):::ask\{.*?:::', '', 'g'))
		  from artifacts a
		 where a.id = v.artifact_id and a.is_primary and a.issue_key = any($1)`,
		[]string{textversionstest.Project + "-1", textversionstest.Project + "-2"}); err != nil {
		t.Fatalf("store the earlier form of the specs' vectors: %v", err)
	}
	vectors := func(key, title string) (stored, specPart, written int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select length(v.search), length(search_vector('', search_document_text(v.markdown))), length(issue_search_vector($1, $2, v.markdown))
			  from artifact_versions v join artifacts a on a.id = v.artifact_id and a.is_primary
			 where a.issue_key = $1 and v.number = 1`, key, title).Scan(&stored, &specPart, &written); err != nil {
			t.Fatalf("read %s's vectors: %v", key, err)
		}
		return stored, specPart, written
	}
	stored, specPart, firstWritten := vectors(textversionstest.Project+"-1", first)
	if stored >= specPart {
		t.Fatalf("the earlier form of the spec's vector holds %d lexemes, the vector the insert makes of the spec %d; the test needs it shorter", stored, specPart)
	}
	_, _, retitleWritten := vectors(textversionstest.Project+"-2", retitle)
	batch := readBatch(t, database, created-1, retitled)
	decide := func(batch []event, bound batchBound) (decided, int) {
		t.Helper()
		tx, _ := textversionstest.BeginTransaction(t, database)
		defer func() { _ = tx.Rollback(context.Background()) }()
		got, n, err := decideVersions(ctx, tx, slog.New(slog.DiscardHandler), &currentRules, versionReadsOf(versions.HeadForm), batch, bound)
		if err != nil {
			t.Fatalf("decide the batch: %v", err)
		}
		return got, n
	}
	whole := batchBound{bytes: batchBytes, entries: batchEntries}

	if got, _ := decide(batch[:1], whole); got.Entries < firstWritten {
		t.Errorf("the batch of ACME-1's create counts %d entries, below the %d lexemes the insert writes for it", got.Entries, firstWritten)
	}
	if got, _ := decide(batch[2:], whole); got.Entries < retitleWritten {
		t.Errorf("the batch of ACME-2's retitle, measured from the issue's rows, counts %d entries, below the %d lexemes the insert writes for it",
			got.Entries, retitleWritten)
	}
	seen := map[uint64]struct{}{}
	firstHead := keywordEntries(seen, textversionstest.Project+"-1", first)
	secondHead := keywordEntries(seen, textversionstest.Project+"-2", second)
	bound := batchBound{bytes: batchBytes, entries: firstHead + specPart + secondHead + stored}
	if got, n := decide(batch[:2], bound); n != 1 || len(got.Versions) != 1 || got.Entries < firstWritten {
		t.Errorf("a bound of %d entries, which the two creates' stored counts fit and their exact counts pass, decided %d events, %d versions and %d entries; "+
			"want ACME-1's create alone, at least the %d lexemes the insert writes for it", bound.entries, n, len(got.Versions), got.Entries, firstWritten)
	}
}

// TestABatchParsesOnlyTheSpecsOfTheEventsItAdmits decides the creates of parsedSpecIssues issues
// in one batch bound to 1 byte, which admits the first alone, and counts the parses of their specs:
// the calls of search_vector (plpgsql, 0087) that pg_stat_xact_user_functions reads in the
// decision's transaction, less what it read before the decision, on a connection that counts the
// calls of plpgsql functions (track_functions = 'pl'). The first cut reads each spec's bytes and
// stored vector, which parses nothing, and the exact count parses the admitted spec alone
// (decider.exactSpecs), so a fill of history whose events name hundreds of large specs parses
// only what its byte bound admits. Postgres lets a session set track_functions only where its
// login is a superuser or holds that right, so the test skips without it, except on GitHub
// Actions, where it fails (testdb.SkipOutsideCI).
func TestABatchParsesOnlyTheSpecsOfTheEventsItAdmits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	var created []int64
	for n := 1; n <= parsedSpecIssues; n++ {
		created = append(created, createIssue(t, database, broker, n, fmt.Sprintf("Rotate the keys %d", n), earlierFormSpec))
	}
	batch := readBatch(t, database, created[0]-1, created[len(created)-1])
	var written int64
	if err := database.Pool.QueryRow(ctx, `select length(issue_search_vector($1, $2, $3))`,
		textversionstest.Project+"-1", "Rotate the keys 1", earlierFormSpec).Scan(&written); err != nil {
		t.Fatalf("read the lexemes the insert writes for ACME-1: %v", err)
	}

	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set track_functions = 'pl'`); err != nil {
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test database's login, %s, may not set track_functions: %v", conn.Config().User, err)
		}
		t.Fatalf("count the calls of plpgsql functions: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	parses := func(when string) int64 {
		t.Helper()
		var calls int64
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(calls), 0)::bigint from pg_stat_xact_user_functions
			 where schemaname = 'public' and funcname = 'search_vector'`).Scan(&calls); err != nil {
			t.Fatalf("read the parses %s: %v", when, err)
		}
		return calls
	}
	before := parses("before the decision")
	got, n, err := decideVersions(ctx, tx, slog.New(slog.DiscardHandler), &currentRules, versionReadsOf(versions.HeadForm), batch, batchBound{bytes: 1, entries: batchEntries})
	if err != nil {
		t.Fatalf("decide the batch: %v", err)
	}
	if calls := parses("after the decision") - before; calls != 1 {
		t.Errorf("the decision of %d creates bound to 1 byte parsed %d specs; want 1, the spec of the create it admits", len(batch), calls)
	}
	if n != 1 || got.Entries < written {
		t.Errorf("the batch bound to 1 byte decided %d events and %d entries; want ACME-1's create alone, at least the %d lexemes the insert writes for it",
			n, got.Entries, written)
	}
}

// parsedSpecIssues is how many creates TestABatchParsesOnlyTheSpecsOfTheEventsItAdmits decides:
// a batch that parsed every spec its events name would parse that many, not 1.
const parsedSpecIssues = 32
