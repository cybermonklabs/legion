package capabilitycensus

import (
	"maps"
)

// The route stops (Census.Routes): the (route, entry) and (route, rule) pairs the census does not
// count on a route, each with its reason, gathered for each route from the stops of the work it
// runs.

// routeStops are the (route, entry) and (route, rule) pairs the census does not count on that
// route, each with its reason.
var routeStops = map[string]map[string]RouteStop{
	"PATCH /api/v2/issues/{key}":   issuePatchStops,
	"PATCH /api/v2/asks/{id}":      withStops(runOnlyWrites, documentGraphWrites),
	"PATCH /api/v2/comments/{id}":  withStops(runOnlyWrites, documentGraphWrites, commentEditStops),
	"DELETE /api/v2/comments/{id}": withStops(runOnlyWrites, documentGraphWrites, commentDeleteStops),
	"PATCH /api/v2/messages/{id}":  withStops(runOnlyWrites, messageCorrectionStops),
	"DELETE /api/v2/messages/{id}": withStops(runOnlyWrites, messageCorrectionStops, messageDeleteStops),
	"POST /api/v2/issues/{key}/comments": withStops(commentNodeWrites, commentCreateStops, map[string]RouteStop{
		"api.server.ownerAddress": {Kind: Holds, Reason: "the owner of this route's comment is the path's issue (issueOwner), whose ArtifactID is nil, so " +
			"ownerAddress answers the issue's key before its read of a document's address, which runs only for a document's comment"},
	}),
	"POST /api/v2/issues":                  issueCreateStops,
	"POST /api/v2/artifacts/{id}/comments": withStops(commentNodeWrites, commentCreateStops),
	"POST /api/v2/issues/{key}/asks":       askCreateStops,
	"POST /api/v2/artifacts/{id}/asks":     askCreateStops,
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":    {Kind: Holds, Reason: askTransitionReason},
		"asks.Settled.Queue":        {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolution":   {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolutionAt": {Kind: Holds, Reason: askTransitionReason},
		"docs.Ledger.Commit":        {Kind: Holds, Reason: askTransitionCommitReason},
		"docs.Ledger.CommitReading": {Kind: Holds, Reason: askTransitionCommitReason + "; the read it runs before the commit is the route's read " +
			"back of the ask the transition wrote in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)"},
		"specform.ExtractStoredDocument": {Kind: Holds, Reason: "the form of The Spec an approval request's answer judges each document it names by (approvalDocuments, which the judge calls): " +
			specFormParseReason},
		"docs.Service.SettleCopiesOf": {Kind: Holds, Reason: "the answer's marking of the copies of a block ask owed a settlement: it reads, by the ask's " +
			"block_artifact_id, which it reads only where set (blockAskDocument), the document, which asks_block_artifact_id_fkey keeps while the ask " +
			"stands, and no statement deletes an ask; then, under the owner's lock (readAheadOfBlockWrite, lockArtifactOwner), that row again and, for " +
			"an issue's document, its issue, which artifacts_issue_key_fkey keeps and no statement deletes (Census.Undeleted); and the room's members, " +
			"whose statement aggregates over pg_stat_activity with no GROUP BY, so it answers one row (roomQueryMembersStatement)",
			Facts: Facts{
				Code: map[string]string{
					"docs.Service.SettleCopiesOf":    "98aefe7824899757",
					"docs.blockAskDocument":          "94d253ca17710bda",
					"docs.readAheadOfBlockWrite":     "f19b7dc333294941",
					"docs.lockArtifactOwner":         "ec94ed964e2a7faf",
					"docs.roomQueryMembersStatement": "e4f73547e2aff0e4",
				},
				ForeignKeys: []ForeignKey{
					{Constraint: "asks_block_artifact_id_fkey", Column: "asks.block_artifact_id", Key: "artifacts.id", Nullable: true},
					{Constraint: "artifacts_issue_key_fkey", Column: "artifacts.issue_key", Key: "issues.key", Nullable: true},
				},
			}},
	},
	"PUT /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: askFollowReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: askFollowReason},
	},
	"DELETE /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {Kind: Holds, Reason: "only a follow reaches it (writeAskFollower's follow branch); an unfollow never does"},
		"graphstore.QueueCaused": {Kind: Holds, Reason: "the retraction an unfollow states on the ask's node, over nodes the server builds from the path's ask and session"},
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		"api.server.importArchitectureSource": {Kind: Drops, Reason: architectureImportReason, UnreadWrites: architectureImportUnread},
		"api.server.importProjectSources":     {Kind: Drops, Reason: architectureImportReason, UnreadWrites: architectureImportUnread},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"docs.Service.AcquireConditionalEdit": {Kind: Holds, Reason: "the bound of the conditional edits that wait on one document, which only the edits waiting at the call decide, " +
			"as a lock not taken in time: no read can judge it"},
	},
	"POST /api/v2/artifacts/{id}/approval-requests": approvalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event"},
	},
	"POST /api/v2/issues/{key}/lenses": {
		"api.lockIssueOwner": {Kind: Holds, Reason: "it reads, by its key, the path's issue, which the handler's requireIssueV2 read first (issueHeld, as " +
			"readStepTargets does before the judge) and refused 404 ISSUE_NOT_FOUND where missing; the statement filters on nothing beyond the key, no " +
			"write of this server deletes an issue, and no foreign key cascades into issues"},
	},
	"DELETE /api/v2/artifacts/{id}": {
		"graphstore.Write":       {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueNodes":  {Kind: Holds, Reason: removalNodesReason},
		"graphstore.QueueCaused": {Kind: Holds, Reason: removalNodesReason},
		"graphstore.WriteState":  {Kind: Holds, Reason: removalNodesReason},
	},
	"POST /api/v2/issues/{key}/messages": messageCreateStops,
	"POST /api/v2/agents/{session_id}/messages": withStops(messageCreateStops, map[string]RouteStop{
		"api.server.lockIssue": {Kind: Holds, Reason: "an agent's message names no issue: sendAgentMessage hands createStoredMessage no issue key, so the " +
			"message is inserted with none and createStoredMessage takes no issue lock; the read never runs on this route"},
	}),
	"POST /api/v2/messages/{id}/replies":         messageReplyStops,
	"POST /api/v2/issues/{key}/artifacts":        uploadStops,
	"POST /api/v2/projects/{key}/artifacts":      uploadStops,
	"POST /api/v2/agents/{session_id}/artifacts": uploadStops,
}

