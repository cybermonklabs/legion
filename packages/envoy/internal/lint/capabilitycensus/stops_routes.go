package capabilitycensus

import (
	"maps"
)

var routeStops = map[string]map[string]RouteStop{
	"PATCH /api/v2/issues/{key}":   issuePatchStops,
	"PATCH /api/v2/asks/{id}":      withStops(runOnlyWrites, documentGraphWrites, map[string]RouteStop{"versions.Text": versionTextStop}),
	"PATCH /api/v2/comments/{id}":  withStops(runOnlyWrites, documentGraphWrites, commentEditStops),
	"DELETE /api/v2/comments/{id}": withStops(runOnlyWrites, documentGraphWrites, commentDeleteStops),
	"PATCH /api/v2/messages/{id}":  withStops(runOnlyWrites, messageCorrectionStops),
	"DELETE /api/v2/messages/{id}": withStops(runOnlyWrites, messageCorrectionStops, messageDeleteStops),
	"POST /api/v2/issues/{key}/comments": withStops(commentNodeWrites, commentCreateStops, map[string]RouteStop{
		"api.server.ownerAddress": {Kind: Holds, Reason: "the owner of this route's comment is the path's issue (issueOwner), whose ArtifactID is nil, so " +
			"ownerAddress answers the issue's key before its read of a document's address, which runs only for a document's comment"},
	}),
	"POST /api/v2/issues": issueCreateStops,
	"POST /api/v2/issues/{key}/results": {
		"api.server.prepareCarryResult": {Kind: Holds, Reason: "recordIssueResultV2 builds resultWrite from checkResultInput with no CarriedFrom, " +
			"which that body type does not declare; prepareCarryResult returns the existing linked repository without reading or refusing " +
			"where CarriedFrom is nil, so only the separate result-carries route reaches its carry rules"},
	},
	"POST /api/v2/issues/{key}/result-carries": {
		"api.server.readFreshResultRequest": {Kind: Holds, Reason: resultCarryBranchReason},
		"api.prepareFreshResult":            {Kind: Holds, Reason: resultCarryBranchReason},
		"api.refuseMissingNegativeControl": {Kind: Holds, Reason: "carryCheckResultInput.resultWrite sets CarriedFrom to its source commit; " +
			"refuseMissingNegativeControl refuses only where CarriedFrom is nil, since prepareResultCarry copies the source pass's negative control"},
	},
	"POST /api/v2/artifacts/{id}/comments": withStops(commentNodeWrites, commentCreateStops),
	"POST /api/v2/issues/{key}/asks":       askCreateStops,
	"POST /api/v2/artifacts/{id}/asks":     askCreateStops,
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":    {Kind: Holds, Reason: askTransitionReason},
		"asks.Settled.Queue":        {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolution":   {Kind: Holds, Reason: askTransitionReason},
		"docs.WriteAskResolutionAt": {Kind: Holds, Reason: askTransitionReason},
		"docs.Ledger.Commit":        {Kind: Holds, Reason: askTransitionCommitReason, Facts: ledgerPublishFacts},
		"docs.Ledger.CommitReading": {Kind: Holds, Reason: askTransitionCommitReason + "; the read it runs before the commit is the route's read " +
			"back of the ask the transition wrote in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)",
			Facts: ledgerPublishFacts},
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
		"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
	},
	"PUT /api/v2/comments/{id}/state": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
		"versions.Text": versionTextStop,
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
		"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
		"versions.Text": versionTextStop,
	},
	"POST /api/v2/artifacts/{id}/approval-requests": approvalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event; " +
			ledgerPublishReason, Facts: ledgerPublishFacts},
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
		"docs.Ledger.Commit": {Kind: Holds, Reason: "the walk reaches it only through commitUnderBound's call of committer.Commit, an interface the " +
			"census lists *docs.Ledger as implementing: removeArtifact, commitUnderBound's only production caller, hands it the pgx.Tx s.begin opened " +
			"(beginRemovalWrite, openArtifactWrite), which *docs.Ledger does not implement, and joins no docs.Ledger (it calls no docs.Service.Join), so " +
			"no Ledger.Commit runs on this route and none of its refusals can answer it",
			Facts: Facts{
				Code: map[string]string{
					"api.server.removeArtifact": "88847270a7e63ecd",
					"api.commitUnderBound":      "cac0dd1332eed29e",
				},
				Callers: map[string][]string{"api.commitUnderBound": {"api.server.removeArtifact"}},
			}},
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

