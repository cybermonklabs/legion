package search

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	searchAuthorInvalidRefusal      = apicode.Refusal{Condition: apicode.SearchAuthorInvalid, Code: apicode.InvalidAuthor}
	numberProjectMalformedRefusal   = apicode.Refusal{Condition: apicode.NumberProjectMalformed, Code: apicode.InvalidNumberProject}
	searchCoverageTimedOutRefusal   = apicode.Refusal{Condition: apicode.SearchCoverageTimedOut, Code: apicode.SearchCoverageTimeout}
	searchCoverageNotFilledRefusal  = apicode.Refusal{Condition: apicode.SearchCoverageCountsUnfilled, Code: apicode.SearchCoverageNotFilled}
	searchCoverageFoldBehindRefusal = apicode.Refusal{Condition: apicode.SearchCoverageCountsBehind, Code: apicode.SearchCoverageFoldBehind}
	searchTimedOutRefusal           = apicode.Refusal{Condition: apicode.SearchTimedOut, Code: apicode.SearchTimeout}
	searchBusyRefusal               = apicode.Refusal{Condition: apicode.SearchAtCapacity, Code: apicode.SearchBusy}
	searchNotFilledRefusal          = apicode.Refusal{Condition: apicode.SearchIndexNotFilledToCut, Code: apicode.AsOfSearchNotFilled}
)

