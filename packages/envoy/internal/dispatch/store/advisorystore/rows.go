// Package advisorystore names and takes Dispatch's PostgreSQL advisory locks.
package advisorystore

import (
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
)

// Mode is a bit (or set of bits) in a row's Modes. Tried describes a conditional take,
// not a PostgreSQL lock mode. The statement determines whether that try is shared or exclusive.
type Mode uint8

const (
	Exclusive Mode = 1 << iota
	Shared
	Tried
)

// Scope is a bit (or set of bits) in a row's Scopes.
type Scope uint8

const (
	Transaction Scope = 1 << iota
	Session
)

// Extent says which writers can meet at a key, independently of its lifetime in PostgreSQL.
type Extent uint8

const (
	Deployment Extent = iota + 1
	PerEntity
	PerProcess
)

// KeyPart is one component of a PostgreSQL advisory key. A pair of int4s and a bigint
// occupy different key spaces, even where their bits are equal.
type KeyPart struct {
	Form      KeyForm
	Number    int64
	Text      string
	Transform InputTransform
}

type KeyForm uint8

const (
	Literal KeyForm = iota + 1
	HashLiteral
	HashInput
	ExtendedHashInput
	BackendPID
	// ExtendedHashLiteral is the hashtextextended of a constant name, with seed 0.
	ExtendedHashLiteral
	// InputNumber is a bigint the caller supplies whole, as a storetest run's 64 random bits are.
	InputNumber
)

type InputTransform uint8

const LowerBTrim InputTransform = 1

// Key has one bigint part, or two int4 parts when Second is nonzero.
type Key struct {
	First, Second KeyPart
}

func (k Key) hashesInput() bool {
	return k.First.Form == HashInput || k.First.Form == ExtendedHashInput || k.Second.Form == HashInput
}

func literal(n int64) KeyPart              { return KeyPart{Form: Literal, Number: n} }
func hashName(name string) KeyPart         { return KeyPart{Form: HashLiteral, Text: name} }
func hashInput(prefix string) KeyPart      { return KeyPart{Form: HashInput, Text: prefix} }
func extendedHash(prefix string) KeyPart   { return KeyPart{Form: ExtendedHashInput, Text: prefix} }
func extendedHashName(name string) KeyPart { return KeyPart{Form: ExtendedHashLiteral, Text: name} }
func single(part KeyPart) Key              { return Key{First: part} }
func pair(first, second KeyPart) Key       { return Key{First: first, Second: second} }

// Statement is the text of a take for one supported mode and scope. Text can be a fragment.
type Statement struct {
	Mode  Mode
	Scope Scope
	sql   string
}

// Tries reports whether the row lists a try that takes its key for a transaction in mode, Exclusive
// or Shared. A write's opening in store's turn queue (Pool.BeginInTurn) tries each key that it
// takes, in the mode in which it takes it.
func (r *Row) Tries(mode Mode) bool {
	return slices.ContainsFunc(r.Statements, func(s Statement) bool {
		return s.Mode == Tried && s.Scope == Transaction && s.triesShared() == (mode == Shared)
	})
}

func (s Statement) triesShared() bool {
	return s.Mode == Tried && strings.Contains(s.sql, "_lock_shared(")
}

// SQLMode is a mode of a Go row's key that only a migration's SQL function takes: Function, which
// SQLFunctions lists under the row, takes the key in Mode, which has no Statement, no take and no
// timer. KeyCapturedAt is the commit at which that mode's key was captured, which can differ from
// the row's.
type SQLMode struct {
	Mode          Mode
	Function      string
	KeyCapturedAt string
}

// StatementCapture names the commit at which the key of a row's statements of one mode and scope
// was captured, where a statement of that mode and scope joined the row after its keys were
// captured (KeyCapturedAt). It names a try that takes its key shared by the mode Tried|Shared, apart
// from the row's try that takes its key exclusive.
type StatementCapture struct {
	Mode          Mode
	Scope         Scope
	KeyCapturedAt string
}

// Row describes a distinct key family: one advisory lock that Dispatch takes, and every key of
// it. Name is the lock's class in the lock order (Order) and its timers' label; Key is its key
// form; Modes are the modes it is taken in (exclusive, shared or tried); Scopes are the scopes it
// is held for (transaction or session); and Extent says which writers can meet at a key. Guards
// says what it guards, and Why, for a lock of the whole deployment, why one lock serves it. A row
// whose key hashes a value of each entity says in ChanceMeeting that two such keys can meet by
// chance (TestEveryRowStatesWhatItGuards holds each of these). KeyCapturedAt names the commit at
// which its keys were captured (testdata/keys_at_base.txt), and StatementCaptures the commit of
// each mode and scope whose statement joined the row later, or, for a row with no Statements, of
// each mode whose SQL took it later, in a transaction.
//
// Use the typed take constructors rather than forming parameters from Key. Statements holds the
// text of each take, unexported, so code outside the registry reads it only from a take
// (take.go). A lock that only the SQL of a migration's function or trigger takes, such as
// meaning-vectors-owner, is a row with no Statements that names in ReachedBy the statement which
// reaches it: it has no Go take and no timer. A row with a Go take lists in SQLModes each mode of
// Modes that only SQL takes: each mode of Modes is a statement's or an SQL mode's, never both.
type Row struct {
	Name              string
	Key               Key
	Modes             Mode
	Scopes            Scope
	Extent            Extent
	Guards            string
	Why               string
	ChanceMeeting     string
	ReachedBy         string
	KeyCapturedAt     string
	Statements        []Statement
	StatementCaptures []StatementCapture
	SQLModes          []SQLMode
	unlockSQL         string
	sharedUnlock      bool
}

