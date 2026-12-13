//go:build !race

// The census is static, as the copy-lock guard whose graph it reads is: it reads the module's
// source, so the race detector adds nothing to it, and leaving it out of the -race run spares that
// job type-checking the server a second time.

package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/api/module_source_test.go#scanModuleSources` walks packages/envoy and parses every non-test .go file for `packages/envoy/internal/dispatch/api/session_title_census_test.go#TestEverySessionTitleReadIsOnTheCensus`, which lists each statement of the module on session_titles, on an event's origin session_title and on route_roster's titles, and each call of a title function outside the server
//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/api/session_title_census_test.go#titleCensusMigrations` walks packages/envoy and reads every .sql file, its comments blanked, for a statement on session_titles or on an event's origin session_title

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The packages whose declarations a title is read by: the stamped origin of an actor, Dispatch's
// reading of a listener session, the listener's own wire shapes, and the Delivery page's lookups.
const (
	titleCensusModelPackage    = "github.com/sjawhar/envoy/internal/dispatch/model"
	titleCensusEnvoyPackage    = "github.com/sjawhar/envoy/internal/dispatch/envoy"
	titleCensusListenerPackage = "github.com/sjawhar/envoy/listenerwire"
	titleCensusDeliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// titleCensusLookups are the title lookups the census reads by, each a function of
// titleCensusDeliveryPackage: ResolveSessionTitles, the Delivery page's read of session_titles;
// QueueSessionTitles, which queues that read's statement on a caller's batch; and SessionTitle,
// which names a session out of what either answers.
var titleCensusLookups = []string{"ResolveSessionTitles", "QueueSessionTitles", "SessionTitle"}

// The kinds of statement the census lists, each the last words of a key but its ordinal.
const (
	// titleCensusTable is a statement that reads, writes or defines session_titles.
	titleCensusTable = "sql session_titles"
	// titleCensusOrigin is a statement that takes a title out of an actor's origin, as
	// events.actor->'origin'->>'session_title' does.
	titleCensusOrigin = "sql events origin session_title"
	// titleCensusRoster is a statement that takes a title out of route_roster, the stored copy of
	// the listener's sessions.
	titleCensusRoster = "sql route_roster title"
)

var (
	// titleCensusTableRead matches session_titles named where a statement reads, writes or defines
	// it, and neither session_titles_backfill nor a JSON key or a message that spells the word.
	titleCensusTableRead = regexp.MustCompile(`\b(?:from|join|into|update|table|on|truncate)\s+(?:only\s+)?(?:public\.)?session_titles\b`)
	// titleCensusOriginRead matches the origin's session_title taken out of a JSON value, by an
	// arrow or by a path.
	titleCensusOriginRead = regexp.MustCompile(`->>?\s*'session_title'|\{\s*origin\s*,\s*session_title\s*\}`)
	// titleCensusRosterTable and titleCensusRosterTitle match a statement on route_roster that
	// takes a title out of its sessions.
	titleCensusRosterTable = regexp.MustCompile(`\broute_roster\b`)
	titleCensusRosterTitle = regexp.MustCompile(`->>?\s*'title'`)
	// titleCensusPath is a path of the module a reason names, which must exist.
	titleCensusPath = regexp.MustCompile(`[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\.(?:go|sql)\b`)
)

// titleCensusSite is one read of a session's title the census finds: the file that holds it (its
// path in the module), the declaration that holds it (a function, a method as
// "<receiver type>.<name>", a type, a package-level value, or "migration" for a .sql file), what it
// reads, and its ordinal among that declaration's reads of that kind, in source order. server is
// whether the file is one of the sources ./cmd/dispatch builds, as the copy-lock guard's graph
// type-checked them.
type titleCensusSite struct {
	file, where, kind string
	ordinal, line     int
	server            bool
}

func (site titleCensusSite) key() string {
	return fmt.Sprintf("%s %s %s#%d", site.file, site.where, site.kind, site.ordinal)
}

// titleCensusSeeds is what the census reads titles by, each a declaration of the graph it walks,
// found by its package's path and never by the spelling a caller writes it with.
type titleCensusSeeds struct {
	// fields are the fields that hold a session's title: ActorOrigin.SessionTitle, which a write
	// stamps; envoy.Session.Title, Dispatch's reading of a listener session's title; and every
	// Title of a struct of listenerwire, the listener's own wire shapes. Each is labeled
	// "<package>.<type>.<field>".
	fields map[*types.Var]string
	// functions are the title lookups of titleCensusLookups: delivery.ResolveSessionTitles,
	// delivery.QueueSessionTitles and delivery.SessionTitle, labeled as the graph names a function.
	functions map[*types.Func]string
	// carriers are the struct types that hold one of fields as their own field or promote one
	// through an embedded field, labeled "<package>.<type>": a field of one of them holds a title
	// whole, and encoding/json writes that title out with no read the census can see.
	carriers map[*types.TypeName]string
}

// titleCensusAnswer is one answer a title read feeds, and what keeps the title from a reader who
// does not see its session: a row that drives that answer, with the mask that holds it where one
// does, or a reason the read gives no reader the title. A reason names a file of the module that
// shows it, and may rest on two facts the census checks itself: via names the kinds of census read
// the title reaches its answers through, each of which must be found, and outsideServer says the
// read is in no source ./cmd/dispatch builds.
type titleCensusAnswer struct {
	answer        string
	mask          string
	row           string
	reason        string
	via           []string
	outsideServer bool
}

// titleCensusReview is one entry of the census: what the read reads, for the reader, and every
// answer it feeds.
type titleCensusReview struct {
	reads   string
	answers []titleCensusAnswer
}

// The reasons the census repeats, worded once, each naming the source that shows it.
const (
	titleWhyListenerCopy = "copies the listener's answer into envoy.Session (internal/dispatch/envoy/client.go), whose every Title read and every field that holds one whole is an entry of its own"
	titleWhyLegionFacts  = "the Legion facts pass, which cmd/dispatch/main.go runs on its system-work context (legionfacts.Run), reads it to place a session's phase work and filings, and writes issue_facts and issue_filings, which hold no title (internal/dispatch/legionfacts/store.go); no route reads it"
	titleWhyCommandOnly  = "its package is a command's: its command main and its tests import it, no file of it is in ./cmd/dispatch's build (the census checks it), and its report names no session or title"
	titleWhyListenerWire = "the listener's own /v1 wire shape (listenerwire/listenerwire.go): no Dispatch package serves it, and the titles Dispatch decodes out of the listener's answers reach an answer only through the envoy client's Title reads (internal/dispatch/envoy/client.go), entries of their own"
	titleWhyTrigger      = "a migration's events_session_title, the deferred trigger that writes the session_titles row of the session an event names at the event's commit: it writes the table and answers no reader"
	titleWhyFill         = "the boot fill of session_titles from the events stored before it (store.FillSessionTitles, which cmd/dispatch/main.go runs once at boot): it writes the table and answers no reader (internal/dispatch/store/session_titles_fill.go)"
)

// The rows several entries name.
const (
	titleRowDeliveryReads = "TestADeliveryToAHiddenSessionReadsAsAMissingOne"
	titleRowTimeline      = "TestTheDeliveryTimelineNamesASessionItsReaderDoesNotSeeByItsIDAlone"
	titleRowGroupName     = "TestAGroupNameIsJudgedByTheTitlesItsWriterSees"
	titleRowAgentThread   = "TestAnAgentThreadWithASessionItsReaderDoesNotSeeIsNoneOfHis"
	titleRowAgentsList    = "TestSessionActsAreRecordedAndFilled/P7_the_agents_list_keeps_what_the_session_rule_passes"
)

// titleDeliveryTargetAnswers are the answers resolveDeliveryTarget's title reaches: the stored
// attempt and its receipt hold it, and each read of them masks the session its reader does not see.
var titleDeliveryTargetAnswers = []titleCensusAnswer{
	{
		answer: "a message.delivery receipt's title and error on the v1 and v2 event feeds, in their key order, and a message's deliveries[] on GET /api/v1/messages/{id}, GET /api/v2/messages/{id} and an issue's message list",
		mask:   "deliverymask.MaskPayload",
		row:    titleRowDeliveryReads + "/M3_a_message_and_every_delivery_route_read_as_a_missing_session",
	},
	{
		answer: "a mention's deliveries[] and its comment.delivery receipt, whose error names the title of a session that does not advertise the mode",
		mask:   "api.maskCommentDeliveryReads",
		row:    titleRowDeliveryReads + "/M2_an_unadvertised_mode_names_no_title",
	},
	{
		answer: "the receipts the live events socket relays and replays",
		mask:   "api.server.maskDeliveryEvents",
		row:    titleRowDeliveryReads + "/M8_the_live_socket_reads_as_a_missing_session",
	},
}

// titleTimelineAnswers are the answers the Delivery page's titles reach: the timeline's
// session_titles, each pull request's parent_agent and both parent_agent facet maps, and the
// parent_agent selection, on the v2 route, read under the request's viewer, and the live
// socket's delivery views, each read under its subscriber's viewer.
var titleTimelineAnswers = []titleCensusAnswer{
	{
		answer: "GET /api/v2/delivery/timeline: session_titles, prs[].parent_agent, facet_counts.parent_agent and color_counts.parent_agent, and the parent_agent selection",
		mask:   "store.RowSecuritySessions",
		row:    titleRowTimeline,
	},
	{
		answer: "the live socket's delivery timeline view body, checked by its snapshot",
		mask:   "api.deliveryLiveSpec.sighted",
		row:    titleRowTimeline,
	},
	{
		answer: "GET /api/v2/delivery/measures and GET /api/v2/delivery/pipeline",
		reason: "they answer counts and times, naming no session; a parent_agent selection selects by the value the same reader's timeline shows (internal/dispatch/api/delivery_measures.go)",
	},
}

// sessionTitleCensus is the reviewed list of every read of a session's title the census finds
// (TestEverySessionTitleReadIsOnTheCensus), keyed "<file> <declaration> <kind>#<ordinal>". The
// walk, not this list, is the authority: a read it finds that the list does not hold fails, and so
// does an entry it does not find.
var sessionTitleCensus = map[string]titleCensusReview{
	// Whole listener values passed to encoders, decoders, reflection or interface wrappers.
	"internal/dispatch/api/agents.go server.listAgents passes api.agentResponse#1": {
		reads:   "the whole agents answer passed to WriteJSON",
		answers: []titleCensusAnswer{{answer: "GET /api/v1/agents", mask: "api.sessionsSeenThrough", row: titleRowAgentsList}},
	},
	"internal/dispatch/api/agents.go server.agentRows passes envoy.Session#1": {
		reads:   "the listener sessions passed to sort.SliceStable",
		answers: []titleCensusAnswer{{answer: "GET /api/v1/agents and GET /api/v2/agents", mask: "api.sessionsSeenThrough", row: titleRowAgentsList}},
	},
	"internal/dispatch/api/agents.go server.listAgentStates envoy.Session.Title#1": {
		reads:   "the filtered listener session's title copied into its state row",
		answers: []titleCensusAnswer{{answer: "GET /api/v1/agents/states and GET /api/v2/agents/states", mask: "api.sessionsSeenThrough", row: "TestAgentRosterReadsFollowTheirReadersSight"}},
	},
	"internal/dispatch/api/v2_misc.go server.listAgentsV2 passes api.agentResponse#1": {
		reads:   "the agents answer passed through pageOf into WriteJSON",
		answers: []titleCensusAnswer{{answer: "GET /api/v2/agents", mask: "api.sessionsSeenThrough", row: titleRowAgentsList}},
	},
	"internal/dispatch/api/openapi_tables.go schemaNames passes api.agentResponse#1": {
		reads:   "reflect.TypeOf's zero agentResponse",
		answers: []titleCensusAnswer{{answer: "none", reason: "it names a schema type with a zero value; no session data is read (internal/dispatch/api/openapi_tables.go)"}},
	},
	"internal/dispatch/api/openapi_tables.go unservedFields passes api.agentResponse#1": {
		reads:   "reflect.TypeOf's zero agentResponse",
		answers: []titleCensusAnswer{{answer: "none", reason: "it names an unserved field of a schema type with a zero value; no session data is read (internal/dispatch/api/openapi_tables.go)"}},
	},
	"internal/dispatch/api/issue_route_status.go rosterCache.remember passes envoy.Session#1": {
		reads:   "the roster's JSON decoded into listener sessions",
		answers: []titleCensusAnswer{{answer: "the stored roster's consumers", reason: "the decoded titles reach the listed session fields and title reads (internal/dispatch/api/issue_route_status.go)", via: []string{"holds envoy.Session", "envoy.Session.Title"}}},
	},
	"internal/dispatch/api/issue_route_status.go server.storeRouteRoster passes envoy.Session#1": {
		reads:   "the listener sessions encoded for the stored roster",
		answers: []titleCensusAnswer{{answer: "the stored roster's consumers", reason: "it stores the listener copy, not an answer; its consumers have their own entries (internal/dispatch/api/issue_route_status.go)", via: []string{"holds envoy.Session", titleCensusRoster}}},
	},
	"internal/dispatch/envoy/client.go Client.Sessions passes listenerwire.SessionInfo#1": {
		reads:   "the listener list decoded whole",
		answers: []titleCensusAnswer{{answer: "envoy.Session.Title", reason: titleWhyListenerCopy, via: []string{"listenerwire.SessionInfo.Title"}}},
	},
	"internal/dispatch/envoy/client.go Client.Role passes listenerwire.RoleHolder#1": {
		reads:   "the listener role holder decoded whole",
		answers: []titleCensusAnswer{{answer: "envoy.Session.Title", reason: titleWhyListenerCopy, via: []string{"listenerwire.RoleHolder.Title"}}},
	},
	"internal/dispatch/envoy/client.go Client.readSessionInfo passes listenerwire.SessionInfo#1": {
		reads:   "the listener registry record decoded whole",
		answers: []titleCensusAnswer{{answer: "envoy.Session.Title", reason: titleWhyListenerCopy, via: []string{"listenerwire.SessionInfo.Title"}}},
	},

	// SQL declarations remain separate from each function that uses them.
	"internal/dispatch/delivery/agents.go resolveSessionTitlesQuery sql session_titles#1": {
		reads:   "the shared title lookup statement's declaration",
		answers: []titleCensusAnswer{{answer: "ResolveSessionTitles and QueueSessionTitles callers", reason: "ResolveSessionTitles runs this constant on its caller's querier, and QueueSessionTitles queues it on its caller's batch (internal/dispatch/delivery/agents.go)", via: []string{"delivery.ResolveSessionTitles", "delivery.QueueSessionTitles"}}},
	},
	"internal/dispatch/api/agents_known.go knownSessionsStatement sql route_roster title#1": {
		reads:   "the known-sessions query's declaration",
		answers: []titleCensusAnswer{{answer: "v1 known agents and v2 known sessions", mask: "api.agentSessionSeen", row: titleRowAgentsList}},
	},
	"internal/dispatch/legionfacts/feeds.go titleBeforeQuery sql events origin session_title#1": {
		reads:   "the title-before-page query's declaration",
		answers: []titleCensusAnswer{{answer: "issue_filings", reason: titleWhyLegionFacts}},
	},
	"internal/dispatch/store/session_titles_fill.go fillSessionTitlesBatchQuery sql session_titles#1": {
		reads:   "the fill's batch statement declaration",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyFill}},
	},
	"internal/dispatch/store/session_titles_fill.go fillSessionTitlesBatchQuery sql events origin session_title#1": {
		reads:   "the fill's origin-title statement declaration",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyFill}},
	},
	"internal/dispatch/store/migrations/20261128165808_row_security_session_titles.up.sql migration sql session_titles#2": {
		reads:   "the CREATE POLICY statement, separate from ALTER TABLE",
		answers: []titleCensusAnswer{{answer: "none", reason: "it states session_titles' policy and answers no reader (internal/dispatch/store/migrations/20261128165808_row_security_session_titles.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql migration sql events origin session_title#2": {
		reads:   "the CREATE TRIGGER predicate, separate from the function declaration",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql)"}},
	},
	"internal/dispatch/legion/legionbench/legionbench.go count sql session_titles runtime count#1": {
		reads:   "count(*) over each table existingTables finds in countedTables, including session_titles",
		answers: []titleCensusAnswer{{answer: "the benchmark command's row counts", reason: "its command calls Load and prints Counts.Lines as table=count; it reads no title value and serves no API reader (internal/dispatch/legion/legionbench/cmd/main.go, internal/dispatch/legion/legionbench/legionbench.go)", outsideServer: true}},
	},

	// Go reads of a title the listener answers for a session.
	"internal/dispatch/api/broadcasts.go resolveBroadcastTargets envoy.Session.Title#1": {
		reads: "the title of a selected session that does not advertise the broadcast's mode",
		answers: []titleCensusAnswer{{
			answer: "POST /api/v1/broadcasts and POST /api/v2/broadcasts: excluded[].title, the BROADCAST_EMPTY refusal's words (excludedSummary) and their keyed replays",
			mask:   "api.hiddenDeliverySessions",
			row:    titleRowDeliveryReads + "/M6_a_broadcast_treats_the_session_as_missing",
		}},
	},
	"internal/dispatch/api/broadcasts.go resolveBroadcastTargets envoy.Session.Title#2": {
		reads: "the title of a broadcast's recipient",
		answers: []titleCensusAnswer{{
			answer: "POST /api/v1/broadcasts and POST /api/v2/broadcasts: the recipients and their keyed replays",
			mask:   "api.hiddenDeliverySessions",
			row:    titleRowDeliveryReads + "/M6_a_broadcast_treats_the_session_as_missing",
		}},
	},
	"internal/dispatch/api/envoy_resolve.go server.resolveDeliveryTarget envoy.Session.Title#1": {
		reads:   "the title of a delivery's gone target",
		answers: titleDeliveryTargetAnswers,
	},
	"internal/dispatch/api/envoy_resolve.go server.resolveDeliveryTarget envoy.Session.Title#2": {
		reads:   "the title of a delivery's target that does not advertise the mode",
		answers: titleDeliveryTargetAnswers,
	},
	"internal/dispatch/api/envoy_resolve.go server.resolveDeliveryTarget envoy.Session.Title#3": {
		reads:   "the title the error of a delivery to a target that does not advertise the mode spells",
		answers: titleDeliveryTargetAnswers,
	},
	"internal/dispatch/api/envoy_resolve.go server.resolveDeliveryTarget envoy.Session.Title#4": {
		reads:   "the title of a delivery's live target",
		answers: titleDeliveryTargetAnswers,
	},
	"internal/dispatch/api/issue_claim.go claimBlockedBy envoy.Session.Title#1": {
		reads: "the title the listener answers for a claim's holder, which an ISSUE_CLAIMED refusal names",
		answers: []titleCensusAnswer{{
			answer: "409 ISSUE_CLAIMED on POST /api/v1/issues/{key}/claim and PUT /api/v2/issues/{key}/claim, fresh and replayed by its key",
			mask:   "api.actorWalk.worded",
			row:    "TestAKeyedClaimRefusalNamesAHiddenHolderAsItsSessionIDAlone",
		}},
	},
	"internal/dispatch/api/subscribers.go server.subscribersOf envoy.Session.Title#1": {
		reads: "the title of a subscribed session the listener registers",
		answers: []titleCensusAnswer{
			{
				answer: "GET /api/v1/issues/{key}/subscribers, GET /api/v1/artifacts/{id}/subscribers, GET /api/v2/issues/{key}/subscribers and GET /api/v2/artifacts/{id}/subscribers: title, state, live and last_seen",
				mask:   "api.hiddenSubscriberSessions",
				row:    "TestASubscriberItsReaderDoesNotSeeReadsAsASessionIDNoListenerStoreKnows",
			},
			{
				answer: "the same four lists when the read of the subscribers' sight fails",
				row:    "TestASubscriberListWhoseSessionSightReadFailsAnswersNoList",
			},
		},
	},
	"internal/dispatch/envoy/client.go sessionOf listenerwire.SessionInfo.Title#1": {
		reads:   "the title of a registry read or of the listener's list of sessions",
		answers: []titleCensusAnswer{{answer: "envoy.Session.Title", reason: titleWhyListenerCopy, via: []string{"envoy.Session.Title", "holds envoy.Session"}}},
	},
	"internal/dispatch/envoy/client.go Client.Role listenerwire.RoleHolder.Title#1": {
		reads:   "the title of a role's holder",
		answers: []titleCensusAnswer{{answer: "envoy.Session.Title", reason: titleWhyListenerCopy, via: []string{"envoy.Session.Title"}}},
	},

	// Go reads of the title an actor's origin stamps.
	"internal/dispatch/api/server.go actorWithOriginLineFeeds model.ActorOrigin.SessionTitle#1": {
		reads: "the title the writer supplied, normalized to line feeds with the rest of its actor origin",
		answers: []titleCensusAnswer{
			{
				answer: "every read and write answer that carries the normalized stored actor",
				mask:   "api.maskAnswerActors",
				row:    "TestEverySessionActorAnswerIsCovered",
			},
			{
				answer: "the actor of each feed and live event and the actor sites in its payload",
				mask:   "deliverymask.ReduceActor",
				row:    "TestAHiddenSessionReadsAsASessionIDThatDoesNotExistInEveryFeed",
			},
			{
				answer: "the actor of an event copy sent to a session or shared subject",
				mask:   "deliverymask.MaskPayloadActors",
				row:    "TestEveryEventPayloadActorSiteFollowsItsReadersSight",
			},
		},
	},
	"internal/dispatch/api/delivery_live_hub_intake.go deliveryHub.applyEventLocked model.ActorOrigin.SessionTitle#1": {
		reads: "whether an event's actor stamped a title",
		answers: []titleCensusAnswer{{
			answer: "none: the hub marks dirty each live delivery view that shows the session under another name",
			reason: "it sends no title: a marked view is read again under its own subscriber's viewer, and its body names a session as the Delivery page's lookups do, entries of their own (internal/dispatch/api/delivery_live_hub_intake.go)",
			via:    []string{"delivery.ResolveSessionTitles"},
		}},
	},
	"internal/dispatch/api/delivery_live_hub_intake.go deliveryHub.applyEventLocked model.ActorOrigin.SessionTitle#2": {
		reads: "the title an event's actor stamped, which the hub compares with each view's name for the session",
		answers: []titleCensusAnswer{{
			answer: "none: showsSessionRetitled and the heard titles a recheck replays",
			reason: "it sends no title: a marked view is read again under its own subscriber's viewer, and its body names a session as the Delivery page's lookups do, entries of their own (internal/dispatch/api/delivery_live_hub_intake.go)",
			via:    []string{"delivery.ResolveSessionTitles"},
		}},
	},
	"internal/dispatch/api/issue_claim.go claimHolder model.ActorOrigin.SessionTitle#1": {
		reads: "the title a claim's holder stamped on the claim, which every refusal claimHolder words names",
		answers: []titleCensusAnswer{
			{
				answer: "409 ISSUE_CLAIMED on the claim routes, fresh and replayed by its key",
				mask:   "api.actorWalk.worded",
				row:    "TestAKeyedClaimRefusalNamesAHiddenHolderAsItsSessionIDAlone",
			},
			{
				answer: "409 ISSUE_CLAIMED on DELETE /api/v1/issues/{key}/claim and DELETE /api/v2/issues/{key}/claim",
				mask:   "api.actorWalk.worded",
				row:    "TestAReleaseRefusalNamesAHiddenHolderAsItsSessionIDAlone",
			},
			{
				answer: "503 ENVOY_UNAVAILABLE of a claim no listener can judge",
				mask:   "api.actorWalk.worded",
				row:    "TestAnUnconfiguredListenerRefusalNamesAHiddenHolderByItsIDAlone",
			},
			{
				answer: "409 CLAIM_CONTENDED of a claim whose holder changed under both its attempts",
				mask:   "api.actorWalk.worded",
				row:    "TestAContendedClaimRefusalNamesAHiddenHolderByItsIDAlone",
			},
		},
	},
	"internal/dispatch/api/issue_queries.go appendActorJSON model.ActorOrigin.SessionTitle#1": {
		reads: "the stamped title in the complete single-priority listing's direct actor encoder",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/issues?advances=<id>, without a page or other filters",
			reason: "listPriorityPage calls writeIssueSummariesJSON only after priorityPageSource admits the stored membership through listingSource and readsPriorityMembers: an open viewer while no project is private (model.Viewer.ReadsEveryRow), or system work; every other viewer uses the general listing and WriteJSON's actor mask (internal/dispatch/api/priority_page.go, internal/dispatch/api/priority_queries.go, internal/dispatch/api/issue_queries.go)",
		}},
	},

	// Calls of the title lookups: the Delivery page's delivery.ResolveSessionTitles, its batched
	// delivery.QueueSessionTitles, and delivery.SessionTitle.
	"internal/dispatch/api/decision_entries.go decisionDeciderTitles delivery.ResolveSessionTitles#1": {
		reads: "the title of each session that decided a decision of a document's entries",
		answers: []titleCensusAnswer{
			{
				answer: "GET /api/v1/issues/{key}/decisions: entries[].decided_by.title",
				mask:   "store.RowSecuritySessions",
				row:    "TestDecisionDeciderTitlesFollowTheRequestViewer",
			},
			{
				answer: "GET /api/v2/issues/{key}/decisions",
				reason: "it answers a page of displaymodel.Decision, which holds no decider and so no title (internal/dispatch/displaymodel/decisions.go)",
			},
		},
	},
	"internal/dispatch/api/delivery.go server.readDeliveryRows delivery.ResolveSessionTitles#1": {
		reads:   "the title of each session the population's pull requests name",
		answers: titleTimelineAnswers,
	},
	"internal/dispatch/api/delivery.go deliveryPopulation.derive delivery.SessionTitle#1": {
		reads:   "the name of each session first on a window pull request",
		answers: titleTimelineAnswers,
	},
	"internal/dispatch/delivery/parent_agent.go ParentAgents.Value delivery.SessionTitle#1": {
		reads:   "the Parent agent of a pull request whose first session no group holds",
		answers: titleTimelineAnswers,
	},
	"internal/dispatch/api/delivery_live_hub_worker.go deliveryHub.readDeliveryView delivery.SessionTitle#1": {
		reads: "the name a live delivery view shows each session by",
		answers: []titleCensusAnswer{{
			answer: "none: the view's record of the names it shows, which showsSessionRetitled compares with a retitle",
			reason: "the record sends nothing; the view's body is computed from the population's titles, read under its subscriber's viewer by the timeline's lookup, an entry of its own (internal/dispatch/api/delivery_live_hub_worker.go)",
			via:    []string{"delivery.ResolveSessionTitles"},
		}},
	},
	"internal/dispatch/api/issue_collaborators.go server.collaboratorAgents delivery.ResolveSessionTitles#1": {
		reads: "the title of each agent that worked on an issue",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/issues/{key}/collaborators and GET /api/v2/issues/{key}/collaborators: agents[].title",
			mask:   "api.hiddenDeliverySessions",
			row:    "TestTheCollaboratorsOfAnIssueNameNoSessionItsReaderDoesNotSee",
		}},
	},
	"internal/dispatch/api/message_delivery.go server.storedSessionTitle delivery.ResolveSessionTitles#1": {
		reads: "the stored title of the one session the listener says a role publish reached, read as the owner for the attempt's receipt",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/issues/{key}/events, GET /api/v2/issues/{key}/events, GET /api/v1/events/log, GET /api/v2/events and the live events socket's relay and replay: a role-publish message.delivery receipt's payload.title",
			mask:   "api.server.maskDeliveryEvents",
			row:    "TestARolePublishReceiptNamesOnlyAReachedSessionItsReaderSees",
		}},
	},
	"internal/dispatch/api/replies.go server.readMyReplies delivery.QueueSessionTitles#1": {
		reads: "the title of the session of each Agent row on the cut page of a person's replies, queued on the page's batch in the read's own transaction",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/me/replies?kind=agent and GET /api/v2/me/threads?kind=agent: rows[].session.name",
			mask:   "access.PartyClause",
			row:    titleRowAgentThread,
		}},
	},
	"internal/dispatch/api/replies.go server.readMyReplies delivery.SessionTitle#1": {
		reads: "the name of the session of each Agent row on the cut page of a person's replies",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/me/replies?kind=agent and GET /api/v2/me/threads?kind=agent: rows[].session.name",
			mask:   "access.PartyClause",
			row:    titleRowAgentThread,
		}},
	},
	"internal/dispatch/api/thread_followers.go readCommentThreadFollowers delivery.ResolveSessionTitles#1": {
		reads: "the title of each session a comment thread's followers list names, once the sessions its reader does not see are left out",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/comments/{id}/followers and GET /api/v2/comments/{id}/followers: followers[].title",
			mask:   "api.hiddenDeliverySessions",
			row:    "TestAThreadFollowerItsReaderDoesNotSeeIsLeftOutOfTheList",
		}},
	},
	"internal/dispatch/delivery/groups.go sessionsTitled delivery.ResolveSessionTitles#1": {
		reads: "the title of each session the population names, which a group's name may not be outside the group",
		answers: []titleCensusAnswer{
			{
				answer: "409 SESSION_GROUP_NAME_IS_SESSION_TITLE of a group create or rename (POST and PATCH /api/v1/delivery/session-groups, POST and PATCH /api/v2/session-groups) by a writer who does not see the titled session",
				mask:   "store.RowSecuritySessions",
				row:    titleRowGroupName,
			},
			{
				answer: "the same refusal decided on the write's own session",
				mask:   "delivery.writeActor.refuseHidden",
				row:    "TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing",
			},
		},
	},
	"internal/dispatch/legion/phase_work.go readPhaseWork delivery.ResolveSessionTitles#1": {
		reads: "the title of each session whose events name an issue, to tell a Legion role working it",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v2/projects/{key}/legion/board and its live view: which issues the tree holds",
			reason: "a predicate (legion.RoleSessionWorks): the board's answer names no session and no title, and a session the reader does not see is no session's phase work, as a session id that does not exist is none (internal/dispatch/api/legion_board.go, internal/dispatch/legion/phase_work.go)",
		}},
	},
	"internal/dispatch/legion/metrics/population.go resolveTitles delivery.ResolveSessionTitles#1": {
		reads:   "the title of each session of a Legion population",
		answers: []titleCensusAnswer{{answer: "issue_facts and issue_filings", reason: titleWhyLegionFacts}},
	},
	"internal/dispatch/legionfacts/feeds.go sessionFilings delivery.ResolveSessionTitles#1": {
		reads:   "the newest title of each session that filed an issue on a page of events",
		answers: []titleCensusAnswer{{answer: "issue_filings", reason: titleWhyLegionFacts}},
	},

	// Fields that hold a title whole, which encoding/json writes out with no read of their own.
	"internal/dispatch/model/model.go Actor holds model.ActorOrigin#1": {
		reads: "every stored actor's origin, its session_title among it",
		answers: []titleCensusAnswer{
			{
				answer: "every answer of the two OpenAPI documents that holds an Actor, an ActorAct or an IssueClaim",
				mask:   "api.maskAnswerActors",
				row:    "TestEverySessionActorAnswerIsCovered",
			},
			{
				answer: "every event payload site that holds an actor",
				mask:   "deliverymask.MaskPayload",
				row:    "TestEveryEventPayloadActorSiteFollowsItsReadersSight",
			},
			{
				answer: "an event's actor in the v1 and v2 feeds and on the live events socket",
				mask:   "deliverymask.ReduceActor",
				row:    "TestAHiddenSessionReadsAsASessionIDThatDoesNotExistInEveryFeed",
			},
		},
	},
	"internal/dispatch/api/issue_queries.go ownedActor holds model.ActorOrigin#1": {
		reads: "the independent origin storage of a listing's cloned actor",
		answers: []titleCensusAnswer{{
			answer: "issue summaries' created_by, moved_by and claim.actor on both API versions",
			reason: "cloneActor copies the stored actor without deciding sight; general and paged answers pass through WriteJSON's mask, and the complete indexed listing's appendActorJSON has its own fast-path-only entry (internal/dispatch/api/issue_queries.go, internal/dispatch/api/priority_page.go)",
			via:    []string{"model.ActorOrigin.SessionTitle"},
		}},
	},
	"internal/dispatch/api/agents.go agentResponse holds envoy.Session#1": {
		reads: "a listed session's record, its title among it",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/agents and GET /api/v2/agents",
			mask:   "api.sessionsSeenThrough",
			row:    titleRowAgentsList,
		}},
	},
	"internal/dispatch/api/issue_claim.go holderLiveness holds envoy.Session#1": {
		reads: "the listener's record of a claim's holder, read with no transaction open",
		answers: []titleCensusAnswer{{
			answer: "the claim write's decision",
			reason: "the snapshot is read for the holder's state and last_seen, and for the title claimBlockedBy reads into its refusal, an entry of its own (internal/dispatch/api/issue_claim.go)",
			via:    []string{"envoy.Session.Title"},
		}},
	},
	"internal/dispatch/api/issue_route_status.go routeRoster holds envoy.Session#1": {
		reads: "the stored copy of the listener's sessions (route_roster)",
		answers: []titleCensusAnswer{{
			answer: "the agents and states lists, the subscriber lists, the known sessions and the issue reads' route status",
			reason: "every title it carries reaches an answer through the agents list's rows (agentResponse), the states list's Title read, a subscriber list's Title read and the known sessions' statement on route_roster, each an entry of its own; an issue's route status reads its states and roles alone (internal/dispatch/api/issue_route_status.go)",
			via:    []string{"holds envoy.Session", "envoy.Session.Title", titleCensusRoster},
		}},
	},
	"listenerwire/envelope_generated.go Envelope holds listenerwire.EnvelopeSender#1": {
		reads: "the sender of a bus envelope",
		answers: []titleCensusAnswer{{
			answer: "none",
			reason: "the envelopes Dispatch builds carry no sender (internal/contracts/message_envelope.go), and a read of a sender's title would be an entry of its own (listenerwire.EnvelopeSender.Title): " + titleWhyListenerWire,
		}},
	},
	"listenerwire/listenerwire.go LegionAgent holds listenerwire.LegionAgentEntry#1": {
		reads:   "a Legion agent registry entry",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyListenerWire, via: []string{"listenerwire.SessionInfo.Title"}}},
	},
	"listenerwire/listenerwire.go LegionAgentAnswer holds listenerwire.LegionAgent#1": {
		reads:   "a Legion agent registry entry",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyListenerWire, via: []string{"listenerwire.SessionInfo.Title"}}},
	},
	"listenerwire/listenerwire.go LegionAgentList holds listenerwire.LegionAgentAnswer#1": {
		reads:   "a Legion agent registry listing",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyListenerWire, via: []string{"listenerwire.SessionInfo.Title"}}},
	},
	"listenerwire/listenerwire.go LegionAgentBatch holds listenerwire.LegionAgentEntry#1": {
		reads:   "a batch of Legion agent registry entries",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyListenerWire, via: []string{"listenerwire.SessionInfo.Title"}}},
	},

	// Statements on session_titles, on an event's origin title and on route_roster's titles.
	"internal/dispatch/delivery/agents.go ResolveSessionTitles sql session_titles#1": {
		reads: "session_titles by its primary key",
		answers: []titleCensusAnswer{{
			answer: "every caller's",
			reason: "the statement ResolveSessionTitles runs on its caller's querier, under the policy of the request role where that caller is the request's (internal/dispatch/store/row_security_classes.go); each caller is an entry of its own (internal/dispatch/delivery/agents.go)",
			via:    []string{"delivery.ResolveSessionTitles"},
		}},
	},
	"internal/dispatch/delivery/agents.go QueueSessionTitles sql session_titles#1": {
		reads: "session_titles by its primary key, ResolveSessionTitles' statement queued on a caller's batch",
		answers: []titleCensusAnswer{{
			answer: "every caller's",
			reason: "the statement QueueSessionTitles queues on its caller's batch, which runs in the transaction the caller sends it on, under the policy of the request role where that transaction is the request's (internal/dispatch/store/row_security_classes.go); each caller is an entry of its own (internal/dispatch/delivery/agents.go)",
			via:    []string{"delivery.QueueSessionTitles"},
		}},
	},
	"internal/dispatch/delivery/groups.go actorTitle sql session_titles#1": {
		reads: "the title of the session a group write acts as, read as the owner by its id alone",
		answers: []titleCensusAnswer{{
			answer: "409 SESSION_GROUP_NAME_IS_SESSION_TITLE decided on the write's own session",
			mask:   "delivery.writeActor.refuseHidden",
			row:    "TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing",
		}},
	},
	"internal/dispatch/store/claimed_session.go sessionTitleFunctionBody sql session_titles#1": {
		reads:   "the upsert of events_session_title's body, as Go renders it",
		answers: []titleCensusAnswer{{answer: "none", reason: "TestTheSessionTitleTriggerIsTheBodyGoRenders alone reads it, to hold the migrated trigger to it, and the trigger writes the table and answers no reader (internal/dispatch/store/claimed_session.go)"}},
	},
	"internal/dispatch/store/claimed_session.go sessionTitleFunctionBody sql events origin session_title#1": {
		reads:   "the title of the inserted event's actor, in events_session_title's body as Go renders it",
		answers: []titleCensusAnswer{{answer: "none", reason: "TestTheSessionTitleTriggerIsTheBodyGoRenders alone reads it, to hold the migrated trigger to it, and the trigger writes the table and answers no reader (internal/dispatch/store/claimed_session.go)"}},
	},
	"internal/dispatch/store/session_titles_fill.go fillSessionTitlesBatch sql session_titles#1": {
		reads:   "the upsert of a batch of the boot fill",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyFill}},
	},
	"internal/dispatch/store/session_titles_fill.go fillSessionTitlesBatch sql events origin session_title#1": {
		reads:   "the newest stamped title of each session of a batch of the boot fill",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyFill}},
	},
	"internal/dispatch/legionfacts/feeds.go readEventPage sql events origin session_title#1": {
		reads:   "the title each event of a page of the Legion facts pass stamped",
		answers: []titleCensusAnswer{{answer: "issue_facts and issue_filings", reason: titleWhyLegionFacts}},
	},
	"internal/dispatch/legionfacts/feeds.go retitledSessions sql events origin session_title#1": {
		reads:   "each session's title before a page of the Legion facts pass",
		answers: []titleCensusAnswer{{answer: "issue_filings", reason: titleWhyLegionFacts}},
	},
	"internal/dispatch/legionfacts/independent/read.go readTitles sql events origin session_title#1": {
		reads: "each session's newest stamped title, for the independent Legion facts instrument",
		answers: []titleCensusAnswer{{
			answer:        "its report of hours, rounds and roots per issue",
			reason:        titleWhyCommandOnly + " (internal/dispatch/legionfacts/independent/cmd/main.go)",
			outsideServer: true,
		}},
	},
	"internal/dispatch/evals/independent/read.go readTitles sql events origin session_title#1": {
		reads: "each session's newest stamped title, for the independent evals instrument",
		answers: []titleCensusAnswer{{
			answer:        "its report of counts and measures",
			reason:        titleWhyCommandOnly + " (internal/dispatch/evals/independent/cmd/main.go)",
			outsideServer: true,
		}},
	},
	"internal/dispatch/api/agents_known.go knownSessionsOf sql route_roster title#1": {
		reads: "the title the stored copy of the listener's sessions holds for each session asked about",
		answers: []titleCensusAnswer{{
			answer: "GET /api/v1/agents/known and GET /api/v2/known-sessions: sessions[].title",
			mask:   "api.agentSessionSeen",
			row:    titleRowAgentsList,
		}},
	},
	"internal/dispatch/legion/metrics/testdata/main-6fe28d84/read_event_page.sql migration sql events origin session_title#1": {
		reads:   "the event actor's stamped session title in main's frozen readEventPage SQL",
		answers: []titleCensusAnswer{{answer: "none", reason: "only TestAPassKeepsMainsOtherStatements reads this frozen SQL, to compare the facts pass's statements with main's; it serves no reader (internal/dispatch/legionfacts/main_pass_oracle_test.go)"}},
	},

	// Migrations, their comments left out.
	"internal/dispatch/store/migrations/20261117100008_session_titles.up.sql migration sql session_titles#1": {
		reads:   "the table's creation",
		answers: []titleCensusAnswer{{answer: "none", reason: "it creates session_titles and answers no reader (internal/dispatch/store/migrations/20261117100008_session_titles.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261117100015_events_session_titles.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261128165808_row_security_session_titles.up.sql migration sql session_titles#1": {
		reads:   "session_titles' row security and its policy",
		answers: []titleCensusAnswer{{answer: "none", reason: "it turns on the table's row security and states its policy, the session rule every request-role read of it meets, and answers no reader (internal/dispatch/store/migrations/20261128165808_row_security_session_titles.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261202060310_events_session_title_owner.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261202060310_events_session_title_owner.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261202060310_events_session_title_owner.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261202060310_events_session_title_owner.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261203094538_events_session_title_claimed.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261203094538_events_session_title_claimed.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261203094538_events_session_title_claimed.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261203094538_events_session_title_claimed.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261203200909_events_session_title_tied.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261203200909_events_session_title_tied.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261203200909_events_session_title_tied.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261203200909_events_session_title_tied.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261206010101_priority_members_fields_trigger.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261206010101_priority_members_fields_trigger.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261206010101_priority_members_fields_trigger.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261206010101_priority_members_fields_trigger.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261206095646_row_security_priority_field_writers.up.sql migration sql session_titles#1": {
		reads:   "events_session_title's upsert",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261206095646_row_security_priority_field_writers.up.sql)"}},
	},
	"internal/dispatch/store/migrations/20261206095646_row_security_priority_field_writers.up.sql migration sql events origin session_title#1": {
		reads:   "the inserted event's title, which events_session_title upserts",
		answers: []titleCensusAnswer{{answer: "none", reason: titleWhyTrigger + " (internal/dispatch/store/migrations/20261206095646_row_security_priority_field_writers.up.sql)"}},
	},
}

// TestEverySessionTitleReadIsOnTheCensus lists, from the
// source at run time, every production read of a session's title, of four kinds, and requires
// each to be an entry of sessionTitleCensus, and each entry to be a read it finds:
//
//   - a Go read of a title: a selection of ActorOrigin.SessionTitle, which a write stamps, of
//     envoy.Session.Title, Dispatch's reading of a title the listener answers, or of a Title of a
//     struct of listenerwire, the listener's wire shapes; and a field of a struct that holds one
//     of those structs whole (or one that promotes such a title), which encoding/json writes out
//     with no read of its own. Whole values passed to interface-taking encoders and wrappers are
//     also listed, even for a local session with no holding field. The shared type information
//     identifies these declarations, so a pointer receiver, a promoted field and any local
//     variable spelling are read alike. A Title of another type is not a session title, and a
//     plain assignment's target is a write, not a read;
//   - a statement that reads, writes or defines session_titles;
//   - a statement that takes a title out of an actor's origin (events.actor->'origin'->>
//     'session_title'), and one that takes a title out of route_roster, the stored copy of the
//     listener's sessions: each statement of the module's sources (sqlStatementsByFunction, through
//     stringConstants), at its declaration and at every function that uses it; and each separate
//     statement or CREATE FUNCTION declaration in the module's .sql files, with comments left out.
//   - a use of delivery.ResolveSessionTitles, delivery.QueueSessionTitles or delivery.SessionTitle
//     (titleCensusLookups), found by the function's declaration in the server's sources, so a
//     renamed import, a call within package delivery that names it unqualified and a function
//     value that holds it are each a use; and outside the server's sources, by the import of
//     package delivery, including dot imports. Parser bindings exclude locals that shadow those
//     imported names.
//
// Each entry names every answer its read feeds, each with the row that drives it and the mask that
// holds it, or with a reason it gives no reader the title, which names a file of the module and
// may rest on two facts this test checks: that the read is in no source ./cmd/dispatch builds,
// and that the kinds of read its title reaches answers through are found. A row is a test of this
// package and a mask a declaration of the server's sources. What an entry says of an answer is
// proved by its row, not here: this test proves that no read is left out and no entry outlives
// its read. TestTheSessionTitleCensusFindsEachPlantedRead holds the walk to the shapes it must see
// and the shapes it must not.
func TestEverySessionTitleReadIsOnTheCensus(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	sites, err := sessionTitleSites(graph, moduleSources(t), moduleRoot)
	if err != nil {
		t.Fatal(err)
	}
	unlisted, stale := titleCensusGaps(sites, sessionTitleCensus)
	for _, site := range unlisted {
		where := site.file
		if site.line > 0 {
			where += ":" + strconv.Itoa(site.line)
		}
		t.Errorf("%s (%s) reads a session's title and is on no census entry: add it to sessionTitleCensus with each "+
			"answer it feeds, the row that drives that answer and the mask that holds it, or the reason it gives no reader the title",
			site.key(), where)
	}
	for _, key := range stale {
		t.Errorf("sessionTitleCensus lists %s, which the census does not find: delete it, or name the read that replaced it", key)
	}
	exists := func(path string) bool {
		_, err := os.Stat(filepath.Join(moduleRoot, filepath.FromSlash(path)))
		return err == nil
	}
	for _, problem := range titleCensusProblems(sessionTitleCensus, sites, titleCensusSymbols(graph), titleCensusRows(t, "."), exists) {
		t.Error(problem)
	}
	for _, site := range sites {
		for _, answer := range sessionTitleCensus[site.key()].answers {
			disposition := answer.row
			if answer.mask != "" {
				disposition = answer.mask + " (" + answer.row + ")"
			}
			if disposition == "" {
				disposition = "reason: " + answer.reason
			}
			t.Logf("%s -> %s: %s", site.key(), answer.answer, disposition)
		}
	}
	t.Logf("the census found %d reads of a session's title", len(sites))
}

// sessionTitleSites is every read of a session's title the census finds (see
// TestEverySessionTitleReadIsOnTheCensus): the Go reads, title calls and title-holding fields of
// graph's sources, typed; the statements of sources and the title calls of those of sources that
// graph does not hold; and the .sql files under root, the module's directory, from which sources'
// paths are read. Each is named by its path in the module, sorted by its key.
func sessionTitleSites(graph *lockGraph, sources []moduleSource, root string) ([]titleCensusSite, error) {
	seeds, err := titleCensusSeedsOf(graph)
	if err != nil {
		return nil, err
	}
	constants, err := stringConstants(sources)
	if err != nil {
		return nil, err
	}
	server := map[string]bool{}
	var sites []titleCensusSite
	for _, source := range graph.sources {
		file := titleCensusRelative(graph.root, source.path)
		server[file] = true
		sites = append(sites, titleCensusTyped(graph, seeds, source, file)...)
		sites = append(sites, titleCensusWholeValues(graph, seeds, source, file)...)
	}
	sites = append(sites, titleCensusStatements(sources, root, constants, server)...)
	sites = append(sites, titleCensusOutsideCalls(sources, root, server)...)
	for _, source := range sources {
		file := titleCensusRelative(root, source.path)
		sites = append(sites, titleCensusRuntimeCounts(source, file, server[file])...)
	}
	migrations, err := titleCensusMigrations(root)
	if err != nil {
		return nil, err
	}
	sites = append(sites, migrations...)
	slices.SortFunc(sites, func(a, b titleCensusSite) int { return strings.Compare(a.key(), b.key()) })
	for index := 1; index < len(sites); index++ {
		if sites[index].key() == sites[index-1].key() {
			return nil, fmt.Errorf("the census finds %s twice", sites[index].key())
		}
	}
	return sites, nil
}

// titleCensusRelative is path as a slash-separated path under root, the module's directory.
func titleCensusRelative(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(relative)
}

// titleCensusSeedsOf finds the census's seeds among the declarations graph type-checked, failing
// when one it reads by is gone, so a rename cannot leave the census reading nothing.
func titleCensusSeedsOf(graph *lockGraph) (titleCensusSeeds, error) {
	seeds := titleCensusSeeds{fields: map[*types.Var]string{}, functions: map[*types.Func]string{}, carriers: map[*types.TypeName]string{}}
	var structs []*types.TypeName
	for _, object := range graph.info.Defs {
		switch object := object.(type) {
		case *types.TypeName:
			if _, ok := object.Type().Underlying().(*types.Struct); ok && !object.IsAlias() && object.Pkg() != nil {
				structs = append(structs, object)
			}
		case *types.Func:
			if object.Pkg() != nil && object.Pkg().Path() == titleCensusDeliveryPackage && object.Signature().Recv() == nil &&
				slices.Contains(titleCensusLookups, object.Name()) {
				seeds.functions[object] = functionName(object)
			}
		}
	}
	for _, typeName := range structs {
		structure := typeName.Type().Underlying().(*types.Struct)
		path := typeName.Pkg().Path()
		label := typeName.Pkg().Name() + "." + typeName.Name()
		for index := range structure.NumFields() {
			field := structure.Field(index)
			switch {
			case field.Embedded():
			case path == titleCensusModelPackage && typeName.Name() == "ActorOrigin" && field.Name() == "SessionTitle",
				path == titleCensusEnvoyPackage && typeName.Name() == "Session" && field.Name() == "Title",
				path == titleCensusListenerPackage && typeName.Parent() == typeName.Pkg().Scope() && field.Name() == "Title":
				seeds.fields[field] = label + "." + field.Name()
			}
		}
	}
	for _, typeName := range structs {
		for _, name := range []string{"SessionTitle", "Title"} {
			object, _, _ := types.LookupFieldOrMethod(typeName.Type(), true, typeName.Pkg(), name)
			if field, ok := object.(*types.Var); ok {
				if _, seed := seeds.fields[field.Origin()]; seed {
					seeds.carriers[typeName] = typeName.Pkg().Name() + "." + typeName.Name()
				}
			}
		}
	}
	fields := slices.Collect(maps.Values(seeds.fields))
	for _, want := range []string{"model.ActorOrigin.SessionTitle", "envoy.Session.Title", "listenerwire.SessionInfo.Title"} {
		if !slices.Contains(fields, want) {
			return seeds, fmt.Errorf("the census finds no field %s, a title it reads by: point it at its replacement", want)
		}
	}
	functions := slices.Collect(maps.Values(seeds.functions))
	for _, name := range titleCensusLookups {
		if want := "delivery." + name; !slices.Contains(functions, want) {
			return seeds, fmt.Errorf("the census finds no function %s, a title lookup it reads by: point it at its replacement", want)
		}
	}
	return seeds, nil
}

// titleCensusEachDeclaration calls visit on each declaration of file with the name the census
// gives it: a function's or a method's (declaredFunctionName), a type's, or a package-level
// value's, the names of a declaration of several comma-joined.
func titleCensusEachDeclaration(file *ast.File, visit func(node ast.Node, where string)) {
	for _, declared := range file.Decls {
		switch declaration := declared.(type) {
		case *ast.FuncDecl:
			visit(declaration, declaredFunctionName(declaration))
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					visit(spec, spec.Name.Name)
				case *ast.ValueSpec:
					names := make([]string, len(spec.Names))
					for index, name := range spec.Names {
						names[index] = name.Name
					}
					visit(spec, strings.Join(names, ", "))
				}
			}
		}
	}
}

// titleCensusTyped is every typed read of source, one of graph's sources at file: each selection
// of a title field but a plain assignment's target, each use of a title lookup, and each struct
// field whose type holds a carrier, by value or through a pointer, a slice, an array, a map or a
// channel.
func titleCensusTyped(graph *lockGraph, seeds titleCensusSeeds, source moduleSource, file string) []titleCensusSite {
	var sites []titleCensusSite
	counts := map[string]int{}
	add := func(where, kind string, node ast.Node) {
		counts[where+" "+kind]++
		sites = append(sites, titleCensusSite{
			file: file, where: where, kind: kind, ordinal: counts[where+" "+kind],
			line: source.positions.Position(node.Pos()).Line, server: true,
		})
	}
	titleCensusEachDeclaration(source.file, func(node ast.Node, where string) {
		written := map[*ast.SelectorExpr]bool{}
		ast.Inspect(node, func(child ast.Node) bool {
			if assign, ok := child.(*ast.AssignStmt); ok && assign.Tok == token.ASSIGN {
				for _, target := range assign.Lhs {
					if selector, ok := ast.Unparen(target).(*ast.SelectorExpr); ok {
						written[selector] = true
					}
				}
			}
			return true
		})
		ast.Inspect(node, func(child ast.Node) bool {
			switch typed := child.(type) {
			case *ast.SelectorExpr:
				selection, ok := graph.info.Selections[typed]
				if !ok || selection.Kind() != types.FieldVal || written[typed] {
					break
				}
				if field, ok := selection.Obj().(*types.Var); ok {
					if label, seed := seeds.fields[field.Origin()]; seed {
						add(where, label, typed)
					}
				}
			case *ast.Ident:
				if fn, ok := graph.info.Uses[typed].(*types.Func); ok {
					if label, seed := seeds.functions[fn.Origin()]; seed {
						add(where, label, typed)
					}
				}
			case *ast.StructType:
				for _, field := range typed.Fields.List {
					for _, name := range titleCensusFieldIdents(field) {
						variable, ok := graph.info.Defs[name].(*types.Var)
						if !ok {
							continue
						}
						if label, holds := titleCensusCarrier(variable.Type(), seeds); holds {
							add(where, "holds "+label, name)
						}
					}
				}
			}
			return true
		})
	})
	return sites
}

// titleCensusFieldIdents is the identifiers field declares: its names, or for an embedded field the
// name of the type it embeds, which the type information records the field under.
func titleCensusFieldIdents(field *ast.Field) []*ast.Ident {
	if len(field.Names) > 0 {
		return field.Names
	}
	embedded := field.Type
	if star, ok := embedded.(*ast.StarExpr); ok {
		embedded = star.X
	}
	switch generic := embedded.(type) {
	case *ast.IndexExpr:
		embedded = generic.X
	case *ast.IndexListExpr:
		embedded = generic.X
	}
	switch name := embedded.(type) {
	case *ast.Ident:
		return []*ast.Ident{name}
	case *ast.SelectorExpr:
		return []*ast.Ident{name.Sel}
	}
	return nil
}

// titleCensusCarrier is the label of the carrier held, a field's type, holds, through any pointer,
// slice, array, map or channel, and whether it holds one.
func titleCensusCarrier(held types.Type, seeds titleCensusSeeds) (string, bool) {
	for {
		switch typed := types.Unalias(held).(type) {
		case *types.Pointer:
			held = typed.Elem()
		case *types.Slice:
			held = typed.Elem()
		case *types.Array:
			held = typed.Elem()
		case *types.Map:
			held = typed.Elem()
		case *types.Chan:
			held = typed.Elem()
		case *types.Named:
			label, carries := seeds.carriers[typed.Origin().Obj()]
			return label, carries
		default:
			return "", false
		}
	}
}

// titleCensusKinds is the kinds of title statement statement, one normalized statement, is.
func titleCensusKinds(statement string) []string {
	var kinds []string
	if titleCensusTableRead.MatchString(statement) {
		kinds = append(kinds, titleCensusTable)
	}
	if titleCensusOriginRead.MatchString(statement) {
		kinds = append(kinds, titleCensusOrigin)
	}
	if titleCensusRosterTable.MatchString(statement) && titleCensusRosterTitle.MatchString(statement) {
		kinds = append(kinds, titleCensusRoster)
	}
	return kinds
}

// titleCensusStatements keeps both the declaration of SQL and every function that uses it.
// Sharing a constant does not merge its consumers; adding a second statement to a listed
// declaration or function requires a second reviewed entry.
func titleCensusStatements(sources []moduleSource, root string, constants map[string]string, server map[string]bool) []titleCensusSite {
	var sites []titleCensusSite
	for _, source := range sources {
		file := titleCensusRelative(root, source.path)
		counts := map[string]int{}
		// A package-level constant's own name resolves to its text (literalText reads every
		// constant of the module), so sqlStatementsByFunction finds a constant's statement at its
		// name and again at its value: one declaration, read once. A second statement of other
		// text in the same value is still a site of its own.
		declared := map[string]bool{}
		for _, located := range sqlStatementsByFunction(source.file, constants) {
			where := cmp.Or(located.function, located.value)
			if where == "" {
				continue
			}
			if located.function == "" {
				if declared[where+"\x00"+located.statement] {
					continue
				}
				declared[where+"\x00"+located.statement] = true
			}
			for _, kind := range titleCensusKinds(located.statement) {
				counts[where+" "+kind]++
				sites = append(sites, titleCensusSite{file: file, where: where, kind: kind,
					ordinal: counts[where+" "+kind], server: server[file]})
			}
		}
	}
	return sites
}

// titleCensusOutsideCalls follows renamed and dot imports outside the server's typed graph.
// The parser's object bindings exclude locals that shadow an import or an imported function.
func titleCensusOutsideCalls(sources []moduleSource, root string, server map[string]bool) []titleCensusSite {
	var sites []titleCensusSite
	for _, source := range sources {
		file := titleCensusRelative(root, source.path)
		if server[file] {
			continue
		}
		local := ""
		for _, spec := range source.file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && path == titleCensusDeliveryPackage {
				local = "delivery"
				if spec.Name != nil {
					local = spec.Name.Name
				}
			}
		}
		if local == "" || local == "_" {
			continue
		}
		counts := map[string]int{}
		titleCensusEachDeclaration(source.file, func(node ast.Node, where string) {
			selected := map[*ast.Ident]bool{}
			ast.Inspect(node, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok {
					selected[selector.Sel] = true
				}
				return true
			})
			ast.Inspect(node, func(child ast.Node) bool {
				var name string
				switch node := child.(type) {
				case *ast.Ident:
					if local == "." && node.Obj == nil && !selected[node] {
						name = node.Name
					}
				case *ast.SelectorExpr:
					if qualifier, ok := node.X.(*ast.Ident); ok && local != "." && qualifier.Name == local && qualifier.Obj == nil {
						name = node.Sel.Name
					}
				}
				if !slices.Contains(titleCensusLookups, name) {
					return true
				}
				kind := "delivery." + name
				counts[where+" "+kind]++
				sites = append(sites, titleCensusSite{file: file, where: where, kind: kind,
					ordinal: counts[where+" "+kind], line: source.positions.Position(child.Pos()).Line})
				return true
			})
		})
	}
	return sites
}

