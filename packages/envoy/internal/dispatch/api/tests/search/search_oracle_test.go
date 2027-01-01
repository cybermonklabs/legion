//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const mainAt4975SearchQuery = `
with q as (select
         case when $9 = '' then websearch_to_tsquery('english', $1)
              when $10 = '' then websearch_to_tsquery('english', $9)
              else websearch_to_tsquery('english', $9) && websearch_to_tsquery('english', $10)
         end as tsq,
         $4::text as term, $11::text[] as own_keys,
         $12::text as status_filter, $13::text as author_filter, $14::timestamptz as updated_since),
kinds as (select * from (` + apitest.MainAt4975SearchKeywordLegs + `
) arms where /* visibility predicate: every kind */` + apitest.MainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case arms.kind when 'document' then 'artifact' else arms.kind end and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)
),
ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable
),
page as (
  select l.*, f.score, f.own_lead
    from legs l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ` + apitest.MainHeadlineColumns + `
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched.
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, k.answer) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */` + apitest.MainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case r.kind when 'document' then 'block' else r.kind || '_block' end and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true)
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`

var mainAt4975KindNames = [...]string{"issue", "document", "comment", "ask", "message"}

const mainAt4975KindsFilter = "\n) arms where "

func mainAt4975Statement(base string, set uint8) string {
	if set >= 1<<len(mainAt4975KindNames) {
		panic(fmt.Sprintf("mainAt4975Statement: set %d has a bit past the five kinds", set))
	}
	if set == 0 {
		return base
	}
	if count := strings.Count(base, mainAt4975KindsFilter); count != 1 {
		panic(fmt.Sprintf("mainAt4975Statement: the statement holds %q %d times; want once", mainAt4975KindsFilter, count))
	}
	var left []string
	for bit, kind := range mainAt4975KindNames {
		if set&(1<<bit) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return strings.Replace(base, mainAt4975KindsFilter,
		mainAt4975KindsFilter+"not (kind in ("+strings.Join(left, ", ")+")) and ", 1)
}

func mainAt4975Statements(set uint8) *searchkit.SearchStatementsForTest {
	return searchkit.NewSearchStatementsForTest(core.SearchStatementsFieldsForTest{
		Keyword:       mainAt4975Statement(mainAt4975SearchQuery, set),
		MeaningEvery:  mainAt4975Statement(apitest.MainAt4975SearchQueryMeaning, set),
		MeaningScoped: mainAt4975Statement(apitest.MainAt4975SearchQueryMeaningScoped, set),
		MeaningJoined: mainAt4975Statement(apitest.MainAt4975SearchQueryMeaningJoined, set),
	})
}

const searchResultsItems = 1500

var searchResultsKinds = []struct{ kind, word string }{
	{"issue", "wombat"}, {"document", "ibex"}, {"comment", "okapi"}, {"ask", "quokka"}, {"message", "tapir"},
}

var searchResultsBase = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type searchResultsFixture struct {
	database *store.Store
	embedder *apitest.FakeEmbedder
	projects [2]string
	since    time.Time
	oldest   map[string]string
}

const searchResultsItem = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

func searchResultsVectorSQL(dimension, n string) string {
	return apitest.PairVectorSQL("("+dimension+") + 1",
		fmt.Sprintf("%d + (%d * (%s) + (%s)) %% %d", len(searchResultsKinds)+1, len(searchResultsKinds), n, dimension, embed.Dimension-len(searchResultsKinds)),
		"0.9 - 0.0002 * ("+n+")")
}

func searchResultsEmbedder() *apitest.FakeEmbedder {
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	for dimension, kind := range searchResultsKinds {
		vector := make([]float32, embed.Dimension)
		vector[dimension] = 1
		embedder.Vectors[kind.word] = vector
	}
	return embedder
}

func searchResultsFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, searchResultsUsers)
	return storetest.Filled{Key: "R3's corpus (writeSearchResultsCorpus)", Fill: func(_ context.Context, database *store.Store) error {
		writeSearchResultsCorpus(t, database, searchResultsEmbedder())
		return nil
	}}
}

var searchResultsProjects = [2]string{"ANSA", "BETA"}

func newSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	return readSearchResultsFixture(t, storetest.OpenFilled(t, searchResultsFilled(t)))
}

func readSearchResultsFixture(t *testing.T, database *store.Store) searchResultsFixture {
	t.Helper()
	fixture := searchResultsFixture{
		database: database, embedder: searchResultsEmbedder(), projects: searchResultsProjects,
		since: searchResultsBase.Add(searchResultsItems/2*time.Minute + 30*time.Second),
	}
	var issue, document, comment, ask, message string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select key from issues where number = 1),
		       (select id::text from artifacts where slug = 'ibex-notes-1'),
		       (select id::text from comments where body = 'Okapi okapi okapi.'),
		       (select id::text from asks where question = 'Quokka quokka quokka?'),
		       (select id::text from messages where body = 'Tapir tapir tapir.')`).Scan(&issue, &document, &comment, &ask, &message); err != nil {
		t.Fatalf("read each kind's oldest item: %v", err)
	}
	fixture.oldest = map[string]string{"issue": issue, "document": document, "comment": comment, "ask": ask, "message": message}
	return fixture
}

