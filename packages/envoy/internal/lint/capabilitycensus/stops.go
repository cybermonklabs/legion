package capabilitycensus

import (
	_ "embed"
	"maps"
)

// Census is where the rule stops, each stop with its reason: a stop is a function, a refusal or a
// (route, function) pair the census does not count, because no step can meet it or no read can
// judge it. A stop holds only what its reason was written for: a site stop the refusals it counts,
// and a walk, a route or a writer stop the lines Held pins for it, so a refusal or a caller added
// beneath one cannot pass unseen.
type Census struct {
	// Walk are the functions of the server the walk does not enter, by name ("api.server.asOfGate").
	Walk map[string]WalkStop
	// Sites are the refusals the census does not count, by the function that makes them and their
	// code; an access predicate's not-found is keyed by the predicate's name, and a function that
	// resolves a path value by "" for each code it makes. A stop holds only as many refusals of its
	// code as it counts, each one whose code the function's own body names: a refusal whose code a
	// parameter brings is counted as any other.
	Sites map[string]map[string]SiteStop
	// Literals are the site stops at the refusals of a code that one function literal makes, named
	// by the function that declares it and the code, since a literal's name holds its line.
	Literals []LiteralStop
	// Routes are the (route, function) pairs the census does not count on that route, by the route
	// ("<METHOD> <pattern>") and the function.
	Routes map[string]map[string]RouteStop
	// Held pins what each walk, route, writer and at-call stop holds, one line per item:
	// "<stop>\t<item>\t<count>", where the stop is "walk <name>", "route <METHOD pattern> <name>",
	// "writer <name>" or "atcall <rule>" (a rule a judge names with ruleAtCallOf, which counts as
	// reached), and the item is "<function> <code>", the refusals of that code the function makes
	// in or beneath the stop, or "caller <function>", the calls of the stopped function a function
	// makes: anywhere in the program for a walk stop, in the route's walk for a route stop, and
	// none for a writer, which is called wherever a refusal is written, or for an at-call rule.
	Held string
}

// WalkStop is a walk stop and why the census counts nothing in or beneath its function. Drops
// marks one whose reason is that an error is dropped, which holds only while that is so (drops).
type WalkStop struct {
	Reason string
	Drops  Drop
}

// Drop is how a stop whose reason is that an error is dropped drops it.
type Drop int

const (
	// DropsOwn is a stopped function that drops the errors of what it calls: each of its own
	// returns answers nil or its context's Err().
	DropsOwn Drop = iota + 1
	// DroppedByCallers is a stopped function whose callers drop its error: none returns it, wraps
	// it, keeps it in a field or a value it builds, or hands it to an error writer.
	DroppedByCallers
)

// SiteStop is a site stop: how many refusals of its code its function makes, and why the census
// counts none of them.
type SiteStop struct {
	Count  int
	Reason string
}

// LiteralStop is a site stop at the Count refusals of Code that one function literal In declares
// makes.
type LiteralStop struct {
	In, Code string
	Count    int
	Reason   string
}

// RouteStop is a stop of the census at a (route, entry) or (route, rule) pair. AtCall names the
// rule the route's judge names at-call that the step ends at, for a general route stop; it is
// empty for an entry no input of the step and no stored row can make refuse. Drops marks one
// whose reason is that an error is dropped, as a walk stop's does.
type RouteStop struct {
	Reason, AtCall string
	Drops          Drop
}

// Stops is the census of the server's routes.
var Stops = Census{
	Walk:     walkStops,
	Sites:    siteStops,
	Literals: literalStops,
	Routes:   routeStops,
	Held:     stopsHeld,
}

// stopsHeld is what each stop of Stops holds (Census.Held). CAPABILITY_CENSUS_HELD_OUT=<path>
// makes the census write the lines it finds there, to be read against each stop's reason before
// they replace these.
//
//go:embed stops_held.txt
var stopsHeld string

