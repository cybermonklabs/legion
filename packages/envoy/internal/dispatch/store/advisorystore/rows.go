// Package advisorystore names and takes Dispatch's PostgreSQL advisory locks.
package advisorystore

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
	Number    int64          // Literal
	Text      string         // HashLiteral, HashInput and ExtendedHashInput (literal or prefix)
	Transform InputTransform // optional transform before hashing an entity
}

type KeyForm uint8

const (
	Literal KeyForm = iota + 1
	HashLiteral
	HashInput
	ExtendedHashInput
	BackendPID
)

type InputTransform uint8

const (
	LowerBTrim             InputTransform = iota + 1 // PostgreSQL lower(btrim(input))
	LowerRepoAndPullNumber                           // PostgreSQL lower(repo) || '#' || number::text
	RepoAndProgram                                   // PostgreSQL repo || ':' || program
)

// Key has one bigint part, or two int4 parts when Second is nonzero.
type Key struct {
	First, Second KeyPart
}

func (k Key) hashesInput() bool {
	return k.First.Form == HashInput || k.First.Form == ExtendedHashInput || k.Second.Form == HashInput
}

func literal(n int64) KeyPart            { return KeyPart{Form: Literal, Number: n} }
func hashName(name string) KeyPart       { return KeyPart{Form: HashLiteral, Text: name} }
func hashInput(prefix string) KeyPart    { return KeyPart{Form: HashInput, Text: prefix} }
func extendedHash(prefix string) KeyPart { return KeyPart{Form: ExtendedHashInput, Text: prefix} }
func single(part KeyPart) Key            { return Key{First: part} }
func pair(first, second KeyPart) Key     { return Key{First: first, Second: second} }

// Statement is the text of a take for one supported mode and scope. Text can be a fragment.
type Statement struct {
	Mode  Mode
	Scope Scope
	sql   string
}

// SQL returns the canonical registry statement text without constructing a take.
func (s Statement) SQL() string { return s.sql }

// Row describes a distinct key family. Use the typed take constructors rather than forming
// parameters from Key. Rows with ReachedBy are SQL-only; they have no Go take or timer.
type Row struct {
	Name          string
	Key           Key
	Modes         Mode
	Scopes        Scope
	Extent        Extent
	Guards        string
	Why           string
	ChanceMeeting string
	ReachedBy     string
	KeyCapturedAt string // empty for keys captured at the registry's original base
	Statements    []Statement
	unlockSQL     string
}

const (
	OwnerLockNamespace             int32 = 0x4F574E52
	PersonMarksNamespace           int32 = 0x4D41524B
	TestHookNamespace              int32 = 0x484F4F4B
	ConditionalEditQueueNamespace  int32 = 0x51554555
	ProjectCopiesNamespace         int32 = 0x434F5059
	LeaseNamespace                 int32 = 0x4C4F4F50
	RepoRenameNamespace            int32 = 0x524E414D
	MergeWindowPostBudgetNamespace int32 = 0x4d575254
	DecisionStepKey                int64 = 0x4444454349534E53
	DecisionRestoreKey             int64 = 0x44524553544F5245
	FilesBackfillKey               int64 = 0x4c45_4749_4f4e_3532
	ProcessRegistryKey             int64 = 0x4450524F43524547
	BuildAnnounceKey               int64 = 0x44414E4E4F554E43
	ObservationsLockKey            int32 = 6901
	MigrationKey                   int64 = 8150001
	SessionOwnerName                     = "dispatch-session-owner"
	DashboardAssetsName                  = "dispatch-dashboard-assets"
)