const (
	// OwnerLockNamespace, "OWNR" in ASCII, is the first of the owner lock's two keys:
	// pg_advisory_xact_lock(OwnerLockNamespace, hashtext('<kind>:<key>')) (store.Owner.LockKey).
	OwnerLockNamespace     int32 = 0x4F574E52
	PersonMarksNamespace   int32 = 0x4D41524B
	TestHookNamespace      int32 = 0x484F4F4B
	ProjectCopiesNamespace int32 = 0x434F5059
	// LeaseNamespace, "LOOP" in ASCII, is the first key of a duty lease (DutyLease).
	// packages/dispatch/e2e/acceptance/graph-sizing.sh reads its value off this line by pattern
	// (check C10): keep the name, the type and the hexadecimal literal on one line, with no
	// comment after it.
	LeaseNamespace                 int32 = 0x4C4F4F50
	MergeWindowPostBudgetNamespace int32 = 0x4d575254
	HNSWFreezeWorkNamespace        int32 = 0x46525A45
	DependencyTreeLockNamespace    int32 = 0x54524545
	DecisionStepKey                int64 = 0x4444454349534E53
	DecisionRestoreKey             int64 = 0x44524553544F5245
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
	DeferredIndexKey               int64 = 0x494e424f58494458
	KeyFillBatchTurnKey            int64 = 8150071
	SessionFirstUseNamespace       int32 = 0x53455353
	FenceGateNamespace             int32 = 0x46454E43
	FenceActivationNamespace       int32 = 0x46454E41
	FenceActivationKey             int32 = 0
	SessionOwnerName                     = "dispatch-session-owner"
	SessionTieName                       = "dispatch-session-tie"
	DashboardAssetsName                  = "dispatch-dashboard-assets"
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
	issueRankSQL  = `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`
	issueRanksTry = `with recursive keys as (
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
	decisionStepExclusive    = `select pg_advisory_lock($1)`
	decisionStepTry          = `select pg_try_advisory_lock($1)`
	decisionStepUnlock       = `select pg_advisory_unlock($1)`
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
	deferredIndexSQL         = "select pg_try_advisory_lock($1)"
	deferredIndexUnlock      = "select pg_advisory_unlock($1)"
	deliveryChangeLogSQL     = `select pg_advisory_xact_lock(6900, 0)`
	deliveryChangeLogTry     = `pg_try_advisory_xact_lock(6900, 0)`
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
	ciLossesSQL = `
	select pg_advisory_xact_lock(key)
	from (select distinct hashtextextended('ci-loss:' || receipt, 0) as key
		from unnest($1::text[]) as r(receipt) order by key offset 0) keys`
	ciLossesTry = `
	select receipt from unnest($1::text[]) as r(receipt)
	where pg_try_advisory_xact_lock(hashtextextended('ci-loss:' || receipt, 0))`
	mergeWindowPostBudgetSQL     = `select pg_advisory_xact_lock($1,hashtext($2))`
	gitHubGraphQLSlotKey         = `hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0)`
	gitHubGraphQLSlotSQL         = `select pg_advisory_lock(` + gitHubGraphQLSlotKey + `)`
	gitHubGraphQLSlotUnlock      = `select pg_advisory_unlock(` + gitHubGraphQLSlotKey + `)`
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
	eventIDsRaiseTry              = `select pg_try_advisory_xact_lock(hashtext('dispatch-event-ids'))`
	priorityMembersSQL            = `select public.priority_members_lock()`
	meaningVectorIndexBuildSQL    = `select pg_try_advisory_lock($1)`
	meaningVectorIndexBuildUnlock = `select pg_advisory_unlock($1)`
	meaningGraphBuildsShared      = `select pg_catalog.pg_advisory_lock_shared($1::pg_catalog.int8)`
	meaningGraphBuildsUnlock      = `select pg_advisory_unlock_shared($1)`
	meaningVectorPartitionSQL     = `select pg_try_advisory_xact_lock($1)`
	meaningVectorsFillBatchSQL    = `select written, done, paused from public.meaning_vectors_fill_batch($1)`
	gitHubSnippetCacheSQL         = `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`
	mergeBotStagingStartSQL       = `select pg_advisory_xact_lock(hashtextextended($1,0))`
	ciMergedHeadSQL               = `select pg_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`
	sessionMovesSQL               = `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`
	ciLaneControlsSQL             = `select pg_advisory_xact_lock(hashtext('ci_lane_controls'))`
	ciLossSQL                     = `select pg_advisory_xact_lock(hashtextextended('ci-loss:' || $1, 0))`
	mergeWindowBaseSQL            = `select pg_advisory_xact_lock(hashtextextended('merge_window_base:' || $1, 0))`
	readinessPolicyExclusive      = `select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-policy:' || $1, 0))`
	readinessPolicyShared         = `select pg_advisory_xact_lock_shared(hashtextextended('merge-window-readiness-policy:' || $1, 0))`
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
		select pg_advisory_xact_lock_shared(` + repositoryDefaultBranchKey + `)
		from (select distinct lower(repo) as repo from unnest($1::text[]) named(repo) order by 1) locked`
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
)

func ownerRow(kind, guards string) Row {
	return Row{
		Name: "owner-lock/" + kind, Key: pair(literal(int64(OwnerLockNamespace)), hashInput(kind+":")),
		Modes: Exclusive | Shared | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: guards, ChanceMeeting: chance32,
		Statements:        []Statement{{Exclusive, Transaction, ownerLockStatement}, {Shared, Transaction, ownersLockShared}, {Tried, Transaction, ownersTryLock}, {Exclusive, Transaction, ownerWriteLock}, {Tried, Transaction, ownersTryShared}},
		StatementCaptures: []StatementCapture{{Tried | Shared, Transaction, "a2ce8e9a"}},
	}
}

var (
	OwnerIssue    = ownerRow("issue", "An issue's state, its event order and the reads that decide its writes.")
	OwnerArtifact = ownerRow("artifact", "An artifact's state, its event order and the reads that decide its writes.")
	OwnerProject  = ownerRow("project", "A project's state, its event order and the reads that decide its writes.")
	SessionOwner  = Row{
		Name: "session-owner", Key: pair(hashName(SessionOwnerName), hashInput("")),
		Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards: "A session's tie to a person against a change that removes that person's read access to a project.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, sessionOwnersExclusive}, {Shared, Transaction, sessionOwnerShared}},
	}
	SessionTie = Row{
		Name: "session-tie", Key: pair(hashName(SessionTieName), hashInput("")),
		Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One session's proofs against each other, across processes, so each reads the session's newest ties after the one before committed.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "eca6403d",
		Statements:    []Statement{{Exclusive, Transaction, sessionTieSQL}},
	}
	SessionFirstUse = Row{
		Name: "session-first-use", Key: pair(literal(int64(SessionFirstUseNamespace)), hashInput("")),
		Modes: Exclusive | Shared | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:            "A session's first use against every write that names the session before its row of agent_sessions exists: the use that makes the row holds it exclusive (store.RecordSessionUse), each such write holds it shared in SQL, and a batch of the key fill tries it for each session it fills.",
		ChanceMeeting:     chance32,
		KeyCapturedAt:     "a5f526c0",
		Statements:        []Statement{{Exclusive, Transaction, sessionFirstUseSQL}, {Tried, Transaction, sessionFirstUsesTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "ac6d4737"}},
		SQLModes:          []SQLMode{{Mode: Shared, Function: "events_row_security_stamp", KeyCapturedAt: "6a8d472f"}},
	}
	MachineLoginApprovals = Row{
		Name: "machine-login-approvals", Key: single(KeyPart{Form: ExtendedHashInput, Text: "machine_login_approvals:", Transform: LowerBTrim}),
		Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "A person's machine-login approvals in flight against revoking that person's grants.", ChanceMeeting: chance64,
		Statements: []Statement{{Exclusive, Transaction, machineLoginExclusive}, {Tried, Transaction, machineLoginTry}},
	}
	AccessGroupName = Row{
		Name: "access-group-name", Key: single(extendedHash("access_group:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "Writes to an access group and its membership by name.", ChanceMeeting: chance64,
		Statements: []Statement{{Exclusive, Transaction, accessGroupNameSQL}},
	}
	SlackChannels = Row{
		Name: "slack-channels", Key: pair(hashName("dispatch-slack-channel"), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "The exclusion of a Slack channel from two private projects' channel lists.",
		Why:        "A project reads other projects' lists before writing its own; two projects cannot check the same channel independently.",
		Statements: []Statement{{Exclusive, Transaction, slackChannelsSQL}},
	}
	GroupOwner = Row{
		Name: "group-owner", Key: pair(hashName("dispatch-group-owner"), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "The number of access groups held by one owner.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, groupOwnerSQL}},
	}
	AgentArtifacts = Row{
		Name: "agent-artifacts", Key: single(hashInput("agent-artifacts:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "An agent session's artifact additions and the limit on its artifacts.", ChanceMeeting: chance32,
		Statements:        []Statement{{Exclusive, Transaction, agentArtifactsSQL}, {Tried, Transaction, agentArtifactsTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "a2ce8e9a"}},
	}
	ProjectIssueDependencies = Row{
		Name: "project-issue-dependencies", Key: pair(hashName("dispatch-issue-dependencies"), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "Blocker and parent changes involving a project before an earlier build's writer reads its dependency edges. This build takes it nowhere: it locks issue trees (dependency-tree).", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, projectIssueDependenciesSQL}},
	}
	DeploymentIssueDependencies = Row{
		Name: "deployment-issue-dependencies", Key: pair(hashName("dispatch-issue-dependencies-deployment"), literal(0)), Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:            "The wait graph of issues (parents, blockers and the needs of plan tasks) between two builds, and against the five functions that keep out a process that does not read plan needs. Each write of the graph by this build holds it shared, beside the locks of the issue trees that it reads and changes (dependency-tree). An earlier build's write holds it exclusive, and so do qualified_need_reader_floor, qualified_need_track_legacy_instance, begin_qualified_need_activation, finish_qualified_need_activation and cancel_qualified_need_activation.",
		Why:               "An earlier build's write follows paths through projects it does not name, and a read before locking cannot determine which; the five functions decide for every plan and every process of the deployment.",
		Statements:        []Statement{{Exclusive, Transaction, deploymentIssueDependenciesSQL}, {Shared, Transaction, deploymentIssueDependenciesShared}},
		StatementCaptures: []StatementCapture{{Shared, Transaction, "4a975a39f108"}},
	}
	DependencyTree = Row{
		Name: "dependency-tree", Key: pair(literal(int64(DependencyTreeLockNamespace)), hashInput("")),
		Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One issue tree, named by its root: the parents, blockers, plan needs, own priorities, open or closed state, advances, repository and components of its issues. A write that changes one of them holds it exclusive. A write that only reads them, to check for a cycle, a parent's depth or an open child or to decide an inherited priority, holds it shared.",
		Why:           "Locks on the trees a write reads or changes keep the graph checks valid without serializing writes on unrelated trees.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "4a975a39f108",
		Statements:    []Statement{{Exclusive, Transaction, dependencyTreeExclusive}, {Shared, Transaction, dependencyTreeShared}},
	}
	IssueCreateExternal = Row{
		Name: "issue-create-external", Key: single(extendedHash("issue-create-external:")),
		Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "Creation or replay of an issue imported from one external GitHub reference, before the external-link reservation and dependency or owner locks.",
		ChanceMeeting: chance64, KeyCapturedAt: "e54d6530",
		Statements: []Statement{{Exclusive, Transaction, issueCreateExternalSQL}},
	}
	RecipientsCatchUp = Row{
		Name: "recipients-catch-up", Key: pair(hashName("dispatch-recipients-catch-up"), literal(0)),
		Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "One batch's read and advance of the recipients catch-up cursor and its recipient writes.",
		Why:           "Every process catches up the same published events and advances one cursor, so only one batch may read and move that cursor at a time.",
		KeyCapturedAt: "e54d6530",
		Statements:    []Statement{{Tried, Transaction, recipientsCatchUpTry}},
	}
	// A create and an ordinary move take one project's IssueRank key, waiting; a move between equal
	// neighbours, after its owner locks, tries the keys of the moved issue's project and of each
	// project of the run it renumbers (boardrank.TryRankKeys), a try added after the row's keys
	// were captured.
	IssueRank = Row{
		Name: "issue-rank", Key: single(hashInput("issue-rank:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "A project's place in the one board order across every project: the rank a create or a move gives an issue of the project, and the ranks a move between equal neighbours gives the run it renumbers.", ChanceMeeting: chance32,
		Statements:        []Statement{{Exclusive, Transaction, issueRankSQL}, {Tried, Transaction, issueRanksTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "9f63309e"}},
	}
	SpecTerms = Row{
		Name: "spec-terms", Key: single(hashInput("spec-terms:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "The term list of a spec root against concurrent updates.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, specTermsSQL}},
	}
	LensKind = Row{
		Name: "lens-kind", Key: single(hashInput("lens-kind:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The lens catalogue's read of whether it holds a kind's id against a second add of that id.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "5e25760c",
		Statements:    []Statement{{Exclusive, Transaction, lensKindSQL}},
	}
	PersonMarks = Row{
		Name: "person-marks", Key: pair(literal(int64(PersonMarksNamespace)), hashInput("")), Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards: "A person's Inbox read and dismissal marks against changes that read or clear them.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, personMarksExclusive}, {Shared, Transaction, personMarksShared}},
	}
	TestHook = Row{
		Name: "test-hook", Key: pair(literal(int64(TestHookNamespace)), KeyPart{Form: BackendPID}), Modes: Tried, Scopes: Session, Extent: PerProcess,
		Guards:     "A backend's entry in test-hook fanout: a holder is already listening. The hold ends only at connection close.",
		Statements: []Statement{{Tried, Session, testHookSQL}},
	}
	StoretestTemplateBuild = Row{
		Name: "storetest-template-build", Key: pair(hashInput(""), literal(0)), Modes: Exclusive, Scopes: Session, Extent: PerEntity,
		Guards:        "The build of a storetest server template of one scheme: one test process at a time looks for the template again, creates its build, migrates it and renames it (storetest's serverTemplate), in the server's postgres database.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "e957641d",
		Statements:    []Statement{{Exclusive, Session, storetestTemplateBuildSQL}}, unlockSQL: storetestTemplateBuildUnlock,
	}
	StoretestTemplateHold = Row{
		Name: "storetest-template-hold", Key: pair(hashInput(""), hashInput("")), Modes: Shared | Tried, Scopes: Session, Extent: PerEntity,
		Guards:        "A storetest server template against its sweep: each test process that may clone the template holds its key shared until its template connection closes, and a sweep drops a template only where it takes the key at once, in the server's postgres database.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "e957641d",
		Statements:    []Statement{{Shared, Session, storetestTemplateHoldShared}, {Tried, Session, storetestTemplateHoldTry}}, unlockSQL: storetestTemplateHoldUnlock,
	}
	StoretestRun = Row{
		Name: "storetest-run", Key: single(KeyPart{Form: InputNumber}), Modes: Tried, Scopes: Session, Extent: PerEntity,
		Guards:        "The databases of one storetest binary's run against the sweep of another binary: the binary holds its run's key on its owner connection for as long as it runs, and draws another run where a session holds the key it drew, and a sweep drops a run's databases only where it takes the key at once, holding it through the run's drops, in the server's postgres database.",
		KeyCapturedAt: "26dd3ca8",
		Statements:    []Statement{{Tried, Session, storetestRunTry}}, unlockSQL: storetestRunUnlock,
	}
	DashboardAssets = Row{
		Name: "dashboard-assets", Key: single(hashName(DashboardAssetsName)), Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:     "Dashboard asset publication against pruning unlinked assets.",
		Why:        "Builds share assets; a prune must not delete an asset between any publish's existence check and its link.",
		Statements: []Statement{{Exclusive, Transaction, dashboardAssetsExclusive}, {Shared, Transaction, dashboardAssetsShared}},
	}
	DeployProgramSet = Row{
		Name: "deploy-program-set", Key: single(extendedHash("deploy-program-set:")), Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:        "A repository's set of deploy programs: each deploy write holds it shared before its program's lock (deploy-program), and a close whose check of the live deploy names no program holds it exclusive while it compares the repository's current deploys, so no deploy of any of the repository's programs lands between that read and the close.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "993265ea",
		Statements:    []Statement{{Exclusive, Transaction, deployProgramSetSQL}, {Shared, Transaction, deployProgramSetShared}},
	}
	DeployProgram = Row{
		Name: "deploy-program", Key: single(extendedHash("deploy:")), Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:            "Deploy writes of one program of a repository and the generation each records; two programs of one repository record their deploys side by side. A close whose checks of the live deploy name programs holds each named program's key shared while it compares their current deploys.",
		ChanceMeeting:     chance64,
		KeyCapturedAt:     "87ea56b8",
		Statements:        []Statement{{Exclusive, Transaction, deployProgramSQL}, {Shared, Transaction, deployProgramShared}},
		StatementCaptures: []StatementCapture{{Shared, Transaction, "993265ea"}},
	}
	DeliverySessionGroups = Row{
		Name: "delivery-session-groups", Key: single(hashName("delivery-session-groups")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "The title rule for delivery sessions and the commit order of group updates.",
		Why:        "A group write reads other groups; two concurrent changes could together strand a titled session.",
		Statements: []Statement{{Exclusive, Transaction, deliverySessionGroupsSQL}},
	}
	ProjectCopies = Row{
		Name: "project-copies", Key: pair(literal(int64(ProjectCopiesNamespace)), hashInput("")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "Copies of asks and their source mappings in a project.", ChanceMeeting: chance32,
		Statements:        []Statement{{Exclusive, Transaction, projectCopiesSQL}, {Tried, Transaction, projectCopiesTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "e2000570"}},
	}
	DecisionStep = Row{
		Name: "decision-step", Key: single(literal(DecisionStepKey)), Modes: Exclusive | Tried, Scopes: Session, Extent: Deployment,
		Guards:     "Phases one and two of the decisions data migration.",
		Why:        "Only one process runs those phases at a time, and phase one must finish before any booting process serves.",
		Statements: []Statement{{Exclusive, Session, decisionStepExclusive}, {Tried, Session, decisionStepTry}}, unlockSQL: decisionStepUnlock,
	}
	DecisionRestore = Row{
		Name: "decision-restore", Key: single(literal(DecisionRestoreKey)), Modes: Exclusive | Tried, Scopes: Session, Extent: Deployment,
		Guards:        "Phase three of the decisions data migration: the restore of answered asks to their specs and the conversion of decisions documents (docs.DecisionStep.RestoreAndConvert).",
		Why:           "Only one process runs phase three at a time. It holds this key and never decision-step, which it releases first, so a booting process that waits for decision-step while phase one owes a row never waits behind phase three.",
		KeyCapturedAt: "e8ab7618",
		Statements:    []Statement{{Exclusive, Session, decisionStepExclusive}, {Tried, Session, decisionStepTry}}, unlockSQL: decisionStepUnlock,
	}
	ProjectArtifacts = Row{
		Name: "project-artifacts", Key: single(hashInput("project-artifacts:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "The list and limits of documents within a project.", ChanceMeeting: chance32,
		Statements:        []Statement{{Exclusive, Transaction, projectArtifactsSQL}, {Tried, Transaction, projectArtifactsTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "a2ce8e9a"}},
	}
	DocumentRoom = Row{
		Name: "document-room", Key: single(hashInput("")), Modes: Exclusive | Tried, Scopes: Transaction | Session, Extent: PerEntity,
		Guards: "Durable document room writes, checkpoint and settlement ordering.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, documentRoomTransaction}, {Exclusive, Session, documentRoomSession}, {Tried, Session, documentRoomTry}, {Tried, Transaction, documentRoomTxTry}}, unlockSQL: documentRoomUnlock,
		StatementCaptures: []StatementCapture{{Tried, Transaction, "300595b2"}},
	}
	DutyLease = Row{
		Name: "duty-lease", Key: pair(literal(int64(LeaseNamespace)), hashInput("")), Modes: Tried, Scopes: Session | Transaction, Extent: PerEntity,
		Guards: "One pass of a named background duty, including work done outside transactions, or one transaction of a duty whose every unit is one transaction (duty.TryTransactionLease).",
		Why:    "Each lease name is one pass that one process runs at a time; other processes skip that pass rather than run it late.", ChanceMeeting: chance32,
		Statements: []Statement{{Tried, Session, dutyLeaseSQL}, {Tried, Transaction, dutyTransactionLeaseSQL}}, unlockSQL: dutyLeaseUnlock,
		StatementCaptures: []StatementCapture{{Tried, Transaction, "f620396c"}},
	}
	SearchCoverageCounts = Row{
		Name: "search-coverage-counts", Key: single(hashName("search-coverage-counts")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Search coverage count folds, recounts and fills.",
		Why:        "A fold must not add to a base row a concurrent recount or fill replaces, including across two builds serving during a rollout.",
		Statements: []Statement{{Exclusive, Transaction, searchCoverageCountsSQL}},
	}
	SearchCoverageIssue = Row{
		Name: "search-coverage-issue", Key: pair(hashName("search-coverage-issue"), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One issue's row of search_coverage_issues: each refresh of the issue reads it and then makes, updates or deletes that row, so two refreshes of one issue take turns.",
		ChanceMeeting: chance32,
		ReachedBy:     "search_coverage_issue_refresh takes it for its issue before it reads the issue's row. The after triggers of a write of issues (search_coverage_issues_refresh), artifacts (search_coverage_artifacts_refresh), artifact_versions (search_coverage_artifact_versions_refresh) or embeddings (search_coverage_count_embeddings), and of a truncate of them (search_coverage_truncated), call it, and so does the counts loop's refresh of issues (embedqueue's refreshIssues), for each issue in key order.",
		KeyCapturedAt: "a5f526c0",
	}
	SearchUpkeepRecount = Row{
		Name: "search-upkeep-recount", Key: single(hashName("search-upkeep-recount")), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "The search upkeep's recount: the counts loop tries it in the recount's guard transaction before it locks the recount's inputs, and adds the counts it measured only while it holds it (embedqueue's recountUpkeep).",
		Why:           "Every process recounts the same upkeep of the whole deployment, so one recount adds its differences at a time, and a process refused the key leaves the recount to the one that holds it.",
		KeyCapturedAt: "969fb0aa",
		Statements:    []Statement{{Tried, Transaction, searchUpkeepRecountTry}},
	}
	FilesBackfill = Row{
		Name: "files-backfill", Key: single(literal(FilesBackfillKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:     "A backfill-files or restore pass over file versions.",
		Why:        "Two passes would move or restore the same rows; the guard spans the whole pass and is released if the process dies.",
		Statements: []Statement{{Tried, Session, filesBackfillSQL}}, unlockSQL: filesBackfillUnlock,
	}
	PriorityRank = Row{
		Name: "priority-rank", Key: single(hashName("priority-rank")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Rank allocation in the priority order.",
		Why:        "A priority belongs to no project; every move reads neighbours in the same order.",
		Statements: []Statement{{Exclusive, Transaction, priorityRankSQL}},
	}
	ProcessRegistry = Row{
		Name: "process-registry", Key: single(literal(ProcessRegistryKey)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Admission of a process into the live registry and return of a lapsed heartbeat, against the read that must see them: the dashboard prune's read of the live builds (dashboard.Prune).",
		Why:        "Two boots, or a boot and a returning process, must take turns so the second observes the first's live row.",
		Statements: []Statement{{Exclusive, Transaction, processRegistrySQL}},
	}
	LegionFenceActivation = Row{
		Name: "legion-fence-activation", Key: pair(literal(int64(FenceActivationNamespace)), literal(int64(FenceActivationKey))),
		Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:        "The registration of a process of a build that does not check the Legion fence against a raise of a fence: a raise holds it shared while it reads the registry for such a process (legion.RaiseFence), and the trigger on server_processes takes it exclusive for the registration of such a process (legion_fence_activation).",
		Why:           "A raise of any project's fence must see each such process of the deployment, and each such registration must see each fence, so neither passes on what the other has not committed.",
		KeyCapturedAt: "316a5f91",
		Statements:    []Statement{{Shared, Transaction, fenceActivationShared}},
		SQLModes:      []SQLMode{{Mode: Exclusive, Function: "legion_fence_activation", KeyCapturedAt: "316a5f91"}},
	}
	LegionFenceGate = Row{
		Name: "legion-fence-gate", Key: pair(literal(int64(FenceGateNamespace)), hashInput("")),
		Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One project's Legion fence: a raise to a higher epoch holds it exclusive while it reads and writes the fence (legion.RaiseFence), so it waits for each daemon write that passed its check under an older epoch. Each daemon write's transaction that wrote at read committed holds it shared from its step before its commit (legion.TransactionStep), whose take takes it only in such a transaction, and in any other answers no row and records no take.",
		ChanceMeeting: chance32 + " Two projects whose keys share a gate share their raises' waits and their writers' holds.",
		KeyCapturedAt: "316a5f91",
		Statements:    []Statement{{Exclusive, Transaction, fenceGateExclusive}, {Shared, Transaction, fenceGateIfWrote}},
	}
	BuildAnnounce = Row{
		Name: "build-announce", Key: single(literal(BuildAnnounceKey)), Modes: Tried, Scopes: Transaction | Session, Extent: Deployment,
		Guards:     "Insertion and publication of build announcements.",
		Why:        "Several processes can see the fleet agree on a build at once; only one inserts the announcement and only one publishes it.",
		Statements: []Statement{{Tried, Transaction, buildAnnounceSQL}, {Tried, Session, buildAnnounceSession}}, unlockSQL: buildAnnounceUnlock,
		StatementCaptures: []StatementCapture{{Tried, Session, "1baa9b820e920b4a1055433da5def41c98ac07cb"}},
	}
	// The store's runner sends Migration's try in exec mode: pgx sends the key as text with no type,
	// and Postgres reads it as the bigint of the one form of pg_try_advisory_lock that takes one
	// argument.
	Migration = Row{
		Name: "migration", Key: single(literal(MigrationKey)), Modes: Tried, Scopes: Session | Transaction, Extent: Deployment,
		Guards:     "Application and recording of Dispatch schema migrations, including concurrent index builds; a batch of the key fill tries it shared beside its turn (store's takeBatchTurn), so it fills nothing while a migration holds it.",
		Why:        "Booting runners must not apply the same migration twice, and a migration can span more than one transaction.",
		Statements: []Statement{{Tried, Session, migrationSQL}, {Tried, Transaction, migrationSharedTry}}, unlockSQL: migrationUnlock,
		StatementCaptures: []StatementCapture{{Tried | Shared, Transaction, "ac6d4737"}},
	}
	KeyFillBatchTurn = Row{
		Name: "key-fill-batch-turn", Key: single(literal(KeyFillBatchTurnKey)), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "One batch of the key fill or of the session tuples fill: the batch granted the key reads the rest that the batch before it left and leaves its own rest at its end (store's takeBatchTurn).",
		Why:           "Every process fills the same tables at one pace that all of them keep, so one batch runs at a time, and a process refused the key waits its turn rather than run a batch beside another.",
		KeyCapturedAt: "ac6d4737",
		Statements:    []Statement{{Tried, Transaction, keyFillBatchTurnTry}},
	}
	WorkflowTaskAttemptKeysFill = Row{
		Name: "workflow-task-attempt-keys-fill", Key: single(literal(WorkflowTaskAttemptKeysFillKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The release pass that copies workflow task attempt keys and advances the durable cursor.",
		Why:           "Concurrent release passes wait without a transaction so the active runner can commit each batch and release source row locks.",
		KeyCapturedAt: "75581d57f00",
		Statements:    []Statement{{Tried, Session, migrationSQL}}, unlockSQL: migrationUnlock,
	}
	ClickHouseMigration = Row{
		Name: "clickhouse-migration", Key: single(literal(ClickHouseMigrationKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "Application and recording of Dispatch's ClickHouse migrations.",
		Why:           "Two replicas that boot at once must not apply ClickHouse's migrations together, and a key apart from Migration's keeps a ClickHouse that is slow or down from holding the Postgres migrations behind it.",
		KeyCapturedAt: "055ea888",
		Statements:    []Statement{{Tried, Session, clickHouseKeySQL}}, unlockSQL: clickHouseKeyUnlock,
	}
	MigrationRun = Row{
		Name: "migration-run", Key: single(literal(MigrationRunKey)), Modes: Shared, Scopes: Session, Extent: Deployment,
		Guards:        "Every migration run, through its retry pauses, on a dedicated session with a renewed idle timeout.",
		Why:           "A BM25 build reads the key before each statement so it starts no next build between a waiting migration's attempts; shared mode lets concurrent runs both hold it.",
		KeyCapturedAt: "5318b926",
		Statements:    []Statement{{Shared, Session, migrationRunSQL}}, unlockSQL: migrationRunUnlock, sharedUnlock: true,
	}
	DeferredIndexBuild = Row{
		Name: "deferred-index-build", Key: single(literal(DeferredIndexKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The six index migrations that a process of the release before the owed index build defers and builds, in its migrate run or in a step-off process's background startup job: each concurrent build and the record of its version. No process of this release takes the key; a search index build reads it before its first drop or build of each index and defers while a session holds it (store's deferredIndexKey and deferredIndexBuildKey).",
		Why:           "Such a build can queue for its table's lock with no bound, holding a snapshot that a search index build's last wait would wait for, so a search index build starts nothing while a session holds this key. In that earlier release, this separate key serialized optional index builds while allowing another server to prepare the version table and start.",
		KeyCapturedAt: "eebcf0e7",
		Statements:    []Statement{{Tried, Session, deferredIndexSQL}}, unlockSQL: deferredIndexUnlock,
	}
	// The change log's SQL functions take DeliveryChangeLog's key (SQLFunctions), and so does Go: for
	// a move of the waiting changes, which waits for the key (delivery.DrainPending) or tries it
	// (delivery.ChangeMover), and in a testhooks build ahead of a session-group write (delivery's
	// queueLockChanges). The registry times the session-group write's take alone.
	DeliveryChangeLog = Row{
		Name: "delivery-change-log", Key: pair(literal(6900), literal(0)), Modes: Exclusive | Tried, Scopes: Transaction, Extent: Deployment,
		Guards:            "The order of delivery change sequence numbers as seen by a reader's watermark.",
		Why:               "Every delivery change shares one sequence, so its commit order must agree with sequence order across tables and processes.",
		Statements:        []Statement{{Exclusive, Transaction, deliveryChangeLogSQL}, {Tried, Transaction, deliveryChangeLogTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "6a84389c867c"}},
	}
	LegionObservations = Row{
		Name: "legion-observations", Key: pair(literal(int64(ObservationsLockKey)), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "The commit order of observation IDs so that a reader that pages by ID does not skip a row.",
		Why:           "All projects draw from one observation sequence, and the worker of the Legion facts in a server of an earlier release pages it across projects, so a higher ID must not commit ahead of a lower one. No server of this build pages it. The lock can go only once no process of such a release can serve beside this build and no rollback can start one.",
		KeyCapturedAt: "fbf8cf6f",
		Statements:    []Statement{{Exclusive, Transaction, legionObservationsSQL}},
	}
	SearchItems = Row{
		Name: "search-items", Key: pair(hashName("dispatch-search-items"), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "Reads and writes of search_items by the queue worker, the fill and the BM25 counts fill.",
		Why:           "Any worker or fill batch can write an item the other reads; each batch must read after the previous one commits so an older read cannot overwrite a newer item.",
		KeyCapturedAt: "fbf8cf6f",
		Statements:    []Statement{{Exclusive, Transaction, searchItemsSQL}},
	}
	SearchIndexBuild = Row{
		Name: "search-index-build", Key: single(literal(SearchIndexLockKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The build of the search_items indexes, including the drop of an INVALID leftover before rebuilding it.",
		Why:           "Every process builds the same collection of indexes; a second build must neither race a build nor drop the INVALID index it is still building, even after its caller stops.",
		KeyCapturedAt: "6881c83a",
		Statements:    []Statement{{Tried, Session, searchIndexBuildSQL}}, unlockSQL: searchIndexBuildUnlock,
	}
	IndexRetirement = Row{
		Name: "index-retirement", Key: single(literal(IndexRetirementKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The drops of the indexes a release retires, and of the leftovers of their concurrent rebuilds.",
		Why:           "Every process retires the same indexes; two processes of a roll must never drop one index at once, so a process that finds the key held drops nothing.",
		KeyCapturedAt: "c610ad92",
		Statements:    []Statement{{Tried, Session, indexRetirementSQL}}, unlockSQL: indexRetirementUnlock,
	}
	OwedIndexBuild = Row{
		Name: "owed-index-build", Key: single(literal(OwedIndexLockKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The background job's builds of the owed indexes, including the drop of an INVALID leftover before a build (store.BuildOwedIndexes). A search index build and a meaning graph build read the key before they build and defer while a session holds it (store's deferToIndexBuildKeys).",
		Why:           "Every worker process runs the job; a second one must neither race a build nor drop the INVALID index it is still building, even after its caller stops. A migration run cancels a background index session that holds this key or the key of another background index task (the search index build, the meaning vector index build, the meaning graph builds and the index retirement) and holds or waits for a lock on a table the run needs (pgmigrate.Locking.GiveWayKeys).",
		KeyCapturedAt: "bcd5cc64",
		Statements:    []Statement{{Tried, Session, owedIndexBuildSQL}}, unlockSQL: owedIndexBuildUnlock,
	}
	RepositoryDefaultBranch = Row{
		Name: "repository-default-branch", Key: single(extendedHash("dispatch.repository-default-branch:")), Modes: Exclusive | Shared | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:            "A repository's recorded default branch against the finalization of its pull requests: a head write, and the walk of stored merged pull requests over the repositories it writes, hold the key shared before their pull requests' link-read locks while they finalize by the default branch they read, and a write of the default branch, from the repository's read or the merge window's, holds it exclusive while it records the branch and corrects the finalized pull requests the change reaches, so each finalization reads the branch wholly before or after that write. The key spells the repository in lower case, so every spelling of one repository meets at it.",
		ChanceMeeting:     chance64,
		KeyCapturedAt:     "993265ea",
		Statements:        []Statement{{Exclusive, Transaction, repositoryDefaultBranchSQL}, {Shared, Transaction, repositoryHeadWritesShared}, {Tried, Transaction, repositoryDefaultBranchTry}, {Tried, Transaction, repositoryDefaultBranchSharedTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "a2ce8e9a"}, {Tried | Shared, Transaction, "a2ce8e9a"}},
	}
	PullRequestLinkRead = Row{
		Name: "pull-request-link-read", Key: single(extendedHash("pull-request-link-read:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:            "A pull request's owed link read and its attribution against the write of its head: the head write, the park of owed link reads and the walk of stored merged pull requests (delivery.AttributePullRequests) each take it before they read the pull request's rows, so one commits before the other reads them.",
		ChanceMeeting:     chance64,
		KeyCapturedAt:     "7481eb71",
		Statements:        []Statement{{Exclusive, Transaction, pullRequestLinkReadSQL}, {Exclusive, Transaction, pullRequestLinkReadsSQL}, {Exclusive, Transaction, pullRequestLinkReadPairsSQL}, {Tried, Transaction, pullRequestLinkReadSharedTry}, {Tried, Transaction, pullRequestLinkReadTry}},
		StatementCaptures: []StatementCapture{{Tried | Shared, Transaction, "e54d6530"}, {Tried, Transaction, "a2ce8e9a"}},
	}
	MergeWindowPostBudget = Row{
		Name: "merge-window-post-budget", Key: pair(literal(int64(MergeWindowPostBudgetNamespace)), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The rolling budget of the merge window's check-run posts of one GitHub installation: a reservation counts the installation's recent attempts and records its own in one transaction.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "7481eb71",
		Statements:    []Statement{{Exclusive, Transaction, mergeWindowPostBudgetSQL}},
	}
	GitHubGraphQLSlot = Row{
		Name: "github-graphql-slot", Key: single(extendedHash("dispatch/github/graphql:")), Modes: Exclusive, Scopes: Session, Extent: PerEntity,
		Guards:        "One GitHub installation's GraphQL lane across processes: a query of the targeted or the bulk lane (store.Pool.TakeGraphQLSlot) holds its installation's key on a session of that lane's pool from before it sends until it has recorded GitHub's answer, so each installation runs one query of a lane at a time.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "f4e9cc8c",
		Statements:    []Statement{{Exclusive, Session, gitHubGraphQLSlotSQL}}, unlockSQL: gitHubGraphQLSlotUnlock,
	}
	GoingAgent = Row{
		Name: "going-agent", Key: single(extendedHash("going_agent:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "A command-bar run worker instance's working runs: its claim (goingrun.Claim) and each renewal of its lease (goingrun.Renew) read and change them under it.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "676475de",
		Statements:    []Statement{{Exclusive, Transaction, goingAgentSQL}},
	}
	GoingRuns = Row{
		Name: "going-runs", Key: single(extendedHash("going_runs:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One person's command-bar runs: a create counts the person's queued runs before it admits one (goingrun.Create), and a renewal takes it after its instance's lock (goingrun.Renew); a claim and the conversation sweep only try it, before they lock run rows (goingrun.Claim, sweepGoingConversation).",
		ChanceMeeting: chance64,
		KeyCapturedAt: "676475de",
		Statements:    []Statement{{Exclusive, Transaction, goingRunsSQL}, {Tried, Transaction, goingRunsTry}},
	}
	GoingPlanWrites = Row{
		Name: "going-plan-writes", Key: single(extendedHash("going_plan_writes:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:            "One command-bar run's approved row execution and saved outcomes against duplicate calls, and each reversal's receipt against another reversal of that run.",
		ChanceMeeting:     chance64,
		KeyCapturedAt:     "cae6f56f",
		Statements:        []Statement{{Exclusive, Transaction, goingPlanWritesSQL}, {Tried, Transaction, goingPlanWritesTry}},
		StatementCaptures: []StatementCapture{{Tried, Transaction, "a2ce8e9a"}},
	}
	ExternalLink = Row{
		Name: "external-link", Key: single(extendedHash("external-link:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One GitHub issue's link to a Dispatch issue: an import's create and a PATCH that writes external links each take it for every GitHub issue they name before they read which issue already links it, so two writes never both link one GitHub issue.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "3d5945b4",
		Statements:    []Statement{{Exclusive, Transaction, externalLinkSQL}},
	}
	ProvenSessions = Row{
		Name: "proven-sessions", Key: pair(hashName("dispatch-proven-sessions"), hashInput("")), Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One project's proven-sessions setting: a write of the setting holds it exclusive, and an issue's status or parent write holds it shared before it reads the setting, so no write decides by a setting that another write is changing.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "2f20b6e8",
		Statements:    []Statement{{Exclusive, Transaction, provenSessionsSQL}, {Shared, Transaction, provenSessionsShared}},
	}
	EventIDsRaise = Row{
		Name: "event-ids-raise", Key: single(hashName("dispatch-event-ids")), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "The raise of the event id sequence to the database's clock, which a process makes before it writes events.",
		Why:           "Two raises at once could write an older clock over a newer one, so a raise tries the key until no other raise holds it; event writers never take it.",
		KeyCapturedAt: "288e6a65",
		Statements:    []Statement{{Tried, Transaction, eventIDsRaiseTry}},
	}
	// LockPriorityMembers takes PriorityMembers exclusive, through priority_members_lock, and only
	// the SQL function priority_members_lock_shared (migration 20261206010100) takes it shared, so
	// the row names that mode and its function apart (SQLModes), and the registry times only
	// LockPriorityMembers' take.
	PriorityMembers = Row{
		Name: "priority-members", Key: pair(hashName("dispatch-priority-members"), literal(0)), Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:        "Every write of priority_members and issue_resolved: each recompute (priority_members_recompute, which the deferred triggers on issues and priority_tuples call at commit, and issue_resolved_recompute, which the deferred triggers on issues and issue_components call at commit) takes it exclusive before it reads a source row. The deferred triggers on issues of migrations 20261206010101 and 20261206095643 that update the stored values of one issue's existing rows in place or delete a deleted issue's rows, and insert none (issues_priority_members_fields, issues_priority_members_pair, issues_priority_members_delete and issues_priority_members_rank, through priority_members_trigger_lock), and events_session_title, before it upserts the session's row of session_titles, take it shared through priority_members_lock_shared (migration 20261206010100) unless the transaction set dispatch.priority_members_exclusive.",
		Why:           "A recompute reads its issue's chain or subtree (the parents and advances facts for priority_members; the parents, repositories, priorities and component rows for issue_resolved), which any issue's reparent or any such fact can change, so every recompute must read after every writer committed before it. The two projections share this one lock because their triggers fire on the same writes in an order that differs between transactions, and two locks taken in two orders would deadlock (migration 20261205103100).",
		KeyCapturedAt: "3dbd603c",
		Statements:    []Statement{{Exclusive, Transaction, priorityMembersSQL}},
		SQLModes:      []SQLMode{{Mode: Shared, Function: "priority_members_lock_shared", KeyCapturedAt: "dd5508d2"}},
	}
	MeaningVectorIndexBuild = Row{
		Name: "meaning-vector-index-build", Key: single(literal(MeaningVectorsIndexLockKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The build of each project partition's HNSW index on meaning_vectors, including the drop of an INVALID leftover before rebuilding it.",
		Why:           "Every process builds the same partitions' indexes; a second build must neither race a build nor drop the INVALID index it is still building, even after its caller stops.",
		KeyCapturedAt: "297b4489",
		Statements:    []Statement{{Tried, Session, meaningVectorIndexBuildSQL}}, unlockSQL: meaningVectorIndexBuildUnlock,
	}
	MeaningGraphBuilds = Row{
		Name: "meaning-graph-builds", Key: single(literal(MeaningGraphBuildsKey)), Modes: Shared, Scopes: Session, Extent: Deployment,
		Guards:        "Each meaning graph build's connection, which holds the key shared from before its statement is sent until the connection closes, also past the end of the process that sent it.",
		Why:           "A graph pass, a search or owed index build and an index retirement start nothing while some session holds the key, since a concurrent index build and a partial graph build each wait for the other before they turn valid; the graph builds hold it shared, so none of them waits for another.",
		KeyCapturedAt: "3925a28f",
		Statements:    []Statement{{Shared, Session, meaningGraphBuildsShared}}, unlockSQL: meaningGraphBuildsUnlock, sharedUnlock: true,
	}
	MeaningVectorPartition = Row{
		Name: "meaning-vector-partition", Key: single(literal(MeaningVectorsPartitionKey)), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "Each step that moves a project's vectors between its partition of meaning_vectors and the default partition: the detach, each batch, the attach under the default partition's ACCESS EXCLUSIVE lock, and the comparison with the sources after it.",
		Why:           "Every process ensures every project's partition, and each step reads whether the partition stands and is attached before it moves a vector, so one step runs at a time and the others skip rather than queue behind it.",
		KeyCapturedAt: "297b4489",
		Statements:    []Statement{{Tried, Transaction, meaningVectorPartitionSQL}},
	}
	// An ensure of a display tree version's partition takes TextTreePartition's key for its
	// transaction, waiting under the ensure's own lock_timeout; a repair of a detach-pending partition
	// tries it for its session, one repair at a time, and the ensure that repair runs on its
	// connection takes it again at once.
	TextTreePartition = Row{
		Name: "text-tree-partition", Key: single(literal(TextTreePartitionLockKey)), Modes: Exclusive | Tried, Scopes: Transaction | Session, Extent: Deployment,
		Guards:        "The partitions of text_trees: an ensure's read of them and its create and attach of a version's partition, and a repair's FINALIZE of a detach-pending partition and its attach again.",
		Why:           "Every process ensures and repairs the same partitions of the one text_trees: two sessions making one version's partition at once both create the table and one fails on pg_type's unique key, and the processes repairing one pending partition must run its FINALIZE once.",
		KeyCapturedAt: "2823edb399",
		Statements:    []Statement{{Exclusive, Transaction, textTreePartitionSQL}, {Tried, Session, textTreePartitionTry}}, unlockSQL: textTreePartitionUnlock,
	}
	// No take of this registry takes MeaningVectorsOwner's key: the functions that take it run in the
	// triggers of embeddings, in the fill's batch, meaning_vectors_fill_batch, which
	// FillMeaningVectorsBatch calls, in the marking of repeats, meaning_vectors_set_repeats, and in the
	// delete of a hidden owner's copies, meaning_vectors_delete_copies, and a move of a project's
	// vectors, the owner repair, the repeat pass and the stale sweep each try it in a statement of
	// their own.
	MeaningVectorsOwner = Row{
		Name: "meaning-vectors-owner", Key: single(extendedHash("meaning_vectors:")), Modes: Exclusive | Shared | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:            "The copies in meaning_vectors of one owner's embeddings, an issue or the document, comment, message or ask whose windows they are: each writer of embeddings takes it shared before it syncs the owner's copies, and the fill, a batch out of a partition, the comparison after the way back and a batch of the owner repair try it exclusive while they copy, move or compare the owner's vectors, as the marking of repeats does while it marks the owner's copies; the delete of a hidden owner's copies waits for it exclusive.",
		ChanceMeeting:     chance64,
		ReachedBy:         "A write of embeddings fires meaning_vectors_sync, which takes it shared for the row's owner, and its delete and clear statement triggers (meaning_vectors_embedding_delete_stmt, meaning_vectors_embedding_clear_stmt), which take it shared once for each owner; meaning_vectors_fill_batch, which the fill calls (FillMeaningVectorsBatch), tries it for each owner of its batch, as store's batches out of a partition and its comparison after the way back do for theirs, its owner repair and repeat pass for their owner, its stale sweep for each owner of a batch and meaning_vectors_set_repeats for each owner whose marks it changes; meaning_vectors_delete_copies, which meaning_vectors_owner_hidden calls at the commit of a write that hides an issue, document, comment, message or ask, takes it exclusive for each owner whose copies it deletes, in key order.",
		KeyCapturedAt:     "297b4489",
		StatementCaptures: []StatementCapture{{Exclusive, Transaction, "3925a28f"}},
	}
	CommandBarItem = Row{
		Name: "command-bar-item", Key: single(extendedHash("interaction:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One short answer or queued run of the command bar, its row and its facts in the graph alike: each transaction that changes either compares the two under this lock, and keeps it until it ends.",
		ChanceMeeting: chance64,
		ReachedBy:     "The deferred constraint triggers item_guard_insert and item_guard_update of going_requests and going_runs, and interaction_guard_insert, interaction_guard_update and interaction_guard_delete of graph_nodes and graph_tuples, call going_request_guard and going_run_guard, which take it through going_copies_lock before they read.",
		KeyCapturedAt: "77b6bcfc3ada",
	}
	GitHubSnippetCache = Row{
		Name: "github-snippet-cache", Key: pair(hashName("dispatch-github-snippet-cache"), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "The publication of fetched files into github_snippet_files and the prune of that cache to its byte bounds.",
		Why:           "The prune ranks every cached file of every repository against one byte bound, so two publications must not each prune by a ranking the other changes.",
		KeyCapturedAt: "d1a34bbd",
		Statements:    []Statement{{Exclusive, Transaction, gitHubSnippetCacheSQL}},
	}
	MergeBotStagingStart = Row{
		Name: "merge-bot-staging-start", Key: single(extendedHash("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The start of one repository's merge bot staging: its read of the repository's in-flight staging and holds, and its insert of the new staging.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "5284aea0",
		Statements:    []Statement{{Exclusive, Transaction, mergeBotStagingStartSQL}},
	}
	CIMergedHead = Row{
		Name: "ci-merged-head", Key: single(hashInput("ci-merged-head:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The CI runs ci_merged_head_runs keeps of one repository's merged head: a write reads the head's kept runs and folds the listener's record into them, so two writers of one head, the merge and a settlement or either and a backfill, fold one after the other.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "a3763285",
		Statements:    []Statement{{Exclusive, Transaction, ciMergedHeadSQL}},
	}
	SessionMoves = Row{
		Name: "session-moves", Key: single(extendedHash("session-moves:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The moves of one session id: a reservation's clear of the session's expired reservation and its insert, a consumption's read and mark of its reservation, and an assignment's read of the session's current move and its insert.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "884c8e3b",
		Statements:    []Statement{{Exclusive, Transaction, sessionMovesSQL}},
	}
	CILaneControls = Row{
		Name: "ci-lane-controls", Key: single(hashName("ci_lane_controls")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "The CI lane's controls: an applied control's read of the latest control and its insert of the next generation.",
		Why:           "The deployment has one CI lane, and each control's generation is the latest plus one, so two controls applied at once would read the same latest generation and both write the next.",
		KeyCapturedAt: "27881922",
		Statements:    []Statement{{Exclusive, Transaction, ciLaneControlsSQL}},
	}
	CILoss = Row{
		Name: "ci-loss", Key: single(extendedHash("ci-loss:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The receipt debts of one object of a stream epoch: the repair step's claim of an expired receipt once no earlier claim of the object covers it, its store or release of a claim, and the intake's copy of a claim onto a newer receipt.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "27881922",
		Statements:    []Statement{{Exclusive, Transaction, ciLossSQL}, {Exclusive, Transaction, ciLossesSQL}, {Tried, Transaction, ciLossesTry}},
	}
	MergeWindowBase = Row{
		Name: "merge-window-base", Key: single(extendedHash("merge_window_base:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One repository's merge-window base: a push's mark of a base branch move, the repair's mark of a base move it found lost and the replacement of a pull request's aged file list, each with the repository's base it reads.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "d53d2670",
		Statements:    []Statement{{Exclusive, Transaction, mergeWindowBaseSQL}},
	}
	MergeWindowReadinessPolicy = Row{
		Name: "merge-window-readiness-policy", Key: single(extendedHash("merge-window-readiness-policy:")), Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards:        "One repository's GitHub readiness policy: a policy write's fence holds it exclusive, and a readiness write (a status's recent check run and a subject's store) holds it shared, so each readiness write reads the policy whole.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "5a587ea0",
		Statements:    []Statement{{Exclusive, Transaction, readinessPolicyExclusive}, {Shared, Transaction, readinessPolicyShared}},
	}
	MergeWindowReadinessCheck = Row{
		Name: "merge-window-readiness-check", Key: single(extendedHash("merge-window-readiness-check:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The recorded GitHub readiness check runs of one commit of a repository: a status's write of a recent check run, and a subject's read of the check runs of its head and merge commit, which takes the two commits' keys in order.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "5a587ea0",
		Statements:    []Statement{{Exclusive, Transaction, readinessCheckSQL}},
	}
	PushWaits = Row{
		Name: "push-waits", Key: single(extendedHashName("dispatch:push-waits")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "The push waits of every enrolled person: the sender's comparison of the asks that wait on them with push_waits and its queue of their deliveries (push's reconcile), and an enrollment's seed of a newly enrolled person's waits (pushstore.Put).",
		Why:           "The comparison reads every enrolled person and deletes each push wait its read did not find, so an enrollment that seeded a person's baseline between that read and that delete would lose the baseline; one key orders each enrollment wholly before or after each comparison.",
		KeyCapturedAt: "5deaf867",
		Statements:    []Statement{{Exclusive, Transaction, pushWaitsSQL}},
	}
	// The freeze pass tries HNSWFreezeWork; only freezetest's fixture holds it, waiting, to hold
	// every pass off until both of its processes have booted.
	HNSWFreezeWork = Row{
		Name: "hnsw-freeze-work", Key: pair(literal(int64(HNSWFreezeWorkNamespace)), literal(0)), Modes: Exclusive | Tried, Scopes: Session, Extent: Deployment,
		Guards:        "The VACUUMs of one HNSW freeze pass: the backend that runs them holds it, outside a transaction, for the whole pass.",
		Why:           "A pass reads and freezes every HNSW heap of the database. A process that dies can leave its VACUUM backend working after its duty lease's backend has gone, and the key, held by the VACUUM backend itself, keeps the next pass off until that work ends.",
		KeyCapturedAt: "23442222",
		Statements:    []Statement{{Tried, Session, hnswFreezeWorkTry}, {Exclusive, Session, hnswFreezeWorkExclusive}}, unlockSQL: hnswFreezeWorkUnlock,
	}
	// The kept counts' worker (refs.KeptCounts) tries
	// BacklinkCountsExpansion before it turns pending rows into marks, and BacklinkCountsAsk for each
	// ask it counts, in the where of the select that picks the asks.
	BacklinkCountsExpansion = Row{
		Name: "backlink-counts-expansion", Key: pair(hashName("backlink_counts"), literal(0)), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:        "The kept backlink counts' expansion: a unit of the worker turns the oldest pending rows (backlink_pending) into marks of the asks they reach, and deletes them.",
		Why:           "Each process's expansion reads the same oldest pending rows: two at once would mark the same asks from the same rows, and the later delete of those rows would fail on the earlier one's (" + pgerrcode.SerializationFailure + "), so a worker that finds the key held leaves the expansion to another unit. An ask whose id hashes to 0 gives this key too (backlink-counts-ask).",
		KeyCapturedAt: "848e8ab9",
		Statements:    []Statement{{Tried, Transaction, backlinkCountsExpansionTry}},
	}
	BacklinkCountsAsk = Row{
		Name: "backlink-counts-ask", Key: pair(hashName("backlink_counts"), hashInput("")), Modes: Tried, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The kept backlink count of one ask: a unit of the worker that counts marked asks again, or fills asks with no count, counts only the asks whose keys it was granted, so no two units count one ask at once, where the later commit would fail its whole unit on the ask's row (" + pgerrcode.SerializationFailure + ").",
		ChanceMeeting: chance32 + " An ask whose id hashes to 0 gives backlink-counts-expansion's key. Every take of either row is a try, so such a meeting only leaves an ask's count, or the expansion, to a later unit.",
		KeyCapturedAt: "848e8ab9",
		Statements:    []Statement{{Tried, Transaction, backlinkCountsMarkedAskTry}, {Tried, Transaction, backlinkCountsAskToFillTry}},
	}
)

// Rows lists the key families, including those taken only in SQL. Do not mutate these rows.
var Rows = []*Row{
	&OwnerIssue, &OwnerArtifact, &OwnerProject, &SessionOwner, &SessionTie, &MachineLoginApprovals,
	&AccessGroupName, &SlackChannels, &GroupOwner, &AgentArtifacts, &ProjectIssueDependencies, &LensKind,
	&DeploymentIssueDependencies, &DependencyTree, &IssueRank, &SpecTerms, &PersonMarks, &TestHook, &StoretestTemplateBuild,
	&StoretestTemplateHold, &StoretestRun, &DashboardAssets, &DeployProgramSet, &DeployProgram, &DeliverySessionGroups,
	&ProjectCopies, &DecisionStep, &DecisionRestore,
	&ProjectArtifacts, &DocumentRoom, &DutyLease, &SearchCoverageCounts, &SearchCoverageIssue, &FilesBackfill, &PriorityRank,
	&ProcessRegistry, &BuildAnnounce, &Migration, &DeliveryChangeLog,
	&WorkflowTaskAttemptKeysFill,
	&LegionObservations, &SearchItems, &SearchIndexBuild, &RepositoryDefaultBranch, &PullRequestLinkRead, &MergeWindowPostBudget, &PriorityMembers,
	&MeaningVectorIndexBuild, &MeaningGraphBuilds, &MeaningVectorPartition, &TextTreePartition, &MeaningVectorsOwner, &CommandBarItem, &GitHubSnippetCache, &MergeBotStagingStart,
	&CIMergedHead, &SessionMoves, &CILaneControls, &CILoss, &MergeWindowBase, &MergeWindowReadinessPolicy, &MergeWindowReadinessCheck, &PushWaits, &HNSWFreezeWork, &ClickHouseMigration, &IndexRetirement, &OwedIndexBuild, &BacklinkCountsExpansion, &BacklinkCountsAsk,
	&GitHubGraphQLSlot, &DeferredIndexBuild, &MigrationRun, &GoingAgent, &GoingRuns, &GoingPlanWrites, &ExternalLink, &ProvenSessions, &EventIDsRaise,
	&IssueCreateExternal, &RecipientsCatchUp,
	&KeyFillBatchTurn, &SessionFirstUse, &SearchUpkeepRecount, &LegionFenceActivation, &LegionFenceGate,
}

// SQLFunctions names every live migration function that directly takes an advisory lock.
var SQLFunctions = map[string][]*Row{
	"agent_sessions_first_use":                 {&SessionFirstUse},
	"begin_qualified_need_activation":          {&DeploymentIssueDependencies},
	"cancel_qualified_need_activation":         {&DeploymentIssueDependencies},
	"delivery_change_log":                      {&DeliveryChangeLog},
	"delivery_changes_drain":                   {&DeliveryChangeLog},
	"dispatch_lock_going_inputs":               {&SessionFirstUse},
	"events_row_security_stamp":                {&SessionFirstUse},
	"finish_qualified_need_activation":         {&DeploymentIssueDependencies},
	"going_copies_lock":                        {&CommandBarItem},
	"going_request_sources_row_security_stamp": {&SessionFirstUse},
	"legion_fence_activation":                  {&LegionFenceActivation},
	"meaning_vectors_delete_copies":            {&MeaningVectorsOwner},
	"meaning_vectors_embedding_clear_stmt":     {&MeaningVectorsOwner},
	"meaning_vectors_embedding_delete_stmt":    {&MeaningVectorsOwner},
	"meaning_vectors_fill_batch":               {&MeaningVectorsOwner},
	"meaning_vectors_set_repeats":              {&MeaningVectorsOwner},
	"meaning_vectors_sync":                     {&MeaningVectorsOwner},
	"owner_lock":                               {&OwnerIssue, &OwnerArtifact, &OwnerProject},
	"priority_members_lock":                    {&PriorityMembers},
	"priority_members_lock_shared":             {&PriorityMembers},
	"qualified_need_reader_floor":              {&DeploymentIssueDependencies},
	"qualified_need_track_legacy_instance":     {&DeploymentIssueDependencies},
	"search_coverage_issue_refresh":            {&SearchCoverageIssue},
	"session_owners_row_security_stamp":        {&SessionFirstUse},
	"write_suggestions_row_security_stamp":     {&SessionFirstUse},
}
