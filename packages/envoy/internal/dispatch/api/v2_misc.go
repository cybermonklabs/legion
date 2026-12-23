package api

// v2_misc.go is the routes of /api/v2 (R1 of dispatch://INFRA-4071/spec):
// the agents and what people wrote to one of them, the block links, the reference targets (the
// row #4178 added) and the block schema, search
// and its coverage, the going actions and requests, the limits, the users, the dashboard builds,
// the session groups, one deploy run, the markdown round trip and the CI reconcile passes.
// A list answers the envelope; a report, bytes, a stream and one object
// answer none (R1.4's departure). The {id} of a session group answers SESSION_GROUP_NOT_FOUND, of a
// going request GOING_REQUEST_NOT_FOUND and of a deploy run DEPLOY_RUN_NOT_FOUND (R7);
// {session_id} keeps the answer /api/v1 gives it (R7). A deploy run's id is GitHub's and its
// repository the deployment's, which is why its route is GET /api/v2/deploy-runs/{id} and no
// project's.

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
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

// The refusals of the objects a route of this file names in its path (dispatch://INFRA-4071/spec
// R7).
var (
	sessionGroupMissingRefusal = apicode.Refusal{Condition: apicode.SessionGroupMissing, Code: apicode.SessionGroupNotFound}
	goingRequestMissingRefusal = apicode.Refusal{Condition: apicode.GoingRequestMissing, Code: apicode.GoingRequestNotFound}
	deployRunMissingRefusal    = apicode.Refusal{Condition: apicode.DeployRunMissing, Code: apicode.DeployRunNotFound}
	runIDMalformedRefusal      = apicode.Refusal{Condition: apicode.RunIDMalformed, Code: apicode.RunIDInput}
)

// The refusals of what a search, a going request and a session group write name.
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
	sessionGroupInvalidRefusal      = apicode.Refusal{Condition: apicode.SessionGroupInvalid, Code: apicode.SessionGroupInput}
	sessionAlreadyGroupedRefusal    = apicode.Refusal{Condition: apicode.SessionAlreadyGrouped, Code: apicode.SessionInGroup}
	sessionGroupNameHeldRefusal     = apicode.Refusal{Condition: apicode.SessionGroupNameHeld, Code: apicode.SessionGroupNameTaken}
	sessionGroupNameTitledRefusal   = apicode.Refusal{Condition: apicode.SessionGroupNameTitled, Code: apicode.SessionGroupNameIsSessionTitle}
)

// sessionGroupWriteRefusals are the refusals of a session group's create and of its edit, which
// write a group's name and sessions alike (createDeliverySessionGroupFrom,
// updateDeliverySessionGroupFrom), after more, the route's own.
func sessionGroupWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, sessionGroupInvalidRefusal, sessionAlreadyGroupedRefusal, sessionGroupNameHeldRefusal, sessionGroupNameTitledRefusal)
}

// deliveryUnconfiguredRefusal is the refusal of a route that reads the deployment's delivery
// settings (deliverySettings) on a Dispatch that holds none.
var deliveryUnconfiguredRefusal = apicode.Refusal{Condition: apicode.DeliveryUnconfigured, Code: apicode.DeliveryNotConfigured}

// sessionGroupText is what the session-group writes say of a group and of who may write
// one.
const sessionGroupText = "The Delivery page " +
	"shows it as the Parent agent of every pull request whose first session it holds. Any signed-in person or " +
	"agent writes one, a bearer naming its session in actor, and no event is appended; a credential scoped to " +
	"one project is refused, since a group belongs to none."

func v2SessionGroupIDs() *idRoute { return &idRoute{Reason: "a Delivery session group id"} }

// agentsV2Query is GET /api/v2/agents's query: one page, and the positions it is read between.
type agentsV2Query struct {
	pageQuery
	// After keeps the sessions that follow this position in the list's order, and Before the
	// nearest ones that precede it: each `<RFC3339 time>,<session id>`, read by readAgentPosition
	// rather than by the decoder, so one that is no position is the log's own refusal,
	// POSITION_INVALID, naming the field.
	After  *string `query:"after"`
	Before *string `query:"before"`
}