// titleCensusMigrations enumerates each SQL statement or CREATE FUNCTION declaration separately.
// Ordinals count matching statements, so a second read in an already-listed file is unlisted.
func titleCensusMigrations(root string) ([]titleCensusSite, error) {
	var sites []titleCensusSite
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".sql") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		counts := map[string]int{}
		for _, statement := range titleCensusSQLStatements(string(text)) {
			for _, kind := range titleCensusKinds(statement) {
				counts[kind]++
				sites = append(sites, titleCensusSite{file: titleCensusRelative(root, path),
					where: "migration", kind: kind, ordinal: counts[kind]})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s for .sql files: %w", root, err)
	}
	return sites, nil
}

// titleCensusGaps is each read of sites census does not list, and each entry of census that names
// no read of sites, sorted.
func titleCensusGaps(sites []titleCensusSite, census map[string]titleCensusReview) (unlisted []titleCensusSite, stale []string) {
	found := map[string]bool{}
	for _, site := range sites {
		found[site.key()] = true
		if _, listed := census[site.key()]; !listed {
			unlisted = append(unlisted, site)
		}
	}
	for key := range census {
		if !found[key] {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	return unlisted, stale
}

// titleCensusProblems is what is wrong with census's entries, each naming its entry: an entry with
// no answer, and an answer that names nothing, both a row and a reason, neither, a row that no
// test of rows declares, a mask that names no declaration of symbols, a mask with no row, a reason
// that names no file exists answers, or a reason that rests on a fact of sites that does not hold.
func titleCensusProblems(census map[string]titleCensusReview, sites []titleCensusSite, symbols map[string]bool,
	rows map[string]map[string]bool, exists func(path string) bool,
) []string {
	byKey := map[string]titleCensusSite{}
	kinds := map[string]bool{}
	for _, site := range sites {
		byKey[site.key()] = site
		kinds[site.kind] = true
	}
	var problems []string
	for _, key := range slices.Sorted(maps.Keys(census)) {
		review := census[key]
		if review.reads == "" {
			problems = append(problems, key+": says nothing of what it reads")
		}
		if len(review.answers) == 0 {
			problems = append(problems, key+": names no answer: name each answer the read feeds, with its row or its reason")
		}
		for _, answer := range review.answers {
			what := key + " -> " + answer.answer
			switch {
			case answer.answer == "":
				problems = append(problems, key+": an answer of it names nothing")
			case answer.row != "" && (answer.reason != "" || len(answer.via) > 0 || answer.outsideServer):
				problems = append(problems, what+": names a row and a reason: name one")
			case answer.row != "":
				if !titleCensusRowDeclared(rows, answer.row) {
					problems = append(problems, what+": its row "+answer.row+" is no test this package declares")
				}
				if answer.mask != "" && !symbols[answer.mask] {
					problems = append(problems, what+": its mask "+answer.mask+" names no declaration of the server's sources")
				}
			case answer.mask != "":
				problems = append(problems, what+": names the mask "+answer.mask+" with no row that drives it: a mask holds an answer only with its row")
			case answer.reason == "":
				problems = append(problems, what+": names neither a row nor a reason")
			default:
				paths := titleCensusPath.FindAllString(answer.reason, -1)
				if len(paths) == 0 {
					problems = append(problems, what+": its reason names no file of the module that shows it")
				}
				for _, path := range paths {
					if !exists(path) {
						problems = append(problems, what+": its reason names "+path+", which the module does not hold")
					}
				}
				for _, kind := range answer.via {
					if !kinds[kind] {
						problems = append(problems, what+": its reason sends the title on through "+kind+", which no read the census finds is")
					}
				}
				if site, found := byKey[key]; answer.outsideServer && found && (site.server || site.where == "migration") {
					problems = append(problems, what+": its reason rests on the read being in no source ./cmd/dispatch builds, and the server builds "+site.file)
				}
			}
		}
	}
	return problems
}

// titleCensusRowDeclared reports whether row, "TestName" or "TestName/subtest/...", is a test rows
// declares, each subtest name a string its file spells.
func titleCensusRowDeclared(rows map[string]map[string]bool, row string) bool {
	parts := strings.Split(row, "/")
	literals, declared := rows[parts[0]]
	if !declared {
		return false
	}
	for _, part := range parts[1:] {
		if !literals[part] {
			return false
		}
	}
	return true
}

// titleCensusRows is every top-level test the test files of the package in dir declare, each with
// the strings its file spells, which a subtest is named by.
func titleCensusRows(t *testing.T, dir string) map[string]map[string]bool {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatalf("list the test files of %s: %v", dir, err)
	}
	fileSet := token.NewFileSet()
	rows := map[string]map[string]bool{}
	for _, name := range names {
		file, err := parser.ParseFile(fileSet, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		literals := map[string]bool{}
		ast.Inspect(file, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				if text, err := strconv.Unquote(literal.Value); err == nil {
					literals[text] = true
				}
			}
			return true
		})
		for _, declared := range file.Decls {
			if fn, ok := declared.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				rows[fn.Name.Name] = literals
			}
		}
	}
	return rows
}