func searchResultsSeedConnection(t testing.TB, ctx context.Context, database *store.Store) *pgx.Conn {
	t.Helper()
	connection, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a corpus seed profiling connection: %v", err)
	}
	if _, err := connection.Exec(ctx, `set track_functions = 'all'`); err != nil {
		_ = connection.Close(ctx)
		t.Fatalf("enable corpus seed function timing: %v", err)
	}
	return connection
}

func logSearchResultsSeedFunctions(t testing.TB, ctx context.Context, primary, messages *pgx.Conn) {
	t.Helper()
	for _, connection := range []*pgx.Conn{primary, messages} {
		if _, err := connection.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush corpus seed function statistics: %v", err)
		}
	}
	rows, err := primary.Query(ctx, `select funcid::regprocedure::text, calls, total_time, self_time
		from pg_stat_user_functions where schemaname = 'public' and calls > 0 order by self_time desc, funcid`)
	if err != nil {
		t.Fatalf("read corpus seed function statistics: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var calls int64
		var total, self float64
		if err := rows.Scan(&name, &calls, &total, &self); err != nil {
			t.Fatalf("scan corpus seed function statistics: %v", err)
		}
		t.Logf("row992 seed function %s calls=%d total_ms=%.3f self_ms=%.3f", name, calls, total, self)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish corpus seed function statistics: %v", err)
	}
}

var searchSeedScope = flag.String("row992.seed-scope", "skip", "original, skip, or mark-fault comment scope work")

func logSearchSeedScope(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if *searchSeedScope == "mark-fault" {
		written, err := database.Pool.Exec(ctx, `select public.comment_list_mark(issue_key, artifact_id, id)
			from public.comments where body = 'Okapi okapi okapi.'`)
		if err != nil || written.RowsAffected() != 1 {
			t.Fatalf("raise exactly one seed comment mark: %v (%v)", written, err)
		}
	}
	var marks, watermarks, triggers int
	var marksHash, watermarksHash string
	if err := database.Pool.QueryRow(ctx, `
		with marks as (
			select (to_jsonb(m) - 'comment_id' - 'artifact_id') || jsonb_build_object(
			       'comment', coalesce(c.body, m.comment_id::text), 'artifact', coalesce(a.slug, m.artifact_id::text)) as entry
			  from public.comment_list_marks m
			  left join public.comments c on c.id = m.comment_id
			  left join public.artifacts a on a.id = m.artifact_id
		), watermarks as (
			select (to_jsonb(w) - 'artifact_id') || jsonb_build_object('artifact', coalesce(a.slug, w.artifact_id::text)) as entry
			  from public.comment_watermarks w left join public.artifacts a on a.id = w.artifact_id
		)
		select (select count(*) from marks), (select count(*) from watermarks),
		       (select count(*) from pg_trigger where tgenabled = 'A' and
		         (tgrelid, tgname) in (('public.artifacts'::regclass, 'artifacts_scope_marks'),
		                              ('public.asks'::regclass, 'asks_scope_marks'),
		                              ('public.comments'::regclass, 'comments_scope_marks'),
		                              ('public.messages'::regclass, 'messages_scope_marks'))),
		       (select md5(jsonb_agg(entry order by entry)::text) from marks),
		       (select md5(jsonb_agg(entry order by entry)::text) from watermarks)
	`).Scan(&marks, &watermarks, &triggers, &marksHash, &watermarksHash); err != nil {
		t.Fatalf("read the seeded comment marks and scope trigger modes: %v", err)
	}
	t.Logf("row992 seed scope %s marks=%d watermarks=%d triggers=%d marks_md5=%s watermarks_md5=%s",
		*searchSeedScope, marks, watermarks, triggers, marksHash, watermarksHash)
}