// approvalRequestStops are the entries and rules POST /api/v2/artifacts/{id}/approval-requests
// reaches that no input of a step and no row a write of this server stores can make refuse, or
// whose refusal is no answer of the call.
var approvalRequestStops = map[string]RouteStop{
	"api.server.approvalIssueCoverage": {Kind: Drops, Reason: "the coverage the answer carries, which approvalCoverage reads before the request's transaction: " +
		"a read of it that fails is logged there and answers read false, and the request is recorded all the same, so no refusal beneath it is the call's answer"},
	"specform.ExtractStoredDocument": {Kind: Holds, Reason: "the form of The Spec's parse of the stored version texts the request names, which the judge reaches through refuseSpecForm: " +
		specFormParseReason},
	"graphstore.QueueNodes":    {Kind: Holds, Reason: approvalNodesReason},
	"graphstore.QueueCaused":   {Kind: Holds, Reason: approvalNodesReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: approvalNodesReason},
	"docs.Ledger.Commit":       {Kind: Holds, Reason: approvalLedgerReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: approvalLedgerReason + "; the read it runs before the commit is the request's read back of " +
		"the approval ask it opened in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)"},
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
// writes.
var commentCreateStops = map[string]RouteStop{
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds; " +
		"and " + askBlockFollowReason},
}

