package store

// RowSecurityClass is one class of row security: how a table's policies decide whether the request
// role (dispatch_app) and the read login (dispatch_row_limited) see a row. Every class but
// RowSecurityNone has row security enabled, not forced, and the three policies slice 1a's
// migrations make: viewer, for all commands to dispatch_app, whose predicate is the class's rule
// wrapper; other_roles, for all commands to public, which admits every statement that is not the
// request role's (`not dispatch_request_role()`), so the owner and the old build read as before;
// and limited_reader, a restrictive select policy to dispatch_row_limited, the role the read login
// is a member of, whose predicate is the class's limited wrapper. RowSecurityNone has no policy
// and row security off: a table none of whose rows names a project's row.
//
// Until each class's slice lands, every wrapper body is `select true`, so every policy admits
// every row and no answer changes. A later slice replaces a wrapper's body with `create or replace
// function`, which takes no relation lock, so no later slice takes a table's lock again.
type RowSecurityClass string

// The classes, each named by its letters. Each predicate starts with the fast path (an open
// viewer while no project is private sees every row).
const (
	// RowSecurityProject (P): the table's own project column, through dispatch_sees_project;
	// projects reads its own key and visibility.
	RowSecurityProject RowSecurityClass = "P"
	// RowSecurityIssue (I): through the issue the row names, under issues' row security.
	RowSecurityIssue RowSecurityClass = "I"
	// RowSecurityTwoIssues (L): both issues the row names, each through issues.
	RowSecurityTwoIssues RowSecurityClass = "L"
	// RowSecurityIssueOrDocument (O): through the issue when issue_key is set, else through the
	// document (artifacts).
	RowSecurityIssueOrDocument RowSecurityClass = "O"
	// RowSecurityDocuments (A): access.DocumentClause over dispatch_viewer().
	RowSecurityDocuments RowSecurityClass = "A"
	// RowSecurityThroughDocument (D): through the document (artifacts) the row names.
	RowSecurityThroughDocument RowSecurityClass = "D"
	// RowSecurityThroughComment (C): through the comment the row names.
	RowSecurityThroughComment RowSecurityClass = "C"
	// RowSecurityThroughAsk (K): through the ask the row names.
	RowSecurityThroughAsk RowSecurityClass = "K"
	// RowSecurityMessages (M): access.MessageClause over dispatch_viewer().
	RowSecurityMessages RowSecurityClass = "M"
	// RowSecurityThroughMessage (MC): through the message the row names.
	RowSecurityThroughMessage RowSecurityClass = "MC"
	// RowSecurityCommentOrMessage (PB): through the comment or message the row names, selected by
	// alternate owner columns or a post_kind/post_id discriminator (kept_delivery_expiries).
	RowSecurityCommentOrMessage RowSecurityClass = "PB"
	// RowSecurityEvents (E): the event's owner (project, issue or document), and for an event of
	// no owner its key: agent:<session> through SessionContentClause, priority: and
	// access_group: to an open viewer, references:<artifact> through the payload's document.
	RowSecurityEvents RowSecurityClass = "E"
	// RowSecurityThroughEvent (EC): through the event the row names.
	RowSecurityThroughEvent RowSecurityClass = "EC"
	// RowSecurityGraphNodes (G): the node's project, else its parties (PartyClause), else an open
	// viewer while no project is private.
	RowSecurityGraphNodes RowSecurityClass = "G"
	// RowSecurityGraphTuples (GT): both nodes, through graph_nodes.
	RowSecurityGraphTuples RowSecurityClass = "GT"
	// RowSecurityReferences (R): the from item and the to item, each through its own table by
	// kind, or open where the kind holds no project.
	RowSecurityReferences RowSecurityClass = "R"
	// RowSecurityWorkflow (WF): the step node through workflow_nodes, a node through the issue it
	// is part_of.
	RowSecurityWorkflow RowSecurityClass = "WF"
	// RowSecurityPriorities (PR): a priority node passes an open viewer; a priority tuple both its
	// ends.
	RowSecurityPriorities RowSecurityClass = "PR"
	// RowSecurityGoingRequests (GR): through going_requests.
	RowSecurityGoingRequests RowSecurityClass = "GR"
	// RowSecurityCheckResults (CR): through check_results.
	RowSecurityCheckResults RowSecurityClass = "CR"
	// RowSecurityEmbeddings (EM): the project column, else the owning row by kind and id.
	RowSecurityEmbeddings RowSecurityClass = "EM"
	// RowSecurityBroadcasts (B): access.BroadcastClause.
	RowSecurityBroadcasts RowSecurityClass = "B"
	// RowSecuritySessions (S): access.SessionClause over the row's session and dispatch_viewer().
	RowSecuritySessions RowSecurityClass = "S"
	// RowSecurityListenerAnswer (RR): an open viewer; the rule functions read it as the owner.
	RowSecurityListenerAnswer RowSecurityClass = "RR"
	// RowSecurityRepositories (R-repo): the repository rule, dispatch_repo_visible(repo); a row
	// with an issue goes through issues.
	RowSecurityRepositories RowSecurityClass = "R-repo"
	// RowSecuritySearchRecords (SR): a search's record, to the viewer who made it (its caller, by
	// the viewer's session or person where it names one) within the projects its filters name.
	RowSecuritySearchRecords RowSecurityClass = "SR"
	// RowSecurityThroughSearchRecord (SH): through the search record the row names.
	RowSecurityThroughSearchRecord RowSecurityClass = "SH"
	// RowSecurityFastPath (FP): the fast path alone: an open viewer while no project is private;
	// any other request role statement reads and writes no row.
	RowSecurityFastPath RowSecurityClass = "FP"
	// RowSecurityWithheld (W): rows of projects that the request role reads and writes as it does
	// on main, and that the read login reads until slice 11: row security on, not forced, the three
	// policies, and the rule wrappers dispatch_rule_w() and dispatch_limited_rule_w(), which take no
	// column. A table whose rows name a project's row but whose rule is the request role's own reach,
	// not a project rule.
	RowSecurityWithheld RowSecurityClass = "W"
	// RowSecurityNoPrivilege (X): rows of every project that only the system pool and owner-run
	// sections touch, and on which dispatch_app holds no privilege once slice 10's revokes land. The
	// three policies as class W has them, with dispatch_rule_x() and dispatch_limited_rule_x().
	RowSecurityNoPrivilege RowSecurityClass = "X"
	// RowSecurityNone (N): no policy; row security stays off. Only a table none of whose rows names
	// a project's row, so the read login reads every row of it from slice 11 too.
	RowSecurityNone RowSecurityClass = "N"
)

