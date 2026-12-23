package api

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The capped read of a search at a past time answers a search whose exact statement ran past its
// bound (runKeywordSearch), in a transaction of its own under the keyword half's bound, with each
// arm's newest matches first, ranked among themselves and counted as a lower bound.
//
// Once its indexes are valid (asOfCappedIndexesReady) it reads each arm through windows that
// widen (readAsOfWindows): a window is the arm's newest versions at the cut, of the project the
// search names or of every project, or its newest documents, searchAsOfWindowFirst of them at
// first and searchAsOfWindowGrowth times as many at each later step, each step its own statements,
// until the arm holds searchAsOfCappedDepth matches, its window holds every one of its versions, or
// what is left of the bound is the page statement's (searchAsOfPageReserve). A window's matches are
// read through a bitmap of the window's range of the newest-first btree, ANDed with the table's GIN
// index where the words are rare enough (searchAsOfWindowMatchSQL, searchAsOfWindowSettings), so a
// vector is read from TOAST only for a row of the window. The page statement
// (searchAsOfCappedQuery) then reads the matches the windows found, by key.
//
// While one of its indexes is missing or not valid it is one statement that keeps each arm's
// first matches in the order of the GIN indexes the exact statement reads.

// searchAsOfCapped is how the page statement of the capped read reads each arm's matches
// (searchAsOfCappedQuery): newest reads the ones the windows found ($17-$20, searchAsOfWindowed),
// and otherwise each arm's first depth matches in the order of the GIN indexes. oneProject is
// whether the search names one project.
type searchAsOfCapped struct {
	newest, oneProject bool
	depth              int
}

// searchAsOfCappedDepth is how many matches an arm of the capped read keeps; searchAsOfWindowFirst
// and searchAsOfWindowGrowth size its windows (readAsOfWindows); searchAsOfPageReserve is what
// the windows leave of the bound for the page statement; and searchAsOfStepReserve is what a
// window step is taken to cost before one has been timed, and at least after. The depth is 20, not
// the present's contracts.SearchKindDepth of 100: on a keyword table of production's size, cold,
// the page statement's reads of each match's owner, visibility and text grow with the depth, and at
// 100 a middling word by keywords alone in every project took 5.3 s, where at 20 each of the twelve
// searches measured took at most 2.1 s. A step (readAsOfWindow) is up to nine round trips, its
// savepoint, its bound, the description and run of its low read, the two window settings, the
// description and run of its match read and the rollback to its savepoint, and each new cut makes
// its two reads texts the connection has not described: at production's 57 ms round trip to
// Postgres, and the 235 ms a cold Postgres took to describe a search statement on the recipe's
// fixture, about 1 s.
const (
	searchAsOfCappedDepth  = 20
	searchAsOfWindowFirst  = 1000
	searchAsOfWindowGrowth = 4
	searchAsOfPageReserve  = time.Second
	searchAsOfStepReserve  = time.Second
)

// searchAsOfWindowSettings are set before each window's read of its matches. With plain index
// scans and sequential scans off the window is read as a bitmap of the btree's range, ANDed with
// the GIN index's bitmap of the words where they are rare enough, and only the window's rows have
// their vector read from TOAST. On a keyword table of production's size the planner left alone read
// a common word's window of 16,000 versions with no index, testing the words on every version's
// vector: 42,638 TOAST blocks, 18 s cold. work_mem stays the server's: no window's bitmap went
// lossy at 4 MB.
var searchAsOfWindowSettings = []string{`set local enable_indexscan = off`, `set local enable_seqscan = off`}

// runCappedAtACut runs the capped read of parameters' search at a cut in a transaction of its own
// under bound, where the search's exact statement ran past its own (runKeywordSearch): its windows
// (readAsOfWindows) and then its page statement (searchAsOfCappedQuery), to the end of the bound
// (queryWithin), once its indexes are valid (asOfCappedIndexesReady), and the page statement alone
// in the GIN indexes' order before.
func (s *server) runCappedAtACut(ctx context.Context, parameters searchParameters, bound time.Duration) (displaymodel.SearchResponse, error) {
	newest, err := s.asOfCappedIndexesReady(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	capped := searchAsOfCapped{newest: newest, oneProject: parameters.project != "", depth: searchAsOfCappedDepth}
	statement := searchAsOfCappedQuery(*parameters.versions, parameters.ranksFirstAtACut(), parameters.kinds, parameters.wordsAloneAtACut() && !parameters.keywordsOnly, capped)
	var response displaymodel.SearchResponse
	err = s.beginKeywordRead(ctx, parameters, bound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
		arguments := searchQueryArguments(ctx, parameters)
		if newest {
			windowed, err := readAsOfWindows(ctx, tx, parameters, deadline)
			if err != nil {
				return searchEndedAt(err, bound)
			}
			arguments = append(arguments, windowed.arguments(parameters.kinds)...)
		}
		return searchEndedAt(queryWithin(ctx, tx, searchStatementLeft, func(rows pgx.Rows) (err error) {
			response, err = scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, parameters.trees)
			return err
		}, statement, arguments...), bound)
	})
	if err != nil {
		return displaymodel.SearchResponse{}, searchEndedAt(err, bound)
	}
	return response, nil
}

