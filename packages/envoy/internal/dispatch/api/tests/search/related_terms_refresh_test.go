//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type storedTermCounts struct {
	ndoc  map[string]int
	items int
}

func readStoredTermCounts(t *testing.T, database *store.Store, project string) storedTermCounts {
	t.Helper()
	ctx := context.Background()
	counts := storedTermCounts{ndoc: map[string]int{}}
	rows, err := database.Pool.Query(ctx,
		`select lexeme, ndoc from search_term_stats where project_key = $1`, project)
	if err != nil {
		t.Fatalf("read %s's term statistics: %v", project, err)
	}
	defer rows.Close()
	for rows.Next() {
		var lexeme string
		var ndoc int
		if err := rows.Scan(&lexeme, &ndoc); err != nil {
			t.Fatalf("scan %s's term statistics: %v", project, err)
		}
		counts.ndoc[lexeme] = ndoc
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's term statistics: %v", project, err)
	}
	if err := database.Pool.QueryRow(ctx,
		`select items from search_term_totals where project_key = $1`, project).Scan(&counts.items); err != nil {
		t.Fatalf("read %s's item count: %v", project, err)
	}
	return counts
}

func termCountDifference(applied, rebuilt map[string]int) []string {
	lexemes := map[string]bool{}
	for lexeme := range applied {
		lexemes[lexeme] = true
	}
	for lexeme := range rebuilt {
		lexemes[lexeme] = true
	}
	var out []string
	for _, lexeme := range slices.Sorted(maps.Keys(lexemes)) {
		if applied[lexeme] != rebuilt[lexeme] {
			out = append(out, fmt.Sprintf("%s applied=%d rebuilt=%d", lexeme, applied[lexeme], rebuilt[lexeme]))
		}
	}
	return out
}

func assertCountsEqualAFullRebuild(t *testing.T, database *store.Store, project string) {
	t.Helper()
	applied := readStoredTermCounts(t, database, project)
	if _, err := database.Pool.Exec(context.Background(),
		`update search_term_totals set snapshot = null where project_key = $1`, project); err != nil {
		t.Fatalf("clear %s's snapshot: %v", project, err)
	}
	if rebuilt := testserver.RefreshTermStatsPass(t, database, project); rebuilt.Mode != core.SearchTermModeFullForTest {
		t.Fatalf("the rebuild ran in mode %q, want %q", rebuilt.Mode, core.SearchTermModeFullForTest)
	}
	rebuilt := readStoredTermCounts(t, database, project)
	if applied.items != rebuilt.items {
		t.Fatalf("items = %d, want %d, the count a full rebuild writes", applied.items, rebuilt.items)
	}
	if difference := termCountDifference(applied.ndoc, rebuilt.ndoc); len(difference) > 0 {
		t.Fatalf("the applied counts differ from a full rebuild's: %v", difference)
	}
	if len(rebuilt.ndoc) == 0 {
		t.Fatal("the project holds no lexeme at all, so the comparison decided nothing")
	}
}

type termFixture struct {
	database *store.Store
	project  string
	issueKey string
	document string
}

func newTermFixture(t *testing.T, project string) termFixture {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	fixture := termFixture{database: database, project: project, issueKey: project + "-1"}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Astrolabe survey', '{"kind":"user","id":"alice"}', 'U')
	`, fixture.issueKey, project); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ($1, 'atlas', 'Atlas.md', 'doc', '{"kind":"user","id":"alice"}') returning id
	`, project).Scan(&fixture.document); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	for _, seed := range []struct {
		what      string
		statement string
		argument  any
	}{
		{"the document's version", `insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, '# Atlas' || chr(10) || chr(10) || 'The plateau ranges north.' || chr(10), '[]')`, fixture.document},
		{"the comment", `insert into comments (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}', 'The rete needs cleaning.')`, fixture.issueKey},
		{"the ask", `insert into asks (issue_key, author, question)
			values ($1, '{"kind":"user","id":"alice"}', 'Which quadrant do we keep?')`, fixture.issueKey},
		{"the message", `insert into messages (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}', 'The survey is booked.')`, fixture.issueKey},
	} {
		if _, err := database.Pool.Exec(ctx, seed.statement, seed.argument); err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}
	if first := testserver.RefreshTermStatsPass(t, database, project); first.Mode != core.SearchTermModeFullForTest {
		t.Fatalf("the first pass ran in mode %q, want %q", first.Mode, core.SearchTermModeFullForTest)
	}
	return fixture
}

