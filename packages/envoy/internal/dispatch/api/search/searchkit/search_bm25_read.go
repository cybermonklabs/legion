package searchkit

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	deadline          time.Time
	matched           *int64
	broadened         bool
	path              string
	namedMeeting      []string
}

func searchBM25CountArguments(parameters SearchParameters, engine searchEngine) []any {
	return append(searchBM25FilterArguments(parameters, engine), refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
}

func searchBM25FilterArguments(parameters SearchParameters, engine searchEngine) []any {
	arguments := []any{engine.ranked, parameters.projectArgument(), engine.conditions, parameters.Status, parameters.Author, parameters.Since}
	if parameters.Until != nil {
		arguments = append(arguments, parameters.Until)
	}
	return arguments
}

func searchBM25ReadArguments(parameters SearchParameters, engine searchEngine, names bool) []any {
	credential := refs.VisibilityArg(parameters.Who)
	if encoded, ok := credential.(json.RawMessage); ok {
		credential = string(encoded)
	}
	arguments := append(append([]any{pgx.QueryExecModeExec}, searchBM25FilterArguments(parameters, engine)...),
		credential, string(access.VisibilityArgument(parameters.Viewer)))
	if names {
		name, documentName := engine.nameWords(parameters.Text)
		arguments = append(arguments, name)
		if !parameters.builtin {
			arguments = append(arguments, documentName)
		}
	}
	return arguments
}

func readBM25(ctx context.Context, tx pgx.Tx, parameters SearchParameters, bound time.Duration) (searchBM25Read, error) {
	return readBM25By(ctx, tx, parameters, parameters.boundClock().Now().Add(bound), searchBM25ReadPlanReset)
}

func readBM25By(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (read searchBM25Read, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
		read, err = pickBM25Candidates(ctx, tx, parameters, deadline, reset)
		return err
	})
	return read, err
}

func pickBM25Candidates(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (searchBM25Read, error) {
	boundClock := parameters.boundClock()
	var engine searchEngine
	if parameters.Engine != nil {
		engine = *parameters.Engine
	} else {
		read, err := ReadSearchEngine(ctx, tx, parameters.Text)
		if err != nil {
			return searchBM25Read{}, err
		}
		engine = read
	}
	if first := parameters.keywordListFirstBatch(); first != "" {
		if _, err := tx.Exec(ctx, first); err != nil {
			return searchBM25Read{}, err
		}
		reset = searchKeywordListFirstBatchReset + "; " + reset
	}
	read, ran, err := readBM25As(ctx, tx, parameters, engine, deadline)
	if err != nil {
		return read, err
	}
	if broadened, ok := engine.broadened(); ok && ran && len(read.ids) == 0 {
		if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
			return searchBM25Read{path: read.path}, err
		}
		wider, _, err := readBM25As(ctx, tx, parameters, broadened, deadline)
		if err != nil {
			return searchBM25Read{path: cmp.Or(wider.path, read.path)}, err
		}
		if len(wider.ids) > 0 {
			read = wider
			read.broadened = true
		}
	}
	batch := &pgx.Batch{}
	if len(parameters.ownKeys) > 0 {
		text := parameters.Text
		if read.broadened {
			text = searchBroadenedSnippetQuery(read.engine.ranked)
		}
		batch.Queue(searchNamedMeetingSQL, text, parameters.ownKeys, access.VisibilityArgument(parameters.Viewer)).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.namedMeeting)
		})
	}
	store.QueueExec(batch, "reset the read's settings", reset+"; "+store.StatementTimeoutSetting(deadline.Sub(boundClock.Now())))
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = deadline
	return read, nil
}

var searchNamedMeetingSQL = `select coalesce(array_agg(s.id order by s.id), '{}'::text[])
  from public.search_items s
 where s.kind = 'issue' and s.id = any($2::text[])
   and s.search @@ websearch_to_tsquery('english', ` + searchWebsearchText + `)
   and ` + searchPlanNeutral(access.ProjectClause("s.project_key", "$3"))

