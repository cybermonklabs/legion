package sqltest

import (
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
)

const (
	SearchKeywordField       = "keyword"
	SearchMeaningEveryField  = "meaningEvery"
	searchMeaningScopedField = "meaningScoped"
	searchMeaningJoinedField = "meaningJoined"
)

type SearchStatementField struct{ Name, Text string }

func (s *searchroutes.SearchStatements) Fields() [4]SearchStatementField {
	return [...]SearchStatementField{
		{SearchKeywordField, s.Keyword},
		{SearchMeaningEveryField, s.MeaningEvery},
		{searchMeaningScopedField, s.MeaningScoped},
		{searchMeaningJoinedField, s.MeaningJoined},
	}
}

func SearchKindsAsked(set searchroutes.SearchKinds) []string {
	var asked []string
	for index, kind := range searchroutes.SearchIndexedKinds {
		if set&(1<<index) == 0 {
			asked = append(asked, kind)
		}
	}
	return asked
}