// asOfCappedIndexesReady is whether the capped read's three indexes are each valid, ready and live
// (store.SearchIndexesBuilt), read from the catalog until a read finds them so, which the server
// then holds (asOfCappedIndexesBuilt): nothing drops an index at run time.
func (s *server) asOfCappedIndexesReady(ctx context.Context) (bool, error) {
	if s.asOfCappedIndexesBuilt.Load() {
		return true, nil
	}
	built, err := s.deps.Store.SearchIndexesBuilt(ctx, store.SearchTextVersionsNewestIndex, store.SearchTextVersionsProjectNewestIndex, store.SearchDocumentsNewestIndex)
	if built {
		s.asOfCappedIndexesBuilt.Store(true)
	}
	return built, err
}

// searchAsOfWindowed is the matches the capped read's windows found (readAsOfWindows), which its
// page statement binds after searchQueryArguments' own (searchAsOfWindowed.arguments): each
// version's kind, id and event_seq ($17, $18, $19) and each document's id ($20).
type searchAsOfWindowed struct {
	kinds, ids []string
	seqs       []int32
	documents  []string
}

// arguments is w as the page statement of a search ranking kinds binds it: the versions' keys,
// which its text_matched reads whatever kinds it ranks (searchAsOfCappedMatched), and the
// documents' ids only where it ranks documents, since only then does it hold the document legs
// that read them (searchAsOfKeywordLegs), and pgx refuses a statement bound to an argument it does
// not name.
func (w searchAsOfWindowed) arguments(kinds searchKinds) []any {
	if kinds.candidateKinds()&(1<<searchDocumentKind) != 0 {
		return []any{w.kinds, w.ids, w.seqs}
	}
	return []any{w.kinds, w.ids, w.seqs, w.documents}
}

// readAsOfWindows reads, on tx, the matches of each arm of parameters' search at its cut through
// windows that widen, the arms in turn, one step of each short arm at a time (readAsOfWindow), each
// step's statements under what is left of the bound but the page statement's reserve
// (searchAsOfPageReserve), until each arm holds searchAsOfCappedDepth matches or its window holds
// every one of its versions. A step starts only where what is left of the bound holds the step and
// then that reserve, the step taken to cost the longest step timed so far, and at least
// searchAsOfStepReserve: its round trips and descriptions fall outside the bound its statements run
// under, so a step begun with little more than the reserve left would end near the end of the
// bound, and the page statement's own round trips and description after it would run past the
// transaction's transaction_timeout and its context. The longest step rather than the last, since
// an arm whose window holds no version skips its match read, and its step costs half the next
// arm's. Where the bound ends a step, or leaves too little for one, the read answers the matches
// found so far, which the page statement counts as a lower bound like any other.
func readAsOfWindows(ctx context.Context, tx pgx.Tx, parameters searchParameters, deadline time.Time) (searchAsOfWindowed, error) {
	type arm struct {
		kind string
		n    int
		done bool
		ids  []string
		seqs []int32
	}
	var arms []*arm
	for _, kind := range [...]int{searchIssueKind, searchCommentKind, searchAskKind, searchMessageKind, searchDocumentKind} {
		if parameters.kinds&(1<<kind) == 0 {
			arms = append(arms, &arm{kind: searchIndexedKinds[kind], n: searchAsOfWindowFirst})
		}
	}
	read := func() searchAsOfWindowed {
		var windowed searchAsOfWindowed
		for _, a := range arms {
			if a.kind == searchIndexedKinds[searchDocumentKind] {
				windowed.documents = a.ids
				continue
			}
			for range a.ids {
				windowed.kinds = append(windowed.kinds, a.kind)
			}
			windowed.ids, windowed.seqs = append(windowed.ids, a.ids...), append(windowed.seqs, a.seqs...)
		}
		return windowed
	}
	step := searchAsOfStepReserve
	for short := true; short; {
		short = false
		for _, a := range arms {
			if a.done {
				continue
			}
			left := time.Until(deadline) - searchAsOfPageReserve
			if left-step < time.Millisecond {
				return read(), nil
			}
			began := time.Now()
			ids, seqs, whole, err := readAsOfWindow(ctx, tx, parameters, a.kind, a.n, left)
			step = max(step, time.Since(began))
			if searchStatementEnded(err) && ctx.Err() == nil {
				return read(), nil
			}
			if err != nil {
				return searchAsOfWindowed{}, err
			}
			a.ids, a.seqs = ids, seqs
			a.done = whole || len(ids) >= searchAsOfCappedDepth
			a.n *= searchAsOfWindowGrowth
			short = short || !a.done
		}
	}
	return read(), nil
}

