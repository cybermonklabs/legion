package api

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func hasIDWildcard(pattern string) bool {
	return strings.Contains(pattern, "{id}") || strings.Contains(pattern, "{block_id}")
}

func undecidedIDRoutes(routes []core.ApiRoute) []string {
	var undecided []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		entry := route.IDs
		source := "its ID"
		if route.Columns {
			source = "its IDs column"
		}
		if !hasIDWildcard(route.Pattern) {
			if entry != nil {
				undecided = append(undecided, name+": "+source+" says what an id names there, and its pattern carries no id")
			}
			continue
		}
		switch {
		case entry == nil && route.Columns:
			undecided = append(undecided, name+": its IDs column says neither what its id names nor why no prefix is resolved there")
		case entry == nil:
			undecided = append(undecided, name+": it states no ID, which says neither what its id names nor why no prefix is resolved there")
		case core.Resolves(*entry) && entry.Reason != "":
			undecided = append(undecided, name+": "+source+" names a kind to resolve and a reason not to")
		case !core.Resolves(*entry) && strings.TrimSpace(entry.Reason) == "":
			undecided = append(undecided, name+": "+source+" resolves no prefix there and gives no reason")
		case entry.Kind != "" && entry.NotFound.IsZero() && !entry.NoNotFound:
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.NoNotFound && !entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" says the route answers no 404 for an id it does not hold and names one anyway")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !core.Resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero() || entry.NoNotFound):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

func intervalInWords(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return core.CountInWords(n, unit)
}

func countAsFrequency(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return core.CountInWords(n, "time")
	}
}

// the limited-token gate (refuseLimitedToken); it does not refuse one of those routes without the
func readClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name, entry := route.Method+" "+route.Pattern, route.Read
		if route.CallerIntrospection {
			if !callerIntrospectionRoutes(name) {
				refused = append(refused, name+": this route may not state CallerIntrospection")
			}
			if route.CreatesCredential || len(route.CreatesCredentialStates) > 0 {
				refused = append(refused, name+": a caller-introspection route may not create a credential")
			}
		}
		if route.Method != http.MethodGet {
			if entry != (core.ReadEntry{}) {
				refused = append(refused, name+": a route that is not a GET states a read class, and a write is no read")
			}
			continue
		}
		switch {
		case entry.Writes == core.ReadWritesUnset:
			refused = append(refused, name+": a GET route stating no read class")
		case entry.Writes != core.ReadWritesNothingForAPI && entry.Writes != core.ReadWritesStateForAPI:
			refused = append(refused, name+": its read class is "+strconv.Itoa(int(entry.Writes))+", which is neither readWritesNothing nor readWritesState")
		case entry.Writes == core.ReadWritesStateForAPI && strings.TrimSpace(entry.WriteNote) == "":
			refused = append(refused, name+": a GET that writes (readWritesState) stating no WriteNote naming what it writes")
		}
		switch entry.AsOf {
		case core.AsOfAnswersForAPI, core.AsOfNoHistoryForAPI:
		case core.AsOfCallerForAPI:
			if !asOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+asOfCallerRow+" and "+asOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case core.AsOfMemberReadsForAPI:
			if !asOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+asOfMemberReadsRow+" and "+asOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
			}
		case asOfUnset:
			refused = append(refused, name+": a GET route whose read class leaves AsOf unset")
		default:
			refused = append(refused, name+": its read class's AsOf is "+strconv.Itoa(int(entry.AsOf))+", which is neither asOfAnswers, asOfNoHistory, asOfCaller nor asOfMemberReads")
		}
		switch {
		case entry.AsOf == core.AsOfAnswersForAPI && strings.TrimSpace(entry.AtACut) == "":
			refused = append(refused, name+": a route of kind asOfAnswers whose read class has no AtACut saying what it answers at a cut")
		case entry.AsOf != core.AsOfAnswersForAPI && entry.AtACut != "":
			refused = append(refused, name+": its read class has an AtACut, and the route is not of kind asOfAnswers")
		}
	}
	sort.Strings(refused)
	return refused
}

