package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// WriteScope is routing.WriteScope: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type WriteScope = routing.WriteScope

// ScopeProject is routing.ScopeProject: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ScopeProject = routing.ScopeProject

// ScopeSession is routing.ScopeSession: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ScopeSession = routing.ScopeSession

// ScopeDeployment is routing.ScopeDeployment: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ScopeDeployment = routing.ScopeDeployment

// ScopeProjectInBody is routing.ScopeProjectInBody: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ScopeProjectInBody = routing.ScopeProjectInBody

// ScopeNoWrite is routing.ScopeNoWrite: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ScopeNoWrite = routing.ScopeNoWrite

// IDRoute is routing.IDRoute: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type IDRoute = routing.IDRoute

func resolves(route IDRoute) bool { return route.Kind != "" || route.Blocks }

func hasIDWildcard(pattern string) bool {
	return strings.Contains(pattern, "{id}") || strings.Contains(pattern, "{block_id}")
}

func undecidedIDRoutes(routes []apiRoute) []string {
	var undecided []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		entry := route.IDs
		source := "its ID"
		if route.columns {
			source = "its IDs column"
		}
		if !hasIDWildcard(route.Pattern) {
			if entry != nil {
				undecided = append(undecided, name+": "+source+" says what an id names there, and its pattern carries no id")
			}
			continue
		}
		switch {
		case entry == nil && route.columns:
			undecided = append(undecided, name+": its IDs column says neither what its id names nor why no prefix is resolved there")
		case entry == nil:
			undecided = append(undecided, name+": it states no ID, which says neither what its id names nor why no prefix is resolved there")
		case resolves(*entry) && entry.Reason != "":
			undecided = append(undecided, name+": "+source+" names a kind to resolve and a reason not to")
		case !resolves(*entry) && strings.TrimSpace(entry.Reason) == "":
			undecided = append(undecided, name+": "+source+" resolves no prefix there and gives no reason")
		case entry.Kind != "" && entry.NotFound.IsZero() && !entry.NoNotFound:
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.NoNotFound && !entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" says the route answers no 404 for an id it does not hold and names one anyway")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero() || entry.NoNotFound):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

// Scopes is routing.Scopes: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Scopes = routing.Scopes

var (
	v2PersonScope  = routeScopeSet{model.ScopePerson}
	v2SettlesScope = routeScopeSet{model.ScopePerson, model.ScopeApprove}
	settingsScope  = routeScopeSet{model.ScopeSettings}
)

// ScopeRule is routing.ScopeRule: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type ScopeRule = routing.ScopeRule

// NoScopeRule is routing.NoScopeRule: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const NoScopeRule = routing.NoScopeRule

// ControllerRule is routing.ControllerRule: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ControllerRule = routing.ControllerRule

type routeDecl struct {
	Method      string
	Pattern     string
	Sight       sightClass
	Description string
	Handler     func(*server, http.ResponseWriter, *http.Request)

	VariesOnAsks bool

	Caller callerRule

	Successor successor

	TestHook bool

	WriteClass writeScope

	WritesContent bool

	ID *idRoute

	ResolvesQueryIDPrefix bool

	Read readEntry

	ResultsScope bool
	Judge        *JudgeAdmission

	DeploysScope bool

	ProjectOf        projectPath
	TargetsPathIssue bool

	CreatesCredential bool

	ApproveOnly         bool
	ApproveState        string
	ApproveApprovalAsks bool

	Delegation      delegationWrite
	DelegationState string
	DelegationRead  bool

	Shape routeShape

	HandlerKey HandlerKey

	BodyLimit         routeBodyLimit
	Replay            func(*server) keyedReplay
	Resumes           bool
	RefuseKey         func(s *server, w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage)
	Reread            keyedReread
	AnswerHoldsSecret bool

	StatusChangeForm    bool
	AnswersLatency      bool
	RefusesClosedOwner  bool
	AbsentFields        []asof.AbsentField
	Freshness           Freshness
	Deadline            Deadline
	DecisionBlockExempt string
	GoingExempt         string
}

var routeDescriptionNumbers = message.NewPrinter(language.English)

func wholeDurationUnits(d, unit time.Duration) int {
	if d%unit != 0 {
		panic(fmt.Sprintf("route description: %s is not a whole number of %s units", d, unit))
	}
	return int(d / unit)
}

func countInWords(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return countWord(n) + " " + unit
}