// lastSeenPosition is GET /api/v2/agents' position: a session's last_seen, and its id to break a
// tie between two sessions of one heartbeat, as agent_roster_last_seen_session orders them. A
// heartbeat moves a session in the list, so its rows move, and the decoder refuses an offset above
// 0 naming after: a read at one checks the heap for every session before its page
// (agentsPageStatement).
var lastSeenPosition = positionField{Field: "last_seen,session_id", Type: positionTimeAndID, Moves: true}

// agentPosition is one position of GET /api/v2/agents: a session's last_seen, in epoch
// milliseconds as the listener answers it and agent_roster holds it, and its id.
type agentPosition struct {
	lastSeen  int64
	sessionID string
}

// readAgentPosition reads the position the parameter name gives, raw, `<RFC3339 time>,<session
// id>`, nil where the parameter gives none: the time a session's last_seen, read to the
// millisecond, which is all last_seen holds, and the session id all that follows the first comma,
// which no RFC3339 time holds. One that is not is 400 POSITION_INVALID naming the parameter and
// the two fields (R5).
func readAgentPosition(name string, raw *string) (*agentPosition, error) {
	if raw == nil {
		return nil, nil
	}
	at, id, found := strings.Cut(*raw, ",")
	when, err := time.Parse(time.RFC3339Nano, at)
	if !found || err != nil {
		return nil, errorf(apicode.PositionInvalid,
			"%s reads the agents' %s, an RFC3339 time and a session id joined by a comma; %q is none", name, lastSeenPosition.Field, *raw)
	}
	return &agentPosition{lastSeen: when.UnixMilli(), sessionID: id}, nil
}

// agentRosterNotStoredRefusal is GET /api/v2/agents' refusal of a page whose request accepted a
// listener answer the database did not store (listAgentsV2): 503 DATABASE_UNAVAILABLE with a
// Retry-After, never a page of an older roster.
var agentRosterNotStoredRefusal = apicode.Refusal{Condition: apicode.AgentRosterNotStored, Code: apicode.DatabaseUnavailable}

// agentRosterNotStoredRetryAfter is that refusal's Retry-After, in whole seconds: the age at which
// the stored roster goes stale and the next read asks the listener and stores its answer again.
const agentRosterNotStoredRetryAfter = int(routeRosterTTL / time.Second)