const (
	// The last two arguments remain in the SQL signature for the previous release.
	ownerLockStatement         = `select locked_key from public.owner_lock('exclusive', $1, $2::text[], 0, 0) as owner_lock`
	ownersLockShared           = `select locked_key from public.owner_lock('shared', $1, $2::text[], 0, 0) as owner_lock`
	ownersTryLock              = `select locked_key from public.owner_lock('try', $1, $2::text[], 0, 0) as owner_lock`
	ownerWriteLock             = `select pg_advisory_xact_lock($1, hashtext($2::text)) as owner_lock`
	sessionOwnerSharedFragment = `select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))`
	sessionOwnersHead          = `select count(pg_advisory_xact_lock(hashtext('` + SessionOwnerName + `'), hashtext(lost.login)))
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
	projectIssueDependenciesSQL = `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`
	deploymentIssueDependenciesSQL = `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`
	issueRankSQL = `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`
	// min(p) keeps a representative project so the separate wait can use the single-project take.
	issueRanksSQL = `with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k, granted from tries order by k`
	specTermsSQL             = `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`
	lensKindSQL              = `select pg_advisory_xact_lock(hashtext('lens-kind:' || $1))`
	personMarksShared        = `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`
	personMarksExclusive     = `select pg_advisory_xact_lock($1, hashtext($2::text))`
	testHookSQL              = `select pg_try_advisory_lock($1, $2)`
	dashboardAssetsShared    = `select pg_advisory_xact_lock_shared(hashtext($1))`
	dashboardAssetsExclusive = `select pg_advisory_xact_lock(hashtext($1))`
	deployProgramSQL         = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	deliverySessionGroupsSQL = `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`
	conditionalEditQueueSQL  = `select pg_advisory_xact_lock($1, hashtext($2))`
	projectCopiesSQL         = `select pg_advisory_xact_lock($1, hashtext($2))`
	decisionStepExclusive    = `select pg_advisory_lock($1)`
	decisionStepTry          = `select pg_try_advisory_lock($1)`
	decisionStepUnlock       = `select pg_advisory_unlock($1)`
	decisionRestoreExclusive = `select pg_advisory_lock($1)`
	decisionRestoreTry       = `select pg_try_advisory_lock($1)`
	decisionRestoreUnlock    = `select pg_advisory_unlock($1)`
	projectArtifactsSQL      = `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`
	documentRoomTransaction  = `select pg_advisory_xact_lock(hashtext($1))`
	documentRoomSession      = `select pg_advisory_lock(hashtext($1))`
	documentRoomTry          = `select pg_try_advisory_lock(hashtext($1))`
	documentRoomUnlock       = `select pg_advisory_unlock(hashtext($1))`
	dutyLeaseSQL             = `select pg_try_advisory_lock($1, hashtext($2))`
	dutyLeaseUnlock          = `select pg_advisory_unlock($1, hashtext($2))`
	searchCoverageCountsSQL  = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`
	filesBackfillSQL         = `select pg_try_advisory_lock($1)`
	filesBackfillUnlock      = `select pg_advisory_unlock($1)`
	priorityRankSQL          = `select pg_advisory_xact_lock(hashtext('priority-rank'))`
	processRegistrySQL       = `select pg_advisory_xact_lock($1)`
	buildAnnounceSQL         = `select pg_try_advisory_xact_lock($1)`
	repoRenameSQL            = `select pg_advisory_xact_lock($1, 0)`
	migrationSQL             = "select pg_try_advisory_lock($1)"
	migrationUnlock          = "select pg_advisory_unlock($1)"
	deliveryChangeLogSQL     = `select pg_advisory_xact_lock(6900, 0)`
	deliveryChangesDrainSQL  = `select delivery_changes_drain($1)`
	logPullRequestChangeSQL  = `select delivery_change_log('pull_request', null::text, $1::text, $2::integer::text, $3::timestamptz, $3::timestamptz)`
	legionObservationsSQL    = `select pg_advisory_xact_lock($1, 0)`
	searchItemsSQL           = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`
	// pullRequestLinkReadKey is a pull request's link-read key, over the repository $1 and a
	// relation pr(number) that the statement around it binds.
	pullRequestLinkReadKey  = `hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)`
	pullRequestLinkReadSQL  = `select pg_advisory_xact_lock(` + pullRequestLinkReadKey + `) from (values ($2::bigint)) pr(number)`
	pullRequestLinkReadsSQL = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + pullRequestLinkReadKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`
	mergeWindowPostBudgetSQL = `select pg_advisory_xact_lock($1,hashtext($2))`
	// priorityMembersSQL calls the function that spells the lock's key, priority_members_lock
	// (migration 20261203101732), as every recompute and fill batch takes it, exclusive.
	priorityMembersSQL = `select public.priority_members_lock()`
	// priorityMembersSharedSQL calls priority_members_lock_shared (migration 20261206010100), which
	// takes the same key shared, as the triggers of 20261206010101 and events_session_title take it,
	// in a transaction that no immediate twin trigger marked to take it exclusive.
	priorityMembersSharedSQL = `select public.priority_members_lock_shared()`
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
		Statements: []Statement{{Exclusive, Transaction, ownerLockStatement}, {Shared, Transaction, ownersLockShared}, {Tried, Transaction, ownersTryLock}, {Exclusive, Transaction, ownerWriteLock}},
	}
}