func countWord(n int) string {
	words := [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}

func intervalInWords(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return countInWords(n, unit)
}

func countAsFrequency(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return countInWords(n, "time")
	}
}

var declaredRoutesByName = sync.OnceValue(func() map[string]*routeDecl {
	return indexRouteDeclarations(packageRegistries().declarations())
})

func indexRouteDeclarations(routes []routeDecl) map[string]*routeDecl {
	index := make(map[string]*routeDecl, len(routes))
	for i := range routes {
		route := &routes[i]
		name := route.Method + " " + route.Pattern
		if _, exists := index[name]; !exists {
			index[name] = route
		}
	}
	return index
}

func declaredRoute(name string) (routeDecl, bool) {
	if route := declaredRoutesByName()[name]; route != nil {
		return *route, true
	}
	return routeDecl{}, false
}

// the limited-token gate (refuseLimitedToken); it does not refuse one of those routes without the
func readClassRefusals(routes []apiRoute) []string {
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
			if entry != (readEntry{}) {
				refused = append(refused, name+": a route that is not a GET states a read class, and a write is no read")
			}
			continue
		}
		switch {
		case entry.Writes == ReadWritesUnset:
			refused = append(refused, name+": a GET route stating no read class")
		case entry.Writes != readWritesNothing && entry.Writes != readWritesState:
			refused = append(refused, name+": its read class is "+strconv.Itoa(int(entry.Writes))+", which is neither readWritesNothing nor readWritesState")
		case entry.Writes == readWritesState && strings.TrimSpace(entry.WriteNote) == "":
			refused = append(refused, name+": a GET that writes (readWritesState) stating no WriteNote naming what it writes")
		}
		switch entry.AsOf {
		case asOfAnswers, asOfNoHistory:
		case asOfCaller:
			if !asOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+asOfCallerRow+" and "+asOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case asOfMemberReads:
			if !asOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+asOfMemberReadsRow+" and "+asOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
			}
		case asOfUnset:
			refused = append(refused, name+": a GET route whose read class leaves AsOf unset")
		default:
			refused = append(refused, name+": its read class's AsOf is "+strconv.Itoa(int(entry.AsOf))+", which is neither asOfAnswers, asOfNoHistory, asOfCaller nor asOfMemberReads")
		}
		switch {
		case entry.AsOf == asOfAnswers && strings.TrimSpace(entry.AtACut) == "":
			refused = append(refused, name+": a route of kind asOfAnswers whose read class has no AtACut saying what it answers at a cut")
		case entry.AsOf != asOfAnswers && entry.AtACut != "":
			refused = append(refused, name+": its read class has an AtACut, and the route is not of kind asOfAnswers")
		}
	}
	sort.Strings(refused)
	return refused
}

type routeIndexEntry struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	Auth        string   `json:"auth"`
	Scopes      []string `json:"scopes,omitempty"`
	Description string   `json:"description"`
}

const routeIndexDocs = "skills/using-dispatch/SKILL.md"

func searchRefusalDescription() string {
	return fmt.Sprintf("Each keyword and meaning statement has a %s time limit. ", searchStatementBound) +
		fmt.Sprintf("After a meaning statement times out, a single bounded keyword read can return hits with degraded=%s. ", contracts.SearchDegradedMeaningTimeout) +
		"Otherwise a statement timeout returns 503 SEARCH_TIMEOUT: the search did not finish, so its result is unknown, and it is not an empty result; a narrower query may finish inside the bound. " +
		fmt.Sprintf("A search that finds every meaning slot held waits up to %s for one; if none comes free it searches by keywords alone and returns hits with degraded=%s, as when no query embedding came back, ", meaningSlotWait, contracts.SearchDegradedEmbedderUnavailable) +
		fmt.Sprintf("or 503 SEARCH_BUSY with Retry-After: %d where that keyword search found nothing, since its meaning half never ran and its result is unknown. ", searchBusyRetryAfterSeconds) +
		fmt.Sprintf("While the table's search indexes are still being built after a deploy, which can take over an hour at production's size, a search of the present answers from the indexes that are built and returns its hits with degraded=%s, unless its meaning half already marked them: its keywords may then miss the items of a kind whose index is not built yet, the title list, the exact count or the ranking across kinds. ", contracts.SearchDegradedIndexesBuilding) +
		"A q Postgres's query parser cannot hold, more than about 30 dashes before one word, returns 400 INVALID_QUERY."
}

