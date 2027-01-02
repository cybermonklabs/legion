package advisorystore

const (
	// OwnerLockNamespace, "OWNR" in ASCII, is the first of the owner lock's two keys:
	// pg_advisory_xact_lock(OwnerLockNamespace, hashtext('<kind>:<key>')) (store.Owner.LockKey).
	OwnerLockNamespace     int32 = 0x4F574E52
	PersonMarksNamespace   int32 = 0x4D41524B
	TestHookNamespace      int32 = 0x484F4F4B
	ProjectCopiesNamespace int32 = 0x434F5059
	// DocumentWordsNamespace, "WORD" in ASCII, is the first key of the lock of a document's rows in
	// document_words (DocumentWords). The trigger document_words_remove takes it as a number.
	DocumentWordsNamespace int32 = 0x574F5244
	// LeaseNamespace, "LOOP" in ASCII, is the first key of a duty lease (DutyLease).
	LeaseNamespace                 int32 = 0x4C4F4F50
	MergeWindowPostBudgetNamespace int32 = 0x4d575254
	HNSWFreezeWorkNamespace        int32 = 0x46525A45
	DependencyTreeLockNamespace    int32 = 0x54524545
	FilesBackfillKey               int64 = 0x4c45_4749_4f4e_3532
	ProcessRegistryKey             int64 = 0x4450524F43524547
	BuildAnnounceKey               int64 = 0x44414E4E4F554E43
	ObservationsLockKey            int32 = 6901
	SearchIndexLockKey             int64 = 0x5352434849445842
	IndexRetirementKey             int64 = 0x5245544952454958
	OwedIndexLockKey               int64 = 0x4F57454449445842
	MeaningVectorsIndexLockKey     int64 = 0x4d56454349445842
	MeaningGraphBuildsKey          int64 = 0x4d47524150484244
	MeaningVectorsPartitionKey     int64 = 0x4d56454350415254
	TextTreePartitionLockKey       int64 = 0x5454524550415254
	MigrationKey                   int64 = 8150001
	WorkflowTaskAttemptKeysFillKey int64 = 0x4154544b4559464c
	ClickHouseMigrationKey         int64 = 0x4348534348454D41
	MigrationRunKey                int64 = 0x4d49475241544553
	KeyFillBatchTurnKey            int64 = 8150071
	SessionFirstUseNamespace       int32 = 0x53455353
	// SourceValueNamespace, "SEST" in ASCII, is the first key of the lock on a value by which rows find
	// a parent (SourceValue).
	SourceValueNamespace     int32 = 0x53455354
	FenceGateNamespace       int32 = 0x46454E43
	FenceActivationNamespace int32 = 0x46454E41
	FenceActivationKey       int32 = 0
	SessionOwnerName               = "dispatch-session-owner"
	SessionTieName                 = "dispatch-session-tie"
	DashboardAssetsName            = "dispatch-dashboard-assets"
)