func writeSearchResultsCorpus(t testing.TB, database *store.Store, embedder *apitest.FakeEmbedder) {
	t.Helper()
	handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: embedder})
	defer stop()
	apitest.CreateTestProject(t, handler, searchResultsProjects[:]...)
	ctx := context.Background()
	primary := searchResultsSeedConnection(t, ctx, database)
	defer primary.Close(ctx)
	messageConnection := searchResultsSeedConnection(t, ctx, database)
	defer messageConnection.Close(ctx)
	items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, searchResultsItems}
	type corpusStep struct {
		what, statement string
		scopeTable      string
		arguments       []any
		rows            int64
	}
	write := func(steps []corpusStep, exec func(corpusStep) (int64, error)) error {
		for _, step := range steps {
			started := time.Now()
			written, err := exec(step)
			if err != nil {
				return fmt.Errorf("write %s: %w", step.what, err)
			}
			if written != step.rows {
				return fmt.Errorf("writing %s wrote %d rows, want %d", step.what, written, step.rows)
			}
			t.Logf("row992 seed phase %s rows=%d elapsed=%s", step.what, written, time.Since(started))
		}
		return nil
	}
	const dependentComment = `reply_to is not null or ask_id is not null or replies_to_block is not null`
	const commentRows = `
		select case when n % 4 <> 3 then item.key || '-' || n end as issue_key, a.id as artifact_id, item.author,
		       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end as body,
		       item.at as created_at, null::uuid as reply_to, null::uuid as ask_id, null::text as replies_to_block` +
		searchResultsItem + `
		left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n`
	writeRows := func(connection *pgx.Conn, step corpusStep) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, connection, func(tx pgx.Tx) error {
			skipScope := step.scopeTable != "" && *searchSeedScope != "original"
			if skipScope {
				// Artifacts precede the comments. For the other inserts, a scope mark
				// reaches only comments that have a reply, ask parent, or quoted block.
				// Check the incoming comments too, using the same rows as the insert.
				query := `select count(*) from public.comments where ` + dependentComment
				var arguments []any
				switch step.scopeTable {
				case "artifacts":
					query = `select count(*) from public.comments`
				case "comments":
					query = `select (` + query + `) + (select count(*) from (` + commentRows + `) incoming where ` + dependentComment + `)`
					arguments = step.arguments
				}
				var dependent int
				if err := tx.QueryRow(ctx, query, arguments...).Scan(&dependent); err != nil {
					return fmt.Errorf("count dependent comments before seeding %s: %w", step.scopeTable, err)
				}
				if dependent != 0 {
					return fmt.Errorf("cannot skip %s scope marks with %d dependent comments", step.scopeTable, dependent)
				}
				t.Logf("row992 seed guard %s dependent=%d", step.scopeTable, dependent)
				if _, err := tx.Exec(ctx, "alter table "+pgx.Identifier{"public", step.scopeTable}.Sanitize()+
					" disable trigger "+pgx.Identifier{step.scopeTable + "_scope_marks"}.Sanitize()); err != nil {
					return err
				}
			}
			var err error
			written, err = tx.Exec(ctx, step.statement, step.arguments...)
			if err != nil || !skipScope {
				return err
			}
			if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "alter table "+pgx.Identifier{"public", step.scopeTable}.Sanitize()+
				" enable always trigger "+pgx.Identifier{step.scopeTable + "_scope_marks"}.Sanitize())
			return err
		})
		return written.RowsAffected(), err
	}
	rows := func(step corpusStep) (int64, error) {
		return writeRows(primary, step)
	}
	messageRows := func(step corpusStep) (int64, error) {
		return writeRows(messageConnection, step)
	}
	issueRows := func(step corpusStep) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, primary, func(tx pgx.Tx) error {
			// The insert trigger recomputes each inserted root without descendants.
			// Compute the same projection for all the roots in this seed transaction.
			if _, err := tx.Exec(ctx, `alter table public.issues disable trigger issues_issue_resolved_insert`); err != nil {
				return err
			}
			var err error
			written, err = tx.Exec(ctx, step.statement, step.arguments...)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select public.issue_resolved_recompute(array(
				select key from public.issues where project_key = any($1::text[])
			), false)`, searchResultsProjects[:]); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `alter table public.issues enable trigger issues_issue_resolved_insert`)
			return err
		})
		return written.RowsAffected(), err
	}
	if err := write([]corpusStep{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
			searchResultsItem, "", items, searchResultsItems},
	}, issueRows); err != nil {
		t.Fatal(err)
	}
	messages := make(chan error, 1)
	go func() {
		messages <- write([]corpusStep{
			{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
				searchResultsItem, "messages", items, searchResultsItems},
		}, messageRows)
	}()
	err := write([]corpusStep{
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
			searchResultsItem, "artifacts", items, searchResultsItems},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from artifacts a where a.slug like 'ibex-notes-%'
		`, "", nil, searchResultsItems},
		{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at, reply_to, ask_id, replies_to_block)` +
			commentRows, "comments", items, searchResultsItems},
		{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
			searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, "asks", items, searchResultsItems},
	}, rows)
	if err := errors.Join(err, <-messages); err != nil {
		t.Fatal(err)
	}
	var scopeTriggers int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_trigger where tgenabled = 'A' and
		(tgrelid, tgname) in (('public.artifacts'::regclass, 'artifacts_scope_marks'),
		                     ('public.asks'::regclass, 'asks_scope_marks'),
		                     ('public.comments'::regclass, 'comments_scope_marks'),
		                     ('public.messages'::regclass, 'messages_scope_marks'))`).Scan(&scopeTriggers); err != nil {
		t.Fatalf("read the corpus scope triggers after commit: %v", err)
	}
	if scopeTriggers != 4 {
		t.Fatalf("after the corpus commits, %d of 4 scope triggers are ENABLE ALWAYS", scopeTriggers)
	}
	logSearchResultsSeedFunctions(t, ctx, primary, messageConnection)
	withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the windows' write: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			t.Fatalf("turn the windows' write's statement_timeout off: %v", err)
		}
		if err := write([]corpusStep{
			{"the per-row copies off", `alter table embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`, "", nil, 0},
			{"the issues' windows", `
			update embeddings e
			   set embedded_hash = e.content_hash, model = $1, embedded_at = now(),
			       embedding = ` + searchResultsVectorSQL("0", "i.number") + `
			  from issues i
			 where e.kind = 'issue' and e.id = i.key
		`, "", []any{embedder.Identity()}, searchResultsItems},
			{"the other kinds' windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'A window of ' || w.id, md5(w.id), md5(w.id), $1,
			       ` + searchResultsVectorSQL("w.dimension", "w.n") + `, now(), array['b1']
			from (
			  select item.kind, item.dimension, item.id, (extract(epoch from item.at - $2::timestamptz) / 60)::int as n
			  from (
			    select 'document_block' as kind, 1 as dimension, a.id::text || '#b1' as id, a.created_at as at
			      from artifacts a where a.slug like 'ibex-notes-%'
			    union all select 'comment_block', 2, 'comment/' || c.id || '#b1', c.created_at from comments c
			    union all select 'ask_part', 3, 'ask/' || k.id || '#b1', k.created_at from asks k
			    union all select 'message_block', 4, 'message/' || m.id || '#b1', m.created_at from messages m
			  ) item
			) w
		`, "", []any{embedder.Identity(), searchResultsBase}, 4 * searchResultsItems},
			{"the per-row copies on", `alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, "", nil, 0},
		}, func(step corpusStep) (int64, error) {
			written, err := tx.Exec(ctx, step.statement, step.arguments...)
			return written.RowsAffected(), err
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the windows' write: %v", err)
		}
	})
	stop()
	apitest.FillMeaningVectors(t, ctx, database)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatalf("count the windows' copies: %v", err)
	}
	if copies != 5*searchResultsItems {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d", copies, 5*searchResultsItems)
	}
	drainSearchResultsCorpus(t, ctx, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
	logSearchSeedScope(t, ctx, database)
}