// agentsPageStatement is one page of GET /api/v2/agents in one statement, which answers one row
// whatever the page holds: the sent_at of the roster agent_roster holds and the number of its
// sessions (agent_roster_state, both null before any answer is kept), and each session of the
// page, at most $1, in the agents list's order, the newest heartbeat first, then the session id
// byte for byte, with its state and its kept counts (agent_activity, migration 20261218171501);
// an empty page answers that one row with no session. One statement reads all of it in one
// snapshot, so the total, the page and the sent_at they are checked against are of one stored
// roster.
//
// The page's ids come from agent_roster_last_seen_session alone, read as ranges, each a
// condition on r the index both starts its read from and ends it at, in order: the list's, or
// its reverse for a page that ends at a before alone. Each range is an index-only read of at
// most what the ranges ahead of it left of $1, materialized so its rows are counted without being
// read again, so a range past a full page is not read at all. Only those ids' rows are read, each
// by agent_roster's primary key, as is each one's agent_activity row. A store of the roster
// updates last_seen, an indexed column, so no update is HOT and each clears the all-visible bit
// of its row's page until a vacuum, and an index-only read checks the heap for each entry it
// passes on such a page. So a page reads its own rows of either table and, of the index, its own
// entries, wherever its position is and however many sessions share its position's last_seen; an
// offset would pass, and check in the heap, every entry before the page. Each primary-key read
// is a lateral subquery fenced with `offset 0`, so the planner probes the key for each id of the
// page rather than reading either table whole to join it, on the plan made for the binds and on
// the generic one. The total is read from agent_roster_state's one row, which agent_roster_keep
// writes in the statement that writes the rows, where a count over agent_roster would read the
// heap of every row.
func agentsPageStatement(order string, ranges ...string) string {
	reads := make([]string, len(ranges))
	page := make([]string, len(ranges))
	left := "$1::bigint"
	for index, condition := range ranges {
		name := fmt.Sprintf("range%d", index+1)
		where := ""
		if condition != "" {
			where = "where " + condition
		}
		reads[index] = name + ` as materialized (
		select r.session_id, r.last_seen from agent_roster r ` + where + `
		order by ` + order + `
		limit ` + left + `
	)`
		page[index] = `select session_id, last_seen from ` + name
		left += ` - (select count(*) from ` + name + `)`
	}
	return `
	with ` + strings.Join(reads, `,
	`) + `
	select kept.sent_at, coalesce(kept.sessions, 0), listed.session, coalesce(listed.state, ''),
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

// The orders a page's ids are read in: the list's, and its reverse, which reads the nearest rows
// before a before alone, ordered again as the list is once read.
const (
	agentsListOrder    = `r.last_seen desc, r.session_id collate "C"`
	agentsReverseOrder = `r.last_seen, r.session_id collate "C" desc`
)

// The page statements of GET /api/v2/agents, one for each set of positions a request names: the
// first page; after a position ($2 and $3); before one ($2 and $3); and between the two ($2 and $3
// after, $4 and $5 before). The index holds last_seen descending and the session id ascending, so
// no one comparison of the pair bounds a read of it, and a bound on last_seen alone leaves the
// sessions of the position's last_seen on its near side to be read and dropped by a filter, which
// is every session where they all share one. So a position's ranges are the sessions of its own
// last_seen past its session id, then the last_seen values past its own. Between two positions,
// which ranges hold rows depends on the binds alone: where both name one last_seen, its sessions
// between the two ids; where the after position's is newer, its sessions past the after id, the
// last_seen values between the two, and the before position's sessions short of its id. A
// comparison of the binds in a range's condition names no column, so a plan checks it once, before
// the range's read, and a range it does not hold is not read.
var (
	agentsFirstPage = agentsPageStatement(agentsListOrder, "")
	agentsPageAfter = agentsPageStatement(agentsListOrder,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text`,
		`r.last_seen < $2::bigint`)
	agentsPageBefore = agentsPageStatement(agentsReverseOrder,
		`r.last_seen = $2::bigint and r.session_id collate "C" < $3::text`,
		`r.last_seen > $2::bigint`)
	agentsPageBetween = agentsPageStatement(agentsListOrder,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and r.session_id collate "C" < $5::text and $2::bigint = $4::bigint`,
		`r.last_seen = $2::bigint and r.session_id collate "C" > $3::text and $2::bigint > $4::bigint`,
		`r.last_seen < $2::bigint and r.last_seen > $4::bigint`,
		`r.last_seen = $4::bigint and r.session_id collate "C" < $5::text and $2::bigint > $4::bigint`)
)

// pageOfAgents is the statement of a page of GET /api/v2/agents of at most limit sessions between
// after and before, each nil where the request names none, and its binds.
func pageOfAgents(limit int, after, before *agentPosition) (string, []any) {
	switch {
	case after != nil && before != nil:
		return agentsPageBetween, []any{limit, after.lastSeen, after.sessionID, before.lastSeen, before.sessionID}
	case after != nil:
		return agentsPageAfter, []any{limit, after.lastSeen, after.sessionID}
	case before != nil:
		return agentsPageBefore, []any{limit, before.lastSeen, before.sessionID}
	}
	return agentsFirstPage, []any{limit}
}

// listAgentsV2 answers GET /api/v2/agents: one page of the sessions GET /api/v1/agents lists
// whole, in its order and with its rows byte for byte, read from its position in one statement
// over agent_roster, the rows the roster's store keeps (agentsPageStatement); the decoder has
// refused an offset above 0 (lastSeenPosition). The request first accepts a
// roster as /api/v1 does (agentsRoster: 503 for a silence or a refill), which says only whether
// the listener answered and which answer the request accepted; the page is never cut from it in
// Go. Each row is the session as the listener answered it, with the state agent_roster holds and
// host's fallback to machine_id (agentAnswerRow).
//
// The page is of the roster agent_roster holds, the newest answered roster stored, which is the
// one the request accepted or a newer one stored since. Where it is older, the roster the request
// accepted was not stored, since the database refused its write (storeRouteRoster), and the page
// is refused 503 DATABASE_UNAVAILABLE with a Retry-After (agentRosterNotStoredRefusal) rather than
// answered from a roster older than the request accepted, while /api/v1 lists that roster.
func (s *server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[agentsV2Query](r)
	after, err := readAgentPosition("after", query.After)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	before, err := readAgentPosition("before", query.Before)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	roster, ok := s.agentsRoster(w, r, true)
	if !ok {
		return
	}
	statement, binds := pageOfAgents(query.Limit, after, before)
	rows, err := s.deps.Store.Pool.Query(r.Context(), statement, binds...)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	defer rows.Close()
	var kept *time.Time
	var total int
	items := make([]agentResponse, 0, query.Limit)
	for rows.Next() {
		var session []byte
		var state string
		var activity agentActivity
		if err := rows.Scan(&kept, &total, &session, &state, &activity.openAsks, &activity.lastActivity); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("scan a page of agent_roster: %w", err))
			return
		}
		if session == nil {
			continue
		}
		var listed envoy.Session
		if err := json.Unmarshal(session, &listed); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("decode a session of agent_roster: %w", err))
			return
		}
		listed.State = state
		items = append(items, agentAnswerRow(listed, activity))
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a page of agent_roster: %w", err))
		return
	}
	if kept == nil || kept.Before(roster.sent) {
		refusal := errorf(apicode.DatabaseUnavailable,
			"the agent list the listener answered could not be stored; try again in a moment")
		refusal.retryAfter = agentRosterNotStoredRetryAfter
		s.writeHandlerError(w, r, refusal)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query.pageQuery))
}

// sessionAnswersV2Query is GET /api/v2/agents/{session_id}/answers's query: the window on at, the
// page, and the cap on the page's words.
type sessionAnswersV2Query struct {
	pageQuery
	From     *time.Time `query:"from"`
	To       *time.Time `query:"to"`
	MaxChars *int       `query:"max_chars" min:"1" max:"100000"`
	// CommandOutcomes includes failed accepted commands only for readers that can mark them.
	CommandOutcomes bool `query:"command_outcomes"`
}

// sessionAnswersV2 is GET /api/v2/agents/{session_id}/answers's answer: the envelope, beside the
// session and the window it was read over, to null where the request named none.
type sessionAnswersV2 struct {
	SessionID string     `json:"session_id"`
	From      time.Time  `json:"from"`
	To        *time.Time `json:"to"`
	page[displaymodel.SessionAnswerWithTrees]
}

// listSessionAnswersV2 answers GET /api/v2/agents/{session_id}/answers: the items GET
// /api/v1/agents/{session_id}/answers reads (sessionanswers.List), over [from, to), one page of
// them, the page cut at max_chars as /api/v1 cuts its whole list (sessionAnswersWithin).
func (s *server) listSessionAnswersV2(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[sessionAnswersV2Query](r)
	now := time.Now().UTC()
	from := now.Add(-sessionAnswersWindow)
	if query.From != nil {
		if from, err = sessionAnswersStart("from", *query.From, now); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if query.To != nil && !query.To.After(from) {
		writeError(w, r, apicode.InvalidQuery, "to must be after from")
		return
	}
	viewer, err := s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, err := sessionanswers.List(r.Context(), s.deps.Store.Pool, viewer, session, from, query.CommandOutcomes)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if query.To != nil {
		items = slices.DeleteFunc(items, func(item model.SessionAnswer) bool { return !item.At.Before(*query.To) })
	}
	paged := pageOf(items, query.pageQuery)
	if query.MaxChars != nil {
		paged.Items = sessionAnswersWithin(paged.Items, *query.MaxChars)
	}
	answer := sessionAnswersV2{SessionID: session, From: from, To: query.To, page: page[displaymodel.SessionAnswerWithTrees]{
		Items: displaymodel.SessionAnswersWithTrees(paged.Items), Total: paged.Total, Limit: paged.Limit, Offset: paged.Offset,
	}}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	shapeSessionAnswers(reader, answer.Items)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}

// blockLinksV2Query is GET /api/v2/block-links's query: the documents, and the page.
type blockLinksV2Query struct {
	pageQuery
	// From is the document whose blocks hold the links, as a dispatch:// reference.
	From string `query:"from"`
	// To is the document whose blocks the links reach.
	To string `query:"to"`
}

// blockLinksV2 is GET /api/v2/block-links's answer: the links in the envelope, the document
// nodes beside it.
type blockLinksV2 struct {
	From model.GraphNode `json:"from"`
	To   model.GraphNode `json:"to"`
	page[model.BlockLink]
}

// getBlockLinksV2 answers GET /api/v2/block-links: one page of the links GET /api/v1/block-links
// answers whole, a document that does not exist answered with its own 404.
func (s *server) getBlockLinksV2(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[blockLinksV2Query](r)
	documents, err := s.blockLinkDocuments(r.Context(), caller, [2]string{query.From, query.To}, apicode.ArtifactNotFound)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.deps.Store.Pool, caller.Recorded(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, blockLinksV2{From: documents[0], To: documents[1], page: pageOf(links, query.pageQuery)})
}

// referenceTargetsV2Query is GET /api/v2/reference-targets's query: the references to resolve,
// and the page of their members.
type referenceTargetsV2Query struct {
	pageQuery
	// Ref is one reference to resolve, given once per reference, at most referenceTargetsMax of
	// them; naming none is 400 INVALID_REFERENCE and naming more than the cap 400 CAP_EXCEEDED.
	// An item id or a block id written short in it is resolved in the scope the reference names.
	Ref []string `query:"ref"`
}

// listReferenceTargetsV2 answers GET /api/v2/reference-targets: one page of the members GET
// /api/v1/reference-targets answers whole (referenceTargets), read from the decoded query, under
// an ETag of its own. The trees are resolved before the tag is made, as the v1 read resolves them,
// because the tag hashes them.
func (s *server) listReferenceTargetsV2(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[referenceTargetsV2Query](r)
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	targets, err := s.referenceTargets(r.Context(), caller, caller.Recorded(), query.Ref, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	answer := pageOf(targets, query.pageQuery)
	if answerNotModified(w, r, referenceTargetsV2ETag(answer)) {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// referenceTargetsV2ETag is GET /api/v2/reference-targets's validator: the page's members, hashed
// as the v1 read hashes its whole answer (hashReferenceTargets), after the version and the
// page's bounds, so a page and the v1 answer of the same set never share a tag.
func referenceTargetsV2ETag(answer page[displaymodel.ReferenceTarget]) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ntotal=%d\nlimit=%d\noffset=%d\n", answer.Total, answer.Limit, answer.Offset)
	hashReferenceTargets(hash, answer.Items)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

// searchResultsV2Description is GET /api/v2/search-results's description.
var searchResultsV2Description = fmt.Sprintf("Full-text search q= across issues, documents, asks, comments and "+
	"messages: every match ranked on one list across the kinds, the keyword list ranked by BM25 and the meaning "+
	"list by cosine similarity, fused by the reciprocal of each hit's place in each list, with total, how many "+
	"items match: the items that hold a word q ranks by and meet the conditions it writes, or, where q ranks "+
	"by no word (the -ferry), the items that meet its conditions, each under every narrowing of the search and "+
	"the reader's visibility, counted up to %d (a q with neither counts none), and the reachable hits that "+
	"count leaves out, an issue named by key or a meaning hit, so total may exceed the cap (total_capped says "+
	"the count stopped at its cap, so more match), and reachable, how many the pages can reach "+
	"(each list's best %d of each kind). A comment's, a message's and an ask's hit carries author, "+
	"the actor that wrote it. Only items of the projects the caller's credential may read now match at all: an "+
	"item of a project it may not read is in no page, no total and no ranking. A q that is one issue key - "+
	"INFRA-1042, infra-1042, INFRA 1042, or the number alone, which names that issue of the project the number is "+
	"read in, or of every project at once, all of them then heading the list in project order - puts that issue "+
	"first. The number is read in the project the search is narrowed to where it names one; where it names "+
	"several, it names that number's issue of each of them; and otherwise it is read in "+
	"number_project, the project of the page the search was made from, which narrows nothing. A q of plain words "+
	"matches an item holding any of them, and BM25 weighs a rare word above a common one; a q that writes a \"phrase\", a -word or OR matches what Postgres's websearch_to_tsquery matches, which offers what stands on either side of an OR, in capitals, as alternatives (an or in any other case is a word, as in a sentence), requires together the words and phrases written side by side without OR, and excludes each -word and -\"phrase\", and "+
	"the answer's query names the forms it read. project=<key>, repeatable, narrows every leg to those projects, with no default "+
	"project; status= the status of the issue a row belongs to (a row with no issue matches none); author= the "+
	"actor id that wrote the item a row names; from and to, RFC3339, from inclusive and to exclusive, when that "+
	"item was last written. filters echoes project, [] for none. "+
	"kind=, repeatable, one of issue, document, comment, ask and message, keeps the rows of the kinds named alone, "+
	"before anything is ranked, counted or paged, and none is every kind, as GET /api/v1/search/results reads it. "+
	"keywords_only=true runs the keyword leg alone and makes no embedding call, and its answer is not stamped "+
	"degraded. Without it a search also runs its available meaning legs wherever an embedder is configured. %s A search of "+
	"the present whose kind= names only comments, documents or both takes a meaning slot only if one is free, "+
	"and with none answers by keywords alone, unmarked. For a search at a past time, use GET /api/v1/search/results with as_of. "+
	"That search finds comments and documents by their words alone, without own-window meaning scores or block_id. "+
	"A past-time search of those kinds alone takes no meaning slot, makes no embedding call and answers with no degraded marker. "+
	"Issues, asks and messages at a past time still match by words and meaning. degraded names why a search that wanted meaning answered "+
	"by keywords alone. Ordered by score, then "+
	"recency, then id. limit 1 to %d (default %d) and offset. "+
	"A q under 2 characters that is not a digit, or a from not before to, is 400 INVALID_QUERY. A q over "+
	"%d characters is 400 CAP_EXCEEDED; a project or number_project that is not a project key is 400 INVALID_PROJECT or "+
	"INVALID_NUMBER_PROJECT, and a status or an author that is none is 400 INVALID_STATUS or INVALID_AUTHOR. %s",
	contracts.SearchTotalCap, contracts.SearchKindDepth, searchOwnWindowBudgetDescription(), searchMaxLimit,
	searchDefaultLimit, contracts.SearchQueryMax, searchRefusalDescription())

// searchResultsV2Query is GET /api/v2/search-results's query.
type searchResultsV2Query struct {
	pageQuery
	Q string `query:"q"`
	// Project narrows every leg to these projects; none is every project.
	Project []string `query:"project"`
	// NumberProject is the project a bare issue number is read in where the search names none.
	NumberProject string     `query:"number_project"`
	Status        *string    `query:"status"`
	Author        *string    `query:"author"`
	From          *time.Time `query:"from"`
	To            *time.Time `query:"to"`
	KeywordsOnly  bool       `query:"keywords_only"`
	// Kind keeps the rows of the kinds named alone; none is every kind (searchKinds).
	Kind []string `query:"kind" enum:"issue,document,comment,ask,message"`
}

// searchFiltersV2 is what a /api/v2 search narrowed the legs by: the projects, [] for every
// project, and the status, the author and the window, each left out where the request named none.
type searchFiltersV2 struct {
	Project []string `json:"project"`
	Status  string   `json:"status,omitempty"`
	Author  string   `json:"author,omitempty"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
}