func searchOwnWindowBudgetDescription() string {
	return fmt.Sprintf("Until comments and documents have vector indexes of their own, a meaning search of the present, the related-item check's included, finds them by their words only: it takes the comments and documents its keyword arms keep in keyword order, each kind apart, and ranks each whose windows the reader may see, with every earlier one's of its kind, fit within its kind's budget - %d document windows, %d comment windows - with the cosine of its own nearest window the reader may see, and its hit names that window's block (block_id); the first of a kind that does not fit, and every later one of the same kind, ranks on its words alone and names none, whatever the offset and limit are, so a document that does not fit stops no comment's term. A window over a block the reader may not see counts for nothing.",
		searchOwnWindowDocumentWindows, searchOwnWindowCommentWindows)
}

const searchKeywordRankDescription = "by BM25, or, where the database does not hold the extension pg_textsearch or is still moving to BM25, by how many of the query's words each item holds, then by Postgres's own rank, then the newest first,"

func searchDescription(declares string) string {
	return fmt.Sprintf("Full-text search ?q= across issues, documents, asks, comments, and messages, within ?project= when given: every match ranked on one list across the kinds, the keyword list ranked %s and the meaning list by cosine similarity, fused by the reciprocal of each hit's place in each list, one page of ?limit= (1-50, default 20) from ?offset=, with total, how many items match: the items that hold a word the query ranks by and meet the conditions it writes, or, where it ranks by no word (the -ferry), the items that meet its conditions, each under every narrowing of the search and the reader's visibility, counted up to %d (a q with neither counts none), and the reachable hits that count leaves out, an issue named by key or a meaning hit, so total may exceed the cap (total_capped says the count stopped at its cap, so more match), and reachable, how many the pages can reach (each list's best %d of each kind, and each issue added above its own document). A search at a past time (as_of) counts with no cap and ranks by its own statements: each kind's keyword leg by its length-normalised rank, and the issue, ask and message meaning legs' cosine weighted onto that scale. A search of the present, ?keywords_only=true too, ranks an issue directly above the highest-ranked of its own documents that are hits, unless it already ranks higher, and, where the server sets DISPATCH_SEARCH_ADDED_ISSUES=on (off by default), adds there, as a row of kind issue, an issue that is not itself a hit, where the issue meets ?status=, ?author= and ?updated_since= and q writes no \"phrase\", -word or OR, since the issue's own text is not read to test it against them; where one or more of those documents are on the page, the issue's snippet is the matched passage of the highest-ranked of them on the page, not its title. A comment's, a message's and an ask's hit carries author, the actor that wrote it. ?kind= names one of issue, document, comment, ask and message and is repeated for each kind wanted: those kinds alone are ranked, counted and paged, and with no kind named every kind is. A q that is one issue key in any form a person writes it - CORE-1042, core-1042, CORE 1042, CORE1042, or the number alone, which names that issue of the project the number is read in, or of every project at once, all of them then heading the list in project order - puts that issue first. The number is read in ?project= when the search is narrowed to one, and otherwise in ?number_project=, the project of the page the search was made from: that parameter narrows nothing at all, so a search carrying it answers every project's rows, and a request naming both reads the number in the ?project= it filters by. A q of plain words matches an item holding any of them, and BM25, where it ranks the answer, weighs a rare word above a common one. A q that writes a \"phrase\", a -word or OR matches what Postgres's websearch_to_tsquery matches: OR, in capitals, offers what stands on either side of it as alternatives, and an or in any other case is a word, as in a sentence, the words and phrases written side by side without OR are required together, and each -word and -\"phrase\" is excluded. At a past time the keyword legs read every q so, one of plain words too, which there requires each of its words, and the meaning legs hold their hits to none of q's words. The answer's query {operators, broadened} names the forms it read. Where such a q's conditions leave out every item the search of the present keeps, it reads q's words again as plain words, in half of what the first read left of the bound: any of them matches, no phrase, OR or -word holds an item back, an excluded word ranks nothing, and where that read finds items the answer, ranked, counted and cut into snippets as a q of those words is, says broadened true. broadened is false in every other answer: where that read finds nothing, where it runs out of its time (the search then answers as it would have without it), and at a past time. ?status=, ?author= and ?updated_since= narrow every leg of the search beside ?project=: the status of the issue a row belongs to (a row with no issue, such as a project document, matches none), the actor id that wrote the item a row names (a person's login or a session id; an issue's and a document's is their creator), and the RFC3339 time at or after which that item was last written. The answer's filters echoes those four and never ?number_project=, which narrowed nothing. ?keywords_only=true runs the keyword leg alone and makes no embedding call, whatever embedder the deployment configured; its answer is not stamped degraded, because nothing is unavailable - the caller asked for the words alone. The command bar sends it on every keystroke, so a person typing waits on no model call and no reader of this route should take the bar's type-ahead for the hybrid path. A request leaving it out also searches by meaning wherever an embedder is configured, except for the past-time comment and document searches described below. %s A search of the present whose ?kind= names only comments, documents or both takes a meaning slot only if one is free, and with none answers by keywords alone, unmarked. A search at a past time finds comments and documents by their words alone. Their hits at a past time have no own-window meaning score and no block_id. A search at a past time whose ?kind= names only comments, documents or both runs its keyword statement alone. It takes no meaning slot, makes no embedding call and answers with no degraded marker, even where no embedder is configured. Issues, asks and messages at a past time still match by their words and by meaning. %s A q under 2 characters that is not a single ASCII digit, or a kind outside those five, is 400 INVALID_QUERY. A q over %d characters is 400 CAP_EXCEEDED, a project or number_project that is not a project key 400 INVALID_PROJECT or INVALID_NUMBER_PROJECT, a repeated, blank or unreadable status, author or updated_since 400 INVALID_STATUS, INVALID_AUTHOR or INVALID_UPDATED_SINCE, and a keywords_only that is neither true nor false 400 INVALID_KEYWORDS_ONLY. %s",
		searchKeywordRankDescription, contracts.SearchTotalCap, contracts.SearchKindDepth, searchOwnWindowBudgetDescription(), declares, contracts.SearchQueryMax, searchRefusalDescription()) +
		" Only items of the projects the caller's credential may read now match at all, at a past time too: an item of a project it may not read is in no page, no total and no ranking, so the answer is the one it would be were that project never written."
}