// commentEditStops are the entries and rules of PATCH /api/v2/comments/{id} that no input of a
// step and no row a write of this server stores can make refuse: the If-Match an edit of the body
// alone is held to.
var commentEditStops = map[string]RouteStop{
	"api.commentBodyPrecondition": {Kind: Holds, Reason: ifMatchReason},
	"api.readCommentBody":         {Kind: Holds, Reason: ifMatchReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: ifMatchReason + "; every PATCH commits through docs.Ledger.Commit, which is CommitReading " +
		"with no read, and the document writes that commit applies are the margin projection of an anchored thread's record, which the judge " +
		"answers at-call with this commit (judgeCommentEdit's threadMarkAtCall, projectMarkAtCall); an edit in no anchored thread projects none; " +
		newerContentReason},
}

// commentDeleteStops are the entries of DELETE /api/v2/comments/{id} that no input of a step and
// no row a write of this server stores can make refuse.
var commentDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
}

const ifMatchReason = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"

// newerContentReason is why no stop's write of a document can refuse DOC_NEWER_CONTENT for a step:
// ARCHITECTURE.md's capability invariant plans and judges no refusal that only stored state no
// write of this server produces can cause.
const newerContentReason = "DOC_NEWER_CONTENT (docs.newerContent) refuses a stored tree that holds an element this build does not know, which only " +
	"a newer build's write leaves while two builds serve one database: stored state no write of this server produces"

// architectureImportReason is why the census does not count an architecture source's import on
// the sync route: its refusals never reach the call's answer.
const architectureImportReason = "the import of the project's sources (architecture.Importer.Sync, SyncProject), which answers how each ended (architectureImport) " +
	"and no error: a failure the import records on the source's row (last_error) the route answers 200 with the row; one it could not record is logged " +
	"(logUnrecordedImport) and answered 500, a failed write and no refusal; and a source it found gone the handler refuses itself, through sourceHeldRefusal, " +
	"which the judge reaches (namedArchitectureSources), or with syncProjectSources' own 404. Its writes are the source's rows, its snapshots, the " +
	"components, their dependencies and facts, and the owner locks, events and display trees that record them, whose failure it records or logs as above"

// architectureImportUnread pins the code of each function beneath an architecture source's import
// whose writes the census cannot read: the owner locks and events, and the display trees'
// partitions, that architectureImportReason names (UnreadWrites).
var architectureImportUnread = map[string]string{
	"events.Broker.QueueAppendWithLogins":                           "ca8c1a5908990de8",
	"events.lockEventOwner":                                         "1ab14c505aee1f65",
	"store.QueueLockOwner":                                          "053033f591d7c935",
	"store.WriteBatch.Send":                                         "435b3668b44eb24f",
	"store.argumentReleaser.TraceRelease":                           "06521e0a66d4ac5c",
	"the function literal #1 in store.ensureTextTreePartitionInTx":  "713b78e3604f9e7b",
	"the function literal #1 in store.guardedDropTextTreePartition": "4e411d4f94744f66",
	"the function literal #1 in store.withTextTreePartitionKey":     "63bdaf924fbb7bb1",
}

// runOnlyWrites are the run-only graph writes graphstore.PlanChangedForRun plans, directly or
// through planCommentChangedForRun and planMessageChangedForRun: the zero write for a call made
// for no going run, as the withinGoingRun stop assumes.
var runOnlyWrites = map[string]RouteStop{
	"graphstore.PlanChangedForRun": {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueNodes":        {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueCaused":       {Kind: Holds, Reason: runOnlyReason},
}

const runOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

// documentGraphWrites are the graph writes beneath the document work of the PATCH routes of issues,
// asks and comments and of DELETE /api/v2/comments/{id}, beside their run-only write
// (runOnlyWrites): the nodes a document's version and its asks' answers write, and the facts an
// ask's answer states on its node.
var documentGraphWrites = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: runOnlyReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: runOnlyReason + "; and " + answerFactsReason},
}

