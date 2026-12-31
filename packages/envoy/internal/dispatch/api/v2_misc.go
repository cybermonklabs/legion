package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	goingRequestMissingRefusal = apicode.Refusal{Condition: apicode.GoingRequestMissing, Code: apicode.GoingRequestNotFound}
)

var (
	searchAuthorInvalidRefusal      = apicode.Refusal{Condition: apicode.SearchAuthorInvalid, Code: apicode.InvalidAuthor}
	numberProjectMalformedRefusal   = apicode.Refusal{Condition: apicode.NumberProjectMalformed, Code: apicode.InvalidNumberProject}
	searchCoverageTimedOutRefusal   = apicode.Refusal{Condition: apicode.SearchCoverageTimedOut, Code: apicode.SearchCoverageTimeout}
	searchCoverageNotFilledRefusal  = apicode.Refusal{Condition: apicode.SearchCoverageCountsUnfilled, Code: apicode.SearchCoverageNotFilled}
	searchCoverageFoldBehindRefusal = apicode.Refusal{Condition: apicode.SearchCoverageCountsBehind, Code: apicode.SearchCoverageFoldBehind}
	searchTimedOutRefusal           = apicode.Refusal{Condition: apicode.SearchTimedOut, Code: apicode.SearchTimeout}
	searchBusyRefusal               = apicode.Refusal{Condition: apicode.SearchAtCapacity, Code: apicode.SearchBusy}
	goingAskerNamesNobodyRefusal    = apicode.Refusal{Condition: apicode.CredentialNamesNobody, Code: apicode.GoingAskerNamesNobody}
	goingWordsBlankRefusal          = apicode.Refusal{Condition: apicode.GoingWordsBlank, Code: apicode.GoingInput}
	bodyProjectMalformedRefusal     = apicode.Refusal{Condition: apicode.BodyProjectMalformed, Code: apicode.InvalidProject}
)

type agentsV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string `query:"after"`
	Before         *string `query:"before"`
}

var lastSeenPosition = core.PositionField{Field: "last_seen,session_id", Type: core.PositionTimeAndID, Moves: true}

type agentPosition struct {
	lastSeen  int64
	sessionID string
}

func readAgentPosition(name string, raw *string) (*agentPosition, error) {
	if raw == nil {
		return nil, nil
	}
	at, id, found := strings.Cut(*raw, ",")
	when, err := time.Parse(time.RFC3339Nano, at)
	if !found || err != nil {
		return nil, core.Errorf(apicode.PositionInvalid,
			"%s reads the agents' %s, an RFC3339 time and a session id joined by a comma; %q is none", name, lastSeenPosition.Field, *raw)
	}
	return &agentPosition{lastSeen: when.UnixMilli(), sessionID: id}, nil
}

var agentRosterNotStoredRefusal = apicode.Refusal{Condition: apicode.AgentRosterNotStored, Code: apicode.DatabaseUnavailable}

const agentRosterNotStoredRetryAfter = int(core.RouteRosterTTL / time.Second)

func agentsPageStatement(order, seen string, ranges ...string) string {
	reads := make([]string, 0, len(ranges)+1)
	page := make([]string, len(ranges))
	source, total := "agent_roster", "coalesce(kept.sessions, 0)"
	if seen != "" {
		reads = append(reads, `seen as materialized (
		select r.session_id, r.last_seen from agent_roster r
		where r.session_id = any(array(select asked.id from (`+seen+`) asked))
	)`)
		source, total = "seen", "(select count(*) from seen)"
	}
	left := "$1::bigint"
	for index, condition := range ranges {
		name := fmt.Sprintf("range%d", index+1)
		where := ""
		if condition != "" {
			where = "where " + condition
		}
		reads = append(reads, name+` as materialized (
		select r.session_id, r.last_seen from `+source+` r `+where+`
		order by `+order+`
		limit `+left+`
	)`)
		page[index] = `select session_id, last_seen from ` + name
		left += ` - (select count(*) from ` + name + `)`
	}
	return `
	with ` + strings.Join(reads, `,
	`) + `
	select kept.sent_at, ` + total + `, listed.session, coalesce(listed.state, ''),
	       coalesce(listed.open_asks, 0), listed.last_activity
	from (values (true)) as one (present)
	left join agent_roster_state kept on true
	left join lateral (
		select page.last_seen, page.session_id, roster.session, roster.state,
		       activity.open_asks, activity.last_activity
		from (` + strings.Join(page, ` union all `) + `) page
		cross join lateral (
			select k.session, k.state from agent_roster k where k.session_id = page.session_id offset 0
		) roster
		left join lateral (
			select a.open_asks, a.last_activity from agent_activity a where a.session_id = page.session_id offset 0
		) activity on true
	) listed on true
	order by listed.last_seen desc, listed.session_id collate "C"`
}