var (
	OwnerIssue    = ownerRow("issue", "An issue's state, its event order and the reads that decide its writes.")
	OwnerArtifact = ownerRow("artifact", "An artifact's state, its event order and the reads that decide its writes.")
	OwnerProject  = ownerRow("project", "A project's state, its event order and the reads that decide its writes.")
	OwnerLockGate = Row{
		Name: "owner-lock-gate", Key: pair(literal(0x4F574E47), literal(0)),
		Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:    "The compatibility fleet decision of an in-flight last-release owner_lock body.",
		Why:       "The unchanged helper stays for one release so an old body paused across the migration can finish; the gate-free owner_lock and protocol-zero refusal functions take no gate.",
		ReachedBy: "Only in-flight last-release owner_lock bodies use the retained public.owner_lock_fleet, which tries this gate shared. This row has no current Go take or timer.",
	}
	SessionOwner = Row{
		Name: "session-owner", Key: pair(hashName(SessionOwnerName), hashInput("")),
		Modes: Exclusive | Shared, Scopes: Transaction, Extent: PerEntity,
		Guards: "A session's tie to a person against a change that removes that person's read access to a project.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, sessionOwnersExclusive}, {Shared, Transaction, sessionOwnerSharedFragment}},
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
		Name: "agent-artifacts", Key: single(hashInput("agent-artifacts:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "An agent session's artifact additions and the limit on its artifacts.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, agentArtifactsSQL}},
	}
	ProjectIssueDependencies = Row{
		Name: "project-issue-dependencies", Key: pair(hashName("dispatch-issue-dependencies"), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "Blocker and parent changes involving a project before a writer reads its dependency edges.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, projectIssueDependenciesSQL}},
	}
	DeploymentIssueDependencies = Row{
		Name: "deployment-issue-dependencies", Key: pair(hashName("dispatch-issue-dependencies-deployment"), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Cycle checks for blocker and parent changes that can traverse several projects.",
		Why:        "Dependency paths can cross projects not named by a write, and a read before locking cannot determine the projects the check must protect.",
		Statements: []Statement{{Exclusive, Transaction, deploymentIssueDependenciesSQL}},
	}
	IssueRank = Row{
		Name: "issue-rank", Key: single(hashInput("issue-rank:")), Modes: Exclusive | Tried, Scopes: Transaction, Extent: PerEntity,
		Guards: "Rank allocation and moves on one project's issue board, and the equal run of other projects that a move between equal neighbours rewrites.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, issueRankSQL}, {Tried, Transaction, issueRanksSQL}},
	}
	SpecTerms = Row{
		Name: "spec-terms", Key: single(hashInput("spec-terms:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "The term list of a spec root against concurrent updates.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, specTermsSQL}},
	}
	LensKind = Row{
		Name: "lens-kind", Key: single(hashInput("lens-kind:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The add of one kind to the lens catalogue (graphstore.AddLensKind): its read of whether the catalogue holds the kind's id and its write of the lens_kind node, its source's constraint and the constrained_by between them.",
		Why:           "The catalogue holds each id once, with one source; two adds of one id at once would each read it absent, so the second must read after the first commits and be refused for the id the first wrote.",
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
	DashboardAssets = Row{
		Name: "dashboard-assets", Key: single(hashName(DashboardAssetsName)), Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:     "Dashboard asset publication against pruning unlinked assets.",
		Why:        "Builds share assets; a prune must not delete an asset between any publish's existence check and its link.",
		Statements: []Statement{{Exclusive, Transaction, dashboardAssetsExclusive}, {Shared, Transaction, dashboardAssetsShared}},
	}
	DeployProgram = Row{
		Name: "deploy-program", Key: single(KeyPart{Form: ExtendedHashInput, Text: "deploy:", Transform: RepoAndProgram}),
		Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The deploy writes of one program of a repository and the generation assigned within that program.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "87ea56b8",
		Statements:    []Statement{{Exclusive, Transaction, deployProgramSQL}},
	}
	DeliverySessionGroups = Row{
		Name: "delivery-session-groups", Key: single(hashName("delivery-session-groups")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "The title rule for delivery sessions and the commit order of group updates.",
		Why:        "A group write reads other groups; two concurrent changes could together strand a titled session.",
		Statements: []Statement{{Exclusive, Transaction, deliverySessionGroupsSQL}},
	}
	ConditionalEditQueue = Row{
		Name: "conditional-edit-queue", Key: pair(literal(int64(ConditionalEditQueueNamespace)), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "Admission to a document's conditional edit queue.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, conditionalEditQueueSQL}},
	}
	ProjectCopies = Row{
		Name: "project-copies", Key: pair(literal(int64(ProjectCopiesNamespace)), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "Copies of asks and their source mappings in a project.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, projectCopiesSQL}},
	}
	DecisionStep = Row{
		Name: "decision-step", Key: single(literal(DecisionStepKey)), Modes: Exclusive | Tried, Scopes: Session, Extent: Deployment,
		Guards:     "Phases one and two of the decisions data migration.",
		Why:        "Only one process runs those phases at a time, and phase one must finish before any booting process serves.",
		Statements: []Statement{{Exclusive, Session, decisionStepExclusive}, {Tried, Session, decisionStepTry}}, unlockSQL: decisionStepUnlock,
	}
	DecisionRestore = Row{
		Name: "decision-restore", Key: single(literal(DecisionRestoreKey)), Modes: Exclusive | Tried, Scopes: Session, Extent: Deployment,
		Guards:        "Phase three of the decisions data migration: the restore of answered asks into their specs and the conversion of decisions documents.",
		Why:           "Only one process runs a pass of that phase at a time, on its tick or by hand, and the pass holds this key rather than decision-step, which a booting process waits for.",
		KeyCapturedAt: "e8ab7618",
		Statements:    []Statement{{Exclusive, Session, decisionRestoreExclusive}, {Tried, Session, decisionRestoreTry}}, unlockSQL: decisionRestoreUnlock,
	}
	ProjectArtifacts = Row{
		Name: "project-artifacts", Key: single(hashInput("project-artifacts:")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards: "The list and limits of documents within a project.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, projectArtifactsSQL}},
	}
	DocumentRoom = Row{
		Name: "document-room", Key: single(hashInput("")), Modes: Exclusive | Tried, Scopes: Transaction | Session, Extent: PerEntity,
		Guards: "Durable document room writes, checkpoint and settlement ordering.", ChanceMeeting: chance32,
		Statements: []Statement{{Exclusive, Transaction, documentRoomTransaction}, {Exclusive, Session, documentRoomSession}, {Tried, Session, documentRoomTry}}, unlockSQL: documentRoomUnlock,
	}
	DutyLease = Row{
		Name: "duty-lease", Key: pair(literal(int64(LeaseNamespace)), hashInput("")), Modes: Tried, Scopes: Session, Extent: PerEntity,
		Guards: "One pass of a named background duty, including work done outside transactions.",
		Why:    "Each lease name is one pass that one process runs at a time; other processes skip that pass rather than run it late.", ChanceMeeting: chance32,
		Statements: []Statement{{Tried, Session, dutyLeaseSQL}}, unlockSQL: dutyLeaseUnlock,
	}
	SearchCoverageCounts = Row{
		Name: "search-coverage-counts", Key: single(hashName("search-coverage-counts")), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Search coverage count folds, recounts and fills.",
		Why:        "A fold must not add to a base row a concurrent recount or fill replaces, including across two builds serving during a rollout.",
		Statements: []Statement{{Exclusive, Transaction, searchCoverageCountsSQL}},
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
		Guards:     "Admission of a process into the live registry and return of a lapsed heartbeat.",
		Why:        "Two boots, or a boot and a returning process, must take turns so the second observes the first's live row.",
		Statements: []Statement{{Exclusive, Transaction, processRegistrySQL}},
	}
	BuildAnnounce = Row{
		Name: "build-announce", Key: single(literal(BuildAnnounceKey)), Modes: Tried, Scopes: Transaction, Extent: Deployment,
		Guards:     "Insertion and publication of build announcements.",
		Why:        "Several processes can see the fleet agree on a build at once; only one inserts the announcement and only one publishes it.",
		Statements: []Statement{{Tried, Transaction, buildAnnounceSQL}},
	}
	RepoRename = Row{
		Name: "repo-rename", Key: pair(literal(int64(RepoRenameNamespace)), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "Application of a repository rename line at boot.",
		Why:        "Booting processes take turns applying each line, so the second finds nothing left to write.",
		Statements: []Statement{{Exclusive, Transaction, repoRenameSQL}},
	}
	Migration = Row{
		Name: "migration", Key: single(literal(MigrationKey)), Modes: Tried, Scopes: Session, Extent: Deployment,
		Guards:     "Application and recording of Dispatch schema migrations, including concurrent index builds.",
		Why:        "Booting runners must not apply the same migration twice, and a migration can span more than one transaction.",
		Statements: []Statement{{Tried, Session, migrationSQL}}, unlockSQL: migrationUnlock,
	}
	DeliveryChangeLog = Row{
		Name: "delivery-change-log", Key: pair(literal(6900), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:     "The order of delivery change sequence numbers as seen by a reader's watermark.",
		Why:        "Every delivery change shares one sequence, so its commit order must agree with sequence order across tables and processes.",
		Statements: []Statement{{Exclusive, Transaction, deliveryChangeLogSQL}},
	}
	LegionObservations = Row{
		Name: "legion-observations", Key: pair(literal(int64(ObservationsLockKey)), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "The commit order of observation IDs so that a reader paging by ID does not skip a row.",
		Why:           "All projects draw from one observation sequence and the reader pages across projects, so a higher ID must not commit ahead of a lower one.",
		KeyCapturedAt: "fbf8cf6f",
		Statements:    []Statement{{Exclusive, Transaction, legionObservationsSQL}},
	}
	SearchItems = Row{
		Name: "search-items", Key: pair(hashName("dispatch-search-items"), literal(0)), Modes: Exclusive, Scopes: Transaction, Extent: Deployment,
		Guards:        "Reads and writes of search_items by the queue worker and the fill.",
		Why:           "Any worker or fill batch can write an item the other reads; each batch must read after the previous one commits so an older read cannot overwrite a newer item.",
		KeyCapturedAt: "fbf8cf6f",
		Statements:    []Statement{{Exclusive, Transaction, searchItemsSQL}},
	}
	PullRequestLinkRead = Row{
		Name: "pull-request-link-read", Key: single(KeyPart{Form: ExtendedHashInput, Text: "pull-request-link-read:", Transform: LowerRepoAndPullNumber}),
		Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "A pull request's owed link read against the write of its head: the head write and the park of owed link reads each take it before they read the owed row, so one commits before the other reads it.",
		ChanceMeeting: chance64,
		KeyCapturedAt: "7481eb71",
		// The head write takes one pull request's key; the park takes those of several in key order.
		Statements: []Statement{{Exclusive, Transaction, pullRequestLinkReadSQL}, {Exclusive, Transaction, pullRequestLinkReadsSQL}},
	}
	MergeWindowPostBudget = Row{
		Name: "merge-window-post-budget", Key: pair(literal(int64(MergeWindowPostBudgetNamespace)), hashInput("")), Modes: Exclusive, Scopes: Transaction, Extent: PerEntity,
		Guards:        "The rolling budget of the merge window's check-run posts of one GitHub installation: a reservation counts the installation's recent attempts and records its own in one transaction.",
		ChanceMeeting: chance32,
		KeyCapturedAt: "7481eb71",
		Statements:    []Statement{{Exclusive, Transaction, mergeWindowPostBudgetSQL}},
	}
	PriorityMembers = Row{
		Name: "priority-members", Key: pair(hashName("dispatch-priority-members"), literal(0)), Modes: Exclusive | Shared, Scopes: Transaction, Extent: Deployment,
		Guards:        "Every write of priority_members and issue_resolved. Each recompute (priority_members_recompute, which the deferred triggers on issues and priority_tuples call at commit, and issue_resolved_recompute, which the deferred triggers on issues and issue_components call at commit) and each batch of the five boot fills (store.FillPriorityMembers, store.FillPriorityMembersFields, store.FillIssueResolved, store.FillIssueResolvedAncestors, and store.FillIssueResolvedValues, whose batch then takes a no-key-update row lock, with no skip locked, on each row of issue_resolved it writes) takes it exclusive before it reads a source row. The three deferred triggers on issues of migration 20261206010101 (issues_priority_members_fields, issues_priority_members_pair, issues_priority_members_delete), which update or delete one issue's rows, take it shared through priority_members_trigger_lock and priority_members_lock_shared, and so do the two writers of issue_resolved's copies of the list's order fields: issues_issue_resolved_values, run by the deferred triggers on issues of migration 20261210120001 (issues_issue_resolved_values_insert, issues_issue_resolved_values_update), and issue_last_event_issue_resolved, run by the deferred triggers on issue_last_event of migration 20261210120002 (issue_last_event_issue_resolved_insert, _update, _delete), each of which writes one issue's row of issue_resolved after it takes the key; events_session_title takes it the same way before it upserts the session's row of session_titles; priority_members_lock_shared takes it exclusive in a transaction an immediate twin trigger marked (dispatch.priority_members_exclusive, migration 20261206010000).",
		Why:           "A recompute reads its issue's chain or subtree (the parents and advances facts for priority_members; the parents, repositories, priorities and component rows for issue_resolved), which any issue's reparent or any such fact can change, so every recompute must read after every writer committed before it. The two projections share this one lock because their triggers fire on the same writes in an order that differs between transactions, and two locks taken in two orders would deadlock (migration 20261205103100). The three triggers of migration 20261206010101 take it shared because each writes only the rows of the one issue whose issues row the write that fired it holds, so appends that commit at once do not wait for each other on it, only for a recompute or a fill batch; the two copy writers take it shared for the same reason, and wait on at most one row of issue_resolved in a transaction between them, one first-write mark (dispatch.issue_resolved_copy_waited, issue_resolved_copy_lock of migration 20261210120000) letting the first row wait and refusing a later row another transaction holds with 40001 rather than wait for it, so a writer that holds a copied row never waits on a recompute that waits on it; store.FillIssueResolvedValues holds it exclusive, under which no other writer of issue_resolved holds a row, so its row locks wait on none. events_session_title takes it as the shared triggers do, so that no transaction holds a session's title row while it waits for the lock. A transaction whose later trigger takes it exclusive is marked by an immediate twin and takes it exclusive from its first take, so no shared hold is raised to exclusive, which two such transactions would deadlock on (cmd/dispatch/README.md, \"Database migrations\").",
		KeyCapturedAt: "dd5508d2",
		Statements:    []Statement{{Exclusive, Transaction, priorityMembersSQL}, {Shared, Transaction, priorityMembersSharedSQL}},
	}
)

// Rows lists the key families, including those taken only in SQL. Do not mutate these rows.
var Rows = []*Row{
	&OwnerIssue, &OwnerArtifact, &OwnerProject, &OwnerLockGate, &SessionOwner, &MachineLoginApprovals,
	&AccessGroupName, &SlackChannels, &GroupOwner, &AgentArtifacts, &ProjectIssueDependencies,
	&DeploymentIssueDependencies, &IssueRank, &SpecTerms, &LensKind, &PersonMarks, &TestHook, &DashboardAssets,
	&DeployProgram, &DeliverySessionGroups, &ConditionalEditQueue, &ProjectCopies, &DecisionStep,
	&DecisionRestore, &ProjectArtifacts, &DocumentRoom, &DutyLease, &SearchCoverageCounts, &FilesBackfill,
	&PriorityRank, &ProcessRegistry, &BuildAnnounce, &RepoRename, &Migration, &DeliveryChangeLog,
	&LegionObservations, &SearchItems, &PullRequestLinkRead, &MergeWindowPostBudget, &PriorityMembers,
}

// SQLFunctions names every live migration function that directly takes an advisory lock.
var SQLFunctions = map[string][]*Row{
	"delivery_change_log":          {&DeliveryChangeLog},
	"delivery_changes_drain":       {&DeliveryChangeLog},
	"owner_lock":                   {&OwnerIssue, &OwnerArtifact, &OwnerProject},
	"owner_lock_fleet":             {&OwnerLockGate},
	"priority_members_lock":        {&PriorityMembers},
	"priority_members_lock_shared": {&PriorityMembers},
}