const (
	documentNodesReason = "the nodes a document's version and its asks' answers write (refs.BlockIndexing.Queue, refs.DecisionIndexing.Queue, docs.queueRemovals, " +
		"asks.Settled.Queue): blocks, live or gone, and the persons who wrote, answered or removed them, live, each at visibility project and of a type, a supertag " +
		"node only a migration or an operator writes and no route states gone, with no value but a decision's (uncertainty, uncertainty_reason, replaced), none a " +
		"state or a visibility; and the ask a settlement makes of a version's ask block (docs.createAskBlock), the node and the relations every create site of an " +
		"ask writes (graphstore.AskFacts), which the server builds from the ask's id, the block's own document it reads by the block's artifact id " +
		"(graphstore.ReadAskPlaces) and the author the version names"
	askBlockFollowReason = "the follow of the ask a settlement makes of a version's ask block (docs.createAskBlock), by the author the version names, of the " +
		"ask's node the create queues before it (asks.PlanFollowNewAsk), over nodes the server builds"
	answerFactsReason = "the facts the answer state of an ask states on its node (asks.Settled.Queue, docs.answerApprovalAsk and the ask transitions, " +
		"through asks.PlanSettle): answer values, none a state or a visibility, and answered_by and decided_by, which no pointer rule holds, so no check has a tuple to refuse; " +
		"and the facts a document's version states under the event that records it, its block index's (docs.Service.indexStoredVersion) and its settlement's " +
		"(settlement.appendEvents), over the nodes documentNodesReason names"
)