func (f termFixture) addTermComment(t *testing.T, body string) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)
	`, f.issueKey, body); err != nil {
		t.Fatalf("write a comment: %v", err)
	}
}

func queuedChanges(t *testing.T, database *store.Store) int {
	t.Helper()
	var queued int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from search_term_queue`).Scan(&queued); err != nil {
		t.Fatalf("count the queued changes: %v", err)
	}
	return queued
}

func TestRefreshAppliesEveryKindOfChangeAsAFullRebuildCountsIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := relatedTermsServer(t)
	const project = "TERM"
	issue := apitest.CreateInteractionIssue(t, handler, project, "Astrolabe survey", "The astrolabe measures altitude.\n")
	document := testserver.CreateProjectDocument(t, handler, project, "atlas.md", "# Atlas\n\nThe plateau ranges north.\n")
	testserver.RefreshTermStatsPass(t, database, project)

	var comment, ask, message string
	for _, change := range []struct {
		name  string
		apply func(t *testing.T)
	}{
		{"an issue title edit", func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
				map[string]any{"title": "Sextant survey"}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("edit the title: status=%d body=%s", response.Code, response.Body.String())
			}
		}},
		{"a new document version", func(t *testing.T) {
			testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nThe quadrant is calibrated.\n")
			testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nThe gnomon is calibrated.\n")
		}},
		{"a comment on an issue", func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
				map[string]any{"body": "The rete needs cleaning."}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("comment on the issue: status=%d body=%s", response.Code, response.Body.String())
			}
			comment = apitest.DecodeBody[model.Comment](t, response).ID
		}},
		{"a comment on a document", func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
				map[string]any{"body": "The alidade is missing."}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("comment on the document: status=%d body=%s", response.Code, response.Body.String())
			}
		}},
		{"an ask attached to a document block", func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Which quadrant do we keep?"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("ask on the issue: status=%d body=%s", response.Code, response.Body.String())
			}
			ask = apitest.DecodeBody[model.Ask](t, response).ID
			if _, err := database.Pool.Exec(context.Background(), `
				update asks set block_id = 'ask-1', block_artifact_id = $2, question = $3 where id = $1
			`, ask, issue.PrimaryArtifactID, "Which azimuth do we keep?"); err != nil {
				t.Fatalf("attach the ask to a block: %v", err)
			}
		}},
		{"a message", func(t *testing.T) {
			created := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The survey is booked."}, "alice")
			message = created.ID
		}},
		{"the comment deleted", func(t *testing.T) {
			if _, err := database.Pool.Exec(context.Background(), `delete from comments where id = $1`, comment); err != nil {
				t.Fatalf("delete the comment: %v", err)
			}
		}},
		{"the ask deleted", func(t *testing.T) {
			if _, err := database.Pool.Exec(context.Background(), `delete from asks where id = $1`, ask); err != nil {
				t.Fatalf("delete the ask: %v", err)
			}
		}},
		{"the message deleted", func(t *testing.T) {
			if _, err := database.Pool.Exec(context.Background(), `delete from comments where id = $1`, message); err != nil {
				t.Fatalf("delete the message: %v", err)
			}
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			change.apply(t)
			applied := testserver.RefreshTermStatsPass(t, database, project)
			if applied.Mode != core.SearchTermModeStepForTest || applied.Changes == 0 {
				t.Fatalf("the pass ran mode=%s changes=%d, want a step that applied something", applied.Mode, applied.Changes)
			}
			assertCountsEqualAFullRebuild(t, database, project)
		})
	}
}

func TestRefreshRebuildsInFullAfterTheOldReleaseWroteTheRow(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "ROLL")
	fixture.addTermComment(t, "The gnomon casts a shadow.")
	if applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); applied.Mode != core.SearchTermModeStepForTest {
		t.Fatalf("the pass ran in mode %q, want %q", applied.Mode, core.SearchTermModeStepForTest)
	}

	runMainSearchTermStatsRebuild(t, fixture.database, fixture.project)
	fixture.addTermComment(t, "The alidade needs a new pin.")

	next := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	if next.Mode != core.SearchTermModeFullForTest {
		t.Fatalf("the pass after the old release's rebuild ran in mode %q, want %q", next.Mode, core.SearchTermModeFullForTest)
	}
	if queued := queuedChanges(t, fixture.database); queued != 0 {
		t.Fatalf("%d changes are still queued, want the full build to have dropped the ones it counted", queued)
	}
	assertCountsEqualAFullRebuild(t, fixture.database, fixture.project)
}