const (
	ownerLockStatement = `select locked_key from public.owner_lock('exclusive', $1, $2::text[], 0, 0) as owner_lock`
	ownersLockShared   = `select locked_key from public.owner_lock('shared', $1, $2::text[], 0, 0) as owner_lock`
	ownersTryLock      = `select locked_key from public.owner_lock('try', $1, $2::text[], 0, 0) as owner_lock`
	ownersTryShared    = `select listed.lock_key from pg_catalog.unnest($2::text[]) as listed(lock_key)
	where pg_catalog.pg_try_advisory_xact_lock_shared($1, pg_catalog.hashtext(listed.lock_key))`
	ownerWriteLock     = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	sessionOwnerShared = `select pg_advisory_xact_lock_shared(hashtext('` + SessionOwnerName + `'), hashtext($1::text))`
	sessionTieSQL      = `select pg_advisory_xact_lock(hashtext('` + SessionTieName + `'), hashtext($1::text))`
	sessionOwnersHead  = `select count(pg_advisory_xact_lock(hashtext('` + SessionOwnerName + `'), hashtext(lost.login)))
	from (select distinct tied.login `
	sessionOwnersTail = `
		order by tied.login offset 0) as lost`
	sessionOwnersExclusive      = sessionOwnersHead + `from unnest($1::text[]) as tied (login)` + sessionOwnersTail
	machineLoginExclusive       = `select pg_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0))`
	machineLoginTry             = `select pg_try_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0))`
	accessGroupNameSQL          = `select pg_advisory_xact_lock(hashtextextended('access_group:' || $1, 0))`
	slackChannelsSQL            = `select pg_advisory_xact_lock(hashtext('dispatch-slack-channel'), 0)`
	groupOwnerSQL               = `select pg_advisory_xact_lock(hashtext('dispatch-group-owner'), hashtext($1))`
	agentArtifactsSQL           = `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`
	agentArtifactsTry           = `select pg_try_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`
	projectIssueDependenciesSQL = `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`
	deploymentIssueDependenciesSQL = `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`
	deploymentIssueDependenciesShared = `
		select pg_advisory_xact_lock_shared(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`
	milestoneWaitsSQL = `select pg_advisory_xact_lock(hashtext('dispatch-milestone-waits'), 0)`
	issueRankSQL      = `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`
	issueRanksTry     = `with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k, array(
		select taken from unnest($1::text[]) as taken where hashtext('issue-rank:' || taken)::bigint < tries.k
	) from tries where not granted`
	dependencyTreeExclusive  = `select pg_catalog.pg_advisory_xact_lock($1, pg_catalog.hashtext($2))`
	dependencyTreeShared     = `select pg_catalog.pg_advisory_xact_lock_shared($1, pg_catalog.hashtext($2))`
	specTermsSQL             = `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`
	lensKindSQL              = `select pg_advisory_xact_lock(hashtext('lens-kind:' || $1))`
	personMarksShared        = `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`
	personMarksExclusive     = `select pg_advisory_xact_lock($1, hashtext($2::text))`
	testHookSQL              = `select pg_try_advisory_lock($1, $2)`
	dashboardAssetsShared    = `select pg_advisory_xact_lock_shared(hashtext($1))`
	dashboardAssetsExclusive = `select pg_advisory_xact_lock(hashtext($1))`
	deployProgramSQL         = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	deployProgramShared      = `select pg_advisory_xact_lock_shared(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	deployProgramSetSQL      = `select pg_advisory_xact_lock(hashtextextended('deploy-program-set:' || $1, 0))`
	deployProgramSetShared   = `select pg_advisory_xact_lock_shared(hashtextextended('deploy-program-set:' || $1, 0))`
	deliverySessionGroupsSQL = `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`
	projectCopiesSQL         = `select pg_advisory_xact_lock($1, hashtext($2))`
	projectCopiesTry         = `select pg_try_advisory_xact_lock($1, hashtext($2))`
	documentWordsTry         = `select pg_try_advisory_xact_lock($1, hashtext($2))`
	projectArtifactsSQL      = `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`
	projectArtifactsTry      = `select pg_try_advisory_xact_lock(hashtext('project-artifacts:' || $1))`
	documentRoomTransaction  = `select pg_advisory_xact_lock(hashtext($1))`
	documentRoomSession      = `select pg_advisory_lock(hashtext($1))`
	documentRoomTry          = `select pg_try_advisory_lock(hashtext($1))`
	documentRoomTxTry        = `select pg_try_advisory_xact_lock(hashtext($1))`
	documentRoomUnlock       = `select pg_advisory_unlock(hashtext($1))`
	dutyLeaseSQL             = `select pg_try_advisory_lock($1, hashtext($2))`
	dutyTransactionLeaseSQL  = `select pg_try_advisory_xact_lock($1, hashtext($2))`
	dutyLeaseUnlock          = `select pg_advisory_unlock($1, hashtext($2))`
	searchCoverageCountsSQL  = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`
	filesBackfillSQL         = `select pg_try_advisory_lock($1)`
	filesBackfillUnlock      = `select pg_advisory_unlock($1)`
	priorityRankSQL          = `select pg_advisory_xact_lock(hashtext('priority-rank'))`
	processRegistrySQL       = `select pg_advisory_xact_lock($1)`
	buildAnnounceSQL         = `select pg_try_advisory_xact_lock($1)`
	buildAnnounceSession     = `select pg_try_advisory_lock($1)`
	buildAnnounceUnlock      = `select pg_advisory_unlock($1)`
	migrationSQL             = "select pg_try_advisory_lock($1)"
	migrationUnlock          = "select pg_advisory_unlock($1)"
	clickHouseKeySQL         = "select pg_try_advisory_lock($1)"
	clickHouseKeyUnlock      = "select pg_advisory_unlock($1)"
	deliveryChangeLogSQL     = `select pg_advisory_xact_lock(6900, 0)`
	legionObservationsSQL    = `select pg_advisory_xact_lock($1, 0)`
	searchItemsSQL           = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`
	searchIndexBuildSQL      = `select pg_try_advisory_lock($1)`
	searchIndexBuildUnlock   = `select pg_advisory_unlock($1)`
	indexRetirementSQL       = `select pg_try_advisory_lock($1)`
	indexRetirementUnlock    = `select pg_advisory_unlock($1)`
	migrationRunSQL          = `select pg_advisory_lock_shared($1::bigint)`
	migrationRunUnlock       = `select pg_advisory_unlock_shared($1::bigint)`
	owedIndexBuildSQL        = `select pg_try_advisory_lock($1)`
	owedIndexBuildUnlock     = `select pg_advisory_unlock($1)`
	textTreePartitionSQL     = `select pg_advisory_xact_lock($1)`
	textTreePartitionTry     = `select pg_try_advisory_lock($1)`
	textTreePartitionUnlock  = `select pg_advisory_unlock($1)`
	pullRequestLinkReadKey   = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)`
	pullRequestLinkReadSQL   = `select pg_advisory_xact_lock(` + pullRequestLinkReadKey + `) from (values ($2::bigint)) pr(number)`
	pullRequestLinkReadsSQL  = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + pullRequestLinkReadKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
	pullRequestLinkReadPairsSQL = `
	select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('pull-request-link-read:' || lower(pr.repo) || '#' || number::text, 0) as key
		from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`
	pullRequestHeadIdentityPrefix      = "pull-request-head-identity:"
	PullRequestHeadIdentityAdvisoryKey = `hashtextextended('` + pullRequestHeadIdentityPrefix + `' || $1::text, 0)`

	pullRequestHeadIdentitiesSQL = `
	select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('` + pullRequestHeadIdentityPrefix + `' || id_pair, 0) as key
		from unnest($1::text[]) as pull(id_pair)
		order by key offset 0) keys`
	ciLossesSQL = `
	select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('ci-loss:' || receipt, 0) as key
		from unnest($1::text[]) as r(receipt) order by key offset 0) keys`
	ciLossesTry = `
	select receipt from unnest($1::text[]) as r(receipt)
	where pg_try_advisory_xact_lock(hashtextextended('ci-loss:' || receipt, 0))`
	gitHubSendAllowancesSQL = `
		select pg_advisory_xact_lock(hashtext('github_send_allowances'), locks.h)
		from (select distinct hashtext(k) as h from unnest($1::text[]) as k order by h) as locks`
	mergeWindowPostBudgetSQL     = `select pg_advisory_xact_lock($1,hashtext($2))`
	GitHubGraphQLSlotKey         = `hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0)`
	gitHubGraphQLSlotSQL         = `select pg_advisory_lock(` + GitHubGraphQLSlotKey + `)`
	gitHubGraphQLSlotUnlock      = `select pg_advisory_unlock(` + GitHubGraphQLSlotKey + `)`
	goingAgentSQL                = `select pg_advisory_xact_lock(hashtextextended('going_agent:' || $1, 0))`
	goingRunsSQL                 = `select pg_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`
	goingRunsTry                 = `select pg_try_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`
	goingPlanWritesSQL           = `select pg_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`
	goingPlanWritesTry           = `select pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`
	externalLinkSQL              = `select pg_advisory_xact_lock(hashtextextended('external-link:' || $1, 0))`
	issueCreateExternalSQL       = `select pg_advisory_xact_lock(hashtextextended('issue-create-external:' || $1, 0))`
	recipientsCatchUpTry         = `select pg_try_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0)`
	pullRequestLinkReadSharedTry = `select pg_try_advisory_xact_lock_shared(` + pullRequestLinkReadKey + `)
		from (values ($2::bigint)) pr(number)`
	pullRequestLinkReadTry = `select pg_try_advisory_xact_lock(` + pullRequestLinkReadKey + `)
		from (values ($2::bigint)) pr(number)`
	provenSessionsSQL             = `select pg_advisory_xact_lock(hashtext('dispatch-proven-sessions'), hashtext($1))`
	provenSessionsShared          = `select pg_advisory_xact_lock_shared(hashtext('dispatch-proven-sessions'), hashtext($1))`
	provenSessionsTry             = `select pg_try_advisory_xact_lock(hashtext('dispatch-proven-sessions'), hashtext($1))`
	eventIDsRaiseTry              = `select pg_try_advisory_xact_lock(hashtext('dispatch-event-ids'))`
	priorityMembersSQL            = `select public.priority_members_lock()`
	meaningVectorIndexBuildSQL    = `select pg_try_advisory_lock($1)`
	meaningVectorIndexBuildUnlock = `select pg_advisory_unlock($1)`
	meaningGraphBuildsShared      = `select pg_catalog.pg_advisory_lock_shared($1::pg_catalog.int8)`
	meaningGraphBuildsUnlock      = `select pg_advisory_unlock_shared($1)`
	meaningVectorPartitionSQL     = `select pg_try_advisory_xact_lock($1)`
	gitHubSnippetCacheSQL         = `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`
	mergeBotStagingStartSQL       = `select pg_advisory_xact_lock(hashtextextended($1,0))`
	sessionMovesSQL               = `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`
	ciLaneControlsSQL             = `select pg_advisory_xact_lock(hashtext('ci_lane_controls'))`
	ciLossSQL                     = `select pg_advisory_xact_lock(hashtextextended('ci-loss:' || $1, 0))`
	mergeWindowBaseSQL            = `select pg_advisory_xact_lock(hashtextextended('merge_window_base:' || $1, 0))`
	readinessCheckSQL             = `select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-check:' || $1 || ':' || $2, 0))`
	pushWaitsSQL                  = `select pg_advisory_xact_lock(hashtextextended('dispatch:push-waits', 0))`
	hnswFreezeWorkTry             = `select pg_try_advisory_lock($1, 0)`
	hnswFreezeWorkExclusive       = `select pg_advisory_lock($1, 0)`
	hnswFreezeWorkUnlock          = `select pg_advisory_unlock($1, 0)`
	backlinkCountsExpansionTry    = `select pg_try_advisory_xact_lock(hashtext('backlink_counts'), 0)`
	backlinkCountsMarkedAskTry    = `pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(m.target_id))`
	backlinkCountsAskToFillTry    = `pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(a))`
	repositoryDefaultBranchKey    = `hashtextextended('dispatch.repository-default-branch:' || lower(repo), 0)`
	repositoryDefaultBranchSQL    = `select pg_advisory_xact_lock(` + repositoryDefaultBranchKey + `)
		from (values ($1::text)) named(repo)`
	repositoryDefaultBranchTry = `select pg_try_advisory_xact_lock(` + repositoryDefaultBranchKey + `)
		from (values ($1::text)) named(repo)`
	repositoryDefaultBranchSharedTry = `select pg_try_advisory_xact_lock_shared(` + repositoryDefaultBranchKey + `)
		from (values ($1::text)) named(repo)`
	repositoryHeadWritesShared = `
		select pg_advisory_xact_lock_shared(key)
		from (select distinct ` + repositoryDefaultBranchKey + ` as key from unnest($1::text[]) named(repo) order by key offset 0) locked`
	keyFillBatchTurnTry    = `select pg_try_advisory_xact_lock($1)`
	migrationSharedTry     = `select pg_try_advisory_xact_lock_shared($1)`
	sessionFirstUseSQL     = `select pg_advisory_xact_lock($1, hashtext($2::text))`
	sessionFirstUsesTry    = `pg_try_advisory_xact_lock(1397052243, hashtext(named.session))`
	searchUpkeepRecountTry = `select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount'))`
	fenceActivationShared  = `select pg_advisory_xact_lock_shared($1, $2)`
	fenceGateExclusive     = `select pg_advisory_xact_lock($1, hashtext($2::text))`
	fenceGateIfWrote       = `select pg_advisory_xact_lock_shared($1, hashtext($2::text))
		where txid_current_if_assigned() is not null and current_setting('transaction_isolation') = 'read committed'`
)

const (
	storetestTemplateBuildSQL    = `select pg_advisory_lock(hashtext($1), 0)`
	storetestTemplateBuildUnlock = `select pg_advisory_unlock(hashtext($1), 0)`
	storetestTemplateHoldShared  = `select pg_advisory_lock_shared(hashtext($1), hashtext($2))`
	storetestTemplateHoldTry     = `select pg_try_advisory_lock(hashtext($1), hashtext($2))`
	storetestTemplateHoldUnlock  = `select pg_advisory_unlock(hashtext($1), hashtext($2))`
	storetestRunTry              = `select pg_try_advisory_lock($1)`
	storetestRunUnlock           = `select pg_advisory_unlock($1)`
)

const (
	chance32 = "Distinct entity values can share a 32-bit hashtext key by chance."
	chance64 = "Distinct entity values can share a 64-bit hashtextextended key by chance."
	chance8  = "Distinct entity values share one of 256 keys, so two of them meet once in 256; a transaction takes its keys in ascending order, so a meeting is a wait and never a deadlock."
	chance10 = "Distinct values of one table share one of 1024 keys, so two of them meet once in 1024; each statement takes its keys in ascending order, and two writes that meet wait for each other as writes of one value do."
)