func drainSearchResultsCorpus(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	// Every item is ready in this private fixture, with no writer sharing its queue.
	// Start with the same batch ceiling as the search worker.
	for {
		var batch store.SearchItemsBatch
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			batch, err = store.DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, database.FileSearch != store.FileSearchOff,
				store.SearchItemsAsk{Rows: store.SearchItemsQueueBatch, Files: 1})
			return err
		}); err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if !batch.More {
			return
		}
	}
}

type searchFilterTotal int

const (
	totalOpen searchFilterTotal = iota
	totalEvery
	totalNone
)

type searchFilter struct {
	name        string
	narrow      func(*searchkit.SearchParametersForTest)
	keepsOldest bool
	total       searchFilterTotal
}

func searchKindFilters(index int) []searchFilter {
	row := func(asked ...int) searchFilter {
		var named searchkit.SearchKindsForTest
		var names []string
		holds := false
		for _, kind := range asked {
			named |= 1 << kind
			names = append(names, searchResultsKinds[kind].kind)
			holds = holds || kind == index
		}
		filter := searchFilter{
			name: "kinds " + strings.Join(names, " and "),
			narrow: func(p *searchkit.SearchParametersForTest) {
				(*searchkit.SearchParametersKindsForTest(p)) = searchkit.SearchNoKindForTest &^ named
			},
			total: totalNone,
		}
		if holds {
			filter.keepsOldest, filter.total = true, totalEvery
		}
		return filter
	}
	next := func(by int) int { return (index + by) % len(searchResultsKinds) }
	var filters []searchFilter
	for kind := range searchResultsKinds {
		filters = append(filters, row(kind))
	}
	return append(filters, row(index, next(1)), row(next(1), next(2)))
}