// issuePatchStops are the run-only graph writes of PATCH /api/v2/issues/{key} and those beneath
// its document work (runOnlyWrites, documentGraphWrites), and the entries and rules of its close,
// its reopen, the marked status write and the outage route's end it shares a core with that no
// input of a step and no row a write of this server stores can make refuse, or whose refusal is no
// answer of the call.
var issuePatchStops = withStops(runOnlyWrites, documentGraphWrites, map[string]RouteStop{
	"docs.documentOwner": {Kind: Holds, Reason: "it reads the owner of each of the issue's own documents, which the write lists in its transaction " +
		"under the issue's owner lock, the lock a document's removal takes before it deletes the row (removeArtifact), so a listed row stands " +
		"until the write ends"},
	"api.server.settleIssueBeforeClose": {Kind: Drops, Reason: "the settlement a close runs before its transaction, which answers nothing: a settlement still short is " +
		"logged and the close goes on, and a read of the issue's status that fails settles nothing first, so no refusal beneath it is the call's answer"},
	"docs.WriteAskResolution": {Kind: Holds, Reason: askTransitionReason},
	"docs.WriteRestoredAsks":  {Kind: Holds, Reason: askTransitionReason},
	"asks.Settled.Queue":      {Kind: Holds, Reason: askTransitionReason},
	"docs.Service.FollowClosedIssueVersions": {Kind: Holds, Reason: "a reopen's follow of the versions a settlement wrote while the issue was closed (recordRestoredAsksTx), " +
		"which moves each open approval request and carries an approval as a version's own write does: graph writes over nodes and words the server builds " +
		"from stored versions, and the reads of the stored state they are made of: each listed document's row and its approved version, which the reopen " +
		"lists under the issue's owner lock and only the document's removal deletes, taking that lock first (removeArtifact, artifactRemovalClears, " +
		"which sends versions.DeleteVersionsOf); the " +
		"asks and the ask events a restored ask's state is read from: each ask's creation writes its ask.opened event in the same transaction, " +
		"and no statement deletes either (Census.Undeleted); " + issueDescendantsRow +
		"; a carry's judgment by the form of The Spec (SpecForm.carryBreaksForm), which answers a breach of the form and no refusal, and reads each " +
		"document the open approval request names (approvalDocumentsOf, through SpecForm.readSpecForm), a row that stands while the request does: " +
		"the one statement that deletes a document's row is its removal's (removeArtifact), which refuses a document any approval request names " +
		"(artifactIsUntouched), and no statement deletes an ask (Census.Undeleted); and " + newerContentReason,
		Facts: Facts{
			Code: map[string]string{
				"api.server.removeArtifact":    "c6b9ec4d8e88be44",
				"api.server.openArtifactWrite": "0a3a0dd19a95a2c7",
				"api.artifactIsUntouched":      "50a9dc0a4371b7ad",
				"api.artifactRemovalClears":    "27a2cd911c150f24",
				"versions.DeleteVersionsOf":    "3003f11fa9f8d0c7",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": artifactVersionDeleters},
			Callers:  map[string][]string{"api.artifactRemovalClears": {"api.server.removeArtifact"}},
		}},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger's commit of the reopen's follow of stored versions (docs.Service.FollowClosedIssueVersions), graph writes over " +
		"nodes and words the server builds from stored versions; of the close's and the reopen's writes of the issue's ask states into its documents " +
		"(docs.Service.WriteIssueAskStates), whose refusals the judge answers at-call with this commit where the issue holds an ask to write, and " +
		"which write nothing where it holds none (issueAskStatesAtCall); of the close's sweep of its asks' blocks, which runs once the close has " +
		"committed and logs its failure, so it is never the call's answer (sweepClosedIssueAsks); of a status change's comment of Dispatch's system " +
		"actor, which has no anchor and writes no document (statusChangeRun.finish, queueIssueComment); and " + newerContentReason},
	"api.SpecForm.approvedSpecTexts": {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.specFormMarkdown":           {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.artifactMetadata": {Kind: Holds, Reason: "the read of each document a withdrawn approval request names, which a reopen's judgment of the request " +
		"reads (openRestoredRequests, through SpecForm.readSpecForm, which reads the documents the request names and no other): the one statement that " +
		"deletes a document's row is its removal's (removeArtifact), which refuses a document any approval request names (artifactIsUntouched), and no " +
		"statement deletes an ask (Census.Undeleted), so the row stands while the request does",
		Facts: Facts{
			Code: map[string]string{
				"api.artifactMetadata":            "e93c46fce1444de1",
				"api.SpecForm.readSpecForm":       "0e311898903bc2a7",
				"api.artifactIsUntouched":         "50a9dc0a4371b7ad",
				"api.server.openRestoredRequests": "c8725ca3094009ea",
				"api.server.removeArtifact":       "c6b9ec4d8e88be44",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}},
		}},
	"docs.Service.ClosedIssueVersions": {Kind: Holds, Reason: "a reopen's read of the issue's documents it lists in its transaction under the issue's owner lock, " +
		"which its caller takes before it (writeIssueAttempt, prepareRestoration, and planReopenAbove for each closed issue above it the reopen " +
		"moves, whose locks lockPatchOwnersAndParent took with the issue's), and of each one's owner and latest version (lockArtifactOwner, " +
		"latestVersion): a document's row and its versions are deleted only by its removal (removeArtifact, artifactRemovalClears, which sends " +
		"versions.DeleteVersionsOf), which takes that " +
		"lock first (openArtifactWrite); every document's row is inserted with its first version in one transaction (createIssueFrom, and " +
		"QueueNewArtifact, whose callers CreateDocument and storeArtifact write that version, and the offline seeds of a database the server then " +
		"serves: dispatch-seed's seedRun.writeDocument, and the eval seed's seedWriter.writeIssues and writeArtifacts, both in the one transaction " +
		"of WriteSeed); and no statement deletes an issue (Census.Undeleted), so each listed document has both until the write ends",
		Facts: Facts{
			Code: map[string]string{
				"api.server.writeIssueAttempt":     "73e76cb368f5a872",
				"api.server.prepareRestoration":    "78252c9abb6a44d2",
				"api.server.planReopenAbove":       "8df44dd40d7e4c1d",
				"api.lockPatchOwnersAndParent":     "5bf2b1ae2b1a0596",
				"docs.Service.ClosedIssueVersions": "278fa66fcd1cbf75",
				"docs.lockArtifactOwner":           "ec94ed964e2a7faf",
				"docs.latestVersion":               "36c13917e50767c8",
				"api.server.removeArtifact":        "c6b9ec4d8e88be44",
				"api.server.openArtifactWrite":     "0a3a0dd19a95a2c7",
				"api.artifactRemovalClears":        "27a2cd911c150f24",
				"versions.DeleteVersionsOf":        "3003f11fa9f8d0c7",
				"api.server.createIssueFrom":       "2f6c53ce31b0e711",
				"docs.CreateDocument":              "2c6aa82d5283a955",
				"api.server.storeArtifact":         "5719834d3babb674",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": artifactVersionDeleters},
			Inserters: map[string][]string{"artifacts": {"api.server.createIssueFrom", "docs.QueueNewArtifact", "main.seedRun.writeDocument",
				"eval.seedWriter.writeIssues", "eval.seedWriter.writeArtifacts"}},
			Callers: map[string][]string{
				"api.artifactRemovalClears": {"api.server.removeArtifact"},
				"docs.QueueNewArtifact":     {"api.server.storeArtifact", "docs.CreateDocument"},
			},
		}},
	"api.specFormRestoreReason": {Kind: Holds, Reason: "a reopen's form judgment leaves a request resolved with the refusal's words, rather than returning SPEC_FORM " +
		"(specFormRestoreReason); its audience filtering (specFormRefusal.heldToAskReaders, heldFrom) returns every read error to the reopen. The only missing-row " +
		"read selects the project of the withdrawn ask that readIssueAsksWithScope just read in prepareRestoration; no statement deletes an ask " +
		"(Census.Undeleted). The remaining filtering reads collect rows, treating absent or hidden issues and documents as withheld detail, not as missing-row " +
		"refusals (specFormHeldFrom, hiddenIssueKeys, seenIssueKeys)",
		Facts: Facts{
			Code: map[string]string{
				"api.specFormRestoreReason":            "ec58de006b622acf",
				"api.specFormRefusal.heldToAskReaders": "d9f821f8c4ccaca7",
				"api.specFormRefusal.heldFrom":         "120e536bb822a998",
				"api.specFormHeldFrom":                 "",
				"api.hiddenIssueKeys":                  "69e275ea7b69623b",
				"api.seenIssueKeys":                    "",
				"api.server.prepareRestoration":        "78252c9abb6a44d2",
				"api.server.openRestoredRequests":      "c8725ca3094009ea",
			},
		}},
	"specform.ExtractStoredDocument": {Kind: Holds, Reason: "the parse of the stored version texts a reopen's judgment of each withdrawn approval request reads " +
		"(specFormJudge.read): " + specFormParseReason},
	"api.writeIDTaken": {Kind: Holds, Reason: "the unique index of event_write_ids, which only a marked status write (POST /api/v2/issues/{key}/status-writes) gives a write id: " +
		"a PATCH carries none, so the index never refuses it"},
	"api.outageEndWrite.prepare": {Kind: Holds, Reason: "the outage route's end, whose effect and recovery point the issue write checks only where the end sets them (issueWriteCall.outageEnd): " +
		"a PATCH sets none, so no step reaches it"},
})

// reopenSpecFormReadsReason is why the census does not count the reads of the versions a reopen
// judges each withdrawn approval request it restores by (openRestoredRequests).
const reopenSpecFormReadsReason = "the reads of the versions a reopen's judgment of each withdrawn approval request it restores names, whose errors the reopen " +
	"returns: they refuse only a version a request names that no row holds, stored state no write of this server produces; and " + issueDescendantsRow

// issueDescendantsRow is why the read of the issues under a spec's root (refs.IssueDescendants)
// has no not-found, though no stop table can pin its statement.
const issueDescendantsRow = "the read of the issues under the spec's root (refs.IssueDescendants) answers one row: its select over the recursive WITH is " +
	"coalesce(array_agg(key order by key), '{}') with no GROUP BY, an aggregate, which answers one row over no rows too; its text takes the visibility " +
	"terms VisibleKind builds from stored kinds, which no hash of code holds, so Census.Built cannot pin it, and its not-found stays pinned here"

// specFormParseReason is why the census does not count the parse of The Spec's stored texts
// (specform.ExtractStoredDocument) on a route that judges them by the form of The Spec.
const specFormParseReason = "its one error is the UnreadableError of a stored text the parser refuses, or of one that declares a schema version this " +
	"build does not read (specform.UnreadableError, pmdoc.AdmitDeclared), which each of its callers keeps as a finding or an unread document of " +
	"the judgment and never returns (specFormJudge.read, SpecForm.approvedSpecTexts, definitionJoins), so no refusal of the parse is an answer"

// issueCreateStops are the entries and rules of POST /api/v2/issues that no input of a step and no
// row a write of this server stores can make refuse: the nodes the server builds for the issue and
// its spec, the commit of the empty document of a create with no spec, the existence read of the
// issue its advances name, which the create inserted before, and the outage route's join, which
// only the hooks of an outage create reach.
var issueCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: issueCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: issueCreateNodesReason},
	"docs.Ledger.Commit": {Kind: Holds, Reason: "it commits an empty document for a create whose body holds no spec, which it cannot refuse, and for one " +
		"whose body holds a spec the spec's seed, whose refusals the judge answers at-call with this commit (judgeIssueCreateWrite, which names " +
		"docs.Service.SeedText and docs.Ledger.Commit); and " + newerContentReason},
	"api.requireIssueForAdvances": {Kind: Holds, Reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
	"docs.documentOwner": {Kind: Holds, Reason: "the one document a create seeds is its spec, which the create registers pending " +
		"(Ledger.RegisterPendingArtifact) before SeedText, so documentOwner answers its owner from the ledger and reads no row"},
	"api.server.loadIssue": {Kind: Holds, Reason: "the create reads back, in its own transaction, the issue it inserted just before (createIssueFrom); " +
		"for an external link another issue already holds, it reads the issue resolveIssueRef found by that link, which no write of this server deletes; " +
		"neither read can find no row"},
	"api.server.outageJoin": {Kind: Holds, Reason: "the outage route's join, which a create reaches only through the hooks of an outage create (outageCreate.Retry): POST /api/v2/issues passes none, so no step reaches it"},
}

const issueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

// commentNodeWrites are the graph writes of a comment: its author node, and its own node, whose
// visibility the going tool sets no input for (dispatch_comment and dispatch_suggest declare no
// visibility, though the comment body takes one).
var commentNodeWrites = map[string]RouteStop{
	"graphstore.QueueAuthored": {Kind: Holds, Reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes": {Kind: Holds, Reason: "the comment's own node (queueCommentRow), whose visibility the going tool sets no input for; and " +
		documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the comment's own node (queueCommentCreated), whose visibility the going tool sets no input for; and " +
		answerFactsReason},
	"graphstore.CheckVisibilityAdmitted": {Kind: Holds, Reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

// messageCreateStops are the entries and rules of a message's create that no input of a step and
// no row a write of this server stores can make refuse: the message's own node, and the send of a
// targeted message's first attempt once the message's transaction has committed.
var messageCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueReached": {Kind: Holds, Reason: "the node of the session the send of a targeted message's first attempt reached, " +
		"which the send's settle writes once the message's transaction has committed"},
	"api.server.recordPendingMessageDelivery": {Kind: Holds, Reason: "the claim of the send of a targeted message's first attempt once the " +
		"message's transaction has committed, bound to attempt 1 (deliverMessageResuming): only an unbound Retry meets its 409 POST_DELETED; " +
		"a keyed repeat's send (sendHeldMessageOn) carries no reply thread, so the claim re-reads the stored message's parent (loadMessageReplyThread), " +
		"whose 400 MESSAGE_INPUT refuses only a parent the message's own insert validated, and no write of this server deletes a message or changes its " +
		"issue_key, target or in_reply_to; bound to attempt 1, it updates and returns the attempt row it locked for update in the same transaction " +
		"under the same predicate, or, where that attempt has no row, inserts it (Census.OneRow)"},
}