var approvalRequestStops = map[string]RouteStop{
	"api.server.approvalIssueCoverage": {Kind: Drops, Reason: "the coverage the answer carries, which approvalCoverage reads before the request's transaction: " +
		"a read of it that fails is logged there and answers read false, and the request is recorded all the same, so no refusal beneath it is the call's answer"},
	"specform.ExtractStoredDocument": {Kind: Holds, Reason: "the form of The Spec's parse of the stored version texts the request names, which the judge reaches through refuseSpecForm: " +
		specFormParseReason},
	"graphstore.QueueNodes":    {Kind: Holds, Reason: approvalNodesReason},
	"graphstore.QueueCaused":   {Kind: Holds, Reason: approvalNodesReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: approvalNodesReason},
	"docs.Ledger.Commit":       {Kind: Holds, Reason: approvalLedgerReason, Facts: ledgerPublishFacts},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: approvalLedgerReason + "; the read it runs before the commit is the request's read back of " +
		"the approval ask it opened in that transaction (askReadBack), and no statement deletes an ask (Census.Undeleted)", Facts: ledgerPublishFacts},
}

const (
	approvalNodesReason  = "the request's node, its facts and its requester's follow (openApprovalAsk, renewApprovalAsk), over nodes and words the server builds"
	approvalLedgerReason = "the ledger refuses only the document writes it applies, and an approval request queues none: " +
		"the request is on no block and has no anchor; " + ledgerPublishReason
	removalNodesReason = "the removal's writes of the document's node, gone, of the first node the store did not hold, and of the stale lenses on it, " +
		"gone, over nodes the server builds from the row it removes and the person who removes it"
)

func withStops(stops ...map[string]RouteStop) map[string]RouteStop {
	union := map[string]RouteStop{}
	for _, each := range stops {
		maps.Copy(union, each)
	}
	return union
}

var commentCreateStops = map[string]RouteStop{
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds; " +
		"and " + askBlockFollowReason},
	"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
	"versions.Text": versionTextStop,
}

var commentEditStops = map[string]RouteStop{
	"api.commentBodyPrecondition": {Kind: Holds, Reason: ifMatchReason},
	"api.readCommentBody":         {Kind: Holds, Reason: ifMatchReason},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: ifMatchReason + "; every PATCH commits through docs.Ledger.Commit, which is CommitReading " +
		"with no read, and the document writes that commit applies are the margin projection of an anchored thread's record, which the judge " +
		"answers at-call with this commit (judgeCommentEdit's threadMarkAtCall, projectMarkAtCall); an edit in no anchored thread projects none; " +
		newerContentReason + "; " + ledgerPublishReason, Facts: ledgerPublishFacts},
	"versions.Text": versionTextStop,
}