// titleCensusSymbols is every name a mask may be: each function and method graph declares, as the
// graph names one (functionName), and each package-level constant, variable and type, as
// "<package>.<name>".
func titleCensusSymbols(graph *lockGraph) map[string]bool {
	symbols := map[string]bool{}
	for _, object := range graph.info.Defs {
		switch object := object.(type) {
		case *types.Func:
			if object.Pkg() != nil {
				symbols[functionName(object)] = true
			}
		case *types.Const, *types.Var, *types.TypeName:
			if object.Pkg() != nil && object.Parent() == object.Pkg().Scope() {
				symbols[object.Pkg().Name()+"."+object.Name()] = true
			}
		}
	}
	return symbols
}

// plantedTitleCensusSources is the module TestTheSessionTitleCensusFindsEachPlantedRead plants,
// keyed by import path: the four packages the census reads titles by, at their own paths, a
// package of the server that reads them in each shape the census must see and in the shapes it
// must not, and a command's package that the server does not import.
var plantedTitleCensusSources = map[string]string{
	titleCensusModelPackage: `package model

type ActorOrigin struct {
	SessionTitle string
	Host         string
}

type Actor struct {
	Kind   string
	ID     string
	Origin *ActorOrigin
}
`,
	titleCensusListenerPackage: `package listenerwire

type SessionInfo struct {
	SessionID string
	Title     string
}
`,
	titleCensusEnvoyPackage: `package envoy

import "github.com/sjawhar/envoy/listenerwire"

type Session struct {
	SessionID string
	Title     string
}

func sessionOf(info listenerwire.SessionInfo) Session {
	return Session{SessionID: info.SessionID, Title: info.Title}
}
`,
	titleCensusDeliveryPackage: `package delivery

func ResolveSessionTitles(ids []string) map[string]string { return map[string]string{} }

func QueueSessionTitles(batch *[]string, ids []string) map[string]string { return map[string]string{} }

func SessionTitle(titles map[string]string, session string) string {
	if title, ok := titles[session]; ok {
		return title
	}
	return session
}

type ParentAgents struct{ titles map[string]string }

func (p *ParentAgents) Value(session string) string { return SessionTitle(p.titles, session) }

func titled(query func(string)) { query("select title from session_titles where session_id = $1") }
`,
	"planted/api": `package api

import (
	dl "github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueRow struct{ Title string }

type listed struct {
	dispatchenvoy.Session
	Open int
}

type holder struct{ session *dispatchenvoy.Session }

func renamedImport(ids []string) map[string]string { return dl.ResolveSessionTitles(ids) }

func queued(batch *[]string, ids []string) map[string]string { return dl.QueueSessionTitles(batch, ids) }

func aliased(titles map[string]string) string {
	name := dl.SessionTitle
	return name(titles, "s")
}

func (h *holder) pointerReceiver() string { return h.session.Title }

func localSpelling(target dispatchenvoy.Session) string { return target.Title }

func localWhole(encode func(any)) {
	local := dispatchenvoy.Session{}
	encode(local)
	encode(&local)
	encode(local.Title)
	encode(issueRow{})
}

func promoted(row listed) string { return row.Title }

func stamped(actor model.Actor) string { return actor.Origin.SessionTitle }

func written(origin *model.ActorOrigin) { origin.SessionTitle = "set, not read" }

func unrelated(issue issueRow) string { return issue.Title }

func independentSlice() int {
	independent := []func(){}
	return len(independent)
}
`,
	"planted/independent": `package independent

import d "github.com/sjawhar/envoy/internal/dispatch/delivery"

func readTitles(query func(string)) { query("select actor->'origin'->>'session_title' from events") }

func name(titles map[string]string) string { return d.SessionTitle(titles, "s") }

func queue(batch *[]string) map[string]string { return d.QueueSessionTitles(batch, nil) }

func shadowed() string {
	d := struct{ SessionTitle func() string }{SessionTitle: func() string { return "unrelated" }}
	return d.SessionTitle()
}
`,
	"planted/dotted": `package dotted

import . "github.com/sjawhar/envoy/internal/dispatch/delivery"

func name(titles map[string]string) string { return SessionTitle(titles, "s") }

func shadowed() string {
	SessionTitle := func() string { return "local, not the import" }
	return SessionTitle()
}
`,
	"planted/bench": "package bench\n\nvar countedTables = []string{\"issues\", \"session_titles\"}\n\nfunc existingTables(tables []string) []string { return tables }\n\nfunc count(query func(string)) {\n held := existingTables(countedTables)\n for _, table := range held { query(`select count(*) from `+table) }\n}\n",
}