const routeIndexDocs = "skills/using-dispatch/SKILL.md"

func searchRefusalDescription() string {
	return fmt.Sprintf("Each keyword and meaning statement has a %s time limit. ", core.SearchStatementBoundForAPI) +
		fmt.Sprintf("After a meaning statement times out, a single bounded keyword read can return hits with degraded=%s. ", contracts.SearchDegradedMeaningTimeout) +
		"Otherwise a statement timeout returns 503 SEARCH_TIMEOUT: the search did not finish, so its result is unknown, and it is not an empty result; a narrower query may finish inside the bound. " +
		fmt.Sprintf("A search that finds every meaning slot held waits up to %s for one; if none comes free it searches by keywords alone and returns hits with degraded=%s, as when no query embedding came back, ", core.MeaningSlotWait, contracts.SearchDegradedEmbedderUnavailable) +
		fmt.Sprintf("or 503 SEARCH_BUSY with Retry-After: %d where that keyword search found nothing, since its meaning half never ran and its result is unknown. ", core.SearchBusyRetryAfterSeconds) +
		fmt.Sprintf("While the table's search indexes are still being built after a deploy, which can take over an hour at production's size, a search of the present answers from the indexes that are built and returns its hits with degraded=%s, unless its meaning half already marked them or only the index of the items' authors, which speeds a search by author and leaves nothing out, is not built: its keywords may then miss the items of a kind whose index is not built yet, the title list, the exact count or the ranking across kinds. ", contracts.SearchDegradedIndexesBuilding) +
		"A q Postgres's query parser cannot hold, more than about 30 dashes before one word, returns 400 INVALID_QUERY."
}

const searchRerankDescription = " A server with a reranker reorders the first 50 hits of a full search of the present whose request asks for it, and of every such search when the server is set to rerank every search, before paging. The issues that q names by key stay first in their order, and the reranker orders the rest. Each hit keeps its fused rank, so on a reranked page the ranks need not fall from one hit to the next. A page starting after the first 50, a keyword-only search, a past-time search, a search whose every word is a key such as SAIL-1 of a project the caller can read, and a search of a bare run ID, one number of 10 or more digits with no kind= named, keep their existing order. Each page of a reranked search makes its own reranker call, so when one call fails or orders the hits otherwise, an item can stand on two pages or on none. If reranking fails or times out, the fused order is returned with rerank_fallback set to failed or timed_out; degraded continues to describe meaning search."

const searchKeywordRankDescription = "by BM25, or, where the database does not hold the extension pg_textsearch, by how many of the query's words each item holds, then by Postgres's own rank, then the newest first,"

