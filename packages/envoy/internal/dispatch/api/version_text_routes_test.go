package api

import (
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type versionTextClass uint8

const (
	returnsVersionText versionTextClass = 1 << iota
	parsesStoredVersion
	versionMetadata
	noVersion
)

type versionTextRoute struct {
	route   string
	class   versionTextClass
	handler string
}

func (r versionTextRoute) returnsText() bool {
	return r.class&returnsVersionText != 0
}

var versionTextRoutes = []versionTextRoute{
	{route: "GET /api/v1", class: noVersion, handler: "(*server).getRouteIndex"},
	{route: "GET /api/v1/access/person", class: noVersion, handler: "(*server).getPersonAccessAnswer"},
	{route: "GET /api/v1/agents", class: noVersion, handler: "(*server).listAgents"},
	{route: "GET /api/v1/agents/known", class: noVersion, handler: "(*server).listKnownSessions"},
	{route: "GET /api/v1/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v1/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswers"},
	{route: "GET /api/v1/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifacts"},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", class: returnsVersionText, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessages"},
	{route: "GET /api/v1/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	{route: "GET /api/v1/artifacts/{id}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/artifacts/{id}/asks", class: versionMetadata, handler: "(*server).listArtifactAsks"},
	{route: "GET /api/v1/artifacts/{id}/blocks", class: versionMetadata, handler: "(*server).getArtifactBlocks"},
	{route: "GET /api/v1/artifacts/{id}/blocks/{block_id}", class: versionMetadata, handler: "(*server).getArtifactBlockPath"},
	{route: "GET /api/v1/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChanges"},
	{route: "GET /api/v1/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactComments"},
	{route: "GET /api/v1/artifacts/{id}/events", class: returnsVersionText, handler: "(*server).listArtifactEvents"},
	{route: "GET /api/v1/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).getArtifactReferences"},
	{route: "GET /api/v1/artifacts/{id}/reviews", class: versionMetadata, handler: "(*server).listArtifactReviews"},
	{route: "GET /api/v1/artifacts/{id}/spec-form", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactSpecForm"},
	{route: "GET /api/v1/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribers"},
	{route: "GET /api/v1/artifacts/{id}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactTextByID"},
	{route: "GET /api/v1/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/asks/open", class: noVersion, handler: "(*server).listOpenAsks"},
	{route: "GET /api/v1/asks/{id}", class: noVersion, handler: "(*server).getAsk"},
	{route: "GET /api/v1/asks/{id}/followers", class: noVersion, handler: "(*server).listAskFollowers"},
	{route: "GET /api/v1/asks/{id}/rewrites/stream", class: noVersion, handler: "(*server).streamAskRewrite"},
	{route: "GET /api/v1/block-links", class: versionMetadata, handler: "(*server).getBlockLinks"},
	{route: "GET /api/v1/broadcasts", class: noVersion, handler: "(*server).listBroadcasts"},
	{route: "GET /api/v1/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v1/ci-reconcile/passes", class: noVersion, handler: "(*server).listCIReconcilePasses"},
	{route: "GET /api/v1/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	{route: "GET /api/v1/comments/{id}", class: noVersion, handler: "(*server).getComment"},
	{route: "GET /api/v1/comments/{id}/blocks", class: noVersion, handler: "(*server).getCommentBlocks"},
	{route: "GET /api/v1/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v1/comments/{id}/history", class: noVersion, handler: "(*server).getCommentHistory"},
	{route: "GET /api/v1/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v1/credential-grants", class: noVersion, handler: "(*server).listCredentialGrants"},
	{route: "GET /api/v1/credential-requests", class: noVersion, handler: "(*server).listCredentialPending"},
	{route: "GET /api/v1/credentials/capabilities", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v1/dashboard/builds", class: noVersion, handler: "(*server).getDashboardBuilds"},
	{route: "GET /api/v1/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	{route: "GET /api/v1/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v1/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v1/delivery/runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v1/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v1/deploys", class: noVersion, handler: "(*server).listDeploys"},
	{route: "GET /api/v1/events/log", class: noVersion, handler: "(*server).listEventLog"},
	{route: "GET /api/v1/github/app-installation/{owner}/{repo}", class: noVersion, handler: "(*server).getAppInstallation"},
	{route: "GET /api/v1/going/capability", class: noVersion, handler: "(*server).getGoingCapability"},
	{route: "GET /api/v1/going/catalogue", class: noVersion, handler: "(*server).getGoingCatalogue"},
	{route: "GET /api/v1/going/requests/{id}/stream", class: noVersion, handler: "(*server).streamGoingAnswer"},
	{route: "GET /api/v1/handoffs/{id}", class: noVersion, handler: "(*server).getHandoff"},
	{route: "GET /api/v1/inbox", class: noVersion, handler: "(*server).listInbox"},
	{route: "GET /api/v1/issues", class: returnsVersionText, handler: "(*server).listIssues"},
	{route: "GET /api/v1/issues/resolve", class: noVersion, handler: "(*server).resolveIssue"},
	{route: "GET /api/v1/issues/{key}", class: returnsVersionText, handler: "(*server).getIssue"},
	{route: "GET /api/v1/issues/{key}/artifacts", class: returnsVersionText, handler: "(*server).listArtifacts"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/issues/{key}/asks", class: noVersion, handler: "(*server).listIssueAsks"},
	{route: "GET /api/v1/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	{route: "GET /api/v1/issues/{key}/collaborators", class: noVersion, handler: "(*server).getIssueCollaborators"},
	{route: "GET /api/v1/issues/{key}/comments", class: noVersion, handler: "(*server).listComments"},
	{route: "GET /api/v1/issues/{key}/constraints", class: noVersion, handler: "(*server).listIssueConstraints"},
	{route: "GET /api/v1/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverage"},
	{route: "GET /api/v1/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getIssueDecisions"},
	{route: "GET /api/v1/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEvents"},
	{route: "GET /api/v1/issues/{key}/handoffs", class: noVersion, handler: "(*server).listHandoffs"},
	{route: "GET /api/v1/issues/{key}/handoffs/bodies", class: noVersion, handler: "(*server).getHandoffBodies"},
	{route: "GET /api/v1/issues/{key}/handoffs/{phase}/latest", class: noVersion, handler: "(*server).getLatestHandoff"},
	{route: "GET /api/v1/issues/{key}/legion", class: noVersion, handler: "(*server).getLegionIssue"},
	{route: "GET /api/v1/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	{route: "GET /api/v1/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessages"},
	{route: "GET /api/v1/issues/{key}/messages/{id}", class: noVersion, handler: "(*server).getMessage"},
	{route: "GET /api/v1/issues/{key}/proposed", class: parsesStoredVersion, handler: "(*server).listIssueProposed"},
	{route: "GET /api/v1/issues/{key}/references", class: returnsVersionText, handler: "(*server).getIssueReferences"},
	{route: "GET /api/v1/issues/{key}/results", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listCheckResults"},
	{route: "GET /api/v1/issues/{key}/role-holders", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v1/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueSteps"},
	{route: "GET /api/v1/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribers"},
	{route: "GET /api/v1/issues/{key}/summary", class: versionMetadata, handler: "(*server).getIssueSummary"},
	{route: "GET /api/v1/lenses", class: versionMetadata, handler: "(*server).listLenses"},
	{route: "GET /api/v1/limits", class: noVersion, handler: "(*server).getLimits"},
	{route: "GET /api/v1/machine-logins", class: noVersion, handler: "(*server).listMachineLogins"},
	{route: "GET /api/v1/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokens"},
	{route: "GET /api/v1/me/agents/state", class: noVersion, handler: "(*server).getUserAgentState"},
	{route: "GET /api/v1/me/agreements", class: noVersion, handler: "(*server).listMyAgreements"},
	{route: "GET /api/v1/me/answers", class: noVersion, handler: "(*server).listMyAnswers"},
	{route: "GET /api/v1/me/asks/by-session", class: noVersion, handler: "(*server).getSessionAskCounts"},
	{route: "GET /api/v1/me/asks/waiting-count", class: noVersion, handler: "(*server).getAsksWaitingCount"},
	{route: "GET /api/v1/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	{route: "GET /api/v1/me/documents/{id}/read", class: versionMetadata, handler: "(*server).getDocumentRead"},
	{route: "GET /api/v1/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	{route: "GET /api/v1/me/replies", class: noVersion, handler: "(*server).listMyReplies"},
	{route: "GET /api/v1/me/reviews", class: noVersion, handler: "(*server).listMyReviews"},
	{route: "GET /api/v1/me/state", class: noVersion, handler: "(*server).getUserState"},
	{route: "GET /api/v1/members", class: noVersion, handler: "(*server).listMembers"},
	{route: "GET /api/v1/merge-window/repos/{owner}/{name}/tail", class: noVersion, handler: "(*server).getMergeWindowTail"},
	{route: "GET /api/v1/messages/{id}", class: noVersion, handler: "(*server).getMessageThread"},
	{route: "GET /api/v1/messages/{id}/blocks", class: noVersion, handler: "(*server).getMessageBlocks"},
	{route: "GET /api/v1/messages/{id}/history", class: noVersion, handler: "(*server).getMessageHistory"},
	{route: "GET /api/v1/near-copy-checks", class: noVersion, handler: "(*server).getNearCopyChecks"},
	{route: "GET /api/v1/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheck"},
	{route: "GET /api/v1/people", class: noVersion, handler: "(*server).listPeople"},
	{route: "GET /api/v1/people/{login}/nodes", class: noVersion, handler: "(*server).listPersonNodes"},
	{route: "GET /api/v1/priorities", class: noVersion, handler: "(*server).listPriorities"},
	{route: "GET /api/v1/priorities/{id}/history", class: noVersion, handler: "(*server).priorityHistory"},
	{route: "GET /api/v1/projects", class: noVersion, handler: "(*server).listProjects"},
	{route: "GET /api/v1/projects/{key}/access", class: noVersion, handler: "(*server).getProjectAccess"},
	{route: "GET /api/v1/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTree"},
	{route: "GET /api/v1/projects/{key}/architecture-source", class: noVersion, handler: "(*server).getArchitectureSource"},
	{route: "GET /api/v1/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSources"},
	{route: "GET /api/v1/projects/{key}/artifacts", class: returnsVersionText, handler: "(*server).listProjectArtifacts"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/summary", class: versionMetadata, handler: "(*server).getProjectDocumentSummary"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/projects/{key}/asks/waiting-count", class: noVersion, handler: "(*server).getProjectAsksWaitingCount"},
	{route: "GET /api/v1/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	{route: "GET /api/v1/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v1/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	{route: "GET /api/v1/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	{route: "GET /api/v1/projects/{key}/membership", class: noVersion, handler: "(*server).getProjectAccessAnswer"},
	{route: "GET /api/v1/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlans"},
	{route: "GET /api/v1/projects/{key}/related", class: returnsVersionText, handler: "(*server).getRelated"},
	{route: "GET /api/v1/projects/{key}/results", class: noVersion, handler: "(*server).listSpecCheckResults"},
	{route: "GET /api/v1/projects/{key}/spec-sources", class: noVersion, handler: "(*server).listProjectSpecSources"},
	{route: "GET /api/v1/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	{route: "GET /api/v1/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferenceTargets"},
	{route: "GET /api/v1/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferences"},
	{route: "GET /api/v1/references/questions", class: returnsVersionText, handler: "(*server).getReferenceQuestions"},
	{route: "GET /api/v1/related-checks", class: noVersion, handler: "(*server).getRelatedChecks"},
	{route: "GET /api/v1/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
	{route: "GET /api/v1/schema/blocks", class: noVersion, handler: "(*server).getBlockSchema"},
	{route: "GET /api/v1/search", class: returnsVersionText, handler: "(*server).search"},
	{route: "GET /api/v1/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	{route: "GET /api/v1/search/coverage", class: noVersion, handler: "(*server).searchCoverage"},
	{route: "GET /api/v1/search/results", class: returnsVersionText, handler: "(*server).search"},
	{route: "GET /api/v1/server-processes", class: noVersion, handler: "(*server).listServerProcesses"},
	{route: "GET /api/v1/settings/architecture-sources", class: noVersion, handler: "(*server).listArchitectureSources"},
	{route: "GET /api/v1/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
	{route: "GET /api/v1/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
	{route: "GET /api/v1/settings/project-default-assignees", class: noVersion, handler: "(*server).listProjectDefaultAssignees"},
	{route: "GET /api/v1/signins", class: noVersion, handler: "(*server).listSignIns"},
	{route: "GET /api/v1/users", class: noVersion, handler: "(*server).listUsers"},
	{route: "GET /api/v1/whoami", class: noVersion, handler: "(*server).whoami"},
	{route: "GET /api/v1/words", class: noVersion, handler: "(*server).getReaderWords"},

	{route: "GET /api/v2", class: noVersion, handler: "(*server).getRouteIndexV2"},
	{route: "GET /api/v2/access/person", class: noVersion, handler: "(*server).getPersonAccessAnswer"},
	{route: "GET /api/v2/access/projects/{key}/repositories", class: noVersion, handler: "(*server).getProjectRepositories"},
	{route: "GET /api/v2/agents", class: noVersion, handler: "(*server).listAgentsV2"},
	{route: "GET /api/v2/agents/states", class: noVersion, handler: "(*server).listAgentStates"},
	{route: "GET /api/v2/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswersV2"},
	{route: "GET /api/v2/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifactsV2"},
	{route: "GET /api/v2/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessagesV2"},
	{route: "GET /api/v2/agents/{session_id}/stream/history", class: noVersion, handler: "(*server).getAgentStreamHistory"},
	{route: "GET /api/v2/artifacts/{id}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactV2"},
	{route: "GET /api/v2/artifacts/{id}/asks", class: versionMetadata, handler: "(*server).listArtifactAsksV2"},
	{route: "GET /api/v2/artifacts/{id}/blocks/{block_id}", class: noVersion, handler: "(*server).getArtifactBlockPathV2"},
	{route: "GET /api/v2/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChangesV2"},
	{route: "GET /api/v2/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactCommentsV2"},
	{route: "GET /api/v2/artifacts/{id}/events", class: versionMetadata, handler: "(*server).listArtifactEventsV2"},
	{route: "GET /api/v2/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).listArtifactReferencesV2"},
	{route: "GET /api/v2/artifacts/{id}/reviews", class: noVersion, handler: "(*server).listArtifactReviewsV2"},
	{route: "GET /api/v2/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribersV2"},
	{route: "GET /api/v2/artifacts/{id}/versions", class: returnsVersionText, handler: "(*server).listArtifactVersionsV2"},
	{route: "GET /api/v2/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersionV2"},
	{route: "GET /api/v2/asks", class: returnsVersionText, handler: "(*server).listAsksV2"},
	{route: "GET /api/v2/asks/{id}", class: noVersion, handler: "(*server).getAskV2"},
	{route: "GET /api/v2/asks/{id}/rewrites/stream", class: noVersion, handler: "(*server).streamAskRewrite"},
	{route: "GET /api/v2/block-links", class: versionMetadata, handler: "(*server).getBlockLinksV2"},
	{route: "GET /api/v2/block-schema", class: noVersion, handler: "(*server).getBlockSchemaBytes"},
	{route: "GET /api/v2/broadcasts", class: noVersion, handler: "(*server).listBroadcastsV2"},
	{route: "GET /api/v2/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v2/ci-reconcile-passes", class: noVersion, handler: "(*server).listCIReconcilePassesV2"},
	{route: "GET /api/v2/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	{route: "GET /api/v2/comments/{id}", class: noVersion, handler: "(*server).getCommentV2"},
	{route: "GET /api/v2/comments/{id}/body", class: noVersion, handler: "(*server).getCommentBodyV2"},
	{route: "GET /api/v2/comments/{id}/corrections", class: noVersion, handler: "(*server).listCommentCorrectionsV2"},
	{route: "GET /api/v2/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v2/covered-repositories", class: noVersion, handler: "(*server).listCoveredRepositories"},
	{route: "GET /api/v2/credential-grants", class: noVersion, handler: "(*server).listCredentialGrantsV2"},
	{route: "GET /api/v2/credential-requests", class: noVersion, handler: "(*server).listCredentialRequestsV2"},
	{route: "GET /api/v2/dashboard-builds", class: noVersion, handler: "(*server).listDashboardBuildsV2"},
	{route: "GET /api/v2/definitions/{id}", class: noVersion, handler: "(*server).getDefinition"},
	{route: "GET /api/v2/delivery/measures", class: noVersion, handler: "(*server).getDeliveryMeasures"},
	{route: "GET /api/v2/delivery/pipeline", class: noVersion, handler: "(*server).getDeliveryPipeline"},
	{route: "GET /api/v2/delivery/timeline", class: noVersion, handler: "(*server).getDeliveryTimeline"},
	{route: "GET /api/v2/deploy-runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v2/deploys", class: noVersion, handler: "(*server).listDeploysV2"},
	{route: "GET /api/v2/design-gate-changes", class: noVersion, handler: "(*server).getDesignGateChanges"},
	{route: "GET /api/v2/events", class: noVersion, handler: "(*server).listEventLogV2"},
	{route: "GET /api/v2/events/pages", class: noVersion, handler: "(*server).listEventPagesV2"},
	{route: "GET /api/v2/going-actions", class: noVersion, handler: "(*server).listGoingActionsV2"},
	{route: "GET /api/v2/going-requests/{id}/stream", class: noVersion, handler: "(*server).streamGoingAnswer"},
	{route: "GET /api/v2/going-runs/{id}", class: noVersion, handler: "(*server).getGoingRun"},
	{route: "GET /api/v2/going-runs/{id}/events", class: noVersion, handler: "(*server).streamGoingRunEvents"},
	{route: "GET /api/v2/handoffs/{id}", class: noVersion, handler: "(*server).getHandoffV2"},
	{route: "GET /api/v2/issues", class: noVersion, handler: "(*server).listIssuesV2"},
	{route: "GET /api/v2/issues/{key}", class: returnsVersionText, handler: "(*server).getIssueV2"},
	{route: "GET /api/v2/issues/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueArtifactsV2"},
	{route: "GET /api/v2/issues/{key}/asks", class: noVersion, handler: "(*server).listIssueAsksV2"},
	{route: "GET /api/v2/issues/{key}/attestations", class: noVersion, handler: "(*server).listIssueAttestations"},
	{route: "GET /api/v2/issues/{key}/checks", class: noVersion, handler: "(*server).listIssueChecksV2"},
	{route: "GET /api/v2/issues/{key}/collaborators", class: noVersion, handler: "(*server).listIssueCollaboratorsV2"},
	{route: "GET /api/v2/issues/{key}/comments", class: noVersion, handler: "(*server).listIssueCommentsV2"},
	{route: "GET /api/v2/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverageV2"},
	{route: "GET /api/v2/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listIssueDecisionsV2"},
	{route: "GET /api/v2/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEventsV2"},
	{route: "GET /api/v2/issues/{key}/handoffs", class: noVersion, handler: "(*server).listIssueHandoffsV2"},
	{route: "GET /api/v2/issues/{key}/map", class: noVersion, handler: "(*server).getIssueMap"},
	{route: "GET /api/v2/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessagesV2"},
	{route: "GET /api/v2/issues/{key}/references", class: returnsVersionText, handler: "(*server).listIssueReferencesV2"},
	{route: "GET /api/v2/issues/{key}/role-holder-session-set", class: noVersion, handler: "(*server).getIssueRoleHolderSessionSet"},
	{route: "GET /api/v2/issues/{key}/role-holder-set", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v2/issues/{key}/step-tasks", class: noVersion, handler: "(*server).listIssueStepTasksV2"},
	{route: "GET /api/v2/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueStepsV2"},
	{route: "GET /api/v2/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribersV2"},
	{route: "GET /api/v2/known-sessions", class: noVersion, handler: "(*server).listKnownSessionsV2"},
	{route: "GET /api/v2/legion/admission-blocks", class: noVersion, handler: "(*server).getLegionAdmissionBlocks"},
	{route: "GET /api/v2/lens-kinds", class: noVersion, handler: "(*server).listLensKindsV2"},
	{route: "GET /api/v2/lenses", class: versionMetadata, handler: "(*server).listLensesV2"},
	{route: "GET /api/v2/limit-set", class: noVersion, handler: "(*server).getLimits"},
	{route: "GET /api/v2/machine-logins", class: noVersion, handler: "(*server).listMachineLoginsV2"},
	{route: "GET /api/v2/me", class: noVersion, handler: "(*server).getMeV2"},
	{route: "GET /api/v2/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokensV2"},
	{route: "GET /api/v2/me/answers", class: noVersion, handler: "(*server).listMyAnswersV2"},
	{route: "GET /api/v2/me/asks/by-session", class: noVersion, handler: "(*server).getSessionAskCounts"},
	{route: "GET /api/v2/me/asks/waiting-count", class: noVersion, handler: "(*server).getAsksWaitingCount"},
	{route: "GET /api/v2/me/definitions", class: noVersion, handler: "(*server).listMyDefinitions"},
	{route: "GET /api/v2/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	{route: "GET /api/v2/me/inbox", class: noVersion, handler: "(*server).listMyInboxV2"},
	{route: "GET /api/v2/me/marks", class: noVersion, handler: "(*server).listMarksV2"},
	{route: "GET /api/v2/me/marks/{kind}/{id}", class: noVersion, handler: "(*server).getMarkV2"},
	{route: "GET /api/v2/me/signins", class: noVersion, handler: "(*server).listSignInsV2"},
	{route: "GET /api/v2/me/threads", class: noVersion, handler: "(*server).listMyThreadsV2"},
	{route: "GET /api/v2/members", class: noVersion, handler: "(*server).listMembers"},
	{route: "GET /api/v2/merge-bot/groups", class: noVersion, handler: "(*server).getMergeBotGroups"},
	{route: "GET /api/v2/merge-bot/journal", class: noVersion, handler: "(*server).getMergeBotJournal"},
	{route: "GET /api/v2/merge-bot/shadow", class: noVersion, handler: "(*server).getMergeBotShadow"},
	{route: "GET /api/v2/merge-bot/staging", class: noVersion, handler: "(*server).getMergeBotStaging"},
	{route: "GET /api/v2/merge-bot/tree-checks", class: noVersion, handler: "(*server).getMergeBotTreeChecks"},
	{route: "GET /api/v2/merge-window/decisions", class: noVersion, handler: "(*server).getMergeWindowDecisions"},
	{route: "GET /api/v2/messages/{id}", class: noVersion, handler: "(*server).getMessageV2"},
	{route: "GET /api/v2/messages/{id}/corrections", class: noVersion, handler: "(*server).listMessageCorrectionsV2"},
	{route: "GET /api/v2/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheckV2"},
	{route: "GET /api/v2/nodes", class: noVersion, handler: "(*server).listPersonNodesV2"},
	{route: "GET /api/v2/openapi", class: noVersion, handler: "(*server).getOpenAPIV2"},
	{route: "GET /api/v2/priorities", class: noVersion, handler: "(*server).listPrioritiesV2"},
	{route: "GET /api/v2/priorities/{id}/acts", class: noVersion, handler: "(*server).listPriorityActsV2"},
	{route: "GET /api/v2/projects", class: noVersion, handler: "(*server).listProjectsV2"},
	{route: "GET /api/v2/projects/{key}/access", class: noVersion, handler: "(*server).getProjectAccess"},
	{route: "GET /api/v2/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTreeV2"},
	{route: "GET /api/v2/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSourcesV2"},
	{route: "GET /api/v2/projects/{key}/artifacts", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listProjectArtifactsV2"},
	{route: "GET /api/v2/projects/{key}/asks/waiting-count", class: noVersion, handler: "(*server).getProjectAsksWaitingCount"},
	{route: "GET /api/v2/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	{route: "GET /api/v2/projects/{key}/delivery", class: noVersion, handler: "(*server).getProjectDelivery"},
	{route: "GET /api/v2/projects/{key}/exclusion-roster", class: noVersion, handler: "(*server).getProjectExclusionRoster"},
	{route: "GET /api/v2/projects/{key}/issues", class: noVersion, handler: "(*server).listProjectIssuesV2"},
	{route: "GET /api/v2/projects/{key}/legion/board", class: noVersion, handler: "(*server).getLegionBoard"},
	{route: "GET /api/v2/projects/{key}/legion/daemon", class: noVersion, handler: "(*server).getLegionSetting"},
	{route: "GET /api/v2/projects/{key}/legion/observations", class: noVersion, handler: "(*server).listLegionObservations"},
	{route: "GET /api/v2/projects/{key}/membership", class: noVersion, handler: "(*server).getProjectAccessAnswer"},
	{route: "GET /api/v2/projects/{key}/near-copy-checks", class: noVersion, handler: "(*server).listNearCopyChecksV2"},
	{route: "GET /api/v2/projects/{key}/pipeline", class: noVersion, handler: "(*server).getProjectPipeline"},
	{route: "GET /api/v2/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlansV2"},
	{route: "GET /api/v2/reference-reads", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceReads"},
	{route: "GET /api/v2/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferenceTargetsV2"},
	{route: "GET /api/v2/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listReferencesV2"},
	{route: "GET /api/v2/related-check-stats", class: noVersion, handler: "(*server).getRelatedCheckStatsV2"},
	{route: "GET /api/v2/repositories/{owner}/{repo}/app-installation", class: noVersion, handler: "(*server).getAppInstallation"},
	{route: "GET /api/v2/repositories/{owner}/{repo}/forward-merge", class: noVersion, handler: "(*server).getForwardMerges"},
	{route: "GET /api/v2/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
	{route: "GET /api/v2/search-coverage", class: noVersion, handler: "(*server).searchCoverage"},
	{route: "GET /api/v2/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	{route: "GET /api/v2/search-results", class: returnsVersionText, handler: "(*server).searchResultsV2"},
	{route: "GET /api/v2/server-processes", class: noVersion, handler: "(*server).listServerProcesses"},
	{route: "GET /api/v2/settings/credential-broker", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v2/settings/delivery", class: noVersion, handler: "(*server).getDeliverySettings"},
	{route: "GET /api/v2/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
	{route: "GET /api/v2/settings/text-model", class: noVersion, handler: "(*server).getTextModelSetting"},
	{route: "GET /api/v2/source-maps/{file}", class: noVersion, handler: "(*server).getSourceMap"},
	{route: "GET /api/v2/users", class: noVersion, handler: "(*server).listUsersV2"},
	{route: "GET /api/v2/words", class: noVersion, handler: "(*server).getReaderWords"},
	{route: "GET /api/v2/workflow-changes", class: noVersion, handler: "(*server).getWorkflowChanges"},
}

func handlerFuncName(handler any) string {
	fn := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimPrefix(name, "api.")
	return strings.TrimSuffix(name, "-fm")
}

func productionGETHandlers() map[string]string {
	served := &server{}
	handlers := make(map[string]string)
	for _, decl := range routeRegistry {
		if decl.TestHook || decl.Method != http.MethodGet {
			continue
		}
		handlers[decl.Method+" "+decl.Pattern] = handlerFuncName(decl.Handler)
	}
	for _, row := range served.routeRows() {
		if row.Method != http.MethodGet {
			continue
		}
		name := handlerFuncName(row.Handler)
		for _, mounted := range mountRow(row) {
			handlers[mounted.Method+" "+mounted.Pattern] = name
		}
	}
	return handlers
}

// TestEveryGETRowIsClassifiedForVersionText holds the classification table (versionTextRoutes) to
// the production route table ((&server{}).routes(), which excludes test hooks because
// Deps.TestHooks.Enabled is false). A GET row added to the server fails here until someone reads
// its handler and classes it, and an entry naming a removed route fails too.
func TestEveryGETRowIsClassifiedForVersionText(t *testing.T) {
	t.Parallel()

	mounted := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet {
			continue
		}
		mounted[route.Method+" "+route.Pattern] = true
	}
	if len(mounted) == 0 {
		t.Fatal("the production route table holds no GET route, so the walk read nothing")
	}

	handlers := productionGETHandlers()
	var problems []string
	seen := make(map[string]bool, len(versionTextRoutes))
	var returnsOnly, both, parsesOnly, metadata, none int

	for _, entry := range versionTextRoutes {
		if seen[entry.route] {
			problems = append(problems, entry.route+": listed more than once in versionTextRoutes")
			continue
		}
		seen[entry.route] = true

		if !mounted[entry.route] {
			problems = append(problems, entry.route+": in versionTextRoutes, but names no production GET row of the route table")
			continue
		}

		validFlags := returnsVersionText | parsesStoredVersion | versionMetadata | noVersion
		switch {
		case entry.class == 0 || entry.class&^validFlags != 0:
			problems = append(problems, entry.route+": invalid versionTextClass")
		case entry.class&(versionMetadata|noVersion) != 0 && entry.class != versionMetadata && entry.class != noVersion:
			problems = append(problems, entry.route+": versionMetadata and noVersion cannot combine with another class")
		}

		wantHandler := handlers[entry.route]
		if entry.handler == "" {
			problems = append(problems, entry.route+": missing handler name")
		} else if entry.handler != wantHandler {
			problems = append(problems, entry.route+": handler "+entry.handler+", route table dispatches to "+wantHandler)
		}

		switch entry.class {
		case returnsVersionText:
			returnsOnly++
		case returnsVersionText | parsesStoredVersion:
			both++
		case parsesStoredVersion:
			parsesOnly++
		case versionMetadata:
			metadata++
		case noVersion:
			none++
		}
	}

	for name := range mounted {
		if !seen[name] {
			problems = append(problems, name+": production GET row is not classified in versionTextRoutes (dispatches to "+handlers[name]+")")
		}
	}

	slices.Sort(problems)
	t.Logf("walked %d production GET rows (test hooks excluded): %d returnsVersionText (%d alone, %d also parsesStoredVersion), %d parsesStoredVersion alone, %d versionMetadata, %d noVersion",
		len(mounted), returnsOnly+both, returnsOnly, both, parsesOnly, metadata, none)
	if len(problems) > 0 {
		t.Errorf("versionTextRoutes has %d problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}
}