// readAsOfWindow is one step of readAsOfWindows for the arm of kind: in a savepoint of tx, under
// left, the time its window's oldest version started (or its oldest document was made), the n-th
// newest at the cut (searchAsOfWindowLowSQL), then the window's first searchAsOfCappedDepth
// matches under searchAsOfWindowSettings (searchAsOfWindowMatchSQL). whole is whether the window
// holds every version of the arm. The step only reads, so it always rolls back to its savepoint,
// which gives every setting it made back the value the transaction held before it, the page
// statement's plan included, whether the step answered, failed or ran out of its bound.
func readAsOfWindow(ctx context.Context, tx pgx.Tx, parameters searchParameters, kind string, n int, left time.Duration) (ids []string, seqs []int32, whole bool, err error) {
	step, err := tx.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer func() {
		if rollbackErr := step.Rollback(ctx); err == nil && rollbackErr != nil {
			ids, seqs, whole, err = nil, nil, false, rollbackErr
		}
	}()
	if _, err = step.Exec(ctx, store.StatementTimeoutSetting(left)); err != nil {
		return nil, nil, false, err
	}
	versions, oneProject := *parameters.versions, parameters.project != ""
	low := []any{n}
	if oneProject && kind != searchIndexedKinds[searchDocumentKind] {
		low = append(low, parameters.project)
	}
	var oldest *time.Time
	var count int64
	if err = step.QueryRow(ctx, searchAsOfWindowLowSQL(versions, kind, oneProject), low...).Scan(&oldest, &count); err != nil {
		return nil, nil, false, err
	}
	whole = count < int64(n)
	if oldest != nil {
		for _, setting := range searchAsOfWindowSettings {
			if _, err = step.Exec(ctx, setting); err != nil {
				return nil, nil, false, err
			}
		}
		match := []any{parameters.text, access.VisibilityArgument(parameters.viewer), *oldest}
		if oneProject {
			match = append(match, parameters.project)
		}
		var rows pgx.Rows
		if rows, err = step.Query(ctx, searchAsOfWindowMatchSQL(versions, kind, oneProject), match...); err != nil {
			return nil, nil, false, err
		}
		for rows.Next() {
			var id string
			var seq int32
			if err = rows.Scan(&id, &seq); err != nil {
				rows.Close()
				return nil, nil, false, err
			}
			ids, seqs = append(ids, id), append(seqs, seq)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, nil, false, err
		}
	}
	return ids, seqs, whole, nil
}

// searchAsOfWindowLowSQL is the read of the time the n-th ($1) newest version of kind that started
// at or before versions' cut started, of the project $2 names where oneProject, with how many
// versions it counted, by a backward read of store.SearchTextVersionsProjectNewestIndex or of
// store.SearchTextVersionsNewestIndex; for documents, the time the n-th newest made at or before
// the cut was made, through store.SearchDocumentsNewestIndex, whatever the project, which the
// matches' read tests.
func searchAsOfWindowLowSQL(versions store.TextVersions, kind string, oneProject bool) string {
	cut := searchAsOfLiteral(versions)
	if kind == searchIndexedKinds[searchDocumentKind] {
		return `select min(w.created_at), count(*) from (select d.created_at from ` + documentSearchCurrent(false) + ` d
  where d.created_at <= ` + cut + ` order by d.created_at desc limit $1) w`
	}
	project := ""
	if oneProject {
		project = " and n.project_key = $2"
	}
	return `select min(w.started_at), count(*) from (select n.started_at from public.search_text_versions n
  where n.kind = ` + store.QuoteLiteral(kind) + ` and n.started_at <= ` + cut + project + ` order by n.started_at desc limit $1) w`
}