func searchDescription(declares string) string {
	return fmt.Sprintf("Full-text search ?q= across issues, documents, asks, comments, and messages, within ?project= when given: every match ranked on one list across the kinds, the keyword list ranked %s and the meaning list by cosine similarity, fused by the reciprocal of each hit's place in each list, one page of ?limit= (1-50, default 20) from ?offset=, with total, how many items match: the items that hold a word the query ranks by and meet the conditions it writes, or, where it ranks by no word (the -ferry), the items that meet its conditions, each under every narrowing of the search and the reader's visibility, counted up to %d (a q with neither counts none), and the reachable hits that count leaves out, an issue named by key, an issue or document matched by its title or name alone (a word of the name that its text does not hold as a word, as legion in Dispatch/Legion/Envoy or main in main.go), or a meaning hit, so total may exceed the cap (total_capped says the count stopped at its cap, so more match), and reachable, how many the pages can reach (each list's best %d of each kind, and each issue added above its own document). A search at a past time (as_of) counts with no cap and ranks by its own statements: each kind's keyword leg by its length-normalised rank, and the issue, ask and message meaning legs' cosine weighted onto that scale. A search of the present, ?keywords_only=true too, ranks an issue directly above the highest-ranked of its own documents that are hits, unless it already ranks higher, and, where the server sets DISPATCH_SEARCH_ADDED_ISSUES=on (off by default), adds there, as a row of kind issue, an issue that is not itself a hit, where the issue meets ?status=, ?author= and ?updated_since= and q writes no \"phrase\", -word or OR, since the issue's own text is not read to test it against them; where one or more of those documents are on the page, the issue's snippet is the matched passage of the highest-ranked of them on the page, not its title. A comment's, a message's and an ask's hit carries author, the actor that wrote it. ?kind= names one of issue, document, comment, ask and message and is repeated for each kind wanted: those kinds alone are ranked, counted and paged, and with no kind named every kind is. A q that is one issue key in any form a person writes it - CORE-1042, core-1042, CORE 1042, CORE1042, or the number alone, which names that issue of the project the number is read in, or of every project at once, all of them then heading the list in project order - puts that issue first. Where ?kind= names issue alone and q is such a key, not the number alone, of a project the caller may read, that issue is the whole answer: no other search runs, at a past time too, and a key that names no issue, an issue the caller may not read or one that another filter leaves out answers an empty page with a total of 0. Where no kind is named, a q of the present that is one number of 10 or more digits, such as the id of a GitHub run, puts each item whose own text holds that number as a word outside a link's address ahead of every other item, whichever list found it; the visible words of a link are text. An issue that only its document brings in or lifts stays behind every item that holds the number itself. The number of an issue is read in ?project= when the search is narrowed to one, and otherwise in ?number_project=, the project of the page the search was made from: that parameter narrows nothing at all, so a search carrying it answers every project's rows, and a request naming both reads the number in the ?project= it filters by. A q of plain words matches an item holding any of them, and BM25, where it ranks the answer, weighs a rare word above a common one. A q that writes a \"phrase\", a -word or OR matches what Postgres's websearch_to_tsquery matches: OR, in capitals, offers what stands on either side of it as alternatives, and an or in any other case is a word, as in a sentence, the words and phrases written side by side without OR are required together, and each -word and -\"phrase\" is excluded. At a past time the keyword legs read every q so, one of plain words too, which there requires each of its words, and the meaning legs hold their hits to none of q's words. The answer's query {operators, broadened} names the forms it read. Where such a q's conditions leave out every item the search of the present keeps, it reads q's words again as plain words, in half of what the first read left of the bound: any of them matches, no phrase, OR or -word holds an item back, an excluded word ranks nothing, and where that read finds items the answer, ranked, counted and cut into snippets as a q of those words is, says broadened true. broadened is false in every other answer: where that read finds nothing, where it runs out of its time (the search then answers as it would have without it), and at a past time. ?status=, ?author= and ?updated_since= narrow every leg of the search beside ?project=: the status of the issue a row belongs to (a row with no issue, such as a project document, matches none), the actor id that wrote the item a row names (a person's login or a session id; an issue's and a document's is their creator), and the RFC3339 time at or after which that item was last written. The answer's filters echoes those four and never ?number_project=, which narrowed nothing. ?keywords_only=true runs the keyword leg alone and makes no embedding call, whatever embedder the deployment configured; its answer is not stamped degraded for leaving meaning out, since the caller asked for the words alone. Only a search index that is still being built stamps it (indexes_building), and it can then miss items. The command bar sends it on every keystroke, so a person typing waits on no model call and no reader of this route should take the bar's type-ahead for the hybrid path. A request leaving it out also searches by meaning wherever an embedder is configured, except for the past-time comment and document searches described below. %s A search of the present whose ?kind= names only comments, documents or both takes a meaning slot only if one is free, and with none answers by keywords alone, unmarked unless a search index is still being built. A search at a past time finds comments and documents by their words alone. Their hits at a past time have no own-window meaning score and no block_id. A search at a past time whose ?kind= names only comments, documents or both runs its keyword statement alone. It takes no meaning slot, makes no embedding call and answers with no degraded marker, even where no embedder is configured. Issues, asks and messages at a past time still match by their words and by meaning. %s A q under 2 characters that is not a single ASCII digit, or a kind outside those five, is 400 INVALID_QUERY. A q over %d characters is 400 CAP_EXCEEDED, a project or number_project that is not a project key 400 INVALID_PROJECT or INVALID_NUMBER_PROJECT, a repeated, blank or unreadable status, author or updated_since 400 INVALID_STATUS, INVALID_AUTHOR or INVALID_UPDATED_SINCE, and a keywords_only that is neither true nor false 400 INVALID_KEYWORDS_ONLY. %s",
		searchKeywordRankDescription, contracts.SearchTotalCap, contracts.SearchKindDepth, core.SearchOwnWindowBudgetDescription(), declares, contracts.SearchQueryMax, searchRefusalDescription()) +
		searchRerankDescription +
		" Only items of the projects the caller's credential may read now match at all, at a past time too: an item of a project it may not read is in no page, no total and no ranking, so the answer is the one it would be were that project never written."
}