const searchGenericPlanSetting = `set local plan_cache_mode = force_generic_plan`

func searchWithoutUnkeptWindows(keep []string) string {
	owners := []string{}
	for _, item := range keep {
		switch kind, id, _ := strings.Cut(item, "/"); kind {
		case "document":
			owners = append(owners, "'"+id+"'")
		case "comment":
			owners = append(owners, "'comment/"+id+"'")
		}
	}
	return "delete from embeddings where kind in ('document_block', 'comment_block') and split_part(id, '#', 1) <> all (array[" +
		strings.Join(owners, ", ") + "]::text[])"
}

func searchKeywordCandidates(t *testing.T, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest) apitest.StatementAnswer {
	t.Helper()
	(*searchkit.SearchParametersLimitForTest(&parameters)), (*searchkit.SearchParametersOffsetForTest(&parameters)) = len(searchkit.SearchIndexedKindsForTest)*contracts.SearchKindDepth, 0
	answer := apitest.ReadStatementAnswer(t, ctx, database, searchkit.SearchStatementsKeywordForTest(mainAt4975Statements(uint8((*searchkit.SearchParametersKindsForTest(&parameters))))),
		apitest.MainAt4975Arguments(searchkit.SearchQueryArgumentsForTest(ctx, parameters), false), searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), searchkit.SearchStatementBoundForTest))
	if int64(len(answer.Items)) != answer.Reachable {
		t.Fatalf("main's keyword page of %d rows holds %d items, want all %d it reaches", (*searchkit.SearchParametersLimitForTest(&parameters)), len(answer.Items), answer.Reachable)
	}
	return answer
}

func searchKeptByKeywords(candidates apitest.StatementAnswer) []string {
	fit := map[string]int{
		"document": min(contracts.SearchKindDepth, searchkit.SearchOwnWindowDocumentWindowsForTest),
		"comment":  min(contracts.SearchKindDepth, searchkit.SearchOwnWindowCommentWindowsForTest),
	}
	var kept []string
	taken := map[string]int{}
	for _, item := range candidates.Items {
		if kind, _, _ := strings.Cut(item, "/"); (kind == "document" || kind == "comment") && taken[kind] < fit[kind] {
			taken[kind]++
			kept = append(kept, item)
		}
	}
	return kept
}

type searchReferenceRead struct {
	statement string
	arguments []any
	settings  []string
}

var searchReferenceMask = flag.String("row992.reference-mask", "filtered", "filtered, parity, or parity-fault reference reads")

func readMeaningReferences(t *testing.T, ctx context.Context, database *store.Store, keep []string, reads []searchReferenceRead) []apitest.StatementAnswer {
	t.Helper()
	got := readMeaningReferenceGroup(t, ctx, database, keep, reads, true)
	switch *searchReferenceMask {
	case "filtered":
		return got
	case "parity", "parity-fault":
		if *searchReferenceMask == "parity-fault" {
			if len(keep) == 0 {
				return got
			}
			keep = nil
			t.Log("row992 reference mask fault: original deletes all document and comment windows")
		}
		want := readMeaningReferenceGroup(t, ctx, database, keep, reads, false)
		for index, answer := range want {
			if !reflect.DeepEqual(got[index], answer) {
				t.Fatalf("row992 reference mask mismatch on read %d of %d: filtered total/reachable %d/%d, original %d/%d, first item difference %d",
					index+1, len(reads), got[index].Total, got[index].Reachable, answer.Total, answer.Reachable,
					firstSearchReferenceDifference(got[index].Items, answer.Items))
			}
		}
		t.Logf("row992 reference mask parity checked=%d", len(reads))
		return got
	default:
		t.Fatalf("unexpected reference mask %q", *searchReferenceMask)
		return nil
	}
}

func firstSearchReferenceDifference(a, b []string) int {
	for index := 0; index < min(len(a), len(b)); index++ {
		if a[index] != b[index] {
			return index
		}
	}
	if len(a) != len(b) {
		return min(len(a), len(b))
	}
	return -1
}