// searchAsOfWindowMatchSQL is the read of the first searchAsOfCappedDepth matches of kind's window
// that the reader ($2, the viewer) may see, from the time $3 gives to versions' cut, of the project
// $4 names where oneProject: each version's id and event_seq, or each document's id and 0. The
// query's words ($1, read as searchQOpener reads them, searchWebsearchText, since the page
// statement keeps each match it is given without testing the words again) are matched through
// the GIN index on the stored vector where the planner ANDs it with the window's range of the
// btree, and only a version that holds at the cut and whose whole vector the query matches is
// kept (store.TextVersions.Of). A query
// whose querytree is T has no word the index can answer, and its select tests the whole vector of
// each version of the window instead, gated as searchAsOfVersions gates it. The project test, the
// reader's projects or none, comes before the test of the whole vector. A document's matches are
// documentSearchMatching's, which test a version only where the query's words do not decide them.
func searchAsOfWindowMatchSQL(versions store.TextVersions, kind string, oneProject bool) string {
	cut, depth := searchAsOfLiteral(versions), strconv.Itoa(searchAsOfCappedDepth)
	q := `(select websearch_to_tsquery('english', ` + searchWebsearchText + `) as tsq) q`
	if kind == searchIndexedKinds[searchDocumentKind] {
		project := ""
		if oneProject {
			project = " and p.key = $4"
		}
		return `select d.artifact_id::text, 0 from ` + documentSearchMatching(`websearch_to_tsquery('english', `+searchWebsearchText+`)`) + ` d
  join artifacts a on a.id = d.artifact_id
  join projects p on p.key = a.project_key
 where d.created_at >= $3 and d.created_at <= ` + cut + `
   and a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)` + project + `
   and ` + searchPlanNeutral(access.ProjectClause("p.key", "$2::jsonb")) + `
 limit ` + depth
	}
	project := ""
	if oneProject {
		project = " and n.project_key = $4"
	}
	window := `n.kind = ` + store.QuoteLiteral(kind) + ` and n.started_at >= $3 and n.started_at <= ` + cut + project +
		` and (n.project_key = '' or ` + searchPlanNeutral(access.ProjectClause("n.project_key", "$2::jsonb")) + `)`
	selects := make([]string, 0, 2)
	for _, gate := range []string{`querytree(q.tsq) <> 'T' and n.search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery`, `querytree(q.tsq) = 'T'`} {
		selects = append(selects, `(select v.id, v.event_seq
  from `+versions.Of(`(select n.* from public.search_text_versions n, `+q+`
    where `+gate+` and `+window+`)`)+` v, `+q+`
 where v.search @@ q.tsq
 limit `+depth+`)`)
	}
	return strings.Join(selects, "\nunion all\n")
}

// searchAsOfCappedQuery is searchAsOfKeywordQuery's capped form, the capped read's page statement
// (runCappedAtACut): the same parameters, arms, filters and page, over each arm's matches capped
// reads in place of every match (searchAsOfCappedMatched, searchAsOfCappedDocumentLegs), ranked
// among themselves. Its total is the visible rows among them, always marked as a lower bound
// (capped), since the read leaves out every match past its windows and its depth.
func searchAsOfCappedQuery(versions store.TextVersions, ranksFirst bool, kinds searchKinds, inline bool, capped searchAsOfCapped) string {
	return searchQOpener(9, inline) + searchAsOfVersionsAround(versions, ranksFirst, searchSeenParam, searchAsOfCappedMatched(versions, ranksFirst, kinds, capped)) +
		searchQueryBodyReading(searchAsOfKeywordLegs(searchAsOfCappedDocumentLegs(searchAsOfLiteral(versions), capped), ranksFirst, kinds.candidateKinds()),
			searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown, searchSeenParam, true)
}