const searchDeclaresFour = "This route declares ?q=, ?project=, ?limit= and ?offset= alone, and GET /api/v1/search/results declares all ten and as_of: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= there, because a build released before those five answers this route 200 with the member dropped, which is unnarrowed rows under the filters a person chose, where it answers that path 404 no route. ?kind= is younger than that path, so a build serving it but released before ?kind= answers either route 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for: sending ?kind= there buys no refusal, and a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) there too. This route still reads all ten and as_of, so a page served by an earlier release that sends one of the six here is still answered narrowed."

const searchDeclaresTen = "This route declares all ten members and as_of, and answers exactly what GET /api/v1/search answers, from the same handler: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= here, because a build released before those five answers this path 404 no route, where it answers GET /api/v1/search 200 with the member dropped, which is unnarrowed rows under the filters a person chose. ?kind= is younger than this path, so a build serving it but released before ?kind= answers both routes 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for; a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) here too. GET /api/v1/search still reads all ten and as_of, so a page served by an earlier release that sends one of the six there is still answered narrowed."

const resultLineMarksText = "The line marks each run of consecutive dropped words with one … in its place."

func goingCatalogueDescription() string {
	return fmt.Sprintf("The catalogue of operations an agent may propose on Dispatch's graph: every tool spec agents operate Dispatch with that writes but %s, each carried whole - its own name, its own description, the arguments it takes with an example call, the rows of this table it writes, and the graph relations its verbs write. It leaves them out on purpose: %s. The catalogue is a list read whole, so the route takes no query and serves no page. An action the catalogue does not hold is no action at all: nothing serves it.",
		goingToolsLeftOutNames(), goingToolsLeftOutReasons())
}

func referenceBlockIndexOwedDescription() string {
	return core.BlockIndexOwedDescription("An unpinned reference to a block", core.BlockIndexOwedResolved) +
		". A decision or a reading the owed version does not hold is that 409 as well, though its node stands: a write that runs no typed-node pass, an older build's among them, leaves the nodes an earlier version stated. A decision or a reading that answers carries its text as the owed version holds it and the last change the index records for it when it indexes that version, but for one whose text only another renderer version's respelling moved, whose last change answers the owed version while the index is owed. " +
		"Such a decision or reading that a moved_to reaches answers the same."
}

func (s *server) routes() []core.ApiRoute {
	routes, _ := s.routesWithBrokerReplays()
	return routes
}