// RowSecurityTable is one table's class, why it is in that class, and the rule its policies call:
// Rule is the wrapper's suffix where the table's own predicate differs from its class's, empty
// where the class's wrapper holds it, and Args is the columns its policies pass to that wrapper,
// as the migration writes them, empty where the wrapper takes none.
type RowSecurityTable struct {
	Class  RowSecurityClass
	Reason string
	Rule   string
	Args   string
}

// RowSecurityClassLetters is each class's wrapper suffix: a table of class C whose Rule is empty
// has the policies dispatch_rule_<letter> and dispatch_limited_rule_<letter>.
var RowSecurityClassLetters = map[RowSecurityClass]string{
	RowSecurityDocuments:           "a",
	RowSecurityBroadcasts:          "b",
	RowSecurityThroughComment:      "c",
	RowSecurityCheckResults:        "cr",
	RowSecurityThroughDocument:     "d",
	RowSecurityEvents:              "e",
	RowSecurityThroughEvent:        "ec",
	RowSecurityEmbeddings:          "em",
	RowSecurityFastPath:            "fp",
	RowSecurityGraphNodes:          "g",
	RowSecurityGoingRequests:       "gr",
	RowSecurityGraphTuples:         "gt",
	RowSecurityIssue:               "i",
	RowSecurityThroughAsk:          "k",
	RowSecurityTwoIssues:           "l",
	RowSecurityMessages:            "m",
	RowSecurityThroughMessage:      "mc",
	RowSecurityIssueOrDocument:     "o",
	RowSecurityProject:             "p",
	RowSecurityCommentOrMessage:    "pb",
	RowSecurityPriorities:          "pr",
	RowSecurityReferences:          "r",
	RowSecurityRepositories:        "r_repo",
	RowSecurityListenerAnswer:      "rr",
	RowSecuritySessions:            "s",
	RowSecurityThroughSearchRecord: "sh",
	RowSecuritySearchRecords:       "sr",
	RowSecurityWithheld:            "w",
	RowSecurityWorkflow:            "wf",
	RowSecurityNoPrivilege:         "x",
}

// RowSecurityClassLive says whether a class's rule wrappers hold their real bodies yet. Every
// class is false in slice 1a, where each body is `select true` and every policy admits every row;
// the slice that writes a class's rule sets it true and gives
// TestTheRuleOfEachClassIsItsSlicesBody the bodies to hold it to.
var RowSecurityClassLive = map[RowSecurityClass]bool{
	RowSecurityDocuments:           false,
	RowSecurityBroadcasts:          false,
	RowSecurityThroughComment:      false,
	RowSecurityCheckResults:        false,
	RowSecurityThroughDocument:     false,
	RowSecurityEvents:              false,
	RowSecurityThroughEvent:        false,
	RowSecurityEmbeddings:          false,
	RowSecurityFastPath:            false,
	RowSecurityGraphNodes:          false,
	RowSecurityGoingRequests:       false,
	RowSecurityGraphTuples:         false,
	RowSecurityIssue:               false,
	RowSecurityThroughAsk:          false,
	RowSecurityTwoIssues:           false,
	RowSecurityMessages:            false,
	RowSecurityThroughMessage:      false,
	RowSecurityIssueOrDocument:     false,
	RowSecurityProject:             false,
	RowSecurityCommentOrMessage:    false,
	RowSecurityPriorities:          false,
	RowSecurityReferences:          false,
	RowSecurityRepositories:        false,
	RowSecurityListenerAnswer:      false,
	RowSecuritySessions:            false,
	RowSecurityThroughSearchRecord: false,
	RowSecuritySearchRecords:       false,
	RowSecurityWithheld:            false,
	RowSecurityWorkflow:            false,
	RowSecurityNoPrivilege:         false,
}

const (
	// RequestRole is the role every request runs as from slice 1c, and the one role the viewer
	// policy of every classed table names.
	RequestRole = "dispatch_app"
	// LimitedReaderRole is the role the read login (legion-dispatch-read@theorem-agent-infra.iam)
	// is a member of, which holds no privilege and owns nothing: the restrictive limited_reader
	// policy that names it is the only thing that hides a row from that login
	// (theorem-labs/agent-infra legion/README.md, "The policy role").
	LimitedReaderRole = "dispatch_row_limited"
)

// ReadLoginHelpers is every owner-run (security definer) function of schema public that PUBLIC,
// and so the read login, may run. From slice 1a each migration that makes such a function revokes
// EXECUTE from PUBLIC and grants it to dispatch_app, so this list is empty until slice 11 adds its
// four read-login helpers. TestNoOwnerRunFunctionIsOpenToTheReadLogin holds the catalog to it.
var ReadLoginHelpers = []string{}

// RowSecurityRuleOf answers the two wrapper names a table's policies call, and whether the table
// is classed and carries policies at all (a class-N table carries none).
func RowSecurityRuleOf(table string) (rule, limited string, ok bool) {
	classed, ok := RowSecurityClasses[table]
	if !ok || classed.Class == RowSecurityNone {
		return "", "", false
	}
	suffix := classed.Rule
	if suffix == "" {
		suffix = RowSecurityClassLetters[classed.Class]
	}
	if suffix == "" {
		return "", "", false
	}
	return "dispatch_rule_" + suffix, "dispatch_limited_rule_" + suffix, true
}

// The reasons RowSecurityClasses gives, shared by every table of a class whose row it
// states no more of.
const (
	reasonOwnProject    = "its own project column, through dispatch_sees_project"
	reasonGoingRequests = "its own project column through dispatch_going_request_visible: every non-empty key by the project rule, " +
		"whether or not a project holds it, and only a question about every project ('') by its own author alone, the viewer's caller " +
		"(dispatch_viewer_credential) compared as model.Actor.SameCredential compares it"
	reasonThroughIssue    = "the issue it names, under the row security of issues"
	reasonIssueOrDocument = "the issue when issue_key is set, else the document it names"
	reasonThroughDocument = "the document (artifacts) it names, under the row security of artifacts"
	reasonThroughComment  = "the comment it names, under the row security of comments"
	reasonThroughAsk      = "the ask it names, under the row security of asks"
	reasonThroughMessage  = "the message it names, under the row security of messages"
	reasonThroughEvent    = "the event it names, under the row security of events"
	reasonSession         = "access.SessionClause over the session it names and dispatch_viewer()"
	reasonListenerAnswer  = "the listener's answer, one row of every session's projects: an open viewer reads it, and the rule functions read it as the owner"
	reasonRepository      = "the repository rule (dispatch_repo_visible); a row with an issue goes through issues"
	reasonPullRequest     = "the rule of its pull request (dispatch_pull_request_visible): the rule of the head row pull_request_heads stores for it, " +
		"the issue that row names, else its repository; with no head row stored, the repository rule (dispatch_repo_visible)"
	reasonMachinery    = "machinery or identity, no content of a project"
	reasonMainCoverage = "the deployment-wide search coverage counts, totals over every project; dispatch_app holds no privilege on them " +
		"once slice 10's revokes land, which bring the counters by project in their place"
)