// searchResultsV2 is GET /api/v2/search-results's answer: GET /api/v1/search/results's, its
// results the envelope's items, and what describes the page beside them, the id of the search's
// record among it (search_id, optional, as on /api/v1's answer).
type searchResultsV2 struct {
	page[displaymodel.SearchResult]
	Reachable   int                      `json:"reachable"`
	TotalCapped bool                     `json:"total_capped,omitempty"`
	TookMS      int64                    `json:"took_ms"`
	Degraded    string                   `json:"degraded,omitempty"`
	Query       model.SearchQueryReading `json:"query"`
	Filters     searchFiltersV2          `json:"filters"`
	SearchID    string                   `json:"search_id,omitempty"`
}

// searchResultsV2 answers GET /api/v2/search-results: the search GET /api/v1/search/results runs
// (searchAnswer), over the projects the request names, read as the acting person and held to the
// projects the caller may read now (actingViewer), as /api/v1's is, and recorded as /api/v1's is
// (startSearchRecord), under this route's source.
func (s *server) searchResultsV2(w http.ResponseWriter, r *http.Request) {
	record := s.startSearchRecord(w, r)
	defer record.finish()
	w, r = &record.writer, record.request
	who, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	// Once the caller is resolved, since the origin names the caller the authentication layer
	// noted on the request's line (accesslog.Caller).
	origin := searchorigin.FromRoute(r, searchorigin.V2SearchResults)
	query := v2Query[searchResultsV2Query](r)
	parameters, problem := searchParametersV2(r, query)
	if problem != nil {
		s.writeHandlerError(w, r, problem)
		return
	}
	parameters.who, parameters.viewer = who, viewer
	parameters.logKey = s.searchRequestKey(parameters)
	response, err := s.searchAnswer(r, origin, parameters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	filters := searchFiltersV2{Project: parameters.projects, Status: parameters.status, Author: parameters.author}
	switch {
	case parameters.project != "":
		filters.Project = []string{parameters.project}
	case filters.Project == nil:
		filters.Project = []string{}
	}
	if parameters.since != nil {
		filters.From = parameters.since.Format(time.RFC3339Nano)
	}
	if parameters.until != nil {
		filters.To = parameters.until.Format(time.RFC3339Nano)
	}
	WriteJSON(w, http.StatusOK, searchResultsV2{
		page:      newPage(response.Results, response.Total, query.pageQuery),
		Reachable: response.Reachable, TotalCapped: response.TotalCapped, TookMS: response.TookMS, Degraded: response.Degraded,
		Query: response.Query, Filters: filters, SearchID: response.SearchID,
	})
}

// searchParametersV2 is the search a /api/v2 query asks for, or the refusal of a value no version
// of the search route takes, with /api/v1's code for each.
func searchParametersV2(r *http.Request, query searchResultsV2Query) (searchParameters, *apiError) {
	text := strings.TrimSpace(query.Q)
	if problem := searchTextProblem(text); problem != nil {
		return searchParameters{}, problem
	}
	var projects []string
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !projectKeyPattern.MatchString(project) {
			return searchParameters{}, errorf(apicode.InvalidProject, "%s", projectKeyProblem("project", project))
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	numberProject := strings.TrimSpace(query.NumberProject)
	if numberProject != "" && !projectKeyPattern.MatchString(numberProject) {
		return searchParameters{}, errorf(apicode.InvalidNumberProject, "%s", projectKeyProblem("number_project", numberProject))
	}
	// The decoder holds each kind to searchIndexedKinds, the enum above, so every value is known.
	kinds, _ := parseSearchKinds(query.Kind)
	parameters := searchParameters{text: text, numberProject: numberProject, since: query.From, until: query.To,
		kinds: kinds, limit: query.Limit, offset: query.Offset, keywordsOnly: query.KeywordsOnly, trees: wantsDisplayTrees(r)}
	if query.Status != nil {
		if parameters.status = strings.TrimSpace(*query.Status); !model.IsIssueStatus(parameters.status) {
			return searchParameters{}, searchStatusRefusal()
		}
	}
	if query.Author != nil {
		if parameters.author = strings.TrimSpace(*query.Author); !searchAuthorTaken(parameters.author) {
			return searchParameters{}, searchAuthorRefusal()
		}
	}
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		return searchParameters{}, errorf(apicode.InvalidQuery, "from must be before to")
	}
	if len(projects) == 1 {
		parameters.project = projects[0]
	} else {
		parameters.projects = projects
	}
	reading := readSearchQuery(text)
	parameters.reading = &reading
	return parameters, nil
}

// goingActionsV2Query is GET /api/v2/going-actions's query: a page of the catalogue, which is read
// whole where the request names no limit.
type goingActionsV2Query struct {
	pageQuery
}

// listGoingActionsV2 answers GET /api/v2/going-actions: the /api/v2 catalogue (goingToolRoutesV2),
// as GET /api/v1/going/catalogue answers the /api/v1 one.
func (s *server) listGoingActionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(s.goingV2.actionsV2, v2Query[goingActionsV2Query](r).pageQuery))
}