func readBM25As(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (read searchBM25Read, ran bool, err error) {
	matched, err := countAuthorFirst(ctx, tx, parameters, engine, deadline)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	ranked, statement, names, err := parameters.candidateRead(ctx, tx, engine, matched, deadline)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	read = searchBM25Read{engine: engine, path: parameters.readPathName(ranked), matched: matched}
	if statement == "" {
		return read, false, nil
	}
	if parameters.lists == SearchOneKeywordList {
		read, err = readKeywordList(ctx, tx, parameters, read, ranked, statement, names, deadline)
		return read, true, err
	}
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered, err := scanBM25Read(rows, engine)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered.path, answered.matched = read.path, matched
	return answered, true, nil
}

func (p SearchParameters) candidateRead(ctx context.Context, tx pgx.Tx, engine searchEngine, matched *int64, deadline time.Time) (path searchBM25Path, read string, names bool, err error) {
	if p.builtin {
		read, names = p.builtinRead()
		return 0, read, names, nil
	}
	path, err = searchBM25PathFor(ctx, tx, p, engine, matched, deadline)
	if err != nil {
		return 0, "", false, err
	}
	read, names = p.bm25Read(path, engine.parts())
	return path, read, names, nil
}

func (p SearchParameters) bm25Read(path searchBM25Path, parts SearchQueryParts) (read string, names bool) {
	if p.lists == SearchOneKeywordList && (parts != SearchWordsAlone || p.listDepths != nil || p.liveMean) {
		return p.keywordListRead(path, p.keywordListDepths(), parts)
	}
	statements := p.statements()
	read = statements.bm25Read[path]
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		read = statements.bm25ReadSeveralUntil[path]
	case several:
		read = statements.bm25ReadSeveral[path]
	case until:
		read = statements.bm25ReadUntil[path]
	}
	return read, statements.bm25ReadNames[path]
}

func searchBM25PathFor(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, matched *int64, deadline time.Time) (searchBM25Path, error) {
	switch {
	case parameters.readsAuthorItems(matched):
		return searchBM25Author, nil
	case parameters.missingIndexes.Has(searchBM25Index) || parameters.filtered() || engine.conditions != "":
		return searchBM25Narrow, nil
	case parameters.everyProjectOfARestrictedMember():
		return searchBM25Narrow, nil
	case !parameters.namesProjects():
		return searchBM25Wide, nil
	}
	projects := parameters.readableProjects()
	if len(projects) == 0 {
		return searchBM25Narrow, nil
	}
	if parameters.lists != SearchKindLists {
		return parameters.keywordListPath(ctx, tx, projects, deadline)
	}
	var share float64
	held := tx.QueryRow(ctx, searchBM25ProjectShares, projects)
	if err := parameters.scanThenSetBound(ctx, tx, held, deadline, "read the share of search_items the search's projects hold", &share); err != nil {
		return 0, err
	}
	if share >= searchBM25WideShare {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func (p SearchParameters) scanThenSetBound(ctx context.Context, tx pgx.Tx, row pgx.Row, deadline time.Time, what string, into ...any) error {
	if err := row.Scan(into...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return setSearchRemainingBound(ctx, tx, p, deadline, 0)
}

func scanBM25Read(rows pgx.Rows, engine searchEngine) (searchBM25Read, error) {
	defer rows.Close()
	read := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			return searchBM25Read{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

var searchBM25PlanSettings = []struct{ name, value string }{
	{"enable_seqscan", "off"},
	{"enable_bitmapscan", "off"},
	{"enable_sort", "off"},
	{"default_text_search_config", "'pg_catalog.english'"},
	{"plan_cache_mode", "force_custom_plan"},
}

var searchBM25ReadPlanSettings, searchBM25ReadPlanReset = func() (string, string) {
	set, reset := make([]string, 0, len(searchBM25PlanSettings)), make([]string, 0, len(searchBM25PlanSettings))
	for _, setting := range searchBM25PlanSettings {
		set = append(set, "set local "+setting.name+" = "+setting.value)
		reset = append(reset, "set local "+setting.name+" to default")
	}
	return strings.Join(set, "; "), strings.Join(reset, "; ")
}()

func searchBM25StatementArguments(arguments []any, read searchBM25Read, addedIssues bool) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.ranked)
	}
	addIssue := addedIssues && !read.broadened && read.engine.conditions == ""
	named := read.namedMeeting
	if named == nil {
		named = []string{}
	}
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written, addIssue, named)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}
