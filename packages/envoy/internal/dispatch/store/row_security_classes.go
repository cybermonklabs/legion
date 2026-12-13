package store

// RowSecurityClass is one class of row security: how a table's policy decides whether the
// request role (dispatch_app) sees a row. Every class but RowSecurityNone and RowSecurityNoPrivilege
// has row security enabled, not forced, and one policy named viewer, for all commands and to public,
// which passes every role but dispatch_app (`not dispatch_request_role() or <predicate>`), so the
// owner, the old build while a release rolls and the read login keep the reads they have.
// RowSecurityNone and RowSecurityNoPrivilege have no policy and row security off; the former holds
// machinery or identity with no project content, and the latter grants dispatch_app no privilege.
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
	// RowSecurityProjectCounters (PC): the search coverage counters by project: the project rule
	// by project_key, or project_key '' (an item of no project) to an open viewer alone, since
	// dispatch_sees_project('') is false.
	RowSecurityProjectCounters RowSecurityClass = "PC"
	// RowSecuritySearchRecords (SR): a search's record, to the viewer who made it (its caller, by
	// the viewer's session or person where it names one) within the projects its filters name.
	RowSecuritySearchRecords RowSecurityClass = "SR"
	// RowSecurityThroughSearchRecord (SH): through the search record the row names.
	RowSecurityThroughSearchRecord RowSecurityClass = "SH"
	// RowSecurityFastPath (FP): the fast path alone: an open viewer while no project is private;
	// any other request role statement reads and writes no row.
	RowSecurityFastPath RowSecurityClass = "FP"
	// RowSecurityPriorityProjects (PM): fast-path writes, plus open readers of every chain project.
	RowSecurityPriorityProjects RowSecurityClass = "PM"
	// RowSecurityOwnerOnly (OW): machinery the request role never reads or writes: its viewer
	// policy passes no row to dispatch_app (`not dispatch_request_role()` alone), and the owner,
	// which bypasses row security that is not forced, reads and writes it.
	RowSecurityOwnerOnly RowSecurityClass = "OW"
	// RowSecurityNoPrivilege (X): no policy, row security off, and no privilege for dispatch_app,
	// which the role migration revokes: the old build's deployment-wide coverage counters, the
	// tables of every project's rows that only the system pool touches in this release, and the
	// progress rows of fills that only the system pool reads and writes
	// (priority_members_fields_fill, priority_members_order_fill).
	RowSecurityNoPrivilege RowSecurityClass = "X"
	// RowSecurityNone (N): no policy; row security stays off.
	RowSecurityNone RowSecurityClass = "N"
)

// RowSecurityTable is one table's class and why it is in that class.
type RowSecurityTable struct {
	Class  RowSecurityClass
	Reason string
}

// The reasons RowSecurityClasses gives, shared by every table of a class whose row it
// states no more of.
const (
	reasonOwnProject    = "its own project column, through dispatch_sees_project"
	reasonGoingRequests = "its own project column through dispatch_going_request_visible: every non-empty key by the project rule, " +
		"whether or not a project holds it, and only a question about every project ('') by its own author alone, the viewer's caller " +
		"(dispatch_viewer_credential) compared as model.Actor.SameCredential compares it"
	reasonThroughIssue    = "the issue it names, under the row security of issues; copied onto rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonIssueOrDocument = "the issue when issue_key is set, else the document it names; copied onto rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonThroughDocument = "the document (artifacts) it names, under the row security of artifacts; copied onto rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonThroughComment  = "the comment it names, under the row security of comments; copied onto rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonThroughAsk      = "the ask it names, under the row security of asks; copied onto rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonThroughMessage  = "the message it names, under the row security of messages; copied onto rule_project/source_rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonThroughEvent    = "the event it names, under the row security of events; copied onto rule_project/source_rule_project for one statement-cached project comparison (viewer_project_gate/viewer_project)"
	reasonSession         = "access.SessionClause over the session it names and dispatch_viewer()"
	reasonListenerAnswer  = "the listener's answer, one row of every session's projects: an open viewer reads it, and the rule functions read it as the owner"
	reasonRepository      = "the repository rule (dispatch_repo_visible); a row with an issue goes through issues"
	reasonPullRequest     = "the rule of its pull request (dispatch_pull_request_visible): the rule of the head row pull_request_heads stores for it, " +
		"the issue that row names, else its repository; with no head row stored, the repository rule (dispatch_repo_visible); copied onto rule_project for one statement-cached project comparison"
	reasonMachinery       = "machinery or identity, no content of a project"
	reasonCoverageProject = "its own project_key, through dispatch_sees_project; a row of project_key '' counts items of no project " +
		"(a conversation's file, a message on no issue) and passes an open viewer alone, never a limited member's credential " +
		"(which dispatch_viewer_open never reads as open)"
	reasonMainCoverage = "main's deployment-wide search coverage counts, which only the release before this one reads and writes, " +
		"as the owner, while both builds run: dispatch_app holds no privilege on it (the role migration revokes it), so no request " +
		"reads a total of every project"
	reasonOwnerOnly = "machinery the request role never reads or writes: its viewer policy passes no row to dispatch_app"
)