// messageReplyStops are the entries and rules of a delivery reply that no input of a step and no
// row a write of this server stores can make refuse: the reply's own node, the node of the session
// the answered attempt reached, and the answer to a definition's side question.
var messageReplyStops = map[string]RouteStop{
	"graphstore.QueueNodes":           {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused":          {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueSessionRecorded": {Kind: Holds, Reason: answeredDeliveryReason},
	"graphstore.QueueWrite":           {Kind: Holds, Reason: answeredDeliveryReason},
	"api.server.answerDefinitionFrame": {Kind: Holds, Reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

// messageCorrectionStops are the rules of an edit and a delete of a message that only stored state
// no write of this server produces can make refuse: the read of the thread its event names.
var messageCorrectionStops = map[string]RouteStop{
	"api.loadMessageReplyParent": {Kind: Holds, Reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

// messageDeleteStops are the entries of a message's delete that no input of a step can make
// refuse: the index of the body the delete clears.
var messageDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete indexes the body it clears, an empty text, which no plan of an index refuses"},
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
// builds.
var askCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: askCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: askCreateNodesReason + "; and " + answerFactsReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds; " +
		"and " + askBlockFollowReason},
}

const (
	askCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	askTransitionCommitReason = "the ledger's commit of a transition's copies of a block ask's block and of an approval's reviews, whose own refusals are those over a stored " +
		"document no write of this server produces; a block ask's write of its state into its block, which the document's bounds can refuse, the judge " +
		"answers at-call with this commit (blockStateAtCall); and a closed owner the transition refuses under the owner's lock before it writes " +
		"(requireOpenOwner), which the close takes too, and the judge refuses first by the same check (judgeAskUnderOwner, openOwnerRefusal), so " +
		"the commit never writes into a closed issue's document; " + newerContentReason
	askFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

// uploadStops are the entries of an upload (storeArtifact) that no input of a step can make
// refuse, on each of its three routes: the new artifact's node, which the server builds; the
// commit of an empty document's seed; and the answer's read of the row, which reads no text and no
// blocks.
var uploadStops = map[string]RouteStop{
	"docs.QueueNewArtifact": {Kind: Holds, Reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the new artifact's node the server builds (docs.QueueNewArtifact)"},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: "it commits an empty document's seed, which it cannot refuse, and nothing for a file; the " +
		"read it runs before the commit is the answer's read of the artifact's row (loadArtifactRowByID), which the upload inserted in that " +
		"transaction or updated there under the document owner's lock, which removeArtifact, the one statement that deletes the row, takes first"},
	"docs.Service.Blocks":           {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptText":         {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptTexts":        {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextWithAsks":     {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextsWithAsks":    {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.VersionAskedText": {Kind: Holds, Reason: uploadAnswerReason},
}

const uploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"

// artifactVersionDeleters are the holders of the module's deletes of artifact_versions: the
// constant versions.DeleteVersionsOf at its declaration, named by its package's path so no other
// package named versions holds it, and artifactRemovalClears, which sends it. The fold reads each
// use of the constant as a statement of the function that uses it, so a function other than
// artifactRemovalClears that sends it still breaks the claim.
var artifactVersionDeleters = []string{"api.artifactRemovalClears", "github.com/sjawhar/envoy/internal/dispatch/versions.DeleteVersionsOf"}