// searchAsOfCappedMatched is text_matched in the capped read's page statement
// (searchAsOfCappedQuery). Where capped.newest it is the versions the windows found, read by their
// keys ($17-$19, searchAsOfWindowed) through store.TextVersions.Of, which tests again that each
// holds at the cut, each ranked on its whole vector. Otherwise, for each of the issue, comment, ask
// and message kinds the search ranks, it is the first capped.depth versions at the cut that the
// table's GIN index, search_text_versions_search, yields whose project the reader may read, or of
// none, and whose whole vector the query matches, in the two selects searchAsOfVersions has, each
// gated by the query's querytree as a one-time filter, so the index answers the words alone where
// the querytree is not T: in one condition beside that test, as an or, no index could answer it.
func searchAsOfCappedMatched(versions store.TextVersions, ranksFirst bool, kinds searchKinds, capped searchAsOfCapped) string {
	columns := searchAsOfMatchedColumns(ranksFirst)
	if capped.newest {
		return "text_matched as materialized (\n  select " + columns + searchKeywordRank("v.search") + " as r\n" +
			"    from " + versions.Of(`(select n.* from public.search_text_versions n
            join unnest($17::text[], $18::text[], $19::int[]) as k(kind, id, event_seq)
              on n.kind = k.kind and n.id = k.id and n.event_seq = k.event_seq)`) + " v, q\n),\n"
	}
	var arms []string
	for _, kind := range [...]int{searchIssueKind, searchCommentKind, searchAskKind, searchMessageKind} {
		if kinds&(1<<kind) != 0 {
			continue
		}
		of := " and v.kind = " + store.QuoteLiteral(searchIndexedKinds[kind]) + " and (v.project_key = '' or " + searchReadable("v.project_key") + ")"
		if capped.oneProject {
			of += " and v.project_key = $2"
		}
		for _, gate := range []string{searchAsOfQueryTree + " <> 'T' and v.match_search @@ " + searchAsOfQueryWords, searchAsOfQueryTree + " = 'T'"} {
			arms = append(arms, "  (select "+columns+searchKeywordRank("v.search")+" as r\n"+
				"     from "+versions.SQL()+" v, q\n"+
				"    where "+gate+of+" and v.search @@ q.tsq\n"+
				"    limit "+strconv.Itoa(capped.depth)+")")
		}
	}
	if len(arms) == 0 {
		project := ""
		if ranksFirst {
			project = "null::text as project_key, "
		}
		arms = append(arms, "  select null::text as kind, null::text as id, "+project+"null::real as r where false")
	}
	return "text_matched as materialized (\n" + strings.Join(arms, "\n  union all\n") + "\n),\n"
}

// searchAsOfCappedDocumentLegs is searchAsOfDocumentLegs in the capped read's page statement
// (searchAsOfCappedQuery), at the cut, a timestamptz literal: each of its two arms keeps the first
// capped.depth documents that match and pass its project and access tests, and reads their issue
// at the cut after that, for those alone. The arm of the documents whose newest version is at or
// before the cut reads, where capped.newest, the documents the windows found ($20,
// searchAsOfWindowed), and otherwise the first matches the chunk GIN or document_search_vector yields. The arm of
// those whose newest version came after the cut reads the capped.depth of them whose newest
// version came soonest after it, each one's version at the cut read as searchAsOfDocumentLegs
// reads it, or, while the capped read's indexes are not valid, the first capped.depth its scan
// finds.
func searchAsOfCappedDocumentLegs(cut string, capped searchAsOfCapped) string {
	depth := strconv.Itoa(capped.depth)
	kept := func(from, test, order string) string {
		return `  select 'document' as kind, 'keyword', d.issue_key, case when d.issue_key is null then d.id else null::uuid end, d.id, d.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, d.project_key, d.slug, d.name,
         coalesce(i.updated_at, d.created_at),
         false, d.r
    from (select a.id, a.issue_key, a.slug, a.name, a.created_by, p.key as project_key, v.created_at, ` + searchKeywordRank("v.search") + ` as r
            from ` + from + `
            join projects p on p.key = a.project_key, q
           where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
             and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + test + `
           ` + order + `limit ` + depth + `) d
    left join issues i on i.key = d.issue_key, q
   where true` + searchRowFilters("i.status", "d.created_by", "d.created_at", searchSince)
	}
	atCut, atCutTest := `(select s.artifact_id, s.created_at, s.search from `+documentSearchCurrent(true)+` s
                   where s.artifact_id = any($20::uuid[])) v`, ""
	after, afterOrder := `(select s.artifact_id, s.created_at from `+documentSearchCurrent(false)+` s
                   where s.created_at > `+cut+` order by s.created_at limit `+depth+`) s`, "order by s.created_at "
	if !capped.newest {
		atCut, atCutTest = documentSearchMatching("(select q.tsq from q)")+" v", " and v.created_at <= "+cut
		after, afterOrder = `(select s.artifact_id, s.created_at from `+documentSearchCurrent(false)+` s
                   where s.created_at > `+cut+` limit `+depth+`) s`, ""
	}
	return kept(atCut+`
            join artifacts a on a.id = v.artifact_id`, atCutTest, "") + `
  union all
` + kept(after+`
            join artifacts a on a.id = s.artifact_id
            cross join lateral (select n.number, n.created_at, `+versions.SearchOf("n")+` as search from artifact_versions n
                                 where n.artifact_id = a.id and `+versions.IsWhole("n")+`
                                 order by n.number desc limit 1) v`, "", afterOrder)
}
