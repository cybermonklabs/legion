package advisorystore

// Order is the published lock order, every row of the registry once each: a transaction takes a
// row only after each row it holds that comes before it here, but for a known cycle's exempt
// edges. The recorded edges decide where a row that they name stands; a
// row that no recorded edge names stands where the code of its writers takes it: an access write
// takes the approval lock of the person it removes, a group's name and then that group's owner
// before a project's owner lock (access.LockForAccessWrite, access.PutGroup), and the session
// owners' lock last (accessrule.RecordReachedProjects); a pull request's head write takes its
// repository's default-branch lock, shared, and then its link-read lock, before any owner lock
// (delivery.UpsertPullRequestHead), as the walk of stored merged pull requests takes its
// repositories' and then its pull requests' (delivery.AttributePullRequests), and a write of a
// repository's default branch takes that lock exclusive before the owner locks of the finalized
// pull requests it corrects (delivery's refreshRepositoryBranches); the lens catalogue's add
// takes a kind's lock first in its own transaction (graphstore.AddLensKind); the meaning vectors'
// owner lock comes after every lock a writer of embeddings holds, since the triggers of that write
// take it, shared, and the fill's batch, a move of a project's vectors, which holds the partition
// attach's lock, the stale sweep, the owner repair, which has locked its queue entry before, and the
// marking of repeats, which can have deleted its queue rows before, only try it; a merge bot
// staging's start, the snippet
// cache's publication, a session move's reservation,
// consumption and assignment, a CI lane control's apply, a receipt debt's claim, the push waits'
// comparison and an enrollment's seed of them (pushstore.LockWaits), a storetest binary's claim of
// its run and a sweep's try of an ended run's key (storetest's claimRun, sweepOrphans), the display
// tree partitions' ensure and repair, the index retirement, the
// owed index job, the migration run's shared-key session, the index builds of a release before that
// job and the ClickHouse migration runner take their lock with no other; the meaning vector index
// build only tries its lock, and holds it while it takes a project's owner lock to record a graph's
// first try; the lock of a
// document's rows in document_words comes after the document's room, since a removal takes it last,
// in the trigger of its versions, and the step that stores those rows takes no other lock but the
// lease of the first fill, before it; a step of
// a meaning vector partition only tries the partition attach's lock, and the step that attaches takes
// the project's owner lock before it; the kept backlink counts' worker tries the expansion's key, or the
// keys of the asks it
// counts, with no other lock; an HNSW freeze pass tries its work guard under its duty lease, on a
// connection of its own; a move between equal neighbours tries its issue rank keys after its owner
// locks (boardrank.TryRankKeys), and so does a create its one (boardrank.LockLast),
// which a try may do, since it waits for nothing; the priority members' lock comes after every
// lock a transaction takes before its commit, since the deferred triggers of priority_members and
// issue_resolved take it at the commit and each boot fill's batch takes no other; and the locks of
// the sessions and then of the people of person_nodes come after that one and after the lock of a
// command bar item, which its guards take at the commit (going_copies_lock), since the deferred
// trigger that takes them runs behind every other deferred trigger (person_nodes_settle) and each
// batch of their fill takes one person's lock with no other. A duty lease comes first: a pass
// holds its duty lease on its lease connection across every lock it takes there and only ever
// tries it, as a unit of a duty that tries it for its transaction alone does first
// (duty.TryTransactionLease). The migration runner's key comes next: the runner holds it,
// session-level, on the connection that applies each migration (store's inMigrationLockTx),
// where a migration's own statements, and the triggers its writes fire, take other classes, as
// the fill of legion_current takes the observations' lock (migration 20261222194310);
// and it only ever tries the key, polling on a connection that holds
// nothing (store's pollSessionKey). A boot raises the event ids after its migrations, in a
// transaction that takes no other lock and only tries the raise's key (events.RaiseIDs). A GitHub
// installation's GraphQL slot comes last: a query holds it on a connection of its lane's pool
// across its send and the record of GitHub's answer, and takes no other lock while it does
// (store.Pool.TakeGraphQLSlot). A command-bar run's claim and renewal take its worker instance's
// lock before the lock of a person's runs, which a create takes first in a transaction of its own
// (goingrun). A run's reversal takes its reviewed writes' lock
// (going.LockGoingWrites, through GoingRouteMutation.PrepareIssueWrite) before its deploy,
// dependency, rank and owner locks; an approved call holds it in a separate guard transaction
// around its canonical write route (going.callApprovedRow). A deploy write takes its repository's
// program set, shared, and then its program's lock, first in its own transaction
// (delivery.RecordDeploy, delivery.RecordProductionDeploys); a close takes the program set
// exclusive, or the locks of the programs it checks shared, after a reversal's reviewed writes'
// lock (delivery.LockCheckedDeploys). An issue's PATCH of a status or a
// parent takes its project's proven-sessions lock, shared, after a reversal's reviewed writes'
// lock, and a write of the setting takes it exclusive first in its transaction
// (access.lockProvenSessions). An issue's create
// and PATCH take the link lock of each GitHub issue they link, in the order of the links' keys,
// after those and before their dependency, rank and owner locks (api.lockGitHubIssueLinks). A write
// of the wait graph takes the deployment's dependency lock and then, before its rank and owner
// locks, the locks of the issue trees that it reads and changes.
// This package's README.md states it between its order markers
// (TestTheREADMEStatesThePublishedOrder).
var Order = []string{
	DutyLease.Name,
	Migration.Name,
	WorkflowTaskAttemptKeysFill.Name,
	EventIDsRaise.Name,
	LensKind.Name,
	GoingAgent.Name,
	GoingRuns.Name,
	GoingPlanWrites.Name,
	DeployProgramSet.Name,
	DeployProgram.Name,
	ProvenSessions.Name,
	ExternalLink.Name,
	ProjectIssueDependencies.Name,
	DeploymentIssueDependencies.Name,
	DependencyTree.Name,
	PersonMarks.Name,
	MachineLoginApprovals.Name,
	AccessGroupName.Name,
	GroupOwner.Name,
	ProjectArtifacts.Name,
	AgentArtifacts.Name,
	RepositoryDefaultBranch.Name,
	PullRequestLinkRead.Name,
	OwnerArtifact.Name,
	OwnerIssue.Name,
	OwnerProject.Name,
	IssueRank.Name,
	ProjectCopies.Name,
	DocumentRoom.Name,
	DocumentWords.Name,
	SpecTerms.Name,
	PriorityRank.Name,
	SlackChannels.Name,
	SessionOwner.Name,
	SessionTie.Name,
	TestHook.Name,
	StoretestTemplateHold.Name,
	StoretestTemplateBuild.Name,
	StoretestRun.Name,
	DashboardAssets.Name,
	DeliverySessionGroups.Name,
	DeliveryChangeLog.Name,
	LegionObservations.Name,
	SearchItems.Name,
	GitHubSnippetCache.Name,
	SearchIndexBuild.Name,
	MeaningVectorIndexBuild.Name,
	IndexRetirement.Name,
	OwedIndexBuild.Name,
	MeaningVectorPartition.Name,
	TextTreePartition.Name,
	MergeWindowPostBudget.Name,
	MergeBotStagingStart.Name,
	SessionMoves.Name,
	CILaneControls.Name,
	CILoss.Name,
	MergeWindowBase.Name,
	MergeWindowReadinessCheck.Name,
	PushWaits.Name,
	BacklinkCountsExpansion.Name,
	BacklinkCountsAsk.Name,
	SearchCoverageCounts.Name,
	FilesBackfill.Name,
	HNSWFreezeWork.Name,
	ProcessRegistry.Name,
	BuildAnnounce.Name,
	MeaningVectorsOwner.Name,
	PriorityMembers.Name,
	CommandBarItem.Name,
	PersonNodesSession.Name,
	PersonNodesPerson.Name,
	ClickHouseMigration.Name,
	MigrationRun.Name,
	GitHubGraphQLSlot.Name,
}