func TestRefreshCountsAWriterThatCommitsAfterAPass(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "RACE")
	ctx := context.Background()
	writer, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the writer's transaction: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The vernier reads true.')
	`, fixture.issueKey); err != nil {
		t.Fatalf("write the comment: %v", err)
	}

	if _, err := fixture.database.Pool.Exec(ctx,
		`update search_term_totals set snapshot = null where project_key = $1`, fixture.project); err != nil {
		t.Fatalf("clear the snapshot: %v", err)
	}
	if rebuilt := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); rebuilt.Mode != core.SearchTermModeFullForTest {
		t.Fatalf("the pass ran in mode %q, want %q", rebuilt.Mode, core.SearchTermModeFullForTest)
	}
	counted := readStoredTermCounts(t, fixture.database, fixture.project)
	if counted.ndoc["vernier"] != 0 {
		t.Fatalf("the full build counted 'vernier', which its own snapshot could not see")
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer's transaction: %v", err)
	}

	applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	if applied.Mode != core.SearchTermModeStepForTest || applied.Changes != 1 {
		t.Fatalf("the pass ran mode=%s changes=%d, want one step change", applied.Mode, applied.Changes)
	}
	if stored := readStoredTermCounts(t, fixture.database, fixture.project); stored.ndoc["vernier"] != 1 {
		t.Fatalf("'vernier' has df %d after the writer committed, want 1", stored.ndoc["vernier"])
	}
	assertCountsEqualAFullRebuild(t, fixture.database, fixture.project)
}

func TestRefreshCountsAProjectCreatedSinceTheLastPass(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "FIRST")
	ctx := context.Background()
	for _, seed := range []struct {
		what      string
		statement string
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('LATER', 'Later', 'alice')`},
		{"its issue", `insert into issues (key, project_key, number, title, created_by, rank)
			values ('LATER-1', 'LATER', 1, 'Theodolite survey', '{"kind":"user","id":"alice"}', 'U')`},
		{"its comment", `insert into comments (issue_key, author, body)
			values ('LATER-1', '{"kind":"user","id":"alice"}', 'The theodolite is level.')`},
	} {
		if _, err := fixture.database.Pool.Exec(ctx, seed.statement); err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}

	if outcome, err := search.RefreshEverySearchTermStats(ctx, fixture.database.Pool); err != nil || outcome.MissingInputs != "" {
		t.Fatalf("refresh every project's term statistics: %+v, %v", outcome, err)
	}

	var items int
	if err := fixture.database.Pool.QueryRow(ctx,
		`select items from search_term_totals where project_key = 'LATER'`).Scan(&items); err != nil {
		t.Fatalf("read the new project's item count: %v", err)
	}
	if items != 2 {
		t.Fatalf("the new project holds %d items, want its issue and its comment", items)
	}
	if queued := queuedChanges(t, fixture.database); queued != 0 {
		t.Fatalf("%d changes are still queued after a pass over every project", queued)
	}
	assertCountsEqualAFullRebuild(t, fixture.database, "LATER")
}

func TestAPassDropsTheQueuedChangesThatNameNoProject(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "GONE")
	ctx := context.Background()
	for _, deleted := range []string{
		`delete from messages where issue_key = $1`,
		`delete from asks where issue_key = $1`,
		`delete from comments where issue_key = $1`,
		`delete from issues where key = $1`,
	} {
		if _, err := fixture.database.Pool.Exec(ctx, deleted, fixture.issueKey); err != nil {
			t.Fatalf("delete the issue and what it holds: %v", err)
		}
	}
	if queued := queuedChanges(t, fixture.database); queued == 0 {
		t.Fatal("the delete queued nothing, so the test holds nothing")
	}

	if outcome, err := search.RefreshEverySearchTermStats(ctx, fixture.database.Pool); err != nil || outcome.MissingInputs != "" {
		t.Fatalf("refresh every project's term statistics: %+v, %v", outcome, err)
	}

	if queued := queuedChanges(t, fixture.database); queued != 0 {
		t.Fatalf("%d changes that name no project are still queued after a pass", queued)
	}
	if _, err := fixture.database.Pool.Exec(ctx,
		`update search_term_totals set snapshot = null where project_key = $1`, fixture.project); err != nil {
		t.Fatalf("clear the snapshot: %v", err)
	}
	testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	if counts := readStoredTermCounts(t, fixture.database, fixture.project); counts.ndoc["astrolab"] != 0 {
		t.Fatalf("the count from the project's items still holds the deleted issue's words: %v", counts.ndoc)
	}
}

