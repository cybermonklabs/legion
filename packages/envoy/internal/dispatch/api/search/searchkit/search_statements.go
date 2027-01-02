package searchkit

import (
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchStatements struct {
	once                  sync.Once
	keyword               string
	keywordSeveral        string
	keywordUntil          string
	keywordSeveralUntil   string
	meaning               string
	meaningSeveral        string
	meaningUntil          string
	meaningSeveralUntil   string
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
	exactNumber           *searchStatements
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
	if k == 0 && !rerank {
		pair.exactNumber = &searchStatements{}
		pair.exactNumber.buildPages(k, exclude, missing, lists, searchPagesExactNumber)
	}
	if builtin {
		for projects := range pair.builtinRead {
			for window := range pair.builtinRead[projects] {
				pair.builtinRead[projects][window], pair.builtinReadNames = searchBuiltinReadSQL(searchProjectScope(projects), searchWindow(window), k, missing)
			}
		}
	} else {
		read := func(projects searchProjectScope, window searchWindow, path searchBM25Path) (string, bool) {
			if lists == SearchOneKeywordList {
				return searchKeywordListReadSQL(projects, window, k, missing, path, searchKeywordListProductionDepths, SearchWordsAlone, false)
			}
			return searchBM25ReadSQL(projects, window, k, missing, path, searchBM25ProductionDepths)
		}
		for path := range searchBM25Paths {
			pair.bm25Read[path], pair.bm25ReadNames[path] = read(searchOneProject, searchSince, path)
			pair.bm25ReadSeveral[path], _ = read(searchSeveralProjects, searchSince, path)
			pair.bm25ReadUntil[path], _ = read(searchOneProject, searchUntil, path)
			pair.bm25ReadSeveralUntil[path], _ = read(searchSeveralProjects, searchUntil, path)
		}
		if lists == SearchOneKeywordList && searchKeywordListCounts(k, missing, searchBM25Wide) {
			for projects := range pair.keywordListCounted {
				pair.keywordListCounted[projects], _ = searchKeywordListReadSQL(searchProjectScope(projects), searchSince, k, missing, searchBM25Wide, searchKeywordListCountedDepths, SearchWordsAlone, false)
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
}

type searchPages int

const (
	searchPagesFused searchPages = iota
	searchPagesReranked
	searchPagesExactNumber
)

func (pair *searchStatements) buildPages(k SearchKinds, exclude string, missing store.SearchIndexSet, lists SearchKeywordLists, pages searchPages) {
	rerank, exactNumber := pages == searchPagesReranked, pages == searchPagesExactNumber
	keyword := func(projects searchProjectScope, window searchWindow, seen int) string {
		p := searchBM25ParamsFor(9, seen, window)
		p.lists, p.rerank = lists, rerank
		var body string
		if exactNumber {
			body = searchBM25KeywordCandidates(projects, window, k, exclude, p) +
				searchExactNumberCandidatesSQL(projects, window, k, p, missing)
		} else {
			body = searchBM25QueryBody(projects, window, k, exclude, p, missing)
		}
		return searchQOpenerIn(9, window, false, projects) + body
	}
	pair.keyword = keyword(searchOneProject, searchSince, searchSeenParam)
	pair.keywordSeveral = keyword(searchSeveralProjects, searchSince, searchSeenParam)
	pair.keywordUntil = keyword(searchOneProject, searchUntil, searchSeenParamUntil)
	pair.keywordSeveralUntil = keyword(searchSeveralProjects, searchUntil, searchSeenParamUntil)
	meaning := func(projects searchProjectScope, window searchWindow, seen int) string {
		p := searchBM25ParamsFor(12, seen, window).withVectors(missing)
		p.lists, p.rerank = lists, rerank
		vectors := meaningVectorParams{first: p.vectors}
		arms := searchQOpenerIn(12, window, true, projects) + meaningArmsBoundSQL(vectors, vectors.next(), meaningVectorArmKinds)
		var body string
		if exactNumber {
			body = searchBM25MeaningCandidates(projects, window, k, exclude, p) +
				searchExactNumberCandidatesSQL(projects, window, k, p, missing)
		} else {
			body = searchBM25MeaningPage(projects, window, k, exclude, p, missing)
		}
		unread := searchParamsUnread(arms+body, vectors.next()+len(meaningVectorArmKinds))
		if len(unread) == 0 {
			return arms + body
		}
		statement := arms + strings.TrimSuffix(meaningArmsUnreadSQL(unread), "\n") + ",\n" + body
		searchMeaningPageUnread.Store(statement, unread)
		return statement
	}
	pair.meaning = meaning(searchOneProject, searchSince, searchMeaningSeenParam)
	pair.meaningSeveral = meaning(searchSeveralProjects, searchSince, searchMeaningSeenParam)
	pair.meaningUntil = meaning(searchOneProject, searchUntil, searchMeaningSeenParamUntil)
	pair.meaningSeveralUntil = meaning(searchSeveralProjects, searchUntil, searchMeaningSeenParamUntil)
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
