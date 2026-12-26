package api

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchCandidateProjects(projects searchProjectScope) string {
	if projects == searchSeveralProjects {
		return "$2::text[]"
	}
	return "array_remove(array[nullif($2::text, '')], null)"
}

func searchCandidateKinds(kinds searchKinds) string {
	var names []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) == 0 {
			names = append(names, store.QuoteLiteral(kind))
		}
	}
	return "array[" + strings.Join(names, ", ") + "]::text[]"
}

func searchCandidateSource(mode, words, condition string, projects searchProjectScope, kinds searchKinds, p searchBM25Params, index string, most int, items, ids string) string {
	until := "null::timestamptz"
	if p.until != 0 {
		until = searchParam(p.until) + "::timestamptz"
	}
	return "public.dispatch_search_items(" + store.QuoteLiteral(mode) + ", " + words + ", (" + condition + ")::tsquery, " +
		searchCandidateProjects(projects) + ", " + searchCandidateKinds(kinds) + ", " + searchParam(p.status) + ", " + searchParam(p.author) + ", " +
		searchParam(p.since) + "::timestamptz, " + until + ", " + store.QuoteLiteral(index) + ", " + strconv.Itoa(most) + ", " + items + ", " + ids + ", " + searchCandidateCredential(p) + ")"
}

func searchCandidateKeyed(projects searchProjectScope, kinds searchKinds, p searchBM25Params, items, ids string, most int) string {
	return searchCandidateSource("keyed", "''", "''", projects, kinds, p, "", most, items, ids)
}

func searchCandidateCredential(p searchBM25Params) string {
	return "jsonb_build_object('author', " + searchParam(p.seen) + "::jsonb->'author', 'viewer', " + searchParam(p.viewer) + "::jsonb)"
}
