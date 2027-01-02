//go:build testhooks

package search_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func profileOracleBase(t *testing.T) {
	type corpusStep struct {
		what, statement string
		arguments       []any
		rows            int64
	}
	stepsOf := func() []corpusStep {
		items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, searchResultsItems, 1, 1}
		versions := []any{searchResultsItems, 1, 1}
		return []corpusStep{
			{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
				searchResultsItem, items, 0},
			{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
				searchResultsItem, items, 0},
			{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from generate_series($2::int, $1::int, $3::int) n
			join artifacts a on a.slug = 'ibex-notes-' || n
		`, versions, 0},
			{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end, item.at` +
				searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, 0},
			{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
				searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, 0},
			{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
				searchResultsItem, items, 0},
		}
	}

	for round := range 3 {
		for _, mode := range []string{"as now", "no full scan", "comments analyzed"} {
			database := storetest.Open(t)
			handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: searchResultsEmbedder()})
			apitest.CreateTestProject(t, handler, searchResultsProjects[:]...)
			stop()
			connection, err := database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			settings := []string{"set statement_timeout = 0"}
			if mode == "no full scan" {
				settings = append(settings, "set enable_seqscan = off")
			}
			for _, setting := range settings {
				if _, err := connection.Exec(t.Context(), setting); err != nil {
					t.Fatal(err)
				}
			}
			var total time.Duration
			line := ""
			for _, step := range stepsOf() {
				started := time.Now()
				if mode == "comments analyzed" && step.what == "the messages" {
					if _, err := connection.Exec(t.Context(), "analyze comments"); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := connection.Exec(t.Context(), step.statement, step.arguments...); err != nil {
					t.Fatalf("write %s: %v", step.what, err)
				}
				took := time.Since(started)
				total += took
				line += fmt.Sprintf(" %s %.2f", step.what, took.Seconds())
			}
			connection.Release()
			fmt.Fprintf(os.Stderr, "PROFILE %d | %-17s | all %.2f |%s\n", round, mode, total.Seconds(), line)
		}
	}
}
