// Package advisorystore names and takes Dispatch's PostgreSQL advisory locks.
package advisorystore

import "strings"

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
	// HashInputSlot is the last 8 bits of the hashtext of an input: one of 256 keys.
	HashInputSlot
	// HashNamedInputSlot is the hashtext of a table's name with its last 10 bits replaced by those of
	// the hashtext of an input: one of 1024 keys for each table.
	HashNamedInputSlot
)

type InputTransform uint8

const LowerBTrim InputTransform = 1

// Key has one bigint part, or two int4 parts when Second is nonzero.
type Key struct {
	First, Second KeyPart
}

func literal(n int64) KeyPart              { return KeyPart{Form: Literal, Number: n} }
func hashName(name string) KeyPart         { return KeyPart{Form: HashLiteral, Text: name} }
func hashInput(prefix string) KeyPart      { return KeyPart{Form: HashInput, Text: prefix} }
func hashInputSlot() KeyPart               { return KeyPart{Form: HashInputSlot} }
func hashNamedInputSlot() KeyPart          { return KeyPart{Form: HashNamedInputSlot} }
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
// row's Tried statement is its try: exclusive, or shared where its SQL takes the key shared.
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
	&LegionObservations, &SearchItems, &SearchIndexBuild, &RepositoryDefaultBranch, &PullRequestLinkRead, &PullRequestHeadIdentity, &MergeWindowPostBudget, &PriorityMembers,
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	&PersonNodesSession, &PersonNodesPerson, &SourceValue,
=======
	&PersonNodesSession, &PersonNodesPerson, &SourceValue, &AgentThreadRoot,
>>>>>>> 7d74987e09d8
	&MeaningVectorIndexBuild, &MeaningGraphBuilds, &MeaningVectorPartition, &TextTreePartition, &MeaningVectorsOwner, &CommandBarItem, &GitHubSnippetCache, &MergeBotStagingStart,
	&SessionMoves, &CILaneControls, &CILoss, &GitHubSendAllowances, &MergeWindowBase, &MergeWindowReadinessCheck, &PushWaits, &HNSWFreezeWork, &ClickHouseMigration, &IndexRetirement, &OwedIndexBuild, &BacklinkCountsExpansion, &BacklinkCountsAsk,
	&GitHubGraphQLSlot, &MigrationRun, &GoingAgent, &GoingRuns, &GoingPlanWrites, &ExternalLink, &ProvenSessions, &EventIDsRaise,
	&IssueCreateExternal, &RecipientsCatchUp,
	&KeyFillBatchTurn, &SessionFirstUse, &SearchUpkeepRecount, &LegionFenceActivation, &LegionFenceGate,
}

