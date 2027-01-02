package searchkit

import (
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchStatements struct {
	once                sync.Once
	keyword             string
	keywordSeveral      string
	keywordUntil        string
	keywordSeveralUntil string
	searchMeaningForms
	bm25Read              [searchBM25Paths]string
	bm25ReadSeveral       [searchBM25Paths]string
	bm25ReadUntil         [searchBM25Paths]string
	bm25ReadSeveralUntil  [searchBM25Paths]string
	bm25ReadNames         [searchBM25Paths]bool
	keywordListCounted    [searchSeveralProjects + 1]string
	builtinRead           [searchSeveralProjects + 1][searchUntil + 1]string
	builtinReadNames      bool
	bm25Count             string
	bm25CountSeveral      string
	bm25CountUntil        string
	bm25CountSeveralUntil string
	bm25CountKeys         [searchSeveralProjects + 1][searchUntil + 1]string
	bound                 *searchMeaningForms
	exactNumber           *searchStatements
}

type searchMeaningForms struct {
	meaningEvery              string
	meaningScoped             string
	meaningJoined             string
	meaningSeveral            string
	meaningSeveralJoined      string
	meaningJoinedUntil        string
	meaningSeveralJoinedUntil string
}

type searchMeaningPage func(form searchMeaningForm, meaningKinds SearchKinds, p searchBM25Params) string

type searchMeaningForm struct {
	text     *string
	projects searchProjectScope
	window   searchWindow
	scope    meaningProjectScope
}

func (f *searchMeaningForms) forms() [7]searchMeaningForm {
	return [...]searchMeaningForm{
		{&f.meaningEvery, searchOneProject, searchSince, meaningEveryProject},
		{&f.meaningScoped, searchOneProject, searchSince, meaningOneProject},
		{&f.meaningJoined, searchOneProject, searchSince, meaningOneProjectJoined},
		{&f.meaningSeveral, searchSeveralProjects, searchSince, meaningSeveralProjects},
		{&f.meaningSeveralJoined, searchSeveralProjects, searchSince, meaningSeveralProjectsJoined},
		{&f.meaningJoinedUntil, searchOneProject, searchUntil, meaningOneProjectJoined},
		{&f.meaningSeveralJoinedUntil, searchSeveralProjects, searchUntil, meaningSeveralProjectsJoined},
	}
}

var searchStatementsByKinds [SearchOneKeywordList + 1][int(SearchNoKind) + 1]searchStatements

func (k SearchKinds) statements(lists SearchKeywordLists) *searchStatements {
	pair := &searchStatementsByKinds[lists][k]
	pair.once.Do(func() { pair.build(searchStatementsAroundKey{kinds: k, lists: lists}) })
	return pair
}

var searchStatementsAround sync.Map

type searchStatementsAroundKey struct {
	kinds   SearchKinds
	missing store.SearchIndexSet
	builtin bool
	rerank  bool
	lists   SearchKeywordLists
}

func (p SearchParameters) statements() *searchStatements {
	lists := p.lists
	if lists == SearchKindListsByOwnRows {
		lists = SearchKindLists
	}
	if p.missingIndexes == 0 && !p.builtin && !p.rerank {
		return p.Kinds.statements(lists)
	}
	key := searchStatementsAroundKey{kinds: p.Kinds, missing: p.missingIndexes, builtin: p.builtin, rerank: p.rerank, lists: lists}
	if built, ok := searchStatementsAround.Load(key); ok {
		return built.(*searchStatements)
	}
	built := &searchStatements{}
	built.build(key)
	kept, _ := searchStatementsAround.LoadOrStore(key, built)
	return kept.(*searchStatements)
}

func (pair *searchStatements) build(key searchStatementsAroundKey) {
	k, missing, builtin, rerank, lists := key.kinds, key.missing, key.builtin, key.rerank, key.lists
	exclude := k.exclusion()
	k = k.candidateKinds()
	pages := searchPagesFused
	if rerank {
		pages = searchPagesReranked
	}
	pair.buildPages(k, exclude, missing, lists, pages)
	keyed := &searchStatements{}
	keyed.buildPages(k, exclude, missing, lists, searchPagesKeyed)
	noteSearchKeyedSteps(pair, keyed, missing)
	if k == 0 && !rerank {
		pair.exactNumber = &searchStatements{}
		pair.exactNumber.buildPages(k, exclude, missing, lists, searchPagesExactNumber)
		noteSearchKeyedSteps(pair.exactNumber, keyed, missing)
	}
	if builtin {
		for projects := range pair.builtinRead {
			for window := range pair.builtinRead[projects] {
				pair.builtinRead[projects][window], pair.builtinReadNames = searchBuiltinReadSQL(searchProjectScope(projects), searchWindow(window), k, missing, 0)
			}
		}
	} else {
		read := func(projects searchProjectScope, window searchWindow, path searchBM25Path) (string, bool) {
			if lists == SearchOneKeywordList {
				return searchKeywordListReadSQL(projects, window, k, missing, path, searchKeywordListProductionDepths, SearchWordsAlone, false, 0)
			}
			return searchBM25ReadSQL(projects, window, k, missing, path, searchBM25ProductionDepths, 0)
		}
		for path := range searchBM25Paths {
			pair.bm25Read[path], pair.bm25ReadNames[path] = read(searchOneProject, searchSince, path)
			pair.bm25ReadSeveral[path], _ = read(searchSeveralProjects, searchSince, path)
			pair.bm25ReadUntil[path], _ = read(searchOneProject, searchUntil, path)
			pair.bm25ReadSeveralUntil[path], _ = read(searchSeveralProjects, searchUntil, path)
		}
		if lists == SearchOneKeywordList && searchKeywordListCounts(k, missing, searchBM25Wide) {
			for projects := range pair.keywordListCounted {
				pair.keywordListCounted[projects], _ = searchKeywordListReadSQL(searchProjectScope(projects), searchSince, k, missing, searchBM25Wide, searchKeywordListCountedDepths, SearchWordsAlone, false, 0)
			}
		}
	}
	count := func(projects searchProjectScope, window searchWindow) string {
		if missing.Has(searchBM25CountIndex) {
			return ""
		}
		p := searchBM25ReadParams(window)
		p.lists = lists
		return searchBM25CountSQL(projects, k, p)
	}
	pair.bm25Count = count(searchOneProject, searchSince)
	pair.bm25CountSeveral = count(searchSeveralProjects, searchSince)
	pair.bm25CountUntil = count(searchOneProject, searchUntil)
	pair.bm25CountSeveralUntil = count(searchSeveralProjects, searchUntil)
	if !missing.Has(searchBM25CountIndex) {
		for projects := range pair.bm25CountKeys {
			for window := range pair.bm25CountKeys[projects] {
				p := searchBM25ReadParams(searchWindow(window))
				p.lists = lists
				pair.bm25CountKeys[projects][window] = searchBM25CountKeysSQL(searchProjectScope(projects), k, p)
			}
		}
	}
}

type searchPages int

const (
	searchPagesFused searchPages = iota
	searchPagesReranked
	searchPagesExactNumber
	searchPagesKeyed
)

func (pair *searchStatements) buildPages(k SearchKinds, exclude string, missing store.SearchIndexSet, lists SearchKeywordLists, pages searchPages) {
	rerank, exactNumber, keyed := pages == searchPagesReranked, pages == searchPagesExactNumber, pages == searchPagesKeyed
	keyword := func(projects searchProjectScope, window searchWindow, seen int) string {
		p := searchBM25ParamsFor(9, seen, window)
		p.lists, p.rerank = lists, rerank
		var body string
		switch {
		case keyed:
			body = searchBM25KeywordCandidates(projects, window, k, exclude, p) + searchRankKeysSQL(projects, window, k, p, missing)
		case exactNumber:
			body = searchBM25KeywordCandidates(projects, window, k, exclude, p) +
				searchExactNumberCandidatesSQL(projects, window, k, p, missing)
		default:
			body = searchBM25QueryBody(projects, window, k, exclude, p, missing)
		}
		return searchQOpenerIn(9, window, false, projects) + body
	}
	pair.keyword = keyword(searchOneProject, searchSince, searchSeenParam)
	pair.keywordSeveral = keyword(searchSeveralProjects, searchSince, searchSeenParam)
	pair.keywordUntil = keyword(searchOneProject, searchUntil, searchSeenParamUntil)
	pair.keywordSeveralUntil = keyword(searchSeveralProjects, searchUntil, searchSeenParamUntil)
	page := func(form searchMeaningForm, meaningKinds SearchKinds, p searchBM25Params) string {
		p.lists, p.rerank = lists, rerank
		if keyed {
			return searchBM25MeaningCandidates(form.projects, form.window, k, meaningKinds, exclude, p) +
				searchRankKeysSQL(form.projects, form.window, k, p, missing)
		}
		if exactNumber {
			return searchBM25MeaningCandidates(form.projects, form.window, k, meaningKinds, exclude, p) +
				searchExactNumberCandidatesSQL(form.projects, form.window, k, p, missing)
		}
		return searchBM25MeaningPage(form.projects, form.window, k, meaningKinds, exclude, p, missing)
	}
	writeSearchMeaningForms(&pair.searchMeaningForms, k, page)
	pair.bound = &searchMeaningForms{}
	writeSearchMeaningBoundForms(pair.bound, k, missing, page)
}

func (form searchMeaningForm) opening() (seen int, p searchBM25Params, opener string) {
	seen = searchMeaningSeenParam
	if form.window == searchUntil {
		seen = searchMeaningSeenParamUntil
	}
	return seen, searchBM25ParamsFor(12, seen, form.window), searchQOpenerIn(12, form.window, true, form.projects)
}

func writeSearchMeaningForms(texts *searchMeaningForms, k SearchKinds, page searchMeaningPage) {
	meaningKinds := k | searchMeaningUnindexedKinds
	for _, form := range texts.forms() {
		seen, p, opener := form.opening()
		*form.text = opener + searchMeaningArms(seen, form.scope, form.window, meaningKinds) + page(form, meaningKinds, p)
	}
}

func writeSearchMeaningBoundForms(texts *searchMeaningForms, k SearchKinds, missing store.SearchIndexSet, page searchMeaningPage) {
	for _, form := range texts.forms() {
		_, p, opener := form.opening()
		p = p.withVectors(missing)
		vectors := meaningVectorParams{first: p.vectors}
		bound := opener + meaningArmsBoundSQL(vectors, vectors.next(), meaningVectorArmKinds)
		body := page(form, k, p)
		*form.text = bound + body
		if unread := searchParamsUnread(*form.text, vectors.next()+len(meaningVectorArmKinds)); len(unread) > 0 {
			*form.text = bound + strings.TrimSuffix(meaningArmsUnreadSQL(unread), "\n") + ",\n" + body
			searchMeaningPageUnread.Store(*form.text, unread)
		}
	}
}

var searchMeaningPageUnread sync.Map

func searchMeaningUnreadBound(statement string, bindings []any) []any {
	unread, ok := searchMeaningPageUnread.Load(statement)
	if !ok {
		return bindings
	}
	bindings = slices.Clone(bindings)
	for _, number := range unread.([]int) {
		bindings[number-1] = nil
	}
	return bindings
}

func (p SearchParameters) pageStatements() *searchStatements {
	statements := p.statements()
	if p.Versions == nil && p.listsWordsFirst() {
		return statements.exactNumber
	}
	return statements
}

func searchParam(number int) string {
	return "$" + strconv.Itoa(number)
}
