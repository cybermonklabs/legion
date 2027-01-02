package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const copySearchItemWorkers = 16

// copySearchServerWorkers holds the 7 workers that PostgreSQL plans for each of two keyword index builds at six
// times today's rows, and room for those of other sessions.
const copySearchServerWorkers = 24

const copySearchWordsTable = "select to_regclass('public.search_word_projects') is not null"

// copySearchFilesTable says whether the schema is one whose server can search uploaded files. The
// search items worker of an older server deletes a file's row of search_items.
const copySearchFilesTable = "select to_regclass('public.file_text_search_owed') is not null"

// The values of -file-search, and of the copy record's file_search, are those of the server's setting
// DISPATCH_FILE_SEARCH.
const (
	copyFileSearchAll = "all"
	copyFileSearchOff = "off"
)

func copyFileSearch(ctx context.Context, pool *store.Pool, asked string) (string, error) {
	var searched bool
	if err := pool.QueryRow(ctx, copySearchFilesTable).Scan(&searched); err != nil {
		return "", fmt.Errorf("read whether the schema's server can search files: %w", err)
	}
	if !searched {
		return copyFileSearchOff, nil
	}
	return cmp.Or(asked, copyFileSearchAll), nil
}

// copySearchSource is a source of search items as store's searchItemSources writes them.
// TestTheCopyWritesTheSearchItemsTheServersFillWrites holds the two to the same rows.
type copySearchSource struct {
	kind, table, key, keyType string
	shardRows                 int
	names                     string
	name                      func(first, second string) string
	columns, from             string
	files                     bool
}

// label tells apart the two sources of the kind document.
func (s copySearchSource) label() string {
	if s.files {
		return "file"
	}
	return s.kind
}

func copySearchSources(form versions.Form, files bool) []copySearchSource {
	sources := []copySearchSource{
		{
			kind: "issue", table: "issues i", key: "i.key", keyType: "text", shardRows: 5000,
			names: "i.key, i.title", name: store.SearchNameOfIssue,
			columns: `i.key, i.project_key, i.key, i.created_by, i.created_at, 'issue', i.key, n.name,
				search_text(i.key) || ' ' || search_text(i.title) || E'\n' || search_document_text(coalesce(issue_embedding_spec(i.key), '')),
				coalesce(i.search, ''::tsvector)`,
			from: `issues i`,
		},
		{
			kind: "document", table: "artifacts a", key: "a.id", keyType: "uuid", shardRows: 5000,
			names: "a.name, a.slug", name: store.SearchNameOfDocument,
			columns: `a.id::text, a.project_key, a.issue_key, a.created_by, d.created_at, 'artifact', a.ref_key, n.name,
				search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(` + form.TextOf("v") + `, '')),
				coalesce(d.search, ''::tsvector)`,
			from: `artifacts a
				join projects p on p.key = a.project_key
				join document_search d on d.artifact_id = a.id
				join artifact_versions v on v.artifact_id = a.id and v.number = d.number and a.kind = 'doc'`,
		},
		{
			kind: "comment", table: "comments c", key: "c.id", keyType: "uuid", shardRows: 20000,
			columns: `c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author, coalesce(c.edited_at, c.created_at), 'comment', c.id::text, '',
				search_text(c.body), coalesce(c.search, ''::tsvector)`,
			from: `comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`,
		},
		{
			kind: "ask", table: "asks k", key: "k.id", keyType: "uuid", shardRows: 20000,
			columns: `k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author, coalesce(k.edited_at, k.created_at), 'ask', k.id::text, '',
				search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)), coalesce(k.search, ''::tsvector)`,
			from: `asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)`,
		},
		{
			kind: "message", table: "messages m", key: "m.id", keyType: "uuid", shardRows: 20000,
			columns: `m.id::text, i.project_key, m.issue_key, m.author, coalesce(m.edited_at, m.created_at), 'message', m.id::text, '',
				search_text(m.body), coalesce(m.search, ''::tsvector)`,
			from: `messages m join issues i on i.key = m.issue_key`,
		},
	}
	if files {
		sources = append(sources, copySearchSource{
			kind: "document", files: true, key: "a.id", keyType: "uuid", shardRows: 50,
			table: "artifacts a join file_text f on f.artifact_id = a.id and f.state = 'text'",
			names: "a.name, a.slug", name: store.SearchNameOfDocument,
			columns: `a.id::text, a.project_key, a.issue_key, a.created_by, v.created_at, 'artifact', a.ref_key, n.name,
				search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || t.text, search_vector('', t.text)`,
			// A left join, since PostgreSQL would put the function in place of both uses of a joined t.text.
			from: `artifacts a
				join projects p on p.key = a.project_key
				join file_text f on f.artifact_id = a.id and f.state = 'text'
				join artifact_versions v on v.artifact_id = a.id and v.number = f.number and a.kind = 'file'
				left join lateral (select search_document_text(f.text) as text) t on true`,
		})
	}
	return sources
}