// SQLFunctions names every live migration function that directly takes an advisory lock.
var SQLFunctions = map[string][]*Row{
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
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
	"issue_external_links_item_claims":         {&SourceValue},
	"issues_value_lock":                        {&SourceValue},
	"legion_fence_activation":                  {&LegionFenceActivation},
	"lock_unfound_item_sources":                {&SourceValue},
	"meaning_vectors_delete_copies":            {&MeaningVectorsOwner},
	"meaning_vectors_embedding_clear_stmt":     {&MeaningVectorsOwner},
	"meaning_vectors_embedding_delete_stmt":    {&MeaningVectorsOwner},
	"meaning_vectors_fill_batch":               {&MeaningVectorsOwner},
	"meaning_vectors_set_repeats":              {&MeaningVectorsOwner},
	"meaning_vectors_sync":                     {&MeaningVectorsOwner},
	"owner_lock":                               {&OwnerIssue, &OwnerArtifact, &OwnerProject},
	"person_nodes_lock":                        {&PersonNodesSession, &PersonNodesPerson},
	"priority_members_lock":                    {&PriorityMembers},
	"priority_members_lock_shared":             {&PriorityMembers},
	"qualified_need_reader_floor":              {&DeploymentIssueDependencies},
	"qualified_need_track_legacy_instance":     {&DeploymentIssueDependencies},
	"search_coverage_issue_refresh":            {&SearchCoverageIssue},
	"session_owners_row_security_stamp":        {&SessionFirstUse},
	"settle_pull_request_item_claim_marks":     {&PullRequestLinkRead, &SourceValue},
	"settled_pull_request_item_claims":         {&SourceValue},
	"write_suggestions_row_security_stamp":     {&SessionFirstUse},
=======
	"agent_sessions_first_use":                      {&SessionFirstUse},
	"artifacts_value_lock":                          {&SourceValue},
	"begin_qualified_need_activation":               {&DeploymentIssueDependencies},
	"cancel_qualified_need_activation":              {&DeploymentIssueDependencies},
	"components_value_lock":                         {&SourceValue},
	"delivery_change_log":                           {&DeliveryChangeLog},
	"delivery_changes_drain":                        {&DeliveryChangeLog},
	"dispatch_lock_going_inputs":                    {&SessionFirstUse},
	"dispatch_lock_graph_inputs":                    {&SessionFirstUse},
	"events_row_security_stamp":                     {&SessionFirstUse, &SourceValue},
	"finish_qualified_need_activation":              {&DeploymentIssueDependencies},
	"going_copies_lock":                             {&CommandBarItem},
	"going_request_sources_row_security_stamp":      {&SessionFirstUse},
	"graph_nodes_row_security_stamp":                {&SessionFirstUse, &SourceValue},
	"graph_tuples_row_security_stamp":               {&SessionFirstUse, &SourceValue},
	"issue_external_links_item_claims":              {&SourceValue},
	"issue_facts_row_security_stamp":                {&SourceValue},
	"issue_filings_row_security_stamp":              {&SourceValue},
	"issue_sessions_row_security_stamp":             {&SourceValue},
	"issue_task_progress_rules_row_security_stamp":  {&SourceValue},
	"issues_value_lock":                             {&SourceValue},
	"legion_fence_activation":                       {&LegionFenceActivation},
	"lock_unfound_item_sources":                     {&SourceValue},
	"meaning_vectors_delete_copies":                 {&MeaningVectorsOwner},
	"meaning_vectors_embedding_clear_stmt":          {&MeaningVectorsOwner},
	"meaning_vectors_embedding_delete_stmt":         {&MeaningVectorsOwner},
	"meaning_vectors_fill_batch":                    {&MeaningVectorsOwner},
	"meaning_vectors_set_repeats":                   {&MeaningVectorsOwner},
	"meaning_vectors_sync":                          {&MeaningVectorsOwner},
	"merge_window_stack_lending_row_security_stamp": {&SourceValue},
	"message_block_refs_row_security_stamp":         {&SessionFirstUse, &SourceValue},
	"owner_lock":                                    {&OwnerIssue, &OwnerArtifact, &OwnerProject},
	"person_nodes_lock":                             {&PersonNodesSession, &PersonNodesPerson},
	"priority_members_lock":                         {&PriorityMembers},
	"priority_members_lock_shared":                  {&PriorityMembers},
	"projects_value_lock":                           {&SourceValue},
	"pull_request_items_value_lock":                 {&SourceValue},
	"qualified_need_reader_floor":                   {&DeploymentIssueDependencies},
	"qualified_need_track_legacy_instance":          {&DeploymentIssueDependencies},
	"question_owner_revisions_row_security_stamp":   {&SourceValue},
	"search_coverage_issue_refresh":                 {&SearchCoverageIssue},
	"session_owners_row_security_stamp":             {&SessionFirstUse},
	"settle_pull_request_item_claim_marks":          {&PullRequestLinkRead, &SourceValue},
	"settled_pull_request_item_claims":              {&SourceValue},
	"user_agent_comment_thread_dismissed_clear":     {&AgentThreadRoot},
	"workflow_tuples_row_security_stamp":            {&SessionFirstUse},
	"write_suggestions_row_security_stamp":          {&SessionFirstUse},
>>>>>>> 7d74987e09d8
}