const releaseBeforeRelatedTermsSQL = `
with body as (
  select search_document_text($2::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
totals as (
  select items, refreshed_at from search_term_totals where project_key = $1
),
own_items as (
  select i.search from issues i cross join totals t
   where i.key = $3 and i.project_key = $1 and i.created_at <= t.refreshed_at
  union all
  select v.search from artifacts a cross join totals t
    join lateral (select v.search from artifact_versions v
                  where v.artifact_id = a.id and v.created_at <= t.refreshed_at
                  order by v.number desc limit 1) v on true
   where a.kind = 'doc' and a.project_key = $1 and (a.issue_key = $3 or a.id = $4::uuid)
  union all
  select c.search from comments c cross join totals t
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
   where (c.issue_key = $3 or c.artifact_id = $4::uuid) and coalesce(i.project_key, a.project_key) = $1
     and c.created_at <= t.refreshed_at
  union all
  select k.search from asks k cross join totals t
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where (k.issue_key = $3 or coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)
     and coalesce(i.project_key, a.project_key) = $1 and k.created_at <= t.refreshed_at
  union all
  select m.search from messages m cross join totals t
    join issues i on i.key = m.issue_key
   where m.issue_key = $3 and i.project_key = $1 and m.created_at <= t.refreshed_at
),
own_counts as (
  select u.lexeme, count(*) as n
    from own_items o cross join lateral unnest(o.search) u
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
words as (
  select w.word, min(w.n) as n
    from regexp_split_to_table(search_text($5::text), '\s+') with ordinality w(word, n)
   where w.word <> ''
   group by w.word
),
surfaces as (
  select distinct on (u.lexeme) u.lexeme, regexp_replace(w.word, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g') as word
    from words w
    cross join lateral (select to_tsvector('english', w.word) as vector) wv
    cross join lateral unnest(wv.vector) u
   order by u.lexeme, length(wv.vector) > 1, w.n
)
select l.lexeme, l.tf, quote_literal(l.lexeme),
       case when s.ndoc is not null then greatest(s.ndoc - coalesce(o.n, 0), 0) end,
       coalesce(sf.word, ''), t.items
  from text_lexemes l
  left join totals t on true
  left join search_term_stats s on t.items is not null and s.project_key = $1 and s.lexeme = l.lexeme
  left join own_counts o on o.lexeme = l.lexeme
  left join surfaces sf on sf.lexeme = l.lexeme`

func relatedTermDF(t *testing.T, database *store.Store, project, text, excludeIssue string) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), releaseBeforeRelatedTermsSQL, project, text, excludeIssue, nil, text)
	if err != nil {
		t.Fatalf("read the related terms of %s: %v", project, err)
	}
	defer rows.Close()
	found := map[string]int{}
	for rows.Next() {
		var lexeme, quoted, surface string
		var tf int
		var df, items *int
		if err := rows.Scan(&lexeme, &tf, &quoted, &df, &surface, &items); err != nil {
			t.Fatalf("scan the related terms of %s: %v", project, err)
		}
		if df != nil {
			found[lexeme] = *df
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the related terms of %s: %v", project, err)
	}
	return found
}

func TestRelatedTermDFAfterAStepPassEqualsAFullRebuilds(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "DF")
	ctx := context.Background()
	if _, err := fixture.database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DF-2', 'DF', 2, 'Quadrant and gnomon', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("write the owner issue: %v", err)
	}
	fixture.addTermComment(t, "The gnomon casts a shadow.")

	if applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); applied.Mode != core.SearchTermModeStepForTest {
		t.Fatalf("the pass ran in mode %q, want %q", applied.Mode, core.SearchTermModeStepForTest)
	}
	const text = "quadrant gnomon astrolabe"
	stepped := relatedTermDF(t, fixture.database, fixture.project, text, "DF-2")
	if stepped["gnomon"] == 0 {
		t.Fatalf("df after the step pass = %v, want the comment's 'gnomon' counted", stepped)
	}

	if _, err := fixture.database.Pool.Exec(ctx,
		`update search_term_totals set snapshot = null where project_key = $1`, fixture.project); err != nil {
		t.Fatalf("clear the snapshot: %v", err)
	}
	testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	rebuilt := relatedTermDF(t, fixture.database, fixture.project, text, "DF-2")
	if !maps.Equal(stepped, rebuilt) {
		t.Fatalf("df after the step pass = %v, want a full rebuild's %v", stepped, rebuilt)
	}
}