const searchDeclaresFour = "This route declares ?q=, ?project=, ?limit= and ?offset= alone, and GET /api/v1/search/results declares all ten and as_of: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= there, because a build released before those five answers this route 200 with the member dropped, which is unnarrowed rows under the filters a person chose, where it answers that path 404 no route. ?kind= is younger than that path, so a build serving it but released before ?kind= answers either route 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for: sending ?kind= there buys no refusal, and a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) there too. This route still reads all ten and as_of, so a page served by an earlier release that sends one of the six here is still answered narrowed."

const searchDeclaresTen = "This route declares all ten members and as_of, and answers exactly what GET /api/v1/search answers, from the same handler: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= here, because a build released before those five answers this path 404 no route, where it answers GET /api/v1/search 200 with the member dropped, which is unnarrowed rows under the filters a person chose. ?kind= is younger than this path, so a build serving it but released before ?kind= answers both routes 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for; a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) here too. GET /api/v1/search still reads all ten and as_of, so a page served by an earlier release that sends one of the six there is still answered narrowed."

const commentPartiesDescription = "A comment delivers dispatch://agent/<session id> and dispatch://role/<token> references outside code to the named sessions and roles. Delivery is btw, aside or steer (the default). An inline [@Name](dispatch://person/<login>) link outside code or a person:<login> target adds the thread to the named person's Inbox if they can read its project and did not write the comment. A person citation without @ does not notify anyone. The response's people field lists the people reached. People do not count toward the limit of 10 session and role targets. A malformed target or an explicit person target whose login has never signed in is refused with 400 MENTION_INPUT."

const unsettledText = "unsettled is true when the markdown answered equals no stored version's markdown: the " +
	"document holds edits no version holds yet, or its newest version was rendered by an older build; version is " +
	"then the newest version, not the version of this text"

const resultLineMarksText = "The line marks each run of consecutive dropped words with one … in its place."

func goingCatalogueDescription() string {
	return fmt.Sprintf("The catalogue of operations an agent may propose on Dispatch's graph: every tool spec agents operate Dispatch with that writes but %s, each carried whole - its own name, its own description, the arguments it takes with an example call, the rows of this table it writes, and the graph relations its verbs write. It leaves them out on purpose: %s. The catalogue is a list read whole, so the route takes no query and serves no page. An action the catalogue does not hold is no action at all: nothing serves it.",
		goingToolsLeftOutNames(), goingToolsLeftOutReasons())
}