// plantedTitleCensusMigrations are the .sql files the planted module holds: one that creates
// session_titles, and one that names it in a comment alone.
var plantedTitleCensusMigrations = map[string]string{
	"planted/migrations/0001_titles.up.sql": "-- session_titles, named in a comment\ncreate table session_titles (session_id text primary key);\nselect title from session_titles;\n",
	"planted/migrations/0002_noted.up.sql":  "-- reads session_titles, in a comment alone\nselect 1;\n",
}

// plantedTitleCensusModule writes the planted module into a directory of the test's own and answers
// the graph of what planted/api imports, built through the copy-lock guard's importer as
// buildCopyLockGraph builds the server's (newLockGraph), and every planted file parsed, as
// moduleSources parses the module.
func plantedTitleCensusModule(t *testing.T) (*lockGraph, []moduleSource) {
	t.Helper()
	root := t.TempDir()
	listed := map[string]listedPackage{}
	for path, source := range plantedTitleCensusSources {
		dir := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "planted.go"), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		listed[path] = listedPackage{ImportPath: path, Dir: dir, GoFiles: []string{"planted.go"}, Module: &struct{ Main bool }{Main: true}}
	}
	for path, text := range plantedTitleCensusMigrations {
		file := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	modules := &moduleImporter{
		fset:     token.NewFileSet(),
		listed:   listed,
		exported: plantedImports{},
		checked:  map[string]*types.Package{},
		info: &types.Info{
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
	}
	if _, err := modules.Import("planted/api"); err != nil {
		t.Fatalf("type-check the planted module: %v", err)
	}
	if len(modules.problems) > 0 {
		t.Fatalf("type-check the planted module: %v", modules.problems)
	}
	constants, err := stringConstants(modules.sources)
	if err != nil {
		t.Fatal(err)
	}
	fileSet := token.NewFileSet()
	var sources []moduleSource
	for _, path := range slices.Sorted(maps.Keys(plantedTitleCensusSources)) {
		name := filepath.Join(root, filepath.FromSlash(path), "planted.go")
		file, err := parser.ParseFile(fileSet, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		sources = append(sources, moduleSource{path: name, file: file, positions: fileSet})
	}
	return newLockGraph(root, modules, constants), sources
}

// TestTheSessionTitleCensusFindsEachPlantedRead is the census's negative controls, over the planted
// module (plantedTitleCensusSources), walked by the functions TestEverySessionTitleReadIsOnTheCensus
// walks the module with. The walk finds each read of a title the planted server makes, by the
// declaration it reads: a lookup through a renamed import, through a function value that holds it
// and unqualified within package delivery, and the lookup a caller's batch queues; a Title through
// a pointer receiver, a local variable of any name and a promoted field; the stamped origin; each
// field that holds a listener session whole; a statement on session_titles; a command's statement
// on an event's origin title and its lookups through an import of its own name, outside the
// server; and a migration's statement, but not its comment. It finds no Title of another type, no
// write of a title, and nothing of a local variable named independent. Over a reviewed table that
// leaves out the aliased lookup and keeps an entry of a function renamed away, the census names
// those two and nothing else; and the review check refuses a reason that rests on a read being
// outside the server where it is not, a mask with no row, a reason that names no file, and a row no
// test declares.
func TestTheSessionTitleCensusFindsEachPlantedRead(t *testing.T) {
	t.Parallel()
	graph, sources := plantedTitleCensusModule(t)
	sites, err := sessionTitleSites(graph, sources, graph.root)
	if err != nil {
		t.Fatal(err)
	}
	const (
		delivery = titleCensusDeliveryPackage + "/planted.go "
		aliased  = "planted/api/planted.go aliased delivery.SessionTitle#1"
		renamed  = "planted/api/planted.go renamedAway delivery.ResolveSessionTitles#1"
		outside  = "planted/independent/planted.go readTitles sql events origin session_title#1"
		stamped  = "planted/api/planted.go stamped model.ActorOrigin.SessionTitle#1"
	)
	want := []string{
		delivery + "ParentAgents.Value delivery.SessionTitle#1",
		delivery + "titled sql session_titles#1",
		titleCensusEnvoyPackage + "/planted.go sessionOf listenerwire.SessionInfo.Title#1",
		titleCensusModelPackage + "/planted.go Actor holds model.ActorOrigin#1",
		aliased,
		"planted/api/planted.go holder holds envoy.Session#1",
		"planted/api/planted.go holder.pointerReceiver envoy.Session.Title#1",
		"planted/api/planted.go listed holds envoy.Session#1",
		"planted/api/planted.go localSpelling envoy.Session.Title#1",
		"planted/api/planted.go localWhole passes envoy.Session#1",
		"planted/api/planted.go localWhole passes envoy.Session#2",
		"planted/api/planted.go localWhole envoy.Session.Title#1",
		"planted/api/planted.go promoted envoy.Session.Title#1",
		"planted/api/planted.go queued delivery.QueueSessionTitles#1",
		"planted/api/planted.go renamedImport delivery.ResolveSessionTitles#1",
		stamped,
		"planted/independent/planted.go name delivery.SessionTitle#1",
		"planted/independent/planted.go queue delivery.QueueSessionTitles#1",
		outside,
		"planted/dotted/planted.go name delivery.SessionTitle#1",
		"planted/bench/planted.go count sql session_titles runtime count#1",
		"planted/migrations/0001_titles.up.sql migration sql session_titles#1",
		"planted/migrations/0001_titles.up.sql migration sql session_titles#2",
	}
	slices.Sort(want)
	found := make([]string, len(sites))
	for index, site := range sites {
		found[index] = site.key()
	}
	if !slices.Equal(found, want) {
		t.Fatalf("the census finds over the planted module:\n\t%s\nwant:\n\t%s", strings.Join(found, "\n\t"), strings.Join(want, "\n\t"))
	}
	// Keeping the first read of an already-reviewed file cannot excuse a second statement.
	secondRead := "planted/migrations/0001_titles.up.sql migration sql session_titles#2"
	firstOnly := map[string]titleCensusReview{}
	for _, key := range want {
		if key != secondRead {
			firstOnly[key] = titleCensusReview{}
		}
	}
	if missing, stale := titleCensusGaps(sites, firstOnly); len(missing) != 1 || missing[0].key() != secondRead || len(stale) != 0 {
		t.Errorf("adding a second statement in the listed migration gives unlisted %v, stale %v; want only %s", missing, stale, secondRead)
	}

	planted := "a planted reason (planted/api/planted.go)"
	census := map[string]titleCensusReview{}
	for _, key := range want {
		if key != aliased {
			census[key] = titleCensusReview{reads: "a planted read", answers: []titleCensusAnswer{{answer: "a planted answer", reason: planted}}}
		}
	}
	census[renamed] = titleCensusReview{reads: "a planted read", answers: []titleCensusAnswer{{answer: "a planted answer", reason: planted}}}
	unlisted, stale := titleCensusGaps(sites, census)
	if len(unlisted) != 1 || unlisted[0].key() != aliased || !slices.Equal(stale, []string{renamed}) {
		keys := make([]string, len(unlisted))
		for index, site := range unlisted {
			keys[index] = site.key()
		}
		t.Errorf("over a table without %s and with %s, the census names unlisted %v and stale %v, want those two alone", aliased, renamed, keys, stale)
	}

	exists := func(path string) bool {
		_, err := os.Stat(filepath.Join(graph.root, filepath.FromSlash(path)))
		return err == nil
	}
	rows := map[string]map[string]bool{"TestPlanted": {"held": true}}
	census[outside] = titleCensusReview{reads: "a planted read", answers: []titleCensusAnswer{{answer: "a planted answer", reason: planted, outsideServer: true}}}
	if problems := titleCensusProblems(census, sites, titleCensusSymbols(graph), rows, exists); len(problems) > 0 {
		t.Fatalf("the planted table's entries are refused: %v", problems)
	}
	// Each refused answer is one problem: a reason that rests on a server read being outside the
	// server, a mask with no row, a reason that names no file, a row no test declares, and a mask
	// that names no declaration.
	refused := map[string]titleCensusAnswer{}
	refused[stamped] = titleCensusAnswer{answer: "a planted answer", reason: planted, outsideServer: true}
	refused[delivery+"titled sql session_titles#1"] = titleCensusAnswer{answer: "a planted answer", mask: "delivery.SessionTitle"}
	refused["planted/api/planted.go localSpelling envoy.Session.Title#1"] = titleCensusAnswer{answer: "a planted answer", reason: "a reason that names no file"}
	refused["planted/api/planted.go promoted envoy.Session.Title#1"] = titleCensusAnswer{answer: "a planted answer", row: "TestPlanted/unheld"}
	refused["planted/api/planted.go renamedImport delivery.ResolveSessionTitles#1"] = titleCensusAnswer{answer: "a planted answer", row: "TestPlanted/held", mask: "delivery.NoSuchMask"}
	for key, answer := range refused {
		census[key] = titleCensusReview{reads: "a planted read", answers: []titleCensusAnswer{answer}}
	}
	problems := titleCensusProblems(census, sites, titleCensusSymbols(graph), rows, exists)
	for key := range refused {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, key+" ") }) {
			t.Errorf("the review check passes the refused answer of %s: %v", key, problems)
		}
	}
	if len(problems) != len(refused) {
		t.Errorf("the review check names %d problems, want one for each of the %d refused answers: %v", len(problems), len(refused), problems)
	}
}