// walkStops are the functions of the server the walk does not enter, but the writers.
var walkStops = map[string]WalkStop{
	"api.checkGoingArguments":       {Reason: "the tool schema judges the call's shape, which the capability route refuses 400 INVALID_BODY before any step"},
	"api.server.keyedWrites":        {Reason: "the keyed layer judges the request's Idempotency-Key, which no step sends"},
	"api.server.refuseChangedLogin": {Reason: "it judges the request's Dispatch-Login header, which no step sends"},
	"api.server.withinGoingRun":     {Reason: "a step is judged as the call made for no going run"},
	"api.server.asOfGate":           {Reason: "it answers an as_of query, which the going call never sends"},
	"api.server.optionalActor":      {Reason: "the caller's own resolution, which runs for the capability request itself"},
	"api.server.queueIssueComment":  {Reason: "the system actor's comment of a status-change option, at a visibility the code fixes: the graph writes beneath it are over a node and words the server builds, and policy.actor reaches the words only as a code span cut to 64 runes"},
	"api.server.checkBlockAttributes": {Reason: "it makes no refusal of its own and is reached only by the results route's resolution, before its transaction (resolveCheck) " +
		"and in its redo with nothing held (recordResultWithFreshWords), so no live write of its own is open on the document and the closed-issue refusal of a " +
		"write's fork read (joinRead, readFork, allowInjectOf) is never met; its other refusals (DOCUMENT_UNLOADABLE, DOC_SCHEMA, INVALID_MARKDOWN, " +
		"REQUEST_TOO_LARGE) answer stored state no write of this server produces; the attributes it reads are what refuseCheckProvedByCI's at-call judges"},
	"api.server.missingDocumentAnswer":   {Reason: "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"},
	"api.seenBy":                         {Reason: "a viewer filter: its access predicate (access.CredentialCovers) leaves out of an answer's body what the caller may not read, and answers no not-found"},
	"docs.LoggedError":                   {Reason: "it renders an error for the operator's log line, and refuses nothing"},
	"api.server.readThroughPullRequests": {Drops: DropsOwn, Reason: "it stores what GitHub says about a commit's pull requests after the result's own transaction committed; a failure is only logged"},
	"api.scanSearchRows": {Reason: "it reads search hits into an answer's body, as the related-item check of a write's advice does after its commit: a snippet's tree the parse refuses " +
		"is logged and the hit answered with its plain tree, so it refuses nothing"},
	"api.storedMarkdown":     {Drops: DropsOwn, Reason: "the near-copy gate's reading of a spec as the store would hold it: markdown the parse or the render refuses is handed back as it came, so it refuses nothing"},
	"api.readDocumentBlocks": {Drops: DropsOwn, Reason: "the advice's count of a document's blocks: markdown the parse refuses leaves the count out of the advice, so it refuses nothing"},
	"api.server.anchorBlock": {Drops: DropsOwn, Reason: "the anchor's block position in a write's read-back: a document it cannot read leaves the answer without the position, and it returns only the request's own context error, so it refuses nothing"},
	"api.decodeV2Body":       {Reason: "the decoder judges the request's shape, and judgeStep decodes the step's body through it"},
	"api.builtDisplayTree":   {Drops: DropsOwn, Reason: "it answers a text's display tree and drops any refusal of pmdoc.DisplayJSONOf's parse, so no refusal beneath it reaches an answer"},
	"api.judgedDisplayExact": {Drops: DropsOwn, Reason: "it answers whether the parse takes a text whole and drops any refusal of pmdoc.DisplayExact's parse, so no refusal beneath it reaches an answer"},
	"api.server.storeDisplayTreesIn": {Drops: DropsOwn, Reason: "it hands the store of the display trees of the texts a committed write stored to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.server.storeEventDisplayTrees": {Drops: DropsOwn, Reason: "it hands the store of the display trees of the texts the published events carry to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.displayTreeReader.storeOf": {Drops: DropsOwn, Reason: "it hands the store of the display trees a read built for itself to storeTreesDetached, " +
		"detached work whose failure is logged, so no refusal beneath it is the call's answer"},
	"api.drainingWriter.begin": {Reason: "the drain's answer to a body past the route's limit (BodyLimit), that limit's 413: judgeStep holds a step's JSON body to the same limit (decodeV2Body), " +
		"and an upload's step comes in a capability request held to a JSON body's limit, below an upload's"},
}

// siteStops are the refusals of the server the census does not count, by the function that makes
// them and their code (an access predicate's not-found by the predicate's name), each with how
// many of them the function makes: the reason holds for those alone, so a function that makes
// another number of them is reported, a refusal of the same code added beside them included.
var siteStops = map[string]map[string]SiteStop{
	"api.lockPatchOwnersAndParent": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.planStatusChange":  {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt, which no read can judge"}},
	"api.server.answerContendedClaim": {
		"CLAIM_CONTENDED": {Count: 1, Reason: "a bounded retry whose claim holder another writer moved at every attempt, which no read can judge"},
	},
	"api.server.recordResultWithFreshWords": {"CHECK_CONTENDED": {Count: 1, Reason: "a bounded retry whose check another writer reworded at every attempt, which no read can judge"}},
	"api.server.writeComment":               {"ROUTE_CHANGED": {Count: 1, Reason: "a bounded retry whose delivery route another writer moved at every attempt (resolveThenLock), which no read can judge"}},
	"api.server.deliverMessageResuming":     {"MESSAGE_TARGET_CHANGED": {Count: 1, Reason: "a bounded retry whose target another writer moved at every attempt (resolveThenLock), which no read can judge"}},
	"api.server.writeIssue":                 {"RANK_CONTENDED": {Count: 1, Reason: "a bounded retry whose board placement another writer moved at every attempt, which no read can judge"}},
	"api.writeReasoningNodes": {
		"NODE_GONE": {Count: 1, Reason: "the store's write finds the document a lens stands on removed while the write waited for the issue's owner lock (graphstore.NoDocumentRowError), another writer's change, which no read can judge"},
	},
	"api.server.syncProjectSources": {
		"SOURCE_NOT_FOUND": {Count: 1, Reason: "the import's own listing of the project's sources, which the sync reaches only after projectSourcesRefusal read them: only another writer's removal of every source in between makes it refuse, which no read can judge"},
	},
	"api.writeExternalLinks": {
		"EXTERNAL_LINK_TAKEN": {Count: 1, Reason: "the unique index's own branch, the answer to a race after refuseTakenExternalLinks read the links' owners in the write's read phase"},
	},
	"api.server.createProjectFrom": {
		"PROJECT_EXISTS": {Count: 2, Reason: "each unique index's own branch, the answer to a race after heldProjectKeyRefusal read both rows the indexes guard in the write's transaction"},
	},
	"api.markStatusChangeFinished":   {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.resumedStatusChange": {"KEY_IN_FLIGHT": {Count: 1, Reason: keyedReason}},
	"api.server.readIssueCreate": {
		"access.CredentialCovers": {Count: 1, Reason: "the read of the body-named project, a target readStepTargets judges, which answers at-call TARGET_NOT_READABLE where it is missing or unreadable"},
	},
	"api.server.createIssueFrom": {
		"ROLE_HOLDER_FORBIDDEN": {Count: 1, Reason: "the refusal of an outage create (outage set) whose caller is not the project's proven daemon: only the outage route sets one, and POST /api/v2/issues passes none, so no step meets it"},
	},
	"api.FindNodeUnderIssue": {
		"NOT_FOUND": {Count: 2, Reason: "the read of a lens's on or triggered_by, a body-named row readStepTargets judges as a target, which answers an address that decodes to no node, a missing node and one the caller may not see alike"},
	},
	// The resolution of a path's targets, which judgeStep answers through the same cores: their
	// not-found answer and the caller's read rule alone. Each other refusal they make or reach
	// counts as a rule of each route whose handler reaches them.
	"api.server.resolvePathValue":       {"": {Count: 1, Reason: targetReason}},
	"api.server.requireIssueV2":         {"ISSUE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireAskV2":           {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.askV2ByID":              {"ASK_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireCommentV2":       {"COMMENT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireMessageV2":       {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireReadMessageV2":   {"MESSAGE_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.requireResultV2":        {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.readRetractedResult":           {"RESULT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.loadArtifactRowByIDWith":       {"ARTIFACT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.loadProject":            {"PROJECT_NOT_FOUND": {Count: 1, Reason: targetReason}},
	"api.server.callerReads":            {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.server.readsDocumentProjectOf": {"api.viewerReads": {Count: 1, Reason: targetReason}},
	"api.v2Decoder.readJSONBytes": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated text answer's body that is no JSON text: " +
		"a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps), which judgeStep reads without a content type"}},
	"api.readDelegatedV1Body": {"DELEGATION_ONLY_TOKEN": {Count: 1, Reason: "the refusal of a delegated /api/v1 text answer's body that is no JSON text, " +
		"and no step is a /api/v1 route's: the census covers the going catalogue's /api/v2 bindings and the non-GET /api/v2 rows with a CLI binding alone " +
		"(checker.rows), and a step's body is JSON, json.Marshal's encoding of its planned body (goingSteps, cliBindingSteps)"}},
}

// targetReason is why the census does not count the not-found answer of a path target, and the
// caller's read rule of one.
const targetReason = "the resolution of a path target, which judgeStep reads through the same core and answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"

// keyedReason is why the census does not count the keyed layer's refusals.
const keyedReason = "the keyed layer's refusal of a request whose Idempotency-Key another request holds, which no step sends"

// literalStops are site stops at the refusals of one function literal, named by the function that
// declares it and the code it makes, since a literal's name holds its line, each with how many of
// them the literal makes, held to that count as a site stop is.
var literalStops = []LiteralStop{
	{"api.queueDeletedPostSettlement", "DELETE_CONTENDED", 1, "the settle's Query callback refuses a send another writer moved while the delete was written, which no read can judge"},
	{"api.server.commentActionAs", "ALREADY_ACTIONED", 1, "the update's Exec callback answers a race over its affected-row count; the inline check of a decided suggestion before it is the stored-row rule"},
	{"api.queueRequestKeyRecovery", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.queueStatusChangeStep", "KEY_IN_FLIGHT", 1, keyedReason},
	{"api.server.refuseUploadToAClosedIssue", "ISSUE_NOT_FOUND", 1, "the upload gate's not-found of its issue is the target's answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
}

// routeStops are the (route, entry) and (route, rule) pairs the census does not count on that
// route, each with its reason; a general route stop names the at-call its step ends at, which the
// route's judge must name.
var routeStops = map[string]map[string]RouteStop{
	"PATCH /api/v2/issues/{key}":           issuePatchStops,
	"PATCH /api/v2/asks/{id}":              withStops(runOnlyWrites, askRewordStops),
	"PATCH /api/v2/comments/{id}":          withStops(runOnlyWrites, commentEditStops),
	"DELETE /api/v2/comments/{id}":         withStops(runOnlyWrites, commentDeleteStops),
	"PATCH /api/v2/messages/{id}":          withStops(runOnlyWrites, messageCorrectionStops),
	"DELETE /api/v2/messages/{id}":         withStops(runOnlyWrites, messageCorrectionStops, messageDeleteStops),
	"POST /api/v2/issues/{key}/comments":   withStops(commentNodeWrites, anchorWrites, commentCreateStops),
	"POST /api/v2/issues":                  issueCreateStops,
	"POST /api/v2/artifacts/{id}/comments": withStops(commentNodeWrites, anchorWrites, commentCreateStops),
	"POST /api/v2/issues/{key}/asks":       withStops(anchorWrites, askCreateStops),
	"POST /api/v2/artifacts/{id}/asks":     withStops(anchorWrites, askCreateStops),
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":    {Reason: askTransitionReason},
		"asks.Settled.Queue":        {Reason: askTransitionReason},
		"docs.WriteAskResolution":   {Reason: askTransitionReason},
		"docs.WriteAskResolutionAt": {Reason: askTransitionReason},
		"docs.Ledger.Commit":        {Reason: askTransitionCommitReason},
		"docs.Ledger.CommitReading": {Reason: askTransitionCommitReason},
		"specform.ExtractDocument": {Reason: "the form of The Spec an approval request's answer judges each document it names by (approvalDocuments, which the judge calls): " +
			"its refusals are over stored version text the parser refuses, stored state no write of this server produces"},
	},
	"PUT /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Reason: askFollowReason},
		"graphstore.QueueCaused": {Reason: askFollowReason},
	},
	"DELETE /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Reason: "only a follow reaches it (writeAskFollower's follow branch); an unfollow never does"},
		"graphstore.QueueCaused": {Reason: "the retraction an unfollow states on the ask's node, over nodes the server builds from the path's ask and session"},
	},
	"POST /api/v2/issues/{key}/results": {
		"api.server.refuseUnknownCommit":         afterProvedByCI,
		"api.issuesOpenForResult":                afterProvedByCI,
		"api.indexedCheckBlock":                  afterProvedByCI,
		"api.server.recordResultUnderOwnerLocks": afterProvedByCI,
		"api.server.refuseResultScreenshots":     afterProvedByCI,
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		"architecture.Importer.Sync":        {Reason: architectureImportReason},
		"architecture.Importer.SyncProject": {Reason: architectureImportReason},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"docs.Service.NamedVersion":    {Reason: "the edit's named version, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Service.SnapshotVersion": {Reason: "the edit's snapshot, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Ledger.Commit":           {Reason: "the commit of the edit's document writes, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"graphstore.QueueCaused":       {Reason: "the version's block index under its event, which the write reaches only after ApplyOps, named at-call on every edit", AtCall: "docs.Service.ApplyOps"},
		"docs.Service.AcquireConditionalEdit": {Reason: "the bound of the conditional edits that wait on one document, which only the edits waiting at the call decide, " +
			"as a lock not taken in time: no read can judge it"},
	},
	"POST /api/v2/artifacts/{id}/approval-requests": approvalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {Reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event"},
	},
	"DELETE /api/v2/artifacts/{id}": {
		"graphstore.Write":       {Reason: removalNodesReason},
		"graphstore.QueueNodes":  {Reason: removalNodesReason},
		"graphstore.QueueCaused": {Reason: removalNodesReason},
		"graphstore.WriteState":  {Reason: removalNodesReason},
	},
	"PUT /api/v2/comments/{id}/state": {
		"docs.Service.NamedVersion":   {Reason: "the accepted suggestion's named version, which the write reaches only after AcceptSuggestion, named at-call", AtCall: "docs.Service.AcceptSuggestion"},
		"docs.Service.SuggestionKind": {Reason: "stored state: both branches ignore its ErrAnchorMissing, and its other refusals are DOC_SCHEMA and the document read's own, which no write of this server produces"},
		"graphstore.QueueCaused": {Reason: "the accepted version's block index (commitArtifactVersionEvent), which the write reaches only after AcceptSuggestion, named at-call",
			AtCall: "docs.Service.AcceptSuggestion"},
		"docs.Ledger.Commit": {Reason: "the ledger's commit refuses only the document writes it applies: on this route an accept's, a reject's and the margin record's, " +
			"which the judge names at-call (AcceptSuggestion, RejectSuggestion, ProjectMark); a state of a thread anchored nowhere commits no document write"},
	},
	"POST /api/v2/issues/{key}/messages":         messageCreateStops,
	"POST /api/v2/agents/{session_id}/messages":  messageCreateStops,
	"POST /api/v2/messages/{id}/replies":         messageReplyStops,
	"POST /api/v2/issues/{key}/artifacts":        uploadStops,
	"POST /api/v2/projects/{key}/artifacts":      uploadStops,
	"POST /api/v2/agents/{session_id}/artifacts": uploadStops,
}

// approvalRequestStops are the entries and rules POST /api/v2/artifacts/{id}/approval-requests
// reaches that no input of a step and no row a write of this server stores can make refuse, or
// whose refusal is no answer of the call.
var approvalRequestStops = map[string]RouteStop{
	"api.server.issueCoverage": {Drops: DroppedByCallers, Reason: "the coverage the answer carries, which approvalCoverage reads before the request's transaction: " +
		"it logs a read of it that fails and records the request all the same, so no refusal of it is the call's answer"},
	"specform.ExtractDocument": {Reason: "the form of The Spec's parse of the stored version text the request names, which the judge reaches through refuseSpecForm: " +
		"it refuses only stored text the parser refuses, which no write of this server produces"},
	"graphstore.QueueNodes":     {Reason: approvalNodesReason},
	"graphstore.QueueCaused":    {Reason: approvalNodesReason},
	"asks.PlannedFollow.Queue":  {Reason: approvalNodesReason},
	"docs.Ledger.Commit":        {Reason: approvalLedgerReason},
	"docs.Ledger.CommitReading": {Reason: approvalLedgerReason},
}

const (
	approvalNodesReason  = "the request's node, its facts and its requester's follow (openApprovalAsk, renewApprovalAsk), over nodes and words the server builds"
	approvalLedgerReason = "the ledger refuses only the document writes it applies, and an approval request queues none: " +
		"the request is on no block and has no anchor"
	removalNodesReason = "the removal's writes of the document's node, gone, of the first node the store did not hold, and of the stale lenses on it, " +
		"gone, over nodes the server builds from the row it removes and the person who removes it"
)

// withStops is the union of each route stop map of stops, a later map's stop in place of an
// earlier one's of the same function.
func withStops(stops ...map[string]RouteStop) map[string]RouteStop {
	union := map[string]RouteStop{}
	for _, each := range stops {
		maps.Copy(union, each)
	}
	return union
}

// commentCreateStops are the entries of a comment's create that no input of a step and no row a
// write of this server stores can make refuse: the follow a session's reply in an ask's thread
// writes, the ledger's commit of the document writes the judge names at-call, and the suggestion
// kind of a stored mark.
var commentCreateStops = map[string]RouteStop{
	"asks.PlannedFollow.Queue": {Reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds"},
	"docs.Ledger.Commit": {Reason: "the ledger's commit refuses only the document writes it applies: on this route an anchor's mark and the margin records, which the judge " +
		"names at-call (MarkQuote, VerifyMark, ProjectMark); a comment no anchor ties to a document, replying to no anchored root, commits no document write"},
	"docs.Service.SuggestionKind": {Reason: suggestionKindReason},
}

// commentEditStops are the entries and rules of PATCH /api/v2/comments/{id} that no input of a
// step and no row a write of this server stores can make refuse: the If-Match an edit of the body
// alone is held to, the ledger's commit of the margin record the judge names at-call, and the
// suggestion kind of a stored mark.
var commentEditStops = map[string]RouteStop{
	"api.commentBodyPrecondition": {Reason: ifMatchReason},
	"api.readCommentBody":         {Reason: ifMatchReason},
	"docs.Ledger.CommitReading":   {Reason: ifMatchReason},
	"docs.Ledger.Commit": {Reason: "the ledger's commit refuses only the document writes it applies: on this route the margin record, which the judge names at-call " +
		"(ProjectMark) for an anchored thread; an edit of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {Reason: suggestionKindReason},
}

// commentDeleteStops are the entries of DELETE /api/v2/comments/{id} that no input of a step and
// no row a write of this server stores can make refuse, or that the delete reaches only past the
// reject of a pending suggestion, which its judge names at-call.
var commentDeleteStops = map[string]RouteStop{
	"docs.Service.SettleVersion": {Reason: "the version a delete writes once its reject took a pending insert's words out, which it reaches only after " +
		"RejectDeletedCommentSuggestion, named at-call", AtCall: "docs.Service.RejectDeletedCommentSuggestion"},
	"refs.PlanItemIndex": {Reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
	"docs.Ledger.Commit": {Reason: "the ledger's commit refuses only the document writes it applies: on this route the reject of a pending suggestion and the margin " +
		"record, which the judge names at-call (RejectDeletedCommentSuggestion, ProjectMark); a delete of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {Reason: suggestionKindReason},
}

const (
	ifMatchReason        = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"
	suggestionKindReason = "stored state: each caller ignores its ErrAnchorMissing, and its other refusals are DOC_SCHEMA and the document read's own, " +
		"which no write of this server produces"
)

// architectureImportReason is why the census does not count an architecture source's import on
// the sync route: its refusals never reach the call's answer.
const architectureImportReason = "the import records its own failure on the source's row (last_error), which the route answers 200 " +
	"with the row; only a failure it could not record reaches the answer, a failed write and no refusal"

// anchorWrites are the live-document entries an anchored comment or ask reaches past the one the
// judge names at-call for its anchor (resolveAnchor): a quote's mark (docs.Service.MarkQuote) or a
// mark it names (docs.Service.VerifyMark), and the join and the snapshot that follow either.
var anchorWrites = map[string]RouteStop{
	"docs.Service.JoinWrite": {Reason: "the join of a mark's write to the document, which the write reaches only after docs.Service.VerifyMark, named at-call on an anchor that names a mark",
		AtCall: "docs.Service.VerifyMark"},
	"docs.Service.SnapshotVersion": {Reason: "the anchor's snapshot, which the write reaches only after docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it",
		AtCall: "docs.Service.MarkQuote"},
}

// runOnlyWrites are the run-only graph writes graphstore.PlanChangedForRun plans, directly or
// through planCommentChangedForRun and planMessageChangedForRun: the zero write for a call made
// for no going run, as the withinGoingRun stop assumes.
var runOnlyWrites = map[string]RouteStop{
	"graphstore.PlanChangedForRun": {Reason: runOnlyReason},
	"graphstore.QueueNodes":        {Reason: runOnlyReason},
	"graphstore.QueueCaused":       {Reason: runOnlyReason},
}

const runOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

// issuePatchStops are the run-only graph writes of PATCH /api/v2/issues/{key} (runOnlyWrites),
// and the entries and rules of its close, its reopen, the marked status write and the outage
// route's end it shares a core with that no input of a step and no row a write of this server
// stores can make refuse, or whose refusal is no answer of the call.
var issuePatchStops = withStops(runOnlyWrites, map[string]RouteStop{
	"docs.Service.SettleIssueDocuments": {Drops: DroppedByCallers, Reason: "the settlement a close runs before its transaction (settleIssueBeforeClose): one still short is logged and the close goes on, so no refusal of it is the call's answer"},
	"docs.WriteAskResolution":           {Reason: askTransitionReason},
	"docs.WriteRestoredAsks":            {Reason: askTransitionReason},
	"asks.Settled.Queue":                {Reason: askTransitionReason},
	"docs.Service.FollowClosedIssueVersions": {Reason: "a reopen's follow of the versions a settlement wrote while the issue was closed (recordRestoredAsksTx), " +
		"which moves each open approval request and carries an approval as a version's own write does: graph writes over nodes and words the server builds from stored versions"},
	"docs.Ledger.Commit": {Reason: "the ledger's commit refuses only the document writes it applies: on this route the close's and the reopen's ask-state writes, " +
		"which the judge names at-call (docs.Service.WriteIssueAskStates), and the reopen's follow of stored versions; a write that queues none commits no document"},
	"api.SpecForm.approvedSpecTexts": {Reason: reopenSpecFormReason},
	"api.specFormMarkdown":           {Reason: reopenSpecFormReason},
	"api.specFormResult.refusal":     {Reason: reopenSpecFormReason},
	"specform.ExtractDocument":       {Reason: reopenSpecFormReason},
	"api.writeIDTaken": {Reason: "the unique index of event_write_ids, which only a marked status write (POST /api/v2/issues/{key}/status-writes) gives a write id: " +
		"a PATCH carries none, so the index never refuses it"},
	"api.outageEndWrite.prepare": {Reason: "the outage route's end, whose effect and recovery point the issue write checks only where the end sets them (issueWriteCall.outageEnd): " +
		"a PATCH sets none, so no step reaches it"},
})

// reopenSpecFormReason is why the census does not count the form of The Spec on the PATCH: its
// reopen judges each withdrawn approval request it restores by that form (openRestoredRequests).
const reopenSpecFormReason = "a reopen's judgment of each withdrawn approval request it restores by the form of The Spec: a breach leaves the request resolved, " +
	"with the findings as its reason, and the reopen still answers 200, and the reads beneath it refuse only a version a request names that no row holds and " +
	"stored text the parser refuses, stored state no write of this server produces"

// issueCreateStops are the entries and rules of POST /api/v2/issues that no input of a step and no
// row a write of this server stores can make refuse: the nodes the server builds for the issue and
// its spec, the spec's document work, which a create with no spec runs over an empty document and
// a create with one reaches only past SeedText, which the judge names at-call, the existence
// read of the issue its advances name, which the create inserted before, and the outage route's
// join, which only the hooks of an outage create reach.
var issueCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes": {Reason: issueCreateNodesReason},
	"graphstore.QueueCaused": {Reason: issueCreateNodesReason + "; and the spec's block index, which holds no block for a create with no spec, " +
		"and which a create with one reaches only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Ledger.Commit":                   {Reason: "it commits the spec's version, an empty document for a create with no spec, which it cannot refuse; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Service.IndexDocumentReferences": {Reason: "it indexes the spec's references, none for a create with no spec; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"api.requireIssueForAdvances":          {Reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
	"api.server.outageJoin":                {Reason: "the outage route's join, which a create reaches only through the hooks of an outage create (outageCreate.Retry): POST /api/v2/issues passes none, so no step reaches it"},
}

const issueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

// commentNodeWrites are the graph writes of a comment: its author node, and its own node, whose
// visibility the going tool sets no input for (dispatch_comment and dispatch_suggest declare no
// visibility, though the comment body takes one).
var commentNodeWrites = map[string]RouteStop{
	"graphstore.QueueAuthored":           {Reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes":              {Reason: "the comment's own node, whose visibility the going tool sets no input for"},
	"graphstore.QueueCaused":             {Reason: "the comment's own node, whose visibility the going tool sets no input for"},
	"graphstore.CheckVisibilityAdmitted": {Reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

// messageCreateStops are the entries and rules of a message's create that no input of a step and
// no row a write of this server stores can make refuse: the message's own node, and the send of a
// targeted message's first attempt once the message's transaction has committed.
var messageCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Reason: messageNodeReason},
	"graphstore.QueueCaused": {Reason: messageNodeReason},
	"graphstore.QueueReached": {Reason: "the node of the session the send of a targeted message's first attempt reached, " +
		"which the send's settle writes once the message's transaction has committed"},
	"api.server.recordPendingMessageDelivery": {Reason: "the claim of the send of a targeted message's first attempt once the " +
		"message's transaction has committed, bound to attempt 1 (deliverMessageResuming): only an unbound Retry meets its 409 POST_DELETED; " +
		"a keyed repeat's send (sendHeldMessageOn) carries no reply thread, so the claim re-reads the stored message's parent (loadMessageReplyThread), " +
		"whose 400 MESSAGE_INPUT refuses only a parent the message's own insert validated, and no write of this server deletes a message or changes its " +
		"issue_key, target or in_reply_to"},
}

// messageReplyStops are the entries and rules of a delivery reply that no input of a step and no
// row a write of this server stores can make refuse: the reply's own node, the node of the session
// the answered attempt reached, and the answer to a definition's side question.
var messageReplyStops = map[string]RouteStop{
	"graphstore.QueueNodes":           {Reason: messageNodeReason},
	"graphstore.QueueCaused":          {Reason: messageNodeReason},
	"graphstore.QueueSessionRecorded": {Reason: answeredDeliveryReason},
	"graphstore.QueueWrite":           {Reason: answeredDeliveryReason},
	"api.server.answerDefinitionFrame": {Reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

// messageCorrectionStops are the rules of an edit and a delete of a message that only stored state
// no write of this server produces can make refuse: the read of the thread its event names.
var messageCorrectionStops = map[string]RouteStop{
	"api.loadMessageReplyParent": {Reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

// messageDeleteStops are the entries of a message's delete that no input of a step can make
// refuse: the index of the body the delete clears.
var messageDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Reason: "the delete indexes the body it clears, an empty text, which no plan of an index refuses"},
}

const (
	messageNodeReason = "the message's own node, which the server builds from the id it takes, the issue or the " +
		"thread's parties it reads and the writer it resolves: no message body declares a visibility"
	answeredDeliveryReason = "the node of the session an answered attempt reached and its delivered_to tuple, which the " +
		"server builds from the attempt's own row (queueAnsweredDelivery)"
)

const askTransitionReason = "a graph write of the ask transition (QueueCaused over the held facts, the asks' node writes), over a node and words the server builds"

// askCreateStops are the entries of an ask create that no input of a step and no row a write of
// this server stores can make refuse: the ask's node and the asker's follow, which the server
// builds, and the ledger's commit, which writes a document only for an anchored ask.
var askCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":     {Reason: askCreateNodesReason},
	"graphstore.QueueCaused":    {Reason: askCreateNodesReason},
	"asks.PlannedFollow.Queue":  {Reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds"},
	"docs.Ledger.Commit":        {Reason: askCreateCommitReason},
	"docs.Ledger.CommitReading": {Reason: askCreateCommitReason},
}

// askRewordStops are the ledger's commits of PATCH /api/v2/asks/{id}, which write a document only
// for a block ask's reword.
var askRewordStops = map[string]RouteStop{
	"docs.Ledger.Commit":        {Reason: askRewordCommitReason},
	"docs.Ledger.CommitReading": {Reason: askRewordCommitReason},
}

const (
	askCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	askCreateCommitReason     = "the ledger commits a document only for an anchored ask, its snapshot, which the write reaches only past docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it; an unanchored ask commits none"
	askRewordCommitReason     = "the ledger commits a document only for a block ask's reword, its block's text, which the write reaches only past docs.Service.SetAskBlockText, named at-call on a block ask; any other reword and a hand-on commit none"
	askTransitionCommitReason = "the ledger commits the documents a transition writes: a block ask's block, whose write (docs.Service.KeepAskBlockInStep) the judge " +
		"names at-call on a block ask (blockStateAtCall), its copies, and an approval's reviews; the ledger's own refusals are those over a stored document " +
		"no write of this server produces"
	askFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

// afterProvedByCI is a rule of the results route its handler runs only after refuseCheckProvedByCI,
// which the judge names at-call on every result.
var afterProvedByCI = RouteStop{
	Reason: "the handler runs it only after refuseCheckProvedByCI, which the judge names at-call on every result",
	AtCall: "api.refuseCheckProvedByCI",
}

// uploadStops are the entries and rules of an upload (storeArtifact) that no input of a step can
// make refuse, on each of its three routes: the new artifact's node, which the server builds; the
// answer's read of the row, which reads no text and no blocks; and a document's work past
// docs.WriteDocumentText, which the judge names at-call on every upload that sends text or
// replaces a document, the move and the carry of its approval among it.
var uploadStops = map[string]RouteStop{
	"docs.QueueNewArtifact": {Reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {Reason: "the new artifact's node the server builds (docs.QueueNewArtifact), and the block index of the text the upload writes: " +
		"none for a file or an empty document, and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Ledger.CommitReading": {Reason: "it commits the document writes the upload queued: none for a file, an empty document's seed, which it cannot refuse, " +
		"and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Service.Blocks":            {Reason: uploadAnswerReason},
	"docs.Service.KeptText":          {Reason: uploadAnswerReason},
	"docs.Service.KeptTexts":         {Reason: uploadAnswerReason},
	"docs.Service.TextWithAsks":      {Reason: uploadAnswerReason},
	"docs.Service.TextsWithAsks":     {Reason: uploadAnswerReason},
	"docs.Service.VersionAskedText":  {Reason: uploadAnswerReason},
	"docs.MoveApprovalAsk":           afterUploadText,
	"docs.CarryUploadedApproval":     afterUploadText,
	"api.SpecForm.approvedSpecTexts": afterUploadText,
	"api.specFormMarkdown":           afterUploadText,
	"api.specFormResult.refusal":     afterUploadText,
	"specform.ExtractDocument":       afterUploadText,
}

const uploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"

// afterUploadText is an entry or a rule of a replaced document's upload that the write reaches
// only after docs.WriteDocumentText, which the judge names at-call on every upload that replaces a
// document, or before it, where the check sends no content, the rule of an upload with none
// (blankUploadRefusal).
var afterUploadText = RouteStop{
	Reason: "a replaced document's work, which the write reaches only after docs.WriteDocumentText, named at-call on every replacement whose content the check sends " +
		"(and on one whose content it does not send, blankUploadRefusal before it)",
	AtCall: "docs.WriteDocumentText",
}
