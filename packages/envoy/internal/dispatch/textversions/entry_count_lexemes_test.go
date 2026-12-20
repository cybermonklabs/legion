package textversions

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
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

// TestASpecVersionStoredInAnEarlierVectorFormCountsTheLexemesTheInsertWrites writes ACME-1 with
// earlierFormSpec as version 1 of its primary document, then stores that version's
// artifact_versions.search as the trigger before migration 20261121060636 made it, a vector
// shorter than the spec's part of the vector the insert writes. Both reads that measure a spec
// for a batch (readSpecVersions and readIssueRows, through specEntriesSQL) count, with the
// entries of the key and the title, at least the lexemes of the vector the insert writes for the
// issue (issue_search_vector over the version's markdown).
func TestASpecVersionStoredInAnEarlierVectorFormCountsTheLexemesTheInsertWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	const key, title = textversionstest.Project + "-1", "Rotate the keys"
	createIssue(t, database, events.NewBroker(), 1, title, earlierFormSpec)
	ctx := t.Context()
	var spec specVersion
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, key).Scan(&spec.artifact); err != nil {
		t.Fatalf("read %s's primary document: %v", key, err)
	}
	spec.number = 1
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions
		   set search = search_vector('', regexp_replace(search_text(markdown), '(?s):::ask\{.*?:::', '', 'g'))
		 where artifact_id = $1::uuid and number = $2`, spec.artifact, spec.number); err != nil {
		t.Fatalf("store the earlier form of the spec's vector: %v", err)
	}
	var stored, specPart, written int64
	if err := database.Pool.QueryRow(ctx, `
		select length(search), length(search_vector('', search_document_text(markdown))), length(issue_search_vector($3, $4, markdown))
		  from artifact_versions where artifact_id = $1::uuid and number = $2`,
		spec.artifact, spec.number, key, title).Scan(&stored, &specPart, &written); err != nil {
		t.Fatalf("read the spec's vectors: %v", err)
	}
	if stored >= specPart {
		t.Fatalf("the earlier form of the spec's vector holds %d lexemes, the vector the insert makes of the spec %d; the test needs it shorter", stored, specPart)
	}
	head := keywordEntries(map[uint64]struct{}{}, key, title)

	tx, at := textversionstest.BeginTransaction(t, database)
	defer func() { _ = tx.Rollback(context.Background()) }()
	specs, err := readSpecVersions(ctx, tx, []specVersion{spec})
	if err != nil {
		t.Fatal(err)
	}
	if counted := head + specs[spec].entries; counted < written {
		t.Errorf("readSpecVersions counts %d entries for the spec (%d with the key and the title), below the %d lexemes the insert writes for %s",
			specs[spec].entries, counted, written, key)
	}
	rows, ok, err := readIssueRows(ctx, tx, key, at)
	if err != nil || !ok {
		t.Fatalf("read %s's rows: %t, %v", key, ok, err)
	}
	if counted := head + rows.specEntries; counted < written {
		t.Errorf("readIssueRows counts %d entries for the spec (%d with the key and the title), below the %d lexemes the insert writes for %s",
			rows.specEntries, counted, written, key)
	}
}