const itemRowsReadSQL = `
select coalesce((select sum(seq_tup_read + idx_tup_fetch) from pg_stat_user_tables
                  where relname in ('issues', 'artifacts', 'artifact_versions', 'comments', 'asks', 'messages')), 0)
     + coalesce((select sum(idx_tup_read) from pg_stat_user_indexes
                  where relname in ('issues', 'artifacts', 'artifact_versions', 'comments', 'asks', 'messages')), 0)`

func itemRowsRead(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush the connection's statistics: %v", err)
	}
	var read int64
	if err := pool.QueryRow(ctx, itemRowsReadSQL).Scan(&read); err != nil {
		t.Fatalf("read the item tables' counters: %v", err)
	}
	return read
}

func TestARefreshWithNoChangeReadsNoItem(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "QUIET")
	config, err := store.PoolConfig(fixture.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("read the test database's connection string: %v", err)
	}
	config.MaxConns, config.MinConns = 1, 1
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	testcleanup.Add(t, raw.Close)
	alone := store.NewPool(raw)

	if _, err := core.RefreshSearchTermStatsForTest(context.Background(), alone, fixture.project); err != nil {
		t.Fatalf("refresh before the reading: %v", err)
	}
	before := itemRowsRead(t, alone)
	measured, err := core.RefreshSearchTermStatsForTest(context.Background(), alone, fixture.project)
	if err != nil {
		t.Fatalf("refresh with nothing queued: %v", err)
	}
	if measured.Mode != core.SearchTermModeStepForTest || measured.Changes != 0 {
		t.Fatalf("the pass ran mode=%s changes=%d, want a step with nothing to apply", measured.Mode, measured.Changes)
	}
	after := itemRowsRead(t, alone)
	if after != before {
		t.Fatalf("the pass read %d rows of the item tables, want none", after-before)
	}
}

func TestAnEventAppendQueuesNoChange(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "EVENT")
	ctx := context.Background()
	if queued := queuedChanges(t, fixture.database); queued != 0 {
		t.Fatalf("%d changes are queued before the appends", queued)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `
		update issues set last_seq = $2, updated_at = greatest(updated_at, $3) where key = $1
	`, fixture.issueKey, 7, time.Now()); err != nil {
		t.Fatalf("advance the issue's event sequence: %v", err)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `
		update artifacts set last_seq = $2 where id = $1
	`, fixture.document, 7); err != nil {
		t.Fatalf("advance the document's event sequence: %v", err)
	}
	if queued := queuedChanges(t, fixture.database); queued != 0 {
		t.Fatalf("the two event appends queued %d changes, want none", queued)
	}
}

func TestADirectWriteOfTheSearchVectorQueuesTheChange(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "VECTOR")
	ctx := context.Background()
	for _, item := range []struct {
		table     string
		statement string
		argument  any
	}{
		{"issues", `update issues set search = to_tsvector('simple', 'quadrant') where key = $1`, fixture.issueKey},
		{"comments", `update comments set search = to_tsvector('simple', 'rete') where issue_key = $1`, fixture.issueKey},
		{"asks", `update asks set search = to_tsvector('simple', 'quadrant') where issue_key = $1`, fixture.issueKey},
		{"messages", `update messages set search = to_tsvector('simple', 'plateau') where issue_key = $1`, fixture.issueKey},
	} {
		if _, err := fixture.database.Pool.Exec(ctx, `delete from search_term_queue`); err != nil {
			t.Fatalf("empty the queue before the %s write: %v", item.table, err)
		}
		result, err := fixture.database.Pool.Exec(ctx, item.statement, item.argument)
		if err != nil {
			t.Fatalf("write %s.search: %v", item.table, err)
		}
		written := result.RowsAffected()
		if written == 0 {
			t.Fatalf("the write of %s.search matched no row, so it tests nothing", item.table)
		}
		if queued := queuedChanges(t, fixture.database); queued == 0 {
			t.Fatalf("a write of %s.search over %d rows queued no change", item.table, written)
		}
	}
}