// RowSecurityClasses is the class list: every table of schema public that a migrated database
// holds, each in exactly one class, with its reason and the rule its policies call.
// TestEveryTableIsClassedForRowSecurity holds it against the catalog of a freshly migrated
// database: each table the catalog holds is here and each name here is a table, each table of a
// class but RowSecurityNone has row security on, not forced, and the three policies, each calling
// the wrapper this list names with the columns it names, and each class-N table has row security
// off and no policy. A partition takes its parent's class. A table a later migration adds fails
// that test until it is classed here, with the reason it is in that class, and a migration that
// makes a table classes it (cmd/dispatch/README.md, "Database migrations"). An entry whose reason
// starts with UNREVIEWED is a table no review has classed yet, and the test fails on it.
var RowSecurityClasses = map[string]RowSecurityTable{
	// P: own project column.
	"architecture_snapshots":    {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"architecture_sources":      {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"component_depends":         {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"component_facts":           {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"components":                {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"going_requests":            {RowSecurityProject, reasonGoingRequests, "going_requests", "project, author"},
	"issue_component_members":   {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"issue_facts":               {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"issue_filings":             {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"issues":                    {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"legion_current":            {RowSecurityProject, reasonOwnProject, "", "project"},
	"legion_event_cursors":      {RowSecurityProject, reasonOwnProject, "", "project"},
	"legion_event_parts":        {RowSecurityProject, reasonOwnProject, "", "project"},
	"legion_observations":       {RowSecurityProject, reasonOwnProject, "", "project"},
	"legion_reads":              {RowSecurityProject, reasonOwnProject, "", "project"},
	"legion_settings":           {RowSecurityProject, reasonOwnProject, "", "project"},
	"near_copy_checks":          {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"project_access":            {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"project_controllers":       {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"project_rank_orders":       {RowSecurityProject, "its project_key owns the delivery-rank setting; deliveryrank.Load and API project reads use the caller's viewer; the past-time shadow reads the visible project first and its setting through dispatch_project_rank_order with the setting's own project rule; the project create inserts its own new row as owner because that viewer predates the project", "", "project_key"},
	"project_role_holder_marks": {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"projects":                  {RowSecurityProject, "its own key and visibility: the key is one the viewer sees, or the viewer is open and the project is public. Slice 2, which writes this rule, also brings #6138's second permissive policy own_project, a project whose owner is the viewer's person where the project is public or the credential is the person's browser, and gives TestEveryTableIsClassedForRowSecurity that fourth policy", "projects", "key, visibility"},
	"question_project_revisions": {RowSecurityProject, "its own project column (project_key), through dispatch_sees_project: " +
		"the question map's kept revision of a project's access rule, which a request reads under its viewer beside the map " +
		"(refs.QuestionMap) and in the validator's check (refs.ReadQuestionMapRevisions); only question_project_bump writes it, " +
		"as the owner, from the triggers of projects and project_access", "", "project_key"},
	"related_checks":       {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"repo_projects":        {RowSecurityProject, reasonOwnProject, "", "project"},
	"search_term_stats":    {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"search_term_totals":   {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"search_text_versions": {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"spec_check_results":   {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"spec_check_run_reads": {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"spec_sources":         {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"user_threads":         {RowSecurityProject, reasonOwnProject, "", "project_key"},
	"word_questions":       {RowSecurityProject, "its source text's project column through dispatch_sees_project; a null project passes an open viewer alone, as ReaderWords keeps project filtering on request and model-record reads", "word_questions", "project"},

	// I: through an issue.
	"check_results":           {RowSecurityIssue, "the issue it names (issue_key), under the row security of issues", "", "issue_key"},
	"check_state_serials":     {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"check_state_sets":        {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"check_states":            {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"design_gates":            {RowSecurityIssue, reasonThroughIssue, "", "issue"},
	"embedding_issue_sources": {RowSecurityIssue, reasonThroughIssue, "", "key"},
	"handoffs":                {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"issue_components":        {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"issue_external_links":    {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"issue_role_holders":      {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"issue_role_session_holders": {RowSecurityIssue, "the issue it names (issue_key), under the row security of issues, as issue_role_holders: " +
		"the role-holder routes read and write it in the request's transaction (api's readIssueRoleHolderSet, putIssueRoleHoldersFrom), " +
		"the collaborators, results and spec writer's reads join it beside the issue they read, and role_holders_mirror writes it as its invoker " +
		"from a write of issue_role_holders, which passes the same rule (20261206113005)", "", "issue_key"},
	"issue_sessions":            {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"issue_task_progress_rules": {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"pull_request_heads":        {RowSecurityIssue, "the issue it names (issue_key), else the repository rule (dispatch_repo_visible)", "pull_request_heads", "issue_key, repo"},
	"search_coverage_issues":    {RowSecurityIssue, "the issue its key names, under the row security of issues", "", "key"},
	"search_text_versions_spec": {RowSecurityIssue, "the issue its id names, under the row security of issues: the keyword fill's mark of an issue version " +
		"of search_text_versions (kind 'issue'), written on the system pool (textversions' sweepNarrowQuery) and read by a request only beside " +
		"the version row it marks (store.TextVersionSearch) (20261206113007)", "", "id"},
	"user_issue_state":  {RowSecurityIssue, reasonThroughIssue, "", "issue_key"},
	"write_suggestions": {RowSecurityIssue, "its source issue, artifact or ask, whichever is set, each under its own row security", "write_suggestions", "source_ask_id, source_issue_key, source_artifact_id"},

	// L: two issues.
	"issue_links": {RowSecurityTwoIssues, "both issues it names (issue_key and target_key), each under the row security of issues", "", "issue_key, target_key"},

	// O: issue or document.
	"asks":               {RowSecurityIssueOrDocument, reasonIssueOrDocument, "", "issue_key, artifact_id"},
	"comment_list_marks": {RowSecurityIssueOrDocument, reasonIssueOrDocument, "", "issue_key, artifact_id"},
	"comment_watermarks": {RowSecurityIssueOrDocument, reasonIssueOrDocument, "", "issue_key, artifact_id"},
	"comments":           {RowSecurityIssueOrDocument, reasonIssueOrDocument, "", "issue_key, artifact_id"},
	"definitions":        {RowSecurityIssueOrDocument, "its ask through dispatch_ask_visible or its document through dispatch_artifact_visible, restricted to the requesting person; the separately writer-authorized side-question reply and keyed replay use reviewed owner sections", "definitions", "person, ask_id, artifact_id"},
	"question_owner_revisions": {RowSecurityIssueOrDocument, "the issue when issue_key is set, else the document no issue owns (artifact_id), " +
		"exactly one of them: the question map's kept revision of a source's owner, which a request reads under its viewer beside the map " +
		"and its scope (refs.QuestionMap, refs.ScopeOf) and in the validator's check (refs.ReadQuestionMapRevisions); " +
		"only question_owner_bump writes it, as the owner, from the triggers of artifacts, asks, comments, graph_nodes and messages", "", "issue_key, artifact_id"},
	"search_term_queue": {RowSecurityIssueOrDocument, "the issue when issue_key is set, else the document it names, else, for a message on no issue, the message (item_id)", "search_term_queue", "issue_key, artifact_id, kind, item_id"},

	// A: documents.
	"artifacts": {RowSecurityDocuments, "access.DocumentClause over dispatch_viewer(): a project's document through dispatch_sees_project, an issue's through issues, a conversation file through PartyClause over its one session party", "", "issue_key, project_key, session_id"},

	// D: through a document.
	"artifact_deletions":         {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"artifact_retirements":       {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"artifact_reviews":           {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"artifact_versions":          {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"block_refs":                 {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"decision_keeps":             {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_ask_block_authors":      {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_checkpoints":            {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_closed_edit_sources":    {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_conditional_edit_queue": {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_pending_authors":        {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_retired_clients":        {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_snapshots":              {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"doc_updates":                {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_block_texts":       {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_block_versions":    {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_blocks":            {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_edit_notices":      {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_indexed_versions":  {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"document_search":            {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},
	"question_document_revisions": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"the question map's kept revision of a document, which a request reads under its viewer beside the map and its copies " +
		"(refs.QuestionMap, refs.QuestionMapCopies) and in the validator's check (refs.ReadQuestionMapRevisions); " +
		"only question_document_bump writes it, as the owner, from the triggers of artifact_versions, artifacts, artifact_deletions, asks, document_blocks, " +
		"graph_nodes and graph_tuples", "", "artifact_id"},
	"question_version_revisions": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"the stamp of one stored version of a document, which a request reads under its viewer beside the question map (refs.QuestionMap) " +
		"for the parsed-blocks cache; only question_version_bump writes it, as the owner, from the triggers of artifact_versions", "", "artifact_id"},
	"reference_excerpt_freshness": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"a request reads it in a version write's read phase (refs.ExcerptsMoved) and deletes it in a document's removal (refs.ForgetDocument), " +
		"under a viewer who sees the document, so it is no machinery that only owner-run sections and the system pool touch; " +
		"its record (refs.QueueRecordExcerpts) writes it as the owner inside the request's transaction", "", "artifact_id"},
	"reference_excerpt_owed": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"a request reads it in a version write's read phase (refs.ExcerptsMoved) and in the references routes' stored excerpts (refs.StoredExcerpts), " +
		"and deletes it in a document's removal (refs.ForgetDocument), each under a viewer who sees the document, " +
		"so it is no machinery that only owner-run sections and the system pool touch; " +
		"its owe (refs.OweExcerpts) and record (refs.QueueRecordExcerpts) write it as the owner inside the request's transaction", "", "artifact_id"},
	"user_document_reads": {RowSecurityThroughDocument, reasonThroughDocument, "", "artifact_id"},

	// C: through a comment.
	"comment_block_refs":      {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_block_state":     {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_block_texts":     {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_blocks":          {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_deliveries":      {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_fallback_copies": {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_mentions":        {RowSecurityThroughComment, reasonThroughComment, "", "comment_id"},
	"comment_thread_follows":  {RowSecurityThroughComment, "the thread's root comment it names (comment_id), under the row security of comments", "", "comment_id"},

	// K: through an ask.
	"ask_block_refs":  {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"ask_block_state": {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"ask_block_texts": {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"ask_blocks":      {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"ask_followers":   {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"ask_rewrites":    {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},
	"user_ask_snooze": {RowSecurityThroughAsk, reasonThroughAsk, "", "ask_id"},

	// M: messages.
	"messages": {RowSecurityMessages, "access.MessageClause over dispatch_viewer(): an issue's message through issues, a message on no issue through its conversation's parties (dispatch_message_visible: its node's, else those its thread root's author and target give it) and, where it carries a project's text (source_project), that project too (dispatch_message_source_visible)", "", "id, issue_key, author, target, in_reply_to"},

	// MC: through a message.
	"message_block_refs":  {RowSecurityThroughMessage, reasonThroughMessage, "", "message_id"},
	"message_block_state": {RowSecurityThroughMessage, reasonThroughMessage, "", "message_id"},
	"message_blocks":      {RowSecurityThroughMessage, reasonThroughMessage, "", "message_id"},
	"message_deliveries":  {RowSecurityThroughMessage, reasonThroughMessage, "", "message_id"},
	"message_send_request_keys": {RowSecurityThroughMessage, "the message it names (message_id), under the row security of messages: " +
		"a direct Send's request key, which a request inserts under its viewer in the write batch that inserts the message (api's createStoredMessage) " +
		"and reads under its viewer only for the messages of the viewer's own that the agent conversation reads have just read under it " +
		"(api's sendRequestKeys), and a read at a cut reads beside the messages shadow (asof.CutReadTables); the carry " +
		"(20261206082611) writes it as the owner, and no write changes or deletes a row after its insert (20261206113030)", "", "message_id"},
	"user_agent_thread_dismissed": {RowSecurityThroughMessage, reasonThroughMessage, "", "message_id"},

	// PB: a comment or a message.
	"kept_delivery_expiries": {RowSecurityCommentOrMessage, "the comment or the message it names (post_kind, post_id), under its own row security, " +
		"as comment_deliveries and message_deliveries go through theirs: the outbox records the end of a copy the listener kept of a post's " +
		"delivery to a role, and deletes a row past its bound, on its own pool as the owner (outbox's settleKeptDelivery, pruneKeptDeliveryExpiries); " +
		"the API reads it in the transaction that writes the post's attempt queued, under the post's owner lock, which the outbox's record takes too " +
		"(api's keptDeliveryExpired): on the request pool under the sender's viewer for a send a request makes (a message's create, its keyed repeat " +
		"and Retry, a broadcast's workers, a mention's Retry), and as the owner for the mention sender's lanes and the delivery sweep, " +
		"which run as the server's own work", "", "post_kind, post_id"},
	"post_body_history": {RowSecurityCommentOrMessage, "the comment or the message it names, whichever is set, under its own row security", "post_body_history", "comment_id, message_id"},

	// E: events.
	"events": {RowSecurityEvents, "its owner: project_key through the project rule, issue_key through issues, artifact_id through artifacts; an event of no owner by its key (agent:<session> through SessionContentClause, priority: and access_group: to an open viewer, references:<artifact> through dispatch_artifact_visible of the payload's artifact_id), and a message's event of no owner by the source project of the message it names as well (dispatch_message_source_visible)", "", "project_key, issue_key, artifact_id, type, payload"},

	// EC: through an event.
	"event_write_ids":               {RowSecurityThroughEvent, reasonThroughEvent + "; its primary key still reserves each UUID globally, including events the writer cannot read", "", "event_id"},
	"outbox_role_copy_expiries":     {RowSecurityThroughEvent, reasonThroughEvent, "", "event_id"},
	"outbox_role_undelivered_notes": {RowSecurityThroughEvent, reasonThroughEvent, "", "event_id"},
	"project_access_changes":        {RowSecurityThroughEvent, reasonThroughEvent, "", "event_id"},

	// G: graph nodes.
	"graph_nodes": {RowSecurityGraphNodes, "dispatch_node_visible, the rule of the node's kind: a project kind's node by its project, else its parties, else no viewer, and a message's node, and a block of a message, by its message's source project as well (dispatch_message_source_visible); an item's block by its item; a component by its address's project; a person, a session and a role by access.PersonClause, SessionClause and RoleClause; a page by its session's or role's; a recorded result by both its own issue and its check's issue, through dispatch_issue_visible and with no graph_nodes row required; the block schema's nodes to every viewer that is set: an open viewer, a person, a session, or one that sees a project", "", "kind, id, project_key, parties"},

	// GT: graph tuples.
	"graph_tuples": {RowSecurityGraphTuples, "both nodes it joins, each by dispatch_tuple_end_visible (the node read as the owner, judged by dispatch_node_visible); an attribute's value (to_kind value) is no node", "", "from_kind, from_id, to_kind, to_id"},

	// R: references.
	"refs": {RowSecurityReferences, "the from item and the to item, each through its own table by kind, or open where the kind holds no project", "", "from_kind, from_id, to_kind, to_id"},

	// WF: workflow.
	"workflow_nodes":  {RowSecurityWorkflow, "the issue the node is part_of, its issue attribute or else its part_of tuple, read as the owner (dispatch_workflow_node_visible); a node that names no issue yet passes only the viewer that made it", "", "kind, id, attributes, made_by"},
	"workflow_tuples": {RowSecurityWorkflow, "the step node, through workflow_nodes", "workflow_tuples", "from_kind, from_id"},

	// PR: priorities.
	"priority_nodes":  {RowSecurityPriorities, "an open viewer: a priority belongs to no project", "", ""},
	"priority_tuples": {RowSecurityPriorities, "both ends: a priority end passes an open viewer, an issue end goes through issues, and an attribute's value is no end", "priority_tuples", "from_kind, from_id, to_kind, to_id"},

	// GR: going requests.
	"going_events":        {RowSecurityGoingRequests, "the going request it names, under the row security of going_requests", "", "request_id"},
	"going_request_posts": {RowSecurityGoingRequests, "the going request it names, under the row security of going_requests", "", "request_id"},

	// CR: check results.
	"check_result_retractions": {RowSecurityCheckResults, "the check result it names, under the row security of check_results", "", "result_id"},

	// EM: embeddings and meaning vectors.
	"embedding_window_states": {RowSecurityEmbeddings, "the owning row by owner_key, through its own table", "embedding_window_states", "kind, owner_key"},
	"embeddings":              {RowSecurityEmbeddings, "project_key through the project rule; a null project_key through the owning row by kind and id", "", "project_key, kind, id"},
	"meaning_vectors":         {RowSecurityEmbeddings, "its own project_key through the project rule, else the owning row by kind and id, as embeddings", "", "project_key, kind, id"},
	"meaning_vectors_default": {RowSecurityEmbeddings, "the partition of meaning_vectors that holds the rows of no per-project partition: its parent's class and its parent's rule", "", "project_key, kind, id"},

	// B: broadcasts.
	"broadcasts": {RowSecurityBroadcasts, "access.BroadcastClause as the owner reads it (dispatch_broadcast_visible); a broadcast its own insert writes passes an open viewer and its sender", "", "id, author"},

	// S: a session's rows.
	"delivery_session_group_members": {RowSecuritySessions, reasonSession, "", "session_id"},
	"session_owners":                 {RowSecuritySessions, reasonSession, "", "session_id"},
	"session_projects":               {RowSecuritySessions, reasonSession, "", "session_id"},
	"session_reached_projects":       {RowSecuritySessions, reasonSession, "", "session_id"},
	"session_titles":                 {RowSecuritySessions, reasonSession, "", "session_id"},
	"user_agent_pin":                 {RowSecuritySessions, reasonSession, "", "session_id"},
	"user_agent_read":                {RowSecuritySessions, reasonSession, "", "session_id"},
	"user_agent_reply_read":          {RowSecuritySessions, reasonSession, "", "session_id"},
	"user_agent_state":               {RowSecuritySessions, reasonSession, "", "session_id"},

	// RR: the listener's answer.
	"route_roster":                  {RowSecurityListenerAnswer, reasonListenerAnswer, "", ""},
	"route_roster_session_projects": {RowSecurityListenerAnswer, reasonListenerAnswer, "", ""},

	// R-repo: repository rows.
	"branch_commits":             {RowSecurityRepositories, reasonRepository, "", "repo"},
	"commit_holds":               {RowSecurityRepositories, reasonRepository, "", "repo"},
	"commit_pull_reads":          {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible): a commit of a repository and when GitHub may be asked again for its pull requests, which names no pull request and no issue", "", "repo"},
	"delivery_changes":           {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible); a change of no repository passes an open viewer", "delivery_changes", "repo"},
	"delivery_pull_requests":     {RowSecurityRepositories, "the issue it names (issue_key), else the repository rule on repo (dispatch_repo_visible)", "delivery_pull_requests", "issue_key, repo"},
	"delivery_run_jobs":          {RowSecurityRepositories, reasonRepository, "", "repo"},
	"delivery_run_warnings":      {RowSecurityRepositories, reasonRepository, "", "repo"},
	"delivery_runs":              {RowSecurityRepositories, reasonRepository, "", "repo"},
	"deploys":                    {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_groups":           {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot writes proposals with issue ranks and omissions, and the groups and shadow reports read them only after complete-reader admission", "", "repo"},
	"merge_bot_outcomes":         {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot records ended heads and the shadow report reads them", "", "repo"},
	"merge_bot_queue_reads":      {RowSecurityRepositories, "its repo through dispatch_repo_visible; the reconcile records queue history and the shadow report reads days and queue-entry bounds through mergebotstore", "", "repo"},
	"merge_bot_run_causes":       {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot records each run's cause and the shadow report reads it", "", "repo"},
	"merge_bot_staging_cancels":  {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_staging_left":     {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_staging_prefixes": {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_staging_pushes":   {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_stagings":         {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_tells":            {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_bot_tree_checks":      {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_window_merge_groups":  {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_window_queues":        {RowSecurityRepositories, reasonRepository, "", "repo"},
	"merge_window_repositories":  {RowSecurityRepositories, reasonRepository, "", "repo"},
	"pull_request_attribution_moves": {RowSecurityRepositories, "each issue it names (from_key, to_key), through dispatch_issue_visible, so a viewer who sees one of the two does not read the other's key; " +
		"a row that names no issue passes the repository rule on repo (dispatch_repo_visible)", "pull_request_attribution_moves", "repo, from_key, to_key"},
	"pull_request_deploys": {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible), as the deploy it names: it holds the repository " +
		"in lower case (delivery's attributePullRequest), which dispatch_repo_visible lower-cases too, so its rule is every deploy of that repository's; " +
		"the delivery reads join it beside a pull request they read under row security (pullRequestShipJoin, earlierPullRequests), and only the " +
		"reconcile's attribution writes it (20261206113006)", "", "repo"},
	"pull_request_former_heads": {RowSecurityRepositories, reasonPullRequest, "pull_request_former_heads", "repo, number"},
	"pull_request_link_reads": {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible), or the rule of its pull request (dispatch_pull_request_visible): " +
		"a read of a pull request owed the merge window, which names no issue; a request writes it as the owner wherever the rule could refuse or hide the write " +
		"(an issue write's read owed for a changed link, a results read's head write's unpark and its reads owed for an overtaken attribution or a refused read of GitHub), " +
		"and the policy guards every read of the request role", "pull_request_link_reads", "repo, number"},
	"pull_request_reads_owed":    {RowSecurityRepositories, reasonPullRequest, "pull_request_reads_owed", "repo, number"},
	"pull_request_reviews":       {RowSecurityRepositories, reasonRepository, "", "repo"},
	"pull_request_texts":         {RowSecurityRepositories, reasonPullRequest, "pull_request_texts", "repo, number"},
	"pull_request_window_checks": {RowSecurityRepositories, reasonRepository, "", "repo"},
	"pull_request_window_facts":  {RowSecurityRepositories, reasonRepository, "", "repo"},

	// SR: search records.
	"search_records": {RowSecuritySearchRecords, "the words a viewer searched for and the projects its filters named: the viewer who made it alone " +
		"(dispatch_search_record_made_by_viewer, its caller by the viewer's session or person; a caller that names neither names no viewer), " +
		"within the projects that viewer still sees, as the read route's rule (api's searchRecordSeenSQL) holds a reader to them (dispatch_search_record_visible); " +
		"a record that names no project passes an open viewer and its own maker by the strict match (dispatch_search_record_maker_is_viewer); " +
		"the read route reads it as the owner under that rule", "", "filters, caller_kind, caller_id"},

	// SH: through a search record.
	"search_opened_hits": {RowSecurityThroughSearchRecord, "the search record it names, under the row security of search_records (dispatch_search_record_id_visible)", "", "search_id"},

	// FP: the fast path alone.
	"issue_resolved": {RowSecurityFastPath, "what each issue resolves by the walks up its chain, its repository, its priority with the issue that priority comes from " +
		"(priority_source) and its component owner, computed as the owner over every issue (issue_resolved_recompute): a row of a visible issue can hold " +
		"a priority and its source from an issue above it in a project the viewer does not see, which the walk under that viewer leaves out, " +
		"and a policy on the row's own issue would show its row and so tell the viewer of the hidden issue its priority_source names; " +
		"its readers, the issue listings' priority list (api's issueResolvedJoin, listingValuesResolved) and their component owners " +
		"(issue_components.go's issueComponentsTermsResolved), which climb each row's chain until the fill is done (api's listingSource, issueResolvedFilled), " +
		"read it only on the fast path, as one switch answers (api's readsPriorityMembers, model.Viewer.ReadsEveryRow), and walk each row's chain otherwise", "", ""},
	"priority_members": {RowSecurityFastPath, "the stored `advances` membership, computed as the owner over every issue (priority_members_recompute): " +
		"a visible issue that takes a priority only through an issue above it the viewer does not see is no member in the walk that viewer reads, " +
		"and a policy on the member's own issue would show its row and so tell the viewer that a hidden issue advances the priority; " +
		"its two readers, the priorities read (api's readPriorities) and the issue listings (api's listingSource), read it only on the fast path, " +
		"as one switch answers (api's readsPriorityMembers, model.Viewer.ReadsEveryRow), and walk the issues otherwise", "", ""},

	// W: withheld from the read login from slice 11; the request role reads them as it does on main.
	"agent_tokens":                    {RowSecurityWithheld, "the projects a token is held to (projects text[]), private ones among them, so a row names project keys", "", ""},
	"block_grammar_owed":              {RowSecurityWithheld, "the id of the item a worker owes a grammar read of", "", ""},
	"check_states_owed":               {RowSecurityWithheld, "the issue key a check-state read is owed for", "", ""},
	"ci_reconcile_passes":             {RowSecurityWithheld, "a reconcile pass per repository, so a row names a repository", "", ""},
	"delivery_changes_pending":        {RowSecurityWithheld, "the change log's queue of pending change kinds, whose rows name the repositories their changes are of", "", ""},
	"delivery_rank_issue_revisions":   {RowSecurityWithheld, "one row per issue key: the delivery rank's kept revision of it", "", ""},
	"delivery_rank_project_revisions": {RowSecurityWithheld, "one row per project key: the delivery rank's kept revision of it", "", ""},
	"delivery_reconcile_progress":     {RowSecurityWithheld, "a reconcile pass's scope and cursor, which name repositories", "", ""},
	"delivery_session_groups":         {RowSecurityWithheld, "a group's name, which can be a session's title, and the sessions that made it", "", ""},
	"delivery_settings":               {RowSecurityWithheld, "the deploy and excluded repositories of the delivery settings, so a row names repositories", "", ""},
	"doc_compaction_owed":             {RowSecurityWithheld, "the id of the document a worker owes a compaction of", "", ""},
	"doc_settlements_pending":         {RowSecurityWithheld, "the id of the document whose settlement is pending", "", ""},
	"document_search_backfill":        {RowSecurityWithheld, "the fill's cursor: the id of the document it reached", "", ""},
	"dpop_proofs":                     {RowSecurityWithheld, "htu, the request's URL, whose path names issue keys and ids", "", ""},
	"embeddings_project_key_backfill": {RowSecurityWithheld, "the fill's cursor: the embedding kind and id it reached, which name an item", "", ""},
	"github_read_attempts":            {RowSecurityWithheld, "a read of GitHub by repository and ref, with the error text that quotes them", "", ""},
	"github_read_claims":              {RowSecurityWithheld, "a claim of a read of GitHub, by repository", "", ""},
	"github_reader_proofs":            {RowSecurityWithheld, "a reader's proof for a repository", "", ""},
	"github_repository_generations":   {RowSecurityWithheld, "a repository and the generation of its reads", "", ""},
	"github_repository_visibility":    {RowSecurityWithheld, "a repository and whether GitHub holds it public or private", "", ""},
	"github_snippet_files":            {RowSecurityWithheld, "a repository, a path and the contents of that file", "", ""},
	"github_snippet_refs":             {RowSecurityWithheld, "a repository and the ref a snippet was read at", "", ""},
	"issue_facts_computed":            {RowSecurityWithheld, "per-project bookkeeping of the Legion facts consumer, so a row names a project key", "", ""},
	"issue_resolved_fill":             {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"issue_sessions_fill":             {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"meaning_vectors_fill":            {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"meaning_vectors_owner_repairs":   {RowSecurityWithheld, "the kind and owner id of the item whose meaning vectors a worker owes a repair of", "", ""},
	"priority_members_fill":           {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"reference_excerpt_backoff":       {RowSecurityWithheld, "the id of the document whose excerpt read is backed off", "", ""},
	"refs_decisions_forms_owed":       {RowSecurityWithheld, "the id of the item a worker owes a decision form of", "", ""},
	"refs_decisions_forms_seed_owed":  {RowSecurityWithheld, "the id of the item a worker owes a seeded decision form of", "", ""},
	"refs_forms_owed":                 {RowSecurityWithheld, "the id of the comment, ask, message or document a worker owes a reference form of, and its last actor", "", ""},
	"refs_grammar_owed":               {RowSecurityWithheld, "the id of the item a worker owes a grammar read of", "", ""},
	"refs_result_forms_owed":          {RowSecurityWithheld, "the id of the item a worker owes a result form of", "", ""},
	"refs_store_forms_owed":           {RowSecurityWithheld, "the id of the item a worker owes a store form of", "", ""},
	"request_key_steps":               {RowSecurityWithheld, "the write steps of a request key, which name the rows that request wrote", "", ""},
	"request_keys":                    {RowSecurityWithheld, "a request's path, headers and answer bytes: any project's answer can be in one, so a row holds a project's text (#6138's accepted residual for the request role, plan departure 9, stays one)", "", ""},
	"search_items_bm25_fill":          {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"search_items_fill":               {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"search_items_queue":              {RowSecurityWithheld, "the (kind, item_id) pairs the search items worker owes, each naming one item of a project", "", ""},
	"session_titles_backfill":         {RowSecurityWithheld, "the fill's cursor: the session id it reached", "", ""},
	"text_tree_rebuild":               {RowSecurityWithheld, "the fill's cursor: the kind, owner and id of the text it reached", "", ""},
	"text_trees":                      {RowSecurityWithheld, "a text's tree by the sha256 of that text, so a row holds a project's text (#6138's accepted residual for the request role stays one: a row is found only by the sha256 of a text its reader has already read under row security)", "", ""},

	// X: no privilege for dispatch_app once slice 10's revokes land.
	"merge_bot_judgements":         {RowSecurityNoPrivilege, "system-only bot bookkeeping: the latest accepted evaluation number per repository, locked and advanced by mergebotstore.RecordGroup and read by LatestJudgement", "", ""},
	"merge_bot_outcome_claims":     {RowSecurityNoPrivilege, "system-only bot bookkeeping: database-clock rate claims for outcome reads, written by mergebotstore.ClaimOutcomeStep; no request reader", "", ""},
	"merge_bot_staging_claims":     {RowSecurityNoPrivilege, "system-only bot bookkeeping: the staging claim per repository, written and read only on the system pool", "", ""},
	"merge_bot_tree_claims":        {RowSecurityNoPrivilege, "system-only bot bookkeeping: the tree-check claim per repository, written and read only on the system pool", "", ""},
	"merge_group_cancel_calls":     {RowSecurityNoPrivilege, "the cancellation worker's durable GitHub force-cancel attempts, read and written only on the system pool", "", ""},
	"merge_group_cancel_events":    {RowSecurityNoPrivilege, "the cancellation intake and worker's durable repository and merge-group event records, read and written only on the system pool", "", ""},
	"merge_window_passes":          {RowSecurityNoPrivilege, "holds the merge window evaluator's pass over each repository of every project (repo, the fingerprints of the inputs it completed and has pending, its retry), read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's repository through it", "", ""},
	"merge_window_post_attempts":   {RowSecurityNoPrivilege, "holds the merge window evaluator's tries to post a check run, by installation, with the repository and head of every project's pull request each posted to, read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it or on its identity sequence once slice 10's revokes land, so no request can read a private project's repository or head through it", "", ""},
	"merge_window_verdicts":        {RowSecurityNoPrivilege, "holds the merge-window check run Dispatch last posted to each head of every project's repositories (repo, head_sha, its conclusion and title), read and written only on the system pool by the merge window's evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's repository or verdict through it", "", ""},
	"priority_members_fields_fill": {RowSecurityNoPrivilege, "the progress of the stored-fields boot fill, read and written only on the system pool by CursorFill and api's priorityMembersFieldsFilled; dispatch_app holds no privilege on it once slice 10's revokes land", "", ""},
	"priority_members_order_fill":  {RowSecurityNoPrivilege, "the progress of the stored-order boot fill, read and written only on the system pool by CursorFill and api's priorityMembersOrderFilled; dispatch_app holds no privilege on it once slice 10's revokes land", "", ""},
	"pull_request_closes":          {RowSecurityNoPrivilege, "holds the stale pull request close pass's attempts on the pull requests of every project's issues (repo, number, issue_key), read and written only on the system pool by the closer (prclose); dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's issue or repository through it", "", ""},
	"search_coverage_counts":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_coverage_deltas":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_coverage_filled":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_items":                 {RowSecurityNoPrivilege, "holds searchable text of every project, written on the system pool by the search items worker, synchronous drain and fill; request searches use reviewed owner-run BM25 candidate/count/keyed functions that apply existing item rules before limits and expose only keys, list/rank and the cached written_at needed for document metadata, never text or name; dispatch_app holds no table privilege once slice 10's revokes land", "", ""},
	"search_items_bm25_counts":     {RowSecurityNoPrivilege, "the word vectors and lengths of every project's searchable text, written beside search_items on the system pool and read by the bm25 candidate functions as the owner; dispatch_app holds no table privilege once slice 10's revokes land", "", ""},
	"word_records_cursor":          {RowSecurityNoPrivilege, "the reserved deployment-wide event-classification cursor, no request reader or writer; only owner work may advance it", "", ""},
	"writing_check_events":         {RowSecurityNoPrivilege, "owner-run writing and rewrite audit rows containing actor, session, reader and project details; InsertWritingCheckEvent writes them outside the request transaction", "", ""},

	// N: no policy, row security off.
	"access_events_scrubbed":                   {RowSecurityNone, reasonMachinery, "", ""},
	"access_group_members":                     {RowSecurityNone, reasonMachinery, "", ""},
	"access_groups":                            {RowSecurityNone, reasonMachinery, "", ""},
	"agent_read_tokens":                        {RowSecurityNone, reasonMachinery, "", ""},
	"applied_deliveries":                       {RowSecurityNone, "machinery: a GitHub delivery's id and the name of an effect it applied (delivery's appliedOnce), no content of a project", "", ""},
	"block_index_event_cursors":                {RowSecurityNone, reasonMachinery, "", ""},
	"broker_revocations":                       {RowSecurityNone, reasonMachinery, "", ""},
	"browser_principals":                       {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_assets":                         {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_build_assets":                   {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_builds":                         {RowSecurityNone, reasonMachinery, "", ""},
	"duty_holds":                               {RowSecurityNone, reasonMachinery, "", ""},
	"duty_passes":                              {RowSecurityNone, reasonMachinery, "", ""},
	"embedder_active":                          {RowSecurityNone, reasonMachinery, "", ""},
	"embeddings_rate_limit":                    {RowSecurityNone, reasonMachinery, "", ""},
	"event_horizon":                            {RowSecurityNone, reasonMachinery, "", ""},
	"github_connections":                       {RowSecurityNone, reasonMachinery, "", ""},
	"github_pending_links":                     {RowSecurityNone, reasonMachinery, "", ""},
	"github_rate_limits":                       {RowSecurityNone, reasonMachinery, "", ""},
	"graph_backfill_horizon":                   {RowSecurityNone, reasonMachinery, "", ""},
	"issue_facts_cursor":                       {RowSecurityNone, "machinery: the Legion facts consumer's feed cursors (events, legion_observations, delivery_changes) with no project column; CursorAge reads min(updated_at) under the request role", "", ""},
	"machine_login_revocations":                {RowSecurityNone, reasonMachinery, "", ""},
	"outbox_kept_expiry_cursor":                {RowSecurityNone, reasonMachinery, "", ""},
	"owner_lock_legacy_mark":                   {RowSecurityNone, reasonMachinery, "", ""},
	"parent_status_fix":                        {RowSecurityNone, reasonMachinery, "", ""},
	"people":                                   {RowSecurityNone, reasonMachinery, "", ""},
	"schema_migrations":                        {RowSecurityNone, reasonMachinery, "", ""},
	"search_text_versions_fill":                {RowSecurityNone, reasonMachinery, "", ""},
	"server_build_announcements":               {RowSecurityNone, reasonMachinery, "", ""},
	"server_process_excerpts_owed_by_document": {RowSecurityNone, "machinery: each server process's excerpt-reader registration, no content of a project; processes.Live reads it on its caller's store, and docs.fleetOwesExcerptsByRow reads it in a document version's request transaction", "", ""},
	"server_process_keyword_spec_vectors":      {RowSecurityNone, "machinery: each server process's keyword-reader version, no content of a project; processes.Live reads it on its caller's store, including request transactions for file writes and request-pool dashboard build reads", "", ""},
	"server_process_mergeable_barriers":        {RowSecurityNone, "machinery: a print-enabled process's exact mergeability cutoff, registered and pruned beside its server_processes row, as the sibling process-feature registrations", "", ""},
	"server_processes":                         {RowSecurityNone, reasonMachinery, "", ""},
	"session_projects_filled":                  {RowSecurityNone, reasonMachinery, "", ""},
	"suggestion_outcome_cursor":                {RowSecurityNone, reasonMachinery, "", ""},
	"text_tree_builds":                         {RowSecurityNone, reasonMachinery, "", ""},
	"user_sessions":                            {RowSecurityNone, reasonMachinery, "", ""},
}