var searchResultsV2Description = fmt.Sprintf("Full-text search q= across issues, documents, asks, comments and "+
	"messages: every match ranked on one list across the kinds, the keyword list ranked %s and the meaning "+
	"list by cosine similarity, fused by the reciprocal of each hit's place in each list, with total, how many "+
	"items match: the items that hold a word q ranks by and meet the conditions it writes, or, where q ranks "+
	"by no word (the -ferry), the items that meet its conditions, each under every narrowing of the search and "+
	"the reader's visibility, counted up to %d (a q with neither counts none), and the reachable hits that "+
	"count leaves out, an issue named by key, an issue or document matched by its title or name alone (a word "+
	"of the name that its text does not hold as a word, as legion in Dispatch/Legion/Envoy or main in main.go), "+
	"or a meaning hit, so total may exceed the cap (total_capped says "+
	"the count stopped at its cap, so more match), and reachable, how many the pages can reach "+
	"(%s, and each issue added above its own document). A search of the "+
	"present, keywords_only=true too, ranks an issue directly above the highest-ranked of its own documents "+
	"that are hits, unless it already ranks higher, and, where the server sets DISPATCH_SEARCH_ADDED_ISSUES=on "+
	"(off by default), adds there, as a row of kind issue, an issue that is "+
	"not itself a hit, where the issue meets status=, author=, from and to and q writes no \"phrase\", -word "+
	"or OR, since the issue's own text is not read to test it against them; where one or more of those "+
	"documents are on the page, the issue's snippet is the matched passage of the highest-ranked of them on "+
	"the page, not its title. A comment's, a message's and an ask's hit carries author, "+
	"the actor that wrote it. Only items of the projects the caller's credential may read now match at all: an "+
	"item of a project it may not read is in no page, no total and no ranking. A q that is a document's file "+
	"name, with or without its ending .md or .markdown and with or without quotes, finds that document by its "+
	"name; in quotes, write the name as the document writes it, and a name that finds no room beside the "+
	"document's text vector is not met. An issue whose title writes the file name can come before the "+
	"document. A name made only of stop words, a name with a dash after a space, a further word the name lacks, "+
	"a path before the name, two names joined by OR, a line number after the name, a name whose .md Postgres "+
	"reads as a word of its own, after punctuation or a word with a non-ASCII letter as in Plan (v2).md, in a "+
	"q that writes OR or a -word, a file name with another ending such as notes.txt, with that ending or in "+
	"quotes without it, a search at a past time, the built-in ranker and a name that more than 100 "+
	"documents hold may miss the document by its name. A q that is one "+
	"issue key - "+
	"INFRA-1042, infra-1042, INFRA 1042, or the number alone, which names that issue of the project the number is "+
	"read in, or of every project at once, all of them then heading the list in project order - puts that issue "+
	"first. Where kind= names issue alone and q is such a key, not the number alone, of a project the caller may "+
	"read, that issue is the whole answer: no other search runs, and a key that names no issue, an issue the caller "+
	"may not read or one that another filter leaves out answers an empty page with a total of 0. Where no kind is "+
	"named, a q that is one number of 10 or more digits, such as the id of a GitHub run, puts each item whose own "+
	"text holds that number as a word outside a link's address ahead of every other item, whichever list found it; "+
	"the visible words of a link are text. An issue that "+
	"only its document brings in or lifts stays behind every item that holds the number itself. The number of an "+
	"issue is read in the project the search is narrowed to where it names one; where it names "+
	"several, it names that number's issue of each of them; and otherwise it is read in "+
	"number_project, the project of the page the search was made from, which narrows nothing. A q of plain words "+
	"matches an item holding any of them, and BM25, where it ranks the answer, weighs a rare word above a common one; a q that writes a \"phrase\", a -word or OR matches what Postgres's websearch_to_tsquery matches, which offers what stands on either side of an OR, in capitals, as alternatives (an or in any other case is a word, as in a sentence), requires together the words and phrases written side by side without OR, and excludes each -word and -\"phrase\", and "+
	"the answer's query names the forms it read. project=<key>, repeatable, narrows every leg to those projects, with no default "+
	"project; status= the status of the issue a row belongs to (a row with no issue matches none); author= the "+
	"actor id that wrote the item a row names; from and to, RFC3339, from inclusive and to exclusive, when that "+
	"item was last written. filters echoes project, [] for none. "+
	"kind=, repeatable, one of issue, document, comment, ask and message, keeps the rows of the kinds named alone, "+
	"before anything is ranked, counted or paged, and none is every kind, as GET /api/v1/search/results reads it. "+
	"keywords_only=true runs the keyword leg alone and makes no embedding call, and its answer is not stamped "+
	"degraded for leaving meaning out. Only a search index that is still being built stamps it (indexes_building), and it can then "+
	"miss items. Without it a search also runs its available meaning legs wherever an embedder is configured. %s %s "+
	"degraded names why a search that wanted meaning answered "+
	"by keywords alone, or says that a search index is still being built. Ordered by score, then "+
	"recency, then id. limit 1 to %d (default %d) and offset. "+
	"A q under 2 characters that is not a digit, or a from not before to, is 400 INVALID_QUERY. A q over "+
	"%d characters is 400 CAP_EXCEEDED; a project or number_project that is not a project key is 400 INVALID_PROJECT or "+
	"INVALID_NUMBER_PROJECT, and a status or an author that is none is 400 INVALID_STATUS or INVALID_AUTHOR. %s",
	searchKeywordRankDescription, contracts.SearchTotalCap, searchListDepthDescription, SearchOwnWindowBudgetDescription(core.SearchVectorArmsLead), core.SearchUnindexedSlotDescription("kind="), searchMaxLimit,
	searchkit.SearchDefaultLimit, contracts.SearchQueryMax, searchRefusalDescription())

type searchResultsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	Q              string     `query:"q"`
	Project        []string   `query:"project"`
	NumberProject  string     `query:"number_project"`
	Status         *string    `query:"status"`
	Author         *string    `query:"author"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	KeywordsOnly   bool       `query:"keywords_only"`
	Kind           []string   `query:"kind" enum:"issue,document,comment,ask,message"`
}

type searchFiltersV2 struct {
	Project []string `json:"project"`
	Status  string   `json:"status,omitempty" closedset:"issue_status"`
	Author  string   `json:"author,omitempty"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
}

type searchResultsV2 struct {
	core.Page[displaymodel.SearchResult] `dispatch:"private"`
	Reachable                            int                      `json:"reachable"`
	TotalCapped                          bool                     `json:"total_capped,omitempty"`
	TookMS                               int64                    `json:"took_ms"`
	Degraded                             string                   `json:"degraded,omitempty"`
	Query                                model.SearchQueryReading `json:"query"`
	Filters                              searchFiltersV2          `json:"filters"`
	SearchID                             string                   `json:"search_id,omitempty"`
}