const (
	agentsListOrder    = `r.last_seen desc, r.session_id collate "C"`
	agentsReverseOrder = `r.last_seen, r.session_id collate "C" desc`
)

type agentsPageStatements struct {
	every, seen string
}

func agentsPages(order string, params int, ranges ...string) agentsPageStatements {
	return agentsPageStatements{
		every: agentsPageStatement(order, "", ranges...),
		seen:  agentsPageStatement(order, agentsSeenIDs(params+1), ranges...),
	}
}

var (
	agentsFirstPage = agentsPages(agentsListOrder, 1, "")
	agentsPageAfter = agentsPages(agentsListOrder, 3,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text`,
		`r.last_seen < $2::bigint`)
	agentsPageBefore = agentsPages(agentsReverseOrder, 3,
		`r.last_seen = $2::bigint and r.session_id collate "C" < $3::text`,
		`r.last_seen > $2::bigint`)
	agentsPageBetween = agentsPages(agentsListOrder, 5,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and r.session_id collate "C" < $5::text and $2::bigint = $4::bigint`,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and $2::bigint > $4::bigint`,
		`r.last_seen < $2::bigint and r.last_seen > $4::bigint`,
		`r.last_seen = $4::bigint and r.session_id collate "C" < $5::text and $2::bigint > $4::bigint`)
)

func pageOfAgents(limit int, after, before *agentPosition, seen *agentsSeen) (string, []any) {
	var statements agentsPageStatements
	var binds []any
	switch {
	case after != nil && before != nil:
		statements, binds = agentsPageBetween, []any{limit, after.lastSeen, after.sessionID, before.lastSeen, before.sessionID}
	case after != nil:
		statements, binds = agentsPageAfter, []any{limit, after.lastSeen, after.sessionID}
	case before != nil:
		statements, binds = agentsPageBefore, []any{limit, before.lastSeen, before.sessionID}
	default:
		statements, binds = agentsFirstPage, []any{limit}
	}
	if seen == nil {
		return statements.every, binds
	}
	return statements.seen, append(binds, seen.viewer, seen.podIDs, seen.podOwners, seen.person)
}

func (s *server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	after, err := readAgentPosition("after", query.After)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	before, err := readAgentPosition("before", query.Before)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, ok := s.agentsRoster(w, r, true)
	if !ok {
		return
	}
	seen, err := s.agentsPageSeen(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement, binds := pageOfAgents(query.Limit, after, before, seen)
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement, binds...)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	defer rows.Close()
	var kept *time.Time
	var total int
	sessions := make([]envoy.Session, 0, query.Limit)
	activities := make([]agentActivity, 0, query.Limit)
	for rows.Next() {
		var session []byte
		var state string
		var activity agentActivity
		if err := rows.Scan(&kept, &total, &session, &state, &activity.openAsks, &activity.lastActivity); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("scan a page of agent_roster: %w", err))
			return
		}
		if session == nil {
			continue
		}
		var listed envoy.Session
		if err := json.Unmarshal(session, &listed); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("decode a session of agent_roster: %w", err))
			return
		}
		listed.State = state
		sessions = append(sessions, listed)
		activities = append(activities, activity)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	if kept == nil || kept.Before(roster.SentAt()) {
		refusal := core.Errorf(apicode.DatabaseUnavailable,
			"the agent list the listener answered could not be stored; try again in a moment")
		refusal.RetryAfter = agentRosterNotStoredRetryAfter
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if sessions, err = s.withoutHiddenRoles(r.Context(), sessions); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if seen != nil {
		ids := make([]string, len(sessions))
		for index, session := range sessions {
			ids[index] = session.SessionID
		}
		live, err := s.liveAgentActivity(r.Context(), ids)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		for index, id := range ids {
			activities[index] = live[id]
		}
	}
	items := make([]core.AgentResponse, len(sessions))
	for index, session := range sessions {
		items[index] = agentAnswerRow(session, activities[index])
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

type sessionAnswersV2Query struct {
	core.PageQuery  `dispatch:"private"`
	From            *time.Time `query:"from"`
	To              *time.Time `query:"to"`
	MaxChars        *int       `query:"max_chars" min:"1" max:"100000"`
	CommandOutcomes bool       `query:"command_outcomes"`
}

type sessionAnswersV2 struct {
	SessionID                                      string     `json:"session_id"`
	From                                           time.Time  `json:"from"`
	To                                             *time.Time `json:"to"`
	core.Page[displaymodel.SessionAnswerWithTrees] `dispatch:"private"`
}

func (s *server) listSessionAnswersV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err == nil {
		err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[sessionAnswersV2Query](r)
	now := time.Now().UTC()
	from := now.Add(-sessionAnswersWindow)
	if query.From != nil {
		if from, err = sessionAnswersStart("from", *query.From, now); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if query.To != nil && !query.To.After(from) {
		core.WriteError(w, r, apicode.InvalidQuery, "to must be after from")
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items, err := sessionanswers.List(r.Context(), s.Deps.Store.Pool, viewer, session, from, query.CommandOutcomes)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if query.To != nil {
		items = slices.DeleteFunc(items, func(item model.SessionAnswer) bool { return !item.At.Before(*query.To) })
	}
	paged := core.PageOf(items, query.PageQuery)
	if query.MaxChars != nil {
		paged.Items = sessionAnswersWithin(paged.Items, *query.MaxChars)
	}
	answer := sessionAnswersV2{SessionID: session, From: from, To: query.To, Page: core.Page[displaymodel.SessionAnswerWithTrees]{
		Items: displaymodel.SessionAnswersWithTrees(paged.Items), Total: paged.Total, Limit: paged.Limit, Offset: paged.Offset,
	}}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapeSessionAnswers(reader, answer.Items)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

type blockLinksV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           string `query:"from"`
	To             string `query:"to"`
}

type blockLinksV2 struct {
	From                       model.GraphNode `json:"from"`
	To                         model.GraphNode `json:"to"`
	core.Page[model.BlockLink] `dispatch:"private"`
}

func (s *server) getBlockLinksV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[blockLinksV2Query](r)
	documents, err := s.blockLinkDocuments(r.Context(), caller, [2]string{query.From, query.To}, apicode.ArtifactNotFound)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.Deps.Store.Pool, caller.Reader(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, blockLinksV2{From: documents[0], To: documents[1], Page: core.PageOf(links, query.PageQuery)})
}

type referenceTargetsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Ref            []string `query:"ref"`
}

func (s *server) listReferenceTargetsV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referenceTargetsV2Query](r)
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	targets, err := s.ReferenceTargets(r.Context(), caller, caller.Reader(), query.Ref, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	answer := core.PageOf(targets, query.PageQuery)
	if core.AnswerNotModified(w, r, referenceTargetsV2ETag(answer)) {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func referenceTargetsV2ETag(answer core.Page[displaymodel.ReferenceTarget]) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ntotal=%d\nlimit=%d\noffset=%d\n", answer.Total, answer.Limit, answer.Offset)
	hashReferenceTargets(hash, answer.Items)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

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
	"(each list's best %d of each kind, and each issue added above its own document). A search of the "+
	"present, keywords_only=true too, ranks an issue directly above the highest-ranked of its own documents "+
	"that are hits, unless it already ranks higher, and, where the server sets DISPATCH_SEARCH_ADDED_ISSUES=on "+
	"(off by default), adds there, as a row of kind issue, an issue that is "+
	"not itself a hit, where the issue meets status=, author=, from and to and q writes no \"phrase\", -word "+
	"or OR, since the issue's own text is not read to test it against them; where one or more of those "+
	"documents are on the page, the issue's snippet is the matched passage of the highest-ranked of them on "+
	"the page, not its title. A comment's, a message's and an ask's hit carries author, "+
	"the actor that wrote it. Only items of the projects the caller's credential may read now match at all: an "+
	"item of a project it may not read is in no page, no total and no ranking. A q that is one issue key - "+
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
	"miss items. Without it a search also runs its available meaning legs wherever an embedder is configured. %s A search of "+
	"the present whose kind= names only comments, documents or both takes a meaning slot only if one is free, "+
	"and with none answers by keywords alone, unmarked unless a search index is still being built. For a search at a past time, use GET /api/v1/search/results with as_of. "+
	"That search finds comments and documents by their words alone, without own-window meaning scores or block_id. "+
	"A past-time search of those kinds alone takes no meaning slot, makes no embedding call and answers with no degraded marker. "+
	"Issues, asks and messages at a past time still match by words and meaning. degraded names why a search that wanted meaning answered "+
	"by keywords alone, or says that a search index is still being built. Ordered by score, then "+
	"recency, then id. limit 1 to %d (default %d) and offset. "+
	"A q under 2 characters that is not a digit, or a from not before to, is 400 INVALID_QUERY. A q over "+
	"%d characters is 400 CAP_EXCEEDED; a project or number_project that is not a project key is 400 INVALID_PROJECT or "+
	"INVALID_NUMBER_PROJECT, and a status or an author that is none is 400 INVALID_STATUS or INVALID_AUTHOR. %s",
	searchKeywordRankDescription, contracts.SearchTotalCap, contracts.SearchKindDepth, core.SearchOwnWindowBudgetDescription(), searchMaxLimit,
	core.SearchDefaultLimit, contracts.SearchQueryMax, searchRefusalDescription())

type searchResultsV2Query struct {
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

func (s *server) searchResultsV2(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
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
	parameters.Who, parameters.Viewer = who, viewer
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

func searchParametersV2(r *http.Request, query searchResultsV2Query) (core.SearchParameters, *apicode.Refused) {
	text := strings.TrimSpace(query.Q)
	if problem := searchTextProblem(text); problem != nil {
		return core.SearchParameters{}, problem
	}
	var projects []string
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			return core.SearchParameters{}, core.Errorf(apicode.InvalidProject, "%s", core.ProjectKeyProblem("project", project))
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	numberProject := strings.TrimSpace(query.NumberProject)
	if numberProject != "" && !core.ProjectKeyPattern.MatchString(numberProject) {
		return core.SearchParameters{}, core.Errorf(apicode.InvalidNumberProject, "%s", core.ProjectKeyProblem("number_project", numberProject))
	}
	kinds, _ := parseSearchKinds(query.Kind)
	parameters := core.SearchParameters{Text: text, NumberProject: numberProject, Since: query.From, Until: query.To,
		Kinds: kinds, KindsNamed: len(query.Kind) > 0, Limit: query.Limit, Offset: query.Offset, KeywordsOnly: query.KeywordsOnly, Trees: texttrees.Wanted(r)}
	if query.Status != nil {
		if parameters.Status = strings.TrimSpace(*query.Status); !model.IsIssueStatus(parameters.Status) {
			return core.SearchParameters{}, searchStatusRefusal()
		}
	}
	if query.Author != nil {
		if parameters.Author = strings.TrimSpace(*query.Author); !searchAuthorTaken(parameters.Author) {
			return core.SearchParameters{}, searchAuthorRefusal()
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return core.SearchParameters{}, core.Errorf(apicode.InvalidQuery, "from must be before to")
	}
	if len(projects) == 1 {
		parameters.Project = projects[0]
	} else {
		parameters.Projects = projects
	}
	reading := core.ReadSearchQuery(text)
	parameters.Reading = &reading
	return parameters, nil
}

type goingActionsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listGoingActionsV2(w http.ResponseWriter, r *http.Request) {
	core.WriteJSON(w, http.StatusOK, core.PageOf(s.GoingV2.ActionsV2, core.V2Query[goingActionsV2Query](r).PageQuery))
}

func (s *server) createGoingRequestV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	s.createGoingRequestFrom(w, r, caller, core.V2Body[createGoingRequestInput](r))
}

type usersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}

type dashboardBuildsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type dashboardBuildV2 struct {
	Entry   string `json:"entry"`
	Serving bool   `json:"serving"`
}

func (s *server) listDashboardBuildsV2(w http.ResponseWriter, r *http.Request) {
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	builds := make([]dashboardBuildV2, len(entries))
	for index, entry := range entries {
		builds[index] = dashboardBuildV2{Entry: entry, Serving: entry == s.Deps.DashboardEntry}
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(builds, core.V2Query[dashboardBuildsV2Query](r).PageQuery))
}

func (s *server) postMarkdownRoundTripV2(w http.ResponseWriter, r *http.Request) {
	s.AnswerMarkdownRoundTrip(w, r, core.V2Body[core.MarkdownRoundTripInput](r))
}

func (s *server) postFileRoundTripV2(w http.ResponseWriter, r *http.Request) {
	s.AnswerFileRoundTrip(w, r, core.V2Body[core.FileRoundTripInput](r))
}

type ciReconcilePassesV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
}

func (s *server) listCIReconcilePassesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[ciReconcilePassesV2Query](r)
	from := query.From
	if from == nil && query.To != nil {
		from = new(query.To.Add(-core.CiPassWindow))
	}
	if from != nil && query.To != nil && !from.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	passes, err := ciPassesWithin(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow(), from, query.To)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(passes, query.PageQuery))
}
