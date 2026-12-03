package store

//ci:reads packages/envoy/internal/dispatch/store/testdata/search-corpus/** TestSearchTextKeepsEveryLexeme reads each file of its fixed corpus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// seedSearchDocument makes a project, an issue and a document artifact to hang versions on, and
// returns the artifact id.
func seedSearchDocument(t *testing.T, ctx context.Context, store *Store) string {
	t.Helper()
	var artifactID string
	if err := store.Pool.QueryRow(ctx, `
		with p as (insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example') returning key),
		i as (insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-1', 'CORE', 1, 'Search', '{"kind":"user","id":"alice"}', 'A') returning key),
		a as (insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by) select 'CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
		select id::text from a
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed document: %v", err)
	}
	return artifactID
}

// Search indexing takes time linear in the text (LEGION-465). Postgres's parser rescans a run
// such as `a_a_a_…` from every letter in it: to_tsvector('english', …) alone took 5.0 s, 21 s and
// 84 s for 25, 50 and 100 KB of `a_` on Postgres 16.15, so a 1 MiB body took hours and this
// statement timeout cancelled every shape below on the generated columns 0010 declared. Through
// search_text each takes under a second (0.85 s for 1 MiB of `a_`).
func TestSearchIndexesAPathologicalBodyInBoundedTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	artifactID := seedSearchDocument(t, ctx, store)
	for number, shape := range []string{"a_", "1_", "a-b_", "1.2_", "a_1_"} {
		body := strings.Repeat(shape, (1<<20)/len(shape))
		started := time.Now()
		// The insert runs in its own transaction so a statement_timeout bounds it; the rollback
		// releases the connection whatever happened, since Pool.Close waits for every connection.
		err := func() error {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "set local statement_timeout = '20s'"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`, artifactID, number+1, body); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "57014" {
			t.Fatalf("indexing 1 MiB of %q ran past 20 s: search indexing is not linear in the text", shape)
		}
		if err != nil {
			t.Fatalf("insert 1 MiB of %q: %v", shape, err)
		}
		t.Logf("1 MiB of %q indexed in %s", shape, time.Since(started).Round(time.Millisecond))
	}
}

// search_text changes no lexeme of ordinary text, and none of a pathological body it breaks: a
// run split at an underscore gives the words the parser read between the underscores anyway.
//
// The corpus is a fixed copy of five Markdown files from packages/envoy at db272fbb. It is the
// smallest set by total size that covers every PostgreSQL token type found in the module's 294
// Markdown files under both C and C.UTF-8 ctype.
//
// The parser classifies characters by the database's ctype. A C database reads non-ASCII
// punctuation such as — and … as letters, so only C yields hword and hword_part in this corpus.
// The test requires the 21 token types both locales yield. Editing documentation elsewhere
// changes no input of this test.
func TestSearchTextKeepsEveryLexeme(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	same := func(name, body string) {
		t.Helper()
		var equal bool
		var lost, gained []string
		if err := store.Pool.QueryRow(ctx, `
			with raw as (select to_tsvector('english', $1) as v), broken as (select to_tsvector('english', search_text($1)) as v)
			select raw.v = broken.v,
			       array(select unnest(tsvector_to_array(raw.v)) except select unnest(tsvector_to_array(broken.v))),
			       array(select unnest(tsvector_to_array(broken.v)) except select unnest(tsvector_to_array(raw.v)))
			  from raw, broken
		`, body).Scan(&equal, &lost, &gained); err != nil {
			t.Fatalf("%s: compare vectors: %v", name, err)
		}
		if !equal {
			t.Errorf("%s: search_text changed the lexemes: lost %q, gained %q", name, lost, gained)
		}
	}
	corpus := filepath.Join("testdata", "search-corpus")
	entries, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatalf("read corpus directory: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("no files in %s", corpus)
	}
	bodies := make([]string, 0, len(entries))
	for _, entry := range entries {
		path := filepath.Join(corpus, entry.Name())
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		same(path, text)
		bodies = append(bodies, text)
	}

	want := []string{
		"asciihword", "asciiword", "blank", "email", "entity", "file", "float", "host",
		"hword_asciipart", "hword_numpart", "int", "numhword",
		"numword", "protocol", "sfloat", "tag", "uint", "url", "url_path", "version", "word",
	}
	var missing []string
	if err := store.Pool.QueryRow(ctx, `
		select array(
			select unnest($2::text[])
			except
			select token.alias
			from unnest($1::text[]) as corpus(body)
			cross join lateral ts_debug('english', corpus.body) as token
			order by 1
		)
	`, bodies, want).Scan(&missing); err != nil {
		t.Fatalf("check corpus token types: %v", err)
	}
	if len(missing) != 0 {
		t.Errorf("corpus is missing PostgreSQL token types: %q", missing)
	}

	// A pathological body the function breaks, small enough for the raw parse to finish; an empty
	// text (a binary artifact version's, after its coalesce); and snake-case identifiers.
	same("x_ run", strings.Repeat("x_", 5000))
	same("empty", "")
	same("snake runs", strings.Repeat("alpha_beta_gamma_delta_epsilon_zeta_eta_theta_iota_kappa_lambda_mu_nu_xi_omicron_pi_rho_sigma_tau ", 50))
}
