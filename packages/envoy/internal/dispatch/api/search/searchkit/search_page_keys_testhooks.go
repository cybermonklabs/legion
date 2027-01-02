//go:build testhooks

package searchkit

func (s *Server) searchPageInOne() bool {
	return s.Hooks.SearchPageInOne
}

// SearchKeyedPageTextsForTest answers the texts of the step that reads a search page by its keys as the caller: the plain
// page, the reranked page and the page of an exact number.
func SearchKeyedPageTextsForTest() []string {
	return []string{searchKeyedPageSQL, searchKeyedRerankPageSQL, searchKeyedExactNumberPageSQL}
}

// SearchCallerSeesTextForTest answers the text of the caller's screen: which of the keys of a search's candidates the
// caller's role reads.
func SearchCallerSeesTextForTest() string {
	return searchCallerSeesSQL
}

// SearchRankKeysTextsForTest answers the texts of the step that ranks a search page's keys as the tables' owner, among the
// statements built so far: those of the keyword pages, and those of the pages that read meaning arms.
func SearchRankKeysTextsForTest() (keyword, meaning []string) {
	searchKeyedSteps.Range(func(_, value any) bool {
		step := value.(searchKeyedStep)
		if step.own == 9 {
			keyword = append(keyword, step.keys)
		} else {
			meaning = append(meaning, step.keys)
		}
		return true
	})
	return keyword, meaning
}