// RowSecurityClasses is the class list: every table of schema public, each in exactly one
// class, with its reason. TestEveryTableIsClassedForRowSecurity holds it against the catalog of a
// freshly migrated database: each table the catalog holds is here and each name here is a table,
// each class but RowSecurityNone and RowSecurityNoPrivilege has row security on, not forced, with
// its viewer policy. Those two classes have row security off, and RowSecurityNoPrivilege grants
// dispatch_app no privilege. A table a later migration adds fails that test until it
// is classed here, with the reason it is in that class. An entry whose reason starts with
// UNREVIEWED is a table the catalog holds that no review has classed yet, put under the class
// whose definition fits it best, and the test fails on it until it is reviewed.
var RowSecurityClasses = map[string]RowSecurityTable{
	// P: own project column.
	"projects":                       {RowSecurityProject, "its own key and visibility: the key is one the viewer sees, or the viewer is open and the project is public; and, by its second policy own_project (20261202234015_limited_member_own_writes), a project whose owner is the viewer's person, where the project is public or the credential is the person's browser"},
	"issues":                         {RowSecurityProject, reasonOwnProject},
	"repo_projects":                  {RowSecurityProject, reasonOwnProject},
	"architecture_sources":           {RowSecurityProject, reasonOwnProject},
	"spec_sources":                   {RowSecurityProject, reasonOwnProject},
	"project_rank_orders":            {RowSecurityProject, "its project_key owns the delivery-rank setting; deliveryrank.Load and API project reads use the caller's viewer; the past-time shadow reads the visible project first and its setting through dispatch_project_rank_order with the setting's own project rule; the project create inserts its own new row as owner because that viewer predates the project"},
	"project_controllers":            {RowSecurityProject, reasonOwnProject},
	"architecture_snapshots":         {RowSecurityProject, reasonOwnProject},
	"components":                     {RowSecurityProject, reasonOwnProject},
	"component_depends":              {RowSecurityProject, reasonOwnProject},
	"issue_component_members":        {RowSecurityProject, reasonOwnProject},
	"component_facts":                {RowSecurityProject, reasonOwnProject},
	"related_checks":                 {RowSecurityProject, reasonOwnProject},
	"search_term_stats":              {RowSecurityProject, reasonOwnProject},
	"search_term_totals":             {RowSecurityProject, reasonOwnProject},
	"near_copy_checks":               {RowSecurityProject, reasonOwnProject},
	"spec_check_results":             {RowSecurityProject, reasonOwnProject},
	"spec_check_run_reads":           {RowSecurityProject, reasonOwnProject},
	"project_access":                 {RowSecurityProject, reasonOwnProject},
	"project_role_holder_marks":      {RowSecurityProject, reasonOwnProject},
	"legion_settings":                {RowSecurityProject, reasonOwnProject},
	"legion_reads":                   {RowSecurityProject, reasonOwnProject},
	"legion_observations":            {RowSecurityProject, reasonOwnProject},
	"legion_current":                 {RowSecurityProject, reasonOwnProject},
	"legion_event_cursors":           {RowSecurityProject, reasonOwnProject},
	"legion_event_parts":             {RowSecurityProject, reasonOwnProject},
	"issue_facts":                    {RowSecurityProject, reasonOwnProject},
	"issue_filings":                  {RowSecurityProject, reasonOwnProject},
	"going_requests":                 {RowSecurityProject, reasonGoingRequests},
	"search_text_versions":           {RowSecurityProject, reasonOwnProject},
	"user_threads":                   {RowSecurityProject, reasonOwnProject},
	"word_questions":                 {RowSecurityProject, "its source text's project column through dispatch_sees_project; a null project passes an open viewer alone, as ReaderWords keeps project filtering on request and model-record reads"},
	"search_coverage_project_counts": {RowSecurityProjectCounters, reasonCoverageProject},
	"search_coverage_project_deltas": {RowSecurityProjectCounters, reasonCoverageProject},
	"question_project_revisions": {RowSecurityProject, "its own project column (project_key), through dispatch_sees_project: " +
		"the question map's kept revision of a project's access rule, which a request reads under its viewer beside the map " +
		"(refs.QuestionMap) and in the validator's check (refs.ReadQuestionMapRevisions); only question_project_bump writes it, " +
		"as the owner, from the triggers of projects and project_access"},

	// I: through an issue.
	"issue_external_links":    {RowSecurityIssue, reasonThroughIssue},
	"issue_components":        {RowSecurityIssue, reasonThroughIssue},
	"handoffs":                {RowSecurityIssue, reasonThroughIssue},
	"design_gates":            {RowSecurityIssue, reasonThroughIssue},
	"issue_role_holders":      {RowSecurityIssue, reasonThroughIssue},
	"check_results":           {RowSecurityIssue, "the issue it names (issue_key), under the row security of issues"},
	"write_suggestions":       {RowSecurityIssue, "its source issue, artifact or ask, whichever is set, each under its own row security"},
	"embedding_issue_sources": {RowSecurityIssue, reasonThroughIssue},
	"user_issue_state":        {RowSecurityIssue, reasonThroughIssue},
	"pull_request_heads":      {RowSecurityIssue, "the issue it names (issue_key), else the repository rule (dispatch_repo_visible)"},
	"search_coverage_issues":  {RowSecurityIssue, "the issue its key names, under the row security of issues"},
	"issue_sessions":          {RowSecurityIssue, reasonThroughIssue},
	"issue_role_session_holders": {RowSecurityIssue, "the issue it names (issue_key), under the row security of issues, as issue_role_holders: " +
		"the role-holder routes read and write it in the request's transaction (api's readIssueRoleHolderSet, putIssueRoleHoldersFrom), " +
		"the collaborators, results and spec writer's reads join it beside the issue they read, and role_holders_mirror writes it as its invoker " +
		"from a write of issue_role_holders, which passes the same rule (20261206113005)"},
	"search_text_versions_spec": {RowSecurityIssue, "the issue its id names, under the row security of issues: the keyword fill's mark of an issue version " +
		"of search_text_versions (kind 'issue'), written on the system pool (textversions' sweepNarrowQuery) and read by a request only beside " +
		"the version row it marks (store.TextVersionSearch) (20261206113007)"},

	// L: two issues.
	"issue_links": {RowSecurityTwoIssues, "both issues it names (issue_key and target_key), each under the row security of issues"},

	// O: issue or document.
	"asks":               {RowSecurityIssueOrDocument, reasonIssueOrDocument},
	"comments":           {RowSecurityIssueOrDocument, reasonIssueOrDocument},
	"definitions":        {RowSecurityIssueOrDocument, "its ask through dispatch_ask_visible or its document through dispatch_artifact_visible, restricted to the requesting person; the separately writer-authorized side-question reply and keyed replay use reviewed owner sections"},
	"comment_watermarks": {RowSecurityIssueOrDocument, reasonIssueOrDocument},
	"search_term_queue":  {RowSecurityIssueOrDocument, "the issue when issue_key is set, else the document it names, else, for a message on no issue, the message (item_id)"},
	"question_owner_revisions": {RowSecurityIssueOrDocument, "the issue when issue_key is set, else the document no issue owns (artifact_id), " +
		"exactly one of them: the question map's kept revision of a source's owner, which a request reads under its viewer beside the map " +
		"and its scope (refs.QuestionMap, refs.ScopeOf) and in the validator's check (refs.ReadQuestionMapRevisions); " +
		"only question_owner_bump writes it, as the owner, from the triggers of artifacts, asks, comments, graph_nodes and messages"},

	// A: documents.
	"artifacts": {RowSecurityDocuments, "access.DocumentClause over dispatch_viewer(): a project's document through dispatch_sees_project, an issue's through issues, a conversation file through PartyClause over its one session party"},

	// D: through a document.
	"artifact_versions":          {RowSecurityThroughDocument, reasonThroughDocument},
	"artifact_retirements":       {RowSecurityThroughDocument, reasonThroughDocument},
	"artifact_deletions":         {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_updates":                {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_snapshots":              {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_checkpoints":            {RowSecurityThroughDocument, reasonThroughDocument},
	"artifact_reviews":           {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_pending_authors":        {RowSecurityThroughDocument, reasonThroughDocument},
	"document_blocks":            {RowSecurityThroughDocument, reasonThroughDocument},
	"block_refs":                 {RowSecurityThroughDocument, reasonThroughDocument},
	"document_block_versions":    {RowSecurityThroughDocument, reasonThroughDocument},
	"document_block_texts":       {RowSecurityThroughDocument, reasonThroughDocument},
	"document_indexed_versions":  {RowSecurityThroughDocument, reasonThroughDocument},
	"document_edit_notices":      {RowSecurityThroughDocument, reasonThroughDocument},
	"decision_keeps":             {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_ask_block_authors":      {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_conditional_edit_queue": {RowSecurityThroughDocument, reasonThroughDocument},
	"document_search":            {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_closed_edit_sources":    {RowSecurityThroughDocument, reasonThroughDocument},
	"doc_retired_clients":        {RowSecurityThroughDocument, reasonThroughDocument},
	"user_document_reads":        {RowSecurityThroughDocument, reasonThroughDocument},
	"reference_excerpt_freshness": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"a request reads it in a version write's read phase (refs.ExcerptsMoved) and deletes it in a document's removal (refs.ForgetDocument), " +
		"under a viewer who sees the document, so it is no machinery that only owner-run sections and the system pool touch; " +
		"its record (refs.QueueRecordExcerpts) writes it as the owner inside the request's transaction"},
	"reference_excerpt_owed": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"a request reads it in a version write's read phase (refs.ExcerptsMoved) and in the references routes' stored excerpts (refs.StoredExcerpts), " +
		"and deletes it in a document's removal (refs.ForgetDocument), each under a viewer who sees the document, " +
		"so it is no machinery that only owner-run sections and the system pool touch; " +
		"its owe (refs.OweExcerpts) and record (refs.QueueRecordExcerpts) write it as the owner inside the request's transaction"},
	"question_document_revisions": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"the question map's kept revision of a document, which a request reads under its viewer beside the map and its copies " +
		"(refs.QuestionMap, refs.QuestionMapCopies) and in the validator's check (refs.ReadQuestionMapRevisions); " +
		"only question_document_bump writes it, as the owner, from the triggers of artifact_versions, artifacts, artifact_deletions, asks, document_blocks, " +
		"graph_nodes and graph_tuples"},
	"question_version_revisions": {RowSecurityThroughDocument, "the document (artifacts) it names, under the row security of artifacts: " +
		"the stamp of one stored version of a document, which a request reads under its viewer beside the question map (refs.QuestionMap) " +
		"for the parsed-blocks cache; only question_version_bump writes it, as the owner, from the triggers of artifact_versions"},

	// C: through a comment.
	"comment_mentions":        {RowSecurityThroughComment, reasonThroughComment},
	"comment_deliveries":      {RowSecurityThroughComment, reasonThroughComment},
	"comment_blocks":          {RowSecurityThroughComment, reasonThroughComment},
	"comment_block_texts":     {RowSecurityThroughComment, reasonThroughComment},
	"comment_block_state":     {RowSecurityThroughComment, reasonThroughComment},
	"comment_block_refs":      {RowSecurityThroughComment, reasonThroughComment},
	"comment_fallback_copies": {RowSecurityThroughComment, reasonThroughComment},
	"comment_thread_follows":  {RowSecurityThroughComment, "the thread's root comment it names (comment_id), under the row security of comments"},

	// K: through an ask.
	"ask_followers":   {RowSecurityThroughAsk, reasonThroughAsk},
	"ask_blocks":      {RowSecurityThroughAsk, reasonThroughAsk},
	"ask_block_texts": {RowSecurityThroughAsk, reasonThroughAsk},
	"ask_block_state": {RowSecurityThroughAsk, reasonThroughAsk},
	"ask_block_refs":  {RowSecurityThroughAsk, reasonThroughAsk},
	"user_ask_snooze": {RowSecurityThroughAsk, reasonThroughAsk},
	"ask_rewrites":    {RowSecurityThroughAsk, reasonThroughAsk},

	// M: messages.
	"messages": {RowSecurityMessages, "access.MessageClause over dispatch_viewer(): an issue's message through issues, a message on no issue through its conversation's parties (dispatch_message_visible: its node's, else those its thread root's author and target give it) and, where it carries a project's text (source_project), that project too (dispatch_message_source_visible)"},

	// MC: through a message.
	"message_deliveries":          {RowSecurityThroughMessage, reasonThroughMessage},
	"message_blocks":              {RowSecurityThroughMessage, reasonThroughMessage},
	"message_block_state":         {RowSecurityThroughMessage, reasonThroughMessage},
	"message_block_refs":          {RowSecurityThroughMessage, reasonThroughMessage},
	"user_agent_thread_dismissed": {RowSecurityThroughMessage, reasonThroughMessage},
	"message_send_request_keys": {RowSecurityThroughMessage, "the message it names (message_id), under the row security of messages: " +
		"a direct Send's request key, which a request inserts under its viewer in the write batch that inserts the message (api's createStoredMessage) " +
		"and reads under its viewer only for the messages of the viewer's own that the agent conversation reads have just read under it " +
		"(api's sendRequestKeys), and a read at a cut reads beside the messages shadow (asof.CutReadTables); the carry " +
		"(20261206082611) writes it as the owner, and no write changes or deletes a row after its insert (20261206113030)"},

	// PB: a comment or a message.
	"post_body_history": {RowSecurityCommentOrMessage, "the comment or the message it names, whichever is set, under its own row security"},
	"kept_delivery_expiries": {RowSecurityCommentOrMessage, "the comment or the message it names (post_kind, post_id), under its own row security, " +
		"as comment_deliveries and message_deliveries go through theirs: the outbox records the end of a copy the listener kept of a post's " +
		"delivery to a role, and deletes a row past its bound, on its own pool as the owner (outbox's settleKeptDelivery, pruneKeptDeliveryExpiries); " +
		"the API reads it in the transaction that writes the post's attempt queued, under the post's owner lock, which the outbox's record takes too " +
		"(api's keptDeliveryExpired): on the request pool under the sender's viewer for a send a request makes (a message's create, its keyed repeat " +
		"and Retry, a broadcast's workers, a mention's Retry), and as the owner for the mention sender's lanes and the delivery sweep, " +
		"which run as the server's own work"},

	// E: events.
	"events": {RowSecurityEvents, "its owner: project_key through the project rule, issue_key through issues, artifact_id through artifacts; an event of no owner by its key (agent:<session> through SessionContentClause, priority: and access_group: to an open viewer, references:<artifact> through dispatch_artifact_visible of the payload's artifact_id), and a message's event of no owner by the source project of the message it names as well (dispatch_message_source_visible)"},

	// EC: through an event.
	"project_access_changes":        {RowSecurityThroughEvent, reasonThroughEvent},
	"outbox_role_copy_expiries":     {RowSecurityThroughEvent, reasonThroughEvent},
	"outbox_role_undelivered_notes": {RowSecurityThroughEvent, reasonThroughEvent},
	"event_write_ids":               {RowSecurityThroughEvent, reasonThroughEvent + "; its primary key still reserves each UUID globally, including events the writer cannot read"},

	// G: graph nodes.
	"graph_nodes": {RowSecurityGraphNodes, "dispatch_node_visible, the rule of the node's kind: a project kind's node by its project, else its parties, else no viewer, and a message's node, and a block of a message, by its message's source project as well (dispatch_message_source_visible); an item's block by its item; a component by its address's project; a person, a session and a role by access.PersonClause, SessionClause and RoleClause; a page by its session's or role's; a recorded result by both its own issue and its check's issue, through dispatch_issue_visible and with no graph_nodes row required; the block schema's nodes to every viewer"},

	// GT: graph tuples.
	"graph_tuples": {RowSecurityGraphTuples, "both nodes it joins, each by dispatch_tuple_end_visible (the node read as the owner, judged by dispatch_node_visible); an attribute's value (to_kind value) is no node"},

	// R: references.
	"refs": {RowSecurityReferences, "the from item and the to item, each through its own table by kind, or open where the kind holds no project"},

	// WF: workflow.
	"workflow_nodes":  {RowSecurityWorkflow, "the issue the node is part_of, its issue attribute or else its part_of tuple, read as the owner (dispatch_workflow_node_visible); a node that names no issue yet passes only the viewer that made it"},
	"workflow_tuples": {RowSecurityWorkflow, "the step node, through workflow_nodes"},

	// PR: priorities.
	"priority_nodes":  {RowSecurityPriorities, "an open viewer: a priority belongs to no project"},
	"priority_tuples": {RowSecurityPriorities, "both ends: a priority end passes an open viewer, an issue end goes through issues, and an attribute's value is no end"},

	// GR: going requests.
	"going_events":        {RowSecurityGoingRequests, "the going request it names, under the row security of going_requests"},
	"going_request_posts": {RowSecurityGoingRequests, "the going request it names, under the row security of going_requests"},

	// CR: check results.
	"check_result_retractions": {RowSecurityCheckResults, "the check result it names, under the row security of check_results"},

	// EM: embeddings.
	"embeddings":              {RowSecurityEmbeddings, "project_key through the project rule; a null project_key through the owning row by kind and id"},
	"embedding_window_states": {RowSecurityEmbeddings, "the owning row by owner_key, through its own table"},

	// B: broadcasts.
	"broadcasts": {RowSecurityBroadcasts, "access.BroadcastClause as the owner reads it (dispatch_broadcast_visible); a broadcast its own insert writes passes an open viewer and its sender"},

	// S: a session's rows.
	"session_projects":               {RowSecuritySessions, reasonSession},
	"session_reached_projects":       {RowSecuritySessions, reasonSession},
	"session_owners":                 {RowSecuritySessions, reasonSession},
	"session_token_projects":         {RowSecuritySessions, reasonSession},
	"session_titles":                 {RowSecuritySessions, reasonSession},
	"user_agent_state":               {RowSecuritySessions, reasonSession},
	"user_agent_read":                {RowSecuritySessions, reasonSession},
	"user_agent_reply_read":          {RowSecuritySessions, reasonSession},
	"user_agent_pin":                 {RowSecuritySessions, reasonSession},
	"delivery_session_group_members": {RowSecuritySessions, reasonSession},

	// RR: the listener's answer.
	"route_roster":                  {RowSecurityListenerAnswer, reasonListenerAnswer},
	"route_roster_session_projects": {RowSecurityListenerAnswer, reasonListenerAnswer},

	// R-repo: repository rows.
	"delivery_pull_requests":     {RowSecurityRepositories, "the issue it names (issue_key), else the repository rule on repo (dispatch_repo_visible)"},
	"delivery_runs":              {RowSecurityRepositories, reasonRepository},
	"delivery_run_jobs":          {RowSecurityRepositories, reasonRepository},
	"delivery_run_warnings":      {RowSecurityRepositories, reasonRepository},
	"delivery_changes":           {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible); a change of no repository passes an open viewer"},
	"branch_commits":             {RowSecurityRepositories, reasonRepository},
	"commit_holds":               {RowSecurityRepositories, reasonRepository},
	"deploys":                    {RowSecurityRepositories, reasonRepository},
	"merge_window_merge_groups":  {RowSecurityRepositories, reasonRepository},
	"merge_window_repositories":  {RowSecurityRepositories, reasonRepository},
	"merge_window_queues":        {RowSecurityRepositories, reasonRepository},
	"pull_request_reviews":       {RowSecurityRepositories, reasonRepository},
	"pull_request_window_checks": {RowSecurityRepositories, reasonRepository},
	"pull_request_window_facts":  {RowSecurityRepositories, reasonRepository},
	"merge_bot_groups":           {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot writes proposals with issue ranks and omissions, and the groups and shadow reports read them only after complete-reader admission"},
	"merge_bot_outcomes":         {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot records ended heads and the shadow report reads them"},
	"merge_bot_queue_reads":      {RowSecurityRepositories, "its repo through dispatch_repo_visible; the reconcile records queue history and the shadow report reads days and queue-entry bounds through mergebotstore"},
	"merge_bot_run_causes":       {RowSecurityRepositories, "its repo through dispatch_repo_visible; the bot records each run's cause and the shadow report reads it"},
	// R-repo: GitHub's reads of a pull request.
	"commit_pull_reads":       {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible): a commit of a repository and when GitHub may be asked again for its pull requests, which names no pull request and no issue"},
	"pull_request_texts":      {RowSecurityRepositories, reasonPullRequest},
	"pull_request_reads_owed": {RowSecurityRepositories, reasonPullRequest},
	"pull_request_attribution_moves": {RowSecurityRepositories, "each issue it names (from_key, to_key), through dispatch_issue_visible, so a viewer who sees one of the two does not read the other's key; " +
		"a row that names no issue passes the repository rule on repo (dispatch_repo_visible)"},
	"pull_request_link_reads": {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible), or the rule of its pull request (dispatch_pull_request_visible): " +
		"a read of a pull request owed the merge window, which names no issue; holds no copied project and keeps viewer alone because a copy of the head's issue project would expose it to a repository-admitted viewer; a request writes it as the owner wherever the rule could refuse or hide the write " +
		"(an issue write's read owed for a changed link, a results read's head write's unpark and its reads owed for an overtaken attribution or a refused read of GitHub), " +
		"and the policy guards every read of the request role"},
	"pull_request_deploys": {RowSecurityRepositories, "the repository rule on repo (dispatch_repo_visible), as the deploy it names: it holds the repository " +
		"in lower case (delivery's attributePullRequest), which dispatch_repo_visible lower-cases too, so its rule is every deploy of that repository's; " +
		"the delivery reads join it beside a pull request they read under row security (pullRequestShipJoin, earlierPullRequests), and only the " +
		"reconcile's attribution writes it (20261206113006)"},

	// SR: search records.
	"search_records": {RowSecuritySearchRecords, "the words a viewer searched for and the projects its filters named: the viewer who made it alone " +
		"(dispatch_search_record_made_by_viewer, its caller by the viewer's session or person; a caller that names neither names no viewer), " +
		"within the projects that viewer still sees, as the read route's rule (api's searchRecordSeenSQL) holds a reader to them (dispatch_search_record_visible); " +
		"a record that names no project passes an open viewer and its own maker by the strict match (dispatch_search_record_maker_is_viewer); " +
		"the read route reads it as the owner under that rule"},

	// SH: through a search record.
	"search_opened_hits": {RowSecurityThroughSearchRecord, "the search record it names, under the row security of search_records (dispatch_search_record_id_visible)"},

	"priority_members": {RowSecurityPriorityProjects, "the stored advances membership keeps the fast-path write policy; " +
		"an additional SELECT policy admits an open viewer only if it sees every project in the nonempty chain copy. " +
		"The priorities read uses that policy after both fills; issue listings and issue_resolved stay on the fast path"},
	"issue_resolved": {RowSecurityFastPath, "what each issue resolves by the walks up its chain, its repository, its priority with the issue that priority comes from " +
		"(priority_source) and its component owner, computed as the owner over every issue (issue_resolved_recompute): a row of a visible issue can hold " +
		"a priority and its source from an issue above it in a project the viewer does not see, which the walk under that viewer leaves out, " +
		"and a policy on the row's own issue would show its row and so tell the viewer of the hidden issue its priority_source names; " +
		"its readers, the issue listings' priority list (api's issueResolvedJoin, listingValuesResolved) and their component owners " +
		"(issue_components.go's issueComponentsTermsResolved), which climb each row's chain until the fill is done (api's listingSource, issueResolvedFilled), " +
		"read it only on the fast path, as one switch answers (api's readsPriorityMembers, model.Viewer.ReadsEveryRow), and walk each row's chain otherwise"},

	// OW: owner-only machinery of the copied-project fill and switch.
	"rule_project_fill": {RowSecurityOwnerOnly, reasonOwnerOnly + ": the fill's record of how far it has come, whose cursor can hold a private " +
		"issue's key, and the transaction id of the batch whose copy-only writes cascade to nothing (store.FillRuleProjects)"},
	"rule_project_own_updates": {RowSecurityOwnerOnly, reasonOwnerOnly + ": the markers of the copy-only updates this change's trigger functions make, " +
		"which a guarded base trigger reads to tell such an update from any other write"},
	"rule_project_earlier_mark": {RowSecurityOwnerOnly, reasonOwnerOnly + ": when an earlier build last arrived, the switch's generation and whether " +
		"the copies are written, which only the arrival triggers, the trigger at the last graceful deregistration and the fill change"},
	"rule_project_reading": {RowSecurityOwnerOnly, reasonOwnerOnly + ": whether the policies and the owner reads read a copy, which only the fill " +
		"turns on and whatever turns writing off turns off"},
	"priority_member_projects_owed": {RowSecurityOwnerOnly, reasonOwnerOnly + ": source keys and resumable member cursors for the copy drain"},
	"priority_member_projects_fill": {RowSecurityOwnerOnly, reasonOwnerOnly + ": the chain-copy fill's migration horizon and completion record"},

	// N: no policy.
	"people":                    {RowSecurityNone, reasonMachinery},
	"access_groups":             {RowSecurityNone, reasonMachinery},
	"access_group_members":      {RowSecurityNone, reasonMachinery},
	"agent_tokens":              {RowSecurityNone, reasonMachinery},
	"agent_read_tokens":         {RowSecurityNone, reasonMachinery},
	"user_sessions":             {RowSecurityNone, reasonMachinery},
	"request_keys":              {RowSecurityNone, "an accepted residual (plan departure 9, D13): a replay needs the same (login, idempotency_key) and the same request_digest, so it answers only the login that sent that exact request, within 24 hours"},
	"request_key_steps":         {RowSecurityNone, reasonMachinery},
	"dpop_proofs":               {RowSecurityNone, reasonMachinery},
	"broker_revocations":        {RowSecurityNone, reasonMachinery},
	"machine_login_revocations": {RowSecurityNone, reasonMachinery},
	"duty_holds":                {RowSecurityNone, reasonMachinery},
	"duty_passes":               {RowSecurityNone, reasonMachinery},
	"server_processes":          {RowSecurityNone, reasonMachinery},
	"server_process_excerpts_owed_by_document": {RowSecurityNone, "machinery: each server process's excerpt-reader registration, no content of a project; processes.Live reads it on its caller's store, and docs.fleetOwesExcerptsByRow reads it in a document version's request transaction"},
	"server_process_keyword_spec_vectors":      {RowSecurityNone, "machinery: each server process's keyword-reader version, no content of a project; processes.Live reads it on its caller's store, including request transactions for file writes and request-pool dashboard build reads"},
	"server_process_mergeable_barriers":        {RowSecurityNone, "machinery: a print-enabled process's exact mergeability cutoff, registered and pruned beside its server_processes row, as the sibling process-feature registrations"},
	"server_build_announcements":               {RowSecurityNone, reasonMachinery},
	"dashboard_builds":                         {RowSecurityNone, reasonMachinery},
	"dashboard_assets":                         {RowSecurityNone, reasonMachinery},
	"dashboard_build_assets":                   {RowSecurityNone, reasonMachinery},
	"embeddings_rate_limit":                    {RowSecurityNone, reasonMachinery},
	"embedder_active":                          {RowSecurityNone, reasonMachinery},
	"delivery_settings":                        {RowSecurityNone, reasonMachinery},
	"delivery_reconcile_progress":              {RowSecurityNone, reasonMachinery},
	"applied_deliveries":                       {RowSecurityNone, "machinery: a GitHub delivery's id and the name of an effect it applied (delivery's appliedOnce), no content of a project"},
	"delivery_changes_pending":                 {RowSecurityNone, "machinery: the change log's outbox queue of pending change kinds written by triggers (delivery_change_log_pending) and drained into delivery_changes on the system pool (delivery_changes_drain), holding no content a request reads"},
	"issue_facts_computed":                     {RowSecurityNone, "machinery: per-project whole-read bookkeeping (timestamp, row count and build) of the Legion facts consumer, read and written only on the system pool and holding no content of a project"},
	"issue_facts_cursor":                       {RowSecurityNone, "machinery: the Legion facts consumer's feed cursors (events, legion_observations, delivery_changes) with no project column; CursorAge reads min(updated_at) under the request role"},
	"delivery_session_groups":                  {RowSecurityNone, reasonMachinery},
	"ci_reconcile_passes":                      {RowSecurityNone, reasonMachinery},
	"github_rate_limits":                       {RowSecurityNone, reasonMachinery},
	"github_read_attempts":                     {RowSecurityNone, reasonMachinery},
	"event_horizon":                            {RowSecurityNone, reasonMachinery},
	"suggestion_outcome_cursor":                {RowSecurityNone, reasonMachinery},
	"block_index_event_cursors":                {RowSecurityNone, reasonMachinery},
	"graph_backfill_horizon":                   {RowSecurityNone, reasonMachinery},
	"block_grammar_owed":                       {RowSecurityNone, reasonMachinery},
	"refs_grammar_owed":                        {RowSecurityNone, reasonMachinery},
	"refs_forms_owed":                          {RowSecurityNone, reasonMachinery},
	"refs_decisions_forms_owed":                {RowSecurityNone, reasonMachinery},
	"refs_store_forms_owed":                    {RowSecurityNone, reasonMachinery},
	"refs_result_forms_owed":                   {RowSecurityNone, reasonMachinery},
	"refs_decisions_forms_seed_owed":           {RowSecurityNone, reasonMachinery},
	"doc_compaction_owed":                      {RowSecurityNone, reasonMachinery},
	"doc_settlements_pending":                  {RowSecurityNone, reasonMachinery},
	"reference_excerpt_backoff":                {RowSecurityNone, reasonMachinery},
	"outbox_kept_expiry_cursor":                {RowSecurityNone, reasonMachinery},
	"session_projects_filled":                  {RowSecurityNone, reasonMachinery},
	"access_events_scrubbed":                   {RowSecurityNone, reasonMachinery},
	"owner_lock_legacy_mark":                   {RowSecurityNone, reasonMachinery},
	"parent_status_fix":                        {RowSecurityNone, reasonMachinery},
	"document_search_backfill":                 {RowSecurityNone, reasonMachinery},
	"search_text_versions_fill":                {RowSecurityNone, reasonMachinery},
	"priority_members_fill":                    {RowSecurityNone, reasonMachinery},
	"search_items_fill":                        {RowSecurityNone, reasonMachinery},
	"search_items_queue":                       {RowSecurityNone, "machinery: the queue of (kind, item_id) pairs written by triggers on searchable item writes and drained into search_items on the system pool (store.DrainSearchItemsQueue), holding no content of a project"},
	"session_titles_backfill":                  {RowSecurityNone, reasonMachinery},
	"issue_sessions_fill":                      {RowSecurityNone, reasonMachinery},
	"issue_resolved_fill":                      {RowSecurityNone, reasonMachinery},
	"embeddings_project_key_backfill":          {RowSecurityNone, reasonMachinery},
	"text_tree_rebuild":                        {RowSecurityNone, reasonMachinery},
	"text_trees":                               {RowSecurityNone, "an accepted residual (plan departure 9, D13): a row is found only by the sha256 of a text its reader has already read under row security"},
	"schema_migrations":                        {RowSecurityNone, reasonMachinery},
	"search_coverage_counts":                   {RowSecurityNoPrivilege, reasonMainCoverage},
	"search_coverage_deltas":                   {RowSecurityNoPrivilege, reasonMainCoverage},
	"search_coverage_filled":                   {RowSecurityNoPrivilege, reasonMainCoverage},
	"search_items":                             {RowSecurityNoPrivilege, "holds searchable text of every project, written on the system pool by the search items worker, synchronous drain and fill; request searches use reviewed owner-run BM25 candidate/count/keyed functions that apply existing item rules before limits and expose only keys, list/rank and the cached written_at needed for document metadata, never text or name; dispatch_app holds no table privilege"},
	"priority_members_fields_fill":             {RowSecurityNoPrivilege, "the progress of the stored-fields boot fill, read and written only on the system pool by CursorFill and api's priorityMembersFieldsFilled; dispatch_app holds no privilege on it"},
	"priority_members_order_fill":              {RowSecurityNoPrivilege, "the progress of the stored-order boot fill, read and written only on the system pool by CursorFill and api's priorityMembersOrderFilled; dispatch_app holds no privilege on it"},
	"pull_request_closes":                      {RowSecurityNoPrivilege, "holds the stale pull request close pass's attempts on the pull requests of every project's issues (repo, number, issue_key), read and written only on the system pool by the closer (prclose); dispatch_app holds no privilege on it (the role migration revokes it), so no request can read a private project's issue or repository through it"},
	"merge_window_verdicts":                    {RowSecurityNoPrivilege, "holds the merge-window check run Dispatch last posted to each head of every project's repositories (repo, head_sha, its conclusion and title), read and written only on the system pool by the merge window's evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it (the role migration revokes it), so no request can read a private project's repository or verdict through it"},
	"merge_window_passes":                      {RowSecurityNoPrivilege, "holds the merge window evaluator's pass over each repository of every project (repo, the fingerprints of the inputs it completed and has pending, its retry), read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it (the role migration revokes it), so no request can read a private project's repository through it"},
	"merge_window_post_attempts":               {RowSecurityNoPrivilege, "holds the merge window evaluator's tries to post a check run, by installation, with the repository and head of every project's pull request each posted to, read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it or on its identity sequence (the role migration revokes both), so no request can read a private project's repository or head through it"},
	"merge_bot_judgements":                     {RowSecurityNoPrivilege, "system-only bot bookkeeping: the latest accepted evaluation number per repository, locked and advanced by mergebotstore.RecordGroup and read by LatestJudgement"},
	"merge_bot_outcome_claims":                 {RowSecurityNoPrivilege, "system-only bot bookkeeping: database-clock rate claims for outcome reads, written by mergebotstore.ClaimOutcomeStep; no request reader"},
	"word_records_cursor":                      {RowSecurityNoPrivilege, "the reserved deployment-wide event-classification cursor, no request reader or writer; only owner work may advance it"},
	"writing_check_events":                     {RowSecurityNoPrivilege, "owner-run writing and rewrite audit rows containing actor, session, reader and project details; InsertWritingCheckEvent writes them outside the request transaction"},
	"merge_group_cancel_events":                {RowSecurityNoPrivilege, "the cancellation intake and worker's durable repository and merge-group event records, read and written only on the system pool"},
	"merge_group_cancel_calls":                 {RowSecurityNoPrivilege, "the cancellation worker's durable GitHub force-cancel attempts, read and written only on the system pool"},
	"search_coverage_project_filled":           {RowSecurityNone, "the fill marker of the search coverage counts by project: one row, the moment the fill ended, with no project column for a predicate to read"},
}