func replyQuoteDescription(field, code string) string {
	return fmt.Sprintf("Beside %[1]s, quote and occurrence name the words of that block the reply quotes: quote is a run of characters of the block's plain text, its text runs joined with no markdown marks and no heading marker, and occurrence is which match of quote in that one block it is, counted from 0 with overlapping matches counted (0 where none is sent and the block holds quote once); the reply stores both. An occurrence without quote, a quote without %[1]s, an empty quote and an occurrence below 0 are each 400 %[2]s, naming the field. A quote the block's text does not hold, or an occurrence past its last match, is 404 TARGET_NOT_FOUND, and a quote it holds more than once with no occurrence is 409 TARGET_AMBIGUOUS.",
		field, code)
}

func blockIndexOwedDescription(what, naming string) string {
	return fmt.Sprintf("%s of a document whose block index is owed - its newest version is not indexed - is 409 BLOCK_INDEX_OWED with Retry-After: %d, naming %s",
		what, blockIndexOwedRetryAfter, naming)
}

const blockIndexOwedResolved = "the document and that version, but for a decision or a reading whose node the store holds, not gone, and the caller may see, which answers that node: a write of more than 2,000 blocks states one for each decision and reading its version holds. A block the caller may not see, of a document the caller may see, is that 409, as a block the document does not hold is, and once the document is indexed both answer as a block nobody holds"

func referenceBlockIndexOwedDescription() string {
	return blockIndexOwedDescription("An unpinned reference to a block", blockIndexOwedResolved) +
		". A decision or a reading the owed version does not hold is that 409 as well, though its node stands: a write that runs no typed-node pass, an older build's among them, leaves the nodes an earlier version stated. A decision or a reading that answers carries its text as the owed version holds it and the last change the index records for it when it indexes that version, but for one whose text only another renderer version's respelling moved, whose last change answers the owed version while the index is owed. " +
		"Such a decision or reading that a moved_to reaches answers the same."
}

func threadPageDescription(entries, filters string) string {
	return fmt.Sprintf("?order=activity answers one page of the issue's threads in place of the list, {threads, before, remaining}: the thread with the newest last activity first, and of two with the same last activity the one with the larger id first. %[3]s A row's last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and written in UTC with six fractional digits; a deleted entry counts and an edit does not. ?limit= is how many threads a page holds at most, an integer from 1 to %[1]d, and %[2]d without it. before is the position of the page's last thread, <last_activity_at>,<id>, and null when no thread follows; ?before= with that value answers the threads that follow the position, in the same order, and a thread written in during a walk moves above it. remaining is the exact number of threads that follow the page under the same filters, counted in the same read, and is 0 only when before is null. ?author= keeps the threads that hold an entry that actor wrote: a person's login, matched with no regard to case, or a session id, matched exactly; remaining counts under it. %[4]s Without ?order= the route answers its list. Each refusal is 400 INVALID_QUERY, names the parameter and the values it takes, and answers no thread: ?limit=, ?before=, ?author= or ?person= without ?order=activity, an order other than activity, a limit that is not an integer from 1 to %[1]d, a before that is not a position this API wrote, an empty author, a person value the route does not take, and any of order, limit, before, author and person given twice.",
		contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit, entries, filters)
}

// routes is every route of the server: the operations of modules that the composition holds, and
// each row of package api's table whose route no operation serves. An operation that serves a row's
// route holds the row's reference (apiRoute.replaces).
func (s *server) routes() []apiRoute {
	operations := composedOperations(s.deps.Routes)
	served := make(map[string]int, len(operations))
	for index, operation := range operations {
		served[operation.Method+" "+operation.Pattern] = index
	}
	table := slices.DeleteFunc(s.tableRoutes(), func(row apiRoute) bool {
		index, moved := served[row.Method+" "+row.Pattern]
		if moved {
			operations[index].replaces = row.ref
		}
		return moved
	})
	routes := append(table, operations...)
	if faults := stampRoutes(routes, s.deps.routeRegistries().sortedDeclarations()); len(faults) > 0 {
		panic(strings.Join(faults, "; "))
	}
	return routes
}