func (s *Server) searchResultsV2(w http.ResponseWriter, r *http.Request) {
	record, admitted := s.startSearchRecord(w, r)
	if !admitted {
		return
	}
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	origin := searchorigin.FromRoute(r, searchorigin.V2SearchResults)
	query := core.V2Query[searchResultsV2Query](r)
	parameters, problem := searchParametersV2(r, query)
	if problem != nil {
		s.WriteHandlerError(w, r, problem)
		return
	}
	if core.RefuseAtCut(w, r,
		apiform.RefuseAtCut(r, "to", "a search at a past time reads each item as it stood then, and keeps those last written from a time on, not before one"),
		apiform.RefuseFormAtCut(r.Context(), len(parameters.Projects) > 1, "second project",
			"a search at a past time reads one project, or every project that the caller may read")) {
		return
	}
	parameters.Who, parameters.Viewer, parameters.HitsPointer = who, viewer, "/items"
	parameters, started := s.startSearchAtItsTime(w, r, parameters)
	if !started {
		return
	}
	parameters.LogKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	filters := searchFiltersV2{Project: parameters.Projects, Status: parameters.Status, Author: parameters.Author}
	switch {
	case parameters.Project != "":
		filters.Project = []string{parameters.Project}
	case filters.Project == nil:
		filters.Project = []string{}
	}
	if parameters.Since != nil {
		filters.From = parameters.Since.Format(time.RFC3339Nano)
	}
	if parameters.Until != nil {
		filters.To = parameters.Until.Format(time.RFC3339Nano)
	}
	core.WriteJSON(w, http.StatusOK, searchResultsV2{
		Page:      core.NewPage(response.Results, response.Total, query.PageQuery),
		Reachable: response.Reachable, TotalCapped: response.TotalCapped, TookMS: response.TookMS, Degraded: response.Degraded,
		Query: response.Query, Filters: filters, SearchID: response.SearchID,
	})
}

func searchParametersV2(r *http.Request, query searchResultsV2Query) (searchkit.SearchParameters, *apicode.Refused) {
	text := strings.TrimSpace(query.Q)
	if problem := searchTextProblem(text); problem != nil {
		return searchkit.SearchParameters{}, problem
	}
	var projects []string
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			return searchkit.SearchParameters{}, core.Errorf(apicode.InvalidProject, "%s", core.ProjectKeyProblem("project", project))
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	numberProject := strings.TrimSpace(query.NumberProject)
	if numberProject != "" && !core.ProjectKeyPattern.MatchString(numberProject) {
		return searchkit.SearchParameters{}, core.Errorf(apicode.InvalidNumberProject, "%s", core.ProjectKeyProblem("number_project", numberProject))
	}
	kinds, _ := parseSearchKinds(query.Kind)
	parameters := searchkit.SearchParameters{Text: text, NumberProject: numberProject, Since: query.From, Until: query.To,
		Kinds: kinds, KindsNamed: len(query.Kind) > 0, Limit: query.Limit, Offset: query.Offset, KeywordsOnly: query.KeywordsOnly, Trees: texttrees.Wanted(r)}
	if query.Status != nil {
		if parameters.Status = strings.TrimSpace(*query.Status); !model.IsIssueStatus(parameters.Status) {
			return searchkit.SearchParameters{}, searchStatusRefusal()
		}
	}
	if query.Author != nil {
		if parameters.Author = strings.TrimSpace(*query.Author); !searchAuthorTaken(parameters.Author) {
			return searchkit.SearchParameters{}, searchAuthorRefusal()
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return searchkit.SearchParameters{}, core.Errorf(apicode.InvalidQuery, "from must be before to")
	}
	if len(projects) == 1 {
		parameters.Project = projects[0]
	} else {
		parameters.Projects = projects
	}
	reading := searchkit.ReadSearchQuery(text)
	parameters.Reading = &reading
	return parameters, nil
}