func searchKeptEmbeddingOwners(keep []string) []string {
	owners := make([]string, 0, len(keep))
	for _, item := range keep {
		switch kind, id, _ := strings.Cut(item, "/"); kind {
		case "document":
			owners = append(owners, id)
		case "comment":
			owners = append(owners, "comment/"+id)
		}
	}
	return owners
}

func searchReferenceWithWindowMask(t *testing.T, statement string, nextArgument int) string {
	t.Helper()
	rest, ok := strings.CutPrefix(statement, "\nwith ")
	if !ok {
		t.Fatal("reference query no longer starts with its WITH clause")
	}
	return fmt.Sprintf(`with embeddings as not materialized (
		select * from public.embeddings
		where (kind in ('document_block', 'comment_block') and split_part(id, '#', 1) <> all ($%d::text[])) is not true
	), `, nextArgument) + rest
}

func readMeaningReferenceGroup(t *testing.T, ctx context.Context, database *store.Store, keep []string, reads []searchReferenceRead, filtered bool) []apitest.StatementAnswer {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started := time.Now()
	statements := []string{"set local statement_timeout = 0", apitest.SearchWithoutApproximateIndexes}
	label := "filtered"
	var owners []string
	if filtered {
		owners = searchKeptEmbeddingOwners(keep)
	} else {
		label = "delete"
		statements = append(statements, searchWithoutUnkeptWindows(keep))
	}
	for _, statement := range statements {
		if _, err := store.ConnForTest(tx).Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	setup := time.Since(started)
	started = time.Now()
	answers := make([]apitest.StatementAnswer, len(reads))
	for index, read := range reads {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("open the savepoint of reference %d: %v", index, err)
		}
		answer := apitest.StatementAnswer{Rows: []string{}}
		statement, arguments := read.statement, read.arguments
		if filtered {
			statement = searchReferenceWithWindowMask(t, statement, len(arguments)+1)
			arguments = append(arguments, owners)
		}
		apitest.RunSearchStatementIn(t, ctx, savepoint, statement, arguments, read.settings, answer.Read)
		if err := store.RollbackAndRelease(ctx, savepoint); err != nil {
			t.Fatalf("end the savepoint of reference %d: %v", index, err)
		}
		answers[index] = answer
	}
	t.Logf("row992 reference mask %s reads=%d owners=%d setup=%s queries=%s", label, len(reads), len(keep), setup, time.Since(started))
	return answers
}

// TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues compares the answers for the word of one
// kind with main's stored meaning statements, with DISPATCH_SEARCH_KEYWORD_LIST=one, whose wide read of every
// kind reaches the rows of the one list. It sends one meaning statement for every project and one for one
// project, and names no single kind that lacks the word: the other forms take the keyword list the same way.
// Each kind has a test of its own, since the kinds would wait for each other's locks in one database.
func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForIssues(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "issue", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForDocuments(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "document", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForComments(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "comment", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForAsks(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "ask", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForMessages(t *testing.T) {
	t.Parallel()
	searchAnswersMainsRowsOnTheOneKeywordList(t, drainedSearchResultsFixture(t), "message", true)
}

func TestSearchAnswersMainsRowsOrderTotalAndReachableOnTheOneKeywordListForKeywords(t *testing.T) {
	t.Parallel()
	fixture := drainedSearchResultsFixture(t)
	for _, kind := range searchResultsKinds {
		t.Run(kind.kind, func(t *testing.T) {
			t.Parallel()
			searchAnswersMainsRowsOnTheOneKeywordList(t, fixture, kind.kind, false)
		})
	}
}

func drainedSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	database := storetest.Open(t)
	writeSearchResultsCorpus(t, database, searchResultsEmbedder())
	fixture := readSearchResultsFixture(t, database)
	apitest.DrainSearchItems(t, t.Context(), fixture.database)
	return fixture
}

func searchAnswersMainsRowsOnTheOneKeywordList(t *testing.T, fixture searchResultsFixture, only string, meaningStatements bool) {
	t.Helper()
	ctx := context.Background()
	for bit, kind := range searchResultsKinds {
		if kind.kind != mainAt4975KindNames[bit] || kind.kind != searchkit.SearchIndexedKindsForTest[bit] {
			t.Fatalf("kind %d of the fixture is %q, but main's bit %d names %q and this build's %q", bit, kind.kind, bit, mainAt4975KindNames[bit], searchkit.SearchIndexedKindsForTest[bit])
		}
	}
	every, one := "", searchResultsProjects[0]
	type answeredStatement struct {
		name       string
		meaning    bool
		projects   []string
		generic    bool
		selectText func(*searchkit.SearchStatementsForTest) string
	}
	statements := []answeredStatement{
		{"keyword", false, []string{every, one}, false,
			func(s *searchkit.SearchStatementsForTest) string { return searchkit.SearchStatementsKeywordForTest(s) }},
		{"meaningEvery", true, []string{every}, false,
			func(s *searchkit.SearchStatementsForTest) string {
				return searchkit.SearchStatementsMeaningEveryForTest(s)
			}},
		{"meaningJoined", true, []string{one}, true,
			func(s *searchkit.SearchStatementsForTest) string {
				return searchkit.SearchStatementsMeaningJoinedForTest(s)
			}},
	}
	statements = slices.DeleteFunc(statements, func(s answeredStatement) bool { return s.meaning != meaningStatements })
	index := slices.Index(mainAt4975KindNames[:], only)
	kind := searchResultsKinds[index]
	vectors, err := fixture.embedder.Embed(ctx, []string{kind.word}, embed.InputQuery)
	if err != nil {
		t.Fatalf("embed %q: %v", kind.word, err)
	}
	oldest := kind.kind + "/" + fixture.oldest[kind.kind]
	filters := append([]searchFilter{
		{"no filter", nil, true, totalEvery},
		{"status todo", func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersStatusForTest(p)) = "todo" }, true, totalOpen},
		{"author alice", func(p *searchkit.SearchParametersForTest) { (*searchkit.SearchParametersAuthorForTest(p)) = "alice" }, true, totalOpen},
		{"updated since", func(p *searchkit.SearchParametersForTest) {
			(*searchkit.SearchParametersSinceForTest(p)) = &fixture.since
		}, false, totalOpen},
	}, searchKindFilters(index)...)
	filters = slices.DeleteFunc(filters, func(f searchFilter) bool { return f.total == totalNone && !strings.Contains(f.name, " and ") })
	parametersOf := func(project string, filter int) searchkit.SearchParametersForTest {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: kind.word, Project: project, Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer, Lists: oneList})
		if narrow := filters[filter].narrow; narrow != nil {
			narrow(&parameters)
		}
		return parameters
	}
	offsetsOf := func(filter searchFilter) []int {
		if filter.total == totalNone {
			return []int{0}
		}
		return []int{0, 50}
	}
	settingsOf := func(statement int, project string) []string {
		settings := searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), searchkit.SearchStatementBoundForTest)
		if statements[statement].meaning {
			settings = searchkit.SearchScanSettingsForTest((*searchkit.SearchMeaningScanForTest), searchkit.SearchStatementBoundForTest)
		}
		if statements[statement].generic && project != every {
			settings = append(settings, searchGenericPlanSetting)
		}
		return settings
	}
	bindOf := func(statement int) func(searchkit.SearchParametersForTest) []any {
		return func(parameters searchkit.SearchParametersForTest) []any {
			if statements[statement].meaning {
				return searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, vectors[0], fixture.embedder.Identity())
			}
			return searchkit.SearchQueryArgumentsForTest(ctx, parameters)
		}
	}
	type form struct {
		project string
		filter  int
	}
	type referenceKey struct {
		statement int
		form
	}
	candidates := map[form]apitest.StatementAnswer{}
	candidatesOf := func(t *testing.T, at form) apitest.StatementAnswer {
		t.Helper()
		answer, read := candidates[at]
		if !read {
			answer = searchKeywordCandidates(t, ctx, fixture.database, parametersOf(at.project, at.filter))
			candidates[at] = answer
		}
		return answer
	}
	keptOf := func(t *testing.T, at form) []string {
		t.Helper()
		return slices.Sorted(slices.Values(searchKeptByKeywords(candidatesOf(t, at))))
	}
	var cases []referenceKey
	for at, statement := range statements {
		for _, project := range statement.projects {
			for filter := range filters {
				cases = append(cases, referenceKey{at, form{project, filter}})
			}
		}
	}
	meaning := map[referenceKey]apitest.StatementAnswer{}
	reference := func(t *testing.T, key referenceKey) apitest.StatementAnswer {
		t.Helper()
		if !statements[key.statement].meaning {
			return candidatesOf(t, key.form)
		}
		if answer, read := meaning[key]; read {
			return answer
		}
		kept := keptOf(t, key.form)
		var group []referenceKey
		var reads []searchReferenceRead
		for _, other := range cases {
			statement := statements[other.statement]
			if !statement.meaning {
				continue
			}
			if _, read := meaning[other]; read || !slices.Equal(keptOf(t, other.form), kept) {
				continue
			}
			through := parametersOf(other.project, other.filter)
			(*searchkit.SearchParametersLimitForTest(&through)) = 1 << 20
			group = append(group, other)
			reads = append(reads, searchReferenceRead{
				statement: statement.selectText(mainAt4975Statements(uint8((*searchkit.SearchParametersKindsForTest(&through))))),
				arguments: apitest.MainAt4975Arguments(bindOf(other.statement)(through), true),
				settings:  append(settingsOf(other.statement, other.project), "set local statement_timeout = 0"),
			})
		}
		for at, answer := range readMeaningReferences(t, ctx, fixture.database, kept, reads) {
			meaning[group[at]] = answer
		}
		answer, read := meaning[key]
		if !read {
			t.Fatalf("no read of main's meaning statements answered %+v, so its subtests have no reference", key)
		}
		return answer
	}
	for _, key := range cases {
		statement := statements[key.statement]
		scope := "every project"
		if key.project != every {
			scope = key.project
		}
		settings := settingsOf(key.statement, key.project)
		bind := bindOf(key.statement)
		filter := filters[key.filter]
		parameters := parametersOf(key.project, key.filter)
		live := statement.selectText(searchkit.SearchKindsStatementsOfForTest((*searchkit.SearchParametersKindsForTest(&parameters)), oneList))
		// The keyword preparation reads the settled corpus by search form. Page size
		// and offset are arguments of the whole and paged statements that use it.
		var preparedSuffix []any
		var snippetQuery any
		prepare := func(t *testing.T, page searchkit.SearchParametersForTest) []any {
			t.Helper()
			arguments := bind(page)
			if preparedSuffix == nil {
				prepared := testserver.Bm25ReadAnswered(t, ctx, fixture.database, page, arguments)
				preparedSuffix = prepared[len(arguments):]
				snippetQuery = prepared[0]
				return prepared
			}
			arguments[0] = snippetQuery
			return append(arguments, preparedSuffix...)
		}
		var added []string
		var addedRead bool
		for _, offset := range offsetsOf(filter) {
			t.Run(fmt.Sprintf("%s, %s, %s, offset %d", statement.name, scope, filter.name, offset), func(t *testing.T) {
				page := parameters
				(*searchkit.SearchParametersOffsetForTest(&page)) = offset
				arguments := prepare(t, page)
				original := reference(t, key)
				if !addedRead {
					whole := parameters
					(*searchkit.SearchParametersLimitForTest(&whole)) = 1 << 20
					reachable := apitest.ReadStatementAnswer(t, ctx, fixture.database, live,
						prepare(t, whole), settings)
					requireWholeAnswer(t, reachable)
					added = re9AddedIssues(t, ctx, fixture.database, reachable.Items, original.Items, (*searchkit.SearchParametersTextForTest(&parameters)))
					addedRead = true
				}
				want := original.Page(offset, (*searchkit.SearchParametersLimitForTest(&page)))
				if !statement.meaning && *searchkit.SearchParametersKindsForTest(&page) == 0 && testserver.SearchPathOf(t, fixture.database, page) == searchkit.SearchBM25WideForTest {
					want.Reachable = min(want.Total, searchkit.SearchKeywordListRows)
				}
				got := apitest.ReadStatementAnswer(t, ctx, fixture.database, live, arguments, settings)
				testserver.RequirePresentAnswer(t, ctx, fixture.database, page, got, want, added, !statement.meaning)
				switch filter.total {
				case totalEvery:
					matches := int64(searchResultsItems)
					if key.project != every {
						matches /= 2
					}
					if counted := min(matches, searchkit.SearchTotalCapForTest); got.Total != counted {
						t.Fatalf("total = %d, want %d: every one of the %d matches of %q up to the cap of %d",
							got.Total, counted, matches, kind.word, searchkit.SearchTotalCapForTest)
					}
				case totalNone:
					if got.Total != 0 || got.Reachable != 0 || len(got.Items) != 0 {
						t.Fatalf("a search naming no kind that holds %q answered total %d, reachable %d and items %v, want none:\n%s",
							kind.word, got.Total, got.Reachable, got.Items, strings.Join(got.Rows, "\n"))
					}
				}
				if offset == 0 && filter.keepsOldest && !slices.Contains(got.Items, oldest) {
					t.Fatalf("the first page holds no %s, the oldest item and the best match:\n%s", oldest, strings.Join(got.Rows, "\n"))
				}
			})
		}
	}
}