// createGoingRequestV2 answers POST /api/v2/going-requests: the question POST
// /api/v1/going/requests records and answers (createGoingRequestFrom).
func (s *server) createGoingRequestV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.goingAsker(w, r)
	if !ok {
		return
	}
	s.createGoingRequestFrom(w, r, caller, v2Body[createGoingRequestInput](r))
}

// usersV2Query is GET /api/v2/users's query: one page.
type usersV2Query struct {
	pageQuery
}

// listUsersV2 answers GET /api/v2/users: one page of the people GET /api/v1/users lists whole
// (signedInUsers), to every authenticated caller, as /api/v1 answers it.
func (s *server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(users, v2Query[usersV2Query](r).pageQuery))
}

// dashboardBuildsV2Query is GET /api/v2/dashboard-builds's query: one page.
type dashboardBuildsV2Query struct {
	pageQuery
}

// dashboardBuildV2 is one dashboard build a live server process serves: its entry chunk, and
// whether it is the build this process serves.
type dashboardBuildV2 struct {
	Entry   string `json:"entry"`
	Serving bool   `json:"serving"`
}

// listDashboardBuildsV2 answers GET /api/v2/dashboard-builds: the builds GET
// /api/v1/dashboard/builds answers as live (liveDashboardEntries), each marked whether this process
// serves it.
func (s *server) listDashboardBuildsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	entries, err := s.liveDashboardEntries(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	builds := make([]dashboardBuildV2, len(entries))
	for index, entry := range entries {
		builds[index] = dashboardBuildV2{Entry: entry, Serving: entry == s.deps.DashboardEntry}
	}
	WriteJSON(w, http.StatusOK, pageOf(builds, v2Query[dashboardBuildsV2Query](r).pageQuery))
}