func (s *server) tableRoutes() []apiRoute {
	declared := s.deps.routeRegistries().sortedDeclarations()
	rows := s.registeredRows()
	size := 2 * len(rows)
	for index := range declared {
		switch {
		case !declared[index].decl.TestHook:
			size++
		case s.deps.TestHooksEnabled:
			size += 2
		}
	}
	routes := make([]apiRoute, 0, size)
	for _, declaration := range declared {
		switch {
		case !declaration.decl.TestHook:
			route := v1Route(s, declaration.decl)
			route.ref = declaration.ref
			routes = append(routes, route)
		case s.deps.TestHooksEnabled:
			for _, route := range testHookRoutes(s, declaration.decl) {
				route.ref = declaration.ref
				routes = append(routes, route)
			}
		}
	}
	for _, row := range rows {
		for _, route := range mountRow(row.row) {
			route.ref = row.ref
			routes = append(routes, route)
		}
	}
	return routes
}

// stampRoutes gives each route of routes what other routes and the declarations of declared decide
// for it: that it stores nothing, the sentences its class adds to its description, the approve
// policy and the delegation policy. A /api/v1 declaration decides the two policies for its /api/v2
// successor, which can be a module's operation, so routes is a server's whole list. It answers why
// a policy could not be given.
func stampRoutes(routes []apiRoute, declared []registeredDecl) []string {
	computations := map[string]bool{}
	for _, route := range routes {
		if route.columns && route.Version == apiV2 && route.Kind == kindComputation {
			computations[route.Method+" "+strings.TrimPrefix(route.Pattern, versionPrefix(apiV2))] = true
		}
	}
	for index, route := range routes {
		routes[index].storesNothing = route.Kind == kindComputation ||
			(!route.columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		if route.Sight == sightProjectSettings {
			routes[index].Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER and changes nothing."
		}
		if !route.decoded() {
			routes[index].Description += AsOfDescription(route.Read, route.AbsentFields)
		}
		if callerRuleAlternative(route.Caller) == controllerRule {
			routes[index].Description += controllerRuleText
		}
	}
	if faults := applyApprovePolicy(routes, approveList(declared)); len(faults) > 0 {
		return []string{"api: the route table's approve list is an invalid mapping: " + strings.Join(faults, "; ")}
	}
	if faults := applyDelegationPolicy(routes, declared); len(faults) > 0 {
		return []string{"api: the route table's delegation list is an invalid mapping: " + strings.Join(faults, "; ")}
	}
	return nil
}

type registeredDecl struct {
	decl routeDecl
	ref  RouteRef
}

type registeredRow struct {
	row routeRow
	ref RouteRef
}

func (pair routeRegistries) sortedDeclarations() []registeredDecl {
	var declared []registeredDecl
	for _, registry := range []*routeRegistry{pair.api, pair.v1Legacy} {
		for index, decl := range registry.declarations() {
			declared = append(declared, registeredDecl{decl: decl, ref: RouteRef{module: registry.module, index: index}})
		}
	}
	slices.SortFunc(declared, func(left, right registeredDecl) int { return byPatternThenMethod(left.decl, right.decl) })
	return declared
}

func (s *server) registeredRows() []registeredRow {
	registry := s.deps.routeRegistries().api
	builders := registry.rowBuilders()
	rows := make([]registeredRow, 0, len(builders))
	for index, build := range builders {
		rows = append(rows, registeredRow{row: build(s), ref: RouteRef{module: registry.module, row: true, index: index}})
	}
	slices.SortFunc(rows, func(left, right registeredRow) int { return byRowPatternThenMethod(left.row, right.row) })
	return rows
}

func (s *server) routeRows() []routeRow {
	refs := s.registeredRows()
	rows := make([]routeRow, len(refs))
	for index, row := range refs {
		rows[index] = row.row
	}
	return rows
}

func patternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod string) int {
	return cmp.Or(strings.Compare(leftPattern, rightPattern), strings.Compare(leftMethod, rightMethod))
}

func byPatternThenMethod(left, right routeDecl) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func byRowPatternThenMethod(left, right routeRow) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func (s *server) bound(handler func(*server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) }
}

func routeIndexEntries(routes []apiRoute) []routeIndexEntry {
	entries := make([]routeIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = routeIndexEntry{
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
	Docs   string            `json:"docs"`
	Routes []routeIndexEntry `json:"routes"`
}

func routeIndexBody(entries []routeIndexEntry) routeIndex {
	return routeIndex{Docs: routeIndexDocs, Routes: entries}
}

func (s *server) getRouteIndex(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, routeIndexBody(s.routeIndex))
}