func TestAStepPassLeavesOnlyChangesItsSnapshotCannotSee(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "SNAP")
	ctx := context.Background()
	writer, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the writer's transaction: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The vernier reads true.')
	`, fixture.issueKey); err != nil {
		t.Fatalf("write the uncommitted comment: %v", err)
	}
	fixture.addTermComment(t, "The gnomon casts a shadow.")

	if applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); applied.Changes != 1 {
		t.Fatalf("the pass applied %d changes, want the one its snapshot could see", applied.Changes)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer's transaction: %v", err)
	}

	var written, moved bool
	if err := fixture.database.Pool.QueryRow(ctx, `
		select snapshot is not null, refreshed_at = snapshot_at from search_term_totals where project_key = $1
	`, fixture.project).Scan(&written, &moved); err != nil {
		t.Fatalf("read the totals row: %v", err)
	}
	if !written || !moved {
		t.Fatalf("the totals row has snapshot written=%t refreshed_at = snapshot_at=%t, want both", written, moved)
	}
	var left, visible int
	if err := fixture.database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where pg_visible_in_snapshot(q.xid, t.snapshot))
		  from search_term_queue q, search_term_totals t where t.project_key = $1
	`, fixture.project).Scan(&left, &visible); err != nil {
		t.Fatalf("read the queue against the pass's snapshot: %v", err)
	}
	if left != 1 {
		t.Fatalf("%d changes are queued, want the one the pass could not see", left)
	}
	if visible != 0 {
		t.Fatalf("%d queued changes are visible in the pass's own snapshot, want none", visible)
	}
}

func TestOnePassDrainsAQueueDeeperThanOneBatch(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "DEEP")
	ctx := context.Background()
	for n := range 2000 {
		fixture.addTermComment(t, fmt.Sprintf("Sighting %d of the gnomon at azimuth %d.", n+1, n+1))
	}
	if queued := queuedChanges(t, fixture.database); queued != 2000 {
		t.Fatalf("search_term_queue holds %d changes before upkeep, want the 2000 committed comments", queued)
	}
	if drain := search.DrainSearchItemsQueueForTest(ctx, fixture.database); drain != search.SearchItemsDrainedForTest {
		t.Fatalf("the search items worker's pass ended %d, want its queue drained (%d)", drain, search.SearchItemsDrainedForTest)
	}
	var itemsQueued, indexed int
	if err := fixture.database.Pool.QueryRow(ctx, `
		select (select count(*) from search_items_queue),
		       (select count(*) from search_items
		         where project_key = $1 and kind = 'comment'
		           and search @@ plainto_tsquery('english', 'gnomon azimuth sighting'))
	`, fixture.project).Scan(&itemsQueued, &indexed); err != nil {
		t.Fatalf("read the keyword index after upkeep: %v", err)
	}
	t.Logf("search_items_queue after upkeep = %d rows (limit 500)", itemsQueued)
	if itemsQueued > 500 {
		t.Fatalf("search_items_queue holds %d rows after upkeep, want at most 500", itemsQueued)
	}
	if indexed != 2000 {
		t.Fatalf("the keyword index holds %d matching comments after upkeep, want all 2000", indexed)
	}

	applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	if applied.Mode != core.SearchTermModeStepForTest || applied.Changes != 2000 {
		t.Fatalf("the pass ran mode=%s changes=%d, want every one of the 2000 queued comments", applied.Mode, applied.Changes)
	}
	queued := queuedChanges(t, fixture.database)
	t.Logf("search_term_queue after one refresh pass = %d rows (limit 500)", queued)
	if queued > 500 {
		t.Fatalf("search_term_queue holds %d rows after one refresh pass, want at most 500", queued)
	}
	if queued != 0 {
		t.Fatalf("%d changes are still queued after the pass", queued)
	}
	const text = "gnomon azimuth sighting astrolabe"
	stepped := relatedTermDF(t, fixture.database, fixture.project, text, "")
	if stepped["gnomon"] != 2000 {
		t.Fatalf("df of 'gnomon' after the pass = %d, want the 2000 comments", stepped["gnomon"])
	}
	if _, err := fixture.database.Pool.Exec(ctx,
		`update search_term_totals set snapshot = null where project_key = $1`, fixture.project); err != nil {
		t.Fatalf("clear the snapshot: %v", err)
	}
	testserver.RefreshTermStatsPass(t, fixture.database, fixture.project)
	if rebuilt := relatedTermDF(t, fixture.database, fixture.project, text, ""); !maps.Equal(stepped, rebuilt) {
		t.Fatalf("df after the one pass = %v, want a full rebuild's %v", stepped, rebuilt)
	}
}