// createSessionGroupV2 answers POST /api/v2/session-groups: the group POST
// /api/v1/delivery/session-groups creates (createDeliverySessionGroupFrom).
func (s *server) createSessionGroupV2(w http.ResponseWriter, r *http.Request) {
	s.createDeliverySessionGroupFrom(w, r, v2Body[createDeliverySessionGroupInput](r))
}

// requireSessionGroupV2 answers whether the group id names exists, and where it does not writes 404
// SESSION_GROUP_NOT_FOUND (requireHeldV2).
func (s *server) requireSessionGroupV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "session group", `select exists (select 1 from delivery_session_groups where id = $1::uuid)`,
		errorf(apicode.SessionGroupNotFound, "no session group %s", id))
}

// deleteSessionGroupV2 answers DELETE /api/v2/session-groups/{id}: the delete DELETE
// /api/v1/delivery/session-groups/{id} makes (deleteDeliverySessionGroupAs), the group held to
// exist first.
func (s *server) deleteSessionGroupV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireSessionGroupV2(w, r, r.PathValue("id")) {
		return
	}
	s.deleteDeliverySessionGroupAs(w, r, v2Body[actorInput](r))
}

// updateSessionGroupV2 answers PATCH /api/v2/session-groups/{id}: the edit PATCH
// /api/v1/delivery/session-groups/{id} writes (updateDeliverySessionGroupFrom), the group held to
// exist first.
func (s *server) updateSessionGroupV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireSessionGroupV2(w, r, r.PathValue("id")) {
		return
	}
	s.updateDeliverySessionGroupFrom(w, r, v2Body[updateDeliverySessionGroupInput](r))
}