var commentDeleteStops = map[string]RouteStop{
	"refs.PlanItemIndex": {Kind: Holds, Reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
	"versions.Text":      versionTextStop,
}

const ifMatchReason = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"

const newerContentReason = "DOC_NEWER_CONTENT (docs.newerContent) refuses a stored tree that holds an element this build does not know, which only " +
	"a newer build's write leaves while two builds serve one database: stored state no write of this server produces"

const architectureImportReason = "the import of the project's sources (architecture.Importer.Sync, SyncProject), which answers how each ended (architectureImport) " +
	"and no error: a failure the import records on the source's row (last_error) the route answers 200 with the row; one it could not record is logged " +
	"(logUnrecordedImport) and answered 500, a failed write and no refusal; and a source it found gone the handler refuses itself, through sourceHeldRefusal, " +
	"which the judge reaches (namedArchitectureSources), or with syncProjectSources' own 404. Its writes are the source's rows, its snapshots, the " +
	"components, their dependencies and facts, the repository's CI checks map its .dispatch/ci-checks.yaml states (writeCIChecksMap: ci_check_maps " +
	"and ci_check_map_heads), and the owner locks, events and display trees that record them, whose failure it records or logs as above"

var architectureImportUnread = map[string]string{
	"events.Broker.QueueAppendWithLogins":                           "672cb24eaa3d6606",
	"events.lockEventOwner":                                         "1ab14c505aee1f65",
	"store.WriteBatch.QueueLockWait":                                "04a0d4d1a87a9b75",
	"store.WriteBatch.Send":                                         "e1fbc8c3fdcdfc9a",
	"store.argumentReleaser.TraceRelease":                           "ab08b7549859ae36",
	"the function literal #1 in store.WriteBatch.QueueLockWait":     "40008c8346333a9e",
	"the function literal #1 in store.ensureTextTreePartitionInTx":  "5f38a3166d36c9ef",
	"the function literal #1 in store.guardedDropTextTreePartition": "20641a6f2beffbac",
	"the function literal #1 in store.withTextTreePartitionKey":     "96b8174d6317f2d0",
}

var runOnlyWrites = map[string]RouteStop{
	"graphstore.PlanChangedForRun": {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueNodes":        {Kind: Holds, Reason: runOnlyReason},
	"graphstore.QueueCaused":       {Kind: Holds, Reason: runOnlyReason},
}

const runOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

var documentGraphWrites = map[string]RouteStop{
	"graphstore.QueueNodes":                   {Kind: Holds, Reason: runOnlyReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused":                  {Kind: Holds, Reason: runOnlyReason + "; and " + answerFactsReason},
	"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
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
				"api.server.removeArtifact":    "88847270a7e63ecd",
				"api.server.openArtifactWrite": "e4c6af8ffefa18b9",
				"api.artifactIsUntouched":      "f970104474d95a24",
				"api.artifactRemovalClears":    "57b4d8d22edc77c4",
				"versions.DeleteVersionsOf":    "3003f11fa9f8d0c7",
			},
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": artifactVersionDeleters},
			Callers:  map[string][]string{"api.artifactRemovalClears": {"api.server.removeArtifact"}},
		}},
	"docs.Ledger.Commit":             issuePatchCommitStop,
	"docs.Ledger.CommitReading":      issuePatchCommitStop,
	"api.SpecForm.approvedSpecTexts": {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.specFormMarkdown":           {Kind: Holds, Reason: reopenSpecFormReadsReason},
	"api.artifactMetadata": {Kind: Holds, Reason: "the read of each document a withdrawn approval request names, which a reopen's judgment of the request " +
		"reads (openRestoredRequests, through SpecForm.readSpecForm, which reads the documents the request names and no other): the one statement that " +
		"deletes a document's row is its removal's (removeArtifact), which refuses a document any approval request names (artifactIsUntouched), and no " +
		"statement deletes an ask (Census.Undeleted), so the row stands while the request does",
		Facts: Facts{
			Code: map[string]string{
				"api.artifactMetadata":            "a53ce3f0f6e450dc",
				"api.SpecForm.readSpecForm":       "0e311898903bc2a7",
				"api.artifactIsUntouched":         "f970104474d95a24",
				"api.server.openRestoredRequests": "c8725ca3094009ea",
				"api.server.removeArtifact":       "88847270a7e63ecd",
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
				"api.server.writeIssueAttempt":     "142194bc6c98a856",
				"api.server.prepareRestoration":    "761b652900b187d0",
				"api.server.planReopenAbove":       "66bd6a44d974a6ed",
				"api.lockPatchOwnersAndParent":     "45fca9dfdd9d3c14",
				"docs.Service.ClosedIssueVersions": "b4fd93d2129679c4",
				"docs.lockArtifactOwner":           "ec94ed964e2a7faf",
				"docs.latestVersion":               "36c13917e50767c8",
				"api.server.removeArtifact":        "88847270a7e63ecd",
				"api.server.openArtifactWrite":     "e4c6af8ffefa18b9",
				"api.artifactRemovalClears":        "57b4d8d22edc77c4",
				"versions.DeleteVersionsOf":        "3003f11fa9f8d0c7",
				"api.server.createIssueFrom":       "3ade6dbdd9307dec",
				"docs.CreateDocument":              "2c6aa82d5283a955",
				"api.server.storeArtifact":         "ffda4d7e17489f95",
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
				"api.specFormHeldFrom":                 "4a7cf3eaa354a977",
				"api.hiddenIssueKeys":                  "69e275ea7b69623b",
				"api.seenIssueKeys":                    "5b87a343d3f73b2e",
				"api.server.prepareRestoration":        "761b652900b187d0",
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

const reopenSpecFormReadsReason = "the reads of the versions a reopen's judgment of each withdrawn approval request it restores names, whose errors the reopen " +
	"returns: they refuse only a version a request names that no row holds, stored state no write of this server produces; and " + issueDescendantsRow

const issueDescendantsRow = "the read of the issues under the spec's root (refs.IssueDescendants) answers one row: its select over the recursive WITH is " +
	"coalesce(array_agg(key order by key), '{}') with no GROUP BY, an aggregate, which answers one row over no rows too; its text takes the visibility " +
	"terms VisibleKind builds from stored kinds, which no hash of code holds, so Census.Built cannot pin it, and its not-found stays pinned here"

const specFormParseReason = "its one error is the UnreadableError of a stored text the parser refuses, or of one that declares a schema version this " +
	"build does not read (specform.UnreadableError, pmdoc.AdmitDeclared), which each of its callers keeps as a finding or an unread document of " +
	"the judgment and never returns (specFormJudge.read, SpecForm.approvedSpecTexts, definitionJoins), so no refusal of the parse is an answer"

var issueCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":       {Kind: Holds, Reason: issueCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused":      {Kind: Holds, Reason: issueCreateNodesReason},
	"docs.Ledger.Commit":          issueCreateCommitStop,
	"docs.Ledger.CommitReading":   issueCreateCommitStop,
	"api.requireIssueForAdvances": {Kind: Holds, Reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
	"docs.documentOwner": {Kind: Holds, Reason: "the one document a create seeds is its spec, which the create registers pending " +
		"(Ledger.RegisterPendingArtifact) before SeedText, so documentOwner answers its owner from the ledger and reads no row"},
	"api.server.loadIssue": {Kind: Holds, Reason: "the create reads back, in its own transaction, the issue it inserted just before (createIssueFrom); " +
		"for an external link another issue already holds, it reads the issue resolveIssueRef found by that link, which no write of this server deletes; " +
		"neither read can find no row"},
	"api.server.outageJoin":                   {Kind: Holds, Reason: "the outage route's join, which a create reaches only through the hooks of an outage create (outageCreate.Retry): POST /api/v2/issues passes none, so no step reaches it"},
	"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
	"versions.Text":                           versionTextStop,
}

const issueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

const resultCarryBranchReason = "recordResultCarry calls carryCheckResultInput.resultWrite, which sets CarriedFrom to the source commit; " +
	"this helper returns without reading or refusing where CarriedFrom is non-nil, so its fresh-result rules run only on the separate results route"

var issuePatchCommitStop = RouteStop{Kind: Holds, Reason: "the ledger's commit of the reopen's follow of stored versions " +
	"(docs.Service.FollowClosedIssueVersions), graph writes over nodes and words the server builds from stored versions; of the close's and " +
	"the reopen's writes of the issue's ask states into its documents (docs.Service.WriteIssueAskStates), whose refusals the judge answers " +
	"at-call with this commit where the issue holds an ask to write, or where a close finds a document of the issue in doc_settlements_pending, " +
	"whose settlement can open the issue's first ask (issueAskStatesAtCall), and which write nothing where neither holds, but for an edit that " +
	"no stored row shows yet, which is outside the check; of the close's sweep of its asks' blocks, which runs once the close has committed " +
	"and logs its failure, so it is never the call's answer (sweepClosedIssueAsks); of a status change's comment of Dispatch's system actor, " +
	"which has no anchor and writes no document (statusChangeRun.finish, queueIssueComment); writeIssueAttempt constructs each CommitReading " +
	"callback as a local literal only for a non-nil command-run mutation, and each literal calls goingIssueCommit with the commit transaction, " +
	"so an ordinary step passes nil and adds no read there; and " + newerContentReason + "; " + ledgerPublishReason,
	Facts: ledgerPublishFacts}

var issueCreateCommitStop = RouteStop{Kind: Holds, Reason: "it commits an empty document for a create whose body holds no spec, which it " +
	"cannot refuse, and for one whose body holds a spec the spec's seed, whose refusals the judge answers at-call with this commit " +
	"(judgeIssueCreateWrite, which names docs.Service.SeedText and docs.Ledger.CommitReading); createIssueFrom constructs its CommitReading " +
	"callback as a local literal only for a non-nil command-run mutation, and the literal calls goingIssueCommit with the commit transaction, " +
	"so an ordinary step passes nil and adds no read there; and " + newerContentReason + "; " + ledgerPublishReason,
	Facts: ledgerPublishFacts}

var commentNodeWrites = map[string]RouteStop{
	"graphstore.QueueAuthored": {Kind: Holds, Reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes": {Kind: Holds, Reason: "the comment's own node (queueCommentRow), whose visibility the going tool sets no input for; and " +
		documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the comment's own node (queueCommentCreated), whose visibility the going tool sets no input for; and " +
		answerFactsReason},
	"graphstore.CheckVisibilityAdmitted": {Kind: Holds, Reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

var messageCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: messageNodeReason},
}

var messageReplyStops = map[string]RouteStop{
	"graphstore.QueueNodes":           {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueCaused":          {Kind: Holds, Reason: messageNodeReason},
	"graphstore.QueueSessionRecorded": {Kind: Holds, Reason: answeredDeliveryReason},
	"graphstore.QueueWrite":           {Kind: Holds, Reason: answeredDeliveryReason},
	"api.server.answerDefinitionFrame": {Kind: Holds, Reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

var messageCorrectionStops = map[string]RouteStop{
	"api.loadMessageReplyParent": {Kind: Holds, Reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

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

var askCreateStops = map[string]RouteStop{
	"graphstore.QueueNodes":  {Kind: Holds, Reason: askCreateNodesReason + "; and " + documentNodesReason},
	"graphstore.QueueCaused": {Kind: Holds, Reason: askCreateNodesReason + "; and " + answerFactsReason},
	"asks.PlannedFollow.Queue": {Kind: Holds, Reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds; " +
		"and " + askBlockFollowReason},
	"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
	"versions.Text": versionTextStop,
}

const (
	askCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	askTransitionCommitReason = "the ledger's commit of a transition's copies of a block ask's block and of an approval's reviews, whose own refusals are those over a stored " +
		"document no write of this server produces; a block ask's write of its state into its block, which the document's bounds can refuse, the judge " +
		"answers at-call with this commit (blockStateAtCall); and a closed owner the transition refuses under the owner's lock before it writes " +
		"(requireOpenOwner), which the close takes too, and the judge refuses first by the same check (judgeAskUnderOwner, openOwnerRefusal), so " +
		"the commit never writes into a closed issue's document; " + newerContentReason + "; " + ledgerPublishReason
	askFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

const ledgerPublishReason = "docs.readLiveDeletes's 404 of a document marked deleted is beneath the ledger's commit only in CommitReading's publish of " +
	"the live writes it committed (Ledger.publish, Service.publishLiveWrite, publishLiveUpdate, applyCaptured, whose srv.Apply loads the room " +
	"through onLoadDocument), which runs once the commit has succeeded and answers nothing: publishLiveWrite logs a failed publish and fails the " +
	"room, and CommitReading answers nil after it, so that refusal is never the call's answer"

var ledgerPublishFacts = Facts{Code: map[string]string{
	"docs.Ledger.CommitReading":     "5dbed0d65aaa7376",
	"docs.Ledger.publish":           "59bb35881a48d210",
	"docs.Service.publishLiveWrite": "51a70bb3e712143a",
}}

var uploadStops = map[string]RouteStop{
	"docs.QueueNewArtifact": {Kind: Holds, Reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {Kind: Holds, Reason: "the new artifact's node the server builds (docs.QueueNewArtifact)"},
	"docs.Ledger.CommitReading": {Kind: Holds, Reason: "it commits an empty document's seed, which it cannot refuse, and nothing for a file; the " +
		"read it runs before the commit is the answer's read of the artifact's row (loadArtifactRowByID), which the upload inserted in that " +
		"transaction or updated there under the document owner's lock, which removeArtifact, the one statement that deletes the row, takes first; " +
		ledgerPublishReason, Facts: ledgerPublishFacts},
	"docs.Service.Blocks":                     {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptText":                   {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.KeptTexts":                  {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextWithAsks":               {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.TextsWithAsks":              {Kind: Holds, Reason: uploadAnswerReason},
	"docs.Service.VersionAskedText":           {Kind: Holds, Reason: uploadAnswerReason},
	"api.socketProjectCredential.canReadRoom": socketProjectAccessStop,
	"versions.Text":                           versionTextStop,
}

const uploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"

var socketProjectAccessStop = RouteStop{Kind: Holds, Reason: "the read of the project access of the credential a document socket was admitted " +
	"with: a write runs it only as the SocketWriteCheck withDocumentSocketCaller hands docs.WithDecidedSocketCaller, which " +
	"docs.checkSocketProjectAccess calls where the write's transaction stores the socket's unstored updates (Ledger.flushThrough); that function " +
	"answers every error of the check wrapped in errSocketProjectAccess, itself docs.ErrServiceUnavailable, which writeHandlerError answers 503 " +
	"DOC_SERVICE_UNAVAILABLE (documentErrorCode) before its pgx.ErrNoRows branch, and only api's own types and refs.ErrPrefixAmbiguous, which a " +
	"pgx read's error carries none of, come before it; each function between hands the error on as it is or with %w; its one other caller, " +
	"documentSocketStillReadsRoom, is the document socket's (GET /ws/doc/{room}), no write's, so no write answers this not-found",
	Facts: Facts{
		Code: map[string]string{
			"docs.checkSocketProjectAccess": "eb5afad3dda9db05",
			"api.documentErrorCode":         "0e9d8eb1440585d9",
		},
		Callers: map[string][]string{
			"api.socketProjectCredential.canReadRoom": {"api.withDocumentSocketCaller", "api.server.documentSocketStillReadsRoom"},
		},
	}}

var versionTextStop = RouteStop{Kind: Holds, Reason: "versions.Text reads one stored version by its number, and its not-found reaches a writer " +
	"on this route only through docs.approvedVersion, whose every caller hands it a number a read of the same transaction found: " +
	"carryNewestApproval the newest review's version, which NewestReview reads on the write's transaction, through carryApproval, whose one " +
	"caller is the document version write (writeVersionTx), and through CarryUploadedApproval, an upload's (storeArtifact); " +
	"changesAskAttributesAlone the version the open approval request names for the document, which openApprovalAsk reads on the write's " +
	"transaction (moveApprovalAsk), whose callers are writeVersionTx, an upload's MoveApprovalAsk (storeArtifact) and a reopen's follow " +
	"(Service.followVersion); and an issue restore's readSpecRemoval each number it read from artifact_versions on its transaction " +
	"(issueRestore.removalOf). A review and an approval request name a version that stood when " +
	"they were written, and a document's versions are deleted only all together by its removal (versions.DeleteVersionsOf, which only " +
	"removeArtifact sends, through artifactRemovalClears), which refuses a document any review or approval request names (artifactIsUntouched) " +
	"and takes its owner lock first, so the row stands on the write's snapshot. The other callers answer pgx.ErrNoRows themselves, so " +
	"versions.Text's not-found ends in them: editNoticeVersion as no version, and transactionVersionMarkdown, which these routes call for a " +
	"named version's diff (namedVersionDiff), as no version; specFormMarkdown, which these routes call for the form gate's read of a " +
	"document (specFormJudge.read), and blockWordingAt as VERSION_NOT_FOUND; documentVersionAt and readParentApprovalContent with errors of " +
	"their own. The census's caller items under this stop name the calls these routes make, not where the not-found goes; " +
	"refs.VersionTexts.BlockText runs on reference reads and on ordinary result recording and result carries, whose judges share " +
	"resolveCheckPin. ciPlanRoleTypes runs through annotateCIAttesters in loadCheckResults for result reads, the background check-states " +
	"settler and approved close preflights. The issue-update and status-change judges share the close preflight's stored reads; neither " +
	"issue-closing route has this stop",
	Facts: Facts{
		Code: map[string]string{
			"docs.approvedVersion":       "437b6acf08537ba1",
			"docs.Service.carryApproval": "4dd3d494d2ab0346",
			"docs.CarryUploadedApproval": "ae47e9b14dee8c07",
			"docs.moveApprovalAsk":       "404ac7fee65901fd",
			"docs.readSpecRemoval":       "a05a871b9d0efa8f",
		},
		Callers: map[string][]string{
			"versions.Text": {"api.server.documentVersionAt", "api.server.blockWordingAt", "api.readParentApprovalContent",
				"api.transactionVersionMarkdown", "api.specFormMarkdown", "docs.approvedVersion", "docs.editNoticeVersion",
				"refs.VersionTexts.BlockText", "api.ciPlanRoleTypes"},
			"docs.approvedVersion": {"docs.carryNewestApproval", "docs.changesAskAttributesAlone", "docs.readSpecRemoval"},
		},
	}}

var artifactVersionDeleters = []string{"api.artifactRemovalClears", "github.com/sjawhar/envoy/internal/dispatch/versions.DeleteVersionsOf"}
