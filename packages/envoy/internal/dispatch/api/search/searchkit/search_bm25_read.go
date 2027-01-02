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
}

type searchPick func(ctx context.Context, tx pgx.Tx, dropped searchDropped) (searchBM25Read, error)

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

func readBM25By(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (searchBM25Read, error) {
	return pickBM25Candidates(ctx, tx, parameters, deadline, reset)
}

func pickBM25Candidates(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (searchBM25Read, error) {
	boundClock := parameters.boundClock()
	var engine searchEngine
	var read searchBM25Read
	var again searchPick
	err := store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
		if parameters.Engine != nil {
			engine = *parameters.Engine
		} else {
			named, err := ReadSearchEngine(ctx, tx, parameters.Text)
			if err != nil {
				return err
			}
			engine = named
		}
		if first := parameters.keywordListFirstBatch(); first != "" {
			if _, err := tx.Exec(ctx, first); err != nil {
				return err
			}
			reset = searchKeywordListFirstBatchReset + "; " + reset
		}
		var err error
		read, again, err = readBM25As(ctx, tx, parameters, engine, deadline)
		return err
	})
	if err == nil {
		read, err = keepCallerCandidates(ctx, tx, parameters, read, again, deadline)
	}
	if err != nil {
		return read, err
	}
	if broadened, ok := engine.broadened(); ok && again != nil && len(read.ids) == 0 {
		if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
			return searchBM25Read{path: read.path}, err
		}
		var wider searchBM25Read
		var widerAgain searchPick
		err := store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
			var err error
			wider, widerAgain, err = readBM25As(ctx, tx, parameters, broadened, deadline)
			return err
		})
		if err == nil {
			wider, err = keepCallerCandidates(ctx, tx, parameters, wider, widerAgain, deadline)
		}
		if err != nil {
			return searchBM25Read{path: cmp.Or(wider.path, read.path)}, err
		}
		if len(wider.ids) > 0 {
			read = wider
			read.broadened = true
		}
	}
	if _, err := tx.Exec(ctx, reset+"; "+store.StatementTimeoutSetting(deadline.Sub(boundClock.Now()))); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = deadline
	if callerScreens(tx) && parameters.bm25Count() != "" {
		read.matched = nil
	}
	return read, nil
}

func readBM25As(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (read searchBM25Read, again searchPick, err error) {
	matched, err := countAuthorFirst(ctx, tx, parameters, engine, deadline)
	if err != nil {
		return searchBM25Read{}, nil, err
	}
	ranked, statement, names, err := parameters.candidateRead(ctx, tx, engine, matched, deadline)
	if err != nil {
		return searchBM25Read{}, nil, err
	}
	read = searchBM25Read{engine: engine, path: parameters.readPathName(ranked), matched: matched}
	if statement == "" {
		return read, nil, nil
	}
	if parameters.lists == SearchOneKeywordList {
		return readKeywordList(ctx, tx, parameters, read, ranked, statement, names, deadline)
	}
	arguments, path := searchBM25ReadArguments(parameters, engine, names), read.path
	pick := func(ctx context.Context, tx pgx.Tx, statement string, arguments []any) (searchBM25Read, error) {
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			return searchBM25Read{path: path}, err
		}
		answered, err := scanBM25Read(rows, engine)
		if err != nil {
			return searchBM25Read{path: path}, err
		}
		answered.path, answered.matched = path, matched
		return answered, nil
	}
	again = func(ctx context.Context, tx pgx.Tx, dropped searchDropped) (searchBM25Read, error) {
		return pick(ctx, tx, parameters.bm25ReadWithout(ranked, len(arguments)), dropped.after(arguments))
	}
	read, err = pick(ctx, tx, statement, arguments)
	return read, again, err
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
		return p.keywordListRead(path, p.keywordListDepths(), parts, 0)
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

func (p SearchParameters) bm25ReadWithout(path searchBM25Path, without int) string {
	if p.builtin {
		read, _ := searchBuiltinReadSQL(p.projectScope(), p.conditionWindow(), p.Kinds.candidateKinds(), p.missingIndexes, without)
		return read
	}
	read, _ := searchBM25ReadSQL(p.projectScope(), p.conditionWindow(), p.Kinds.candidateKinds(), p.missingIndexes, path, searchBM25ProductionDepths, without)
	return read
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
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written, addIssue)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}