// postMarkdownRoundTripV2 answers POST /api/v2/markdown-round-trips: what POST
// /api/v1/markdown/round-trip answers (answerMarkdownRoundTrip), its body read by the decoder
// within the row's own bound and without its refusal of U+0000, which the answer makes in the
// upload's words (requestBody.TextChecked).
func (s *server) postMarkdownRoundTripV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.answerMarkdownRoundTrip(w, r, v2Body[markdownRoundTripInput](r))
}

// postFileRoundTripV2 answers POST /api/v2/markdown-file-round-trips: what POST
// /api/v1/markdown/file-round-trip answers (answerFileRoundTrip), its body read by the decoder
// within the row's own bound and, as /api/v1 reads it, without its refusal of U+0000: the answer
// refuses a U+0000 in the file's bytes in the upload's words, and one in a member the body does
// not declare is ignored (requestBody.TextChecked).
func (s *server) postFileRoundTripV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.answerFileRoundTrip(w, r, v2Body[fileRoundTripInput](r))
}

// ciReconcilePassesV2Query is GET /api/v2/ci-reconcile-passes's query: the window on started_at,
// and the page.
type ciReconcilePassesV2Query struct {
	pageQuery
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
}

// listCIReconcilePassesV2 answers GET /api/v2/ci-reconcile-passes: the passes that started within
// [from, to) (cireconcile.Passes), one page of them, where GET /api/v1/ci-reconcile/passes answers
// the last 24 hours whole (cireconcile.RecentPasses). A request naming neither bound reads from 24
// hours before the database's clock on, that instant included, which /api/v1's window leaves out;
// one naming to alone reads the 24 hours before it.
func (s *server) listCIReconcilePassesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[ciReconcilePassesV2Query](r)
	from := query.From
	if from == nil && query.To != nil {
		from = new(query.To.Add(-cireconcile.PassWindow))
	}
	if from != nil && query.To != nil && !from.Before(*query.To) {
		writeError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	passes, err := cireconcile.Passes(r.Context(), s.deps.Store.Pool, s.ciPassLiveWindow(), from, query.To)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(passes, query.pageQuery))
}
