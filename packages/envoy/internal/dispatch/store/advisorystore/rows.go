// Package advisorystore names and takes Dispatch's PostgreSQL advisory locks.
package advisorystore

import (
	"slices"
	"strings"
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
// Modes that only SQL takes: each mode of Modes is a statement's or an SQL mode's, never both. A
// row's Tried statement is its try, shared where its SQL takes the key shared (a shared try, as the
// owner rows list for store's turn queue), and a statement over its keys (TryKeys) tries them in
// each mode in which the row lists a try. A row says in a field of its own that its own statement
// takes several keys in the order of their text rather than their numbers, which a wait over its
// keys (WaitKeys) would not keep; so does a row of which a wait over its keys takes at most one key
// exclusive, as its transactions take at most one of its keys exclusive; a row of which a wait
// takes one key at most, and one of which a wait over two or more keys takes them all shared, as
// the transactions that take its keys could meet any other wait over two of them in 40P01, which
// the row's Guards explain.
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
	takesKeysByText   bool
	oneExclusiveKey   bool
	waitsForOneKey    bool
	severalOnlyShared bool
}

// Rows lists the key families, including those taken only in SQL. Do not mutate these rows.
var Rows = []*Row{
	&OwnerIssue, &OwnerArtifact, &OwnerProject, &SessionOwner, &SessionTie, &MachineLoginApprovals,
	&AccessGroupName, &SlackChannels, &GroupOwner, &AgentArtifacts, &ProjectIssueDependencies, &LensKind,
	&DeploymentIssueDependencies, &DependencyTree, &IssueRank, &SpecTerms, &PersonMarks, &TestHook, &StoretestTemplateBuild,
	&StoretestTemplateHold, &StoretestRun, &DashboardAssets, &DeployProgramSet, &DeployProgram, &DeliverySessionGroups,
	&ProjectCopies,
	&ProjectArtifacts, &DocumentRoom, &DutyLease, &SearchCoverageCounts, &SearchCoverageIssue, &FilesBackfill, &PriorityRank,
	&ProcessRegistry, &BuildAnnounce, &Migration, &DeliveryChangeLog,
	&WorkflowTaskAttemptKeysFill,
	&LegionObservations, &SearchItems, &SearchIndexBuild, &RepositoryDefaultBranch, &PullRequestLinkRead, &MergeWindowPostBudget, &PriorityMembers,
	&MeaningVectorIndexBuild, &MeaningGraphBuilds, &MeaningVectorPartition, &TextTreePartition, &MeaningVectorsOwner, &CommandBarItem, &GitHubSnippetCache, &MergeBotStagingStart,
	&SessionMoves, &CILaneControls, &CILoss, &GitHubSendAllowances, &MergeWindowBase, &MergeWindowReadinessPolicy, &MergeWindowReadinessCheck, &PushWaits, &HNSWFreezeWork, &ClickHouseMigration, &IndexRetirement, &OwedIndexBuild, &BacklinkCountsExpansion, &BacklinkCountsAsk,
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
