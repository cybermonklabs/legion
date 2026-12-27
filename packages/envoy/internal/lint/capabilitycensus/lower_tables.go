package capabilitycensus

import "github.com/sjawhar/envoy/internal/lint/internal/report"

var lowerTables = Census{
	Undeleted:     undeletedTables,
	RequestScoped: requestScoped,
	RequestStrips: requestStrips,
	Packages:      censusPackages,
	RouteFacts:    routeFacts,
}

var censusPackages = map[string]string{
	"ratelimit": report.ModulePath + "/internal/dispatch/githubapp/ratelimit",
	"routing":   report.ModulePath + "/internal/dispatch/platform/routing",
	"store":     report.ModulePath + "/internal/dispatch/store",
}

var requestScoped = map[string]string{
	"docs.Ledger": "every Ledger is made for one transaction (queueWrites, Service.Join and joinAtOnce in ledger.go, and the own-transaction " +
		"writers of service.go and settlement.go) and committed or discarded with it; the two types that hold one, settlement and " +
		"blockWriteReads, are request-scoped too",
	"docs.settlement":      "Service.settleRoomWithin makes one for each settlement it runs (settlement.go) and drops it when that settlement ends",
	"docs.blockWriteReads": "readAheadOfBlockWrite makes one for the block write it reads ahead of (ask_roll_window.go), whose caller drops it with that write",
	"store.beforeRequestWriteCommitKey": "WithBeforeRequestWriteCommit chains its step onto the request's context under it (pool.go), and the census " +
		"holds each call of it to a route's request path and the context it answers to its run (scopedSetterFaults): withControllerAdmission " +
		"returns it as r.WithContext (controller_rule.go). A context.WithoutCancel copy that the request's own code keeps and commits under on its " +
		"own goroutine runs that request's own work, so the step it keeps is the request's own; a side effect that writes nothing of the " +
		"request's write takes it off itself (WithoutRequestWriteCommit, pool.go; ratelimit.Store.record). On the walk of each route whose own " +
		"path calls WithBeforeRequestWriteCommit (its handler, routeLayers, and the steps its callers install), work a go statement starts, and " +
		"work a runner can share with another request, takes the step off before it hands the context on, which package api's pass holds " +
		"(Census.RequestStrips), unless an entry of Census.UnsharedWork pins code that shows that work's results reach no other request. " +
		"Request-local holders such as store.cutRow.ctx and cutBatchResults.ctx keep the context only for the read they serve (pool_cut.go)",
}

var requestStrips = map[string]string{
	"store.WithoutBeforeCommit":       "store.beforeRequestWriteCommitKey",
	"store.WithoutRequestWriteCommit": "store.beforeRequestWriteCommitKey",
}

var undeletedTables = map[string][]string{
	"asks": {"route PATCH /api/v2/issues/{key} api.artifactMetadata", "route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"route PUT /api/v2/asks/{id}/state docs.Ledger.CommitReading", "route POST /api/v2/artifacts/{id}/approval-requests docs.Ledger.CommitReading",
		"route PATCH /api/v2/issues/{key} api.specFormRestoreReason",
		"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions", "state api.server.loadAskOwnerAndScope"},
	"comments": {"state api.scanComment"},
	"events":   {"route PATCH /api/v2/issues/{key} docs.Service.FollowClosedIssueVersions"},
	"issues": {"route PATCH /api/v2/issues/{key} docs.Service.ClosedIssueVersions", "route POST /api/v2/issues/{key}/lenses api.lockIssueOwner",
		"route PUT /api/v2/asks/{id}/state docs.Service.SettleCopiesOf",
		"state POST /api/v2/issues/{key}/comments the function literal #1 in api.pooledOwnerRead",
		"state api.readStatusChange", "state api.scanIssueRow"},
	"messages": {"state api.scanMessage"},
}

var artifactVersionDeleters = []string{"api.artifactRemovalClears", "github.com/sjawhar/envoy/internal/dispatch/versions.DeleteVersionsOf"}

var routeFacts = map[string]map[string]RouteFacts{
	"PATCH /api/v2/issues/{key}": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"docs.Service.FollowClosedIssueVersions": {
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": artifactVersionDeleters},
			Callers:  map[string][]string{"api.artifactRemovalClears": {"api.server.removeArtifact"}},
		},
		"api.artifactMetadata": {
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}},
		},
		"docs.Service.ClosedIssueVersions": {
			Deleters: map[string][]string{"artifacts": {"api.server.removeArtifact"}, "artifact_versions": artifactVersionDeleters},
			Inserters: map[string][]string{"artifacts": {"api.server.createIssueFrom", "docs.QueueNewArtifact", "main.seedRun.writeDocument",
				"eval.seedWriter.writeIssues", "eval.seedWriter.writeArtifacts"}},
			Callers: map[string][]string{
				"api.artifactRemovalClears": {"api.server.removeArtifact"},
				"docs.QueueNewArtifact":     {"api.server.storeArtifact", "docs.CreateDocument"},
			},
		},
	},
	"PATCH /api/v2/asks/{id}": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"PATCH /api/v2/comments/{id}": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"DELETE /api/v2/comments/{id}": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/issues/{key}/comments": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/issues": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/artifacts/{id}/comments": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/issues/{key}/asks": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/artifacts/{id}/asks": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"PUT /api/v2/asks/{id}/state": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
	},
	"PUT /api/v2/comments/{id}/state": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"DELETE /api/v2/artifacts/{id}": {
		"docs.Ledger.Commit": {
			Callers: map[string][]string{"api.commitUnderBound": {"api.server.removeArtifact"}},
		},
	},
	"POST /api/v2/issues/{key}/artifacts": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/projects/{key}/artifacts": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
	"POST /api/v2/agents/{session_id}/artifacts": {
		"api.socketProjectCredential.canReadRoom": socketProjectAccessFacts,
		"versions.Text": versionTextFacts,
	},
}

var socketProjectAccessFacts = RouteFacts{
	Callers: map[string][]string{
		"api.socketProjectCredential.canReadRoom": {"api.withDocumentSocketCaller", "api.server.documentSocketStillReadsRoom"},
	},
}

var versionTextFacts = RouteFacts{
	Callers: map[string][]string{
		"versions.Text": {"api.server.documentVersionAt", "api.server.blockWordingAt", "api.readParentApprovalContent",
			"api.transactionVersionMarkdown", "api.specFormMarkdown", "docs.approvedVersion", "docs.editNoticeVersion",
			"refs.VersionTexts.BlockText", "api.ciPlanRoleTypes"},
		"docs.approvedVersion": {"docs.carryNewestApproval", "docs.changesAskAttributesAlone", "docs.readSpecRemoval"},
	},
}