type copySearchShard struct {
	source      copySearchSource
	number      int
	after, upto *string
	// ids, where it is set, takes the place of after and upto.
	ids []string
}

func (s copySearchShard) where() (string, []any) {
	if s.ids != nil {
		return fmt.Sprintf("%s = any($1::text[]::%s[])", s.source.key, s.source.keyType), []any{s.ids}
	}
	predicate, args := "true", []any{}
	if s.after != nil {
		args = append(args, *s.after)
		predicate += fmt.Sprintf(" and %s > $%d::%s", s.source.key, len(args), s.source.keyType)
	}
	if s.upto != nil {
		args = append(args, *s.upto)
		predicate += fmt.Sprintf(" and %s <= $%d::%s", s.source.key, len(args), s.source.keyType)
	}
	return predicate, args
}

func (s copySearchShard) write(ctx context.Context, tx pgx.Tx) error {
	where, args := s.where()
	named := ""
	if s.source.name != nil {
		rows, err := tx.Query(ctx, fmt.Sprintf("select %s::text, %s from %s where %s", s.source.key, s.source.names, s.source.table, where), args...)
		if err != nil {
			return err
		}
		var ids, names []string
		var id, first, second string
		if _, err := pgx.ForEachRow(rows, []any{&id, &first, &second}, func() error {
			ids, names = append(ids, id), append(names, s.source.name(first, second))
			return nil
		}); err != nil {
			return err
		}
		args = append(args, ids, names)
		named = fmt.Sprintf(" join unnest($%d::text[], $%d::text[]) n (id, name) on n.id::%s = %s", len(args)-1, len(args), s.source.keyType, s.source.key)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
		select '%s', %s from %s%s where %s on conflict (kind, id) do nothing`, s.source.kind, s.source.columns, s.source.from, named, where), args...)
	return err
}

// writeFiles writes the shard's text files as writeTextFiles does, and answers what it answers.
func (s copySearchShard) writeFiles(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	where, args := s.where()
	rows, err := tx.Query(ctx, fmt.Sprintf("select %[1]s::text from %[2]s where %[3]s order by %[1]s", s.source.key, s.source.table, where), args...)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return writeTextFiles(ctx, tx, ids, func(ctx context.Context, tx pgx.Tx, ids []string) error {
		s.ids = ids
		return s.write(ctx, tx)
	})
}

// writeTextFiles writes the rows of text files together. Where a limit of PostgreSQL refuses them, as
// its text parser refuses a text that passes the parser's stack, it writes each file alone, and answers
// each one refused alone with the error's code. The server's worker writes no row for such a file either.
func writeTextFiles(ctx context.Context, tx pgx.Tx, ids []string, write func(ctx context.Context, tx pgx.Tx, ids []string) error) (map[string]string, error) {
	err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return write(ctx, tx, ids) })
	refusal := store.ReadSQLState(err)
	switch {
	case !refusal.ProgramLimitExceeded():
		return nil, err
	case len(ids) == 1:
		return map[string]string{ids[0]: refusal.PgError().Code}, nil
	}
	leftOut := map[string]string{}
	for _, id := range ids {
		alone, err := writeTextFiles(ctx, tx, []string{id}, write)
		if err != nil {
			return nil, err
		}
		maps.Copy(leftOut, alone)
	}
	return leftOut, nil
}

// copyStepFileLeftOut records a text file that writeTextFiles left out: its table_name is the file's id
// and its record the error's code.
const copyStepFileLeftOut = copyStepSearch + " file left out"

func (p copyProgress) markFilesLeftOut(ctx context.Context, q copyExecer, leftOut map[string]string) error {
	for id, code := range leftOut {
		if err := p.markRaw(ctx, q, copyStepFileLeftOut, id, 0, []byte(strconv.Quote(code))); err != nil {
			return err
		}
	}
	return nil
}

func logFilesLeftOut(logger *log.Logger, leftOut map[string]string) {
	for _, id := range slices.Sorted(maps.Keys(leftOut)) {
		logger.Printf("search_items gets no row of file %s, which PostgreSQL refused with %s", id, leftOut[id])
	}
}

func copyFilesLeftOut(ctx context.Context, pool *store.Pool, copyID string) ([]string, error) {
	rows, err := pool.Query(ctx, `select table_name from public.loadtest_copy_progress where copy_id = $1 and step = $2 order by 1`, copyID, copyStepFileLeftOut)
	if err != nil {
		return nil, fmt.Errorf("read the text files that the copy left out of search_items: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the text files that the copy left out of search_items: %w", err)
	}
	return ids, nil
}

func copySearchIndexSet(opts copyOptions) copyIndexSet {
	tuples, _ := copyIndexSets(opts)
	return copyIndexSet{
		table: "search_items", step: copyStepDropIndex + " search_items", kept: copyScratchSchema + ".search_items_indexes", where: "not x.indisprimary",
		memoryGiB: tuples.memoryGiB, workers: tuples.workers, sessions: tuples.sessions, serverWorkers: copySearchServerWorkers,
	}
}

const copySearchNotesEmptySQL = `do $$ begin
	if to_regclass('public.search_items_unwritten') is not null then truncate public.search_items_unwritten; end if;
end $$`

// writeSearchItems writes the row of every item of the copy, which the server's own worker writes
// one batch at a time under one lock.
func (mp *copyMultiplier) writeSearchItems(ctx context.Context, logger *log.Logger, opts copyOptions) (err error) {
	defer func() {
		if err == nil {
			mp.rec.IndexWorkers, err = mp.progress.indexWorkers(ctx)
		}
	}()
	if done, err := mp.progress.done(ctx, copyStepSearch, "", 0); err != nil || done {
		return err
	}
	if _, err := mp.db.Pool.Exec(ctx, "create schema if not exists "+copyScratchSchema); err != nil {
		return err
	}
	set := copySearchIndexSet(opts)
	if err := mp.dropIndexes(ctx, set); err != nil {
		return err
	}
	if err := mp.pauseSearchWordCounts(ctx); err != nil {
		return err
	}
	form, err := versions.ReadForm(ctx, mp.db.Pool)
	if err != nil {
		return err
	}
	sources := copySearchSources(form, mp.rec.FileSearch == copyFileSearchAll)
	if opts.SearchShardRows > 0 {
		for i := range sources {
			sources[i].shardRows = opts.SearchShardRows
		}
	}
	shards, err := mp.searchShards(ctx, sources)
	if err != nil {
		return fmt.Errorf("cut the search items into shards: %w", err)
	}
	began := time.Now()
	logger.Printf("%s: writing %d shards of search_items with %d workers", copyStepSearch, len(shards), copySearchItemWorkers)
	if err := mp.writeSearchShards(ctx, logger, shards); err != nil {
		return err
	}
	logger.Printf("%s: wrote them in %s", copyStepSearch, time.Since(began).Round(time.Millisecond))
	if err := mp.writeSearchTerms(ctx, logger); err != nil {
		return err
	}
	if err := mp.buildIndexesLeft(ctx, logger, opts.EndBy, set); err != nil {
		return err
	}
	_, err = mp.runStep(ctx, copyStepSearch, "", 0, func(tx pgx.Tx) error {
		if err := mp.checkIndexesBuilt(ctx, tx, set); err != nil {
			return err
		}
		// Each BM25 index is built from the rows that the notes name, and the copy writes none after it.
		if _, err := tx.Exec(ctx, copySearchNotesEmptySQL); err != nil {
			return fmt.Errorf("empty the notes of rows that no index holds on disk: %w", err)
		}
		_, err := tx.Exec(ctx, "drop schema if exists "+copyScratchSchema+" cascade")
		return err
	})
	return err
}

// pauseSearchWordCounts turns off the trigger that counts the words of the rows a statement inserts,
// until writeSearchTerms counts them all. Two shards that insert one word's count at once would
// fail on its key, and every shard would wait for the counts of the words it shares with another.
func (mp *copyMultiplier) pauseSearchWordCounts(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepSearch+" pause word counts", "", 0, func(tx pgx.Tx) error {
		var counted bool
		if err := tx.QueryRow(ctx, copySearchWordsTable).Scan(&counted); err != nil || !counted {
			return err
		}
		_, err := tx.Exec(ctx, "alter table search_items disable trigger search_items_word_counts_insert")
		return err
	})
	return err
}

// copySearchFileOfItem joins the uploaded file f that a row s of search_items is of.
const copySearchFileOfItem = `artifacts f on s.kind = 'document' and f.kind = 'file' and f.id::text = s.id`

// writeSearchTerms writes each project's term statistics as the server's full rebuild leaves them,
// and its word counts, where the database keeps them, as the triggers on search_items would have. The
// rebuild reads no uploaded file, and the triggers count each file that has a row.
// The server rebuilds a project with one serial statement under a time limit that a tenfold project
// passes, and from then on takes only the changes since the snapshot it recorded.
func (mp *copyMultiplier) writeSearchTerms(ctx context.Context, logger *log.Logger) error {
	began := time.Now()
	wrote, err := mp.runStep(ctx, copyStepSearch+" terms", "", 0, func(tx pgx.Tx) error {
		if err := allowScanWorkers(ctx, tx); err != nil {
			return err
		}
		var counted bool
		if err := tx.QueryRow(ctx, copySearchWordsTable).Scan(&counted); err != nil {
			return err
		}
		statements := []string{
			`set local work_mem = '1GB'`,
			`create table ` + copyScratchSchema + `.search_terms as select s.project_key, w.word, count(*)::integer as items, (count(*) filter (where f.id is null))::integer as rebuilt
				from search_items s left join ` + copySearchFileOfItem + ` cross join lateral unnest(tsvector_to_array(s.search)) as w (word) where s.project_key is not null group by 1, 2`,
			`insert into search_term_stats (project_key, lexeme, ndoc) select project_key, word, rebuilt from ` + copyScratchSchema + `.search_terms where rebuilt > 0 order by 1, 2`,
			`insert into search_term_totals (project_key, items, refreshed_at, snapshot, snapshot_at)
				select p.key, coalesce(i.items, 0), now(), pg_current_snapshot(), now() from projects p left join (
					select s.project_key, count(*) as items from search_items s left join ` + copySearchFileOfItem + ` where f.id is null group by 1) i on i.project_key = p.key`,
		}
		if counted {
			statements = append(statements,
				`insert into search_word_counts (project_key, word, items) select project_key, word, items from `+copyScratchSchema+`.search_terms order by 1, 2`,
				`insert into search_word_projects (project_key, items) select s.project_key, count(*)::integer
					from search_items s where s.project_key is not null and length(s.search) > 0 group by 1 order by 1`,
				`alter table search_items enable trigger search_items_word_counts_insert`)
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("write the search terms (%s): %w", firstLine(statement), err)
			}
		}
		return nil
	})
	if wrote {
		logger.Printf("%s: wrote the term statistics of each project in %s", copyStepSearch, time.Since(began).Round(time.Millisecond))
	}
	return err
}

func (mp *copyMultiplier) searchShards(ctx context.Context, sources []copySearchSource) ([]copySearchShard, error) {
	if _, err := mp.runStep(ctx, copyStepSearch+" shards", "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "create table loadtest_copy.search_items_shards (kind text, number integer, after text, upto text)"); err != nil {
			return err
		}
		for _, source := range sources {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into loadtest_copy.search_items_shards
				with bounds as (select (n / $2)::integer as number, id from (select %s::text as id, row_number() over (order by %s) as n from %s) numbered where n %% $2 = 0),
				starts as (select 0 as number, null::text as id union all select number, id from bounds)
				select $1, s.number, s.id, b.id from starts s left join bounds b on b.number = s.number + 1`,
				source.key, source.key, source.table), source.label(), int64(source.shardRows)); err != nil {
				return fmt.Errorf("%s: %w", source.label(), err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var shards []copySearchShard
	for _, source := range sources {
		rows, err := mp.db.Pool.Query(ctx, `select k.number, k.after, k.upto from loadtest_copy.search_items_shards k where k.kind = $3
			and not exists (select from public.loadtest_copy_progress p where p.copy_id = $1 and p.step = $2 and p.table_name = k.kind and p.replica = k.number)
			order by k.number`, mp.progress.copyID, copyStepSearch, source.label())
		if err != nil {
			return nil, err
		}
		shard := copySearchShard{source: source}
		if _, err := pgx.ForEachRow(rows, []any{&shard.number, &shard.after, &shard.upto}, func() error {
			shards = append(shards, shard)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return shards, nil
}

func (mp *copyMultiplier) writeSearchShards(ctx context.Context, logger *log.Logger, shards []copySearchShard) error {
	var stopping sync.Mutex
	return inParallel(ctx, copySearchItemWorkers, shards, func(ctx context.Context, shard copySearchShard) error {
		var leftOut map[string]string
		if _, err := mp.runStep(ctx, copyStepSearch, shard.source.label(), shard.number, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
				return err
			}
			if !shard.source.files {
				return shard.write(ctx, tx)
			}
			var err error
			if leftOut, err = shard.writeFiles(ctx, tx); err != nil {
				return err
			}
			return mp.progress.markFilesLeftOut(ctx, tx, leftOut)
		}); err != nil {
			return fmt.Errorf("write shard %d of the %s rows of search_items: %w", shard.number, shard.source.label(), err)
		}
		logFilesLeftOut(logger, leftOut)
		stopping.Lock()
		defer stopping.Unlock()
		return mp.stopper.step()
	})
}