func (s *server) routesWithBrokerReplays() ([]core.ApiRoute, map[string]bool) {
	declared := s.servedDeclarations()
	rows := s.registeredRows()
	size := 2 * len(rows)
	for index := range declared {
		if declared[index].Decl.TestHook {
			size += 2
		} else {
			size++
		}
	}
	routes := make([]core.ApiRoute, 0, size)
	for _, declaration := range declared {
		if !declaration.Decl.TestHook {
			route := v1Route(s, declaration.Decl)
			route.Ref = declaration.Ref
			routes = append(routes, route)
			continue
		}
		for _, route := range testHookRoutes(s, declaration.Decl) {
			route.Ref = declaration.Ref
			routes = append(routes, route)
		}
	}
	computations := map[string]bool{}
	for _, row := range rows {
		if row.Row.Kind == core.KindComputationForAPI {
			computations[row.Row.Method+" "+row.Row.Pattern] = true
		}
		for _, route := range mountRow(row.Row) {
			route.Ref = row.Ref
			routes = append(routes, route)
		}
	}
	for index, route := range routes {
		routes[index].StoresNothing = route.Kind == core.KindComputationForAPI ||
			(!route.Columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		if route.Sight == core.SightProjectSettingsForAPI {
			routes[index].Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER and changes nothing."
		}
		if !route.Decoded() {
			routes[index].Description += core.AsOfDescription(route.Read, route.AbsentFields)
		}
		if callerRuleAlternative(route.Caller) == core.ControllerRuleForAPI {
			routes[index].Description += core.ControllerRuleText
		}
	}
	if faults := core.ApplyApprovePolicy(routes, core.ApproveList(declared)); len(faults) > 0 {
		panic("api: the route table's approve list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	if faults := core.ApplyDelegationPolicy(routes, declared); len(faults) > 0 {
		panic("api: the route table's delegation list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	if faults := applyRefusalForms(routes, s.Registries()); len(faults) > 0 {
		panic("api: the route table's refusal forms are invalid: " + strings.Join(faults, "; "))
	}
	return routes, s.mountBrokerReplays(routes)
}

func applyRefusalForms(routes []core.ApiRoute, registries core.RouteRegistries) []string {
	var faults []string
	for index := range routes {
		route := &routes[index]
		if route.RefusalForm == 0 {
			route.RefusalForm = registries.Of(route.Ref.Module).Defaults.RefusalForm
		}
		if route.RefusalForm == core.RefusalProblem && !route.Decoded() {
			faults = append(faults, fmt.Sprintf("%s %s states the problem form, which only a row the rules of /api/v2 bind answers in",
				route.Method, route.Pattern))
		}
	}
	return faults
}

func (s *server) registeredRows() []core.RegisteredRow {
	registry := s.Registries().Api
	builders := registry.RowBuilders()
	rows := make([]core.RegisteredRow, 0, len(builders))
	for index, build := range builders {
		rows = append(rows, core.RegisteredRow{Row: build(s.Server), Ref: core.RouteRef{Module: registry.Module, Row: true, Index: index}})
	}
	slices.SortFunc(rows, func(left, right core.RegisteredRow) int { return core.ByRowPatternThenMethod(left.Row, right.Row) })
	return rows
}

func (s *server) routeRows() []core.RouteRow {
	refs := s.registeredRows()
	rows := make([]core.RouteRow, len(refs))
	for index, row := range refs {
		rows[index] = row.Row
	}
	return rows
}

func (s *server) bound(handler func(*core.Server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { handler(s.Server, w, r) }
}

func routeIndexEntries(routes []core.ApiRoute) []core.RouteIndexEntry {
	entries := make([]core.RouteIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = core.RouteIndexEntry{
			Method:      route.Method,
			Path:        route.Pattern,
			Auth:        callerRuleAuth(route.Caller),
			Scopes:      callerRuleScopes(route.Caller),
			Description: route.Description,
		}
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Path != entries[right].Path {
			return entries[left].Path < entries[right].Path
		}
		return entries[left].Method < entries[right].Method
	})
	return entries
}

type routeIndex struct {
	Docs   string                 `json:"docs"`
	Routes []core.RouteIndexEntry `json:"routes"`
}

func routeIndexBody(entries []core.RouteIndexEntry) routeIndex {
	return routeIndex{Docs: routeIndexDocs, Routes: entries}
}

func (s *server) getRouteIndex(w http.ResponseWriter, _ *http.Request) {
	core.WriteJSON(w, http.StatusOK, routeIndexBody(s.RouteIndex))
}