func TestARefreshWithNoChangeLeavesTheRowAsItWas(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "STILL")
	fixture.addTermComment(t, "The gnomon casts a shadow.")
	if applied := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); applied.Changes != 1 {
		t.Fatalf("the pass applied %d changes, want the one comment", applied.Changes)
	}
	const written = `select refreshed_at, snapshot::text, snapshot_at
from search_term_totals where project_key = $1`
	var refreshedAt, snapshotAt time.Time
	var snapshot string
	ctx := context.Background()
	if err := fixture.database.Pool.QueryRow(ctx, written, fixture.project).Scan(&refreshedAt, &snapshot, &snapshotAt); err != nil {
		t.Fatalf("read the totals row: %v", err)
	}

	if quiet := testserver.RefreshTermStatsPass(t, fixture.database, fixture.project); quiet.Mode != core.SearchTermModeStepForTest || quiet.Changes != 0 {
		t.Fatalf("the pass ran mode=%s changes=%d, want a step with nothing to apply", quiet.Mode, quiet.Changes)
	}
	var stillRefreshedAt, stillSnapshotAt time.Time
	var stillSnapshot string
	if err := fixture.database.Pool.QueryRow(ctx, written, fixture.project).Scan(&stillRefreshedAt, &stillSnapshot, &stillSnapshotAt); err != nil {
		t.Fatalf("read the totals row again: %v", err)
	}
	if !stillRefreshedAt.Equal(refreshedAt) || !stillSnapshotAt.Equal(snapshotAt) || stillSnapshot != snapshot {
		t.Fatalf("the pass wrote refreshed_at=%s snapshot=%s snapshot_at=%s over %s, %s and %s",
			stillRefreshedAt, stillSnapshot, stillSnapshotAt, refreshedAt, snapshot, snapshotAt)
	}
}

func TestSearchTermItemsAnswerWhatMainsStatementDoes(t *testing.T) {
	t.Parallel()
	fixture := newTermFixture(t, "ITEMS")
	ctx := context.Background()
	if _, err := fixture.database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, '# Atlas' || chr(10) || chr(10) || 'The plateau ranges south.' || chr(10), '[]')
	`, fixture.document); err != nil {
		t.Fatalf("write the second version: %v", err)
	}
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('OTHER-1', 'OTHER', 1, 'Astrolabe survey elsewhere', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := fixture.database.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the second project: %v", err)
		}
	}

	got := termItemVectors(t, fixture.database, core.SearchTermItemsSQLForTest, fixture.project)
	released := termItemVectors(t, fixture.database, searchTermItemsBeforeSnapshotsSQL, fixture.project)
	moved := termItemVectors(t, fixture.database, `select m.search from messages m join issues i on i.key = m.issue_key
		where i.project_key = {project} and exists (select from comments c where c.id = m.id)`, fixture.project)
	if len(moved) != 1 {
		t.Fatalf("the project holds %d messages with a comment of the same id, want the fixture's one", len(moved))
	}
	want := slices.Clone(released)
	for _, vector := range moved {
		at := slices.Index(want, vector)
		if at < 0 {
			t.Fatalf("main's rows %v hold no message arm row %s", released, vector)
		}
		want = slices.Delete(want, at, at+1)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the items statement answered\n%v\nwant main's rows less the moved message's second\n%v", got, want)
	}
	if len(released) != 6 || len(want) != 5 {
		t.Fatalf("main's statement answered %d rows and this build's %d, want 6 and 5: the issue, the document, the comment, the ask and the message, which main reads again as its comment", len(released), len(want))
	}
}

func termItemVectors(t *testing.T, database *store.Store, statement, project string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select coalesce(search::text, '<null>') from (`+strings.ReplaceAll(statement, "{project}", "$1::text")+`) items`, project)
	if err != nil {
		t.Fatalf("read the project's item vectors: %v", err)
	}
	defer rows.Close()
	var vectors []string
	for rows.Next() {
		var vector string
		if err := rows.Scan(&vector); err != nil {
			t.Fatalf("scan a vector: %v", err)
		}
		vectors = append(vectors, vector)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the project's item vectors: %v", err)
	}
	slices.Sort(vectors)
	return vectors
}
